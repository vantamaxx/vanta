// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// secGitCloneTimeout bounds a single `git clone` run by `vanta get`.
var secGitCloneTimeout = 5 * time.Minute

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
		resolvedVer := ""
		registrySHA := ""
		if isBareSpec(spec) {
			vcs, pkgName, sub, ver, sha, rerr := resolveBareSpecEx(spec)
			if rerr != nil {
				fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, rerr)
				rc = 1
				continue
			}
			name = pkgName
			fetchSpec = vcs
			subdir = sub
			resolvedVer = ver
			registrySHA = sha
		}
		if name == "" || name == "." {
			fmt.Fprintf(stderr, "vanta get: cannot determine package name from %q\n", spec)
			rc = 1
			continue
		}
		// The name becomes vendor/<name>; it must never be path-like ("..").
		if verr := secValidPkgName(name); verr != nil {
			fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, verr)
			rc = 1
			continue
		}
		if verr := secValidSubdir(subdir); verr != nil {
			fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, verr)
			rc = 1
			continue
		}
		dest := filepath.Join(cwd, "vendor", name)
		expectedLockSHA := ""
		if !update {
			if locked, ok := lockLookup(cwd, name); ok {
				_, wantVer := splitBareSpec(spec)
				if wantVer == "" || locked.Version == wantVer || locked.Version == "" {
					if _, serr := os.Stat(dest); serr == nil {
						if locked.SHA256 != "" {
							gotSHA, herr := hashPackageTree(dest)
							if herr != nil {
								fmt.Fprintf(stderr, "vanta get %s: hashing vendor/%s: %v\n", spec, name, herr)
								rc = 1
								continue
							}
							if gotSHA != locked.SHA256 {
								fmt.Fprintf(stderr, "vanta get %s: checksum mismatch in vendor/%s (vanta.lock has %s, disk has %s); pass --update to refresh\n", spec, name, locked.SHA256, gotSHA)
								rc = 1
								continue
							}
						}
						fmt.Fprintf(stdout, "using locked %s from vendor/\n", name)
						continue
					}
					if locked.SHA256 != "" {
						if registrySHA != "" && subdir == "" && registrySHA != locked.SHA256 {
							fmt.Fprintf(stderr, "vanta get %s: registry checksum %s does not match vanta.lock %s; pass --update to refresh\n", spec, registrySHA, locked.SHA256)
							rc = 1
							continue
						}
						expectedLockSHA = locked.SHA256
					}
				}
			}
		}
		actualSHA, err := secInstallPackageVerified(fetchSpec, dest, subdir, registrySHA, expectedLockSHA, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "vanta get %s: %v\n", spec, err)
			rc = 1
			continue
		}
		ver := ""
		if isBareSpec(spec) {
			ver = resolvedVer
		}
		if err := recordLock(cwd, name, lockEntry{Source: fetchSpec, Version: ver, Dir: subdir, SHA256: actualSHA}); err != nil {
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

// secPathContains reports whether child is parent or lies beneath it. Both
// must be absolute, cleaned paths.
func secPathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// secResolvePath returns the absolute, symlink-resolved form of p. Trailing
// components that do not exist yet are kept as-is under the resolved prefix.
func secResolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	cur := abs
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, rest), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// secInstallPackage fetches spec and installs it at dest (vendor/<name>).
//
// Everything is assembled in a temp directory next to dest and renamed into
// place at the end. The only directory ever deleted is that temp directory, so
// neither a hostile registry entry nor an odd argument (`vanta get ..`,
// `vanta get ./vendor/foo`) can remove user files, and a failed fetch leaves
// any previously vendored copy untouched.
func secInstallPackage(spec, dest, subdir string, stderr io.Writer) error {
	_, err := secInstallPackageVerified(spec, dest, subdir, "", "", stderr)
	return err
}

