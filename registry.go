// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// secRegistryMaxBody caps registry request and response bodies (16 MiB).
const secRegistryMaxBody = 16 << 20

var (
	secPkgNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	secPkgVersionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
)

// secValidPkgName rejects package names that are not plain lowercase
// identifiers. Names become directory names (vendor/<name>,
// packages/<name>), so anything path-like must never get through.
func secValidPkgName(name string) error {
	if !secPkgNameRe.MatchString(name) {
		return fmt.Errorf("invalid package name %q: must match [a-z0-9][a-z0-9_-]{0,63}", name)
	}
	return nil
}

// secValidPkgVersion rejects versions that could act as path components.
func secValidPkgVersion(version string) error {
	if !secPkgVersionRe.MatchString(version) || strings.Contains(version, "..") {
		return fmt.Errorf("invalid package version %q: must match [0-9A-Za-z][0-9A-Za-z.+_-]{0,63} and not contain \"..\"", version)
	}
	return nil
}

// secValidSubdir checks a registry-supplied package subdirectory. It must
// stay inside the fetched tree.
func secValidSubdir(dir string) error {
	if dir == "" || dir == "." {
		return nil
	}
	if strings.ContainsRune(dir, 0) || !filepath.IsLocal(filepath.FromSlash(dir)) {
		return fmt.Errorf("invalid package subdirectory %q: must be a relative path inside the package", dir)
	}
	return nil
}

