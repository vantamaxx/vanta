package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Package registry: a JSON index at $VANTA_REGISTRY (file path or HTTP URL):
//
//	{"packages": {"cool": {"latest": "1.0.0", "versions": {
//	    "1.0.0": {"vcs": "https://example.com/cool.git", "dir": "lib"}}}}}
//
// `dir` is an optional subdirectory inside the fetched repo whose contents
// become the package root (vendor/<name>/<name>.vt resolution).

type registryIndex struct {
	Packages map[string]registryPackage `json:"packages"`
}

type registryPackage struct {
	Latest   string                     `json:"latest"`
	Versions map[string]registryVersion `json:"versions"`
}

type registryVersion struct {
	VCS string `json:"vcs"`
	Dir string `json:"dir,omitempty"`
}

func loadRegistryIndex() (*registryIndex, error) {
	src := os.Getenv("VANTA_REGISTRY")
	if src == "" {
		return nil, fmt.Errorf("no package registry configured: set VANTA_REGISTRY to an index file path or URL")
	}
	var data []byte
	var err error
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		client := &http.Client{Timeout: 15 * time.Second}
		resp, rerr := client.Get(src)
		if rerr != nil {
			return nil, fmt.Errorf("fetching registry index: %v", rerr)
		}
		defer resp.Body.Close()
		data, err = io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
	} else {
		data, err = os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("reading registry index %s: %v", src, err)
		}
	}
	var idx registryIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parsing registry index: %v", err)
	}
	return &idx, nil
}

// isBareSpec reports whether spec is a bare package name (optionally pinned
// with @version), i.e. not a path or URL.
func isBareSpec(spec string) bool {
	if strings.Contains(spec, "://") || strings.HasPrefix(spec, "git@") {
		return false
	}
	if strings.Contains(spec, "/") {
		return false
	}
	if _, err := os.Stat(spec); err == nil {
		return false // local path takes precedence
	}
	return true
}

func splitBareSpec(spec string) (name, version string) {
	if idx := strings.LastIndex(spec, "@"); idx > 0 {
		return spec[:idx], spec[idx+1:]
	}
	return spec, ""
}

// resolveBareSpec looks up a bare package spec in the registry index.
// Returns (fetchSource, packageName, subdir).
func resolveBareSpec(spec string) (string, string, string, error) {
	name, version := splitBareSpec(spec)
	idx, err := loadRegistryIndex()
	if err != nil {
		return "", "", "", err
	}
	pkg, ok := idx.Packages[name]
	if !ok {
		return "", "", "", fmt.Errorf("package %q not found in registry", name)
	}
	if version == "" {
		version = pkg.Latest
	}
	ver, ok := pkg.Versions[version]
	if !ok {
		var avail []string
		for v := range pkg.Versions {
			avail = append(avail, v)
		}
		sort.Strings(avail)
		return "", "", "", fmt.Errorf("package %q has no version %q (available: %s)", name, version, strings.Join(avail, ", "))
	}
	if ver.VCS == "" {
		return "", "", "", fmt.Errorf("package %q version %q has no vcs source", name, version)
	}
	return ver.VCS, name, ver.Dir, nil
}

// cmdSearch lists registry packages matching an optional query.
func cmdSearch(args []string, stdout, stderr io.Writer) int {
	query := ""
	if len(args) > 0 {
		query = strings.ToLower(args[0])
	}
	idx, err := loadRegistryIndex()
	if err != nil {
		fmt.Fprintln(stderr, "vanta search:", err)
		return 1
	}
	var names []string
	for name := range idx.Packages {
		if query == "" || strings.Contains(strings.ToLower(name), query) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(stdout, "%s %s\n", name, idx.Packages[name].Latest)
	}
	return 0
}

type publishPayload struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	VCS     string            `json:"vcs,omitempty"`
	Dir     string            `json:"dir,omitempty"`
	Files   map[string]string `json:"files,omitempty"`
}

func readManifestNameVersion(dir string) (name, version string, err error) {
	data, err := os.ReadFile(filepath.Join(dir, "vanta.toml"))
	if err != nil {
		return "", "", fmt.Errorf("reading vanta.toml: %v", err)
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "name" && name == "" {
			name = v
		} else if k == "version" && version == "" {
			version = v
		}
	}
	if name == "" || version == "" {
		return "", "", fmt.Errorf("vanta.toml must define both name and version")
	}
	return name, version, nil
}

