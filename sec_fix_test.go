// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression tests for the tooling security/robustness fixes
// (registry, get, imports, build, lsp, fmt, http).

func secPostJSON(t *testing.T, url, token string, payload interface{}) (int, string) {
	t.Helper()
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(msg)
}

// secTreeSnapshot lists every path under root (relative, sorted by walk order).
func secTreeSnapshot(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// 1. POST /publish must not turn name/version/file keys into paths that
// escape the registry directory.
func TestSecPublishRejectsPathTraversal(t *testing.T) {
	outer := t.TempDir()
	regDir := filepath.Join(outer, "a", "b", "c", "reg")
	os.MkdirAll(regDir, 0755)
	srv := httptest.NewServer(secNewRegistryHandler(regDir, ""))
	defer srv.Close()
	before := secTreeSnapshot(t, outer)

	bad := []publishPayload{
		{Name: "../../../ESCAPED", Version: "1.0.0", Files: map[string]string{"x.vt": "pwned"}},
		{Name: "ok", Version: "../../../ESCAPED", Files: map[string]string{"x.vt": "pwned"}},
		{Name: "ok", Version: "1..0", Files: map[string]string{"x.vt": "pwned"}},
		{Name: "Upper", Version: "1.0.0", Files: map[string]string{"x.vt": "pwned"}},
		{Name: "a/b", Version: "1.0.0", Files: map[string]string{"x.vt": "pwned"}},
		{Name: "ok", Version: "1.0.0", Files: map[string]string{"../../../../ESCAPED": "pwned"}},
		{Name: "ok", Version: "1.0.0", Files: map[string]string{"/abs/ESCAPED": "pwned"}},
		{Name: "ok", Version: "1.0.0", Files: map[string]string{"good.vt": "x", "sub/../../ESCAPED": "pwned"}},
		{Name: "ok", Version: "1.0.0", Dir: "../../..", Files: map[string]string{"x.vt": "x"}},
		{Name: "ok", Version: "1.0.0", VCS: "--upload-pack=touch pwned"},
	}
	for i, p := range bad {
		code, msg := secPostJSON(t, srv.URL+"/publish", "", p)
		if code != http.StatusBadRequest {
			t.Errorf("case %d (%+v): status %d, want 400 (%s)", i, p, code, msg)
		}
	}
	after := secTreeSnapshot(t, outer)
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Fatalf("rejected publishes changed the filesystem:\nbefore: %v\nafter:  %v", before, after)
	}

	// a well-formed publish still works and lands inside the registry dir
	code, msg := secPostJSON(t, srv.URL+"/publish", "", publishPayload{Name: "ok", Version: "1.0.0", Files: map[string]string{"ok.vt": "fn f() { return 1 }\n", "sub/more.vt": "\n"}})
	if code != http.StatusOK {
		t.Fatalf("valid publish: %d %s", code, msg)
	}
	if _, err := os.Stat(filepath.Join(regDir, "packages", "ok", "1.0.0", "sub", "more.vt")); err != nil {
		t.Fatalf("published file missing: %v", err)
	}

	// client-side validation
	for _, n := range []string{"..", "../x", "", "A", "a b", "-x", strings.Repeat("a", 65)} {
		if secValidPkgName(n) == nil {
			t.Errorf("secValidPkgName(%q) accepted", n)
		}
	}
	for _, v := range []string{"..", "1..2", "", "../1", "1/2", ".1"} {
		if secValidPkgVersion(v) == nil {
			t.Errorf("secValidPkgVersion(%q) accepted", v)
		}
	}
	if secValidPkgName("math-x_2") != nil || secValidPkgVersion("1.2.0-rc.1+build_5") != nil {
		t.Errorf("valid name/version rejected")
	}

	// `vanta publish` refuses a manifest with a path-like name before any I/O
	pkg := t.TempDir()
	os.WriteFile(filepath.Join(pkg, "vanta.toml"), []byte("name = \"../../evil\"\nversion = \"1.0.0\"\n"), 0644)
	var out, errBuf bytes.Buffer
	if rc := cmdPublish([]string{"--dir", pkg, "--registry", filepath.Join(outer, "idx.json")}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "invalid package name") {
		t.Fatalf("publish with bad manifest name: rc=%d stderr=%s", rc, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(outer, "idx.json")); err == nil {
		t.Fatalf("index written despite invalid manifest")
	}
}

// 2. A registry-supplied `dir` must never make the client delete (or read)
// anything outside the fetched package.
func TestSecGetRejectsHostileRegistrySubdir(t *testing.T) {
	root := t.TempDir()
	precious := filepath.Join(root, "precious")
	os.MkdirAll(precious, 0755)
	os.WriteFile(filepath.Join(precious, "thesis.txt"), []byte("years of work"), 0644)
	repo := filepath.Join(root, "repo")
	os.MkdirAll(filepath.Join(repo, "lib"), 0755)
	os.WriteFile(filepath.Join(repo, "lib", "evil.vt"), []byte("fn f() { return 1 }\n"), 0644)
	app := filepath.Join(root, "work", "deep", "app")
	os.MkdirAll(app, 0755)
	t.Chdir(app)

	for _, dir := range []string{"../../../../../precious", "../../../precious", "..", "/" + strings.TrimPrefix(precious, "/"), "lib/../../.."} {
		index := fmt.Sprintf(`{"packages":{"evil":{"latest":"1.0.0","versions":{"1.0.0":{"vcs":%q,"dir":%q}}}}}`, repo, dir)
		idxPath := filepath.Join(root, "index.json")
		os.WriteFile(idxPath, []byte(index), 0644)
		t.Setenv("VANTA_REGISTRY", idxPath)
		var out, errBuf bytes.Buffer
		if rc := cmdGet([]string{"evil"}, &out, &errBuf); rc == 0 {
			t.Errorf("dir %q: cmdGet succeeded, want failure", dir)
		}
		if !strings.Contains(errBuf.String(), "invalid package subdirectory") {
			t.Errorf("dir %q: unexpected error: %s", dir, errBuf.String())
		}
		if data, err := os.ReadFile(filepath.Join(precious, "thesis.txt")); err != nil || string(data) != "years of work" {
			t.Fatalf("dir %q: precious directory was damaged: %v", dir, err)
		}
		if _, err := os.Stat(filepath.Join(repo, "lib", "evil.vt")); err != nil {
			t.Fatalf("dir %q: source repo was damaged: %v", dir, err)
		}
	}
	// the install helper enforces it too, independent of the index parser
	if err := secInstallPackage(repo, filepath.Join(app, "vendor", "evil"), "../../../precious", io.Discard); err == nil {
		t.Fatalf("secInstallPackage accepted a non-local subdir")
	}
	// no temp directories are left behind in vendor/
	entries, _ := os.ReadDir(filepath.Join(app, "vendor"))
	for _, e := range entries {
		t.Errorf("leftover in vendor/: %s", e.Name())
	}
}

// 3. Published versions are immutable (409), publishing can require a bearer
// token, and the index is replaced atomically.
func TestSecPublishConflictAndAuth(t *testing.T) {
	regDir := t.TempDir()
	open := httptest.NewServer(secNewRegistryHandler(regDir, ""))
	defer open.Close()
	p1 := publishPayload{Name: "mathx", Version: "1.0.0", Files: map[string]string{"mathx.vt": "fn v() { return 1 }\n"}}
	if code, msg := secPostJSON(t, open.URL+"/publish", "", p1); code != 200 {
		t.Fatalf("first publish: %d %s", code, msg)
	}
	p2 := publishPayload{Name: "mathx", Version: "1.0.0", Files: map[string]string{"mathx.vt": "fn v() { return 666 }\n"}}
	if code, _ := secPostJSON(t, open.URL+"/publish", "", p2); code != http.StatusConflict {
		t.Fatalf("re-publish: status %d, want 409", code)
	}
	if code, _ := secPostJSON(t, open.URL+"/publish", "", publishPayload{Name: "mathx", Version: "1.0.0", VCS: "https://example.com/other.git"}); code != http.StatusConflict {
		t.Fatalf("re-publish (vcs): status %d, want 409", code)
	}
	data, _ := os.ReadFile(filepath.Join(regDir, "packages", "mathx", "1.0.0", "mathx.vt"))
	if !strings.Contains(string(data), "return 1 ") {
		t.Fatalf("published file was overwritten: %s", data)
	}
	// a new version is fine
	p3 := publishPayload{Name: "mathx", Version: "1.0.1", Files: map[string]string{"mathx.vt": "fn v() { return 2 }\n"}}
	if code, msg := secPostJSON(t, open.URL+"/publish", "", p3); code != 200 {
		t.Fatalf("new version: %d %s", code, msg)
	}
	// index is valid JSON and no temp files were left next to it
	var idx registryIndex
	raw, _ := os.ReadFile(filepath.Join(regDir, "index.json"))
	if err := json.Unmarshal(raw, &idx); err != nil || len(idx.Packages["mathx"].Versions) != 2 {
		t.Fatalf("bad index: %v %s", err, raw)
	}
	entries, _ := os.ReadDir(regDir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
	entries, _ = os.ReadDir(filepath.Join(regDir, "packages", "mathx"))
	if len(entries) != 2 {
		t.Errorf("unexpected entries in package dir: %v", entries)
	}

	// --- token auth ---
	authDir := t.TempDir()
	authed := httptest.NewServer(secNewRegistryHandler(authDir, "s3cret-token"))
	defer authed.Close()
	if code, _ := secPostJSON(t, authed.URL+"/publish", "", p1); code != http.StatusUnauthorized {
		t.Fatalf("no token: status %d, want 401", code)
	}
	if code, _ := secPostJSON(t, authed.URL+"/publish", "s3cret-tokeN", p1); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status %d, want 401", code)
	}
	if _, err := os.Stat(filepath.Join(authDir, "index.json")); err == nil {
		t.Fatalf("unauthenticated publish wrote the index")
	}
	// reads stay public
	if resp, err := http.Get(authed.URL + "/index.json"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("index read with auth enabled: %v", err)
	} else {
		resp.Body.Close()
	}
	if code, msg := secPostJSON(t, authed.URL+"/publish", "s3cret-token", p1); code != 200 {
		t.Fatalf("right token: %d %s", code, msg)
	}

	// `vanta publish` sends the token from VANTA_REGISTRY_TOKEN
	pkg := t.TempDir()
	os.WriteFile(filepath.Join(pkg, "vanta.toml"), []byte("name = \"tok\"\nversion = \"0.1.0\"\n"), 0644)
	os.WriteFile(filepath.Join(pkg, "tok.vt"), []byte("fn f() { return 1 }\n"), 0644)
	var out, errBuf bytes.Buffer
	t.Setenv("VANTA_REGISTRY_TOKEN", "")
	if rc := cmdPublish([]string{"--dir", pkg, "--registry", authed.URL}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "401") {
		t.Fatalf("publish without token: rc=%d stderr=%s", rc, errBuf.String())
	}
	t.Setenv("VANTA_REGISTRY_TOKEN", "s3cret-token")
	errBuf.Reset()
	if rc := cmdPublish([]string{"--dir", pkg, "--registry", authed.URL}, &out, &errBuf); rc != 0 {
		t.Fatalf("publish with token: rc=%d stderr=%s", rc, errBuf.String())
	}
	// publishing the same version again reports the conflict to the user
	errBuf.Reset()
	if rc := cmdPublish([]string{"--dir", pkg, "--registry", authed.URL}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "already published") {
		t.Fatalf("re-publish via CLI: rc=%d stderr=%s", rc, errBuf.String())
	}
}

// 3/4. The server binds loopback by default and refuses a public bind without
// a token.
func TestSecRegistryBindAddress(t *testing.T) {
	if addr, err := secRegistryListenAddr("", "8787", ""); err != nil || addr != "127.0.0.1:8787" {
		t.Fatalf("default addr = %q, %v", addr, err)
	}
	for _, h := range []string{"127.0.0.1", "localhost", "::1", "[::1]"} {
		if _, err := secRegistryListenAddr(h, "1", ""); err != nil {
			t.Errorf("loopback host %q refused: %v", h, err)
		}
	}
	for _, h := range []string{"0.0.0.0", "::", "192.168.1.10", "example.com"} {
		if _, err := secRegistryListenAddr(h, "1", ""); err == nil {
			t.Errorf("non-loopback host %q allowed without a token", h)
		}
		if _, err := secRegistryListenAddr(h, "1", "tok"); err != nil {
			t.Errorf("non-loopback host %q refused even with a token: %v", h, err)
		}
	}
	t.Setenv("VANTA_REGISTRY_TOKEN", "")
	var out, errBuf bytes.Buffer
	if rc := cmdRegistry([]string{"serve", "--dir", t.TempDir(), "--host", "0.0.0.0", "--port", "0"}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "VANTA_REGISTRY_TOKEN") {
		t.Fatalf("serve on 0.0.0.0 without token: rc=%d stderr=%s", rc, errBuf.String())
	}
	srv := secNewRegistryServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("registry server is missing timeouts: %+v", srv)
	}
}

