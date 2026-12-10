// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for --native (Vanta -> Go) backend fixes. Every case
// runs the same program on the tree-walking interpreter (the reference)
// and on the native backend, and requires identical output.

var nativeFixCases = []struct {
	name string
	src  string
	want string // expected stdout on both backends
}{
	{"catch_var_unused", `
try { throw "x" } catch e { print("caught") }
`, "caught\n"},

	{"try_mutates_typed_local", `
fn t(x: int) -> int {
    let mut r = 0
    try {
        r = 1
        if x == 1 { throw "one" }
    } catch e {
        r += 10
    } finally {
        print("finally", x)
    }
    return r
}
print(t(0))
print(t(1))
fn g() -> int {
    let mut ok = 0
    let mut ve = 1
    let mut r = 2
    try { throw "boom" } catch err { ok += 1; ve += 1; r += 1 }
    return ok + ve + r
}
print(g())
`, "finally 0\n1\nfinally 1\n11\n6\n"},

	{"nested_try_return_in_catch", `
fn f(x: int) -> int {
    try {
        try {
            if x == 1 { throw "a" }
            if x == 2 { return 20 }
        } catch e {
            return 10
        } finally {
            print("inner fin", x)
        }
        if x == 3 { throw "c" }
    } catch e2 {
        print("outer caught", e2)
        return 30
    }
    return 0
}
print(f(0))
print(f(1))
print(f(2))
print(f(3))
`, "inner fin 0\n0\ninner fin 1\n10\ninner fin 2\n20\ninner fin 3\nouter caught c\n30\n"},

	{"const_int_overflow_checked", `
print(1 << 63)
print(1 << 62, -8 >> 1, 7 >> 1)
print(wrapping_add(9223372036854775807, 1), wrapping_sub(-9223372036854775807 - 1, 1), wrapping_mul(9223372036854775807, 2))
try { print(9223372036854775807 + 1) } catch e { print("ovf", e) }
try { print(-9223372036854775807 - 2) } catch e { print("ovf", e) }
try { print(9223372036854775807 * 2) } catch e { print("ovf", e) }
let x = 4611686018427387904
print(wrapping_add(x, x), wrapping_mul(x, 4), -x - x)
print(-7 / 2, -7 % 2, 7 / -2, 7 % -2, 0 % 5)
print(~0, ~5, 5 & 3, 5 | 3, 5 ^ 3)
`, "-9223372036854775808\n4611686018427387904 -4 3\n" +
		"-9223372036854775808 9223372036854775807 -2\n" +
		"ovf integer overflow\novf integer overflow\novf integer overflow\n" +
		"-9223372036854775808 0 -9223372036854775808\n" +
		"-3 -1 -3 1 0\n-1 -6 1 7 6\n"},

	{"const_float_div_and_mod", `
print(1.0 / 0.0, -1.0 / 0.0)
print(7.0 % 2.5, -7.5 % 2.0, 7.5 % -2.0, 7 % 2.5)
let mut f = 3.0
f /= 0.0
print(f)
f = 7.5
f %= 2.0
print(f)
`, "inf -inf\n2 -1.5 1.5 2\ninf\n1.5\n"},

	{"pow_and_unary_minus", `
fn pw(a: int, b: int) -> float { return a ** b }
print(pw(2, -1), pw(2, 3))
print(-2 ** 2, 2 ** 3 ** 2, -(2 ** 3), 2.0 ** 0.5 > 1.41)
`, "0.5 8\n-4 512 -8 true\n"},

	{"indexed_struct_field", `
struct V { x: float }
struct P { x: int, y: int }
struct W { p: P, name: string }
impl P { fn sum(self) -> int { return self.x + self.y } }
let mut l = [V(x: 0.0)]
l[0].x = 9.0
print(l[0].x)
let mut ps = [P(x: 1, y: 2), P(x: 3, y: 4)]
ps[0].x = 9
ps[1].y += 5
print(ps[0].x, ps[1].y)
let mut ws = [W(p: P(x: 1, y: 1), name: "a")]
ws[0].p.x = 7
ws[0].name = "b"
print(ws[0].p.x, ws[0].name)
let mut d = {"k": P(x: 5, y: 6)}
d["k"].x = 50
print(d["k"].x)
let mut grid = [[P(x: 1, y: 1)], [P(x: 2, y: 2)]]
grid[1][0].y = 8
print(grid[1][0].y)
`, "9\n9 9\n7 b\n50\n8\n"},

	{"indexed_struct_method", `
struct A { v: int }
impl A {
    fn get(self) -> int { return self.v }
    fn bump(self) { self.v += 1 }
    fn bumpget(self) -> int { self.v += 10; return self.v }
}
let mut l = [A(v: 1)]
print(l[0].get())
l[0].bump()
print(l[0].v)
print(l[0].bumpget(), l[0].get())
fn total(xs: list<A>) -> int {
    let mut t = 0
    for i in 0..len(xs) { t += xs[i].get() + xs[i].v }
    return t
}
print(total(l))
`, "1\n2\n12 12\n24\n"},

	// map iteration order is unspecified in the interpreter (Go map order),
	// so only order-independent results are compared
	{"for_over_map", `
let im = {3: "c", 1: "a"}
let mut isum = 0
let mut seen = ""
for k in im { isum += k; seen = seen + im[k] }
print(isum, len(seen))
let m = {"b": 2, "a": 1, "c": 3}
let mut tot = 0
let mut ks = []
for k in m { tot += m[k]; ks.push(k) }
print(tot, sorted(ks))
`, "4 2\n6 [\"a\", \"b\", \"c\"]\n"},

	{"for_over_string_chars", `
for c in "hé" { print(c) }
let mut out = ""
for ch in "a✓c" { out = ch + out }
print(out, len(out))
fn each(xs) { for x in xs { print("item", x) } }
each([1, 2])
each("hé")
`, "h\né\nc✓a 3\nitem 1\nitem 2\nitem h\nitem é\n"},

	{"coalesce_in_arithmetic", `
let mut c: map<int, int> = {}
c[1] = (c[1] ?? 0) + 5
c[1] = (c[1] ?? 0) + 5
print(c[1])
let names: map<string, string> = {}
let nm = (names["x"] ?? "anon") + "!"
print(nm)
`, "10\nanon!\n"},

	{"lambda_stored_in_collection", `
let fs = [fn(x: int) -> int => x + 1, fn(x: int) -> int => x * 2]
print(fs[0](5), fs[1](5))
let y: int = fs[1](4) + 1
print(y)
let fm = {"inc": fn(x: int) -> int => x + 1}
print(fm["inc"](41))
`, "6 10\n9\n42\n"},

	{"nested_recursive_fn", `
fn outer(n: int) -> int {
    fn inner(k: int) -> int { if k == 0 { return 0 } return k + inner(k - 1) }
    fn fact(k: int) -> int { if k <= 1 { return 1 } return k * fact(k - 1) }
    return inner(n) + fact(n)
}
print(outer(4))
`, "34\n"},

	{"catchable_arithmetic_errors", `
fn sh(a: int, b: int) -> int { return a << b }
try { print(sh(1, 64)) } catch e { print("caught", e) }
try { print(1 >> 64) } catch e { print("caught", e) }
try { print(sh(1, -1)) } catch e { print("caught", e) }
try { print(1 >> -1) } catch e { print("caught", e) }
fn d(a: int, b: int) -> int { return a / b }
fn m(a: int, b: int) -> int { return a % b }
try { print(d(1, 0)) } catch e { print("caught", e) }
try { print(m(1, 0)) } catch e { print("caught", e) }
let mut q = 10
try { q /= 0 } catch e { print("caught", e) }
try { q <<= -2 } catch e { print("caught", e) }
try { q <<= 64 } catch e { print("caught", e) }
print(q)
`, "caught shift count out of range\ncaught shift count out of range\n" +
		"caught negative shift count\ncaught negative shift count\n" +
		"caught division by zero\ncaught modulo by zero\n" +
		"caught division by zero\ncaught negative shift count\ncaught shift count out of range\n10\n"},

	{"generator_yield_in_try_finally", `
fn gg() { for i in 0..2 { try { yield i } finally { print("fin", i) } } }
for x in gg() { print(x) }
fn tc() { for i in 0..3 { try { if i == 1 { throw "odd" } yield i } catch e { yield -1 } } }
for x in tc() { print(x) }
`, "0\nfin 0\n1\nfin 1\n0\n-1\n2\n"},

	{"generator_runs_in_step_with_consumer", `
fn count() { let mut i = 0; while true { print("produce", i); yield i; i += 1 } }
for x in count() { print("got", x); if x == 1 { break } }
fn bad() { yield 1; throw "gen boom" }
try { for x in bad() { print(x) } } catch e { print("caught", e) }
`, "produce 0\ngot 0\nproduce 1\ngot 1\n1\ncaught gen boom\n"},

	// a*b+c must not be fused into an FMA (discriminating on arm64)
	{"float_mul_add_not_fused", `
fn fma(a: float, b: float, c: float) -> float { return a * b + c }
let p27: float = float("134217728")
let a = 1.0 + 1.0 / p27
let c = -(1.0 + 2.0 / p27)
print(fma(a, a, c) == 0.0)
let mut acc = 0.0
for i in 0..5 { acc = acc * a + a * a - 1.0 }
print(acc)
`, "true\n7.45058068574167e-08\n"},

	{"unused_local_and_push_builtin", `
fn f(n: int) -> int {
    let unused = n * 2
    let l = [1]
    push(l, n)
    return len(l)
}
print(f(3))
fn p(x) { return push(x, 1) }
try { p(5) } catch e { print("caught", e) }
`, "2\ncaught push list must be a list, got int\n"},
}

