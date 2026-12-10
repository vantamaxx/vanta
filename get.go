package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// cmdGet fetches packages into vendor/ and records them in vanta.toml.
// Sources: local directories (copied) or git URLs (cloned, shallow).
// Bare names require a registry, which v1 does not configure — an error
// explains this rather than silently doing nothing.
func cmdGet(args []string, stdout, stderr io.Writer) int {
	update := false
	var specs []string
	for _, a := range args {
		if a == "--update" {
			update = true
			continue
		}
		specs = append(specs, a)
	}
	args = specs
	if len(args) == 0 {
		fmt.Fprint(stderr, "vanta get: missing package\n\nUsage: vanta get [--update] <git-url-or-local-path-or-name[@version]>...\n")
		return 2
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "vanta get:", err)
		return 1
	}
	rc := 0
	for _, spec := range args {
		name := packageBaseName(spec)
		fetchSpec := spec
		subdir := ""
		if isBareSpec(spec) {
			vcs, pkgName, sub, rerr := resolveBareSpec(spec)
			if rerr != nil {
				fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, rerr)
				rc = 1
				continue
			}
			name = pkgName
			fetchSpec = vcs
			subdir = sub
		}
		if name == "" || name == "." {
			fmt.Fprintf(stderr, "vanta get: cannot determine package name from %q\n", spec)
			rc = 1
			continue
		}
		dest := filepath.Join(cwd, "vendor", name)
		if !update {
			if locked, ok := lockLookup(cwd, name); ok {
				_, wantVer := splitBareSpec(spec)
				if wantVer == "" || locked.Version == wantVer || locked.Version == "" {
					if _, serr := os.Stat(dest); serr == nil {
						fmt.Fprintf(stdout, "using locked %s from vendor/\n", name)
						continue
					}
				}
			}
		}
		if err := fetchPackage(fetchSpec, dest, stderr); err != nil {
			fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, err)
			rc = 1
			continue
		}
		if subdir != "" && subdir != "." {
			inner := filepath.Join(dest, subdir)
			if _, err := os.Stat(inner); err == nil {
				if err := copyTree(inner, dest); err != nil {
					fmt.Fprintf(stderr, "vanta get %s: promoting %s: %v\n", spec, subdir, err)
					rc = 1
					continue
				}
				os.RemoveAll(inner)
			}
		}
		ver := ""
		if isBareSpec(spec) {
			_, v := splitBareSpec(spec)
			ver = v
			if ver == "" {
				// resolved latest is recorded by resolveBareSpec caller side;
				// store the bare spec's effective version via index lookup
				if idx, ierr := loadRegistryIndex(); ierr == nil {
					if pkg, ok := idx.Packages[name]; ok {
						ver = pkg.Latest
					}
				}
			}
		}
		if err := recordLock(cwd, name, lockEntry{Source: fetchSpec, Version: ver, Dir: subdir}); err != nil {
			fmt.Fprintf(stderr, "vanta get: recording lock: %v\n", err)
			rc = 1
			continue
		}
		if err := recordRequirement(cwd, "vanta.toml", name, spec); err != nil {
			fmt.Fprintf(stderr, "vanta get: recording requirement: %v\n", err)
			rc = 1
			continue
		}
		fmt.Fprintf(stdout, "fetched %s -> vendor/%s\n", spec, name)
	}
	return rc
}

func packageBaseName(spec string) string {
	s := strings.TrimSuffix(spec, "/")
	s = strings.TrimSuffix(s, ".git")
	base := filepath.Base(s)
	// scp-style git@host:owner/repo
	if idx := strings.LastIndex(base, ":"); idx >= 0 {
		base = base[idx+1:]
	}
	return strings.TrimSuffix(base, ".git")
}