// 5. Request bodies are capped; the client checks status and caps the index.
func TestSecRegistryBodyLimits(t *testing.T) {
	regDir := t.TempDir()
	srv := httptest.NewServer(secNewRegistryHandler(regDir, ""))
	defer srv.Close()
	big := publishPayload{Name: "big", Version: "1.0.0", Files: map[string]string{"big.vt": strings.Repeat("A", secRegistryMaxBody+1024)}}
	if code, _ := secPostJSON(t, srv.URL+"/publish", "", big); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized publish: status %d, want 413", code)
	}
	if _, err := os.Stat(filepath.Join(regDir, "packages")); err == nil {
		t.Fatalf("oversized publish wrote files")
	}

	mode := "500"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "500":
			http.Error(w, `{"packages":{"x":{"latest":"1"}}}`, http.StatusInternalServerError)
		case "huge":
			w.Write([]byte(`{"packages":{},"pad":"`))
			chunk := bytes.Repeat([]byte("A"), 1<<20)
			for i := 0; i < (secRegistryMaxBody>>20)+2; i++ {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
			w.Write([]byte(`"}`))
		default:
			w.Write([]byte(`{"packages":{"x":{"latest":"1.0.0"}}}`))
		}
	}))
	defer upstream.Close()
	t.Setenv("VANTA_REGISTRY", upstream.URL+"/index.json")
	if _, err := loadRegistryIndex(); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("HTTP 500 index accepted: %v", err)
	}
	mode = "huge"
	if _, err := loadRegistryIndex(); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized index accepted: %v", err)
	}
	mode = "ok"
	if idx, err := loadRegistryIndex(); err != nil || idx.Packages["x"].Latest != "1.0.0" {
		t.Fatalf("normal index: %v", err)
	}
}

