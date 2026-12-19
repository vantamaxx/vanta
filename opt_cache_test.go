// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const optCacheTestSrc = "fn add(a: int, b: int) -> int {\n    return a + b\n}\nprint(add(19, 23))\n"

func optCacheRealCC(t *testing.T) string {
	t.Helper()
	if cc, err := exec.LookPath("clang"); err == nil {
		return cc
	}
	if cc, err := exec.LookPath("cc"); err == nil {
		return cc
	}
	t.Skip("no C compiler in PATH")
	return ""
}

// optCacheFakeCompilerDir creates clang/cc shims that answer --version
// exactly like the real compiler (same cache key) but fail every real
// compilation. A build that succeeds with these shims first on PATH
// provably served its artifact from the cache without invoking a compiler.
func optCacheFakeCompilerDir(t *testing.T, realCC string) string {
	t.Helper()
	out, err := exec.Command(realCC, "--version").Output()
	if err != nil {
		t.Fatalf("real compiler --version: %v", err)
	}
	first := string(out)
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	quoted := "'" + strings.ReplaceAll(first, "'", `'\''`) + "'"
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then printf '%s\\n' " + quoted + "; exit 0; fi\n" +
		"echo fake-compiler-should-not-build >&2\nexit 42\n"
	dir := t.TempDir()
	for _, name := range []string{"clang", "cc"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func optCacheRun(t *testing.T, bin string) string {
	t.Helper()
	out, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("running %s: %v", bin, err)
	}
	if string(out) != "42\n" {
		t.Fatalf("output: got %q, want %q", out, "42\n")
	}
	return string(out)
}

func TestOptCacheHitSkipsCompiler(t *testing.T) {
	realCC := optCacheRealCC(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "")
	dir := t.TempDir()

	bin1 := filepath.Join(dir, "prog1")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin1); err != nil {
		t.Fatalf("cold compile failed: %v", err)
	}
	optCacheRun(t, bin1)

	// Exactly one artifact + sidecar should now be cached.
	ents, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("cache dir: %v", err)
	}
	nArt := 0
	for _, e := range ents {
		if isOptCacheKeyName(e.Name()) {
			nArt++
		}
	}
	if nArt != 1 {
		t.Fatalf("want 1 cached artifact, got %d (%v entries)", nArt, len(ents))
	}

	// Second build with a compiler that cannot compile: must hit cache.
	t.Setenv("PATH", optCacheFakeCompilerDir(t, realCC))
	bin2 := filepath.Join(dir, "prog2")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin2); err != nil {
		t.Fatalf("warm build failed (compiler must be skipped on cache hit): %v", err)
	}
	optCacheRun(t, bin2)

	b1, _ := os.ReadFile(bin1)
	b2, _ := os.ReadFile(bin2)
	if !bytes.Equal(b1, b2) {
		t.Fatalf("warm output not byte-identical to cold output (%d vs %d bytes)", len(b1), len(b2))
	}
	if st, err := os.Stat(bin2); err != nil || st.Mode()&0111 == 0 {
		t.Fatalf("cached executable not executable: %v %v", st, err)
	}
}

func TestOptCacheCorruptFallsBack(t *testing.T) {
	optCacheRealCC(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "")
	dir := t.TempDir()

	bin1 := filepath.Join(dir, "prog1")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin1); err != nil {
		t.Fatalf("cold compile failed: %v", err)
	}
	ents, _ := os.ReadDir(cacheDir)
	var key string
	for _, e := range ents {
		if isOptCacheKeyName(e.Name()) {
			key = e.Name()
		}
	}
	if key == "" {
		t.Fatal("no cache entry after cold build")
	}

	// Corrupt the artifact: hash mismatch must be treated as a miss.
	if err := os.WriteFile(filepath.Join(cacheDir, key), []byte("GARBAGE"), 0644); err != nil {
		t.Fatal(err)
	}
	bin2 := filepath.Join(dir, "prog2")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin2); err != nil {
		t.Fatalf("build after corruption failed: %v", err)
	}
	optCacheRun(t, bin2)
	if _, ok := optCacheLookup(cacheDir, key); !ok {
		t.Fatal("cache entry not repaired after corrupt fallback")
	}

	// Missing sidecar: also a miss, still builds correctly.
	if err := os.Remove(filepath.Join(cacheDir, key+".sha256")); err != nil {
		t.Fatal(err)
	}
	bin3 := filepath.Join(dir, "prog3")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin3); err != nil {
		t.Fatalf("build after sidecar loss failed: %v", err)
	}
	optCacheRun(t, bin3)
}

func TestOptCacheDisabled(t *testing.T) {
	optCacheRealCC(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "1")
	dir := t.TempDir()

	bin := filepath.Join(dir, "prog")
	if err := compileOptBinary(optCacheTestSrc, "test.vt", bin); err != nil {
		t.Fatalf("compile with VANTA_NO_CACHE=1 failed: %v", err)
	}
	optCacheRun(t, bin)
	if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf("cache dir created despite VANTA_NO_CACHE=1 (stat err=%v)", err)
	}
}