func TestNativeFixRegressions(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	for _, tc := range nativeFixCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interpOut, err := runInterpSrc(tc.src, "")
			if err != nil {
				t.Fatalf("interp error: %v", err)
			}
			if interpOut != tc.want {
				t.Fatalf("interp output mismatch:\n got: %q\nwant: %q", interpOut, tc.want)
			}
			nativeOut, err := runNativeSrc(tc.src, "")
			if err != nil {
				t.Fatalf("native error: %v\noutput: %s", err, nativeOut)
			}
			if nativeOut != interpOut {
				t.Fatalf("native output differs from interp:\nnative: %q\ninterp: %q", nativeOut, interpOut)
			}
		})
	}
}

// buildAndRunNativeGo compiles generated Go source and runs it, returning stdout,
// stderr and the process error.
func buildAndRunNativeGo(t *testing.T, goSrc string) (string, string, error) {
	t.Helper()
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "main.go"), []byte(goSrc), 0644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "prog")
	if out, err := exec.Command("go", "build", "-o", bin, filepath.Join(tmp, "main.go")).CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// A raw Go panic (one the runtime raises rather than a Vanta throw) must be
// catchable by try/catch and, when uncaught, must be reported as a clean
// runtime error with a non-zero exit rather than a goroutine dump. No Vanta
// program is known to provoke one any more, so the panic is injected into
// the generated Go.
func TestNativeRawGoPanicIsCleanError(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	const marker = `vPrint("RAW_PANIC_HERE")`
	const inject = `(func() any { var __m map[string]int; __m["a"] = 1; return nil })()`
	transpile := func(src string) string {
		prog, err := ParseSource(src, "test.vt")
		if err != nil {
			t.Fatal(err)
		}
		goSrc, err := TranspileProgram(prog, "test.vt")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(goSrc, marker) {
			t.Fatalf("marker %s not found in generated Go", marker)
		}
		return strings.Replace(goSrc, marker, inject, 1)
	}

	t.Run("uncaught", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, err := buildAndRunNativeGo(t, transpile(`
print("before")
print("RAW_PANIC_HERE")
print("after")
`))
		if err == nil {
			t.Fatalf("expected non-zero exit, stdout %q", stdout)
		}
		if stdout != "before\n" {
			t.Fatalf("stdout: got %q", stdout)
		}
		if !strings.HasPrefix(stderr, "error: ") || !strings.Contains(stderr, "nil map") {
			t.Fatalf("stderr is not a clean runtime error: %q", stderr)
		}
		if strings.Contains(stderr, "goroutine ") || strings.Contains(stderr, "panic:") {
			t.Fatalf("stderr contains a Go stack trace: %q", stderr)
		}
	})

	t.Run("caught", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, err := buildAndRunNativeGo(t, transpile(`
fn boom() { print("RAW_PANIC_HERE") }
try { boom() } catch e { print("caught", e) } finally { print("fin") }
print("after")
`))
		if err != nil {
			t.Fatalf("unexpected failure: %v\nstderr: %s", err, stderr)
		}
		want := "caught assignment to entry in nil map\nfin\nafter\n"
		if stdout != want {
			t.Fatalf("stdout:\n got: %q\nwant: %q", stdout, want)
		}
	})
}