func secInstallPackageVerified(spec, dest, subdir, expectedPreSHA, expectedPostSHA string, stderr io.Writer) (string, error) {
	if err := secValidSubdir(subdir); err != nil {
		return "", err
	}
	vendorDir := filepath.Dir(dest)
	if err := os.MkdirAll(vendorDir, 0755); err != nil {
		return "", err
	}
	realVendor, err := secResolvePath(vendorDir)
	if err != nil {
		return "", err
	}
	realDest := filepath.Join(realVendor, filepath.Base(dest))

	localSrc := ""
	if st, serr := os.Stat(spec); serr == nil && st.IsDir() {
		localSrc, err = secResolvePath(spec)
		if err != nil {
			return "", err
		}
		overlap := secPathContains(localSrc, realDest) || secPathContains(realDest, localSrc)
		if !overlap {
			// catches case-insensitive filesystems and hard-to-spot aliases
			if si, e1 := os.Stat(localSrc); e1 == nil {
				if di, e2 := os.Stat(realDest); e2 == nil && os.SameFile(si, di) {
					overlap = true
				}
			}
		}
		if overlap {
			return "", fmt.Errorf("refusing to fetch %s into %s: source and destination overlap", localSrc, realDest)
		}
	}

	tmp, err := os.MkdirTemp(realVendor, ".vanta-get-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	// 1. Fetch the raw source into the temp dir.
	raw := filepath.Join(tmp, "raw")
	if localSrc != "" {
		raw = localSrc // copied (never modified) in step 2
	} else if err := fetchPackage(spec, raw, stderr); err != nil {
		return "", err
	}

	// 2. Copy to a clean tree: regular files and directories only, so no
	// symlink from the fetched source can redirect later writes.
	stage := filepath.Join(tmp, "pkg")
	if err := copyTree(raw, stage); err != nil {
		return "", err
	}
	if err := os.MkdirAll(stage, 0755); err != nil {
		return "", err
	}
	if expectedPreSHA != "" {
		preSHA, herr := hashPackageTree(stage)
		if herr != nil {
			return "", herr
		}
		if preSHA != expectedPreSHA {
			return "", fmt.Errorf("checksum mismatch for %s: expected %s, got %s", spec, expectedPreSHA, preSHA)
		}
	}

	// 3. Promote the registry-declared subdirectory to the package root.
	if subdir != "" && subdir != "." {
		inner := filepath.Join(stage, filepath.FromSlash(subdir))
		if st, serr := os.Lstat(inner); serr == nil {
			realStage, err := filepath.EvalSymlinks(stage)
			if err != nil {
				return "", err
			}
			realInner, err := filepath.EvalSymlinks(inner)
			if err != nil {
				return "", err
			}
			if !st.IsDir() || realInner == realStage || !secPathContains(realStage, realInner) {
				return "", fmt.Errorf("package subdirectory %q is not a directory inside the fetched package", subdir)
			}
			// Only the subdirectory becomes the package: the rest of the
			// fetched tree (a monorepo's other packages and sources) is dropped.
			promoted := filepath.Join(tmp, "promoted")
			if err := copyTree(realInner, promoted); err != nil {
				return "", fmt.Errorf("promoting %s: %v", subdir, err)
			}
			os.RemoveAll(realStage) // inside tmp, verified above
			stage = promoted
		}
	}

	actualSHA, err := hashPackageTree(stage)
	if err != nil {
		return "", err
	}
	if expectedPostSHA != "" && actualSHA != expectedPostSHA {
		return "", fmt.Errorf("checksum mismatch against vanta.lock: expected %s, got %s; pass --update to refresh", expectedPostSHA, actualSHA)
	}

	// 4. Swap into place. A previous copy is moved into the temp dir first so
	// it can be restored if the final rename fails.
	old := filepath.Join(tmp, "old")
	hadOld := false
	if _, serr := os.Lstat(realDest); serr == nil {
		if err := os.Rename(realDest, old); err != nil {
			return "", err
		}
		hadOld = true
	}
	if err := os.Rename(stage, realDest); err != nil {
		if hadOld {
			os.Rename(old, realDest)
		}
		return "", err
	}
	return actualSHA, nil
}

// secValidateGitSource checks a clone source before it is handed to git.
// Only https://, ssh://, scp-style git@host:path and file:// URLs that point at
// an existing local path are accepted; anything that git could read as an
// option, or that selects another transport (ext::, http://, git://), is not.
func secValidateGitSource(spec string) error {
	if spec == "" || strings.HasPrefix(spec, "-") {
		return fmt.Errorf("invalid package source %q", spec)
	}
	for _, r := range spec {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid package source %q: control characters are not allowed", spec)
		}
	}
	switch {
	case strings.HasPrefix(spec, "https://"), strings.HasPrefix(spec, "ssh://"):
		rest := spec[strings.Index(spec, "://")+3:]
		if rest == "" || strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "/") {
			return fmt.Errorf("invalid package source %q", spec)
		}
		return nil
	case strings.HasPrefix(spec, "git@"):
		host, path, ok := strings.Cut(spec[len("git@"):], ":")
		if !ok || host == "" || path == "" || strings.HasPrefix(host, "-") || strings.Contains(spec, "::") || strings.ContainsAny(spec, " \t") {
			return fmt.Errorf("invalid package source %q: expected git@host:owner/repo", spec)
		}
		return nil
	case strings.HasPrefix(spec, "file://"):
		if _, err := os.Stat(strings.TrimPrefix(spec, "file://")); err != nil {
			return fmt.Errorf("package source %q does not exist locally", spec)
		}
		return nil
	}
	return fmt.Errorf("unsupported package source %q: use https://, ssh://, git@host:path, or a local directory", spec)
}