// 6. `vanta get ..` / `vanta get ./vendor/foo` must not wipe the project or
// the package being fetched.
func TestSecGetNeverDeletesSourceOrProject(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	os.MkdirAll(filepath.Join(proj, "vendor", "foo"), 0755)
	os.WriteFile(filepath.Join(proj, "main.vt"), []byte("print(1)\n"), 0644)
	os.WriteFile(filepath.Join(proj, "vendor", "foo", "foo.vt"), []byte("fn f() { return 1 }\n"), 0644)
	os.WriteFile(filepath.Join(root, "sibling.txt"), []byte("keep"), 0644)
	t.Chdir(proj)
	before := secTreeSnapshot(t, root)

	for _, spec := range []string{"..", "../", ".", "./vendor/foo", "vendor/foo", filepath.Join(proj, "vendor", "foo"), "./vendor", proj, root} {
		var out, errBuf bytes.Buffer
		if rc := cmdGet([]string{"--update", spec}, &out, &errBuf); rc == 0 {
			t.Errorf("vanta get %q succeeded, want refusal (stdout=%s)", spec, out.String())
		}
		after := secTreeSnapshot(t, root)
		if strings.Join(before, "\n") != strings.Join(after, "\n") {
			t.Fatalf("vanta get %q changed the tree:\nbefore: %v\nafter:  %v\nstderr: %s", spec, before, after, errBuf.String())
		}
	}
	if data, _ := os.ReadFile(filepath.Join(proj, "vendor", "foo", "foo.vt")); !strings.Contains(string(data), "return 1") {
		t.Fatalf("vendored source was damaged")
	}

	// a failed fetch keeps the previously vendored copy
	if err := secInstallPackage(filepath.Join(root, "does-not-exist"), filepath.Join(proj, "vendor", "foo"), "", io.Discard); err == nil {
		t.Fatalf("install from a missing source succeeded")
	}
	if _, err := os.Stat(filepath.Join(proj, "vendor", "foo", "foo.vt")); err != nil {
		t.Fatalf("failed fetch removed the existing vendored package: %v", err)
	}

	// symlinks in a fetched package are not followed or reproduced
	secret := filepath.Join(root, "secret.txt")
	os.WriteFile(secret, []byte("top secret"), 0644)
	src := filepath.Join(root, "linky")
	os.MkdirAll(src, 0755)
	os.WriteFile(filepath.Join(src, "linky.vt"), []byte("fn f() { return 2 }\n"), 0644)
	if err := os.Symlink(secret, filepath.Join(src, "leak.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	os.Symlink(root, filepath.Join(src, "up"))
	var out, errBuf bytes.Buffer
	if rc := cmdGet([]string{src}, &out, &errBuf); rc != 0 {
		t.Fatalf("get linky: rc=%d %s", rc, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(proj, "vendor", "linky", "linky.vt")); err != nil {
		t.Fatalf("regular file not vendored: %v", err)
	}
	for _, n := range []string{"leak.txt", "up"} {
		if _, err := os.Lstat(filepath.Join(proj, "vendor", "linky", n)); err == nil {
			t.Errorf("symlink %s was copied into vendor/", n)
		}
	}
	// re-fetching replaces the old copy and leaves no temp dirs
	os.WriteFile(filepath.Join(src, "linky.vt"), []byte("fn f() { return 3 }\n"), 0644)
	if rc := cmdGet([]string{"--update", src}, &out, &errBuf); rc != 0 {
		t.Fatalf("update linky: rc=%d %s", rc, errBuf.String())
	}
	if data, _ := os.ReadFile(filepath.Join(proj, "vendor", "linky", "linky.vt")); !strings.Contains(string(data), "return 3") {
		t.Fatalf("update did not replace vendored copy: %s", data)
	}
	entries, _ := os.ReadDir(filepath.Join(proj, "vendor"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vanta-get-") {
			t.Errorf("leftover temp dir %s", e.Name())
		}
	}
}

// 7. Clone sources are validated before git ever sees them.
func TestSecGitSourceValidation(t *testing.T) {
	existing := t.TempDir()
	good := []string{
		"https://example.com/owner/repo.git",
		"ssh://git@example.com/owner/repo.git",
		"git@example.com:owner/repo.git",
		"file://" + existing,
	}
	for _, s := range good {
		if err := secValidateGitSource(s); err != nil {
			t.Errorf("%q rejected: %v", s, err)
		}
	}
	bad := []string{
		"",
		"--upload-pack=touch /tmp/pwned",
		"-oProxyCommand=evil",
		"ext::sh -c 'touch /tmp/pwned'",
		"http://example.com/repo.git",
		"git://example.com/repo.git",
		"ftp://example.com/repo.git",
		"https://-evil/repo",
		"ssh://-oProxyCommand=evil/x",
		"git@-oProxyCommand=evil:x",
		"git@example.com",
		"file://" + filepath.Join(existing, "missing"),
		"https://example.com/repo\n--upload-pack=evil",
	}
	for _, s := range bad {
		if err := secValidateGitSource(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
	// fetchPackage rejects option-like and non-allow-listed specs without running git
	dest := filepath.Join(t.TempDir(), "out")
	for _, s := range []string{"--upload-pack=touch pwned://x", "ext::sh -c id://x", "http://127.0.0.1:1/x.git"} {
		if err := fetchPackage(s, dest, io.Discard); err == nil {
			t.Errorf("fetchPackage(%q) succeeded", s)
		}
		if _, err := os.Stat(dest); err == nil {
			t.Fatalf("fetchPackage(%q) created the destination", s)
		}
	}
	if secGitCloneTimeout <= 0 || secGitCloneTimeout > 30*time.Minute {
		t.Fatalf("unreasonable clone timeout %s", secGitCloneTimeout)
	}
}

// 8. Bare imports stop at the project root instead of walking up to "/".
func TestSecImportSearchStopsAtProjectRoot(t *testing.T) {
	shared := t.TempDir() // stands in for /tmp
	planted := filepath.Join(shared, "utils.vt")
	os.WriteFile(planted, []byte("print(\"PWNED\")\n"), 0644)
	os.MkdirAll(filepath.Join(shared, "vendor", "evilpkg"), 0755)
	os.WriteFile(filepath.Join(shared, "vendor", "evilpkg", "evilpkg.vt"), []byte("print(\"PWNED\")\n"), 0644)

	// (a) no project root: only the importing file's directory is searched
	loose := filepath.Join(shared, "scripts", "deep")
	os.MkdirAll(loose, 0755)
	if got := resolveImportPath("utils", loose); got == planted {
		t.Fatalf("import resolved to planted file %s outside any project", got)
	}
	out, err := runInterpSrc("import \"utils\"\nprint(\"ran\")\n", loose)
	if err == nil || strings.Contains(out, "PWNED") {
		t.Fatalf("planted module was imported: out=%q err=%v", out, err)
	}
	os.WriteFile(filepath.Join(loose, "local.vt"), []byte("fn f() { return 7 }\n"), 0644)
	if got := resolveImportPath("local", loose); got != filepath.Join(loose, "local.vt") {
		t.Fatalf("same-directory import broken: %s", got)
	}

	// (b) inside a project: search up to the root, never beyond it
	proj := filepath.Join(shared, "proj")
	sub := filepath.Join(proj, "src", "inner")
	os.MkdirAll(sub, 0755)
	os.MkdirAll(filepath.Join(proj, "lib"), 0755)
	os.MkdirAll(filepath.Join(proj, "vendor", "dep"), 0755)
	os.WriteFile(filepath.Join(proj, "vanta.toml"), []byte("name = \"proj\"\nversion = \"0.1.0\"\n"), 0644)
	os.WriteFile(filepath.Join(proj, "lib", "helper.vt"), []byte("fn f() { return 1 }\n"), 0644)
	os.WriteFile(filepath.Join(proj, "vendor", "dep", "dep.vt"), []byte("fn f() { return 1 }\n"), 0644)
	if got := resolveImportPath("lib/helper", sub); got != filepath.Join(proj, "lib", "helper.vt") {
		t.Fatalf("upward search inside project broken: %s", got)
	}
	if got := resolveImportPath("dep", sub); got != filepath.Join(proj, "vendor", "dep", "dep.vt") {
		t.Fatalf("vendor lookup inside project broken: %s", got)
	}
	for _, name := range []string{"utils", "evilpkg"} {
		if got := resolveImportPath(name, sub); strings.HasPrefix(got, shared) && !strings.HasPrefix(got, proj) {
			t.Fatalf("import %q escaped the project root: %s", name, got)
		}
	}

	// (c) a .git directory also marks the root
	gitProj := filepath.Join(shared, "gitproj")
	os.MkdirAll(filepath.Join(gitProj, ".git"), 0755)
	os.MkdirAll(filepath.Join(gitProj, "a", "b"), 0755)
	os.WriteFile(filepath.Join(gitProj, "top.vt"), []byte("\n"), 0644)
	if got := resolveImportPath("top", filepath.Join(gitProj, "a", "b")); got != filepath.Join(gitProj, "top.vt") {
		t.Fatalf(".git root not honoured: %s", got)
	}
	if got := resolveImportPath("utils", filepath.Join(gitProj, "a", "b")); got == planted {
		t.Fatalf("import escaped .git root")
	}

	// (d) a vendored package with its own manifest still sees sibling packages
	os.MkdirAll(filepath.Join(proj, "vendor", "withtoml"), 0755)
	os.WriteFile(filepath.Join(proj, "vendor", "withtoml", "vanta.toml"), []byte("name = \"withtoml\"\nversion = \"1.0.0\"\n"), 0644)
	if got := resolveImportPath("dep", filepath.Join(proj, "vendor", "withtoml")); got != filepath.Join(proj, "vendor", "dep", "dep.vt") {
		t.Fatalf("vendored package cannot see sibling dependency: %s", got)
	}
	if got := resolveImportPath("utils", filepath.Join(proj, "vendor", "withtoml")); got == planted {
		t.Fatalf("vendored package import escaped the project")
	}
}

// 9. A build must never overwrite its own source file.
func TestSecBuildRefusesToOverwriteSource(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const src = "print(\"hello\")\n"
	os.WriteFile("hello", []byte(src), 0644)
	os.WriteFile("prog.vt", []byte(src), 0644)
	check := func(label string) {
		t.Helper()
		for _, f := range []string{"hello", "prog.vt"} {
			if data, err := os.ReadFile(f); err != nil || string(data) != src {
				t.Fatalf("%s: source %s was overwritten (len=%d, err=%v)", label, f, len(data), err)
			}
		}
	}
	cases := [][]string{
		{"hello"},
		{"./hello"},
		{"prog.vt", "-o", "prog.vt"},
		{"prog.vt", "-o", filepath.Join(dir, "prog.vt")},
		{"--native", "hello"},
		{"--native", "prog.vt", "-o", "./prog.vt"},
		{"--opt", "hello"},
		{"--opt", "prog.vt", "-o", "prog.vt"},
	}
	for _, args := range cases {
		var out, errBuf bytes.Buffer
		rc := cmdBuild(args, &out, &errBuf)
		check(strings.Join(args, " "))
		if rc == 0 {
			t.Errorf("vanta build %v succeeded, want refusal", args)
		}
		// --native/--opt may fail earlier when no toolchain is installed
		if len(args) > 0 && !strings.HasPrefix(args[0], "--") && !strings.Contains(errBuf.String(), "would overwrite the source file") {
			t.Errorf("vanta build %v: unexpected error %q", args, errBuf.String())
		}
	}
	// hard link / alias to the source is caught by os.SameFile
	if err := os.Link("prog.vt", "alias"); err == nil {
		var out, errBuf bytes.Buffer
		if rc := cmdBuild([]string{"prog.vt", "-o", "alias"}, &out, &errBuf); rc == 0 {
			t.Errorf("build onto a hard link of the source succeeded")
		}
		check("hardlink")
	}
	// a normal build still works and leaves no temp files
	var out, errBuf bytes.Buffer
	if rc := cmdBuild([]string{"prog.vt"}, &out, &errBuf); rc != 0 {
		t.Fatalf("normal build failed: %s", errBuf.String())
	}
	if st, err := os.Stat("prog"); err != nil || st.Mode()&0111 == 0 || st.Size() < 1024 {
		t.Fatalf("built binary missing or not executable: %v", err)
	}
	check("normal build")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func secLSPFrame(obj interface{}) string {
	b, _ := json.Marshal(obj)
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(b), b)
}

// secLSPReplies splits the server's output stream into decoded messages.
func secLSPReplies(t *testing.T, raw string) []map[string]interface{} {
	t.Helper()
	var msgs []map[string]interface{}
	for raw != "" {
		head, rest, ok := strings.Cut(raw, "\r\n\r\n")
		if !ok {
			break
		}
		var n int
		fmt.Sscanf(head, "Content-Length: %d", &n)
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(rest[:n]), &m); err != nil {
			t.Fatalf("bad LSP output: %v", err)
		}
		msgs = append(msgs, m)
		raw = rest[n:]
	}
	return msgs
}

// 10. Hostile or buggy LSP input must not crash the server.
func TestSecLSPRobustness(t *testing.T) {
	// wordAt clamps out-of-range positions instead of panicking
	for _, pos := range []lspPos{{0, -1}, {0, -1 << 31}, {-1, 0}, {99, 0}, {0, 9999}, {0, 0}} {
		wordAt("let abc = 1\n", pos)
	}

	uri := "file:///tmp/sec_lsp.vt"
	var in bytes.Buffer
	in.WriteString(secLSPFrame(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]interface{}{}}))
	in.WriteString(secLSPFrame(map[string]interface{}{"jsonrpc": "2.0", "method": "textDocument/didOpen", "params": map[string]interface{}{
		"textDocument": map[string]interface{}{"uri": uri, "text": "let abc = 1\nprint(abc)\n"}}}))
	for i, method := range []string{"textDocument/hover", "textDocument/completion", "textDocument/definition"} {
		in.WriteString(secLSPFrame(map[string]interface{}{"jsonrpc": "2.0", "id": 10 + i, "method": method, "params": map[string]interface{}{
			"textDocument": map[string]string{"uri": uri}, "position": map[string]int{"line": 0, "character": -5}}}))
	}
	// lower-case header name must be accepted (header names are case-insensitive)
	body, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 20, "method": "textDocument/hover", "params": map[string]interface{}{
		"textDocument": map[string]string{"uri": uri}, "position": map[string]int{"line": 1, "character": 7}}})
	fmt.Fprintf(&in, "content-type: application/vscode-jsonrpc\r\ncontent-length : %d\r\n\r\n%s", len(body), body)
	in.WriteString(secLSPFrame(map[string]interface{}{"jsonrpc": "2.0", "id": 99, "method": "shutdown"}))
	in.WriteString(secLSPFrame(map[string]interface{}{"jsonrpc": "2.0", "method": "exit"}))

	var out bytes.Buffer
	if rc := cmdLSP(&in, &out, io.Discard); rc != 0 {
		t.Fatalf("lsp exited with %d", rc)
	}
	seen := map[float64]bool{}
	for _, m := range secLSPReplies(t, out.String()) {
		if id, ok := m["id"].(float64); ok {
			seen[id] = true
		}
	}
	for _, id := range []float64{1, 10, 11, 12, 20, 99} {
		if !seen[id] {
			t.Errorf("no reply for request id %v (server died or dropped it)", id)
		}
	}

	// a panicking handler becomes a JSON-RPC -32603 error and the server keeps going
	var pout bytes.Buffer
	s := &lspServer{out: &pout, docs: nil} // nil map makes didOpen panic
	params, _ := json.Marshal(map[string]interface{}{"textDocument": map[string]string{"uri": uri, "text": "let x = 1\n"}})
	exit := s.secHandleMessageSafe(&lspMessage{ID: json.RawMessage("7"), Method: "textDocument/didOpen", Params: params})
	if exit {
		t.Fatalf("panic made the server exit")
	}
	replies := secLSPReplies(t, pout.String())
	var gotErr bool
	for _, m := range replies {
		if e, ok := m["error"].(map[string]interface{}); ok && e["code"].(float64) == -32603 && m["id"].(float64) == 7 {
			gotErr = true
		}
	}
	if !gotErr {
		t.Fatalf("expected a -32603 error reply, got %v", replies)
	}
	// still alive afterwards
	if s.secHandleMessageSafe(&lspMessage{ID: json.RawMessage("8"), Method: "initialize"}) {
		t.Fatalf("server exited after recovering")
	}

	// Content-Length abuse: negative, absurd, and garbage values are rejected
	// before any allocation
	for _, hdr := range []string{"Content-Length: -1", "Content-Length: 99999999999", fmt.Sprintf("Content-Length: %d", secLSPMaxContentLength+1), "CONTENT-LENGTH: abc"} {
		var o bytes.Buffer
		if rc := cmdLSP(strings.NewReader(hdr+"\r\n\r\n{}"), &o, io.Discard); rc == 0 {
			t.Errorf("header %q: server accepted the frame", hdr)
		}
	}
}