// A failing `par for` worker used to crash the whole process from its own
// goroutine; the error must surface on the caller like any other throw.
func TestNativeParForErrorIsCatchable(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	src := `
fn boom(n: int) -> int { return 10 / n }
try {
    par for i in 0..8 { let v = boom(i) }
} catch e { print("caught", e) }
`
	want := "caught division by zero\n"
	interpOut, err := runInterpSrc(src, "")
	if err != nil || interpOut != want {
		t.Fatalf("interp: %q, %v", interpOut, err)
	}
	nativeOut, err := runNativeSrc(src, "")
	if err != nil {
		t.Fatalf("native error: %v\noutput: %s", err, nativeOut)
	}
	if nativeOut != want {
		t.Fatalf("native: got %q want %q", nativeOut, want)
	}
}

func TestNativeDynamicStructFieldsAndFilter(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	src := `
struct Item { name: string, price: int }
fn get_name(v: any) -> string { return v.name }
fn main() {
    let items = [
        Item(name: "pen", price: 3),
        Item(name: "book", price: 15),
        Item(name: "lamp", price: 42),
    ]
    let expensive = items.filter(fn(it) => it.price >= 15)
    let names = expensive.map(fn(it) => it.name)
    print(names)
    print(get_name(items[0]), get_name(expensive[1]))
}
main()
`
	interpOut, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatalf("interp: %v", err)
	}
	nativeOut, err := runNativeSrc(src, "")
	if err != nil {
		t.Fatalf("native error: %v\noutput: %s", err, nativeOut)
	}
	if nativeOut != interpOut {
		t.Fatalf("native != interp:\n got: %q\nwant: %q", nativeOut, interpOut)
	}
}