// newRegistryHandler returns an HTTP handler implementing a self-hosted Vanta package registry:
//   - GET /index.json (or /) -> registry JSON index
//   - POST /publish          -> publish a package version and update index.json
func newRegistryHandler(dir string) http.Handler {
	var mu sync.Mutex
	indexPath := filepath.Join(dir, "index.json")

	loadIdx := func() *registryIndex {
		data, err := os.ReadFile(indexPath)
		if err != nil {
			return &registryIndex{Packages: map[string]registryPackage{}}
		}
		var idx registryIndex
		if err := json.Unmarshal(data, &idx); err != nil || idx.Packages == nil {
			return &registryIndex{Packages: map[string]registryPackage{}}
		}
		return &idx
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.json" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		idx := loadIdx()
		data, _ := json.MarshalIndent(idx, "", "  ")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	})
	mux.HandleFunc("/publish", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req publishPayload
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Name == "" || req.Version == "" {
			http.Error(w, "name and version required", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		vcs := req.VCS
		if len(req.Files) > 0 {
			pkgDir := filepath.Join(dir, "packages", req.Name, req.Version)
			if err := os.MkdirAll(pkgDir, 0755); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			for rel, content := range req.Files {
				clean := filepath.Clean(rel)
				if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
					continue
				}
				dst := filepath.Join(pkgDir, clean)
				os.MkdirAll(filepath.Dir(dst), 0755)
				if err := os.WriteFile(dst, []byte(content), 0644); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			if abs, err := filepath.Abs(pkgDir); err == nil {
				vcs = abs
			} else {
				vcs = pkgDir
			}
		}
		idx := loadIdx()
		pkg := idx.Packages[req.Name]
		if pkg.Versions == nil {
			pkg.Versions = map[string]registryVersion{}
		}
		pkg.Latest = req.Version
		pkg.Versions[req.Version] = registryVersion{VCS: vcs, Dir: req.Dir}
		idx.Packages[req.Name] = pkg
		os.MkdirAll(dir, 0755)
		out, _ := json.MarshalIndent(idx, "", "  ")
		if err := os.WriteFile(indexPath, out, 0644); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"name":%q,"version":%q}`, req.Name, req.Version)
	})
	return mux
}

func cmdRegistry(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprint(stderr, "Usage: vanta registry serve [--dir ./registry] [--port 8787]\n")
		return 2
	}
	dir := "./vanta-registry"
	port := "8787"
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 < len(args) {
				dir = args[i+1]
				i++
			}
		case "--port":
			if i+1 < len(args) {
				port = args[i+1]
				i++
			}
		}
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintln(stderr, "vanta registry serve:", err)
		return 1
	}
	addr := ":" + port
	fmt.Fprintf(stdout, "Vanta package registry listening on http://127.0.0.1%s (dir: %s)\n", addr, dir)
	if err := http.ListenAndServe(addr, newRegistryHandler(dir)); err != nil {
		fmt.Fprintln(stderr, "vanta registry serve:", err)
		return 1
	}
	return 0
}

func cmdPublish(args []string, stdout, stderr io.Writer) int {
	pkgDir := "."
	reg := os.Getenv("VANTA_REGISTRY")
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 < len(args) {
				pkgDir = args[i+1]
				i++
			}
		case "--registry":
			if i+1 < len(args) {
				reg = args[i+1]
				i++
			}
		}
	}
	if reg == "" {
		fmt.Fprintln(stderr, "vanta publish: set VANTA_REGISTRY or pass --registry <url-or-index.json>")
		return 1
	}
	absPkg, err := filepath.Abs(pkgDir)
	if err != nil {
		fmt.Fprintln(stderr, "vanta publish:", err)
		return 1
	}
	name, version, err := readManifestNameVersion(absPkg)
	if err != nil {
		fmt.Fprintln(stderr, "vanta publish:", err)
		return 1
	}
	if strings.HasPrefix(reg, "http://") || strings.HasPrefix(reg, "https://") {
		files := map[string]string{}
		_ = filepath.Walk(absPkg, func(p string, info os.FileInfo, werr error) error {
			if werr != nil || info.IsDir() {
				if info != nil && info.IsDir() && (info.Name() == ".git" || info.Name() == "vendor") {
					return filepath.SkipDir
				}
				return nil
			}
			ext := filepath.Ext(info.Name())
			if ext == ".vt" || ext == ".vanta" || info.Name() == "vanta.toml" || info.Name() == "README.md" {
				rel, _ := filepath.Rel(absPkg, p)
				if b, rerr := os.ReadFile(p); rerr == nil {
					files[rel] = string(b)
				}
			}
			return nil
		})
		body, _ := json.Marshal(publishPayload{Name: name, Version: version, Files: files})
		base := strings.TrimSuffix(strings.TrimSuffix(reg, "/index.json"), "/")
		client := &http.Client{Timeout: 15 * time.Second}
		resp, perr := client.Post(base+"/publish", "application/json", bytes.NewReader(body))
		if perr != nil {
			fmt.Fprintln(stderr, "vanta publish:", perr)
			return 1
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(resp.Body)
			fmt.Fprintf(stderr, "vanta publish: registry error (%d): %s\n", resp.StatusCode, strings.TrimSpace(string(msg)))
			return 1
		}
		fmt.Fprintf(stdout, "published %s@%s to %s\n", name, version, base)
		return 0
	}
	// Local JSON index file
	var idx registryIndex
	if data, rerr := os.ReadFile(reg); rerr == nil {
		_ = json.Unmarshal(data, &idx)
	}
	if idx.Packages == nil {
		idx.Packages = map[string]registryPackage{}
	}
	pkg := idx.Packages[name]
	if pkg.Versions == nil {
		pkg.Versions = map[string]registryVersion{}
	}
	pkg.Latest = version
	pkg.Versions[version] = registryVersion{VCS: absPkg}
	idx.Packages[name] = pkg
	os.MkdirAll(filepath.Dir(reg), 0755)
	out, _ := json.MarshalIndent(&idx, "", "  ")
	if err := os.WriteFile(reg, out, 0644); err != nil {
		fmt.Fprintln(stderr, "vanta publish:", err)
		return 1
	}
	fmt.Fprintf(stdout, "published %s@%s to %s\n", name, version, reg)
	return 0
}