// secWriteFileAtomic writes data to a temp file next to path and renames it
// into place, so readers never observe a half-written file.
func secWriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, perm)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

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
	VCS    string `json:"vcs,omitempty"`
	Bundle string `json:"bundle,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Dir    string `json:"dir,omitempty"`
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
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetching registry index: %s returned HTTP %d", src, resp.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, secRegistryMaxBody+1))
		if err != nil {
			return nil, fmt.Errorf("fetching registry index: %v", err)
		}
		if len(data) > secRegistryMaxBody {
			return nil, fmt.Errorf("fetching registry index: response exceeds %d MiB", secRegistryMaxBody>>20)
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
	fetchSpec, name, subdir, _, _, err := resolveBareSpecEx(spec)
	return fetchSpec, name, subdir, err
}

func resolveBareSpecEx(spec string) (fetchSpec, pkgName, subdir, version, expectedSHA string, err error) {
	name, version := splitBareSpec(spec)
	if err := secValidPkgName(name); err != nil {
		return "", "", "", "", "", err
	}
	if version != "" {
		if err := secValidPkgVersion(version); err != nil {
			return "", "", "", "", "", err
		}
	}
	idx, err := loadRegistryIndex()
	if err != nil {
		return "", "", "", "", "", err
	}
	pkg, ok := idx.Packages[name]
	if !ok {
		return "", "", "", "", "", fmt.Errorf("package %q not found in registry", name)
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
		return "", "", "", "", "", fmt.Errorf("package %q has no version %q (available: %s)", name, version, strings.Join(avail, ", "))
	}
	// The index is untrusted input: never let it steer paths on this machine.
	if err := secValidSubdir(ver.Dir); err != nil {
		return "", "", "", "", "", fmt.Errorf("registry entry for %q: %v", name, err)
	}
	src := os.Getenv("VANTA_REGISTRY")
	isRemote := strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://")
	if ver.Bundle != "" {
		if !isRemote {
			return "", "", "", "", "", fmt.Errorf("package %q version %q bundle requires an http(s) registry URL", name, version)
		}
		if !strings.HasPrefix(ver.Bundle, "/packages/") || strings.Contains(ver.Bundle, "..") || strings.ContainsAny(ver.Bundle, "\x00\r\n") {
			return "", "", "", "", "", fmt.Errorf("invalid bundle path %q for %q", ver.Bundle, name)
		}
		bName, bVer, ok := strings.Cut(strings.TrimPrefix(ver.Bundle, "/packages/"), "/")
		if !ok || strings.Contains(bVer, "/") || secValidPkgName(bName) != nil || secValidPkgVersion(bVer) != nil {
			return "", "", "", "", "", fmt.Errorf("invalid bundle path %q for %q", ver.Bundle, name)
		}
		base := strings.TrimSuffix(strings.TrimSuffix(src, "/index.json"), "/")
		return "vanta-bundle+" + base + ver.Bundle, name, ver.Dir, version, ver.SHA256, nil
	}
	if ver.VCS == "" {
		return "", "", "", "", "", fmt.Errorf("package %q version %q has no vcs source", name, version)
	}
	if isRemote {
		if strings.HasPrefix(ver.VCS, "file://") || secValidateGitSource(ver.VCS) != nil {
			return "", "", "", "", "", fmt.Errorf("remote registry entry for %q cannot reference local or disallowed source %q", name, ver.VCS)
		}
	}
	return ver.VCS, name, ver.Dir, version, ver.SHA256, nil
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
	return secNewRegistryHandler(dir, os.Getenv("VANTA_REGISTRY_TOKEN"))
}

// secBearerOK reports whether r carries `Authorization: Bearer <token>`.
func secBearerOK(r *http.Request, token string) bool {
	scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) == 1
}

// secNewRegistryHandler is newRegistryHandler with an explicit publish token.
// An empty token leaves POST /publish unauthenticated (loopback-only use).
func secNewRegistryHandler(dir, token string) http.Handler {
	var mu sync.Mutex
	indexPath := filepath.Join(dir, "index.json")

	loadIdx := func() (*registryIndex, error) {
		data, err := os.ReadFile(indexPath)
		if err != nil {
			if os.IsNotExist(err) {
				return &registryIndex{Packages: map[string]registryPackage{}}, nil
			}
			return nil, err
		}
		var idx registryIndex
		if err := json.Unmarshal(data, &idx); err != nil {
			return nil, fmt.Errorf("index.json is corrupt: %v", err)
		}
		if idx.Packages == nil {
			idx.Packages = map[string]registryPackage{}
		}
		return &idx, nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.json" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		idx, err := loadIdx()
		mu.Unlock()
		if err != nil {
			http.Error(w, "registry index unavailable", http.StatusInternalServerError)
			return
		}
		data, _ := json.MarshalIndent(idx, "", "  ")
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	})
	mux.HandleFunc("/publish", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if token != "" && !secBearerOK(r, token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="vanta-registry"`)
			http.Error(w, "unauthorized: a valid bearer token is required to publish", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, secRegistryMaxBody)
		var req publishPayload
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, fmt.Sprintf("request body exceeds %d MiB", secRegistryMaxBody>>20), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.Name == "" || req.Version == "" {
			http.Error(w, "name and version required", http.StatusBadRequest)
			return
		}
		if err := secValidPkgName(req.Name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := secValidPkgVersion(req.Version); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := secValidSubdir(req.Dir); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(req.Files) == 0 && req.VCS == "" {
			http.Error(w, "either files or vcs is required", http.StatusBadRequest)
			return
		}
		if len(req.Files) == 0 {
			if strings.HasPrefix(req.VCS, "file://") || secValidateGitSource(req.VCS) != nil {
				http.Error(w, "invalid vcs source", http.StatusBadRequest)
				return
			}
		} else if req.VCS != "" && (strings.HasPrefix(req.VCS, "-") || strings.ContainsAny(req.VCS, "\x00\r\n")) {
			http.Error(w, "invalid vcs source", http.StatusBadRequest)
			return
		}
		// Validate every file key before anything touches the disk.
		cleaned, ferr := secValidateBundleFiles(req.Files)
		if ferr != nil {
			http.Error(w, ferr.Error(), http.StatusBadRequest)
			return
		}

		mu.Lock()
		defer mu.Unlock()
		idx, err := loadIdx()
		if err != nil {
			http.Error(w, "registry index unavailable: "+err.Error(), http.StatusInternalServerError)
			return
		}
		pkg := idx.Packages[req.Name]
		pkgRoot := filepath.Join(dir, "packages", req.Name)
		pkgDir := filepath.Join(pkgRoot, req.Version)
		_, indexed := pkg.Versions[req.Version]
		_, statErr := os.Lstat(pkgDir)
		if indexed || statErr == nil {
			http.Error(w, fmt.Sprintf("%s@%s is already published; versions are immutable, publish a new version instead", req.Name, req.Version), http.StatusConflict)
			return
		}
		entry := registryVersion{VCS: req.VCS, Dir: req.Dir}
		if len(cleaned) > 0 {
			if err := os.MkdirAll(pkgRoot, 0755); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			// Stage into a temp dir and rename, so a failed publish never
			// leaves a half-written version behind.
			stage, err := os.MkdirTemp(pkgRoot, ".publish-*")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer os.RemoveAll(stage)
			for clean, content := range cleaned {
				dst := filepath.Join(stage, clean)
				if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				if err := os.WriteFile(dst, []byte(content), 0644); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			if err := os.Chmod(stage, 0755); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if err := os.Rename(stage, pkgDir); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			sum, err := hashPackageTree(pkgDir)
			if err != nil {
				os.RemoveAll(pkgDir)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			entry = registryVersion{
				Bundle: fmt.Sprintf("/packages/%s/%s", req.Name, req.Version),
				SHA256: sum,
				Dir:    req.Dir,
			}
		}
		if pkg.Versions == nil {
			pkg.Versions = map[string]registryVersion{}
		}
		pkg.Latest = req.Version
		pkg.Versions[req.Version] = entry
		idx.Packages[req.Name] = pkg
		out, _ := json.MarshalIndent(idx, "", "  ")
		if err := os.MkdirAll(dir, 0755); err == nil {
			err = secWriteFileAtomic(indexPath, out, 0644)
			if err == nil {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"ok":true,"name":%q,"version":%q}`, req.Name, req.Version)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		if len(cleaned) > 0 {
			os.RemoveAll(pkgDir) // roll back the version we just staged
		}
	})
	mux.HandleFunc("/packages/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/packages/")
		name, ver, ok := strings.Cut(rest, "/")
		if !ok || strings.Contains(ver, "/") || secValidPkgName(name) != nil || secValidPkgVersion(ver) != nil {
			http.NotFound(w, r)
			return
		}
		pkgDir := filepath.Join(dir, "packages", name, ver)
		st, err := os.Stat(pkgDir)
		if err != nil || !st.IsDir() {
			http.NotFound(w, r)
			return
		}
		files := map[string]string{}
		total := 0
		err = filepath.WalkDir(pkgDir, func(path string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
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
			rel, rerr := filepath.Rel(pkgDir, path)
			if rerr != nil {
				return rerr
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			total += len(data)
			if total > secRegistryMaxBody {
				return errors.New("package bundle exceeds size limit")
			}
			files[filepath.ToSlash(rel)] = string(data)
			return nil
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out, err := json.Marshal(publishPayload{Name: name, Version: ver, Files: files})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if len(out) > secRegistryMaxBody {
			http.Error(w, fmt.Sprintf("package bundle exceeds %d MiB", secRegistryMaxBody>>20), http.StatusRequestEntityTooLarge)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(out)
	})
	return mux
}

func secValidateBundleFiles(files map[string]string) (map[string]string, error) {
	cleaned := make(map[string]string, len(files))
	for rel, content := range files {
		local := filepath.FromSlash(rel)
		if rel == "" || strings.ContainsRune(rel, 0) || !filepath.IsLocal(local) {
			return nil, fmt.Errorf("invalid file path %q: must be a relative path inside the package", rel)
		}
		clean := filepath.Clean(local)
		if clean == "." {
			return nil, fmt.Errorf("invalid file path %q", rel)
		}
		if _, dup := cleaned[clean]; dup {
			return nil, fmt.Errorf("duplicate file path %q", rel)
		}
		cleaned[clean] = content
	}
	return cleaned, nil
}

// secIsLoopbackHost reports whether host only accepts local connections.
func secIsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// secRegistryListenAddr builds the listen address, refusing to expose an
// unauthenticated registry beyond loopback.
func secRegistryListenAddr(host, port, token string) (string, error) {
	if host == "" {
		host = "127.0.0.1"
	}
	host = strings.Trim(host, "[]")
	if !secIsLoopbackHost(host) && token == "" {
		return "", fmt.Errorf("refusing to listen on non-loopback host %q without authentication: set VANTA_REGISTRY_TOKEN to require a bearer token for publishing", host)
	}
	return net.JoinHostPort(host, port), nil
}

// secNewRegistryServer wraps the registry handler with conservative timeouts.
func secNewRegistryServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
}

func cmdRegistry(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprint(stderr, "Usage: vanta registry serve [--dir ./registry] [--host 127.0.0.1] [--port 8787]\n\nSet VANTA_REGISTRY_TOKEN to require `Authorization: Bearer <token>` for publishing\n(mandatory when --host is not a loopback address).\n")
		return 2
	}
	dir := "./vanta-registry"
	port := "8787"
	host := "127.0.0.1"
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
		case "--host":
			if i+1 < len(args) {
				host = args[i+1]
				i++
			}
		}
	}
	token := os.Getenv("VANTA_REGISTRY_TOKEN")
	addr, err := secRegistryListenAddr(host, port, token)
	if err != nil {
		fmt.Fprintln(stderr, "vanta registry serve:", err)
		return 1
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Fprintln(stderr, "vanta registry serve:", err)
		return 1
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(stderr, "vanta registry serve:", err)
		return 1
	}
	auth := "publishing is unauthenticated"
	if token != "" {
		auth = "publishing requires VANTA_REGISTRY_TOKEN"
	}
	fmt.Fprintf(stdout, "Vanta package registry listening on http://%s (dir: %s, %s)\n", ln.Addr().String(), dir, auth)
	if err := secNewRegistryServer(secNewRegistryHandler(dir, token)).Serve(ln); err != nil && err != http.ErrServerClosed {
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
	if err == nil {
		err = secValidPkgName(name)
	}
	if err == nil {
		err = secValidPkgVersion(version)
	}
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
			if !info.Mode().IsRegular() {
				return nil // never upload through symlinks or special files
			}
			ext := filepath.Ext(info.Name())
			if ext == ".vt" || ext == ".vanta" || info.Name() == "vanta.toml" || info.Name() == "README.md" {
				rel, _ := filepath.Rel(absPkg, p)
				if b, rerr := os.ReadFile(p); rerr == nil {
					files[filepath.ToSlash(rel)] = string(b)
				}
			}
			return nil
		})
		body, _ := json.Marshal(publishPayload{Name: name, Version: version, Files: files})
		base := strings.TrimSuffix(strings.TrimSuffix(reg, "/index.json"), "/")
		client := &http.Client{Timeout: 15 * time.Second}
		if len(body) > secRegistryMaxBody {
			fmt.Fprintf(stderr, "vanta publish: package is too large (%d bytes; registry limit is %d MiB)\n", len(body), secRegistryMaxBody>>20)
			return 1
		}
		hreq, perr := http.NewRequest(http.MethodPost, base+"/publish", bytes.NewReader(body))
		if perr != nil {
			fmt.Fprintln(stderr, "vanta publish:", perr)
			return 1
		}
		hreq.Header.Set("Content-Type", "application/json")
		if token := os.Getenv("VANTA_REGISTRY_TOKEN"); token != "" {
			hreq.Header.Set("Authorization", "Bearer "+token)
		}
		resp, perr := client.Do(hreq)
		if perr != nil {
			fmt.Fprintln(stderr, "vanta publish:", perr)
			return 1
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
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
	sum, _ := hashPackageTree(absPkg)
	pkg.Latest = version
	pkg.Versions[version] = registryVersion{VCS: absPkg, SHA256: sum}
	idx.Packages[name] = pkg
	os.MkdirAll(filepath.Dir(reg), 0755)
	out, _ := json.MarshalIndent(&idx, "", "  ")
	if err := secWriteFileAtomic(reg, out, 0644); err != nil {
		fmt.Fprintln(stderr, "vanta publish:", err)
		return 1
	}
	fmt.Fprintf(stdout, "published %s@%s to %s\n", name, version, reg)
	return 0
}
