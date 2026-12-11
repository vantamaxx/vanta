// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeDepFixture(t *testing.T, dir, depAnswer string) (main string) {
	t.Helper()
	dep := filepath.Join(dir, "dep.vt")
	if err := os.WriteFile(dep, []byte("fn answer() -> int { return "+depAnswer+" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(dir, "main.vt")
	if err := os.WriteFile(main, []byte("import \"dep\"\nprint(dep.answer() + 2)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return main
}

func buildOptRun(t *testing.T, mainFile, out string) string {
	t.Helper()
	src, err := os.ReadFile(mainFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := compileOptArtifact(string(src), mainFile, out, optBuildOpts{}); err != nil {
		t.Fatalf("compileOptArtifact: %v", err)
	}
	b, err := exec.Command(out).Output()
	if err != nil {
		t.Fatalf("running %s: %v", out, err)
	}
	return string(b)
}

func TestOptDepHashSensitivity(t *testing.T) {
	dir := t.TempDir()
	main := writeDepFixture(t, dir, "40")
	leaf := filepath.Join(dir, "leaf.vt")
	if err := os.WriteFile(leaf, []byte("let leafval = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	depPath := filepath.Join(dir, "dep.vt")
	if err := os.WriteFile(depPath, []byte("import \"leaf\"\nfn answer() -> int { return 40 + leaf.leafval }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h1 := optDepHash(main)
	if h1 == "" {
		t.Fatal("empty dep hash")
	}
	// Unrelated file change: hash unchanged.
	if err := os.WriteFile(filepath.Join(dir, "unrelated.vt"), []byte("let x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := optDepHash(main); got != h1 {
		t.Fatal("unrelated file changed dep hash")
	}
	// Transitive dep change: hash changes.
	if err := os.WriteFile(leaf, []byte("let leafval = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := optDepHash(main); got == h1 {
		t.Fatal("transitive dep change did not change dep hash")
	}
	// Key sensitivity: DepHash participates in the artifact key.
	k1 := optCacheKey("c", "h", optBuildOpts{DepHash: "aaa"}, "exe", "cc", "v1", nil, nil)
	k2 := optCacheKey("c", "h", optBuildOpts{DepHash: "bbb"}, "exe", "cc", "v1", nil, nil)
	if k1 == k2 {
		t.Fatal("cache key ignores DepHash")
	}
}

func TestOptCacheDepInvalidationEquivalence(t *testing.T) {
	optCacheRealCC(t)
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	t.Setenv("VANTA_CACHE_DIR", cacheDir)
	t.Setenv("VANTA_NO_CACHE", "")
	main := writeDepFixture(t, dir, "40")
	out1 := filepath.Join(dir, "prog1")
	if got := buildOptRun(t, main, out1); got != "42\n" {
		t.Fatalf("first build output %q, want 42", got)
	}
	hits1, misses1, _ := optCacheStats()
	// Identical rebuild: cache hit, same output.
	out2 := filepath.Join(dir, "prog2")
	if got := buildOptRun(t, main, out2); got != "42\n" {
		t.Fatalf("second build output %q, want 42", got)
	}
	hits2, misses2, _ := optCacheStats()
	if hits2 <= hits1 {
		t.Fatalf("expected cache hit on identical rebuild (hits %d->%d, misses %d->%d)", hits1, hits2, misses1, misses2)
	}
	// Dependency change: miss + new behavior.
	writeDepFixture(t, dir, "41")
	out3 := filepath.Join(dir, "prog3")
	if got := buildOptRun(t, main, out3); got != "43\n" {
		t.Fatalf("after dep change output %q, want 43", got)
	}
	hits3, misses3, _ := optCacheStats()
	if misses3 <= misses2 {
		t.Fatalf("expected cache miss after dep change (misses %d->%d)", misses2, misses3)
	}
	if hits3 != hits2 {
		t.Fatalf("dep-changed build must not hit (hits %d->%d)", hits2, hits3)
	}
	// Clean build (cache disabled) agrees with incremental result.
	t.Setenv("VANTA_NO_CACHE", "1")
	out4 := filepath.Join(dir, "prog4")
	clean := buildOptRun(t, main, out4)
	if clean != "43\n" || !strings.Contains(clean, "43") {
		t.Fatalf("clean build output %q disagrees with incremental", clean)
	}
}
