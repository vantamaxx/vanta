// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Bounds-check elimination (bce.go): --opt drops the check of an index the
// verifier proved in range. These tests pin down which sites are
// eliminated, the kill switch and report, and, with random programs, that
// output and errors are identical with BCE on, with BCE off, and on the
// interpreter.

func bceNeedCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
}

// bceTranspile returns the --opt C source for src, with BCE on or off, and
// the BCE report.
func bceTranspile(t *testing.T, src string, bce bool) (string, string, error) {
	t.Helper()
	if bce {
		t.Setenv("VANTA_NO_BCE", "")
	} else {
		t.Setenv("VANTA_NO_BCE", "1")
	}
	t.Setenv("VANTA_BCE_REPORT", "1")
	var rep bytes.Buffer
	saved := bceReportOut
	bceReportOut = &rep
	defer func() { bceReportOut = saved }()
	prog, err := ParseSource(src, "bce.vt")
	if err != nil {
		return "", "", err
	}
	c, err := TranspileOptC(prog, "bce.vt")
	return c, rep.String(), err
}

// bceCompileC builds C source with the flags `vanta build --opt` uses.
func bceCompileC(cSrc, dir, name string) (string, error) {
	cc, err := exec.LookPath("clang")
	if err != nil {
		if cc, err = exec.LookPath("cc"); err != nil {
			return "", err
		}
	}
	cFile := filepath.Join(dir, name+".c")
	bin := filepath.Join(dir, name)
	if err := os.WriteFile(cFile, []byte(cSrc), 0o644); err != nil {
		return "", err
	}
	args := []string{"-O3", "-std=c11", "-fwrapv", optNativeArchFlag(runtime.GOARCH), "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", bin, cFile, "-lm"}
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("C compilation failed: %v\n%s", err, out)
	}
	return bin, nil
}

type bceRun struct {
	out, errMsg string // errMsg "" when the program finished normally
}

func bceRunBin(bin string) (bceRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return bceRun{}, fmt.Errorf("timed out")
	}
	r := bceRun{out: stdout.String()}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return bceRun{}, err
		}
		r.errMsg = bceNormErr(stderr.String())
		if r.errMsg == "" {
			r.errMsg = "exit: " + err.Error()
		}
	}
	return r, nil
}

var bcePosPrefix = regexp.MustCompile(`^\S*:\d+:\d+: `)

// bceNormErr reduces an error report to its message: the first line,
// without the interpreter's position prefix or --opt's "runtime error: ".
func bceNormErr(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = bcePosPrefix.ReplaceAllString(s, "")
	return strings.TrimPrefix(s, "runtime error: ")
}

func bceInterp(t *testing.T, src string) bceRun {
	t.Helper()
	prog, err := ParseSource(src, "bce.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var stdout, stderr bytes.Buffer
	it := NewInterpreter(&stdout, &stderr, strings.NewReader(""), nil)
	r := bceRun{out: stdout.String()}
	if err := it.Run(prog, "."); err != nil {
		r.errMsg = bceNormErr(err.Error())
	}
	r.out = stdout.String()
	return r
}

const bceSample = `
import "array"
fn total(xs: &list<int>) -> int {
    let mut s = 0
    for i in 0..xs.len() { s += xs[i] }
    return s
}
fn main() {
    let mut xs = []
    for i in 0..10 { xs.push(i * i) }
    let mut a = array.i64([1, 2, 3, 4])
    for i in 0..len(a) { a[i] = a[i] * 2 }
    let k = 7
    print(total(&xs), a[0], xs[min(k, 9)], xs[len(xs) - 1])
    let j = len(xs) + k
    try {
        print(xs[j])
    } catch e {
        print("caught", e)
    }
}
main()
`

func TestBCEEliminatesProvenChecks(t *testing.T) {
	bceNeedCC(t)
	on, rep, err := bceTranspile(t, bceSample, true)
	if err != nil {
		t.Fatal(err)
	}
	off, repOff, err := bceTranspile(t, bceSample, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"bce.vt:5:35: xs[i]: bounds check eliminated",
		"bce.vt:12:34: a[i]: bounds check eliminated",
		"bce.vt:12:27: a[i]: bounds check eliminated",
		"bce.vt:14:24: a[0]: bounds check eliminated",
		"xs[min(k, 9)]: bounds check eliminated",
		"xs[len(xs) - 1]: bounds check eliminated",
		"xs[j]: check kept (index not proved in range)",
		"--opt: eliminated 6 of 7 list/array bounds checks",
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q; report:\n%s", want, rep)
		}
	}
	if !strings.Contains(repOff, "check kept (VANTA_NO_BCE is set)") || !strings.Contains(repOff, "eliminated 0 of 7") {
		t.Errorf("VANTA_NO_BCE=1 report:\n%s", repOff)
	}
	if d := strings.Count(off, "vrt_idx(") - strings.Count(on, "vrt_idx("); d != 6 {
		t.Errorf("BCE removed %d vrt_idx calls from the C source, want 6", d)
	}
	want := bceInterp(t, bceSample)
	dir := t.TempDir()
	for name, c := range map[string]string{"on": on, "off": off} {
		bin, err := bceCompileC(c, dir, name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := bceRunBin(bin)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("BCE %s: got %+v, interpreter %+v", name, got, want)
		}
	}
}