func fetchPackage(spec, dest string, stderr io.Writer) error {
	// local directory?
	if st, err := os.Stat(spec); err == nil && st.IsDir() {
		if _, err := os.Stat(dest); err == nil {
			os.RemoveAll(dest)
		}
		return copyTree(spec, dest)
	}
	// git URL?
	isURL := strings.Contains(spec, "://") || strings.HasPrefix(spec, "git@")
	if isURL {
		gitBin, err := exec.LookPath("git")
		if err != nil {
			return fmt.Errorf("git is required to fetch %s but was not found in PATH", spec)
		}
		os.RemoveAll(dest)
		cmd := exec.Command(gitBin, "clone", "--depth", "1", spec, dest)
		cmd.Stdout = stderr
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		return nil
	}
	// host-like path (contains a dot in first segment), e.g. example.com/pkg/repo
	first := strings.Split(spec, "/")[0]
	if strings.Contains(first, ".") {
		url := "https://" + spec
		gitBin, err := exec.LookPath("git")
		if err != nil {
			return fmt.Errorf("git is required to fetch %s but was not found in PATH", spec)
		}
		os.RemoveAll(dest)
		cmd := exec.Command(gitBin, "clone", "--depth", "1", url, dest)
		cmd.Stdout = stderr
		cmd.Stderr = stderr
		return cmd.Run()
	}
	return fmt.Errorf("bare package names need a registry: set VANTA_REGISTRY to an index file or URL")
}

func copyTree(src, dest string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0644)
	})
}

// recordRequirement upserts `name = "spec"` under [requires] in vanta.toml.
func recordRequirement(cwd, tomlName, name, spec string) error {
	path := filepath.Join(cwd, tomlName)
	var lines []string
	data, err := os.ReadFile(path)
	if err != nil {
		abs, _ := filepath.Abs(cwd)
		lines = []string{fmt.Sprintf("name = %q", filepath.Base(abs)), `version = "0.1.0"`}
	} else {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	// find [requires] section
	secIdx := -1
	for i, ln := range lines {
		if strings.TrimSpace(ln) == "[requires]" {
			secIdx = i
			break
		}
	}
	entry := fmt.Sprintf("%s = %q", name, spec)
	if secIdx >= 0 {
		// look for existing entry within section
		for i := secIdx + 1; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "[") {
				break
			}
			if strings.HasPrefix(t, name+" ") || strings.HasPrefix(t, name+"=") || strings.HasPrefix(t, name+"\t") {
				lines[i] = entry
				return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)
			}
		}
		// insert at end of section
		insertAt := len(lines)
		for i := secIdx + 1; i < len(lines); i++ {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
				insertAt = i
				break
			}
		}
		lines = append(lines, "")
		copy(lines[insertAt+1:], lines[insertAt:])
		lines[insertAt] = entry
	} else {
		lines = append(lines, "", "[requires]", entry)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

type lockEntry struct {
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	Dir     string `json:"dir,omitempty"`
}

func lockPath(cwd string) string { return filepath.Join(cwd, "vanta.lock") }

func readLock(cwd string) map[string]lockEntry {
	data, err := os.ReadFile(lockPath(cwd))
	if err != nil {
		return map[string]lockEntry{}
	}
	var lf struct {
		Packages map[string]lockEntry `json:"packages"`
	}
	if err := json.Unmarshal(data, &lf); err != nil {
		return map[string]lockEntry{}
	}
	if lf.Packages == nil {
		return map[string]lockEntry{}
	}
	return lf.Packages
}

func lockLookup(cwd, name string) (lockEntry, bool) {
	e, ok := readLock(cwd)[name]
	return e, ok
}

func recordLock(cwd, name string, entry lockEntry) error {
	pkgs := readLock(cwd)
	pkgs[name] = entry
	names := make([]string, 0, len(pkgs))
	for n := range pkgs {
		names = append(names, n)
	}
	sort.Strings(names)
	ordered := map[string]lockEntry{}
	_ = ordered
	// stable output: build JSON manually in sorted order
	var b strings.Builder
	b.WriteString("{\n  \"packages\": {")
	for i, n := range names {
		if i > 0 {
			b.WriteString(",")
		}
		ej, _ := json.Marshal(pkgs[n])
		b.WriteString(fmt.Sprintf("\n    %q: %s", n, string(ej)))
	}
	b.WriteString("\n  }\n}\n")
	return os.WriteFile(lockPath(cwd), []byte(b.String()), 0644)
}