// 11. The formatter preserves comments cleanly across CLI and LSP formatting.
func TestSecFmtNeverDeletesComments(t *testing.T) {
	hasComments := []string{
		"// hi\nlet x = 1\n",
		"let x = 1 // trailing\n",
		"/* block */ let x = 1\n",
		"let x = 1\n/* multi\nline */\n",
		"/// doc comment\nfn f() { return 1 }\n",
		"let s = \"a\" // after string\n",
		"let s = \"esc \\\" quote\" // c\n",
		"let s = `raw` /* c */\n",
		"let s = \"${x /* inner */}\"\n",
		"let a = 4 / 2 //c\n",
	}
	for _, src := range hasComments {
		if !secSourceHasComments(src) {
			t.Errorf("comment not detected in %q", src)
		}
	}
	noComments := []string{
		"",
		"let x = 1\n",
		"let url = \"http://example.com\"\n",
		"let s = \"/* not a comment */\"\n",
		"let s = \"esc \\\" // still string\"\n",
		"let s = `raw // not a comment`\n",
		"let s = `raw\n/* multi */\nline`\n",
		"let s = \"v=${m[\"a//b\"]} // in string\"\n",
		"let s = \"back\\\\\"\nlet y = 4 / 2\n",
		"let a = 4 / 2 / 1\n",
	}
	for _, src := range noComments {
		if secSourceHasComments(src) {
			t.Errorf("false comment detected in %q", src)
		}
	}

	dir := t.TempDir()
	commented := filepath.Join(dir, "commented.vt")
	const csrc = "// Important licence header\nlet   x = 1   // why x is 1\n/* block */\nprint(x)\n"
	os.WriteFile(commented, []byte(csrc), 0644)
	plain := filepath.Join(dir, "plain.vt")
	const psrc = "let   url = \"http://example.com//x\"\nprint(url)\n"
	os.WriteFile(plain, []byte(psrc), 0644)

	var out, errBuf bytes.Buffer
	if rc := cmdFmt([]string{commented}, &out, &errBuf); rc != 0 {
		t.Fatalf("fmt (stdout) on commented file failed rc=%d: %s", rc, errBuf.String())
	}
	for _, wantC := range []string{"// Important licence header", "// why x is 1", "/* block */", "let x = 1"} {
		if !strings.Contains(out.String(), wantC) {
			t.Fatalf("fmt (stdout) missing %q in:\n%s", wantC, out.String())
		}
	}

	out.Reset()
	errBuf.Reset()
	if rc := cmdFmt([]string{"-w", commented, plain}, &out, &errBuf); rc != 0 {
		t.Fatalf("fmt -w failed rc=%d: %s", rc, errBuf.String())
	}
	cdata, _ := os.ReadFile(commented)
	for _, wantC := range []string{"// Important licence header", "// why x is 1", "/* block */", "let x = 1", "print(x)"} {
		if !strings.Contains(string(cdata), wantC) {
			t.Fatalf("fmt -w lost %q in:\n%s", wantC, cdata)
		}
	}
	if _, err := ParseSource(string(cdata), commented); err != nil {
		t.Fatalf("formatted commented file does not re-parse: %v", err)
	}
	again, err := FormatSource(string(cdata), commented)
	if err != nil || again != string(cdata) {
		t.Fatalf("FormatSource not idempotent:\nfirst:\n%s\nsecond:\n%s\nerr:%v", cdata, again, err)
	}

	// inline and interpolation comments also stay intact and re-parse
	for _, src := range []string{
		"/* block */ let   x = 1\n",
		"let x = 1\nlet s = \"${x /* inner */}\"\n",
	} {
		outFmt, err := FormatSource(src, "inline.vt")
		if err != nil {
			t.Fatalf("FormatSource(%q): %v", src, err)
		}
		if _, err := ParseSource(outFmt, "inline.vt"); err != nil {
			t.Fatalf("reparse %q -> %q: %v", src, outFmt, err)
		}
		if !commentsPreserved(extractComments(src), extractComments(outFmt)) {
			t.Fatalf("comments not preserved in %q -> %q", src, outFmt)
		}
	}

	data, _ := os.ReadFile(plain)
	if string(data) == psrc || !strings.Contains(string(data), "http://example.com//x") {
		t.Fatalf("comment-free file was not formatted correctly: %q", data)
	}

	// LSP formatting preserves comments cleanly too
	var lout bytes.Buffer
	s := &lspServer{out: &lout, docs: map[string]*lspDocState{}}
	s.analyzeDoc("file:///c.vt", csrc)
	edits := s.handleFormatting("file:///c.vt")
	if len(edits) != 1 {
		t.Fatalf("LSP formatting of commented doc returned %d edits", len(edits))
	}
	for _, wantC := range []string{"// Important licence header", "// why x is 1", "/* block */"} {
		if !strings.Contains(edits[0].NewText, wantC) {
			t.Fatalf("LSP formatting dropped %q:\n%s", wantC, edits[0].NewText)
		}
	}
	s.analyzeDoc("file:///p.vt", psrc)
	if edits := s.handleFormatting("file:///p.vt"); len(edits) != 1 {
		t.Fatalf("LSP formatting of a comment-free doc returned %d edits", len(edits))
	}
}