// A proof is only used when C evaluates the access in the order the
// verifier assumed. An index containing a call (other than the
// len/min/max/abs builtins) keeps its check even when proved; an assigned
// value that may change a container is evaluated into a temporary before
// the element place, as the interpreter does, so its check can go.
func TestBCEEvaluationOrderGuard(t *testing.T) {
	src := `
fn side(l: &mut list<int>) -> int {
    for k in 0..100 { l.push(k) }
    return 9
}
fn noisy() -> int {
    print("eval")
    return 4
}
fn main() {
    let mut xs = [1, 2, 3]
    let mut ys = [4, 5]
    if len(xs) > 2 {
        print(xs[side(&mut ys) * 0 + 1])
        xs[2] = side(&mut xs)
        xs[1] = len(ys) + min(1, 2)
        xs[0] = match len(ys) { 0 => 0, _ => noisy() }
    }
    print(xs[0], xs[1], xs[2], len(xs), len(ys))
}
main()
`
	prog, info := verifyForTest(t, src)
	var sites []*IndexExpr
	walkStmtsForIndex(prog, func(ix *IndexExpr) { sites = append(sites, ix) })
	if len(sites) < 4 {
		t.Fatalf("found %d index sites, want at least 4", len(sites))
	}
	// Whatever the verifier concludes, pretend the first site is proved:
	// only the evaluation-order guard may keep its check then.
	forced := *info
	forced.ProvenBounds = map[*IndexExpr]bool{sites[0]: true}
	t.Setenv("VANTA_NO_BCE", "")
	if why := bceWhyKept(&forced, sites[0]); !strings.Contains(why, "index expression may have side effects") {
		t.Errorf("xs[side(...) * 0 + 1]: got %q", why)
	}
	bceNeedCC(t)
	c, rep, err := bceTranspile(t, src, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c, "__typeof__(") || !strings.Contains(c, "fn_side(") {
		t.Errorf("the call in `xs[2] = side(&mut xs)` is not evaluated before the element place:\n%s", rep)
	}
	want := bceInterp(t, src)
	if want.out != "2\neval\n4 103 9 103 102\n" || want.errMsg != "" {
		t.Fatalf("interpreter: %+v", want)
	}
	for _, bce := range []bool{true, false} {
		c, _, err := bceTranspile(t, src, bce)
		if err != nil {
			t.Fatal(err)
		}
		bin, err := bceCompileC(c, t.TempDir(), "p")
		if err != nil {
			t.Fatal(err)
		}
		got, err := bceRunBin(bin)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("BCE %v: got %+v, interpreter %+v (the value must be evaluated once, before the place)", bce, got, want)
		}
	}
	// A user function that shadows a builtin name is not pure.
	src2 := `
fn min(a: int, b: int) -> int { return a }
let xs = [1, 2, 3]
print(xs[min(0, 1)])
`
	prog2, info2 := verifyForTest(t, src2)
	var ix2 *IndexExpr
	walkStmtsForIndex(prog2, func(ix *IndexExpr) { ix2 = ix })
	forced2 := *info2
	forced2.ProvenBounds = map[*IndexExpr]bool{ix2: true}
	if why := bceWhyKept(&forced2, ix2); why == "" {
		t.Errorf("xs[min(0, 1)] with a user-defined min: eliminated, want kept")
	}
}

