// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Program exercising recursion, a float typed-array loop, and json —
// the shapes the measured flags must not change byte-for-byte.
const optFlagsTestSrc = `import "array"
import "json"
fn fib(n: int) -> int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
print(fib(22))
let mut a = array.f64([])
for i in 0..50000 { a.push(float(i % 97) * 0.25) }
let mut s = 0.0
for i in 0..a.len() { s += a[i] }
print(int(s))
let data = json.parse("{\"name\": \"vanta\", \"stars\": 1000}")
print(data["name"], data["stars"] + 1)
print(json.stringify([1, 2, 3]))
`

func optFlagsRunBin(t *testing.T, bin string) string {
	t.Helper()
	out, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("running %s: %v", bin, err)
	}
	if !strings.Contains(string(out), "17711\n") { // fib(22)
		t.Fatalf("unexpected output %q (want fib(22)=17711)", string(out))
	}
	return string(out)
}

func optFlagsCompile(t *testing.T, dir, name string, opts optBuildOpts) string {
	t.Helper()
	bin := filepath.Join(dir, name)
	if err := compileOptArtifact(optFlagsTestSrc, "test.vt", bin, opts); err != nil {
		t.Fatalf("compileOptArtifact(%s): %v", name, err)
	}
	return bin
}

func optFlagsNoSanitizers(t *testing.T) {
	t.Helper()
	t.Setenv("VANTA_OPT_TSAN", "")
	t.Setenv("VANTA_OPT_ASAN", "")
	t.Setenv("VANTA_OPT_UBSAN", "")
	t.Setenv("VANTA_NO_CACHE", "1") // force real compiles; caching has its own tests
}