func TestOptCacheLibHitWritesHeader(t *testing.T) {
	realCC := optCacheRealCC(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "")
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "vmath.vt")
	src := "fn add_mul(a: int, b: int, c: int) -> int {\n    return (a + b) * c\n}\n"
	if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	lib1 := filepath.Join(dir, "libvmath.a")
	var out, errBuf bytes.Buffer
	if rc := cmdBuild([]string{"--opt", "--lib", srcFile, "-o", lib1}, &out, &errBuf); rc != 0 {
		t.Fatalf("cold --lib build failed (%d): %s", rc, errBuf.String())
	}

	t.Setenv("PATH", optCacheFakeCompilerDir(t, realCC))
	sub := filepath.Join(dir, "sub")
	os.MkdirAll(sub, 0755)
	lib2 := filepath.Join(sub, "libvmath.a")
	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{"--opt", "--lib", srcFile, "-o", lib2}, &out, &errBuf); rc != 0 {
		t.Fatalf("warm --lib build failed (%d): %s", rc, errBuf.String())
	}
	hdr, err := os.ReadFile(filepath.Join(sub, "libvmath.h"))
	if err != nil {
		t.Fatalf("header not written on cache hit: %v", err)
	}
	if !strings.Contains(string(hdr), "vanta_add_mul") {
		t.Fatalf("header on cache hit is wrong: %q", hdr)
	}
	b1, _ := os.ReadFile(lib1)
	b2, _ := os.ReadFile(lib2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("warm --lib artifact differs from cold artifact")
	}
}

func TestOptCacheKeySensitivity(t *testing.T) {
	base := optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 17", nil, nil)
	cases := []struct {
		name string
		key  string
	}{
		{"same inputs", base},
		{"diff cSrc", optCacheKey("int main(void){return 1;}", "", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 17", nil, nil)},
		{"diff cc version", optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 18", nil, nil)},
		{"diff kind", optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "lib-static", "/usr/bin/clang", "clang version 17", nil, nil)},
		{"diff debug", optCacheKey("int main(void){return 0;}", "", optBuildOpts{Debug: true}, "exe", "/usr/bin/clang", "clang version 17", nil, nil)},
		{"diff ldflags", optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 17", nil, []string{"-lm"})},
		{"diff hdr", optCacheKey("int main(void){return 0;}", "// h", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 17", nil, nil)},
	}
	for _, tc := range cases[1:] {
		if tc.key == base {
			t.Errorf("%s: key unexpectedly unchanged", tc.name)
		}
	}
	if cases[0].key != base {
		t.Error("identical inputs must produce identical keys")
	}
	// Same compiler basename/version under a different install path hits.
	otherPath := optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", "/opt/homebrew/bin/clang", "clang version 17", nil, nil)
	if otherPath != base {
		t.Error("same basename+version at different path should share a key")
	}
}

func TestOptCacheEvictOldestFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	keys := []string{
		strings.Repeat("a", 64),
		strings.Repeat("b", 64),
		strings.Repeat("c", 64),
	}
	for i, k := range keys {
		p := filepath.Join(dir, k)
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), 100), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p+".sha256", []byte("deadbeef\n"), 0644); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(time.Duration(i) * time.Hour)
		os.Chtimes(p, mt, mt)
		os.Chtimes(p+".sha256", mt, mt)
	}
	// Foreign file must be left alone and not counted.
	os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("hi"), 0644)

	optCacheEvict(dir, 150) // total managed = 3*109=327; keep newest only
	for _, k := range keys[:2] {
		if _, err := os.Stat(filepath.Join(dir, k)); !os.IsNotExist(err) {
			t.Errorf("oldest entry %s... not evicted", k[:4])
		}
		if _, err := os.Stat(filepath.Join(dir, k+".sha256")); !os.IsNotExist(err) {
			t.Errorf("oldest sidecar %s... not evicted", k[:4])
		}
	}
	if _, err := os.Stat(filepath.Join(dir, keys[2])); err != nil {
		t.Error("newest entry must survive eviction")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Error("foreign file must survive eviction")
	}
}

func TestOptCacheConcurrentBuilds(t *testing.T) {
	optCacheRealCC(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "")
	dir := t.TempDir()

	const n = 4
	bins := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		bins[i] = filepath.Join(dir, fmt.Sprintf("prog%d", i))
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = compileOptBinary(optCacheTestSrc, "test.vt", bins[i])
		}(i)
	}
	wg.Wait()
	var ref []byte
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent build %d failed: %v", i, errs[i])
		}
		optCacheRun(t, bins[i])
		b, err := os.ReadFile(bins[i])
		if err != nil {
			t.Fatal(err)
		}
		if ref == nil {
			ref = b
		} else if !bytes.Equal(ref, b) {
			t.Fatalf("concurrent build %d output differs from the others", i)
		}
	}
}

// TestOptCacheKeySanitizers: every sanitizer selector changes the compile
// flags, so each must change the key. Keying only TSan once served an ASan
// binary to the following UBSan CI step (spurious LeakSanitizer failures).
func TestOptCacheKeySanitizers(t *testing.T) {
	envs := []string{"VANTA_OPT_TSAN", "VANTA_OPT_ASAN", "VANTA_OPT_UBSAN"}
	key := func() string {
		return optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", "/usr/bin/clang", "clang version 17", nil, nil)
	}
	for _, e := range envs {
		t.Setenv(e, "")
	}
	seen := map[string]string{key(): "none"}
	for _, e := range envs {
		t.Setenv(e, "1")
		k := key()
		if prev, dup := seen[k]; dup {
			t.Fatalf("%s produces the same cache key as %s", e, prev)
		}
		seen[k] = e
		t.Setenv(e, "")
	}
}