func walkStmtsForIndex(prog []Stmt, f func(*IndexExpr)) {
	w := &astWalker{IntoFns: true, VisitE: func(e Expr) bool {
		if ix, ok := e.(*IndexExpr); ok {
			f(ix)
		}
		return true
	}}
	w.Stmts(prog)
}

// TestBCENativeTypedArrays: --native reads proven typed-array elements
// with a plain Go index (Go keeps its own bounds check) instead of the
// pIdx* helpers, and prints what the interpreter prints.
func TestBCENativeTypedArrays(t *testing.T) {
	src := `
import "array"
fn main() {
    let a = array.i64([3, 1, 4, 1, 5])
    let f = array.f64([0.5, 1.5])
    let b = array.u8([7, 8, 9])
    let mut s = 0
    for i in 0..len(a) { s += a[i] }
    let mut g = 0.0
    for i in 0..len(f) { g += f[i] }
    print(s, g, b[len(b) - 1], a[-1])
}
main()
`
	prog, err := ParseSource(src, "audit.vt")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("VANTA_NO_BCE", "")
	goSrc, err := TranspileProgram(prog, "audit.vt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(goSrc, "[vAsInt64(") {
		t.Errorf("no unchecked typed-array read in the --native output")
	}
	if !strings.Contains(goSrc, "pIdxI64(") {
		t.Errorf("a[-1] (not provable) must keep its checked helper")
	}
	want := bceInterp(t, src)
	out, stderr, code := runAuditNative(t, src)
	if code != 0 || out != want.out {
		t.Fatalf("--native: exit %d out %q stderr %q; interpreter %q", code, out, stderr, want.out)
	}
}

// TestBCEDifferentialRandomPrograms compiles random programs (loops,
// indexing, push/pop, &mut helpers, try/catch, ...) with --opt twice, BCE on
// and off, and requires both binaries to print exactly what the
// interpreter prints and to fail with the same error. The interpreter also
// runs with the bounds oracle, so an unsound proof fails the test even
// where the C code happens not to crash.
func TestBCEDifferentialRandomPrograms(t *testing.T) {
	bceNeedCC(t)
	t.Setenv("VANTA_VERIFIER_PANIC", "1")
	n := fuzzCount("VANTA_BCE_FUZZ_N", 40)
	type job struct {
		seed    int64
		src     string
		on, off string
		want    bceRun
	}
	var jobs []*job
	skipped, sites, elim := 0, 0, 0
	for seed := int64(1); len(jobs) < n && seed <= int64(4*n); seed++ {
		src := genIndexProgram(1_000_000 + seed)
		prog, err := ParseSource(src, "bce.vt")
		if err != nil {
			t.Fatalf("seed %d: parse: %v", seed, err)
		}
		errs, _, _, _, chk := CheckAndCollect(prog, "bce.vt")
		if len(errs) > 0 {
			skipped++
			continue
		}
		_, _, bad := runWithBoundsOracle(t, prog, chk.Verify)
		if len(bad) > 0 {
			t.Fatalf("seed %d: unsound bounds proof:\n%s\n%s", seed, strings.Join(bad, "\n"), src)
		}
		on, rep, err := bceTranspile(t, src, true)
		if err != nil {
			skipped++ // a construct --opt does not support
			continue
		}
		off, _, err := bceTranspile(t, src, false)
		if err != nil {
			t.Fatalf("seed %d: --opt failed only with BCE off: %v", seed, err)
		}
		var e, s int
		if _, err := fmt.Sscanf(rep[strings.LastIndex(rep, "eliminated "):], "eliminated %d of %d", &e, &s); err == nil {
			elim += e
			sites += s
		}
		jobs = append(jobs, &job{seed: seed, src: src, on: on, off: off, want: bceInterp(t, src)})
	}
	if len(jobs) < n/2 {
		t.Fatalf("only %d of the generated programs were usable (%d skipped)", len(jobs), skipped)
	}
	dir := t.TempDir()
	var mu sync.Mutex
	var failures []string
	invalidC := 0
	sem := make(chan struct{}, max(2, runtime.NumCPU()/2))
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(j *job) {
			defer wg.Done()
			defer func() { <-sem }()
			for _, mode := range []struct {
				name, c string
			}{{"off", j.off}, {"on", j.on}} {
				fail := func(msg string) {
					mu.Lock()
					failures = append(failures, fmt.Sprintf("seed %d, BCE %s: %s\nprogram:\n%s", j.seed, mode.name, msg, j.src))
					mu.Unlock()
				}
				bin, err := bceCompileC(mode.c, dir, fmt.Sprintf("p%d_%s", j.seed, mode.name))
				if err != nil && mode.name == "off" {
					// --opt emitted C that does not compile even without
					// BCE: a code generator gap unrelated to BCE.
					mu.Lock()
					invalidC++
					mu.Unlock()
					return
				}
				if err != nil {
					fail(err.Error())
					return
				}
				got, err := bceRunBin(bin)
				if err != nil {
					fail(err.Error())
					return
				}
				if got.out != j.want.out {
					fail(fmt.Sprintf("stdout differs from the interpreter\n opt:    %q\n interp: %q", got.out, j.want.out))
					return
				}
				if got.errMsg != j.want.errMsg {
					fail(fmt.Sprintf("error differs from the interpreter\n opt:    %q\n interp: %q", got.errMsg, j.want.errMsg))
					return
				}
			}
		}(j)
	}
	wg.Wait()
	if len(failures) > 0 {
		t.Fatalf("%d failure(s); first:\n%s", len(failures), failures[0])
	}
	t.Logf("%d programs (%d skipped, %d with C the --opt generator gets wrong even without BCE): %d of %d index sites compiled without a bounds check",
		len(jobs), skipped, invalidC, elim, sites)
	if invalidC > len(jobs)/4 {
		t.Fatalf("%d of %d programs produced invalid C without BCE", invalidC, len(jobs))
	}
	if elim == 0 {
		t.Fatalf("no bounds check was eliminated: the test is vacuous")
	}
}

// TestBCEContractParam: a direct `p[i]` on an unboxed list parameter whose
// range follows from a `requires` clause (Rattle-style: callers prove the
// index, the callee drops its check) is eliminated, because the parameter
// is a by-value VVec whose length only this frame can change. Every way of
// changing that length inside the callee, and nested reads through shared
// storage, must keep the check and fail exactly like the interpreter.
func TestBCEContractParam(t *testing.T) {
	bceNeedCC(t)
	cases := []struct {
		name, src, want string
	}{
		{"requires", `
fn at(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    return xs[i]
}
let mut s = 0
let ys = [1, 2, 3]
for i in 0..len(ys) { s += at(ys, i) }
print(s)
`, "xs[i]: bounds check eliminated"},
		{"pop", `
fn f(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    xs.pop()
    return xs[i]
}
try { print(f([1, 2, 3], 2)) } catch e { print("caught", e) }
`, "xs[i]: check kept"},
		{"mutref", `
fn shrink(ys: &mut list<int>) { ys.pop() }
fn f(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    shrink(&mut xs)
    return xs[i]
}
try { print(f([1, 2, 3], 2)) } catch e { print("caught", e) }
`, "xs[i]: check kept"},
		{"reassign", `
fn f(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    xs = [9]
    return xs[i]
}
try { print(f([1, 2, 3], 2)) } catch e { print("caught", e) }
`, "xs[i]: check kept"},
		{"boxed", `
fn f(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    let g = fn() { xs.pop() }
    g()
    return xs[i]
}
try { print(f([1, 2, 3], 2)) } catch e { print("caught", e) }
`, "xs[i]: check kept"},
		{"nested", `
fn f(g: list<list<int>>, j: int) -> int
    requires len(g) > 0 && j >= 0 && j < len(g[0])
{
    return g[0][j]
}
print(f([[1, 2]], 1))
`, "g[0][j]: check kept"},
	}
	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, rep, err := bceTranspile(t, tc.src, true)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(rep, tc.want) {
				t.Errorf("report lacks %q; report:\n%s", tc.want, rep)
			}
			bin, err := bceCompileC(c, dir, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			got, err := bceRunBin(bin)
			if err != nil {
				t.Fatal(err)
			}
			if want := bceInterp(t, tc.src); got != want {
				t.Errorf("--opt %+v, interpreter %+v", got, want)
			}
		})
	}
}