func TestNativeThrowSafeDrops(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	src := `
struct Res { id: int }
impl Res {
    fn drop(self) { print("drop", self.id) }
}
fn inner_throw() {
    let r2 = Res(id: 2)
    throw "inner_boom"
}
fn outer_throw() {
    let r1 = Res(id: 1)
    inner_throw()
}
fn move_ret() -> Res {
    let r = Res(id: 9)
    return r
}
fn main() {
    try {
        let r0 = Res(id: 0)
        throw "local_boom"
    } catch e {
        print("catch1", e)
    }
    try {
        outer_throw()
    } catch e {
        print("catch2", e)
    }
    let kept = move_ret()
    print("before_end", kept.id)
}
main()
`
	interpOut, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatalf("interp: %v", err)
	}
	vmOut, err := runVMSrc(src, "")
	if err != nil {
		t.Fatalf("vm: %v", err)
	}
	nativeOut, err := runNativeSrc(src, "")
	if err != nil {
		t.Fatalf("native error: %v\noutput: %s", err, nativeOut)
	}
	if vmOut != interpOut {
		t.Fatalf("vm != interp:\n got: %q\nwant: %q", vmOut, interpOut)
	}
	if nativeOut != interpOut {
		t.Fatalf("native != interp:\n got: %q\nwant: %q", nativeOut, interpOut)
	}
}