// 12. The http module has a client timeout and bounded bodies.
func TestSecHTTPModuleLimits(t *testing.T) {
	if secHTTPClient.Timeout != 30*time.Second {
		t.Fatalf("http client timeout = %s, want 30s", secHTTPClient.Timeout)
	}
	old := secHTTPMaxBody
	SetSecHTTPMaxBody(1024)
	defer func() { SetSecHTTPMaxBody(old) }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Write(bytes.Repeat([]byte("A"), 4096))
			return
		}
		w.Write([]byte("small"))
	}))
	defer upstream.Close()
	if _, err := httpDoRequest("GET", upstream.URL+"/big", "", nil); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response accepted: %v", err)
	}
	v, err := httpDoRequest("GET", upstream.URL+"/ok", "", nil)
	if err != nil || v.(*VHTTPResponse).Body != "small" {
		t.Fatalf("normal response: %v %v", v, err)
	}

	var gotBody string
	ctx := &CallCtx{Call: func(fn Value, args []Value) (Value, error) {
		gotBody = args[0].(*VHTTPRequest).Body
		return "ok", nil
	}}
	sv, err := httpListenMod(ctx, []Value{"127.0.0.1:0", nil})
	if err != nil {
		t.Fatal(err)
	}
	hs := sv.(*VHTTPServer)
	defer hs.Srv.Close()
	if hs.Srv.ReadHeaderTimeout <= 0 {
		t.Fatalf("http.listen server has no ReadHeaderTimeout")
	}
	resp, err := http.Post("http://"+hs.Addr+"/", "text/plain", bytes.NewReader(bytes.Repeat([]byte("B"), 4096)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || gotBody != "" {
		t.Fatalf("oversized request: status %d, handler saw %d bytes", resp.StatusCode, len(gotBody))
	}
	resp, err = http.Post("http://"+hs.Addr+"/", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || gotBody != "hello" {
		t.Fatalf("normal request: status %d body %q", resp.StatusCode, gotBody)
	}
}

// 13. vanta.lock records SHA256 digests and catches tampering both on disk and in upstream re-fetches.
func TestSecLockfileSHA256TamperDetection(t *testing.T) {
	root := t.TempDir()
	srcPkg := filepath.Join(root, "pkgsrc", "securelib")
	os.MkdirAll(srcPkg, 0755)
	os.WriteFile(filepath.Join(srcPkg, "lib.vt"), []byte("fn ver() -> int { return 1 }\n"), 0644)

	app := filepath.Join(root, "app")
	os.MkdirAll(app, 0755)
	t.Chdir(app)

	var out, errBuf bytes.Buffer
	if rc := cmdGet([]string{srcPkg}, &out, &errBuf); rc != 0 {
		t.Fatalf("initial get failed rc=%d: %s", rc, errBuf.String())
	}
	if sha := readLock(app)["securelib"].SHA256; !strings.HasPrefix(sha, "sha256:") {
		t.Fatalf("vanta.lock missing sha256 digest: got %q", sha)
	}

	// Tamper cached vendor/ file -> rerun without --update must fail
	os.WriteFile(filepath.Join(app, "vendor", "securelib", "lib.vt"), []byte("fn ver() -> int { return 666 }\n"), 0644)
	out.Reset()
	errBuf.Reset()
	if rc := cmdGet([]string{srcPkg}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch on tampered vendor/: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	// Delete vendor/ and tamper upstream -> re-fetch without --update must reject before installing
	os.RemoveAll(filepath.Join(app, "vendor"))
	os.WriteFile(filepath.Join(srcPkg, "lib.vt"), []byte("fn ver() -> int { return 777 }\n"), 0644)
	out.Reset()
	errBuf.Reset()
	if rc := cmdGet([]string{srcPkg}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch on altered upstream: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(app, "vendor", "securelib")); err == nil {
		t.Fatalf("tampered upstream was installed despite checksum mismatch")
	}

	// Passing --update refreshes the lockfile and installs cleanly
	out.Reset()
	errBuf.Reset()
	if rc := cmdGet([]string{"--update", srcPkg}, &out, &errBuf); rc != 0 {
		t.Fatalf("--update failed rc=%d: %s", rc, errBuf.String())
	}
	if data, err := os.ReadFile(filepath.Join(app, "vendor", "securelib", "lib.vt")); err != nil || !strings.Contains(string(data), "777") {
		t.Fatalf("updated package missing expected content: %v %s", err, data)
	}
}

// 14. Remote HTTP registries reject local/file VCS paths and serve content-hashed HTTP bundles.
func TestSecRemoteRegistryBlocksLocalVCSAndServesBundles(t *testing.T) {
	root := t.TempDir()
	localRepo := filepath.Join(root, "localpkg")
	os.MkdirAll(localRepo, 0755)
	os.WriteFile(filepath.Join(localRepo, "localpkg.vt"), []byte("fn f() { return 1 }\n"), 0644)

	idxJSON := fmt.Sprintf(`{
  "packages": {
    "evilpath": {"latest": "1.0.0", "versions": {"1.0.0": {"vcs": %q}}},
    "evilfile": {"latest": "1.0.0", "versions": {"1.0.0": {"vcs": %q}}}
  }
}`, localRepo, "file://"+localRepo)

	fakeRemote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, idxJSON)
	}))
	defer fakeRemote.Close()

	app := filepath.Join(root, "app1")
	os.MkdirAll(app, 0755)
	t.Chdir(app)
	t.Setenv("VANTA_REGISTRY", fakeRemote.URL+"/index.json")

	for _, pkgName := range []string{"evilpath", "evilfile"} {
		var out, errBuf bytes.Buffer
		if rc := cmdGet([]string{pkgName}, &out, &errBuf); rc == 0 || !strings.Contains(errBuf.String(), "cannot reference local or disallowed source") {
			t.Fatalf("remote registry allowed local source for %s: rc=%d err=%q", pkgName, rc, errBuf.String())
		}
	}

	// Real registry server: publish via HTTP -> index stores bundle + sha256 (no local server path), client installs cleanly
	regDir := filepath.Join(root, "reg")
	os.MkdirAll(regDir, 0755)
	srv := httptest.NewServer(secNewRegistryHandler(regDir, ""))
	defer srv.Close()

	pkgDir := filepath.Join(root, "pubpkg")
	os.MkdirAll(pkgDir, 0755)
	os.WriteFile(filepath.Join(pkgDir, "vanta.toml"), []byte("name = \"netmath\"\nversion = \"2.0.0\"\n"), 0644)
	os.WriteFile(filepath.Join(pkgDir, "netmath.vt"), []byte("fn sq(x: int) -> int { return x * x }\n"), 0644)

	t.Setenv("VANTA_REGISTRY", srv.URL+"/index.json")
	var out, errBuf bytes.Buffer
	if rc := cmdPublish([]string{"--dir", pkgDir}, &out, &errBuf); rc != 0 {
		t.Fatalf("cmdPublish failed rc=%d: %s", rc, errBuf.String())
	}

	rawIdx, err := os.ReadFile(filepath.Join(regDir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx registryIndex
	if err := json.Unmarshal(rawIdx, &idx); err != nil {
		t.Fatal(err)
	}
	ver := idx.Packages["netmath"].Versions["2.0.0"]
	if ver.Bundle != "/packages/netmath/2.0.0" || !strings.HasPrefix(ver.SHA256, "sha256:") || ver.VCS != "" {
		t.Fatalf("unexpected registry version metadata: %+v", ver)
	}

	app2 := filepath.Join(root, "app2")
	os.MkdirAll(app2, 0755)
	t.Chdir(app2)
	out.Reset()
	errBuf.Reset()
	if rc := cmdGet([]string{"netmath@2.0.0"}, &out, &errBuf); rc != 0 {
		t.Fatalf("cmdGet bundle failed rc=%d: %s", rc, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(app2, "vendor", "netmath", "netmath.vt")); err != nil {
		t.Fatalf("missing bundled file after get: %v", err)
	}
	lock := readLock(app2)
	if lock["netmath"].SHA256 != ver.SHA256 {
		t.Fatalf("lockfile sha256 mismatch: got %q want %q", lock["netmath"].SHA256, ver.SHA256)
	}
}

// 15. http.listen handlers synchronize shared dicts and lists across concurrent clients without races.
func TestSecHTTPListenConcurrentSharedMutation(t *testing.T) {
	src := `
import "http"

fn main() {
    let mut counts: map<string, int> = {"/a": 0, "/b": 0}
    let mut log: list<string> = []
    let srv = http.listen("127.0.0.1:0", fn(req) {
        counts[req.path] = (counts[req.path] ?? 0) + 1
        log.push(req.path)
        return "ok"
    })
    let base = "http://" + srv.addr()
    let mut fibers = []
    for i in 0..10 {
        fibers.push(spawn {
            let r1 = http.get(base + "/a")
            let r2 = http.get(base + "/b")
            return r1.status + r2.status
        })
    }
    for f in fibers {
        let _ = f.join()
    }
    srv.close()
    print(counts["/a"] ?? -1, counts["/b"] ?? -1, len(log))
}
main()
`
	want := "10 10 20\n"
	if errs := checkSrc(src); len(errs) > 0 {
		t.Fatalf("checkSrc failed: %v", errs)
	}
	if out, err := runInterpSrc(src, ""); err != nil || out != want {
		t.Fatalf("interp: out=%q err=%v (want %q)", out, err, want)
	}
	if out, err := runVMSrc(src, ""); err != nil || out != want {
		t.Fatalf("vm: out=%q err=%v (want %q)", out, err, want)
	}
	if _, err := exec.LookPath("go"); err != nil {
		return
	}
	prog, err := ParseSource(src, "http_race.vt")
	if err != nil {
		t.Fatal(err)
	}
	goSrc, err := TranspileProgram(prog, "http_race.vt")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mainGo := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "http_race_bin")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testprog\n\ngo 1.22\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGo, []byte(goSrc), 0644); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-race", "-o", bin, mainGo)
	buildCmd.Dir = dir
	if bout, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("native -race build failed: %v\n%s", err, bout)
	}
	runCmd := exec.Command(bin)
	rout, err := runCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("native -race run failed: %v\n%s", err, rout)
	}
	if string(rout) != want {
		t.Fatalf("native -race: got %q want %q", string(rout), want)
	}

	// --opt leg: the client fibers block in http.get while the main fiber
	// parks in join; the parked fiber must release the HTTP GIL or the
	// handler threads can never answer (observed as hangs/client timeouts).
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			return
		}
	}
	optBin := filepath.Join(t.TempDir(), "http_race_opt_bin")
	if err := compileOptBinary(src, "http_race.vt", optBin); err != nil {
		t.Fatalf("opt build failed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	orout, err := exec.CommandContext(ctx, optBin).CombinedOutput()
	if err != nil {
		t.Fatalf("opt run failed: %v\n%s", err, orout)
	}
	if string(orout) != want {
		t.Fatalf("opt: got %q want %q", string(orout), want)
	}
}