// TestOptFlagsLTO: --lto builds a working binary with byte-identical
// output to a plain --opt build, is honored (never silently dropped),
// appears in the cache key, and works through `vanta run --opt --lto`.
func TestOptFlagsLTO(t *testing.T) {
	cc := optCacheRealCC(t)
	flag := optResolveLTOFlag(cc)
	if flag == "" {
		t.Skipf("compiler %s supports neither ThinLTO nor full LTO; skipping", cc)
	}
	if flag != "-flto=thin" && flag != "-flto" {
		t.Fatalf("unexpected resolved LTO flag %q", flag)
	}
	optFlagsNoSanitizers(t)
	dir := t.TempDir()

	base := optFlagsCompile(t, dir, "base", optBuildOpts{})
	lto := optFlagsCompile(t, dir, "lto", optBuildOpts{LTO: true})
	if got, want := optFlagsRunBin(t, lto), optFlagsRunBin(t, base); got != want {
		t.Fatalf("--lto output differs from plain --opt:\n got %q\nwant %q", got, want)
	}

	// Cache key must distinguish LTO from plain builds.
	kBase := optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", cc, "v1", nil, nil)
	kLTO := optCacheKey("int main(void){return 0;}", "", optBuildOpts{LTO: true}, "exe", cc, "v1", nil, nil)
	if kBase == kLTO {
		t.Fatal("cache key does not include --lto")
	}

	// CLI: `build --opt --lto` announces the mode; tuning flags imply
	// --opt and are rejected with other backends.
	srcFile := filepath.Join(dir, "prog.vt")
	if err := os.WriteFile(srcFile, []byte(optFlagsTestSrc), 0644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	bin := filepath.Join(dir, "cli-lto")
	if rc := cmdBuild([]string{"--opt", "--lto", srcFile, "-o", bin}, &out, &errBuf); rc != 0 {
		t.Fatalf("build --opt --lto rc=%d: %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "+LTO") {
		t.Fatalf("build --opt --lto output %q does not announce +LTO", out.String())
	}
	optFlagsRunBin(t, bin)

	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{"--native", "--lto", srcFile, "-o", filepath.Join(dir, "x")}, &out, &errBuf); rc != 2 {
		t.Fatalf("build --native --lto rc=%d, want usage error 2: %s", rc, errBuf.String())
	}

	// `run --opt --lto` exercises the run-side plumbing.
	out.Reset()
	errBuf.Reset()
	if rc := runMain([]string{"run", "--opt", "--lto", srcFile}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("run --opt --lto rc=%d: %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "17711\n") {
		t.Fatalf("run --opt --lto output %q", out.String())
	}
}

// TestOptFlagsPGO: two-phase instrumentation PGO end to end —
// --pgo-generate builds an instrumented binary that writes .profraw
// profiles, llvm-profdata merges them, and --pgo-use consumes the
// result with byte-identical program output. Skips when the compiler
// lacks -fprofile-instr-generate or no llvm-profdata tool is found.
func TestOptFlagsPGO(t *testing.T) {
	cc := optCacheRealCC(t)
	if !optCompilerAcceptsFlags(cc, []string{"-fprofile-instr-generate"}) {
		t.Skipf("compiler %s lacks -fprofile-instr-generate; skipping PGO test", cc)
	}
	profdataTool := optFindLLVMProfdata(t)
	optFlagsNoSanitizers(t)
	dir := t.TempDir()

	base := optFlagsCompile(t, dir, "base", optBuildOpts{})
	want := optFlagsRunBin(t, base)

	// Phase 1: instrumented binary; running it writes profraw into the
	// (not yet existing) generate dir.
	profDir := filepath.Join(dir, "profraw")
	gen := optFlagsCompile(t, dir, "gen", optBuildOpts{PGOGenerate: profDir})
	if got := optFlagsRunBin(t, gen); got != want {
		t.Fatalf("instrumented binary output differs:\n got %q\nwant %q", got, want)
	}
	raws, err := filepath.Glob(filepath.Join(profDir, "*.profraw"))
	if err != nil || len(raws) == 0 {
		t.Fatalf("no .profraw written to generate dir (glob err=%v, files=%v)", err, raws)
	}

	// Merge with llvm-profdata (xcrun/clang-resolved on macOS).
	merged := filepath.Join(dir, "merged.profdata")
	args := append([]string{"merge", "-output=" + merged}, raws...)
	if out, err := exec.Command(profdataTool, args...).CombinedOutput(); err != nil {
		t.Fatalf("llvm-profdata merge: %v: %s", err, out)
	}

	// Phase 2: profile-guided binary, same output.
	use := optFlagsCompile(t, dir, "use", optBuildOpts{PGOUse: merged})
	if got := optFlagsRunBin(t, use); got != want {
		t.Fatalf("--pgo-use output differs:\n got %q\nwant %q", got, want)
	}

	// Generate+use together is a hard error, as is a missing profile.
	both := filepath.Join(dir, "both")
	if err := compileOptArtifact(optFlagsTestSrc, "test.vt", both, optBuildOpts{PGOGenerate: profDir, PGOUse: merged}); err == nil {
		t.Fatal("--pgo-generate + --pgo-use must be rejected")
	}
	missing := filepath.Join(dir, "missing")
	if err := compileOptArtifact(optFlagsTestSrc, "test.vt", missing, optBuildOpts{PGOUse: filepath.Join(dir, "nope.profdata")}); err == nil {
		t.Fatal("--pgo-use with a missing profile must fail, not silently build plain")
	}

	// CLI: both flags together are a usage error (exit 2).
	srcFile := filepath.Join(dir, "prog.vt")
	if err := os.WriteFile(srcFile, []byte(optFlagsTestSrc), 0644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if rc := cmdBuild([]string{"--opt", "--pgo-generate=" + profDir, "--pgo-use=" + merged, srcFile, "-o", filepath.Join(dir, "x")}, &out, &errBuf); rc != 2 {
		t.Fatalf("build with both PGO flags rc=%d, want usage error 2: %s", rc, errBuf.String())
	}
}

// TestOptFlagsVec: --vec resolves to a probed -mllvm vector-width
// spelling, builds, keeps output byte-identical, and is in the cache
// key. Skips when the compiler accepts neither spelling.
func TestOptFlagsVec(t *testing.T) {
	cc := optCacheRealCC(t)
	if optResolveVecArgs(cc) == nil {
		t.Skipf("compiler %s accepts no -mllvm vector-width spelling; skipping", cc)
	}
	optFlagsNoSanitizers(t)
	dir := t.TempDir()

	base := optFlagsCompile(t, dir, "base", optBuildOpts{})
	vec := optFlagsCompile(t, dir, "vec", optBuildOpts{Vec: true})
	if got, want := optFlagsRunBin(t, vec), optFlagsRunBin(t, base); got != want {
		t.Fatalf("--vec output differs from plain --opt:\n got %q\nwant %q", got, want)
	}

	kBase := optCacheKey("int main(void){return 0;}", "", optBuildOpts{}, "exe", cc, "v1", nil, nil)
	kVec := optCacheKey("int main(void){return 0;}", "", optBuildOpts{Vec: true}, "exe", cc, "v1", nil, nil)
	if kBase == kVec {
		t.Fatal("cache key does not include --vec")
	}

	// No fast-math, ever: the resolved extra flags must not contain it.
	opts := optBuildOpts{Vec: true, LTO: true}
	extra, err := optExtraCompileFlags(cc, &opts)
	if err != nil {
		t.Fatalf("optExtraCompileFlags: %v", err)
	}
	for _, f := range extra {
		if strings.Contains(f, "fast-math") || strings.Contains(f, "associative-math") {
			t.Fatalf("unsafe flag %q must never be emitted", f)
		}
	}
}

// TestOptFlagsCacheKeySensitivity: every tuning flag, and the PGO
// profile *content*, changes the artifact cache key.
func TestOptFlagsCacheKeySensitivity(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "p.profdata")
	if err := os.WriteFile(prof, []byte("profile-v1"), 0644); err != nil {
		t.Fatal(err)
	}
	mk := func(opts optBuildOpts) string {
		return optCacheKey("int main(void){return 0;}", "", opts, "exe", "/usr/bin/clang", "clang version 21", nil, nil)
	}
	base := mk(optBuildOpts{})
	cases := []struct {
		name string
		opts optBuildOpts
	}{
		{"lto", optBuildOpts{LTO: true}},
		{"vec", optBuildOpts{Vec: true}},
		{"lto+vec", optBuildOpts{LTO: true, Vec: true}},
		{"pgo-generate", optBuildOpts{PGOGenerate: filepath.Join(dir, "raw")}},
		{"pgo-use path+hash", optBuildOpts{PGOUse: prof}},
		{"pgo-use hash field", optBuildOpts{PGOUse: prof, PGOUseHash: "deadbeef"}},
	}
	for _, tc := range cases {
		if k := mk(tc.opts); k == base {
			t.Errorf("%s: cache key unchanged", tc.name)
		}
	}
	if mk(optBuildOpts{}) != base {
		t.Error("identical inputs must produce identical keys")
	}
	// Same path, different profile contents -> different key. This is
	// the retrained-profile case: the old artifact must not be served.
	k1 := mk(optBuildOpts{PGOUse: prof})
	if err := os.WriteFile(prof, []byte("profile-v2-retrained"), 0644); err != nil {
		t.Fatal(err)
	}
	if k2 := mk(optBuildOpts{PGOUse: prof}); k2 == k1 {
		t.Error("cache key must include the PGO profile content hash")
	}
	// Different generate dirs embed different default profile paths.
	ka := mk(optBuildOpts{PGOGenerate: filepath.Join(dir, "a")})
	kb := mk(optBuildOpts{PGOGenerate: filepath.Join(dir, "b")})
	if ka == kb {
		t.Error("cache key must include the --pgo-generate dir")
	}
}

// optFindLLVMProfdata locates llvm-profdata via PATH, clang's
// -print-prog-name, or (macOS) xcrun; skips the test when absent.
func optFindLLVMProfdata(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("llvm-profdata"); err == nil {
		return p
	}
	if clang, err := exec.LookPath("clang"); err == nil {
		if out, err := exec.Command(clang, "-print-prog-name=llvm-profdata").Output(); err == nil {
			p := strings.TrimSpace(string(out))
			if p != "" {
				if abs, err := filepath.Abs(p); err == nil {
					p = abs
				}
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	if runtime.GOOS == "darwin" {
		if xcrun, err := exec.LookPath("xcrun"); err == nil {
			if out, err := exec.Command(xcrun, "--find", "llvm-profdata").Output(); err == nil {
				p := strings.TrimSpace(string(out))
				if p != "" {
					if _, err := os.Stat(p); err == nil {
						return p
					}
				}
			}
		}
	}
	t.Skip("no llvm-profdata found (PATH, clang -print-prog-name, or xcrun); skipping PGO merge test")
	return ""
}