// secGitClone runs a shallow, non-interactive, time-limited clone of an
// already-validated source into dest.
func secGitClone(source, dest string, stderr io.Writer) error {
	if err := secValidateGitSource(source); err != nil {
		return err
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("git is required to fetch %s but was not found in PATH", source)
	}
	ctx, cancel := context.WithTimeout(context.Background(), secGitCloneTimeout)
	defer cancel()
	// `--` ends option parsing: source and dest are always positional.
	cmd := exec.CommandContext(ctx, gitBin, "clone", "--depth", "1", "--", source, dest)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https:ssh:git:file")
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("git clone of %s timed out after %s", source, secGitCloneTimeout)
		}
		return fmt.Errorf("git clone of %s failed: %v", source, err)
	}
	return nil
}

// fetchPackage places the package named by spec at dest, which must not
// exist yet (callers pass a path inside a fresh temp directory). It never
// deletes anything.
func fetchPackage(spec, dest string, stderr io.Writer) error {
	if strings.HasPrefix(spec, "-") {
		return fmt.Errorf("invalid package source %q", spec)
	}
	if strings.HasPrefix(spec, "vanta-bundle+") {
		return fetchBundlePackage(strings.TrimPrefix(spec, "vanta-bundle+"), dest)
	}
	// local directory?
	if st, err := os.Stat(spec); err == nil && st.IsDir() {
		src, err := secResolvePath(spec)
		if err != nil {
			return err
		}
		realDest, err := secResolvePath(dest)
		if err != nil {
			return err
		}
		if secPathContains(src, realDest) || secPathContains(realDest, src) {
			return fmt.Errorf("refusing to copy %s into %s: source and destination overlap", src, realDest)
		}
		return copyTree(src, dest)
	}
	// git URL?
	if strings.Contains(spec, "://") || strings.HasPrefix(spec, "git@") {
		return secGitClone(spec, dest, stderr)
	}
	// host-like path (contains a dot in first segment), e.g. example.com/pkg/repo
	first := strings.Split(spec, "/")[0]
	if strings.Contains(first, ".") {
		return secGitClone("https://"+spec, dest, stderr)
	}
	return fmt.Errorf("bare package names need a registry: set VANTA_REGISTRY to an index file or URL")
}

// copyTree copies the regular files and directories under src into dest.
// Symlinks and special files are skipped: following them would let a fetched
// package read from, or write to, places outside its own tree.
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
		if !d.Type().IsRegular() {
			return nil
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

func fetchBundlePackage(bundleURL, dest string) error {
	if !strings.HasPrefix(bundleURL, "http://") && !strings.HasPrefix(bundleURL, "https://") {
		return fmt.Errorf("invalid package bundle URL %q", bundleURL)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(bundleURL)
	if err != nil {
		return fmt.Errorf("fetching package bundle: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetching package bundle: %s returned HTTP %d", bundleURL, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, secRegistryMaxBody+1))
	if err != nil {
		return fmt.Errorf("fetching package bundle: %v", err)
	}
	if len(data) > secRegistryMaxBody {
		return fmt.Errorf("fetching package bundle: response exceeds %d MiB", secRegistryMaxBody>>20)
	}
	var payload publishPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("parsing package bundle: %v", err)
	}
	if len(payload.Files) == 0 {
		return fmt.Errorf("package bundle %q contains no files", bundleURL)
	}
	cleaned, err := secValidateBundleFiles(payload.Files)
	if err != nil {
		return fmt.Errorf("invalid package bundle: %v", err)
	}
	if err := os.MkdirAll(dest, 0755); err != nil {
		return err
	}
	for clean, content := range cleaned {
		dst := filepath.Join(dest, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(content), 0644); err != nil {
			return err
		}
	}
	return nil
}

// hashPackageTree returns a deterministic "sha256:<hex>" digest over all
// regular files under dir (excluding .git), ordered by normalized slash path.
func hashPackageTree(dir string) (string, error) {
	type treeEntry struct {
		rel  string
		path string
	}
	var entries []treeEntry
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		entries = append(entries, treeEntry{rel: filepath.ToSlash(rel), path: path})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	h := sha256.New()
	for _, e := range entries {
		data, err := os.ReadFile(e.path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", e.rel, len(data))
		h.Write(data)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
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
	SHA256  string `json:"sha256,omitempty"`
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
