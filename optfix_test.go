// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Regression tests for memory-safety and correctness fixes in the --opt
// (Vanta -> C11 -> clang) backend. Every program is run on the tree-walking
// interpreter (the reference) and as a compiled --opt binary; the outputs
// must be byte-identical.

// optfixExec compiles src with --opt and runs it, returning stdout, stderr
// and the exit code.
func optfixExec(t *testing.T, src string) (string, string, int) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	bin := filepath.Join(t.TempDir(), "optfix_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("compileOptBinary failed: %v", err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running opt binary: %v", err)
		}
		code = ee.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

// optfixSame requires --opt to print exactly what the interpreter prints.
func optfixSame(t *testing.T, src string) string {
	t.Helper()
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter (reference) failed: %v\noutput so far: %q", err, want)
	}
	got, stderr, code := optfixExec(t, src)
	if code != 0 {
		t.Fatalf("opt binary exited %d\nstdout: %q\nstderr: %q", code, got, stderr)
	}
	if got != want {
		t.Fatalf("--opt output differs from --interp\n opt:    %q\n interp: %q", got, want)
	}
	return got
}

// optfixCompileErr requires `--opt` to reject src with a clean, positioned
// diagnostic (never a Go panic, never invalid C). The diagnostic may come from
// the type checker or from the code generator's own guard, so any one of the
// wantAny fragments is accepted.
func optfixCompileErr(t *testing.T, src string, wantAny ...string) {
	t.Helper()
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, err = TranspileOptC(prog, "test.vt")
	if err == nil {
		t.Fatalf("expected an --opt compile error (one of %q), got none", wantAny)
	}
	msg := err.Error()
	if strings.Contains(msg, "internal compiler error") || !strings.HasPrefix(msg, "test.vt:") {
		t.Fatalf("expected a clean positioned diagnostic, got %q", msg)
	}
	for _, w := range wantAny {
		if strings.Contains(msg, w) {
			return
		}
	}
	t.Fatalf("--opt error %q contains none of %q", msg, wantAny)
}

// Bug 1: list / array / string indexing is bounds-checked, raises the same
// catchable error as the interpreter, and supports negative indices.
func TestOptFixBoundsChecks(t *testing.T) {
	out := optfixSame(t, `
import "array"
let mut xs = [1, 2, 3]
print(xs[0], xs[-1], xs[-3])
fn at(l: list<int>, i: int) -> int { return l[i] }
fn setat(l: &mut list<int>, i: int, v: int) { l[i] = v }
for i in [3, -4, 100, -100, 9223372036854775807] {
    try { print(at(xs, i)) } catch e { print("c", e) }
}
try { setat(&mut xs, 100000000, 1) } catch e { print("c", e) }
try { xs[3] = 1 } catch e { print("c", e) }
try { xs[-4] = 1 } catch e { print("c", e) }
try { xs[7] += 1 } catch e { print("c", e) }
xs[-1] = 99
print(xs)
let g = [[1, 2], [3]]
print(g[1][0], g[-1][-1])
try { print(g[1][1]) } catch e { print("c", e) }
try { print(g[2][0]) } catch e { print("c", e) }
let fs = [1.5, 2.5]
let bs = [true, false]
let ss = ["a", "b"]
try { print(fs[2]) } catch e { print("c", e) }
try { print(bs[2]) } catch e { print("c", e) }
try { print(ss[-3]) } catch e { print("c", e) }
print(fs[-1], bs[-1], ss[-1])
let e0: list<int> = []
try { print(e0[0]) } catch e { print("c", e) }
let mut arr = array.f64([1.5, 2.5, 3.5])
print(arr[-1])
try { print(arr[3]) } catch e { print("c", e) }
try { arr[-9] = 1.0 } catch e { print("c", e) }
let s = "héllo"
print(s[0], s[1], s[-1], len(s), s.len())
try { print(s[5]) } catch e { print("c", e) }
let mut i = 0
let mut tot = 0
while i < len(xs) && xs[i] > 0 { tot += xs[i]; i += 1 }
print(tot, i)
`)
	for _, want := range []string{"c list index out of range (len 3)", "c array index out of range (len 3)", "c string index out of range", "[1, 2, 99]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
}

// Bug 1 (related): growing or shrinking a list / map while iterating it must
// never touch freed memory.
func TestOptFixMutationDuringIteration(t *testing.T) {
	optfixSame(t, `
let mut ys = [1, 2, 3]
for y in ys { if len(ys) < 5000 { ys.push(y) } }
print(len(ys), ys[4999])
let mut zs = [1, 2, 3, 4, 5, 6]
let mut seen = 0
for z in zs { seen += z; zs.pop() }
print(seen, len(zs))
let mut m = {1: 1}
let mut steps = 0
for k in m { for j in 0..500 { m[k + j + 1] = j }; steps += 1 }
print(m.len(), steps)
`)
}

// Bug 1 (related): raw buffer accessors are bounds-checked.
func TestOptFixRawBufferBounds(t *testing.T) {
	out, _, code := optfixExec(t, `
import "raw"
let mut b = raw.alloc(8)
b[0] = 255
b.put_u32(4, 7)
print(b[0], b.u32_at(4), b[-1])
try { print(b[8]) } catch e { print("c", e) }
try { b[8] = 1 } catch e { print("c", e) }
try { print(b.u32_at(5)) } catch e { print("c", e) }
try { b.put_u64(1, 9) } catch e { print("c", e) }
try { print(b.u16_at(-1)) } catch e { print("c", e) }
print("done")
`)
	want := "255 7 0\n" + strings.Repeat("c bytes index out of range (len 8)\n", 5) + "done\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d\n got: %q\nwant: %q", code, out, want)
	}
}

// Bug 2: integer division / modulo by zero, overflow, INT64_MIN / -1,
// out-of-range shifts, and NaN/Inf/out-of-range int(float) are catchable
// errors; wrapping_add / wrapping_sub / wrapping_mul wrap explicitly.
func TestOptFixIntegerSemantics(t *testing.T) {
	out := optfixSame(t, `
fn d(a: int, b: int) -> int { return a / b }
fn m(a: int, b: int) -> int { return a % b }
fn sh(a: int, b: int) -> int { return a << b }
fn sr(a: int, b: int) -> int { return a >> b }
fn pw(a: int, b: int) -> int { return a ** b }
fn mul(a: int, b: int) -> int { return a * b }
let mn = -9223372036854775807 - 1
let mx = 9223372036854775807
print(d(7, -1), m(7, -1), d(-7, 2), m(-7, 2))
try { print(d(mn, -1)) } catch e { print("c", e) }
try { print(m(mn, -1)) } catch e { print("c", e) }
try { print(mx + 1) } catch e { print("c", e) }
try { print(mn - 1) } catch e { print("c", e) }
try { print(mx * 2) } catch e { print("c", e) }
try { print(mul(mx, mx)) } catch e { print("c", e) }
try { print(-mn) } catch e { print("c", e) }
try { print(abs(mn)) } catch e { print("c", e) }
print(wrapping_add(mx, 1), wrapping_sub(mn, 1), wrapping_mul(mx, 2), abs(-3))
print(sh(1, 63), sr(-8, 1), 1 << 3, 256 >> 4)
try { print(sh(1, 64)) } catch e { print("c", e) }
try { print(sr(8, 64)) } catch e { print("c", e) }
try { print(sh(1, -1)) } catch e { print("c", e) }
try { print(sr(1, -1)) } catch e { print("c", e) }
try { print(d(1, 0)) } catch e { print("c", e) }
try { print(m(1, 0)) } catch e { print("c", e) }
try { print(1 / 0) } catch e { print("c", e) }
print(pw(2, 10), pw(3, 0), pw(-2, 63), 1 ** 1000000000, 2 ** -1, 2 ** -2)
try { print(pw(2, 63)) } catch e { print("c", e) }
print(int(3.99), int(-3.99), int(-9223372036854775808.0))
try { print(int(1e300)) } catch e { print("c", e) }
try { print(int(0.0 / 0.0)) } catch e { print("c", e) }
try { print(int(1.0 / 0.0)) } catch e { print("c", e) }
let mut q = 100
q /= 7
q %= 5
q <<= 3
q >>= 1
q **= 2
print(q)
try { q /= 0 } catch e { print("c", e, q) }
try { q %= 0 } catch e { print("c", e, q) }
let mut xs = [10, 20, 30]
xs[1] /= 3
xs[-1] %= 7
xs[0] += 5
print(xs)
try { xs[0] /= 0 } catch e { print("c", e, xs) }
let mut f = 7.5
f /= 2
print(f, 7.0 / 0.0, 7.5 % 2.0, 1.0 / 3.0, 2.0 ** 0.5)
struct P { n: int }
let mut p = P(n: 9)
p.n /= 2
p.n %= 3
print(p.n)
let mut cm = {"a": 10}
cm["a"] /= 3
print(cm)
try { cm["a"] %= 0 } catch e { print("c", e) }
try { cm["missing"] += 4 } catch e { print("c", e) }
`)
	for _, want := range []string{
		"c division by zero",
		"c modulo by zero",
		"c negative shift count",
		"c shift count out of range",
		"c integer overflow",
		"c cannot convert NaN to int",
		"c cannot convert inf to int",
		"-7 0 -3 -1",
		"-9223372036854775808 9223372036854775807 -2 3",
		"1024 1 -9223372036854775808 1 0.5 0.25",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
}

// Bug 3: return / break / continue out of a try pops the handler, finally
// always runs, and locals assigned in try keep their value in catch.
func TestOptFixTryCatchFinally(t *testing.T) {
	out := optfixSame(t, `
fn a(x: int) -> int {
    try { return x } catch e { return -1 } finally { print("finally", x) }
    return 0
}
fn b(x: int) -> int {
    try { throw "boom" } catch e { return x + 1 } finally { print("finally b") }
    return 0
}
fn c() -> int {
    let mut n = 0
    for i in 0..5 {
        try {
            if i == 1 { continue }
            if i == 3 { break }
            n += 10
        } catch e { print("never") } finally { n += 1 }
    }
    return n
}
fn d() -> int {
    let mut r = 0
    try {
        try { r = 1; throw "inner" } catch e { r += 10; throw "from-catch" } finally { r += 100; print("inner finally") }
    } catch e2 { print("outer", e2, r) }
    return r
}
fn deep(n: int) -> int {
    if n == 0 { throw "bottom" }
    try { return deep(n - 1) } catch e { throw "rethrown" }
    return 0
}
fn t6(x: int) -> int {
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
fn w() -> int {
    let mut i = 0
    while true {
        try { i += 1; if i > 3 { return i } } catch e { print("x") } finally { print("f", i) }
    }
    return -1
}
print(a(5), b(1), c(), d())
// more nested handlers than the old fixed 64-entry jmp_buf table could hold
try { print(deep(200)) } catch e { print(e) }
print(t6(0), t6(1), w())
let mut xs: list<int> = []
let mut cnt = 0
let mut s = "a"
struct P { x: int, y: int }
let mut p = P(x: 1, y: 2)
try {
    xs.push(1); xs.push(2); cnt += 1; s += "b"; p.x = 42
    let z = xs[10]
    print("no", z)
} catch e { print("caught", e, xs, cnt, s, p) }
for i in 0..3 {
    try { if i == 1 { break } } catch e { print("handler ran:", e, "i =", i) }
}
print("loop done")
try { throw "after-break" } catch e { print("ok", e) }
`)
	for _, want := range []string{"finally 5\n", "inner finally\nouter from-catch 111\n", "caught list index out of range (len 2) [1, 2] 1 ab P(x: 42, y: 2)\n", "1 11 4\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
	if strings.Contains(out, "handler ran") {
		t.Errorf("a stale try handler ran after break: %q", out)
	}
}

// Bug 3a: after `break` leaves a try, a later uncaught throw must terminate
// the program (not jump into the dead handler), with stdout flushed first.
func TestOptFixUncaughtAfterBreakAndFlush(t *testing.T) {
	stdout, stderr, code := optfixExec(t, `
for i in 0..3 {
    try { if i == 1 { break } } catch e { print("handler ran:", e, "i =", i) }
}
print("loop done")
throw "uncaught"
print("unreachable")
`)
	if code != 1 || stdout != "loop done\n" || !strings.Contains(stderr, "uncaught") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	stdout, stderr, code = optfixExec(t, `
fn d(a: int, b: int) -> int { return a / b }
print("before")
print(d(1, 0))
print("unreachable")
`)
	if code != 1 || stdout != "before\n" || !strings.Contains(stderr, "division by zero") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	stdout, stderr, code = optfixExec(t, `
let xs = [1, 2, 3]
fn at(l: list<int>, i: int) -> int { return l[i] }
print("before")
print(at(xs, 3))
`)
	if code != 1 || stdout != "before\n" || !strings.Contains(stderr, "list index out of range (len 3)") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// Bug 4: contract violations are catchable; uncaught they still abort with
// the same message.
func TestOptFixContractsCatchable(t *testing.T) {
	out := optfixSame(t, `
fn pos(n: int) -> int
    requires n >= 0
{ return n }
fn clamp(n: int) -> int
    ensures result <= 10
{ return n }
try { print(pos(-1)) } catch e { print("caught", e) }
try { print(clamp(11)) } catch e { print("caught", e) }
print(pos(3), clamp(4))
print("after")
`)
	if !strings.Contains(out, "caught contract violation in pos: requires failed: n >= 0\n") {
		t.Errorf("unexpected output %q", out)
	}
	stdout, stderr, code := optfixExec(t, `
fn pos(n: int) -> int
    requires n >= 0
{ return n }
print("before")
print(pos(-1))
`)
	if code != 1 || stdout != "before\n" || strings.TrimSpace(stderr) != "test.vt:3:16: contract violation in pos: requires failed: n >= 0" {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// Bug 5: programs that used to crash the code generator or produce invalid C.
func TestOptFixCodegenRobustness(t *testing.T) {
	optfixCompileErr(t, "struct P { x: int, y: string }\nlet q = P(1, \"a\", 3)\nprint(q)\n", "struct P expects 2 field(s), got 3", "too many arguments for struct P")
	optfixCompileErr(t, "struct P { x: int, y: string }\nlet q = P(x: 1)\nprint(q)\n", "missing field 'y' for struct P", "missing field(s) 'y'")
	optfixCompileErr(t, "let n = 1000\nlet mut out = [0] * n\nprint(len(out))\n", "operator * requires numbers")
	optfixSame(t, `
let m = {"a": 1}
print(m.get("a"), m.get("b"))
let c: map<int, int> = {}
let mut c2: map<int, int> = {}
c2[1] = (c2[1] ?? 0) + 5
c2[1] = (c2[1] ?? 0) + 5
print(c2[1], c.len(), c2)
let el: list<float> = []
print(el, len(el))
struct P { x: int, y: string }
print(P(1, "a"), P(y: "b", x: 2))
`)
}

// Bug 5: an unexpected panic inside the code generator is reported as an
// internal compiler error, never as a Go stack trace.
func TestOptFixInternalErrorIsReported(t *testing.T) {
	prog := []Stmt{&ExprStmt{Expr: &CallExpr{Fn: &VarExpr{Name: "print"}, Args: []Expr{nil}}}}
	_, _, err := TranspileOptCEx(prog, "broken.vt", optBuildOpts{})
	if err == nil {
		t.Fatalf("expected an error for a malformed AST")
	}
	if !strings.Contains(err.Error(), "internal compiler error in --opt") {
		t.Fatalf("error %q does not mention an internal compiler error", err.Error())
	}
}

// Bug 6: print of maps / nested lists / lists of structs, shortest
// round-trip floats, and NUL bytes in string literals.
func TestOptFixOutputFidelity(t *testing.T) {
	out := optfixSame(t, `
struct P { x: int, name: string }
enum Sh { Circle(float), Sq(int), Unit }
let m = {"b": 2, "a": 1, "c": 3}
print(m)
print({1: "x", 10: "y", 2: "z"}, {true: 1, false: 0}, {1.5: [1, 2], 0.25: [3]})
print([[1, 2], [3]], [[1.5], [2.0, 2.25]], [["a"], ["b", "c"]], [[[1]]])
print([P(x: 1, name: "n\"q")], [Sh.Circle(1.5), Sh.Sq(2), Sh.Unit], [(1, "a"), (2, "b")])
print([some(1), none], {"k": [P(x: 2, name: "z")]})
print(["a\"b", "c\nd", "t\tt", "é"], (1,), (1, "x"))
print(0.1 + 0.2, 1.0 / 3.0, 123456789.123456789, 1e6, 123456.0, 1e-5, 0.00012, 5e-324, 1.7976931348623157e308, 2.5, 100.0, -0.0, 1e21, 123456789012345680.0)
print([0.1, 1e100, -2.5e-10])
let z = 0.0
print(1.0 / z, -1.0 / z, z / z)
let s = "A\0end"
print(s, len(s))
print("tab\there", "q\"q", "back\\slash", "é✓", "what??/", "100%d")
print(str(0.1 + 0.2), "${1.0 / 3.0}", "v=${2.0}")
`)
	for _, want := range []string{"0.30000000000000004 0.3333333333333333 1.2345678912345679e+08", "{\"a\": 1, \"b\": 2, \"c\": 3}\n", "[[1, 2], [3]]", "A\x00end 5\n", "[P(x: 1, name: \"n\\\"q\")]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q is missing %q", out, want)
		}
	}
}

// Bug 6: float formatting matches the interpreter on a broad sample.
func TestOptFixFloatFormattingSample(t *testing.T) {
	rng := rand.New(rand.NewSource(20261209))
	var sb strings.Builder
	vals := []float64{0, 1, -1, 0.5, 1e5, 999999, 1e6, 1234567, 1e-4, 9.999e-5, 1e15, 1e16, 1e17, 123456789012345678, 4.9e-324, 2.2250738585072014e-308, 2.225073858507201e-308, 1.7976931348623157e308, 0.1, 0.2, 0.3, 1.0 / 3, 2.0 / 3, 100, 1e22, 1e23, 5e-7}
	for i := 0; i < 150; i++ {
		vals = append(vals, math.Float64frombits(rng.Uint64()))
		vals = append(vals, (rng.Float64()-0.5)*math.Pow(10, float64(rng.Intn(40)-20)))
		vals = append(vals, float64(rng.Intn(2000000)-1000000)/float64(int(1)<<uint(rng.Intn(12))))
	}
	n := 0
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		lit := strconv.FormatFloat(math.Abs(v), 'e', 17, 64)
		if v < 0 || (v == 0 && math.Signbit(v)) {
			lit = "-" + lit
		}
		fmt.Fprintf(&sb, "print(%s)\n", lit)
		n++
	}
	out := optfixSame(t, sb.String())
	if got := strings.Count(out, "\n"); got != n {
		t.Fatalf("expected %d lines, got %d", n, got)
	}
}

// Bug 7: keys() / values() / entries() / print use the interpreter's order.
func TestOptFixMapOrder(t *testing.T) {
	out := optfixSame(t, `
let im = {3: "c", 1: "a", 2: "b", 10: "j", 100: "k"}
print(im.keys())
print(im.values())
for (k, v) in im.entries() { print(k, v) }
print(im)
let mut sm: map<string, int> = {}
for w in ["pear", "apple", "fig", "banana", "Zed", "apple2"] { sm[w] = len(w) }
sm.delete("fig")
print(sm.keys(), sm.values(), sm)
for (k, v) in sm.entries() { print(k, v) }
`)
	if !strings.HasPrefix(out, "[1, 10, 100, 2, 3]\n[\"a\", \"j\", \"k\", \"b\", \"c\"]\n") {
		t.Errorf("unexpected order: %q", out)
	}
}

// Identifiers that look like runtime helpers must not collide with them.
func TestOptFixNoRuntimeNameCollision(t *testing.T) {
	optfixSame(t, `
let xs = [5, 6, 7]
let idx = 2
let idiv = 3
let shl = 1
let raise = 4
print(xs[idx], xs[idx - idiv], idx / idiv, idx << shl, raise)
`)
}

// Checked places everywhere: through &mut, struct fields, call results, raw
// buffers, fixed arrays, memoized contracts, and try inside called functions.
func TestOptFixCheckedPlaces(t *testing.T) {
	optfixSame(t, `
import "raw"
import "array"
struct Bag { items: list<int>, n: int }
fn inc(p: &mut int) { *p += 1; *p *= 3; *p /= 2 }
fn mk() -> list<int> { return [4, 5, 6] }
fn first(l: list<int>) -> int { return l[0] }
let mut v = 5
inc(&mut v)
print(v)
let mut bag = Bag(items: [1, 2, 3], n: 0)
for x in bag.items { bag.n += x }
for x in mk() { bag.n += x }
bag.items[1] *= 10
bag.items[-1] -= 1
print(bag, mk()[1], mk()[-1], first(mk()))
try { print(mk()[3]) } catch e { print("c", e) }
let flags = [true, false, true]
let mut c = 0
for f in flags { if f { c += 1 } }
print(c)
let mut s = ""
for i in 0..5 { s += "x"; s = s + "${i}" }
print(s, len(s))
let mut i = 0
while mk()[i] < 6 { i += 1 }
print(i)
let mut b = raw.alloc(4)
b[0] = 250
b[0] += 10
b[1] = b[0] / 2
print(b[0], b[1], len(b))
let mut a = array.i64([1, 2, 3])
a[0] += 41
a[2] <<= 4
print(a, a.sum())
memo fn fib(n: int) -> int
    requires n >= 0
{ if n < 2 { return n } return fib(n - 1) + fib(n - 2) }
print(fib(50))
try { print(fib(-1)) } catch e { print("c", e) }
fn safe_div(a: int, b: int) -> int {
    try { return a / b } catch e { return 0 } finally { }
    return -1
}
let mut acc = 0
for k in -3..4 { acc += safe_div(100, k) }
print(acc)
fn opt_get(m: map<string, int>, k: string) -> int {
    match m.get(k) { some(v) => { return v } none => { return -1 } }
    return -2
}
print(opt_get({"a": 7}, "a"), opt_get({"a": 7}, "b"))
`)
}

// Stage 3.3 parity: slices, defer, UTF-8 string loops, capturing/mutating closures,
// nested recursive fns, lambdas in lists, untyped [], Unicode case, generators,
// and missing map key semantics.
func TestOptFixStage3Parity(t *testing.T) {
	optfixSame(t, `
// 1. Slices on list & UTF-8 string (including negative indices and .slice())
let xs = [10, 20, 30, 40, 50]
print(xs[1:4], xs[-2:], xs.slice(0, 3))
let greet = "café 🌍!"
print(greet[1:4], greet[-2:], greet[0:4])

// 2. defer: LIFO order, immediate arg eval, early return, throw unwind
fn test_defer(flag: bool) -> int {
    let mut k = 1
    defer print("first", k)
    k = 2
    defer print("second", k)
    if flag {
        return 77
    }
    return 88
}
print(test_defer(true), test_defer(false))
fn defer_throw() {
    defer print("unwind")
    throw "boom"
}
try {
    defer_throw()
} catch e {
    print("caught", e)
}

// 3. for ch in s UTF-8 rune iteration
let mut runes: list<string> = []
for ch in "hé🌍" {
    runes.push(ch)
}
print(runes, len("hé🌍"))

// 4. Closures capturing & mutating locals, nested recursive FnDecl, lambdas in lists
let mut total = 0
let inc = fn(d: int) { total += d }
inc(5)
inc(7)
print("total", total)

fn outer(n: int) -> int {
    fn rec(k: int) -> int {
        if k <= 1 { return 1 }
        return k * rec(k - 1)
    }
    return rec(n)
}
print("fact", outer(5))

let fs = [fn(x: int) => x + 1, fn(x: int) => x * 10]
print(fs[0](4), fs[1](4))
fn make_adder(base: int) -> fn(int) -> int {
    return fn(v: int) => base + v
}
print(make_adder(5)(3))

// 5. Untyped []
fn mk_empty() -> list<int> { return [] }
let mut empty = []
empty.push(11)
empty.push(22)
let mut empty2 = mk_empty()
empty2.push(33)
print(empty, empty2)

// 6. Unicode upper/lower
print("café".upper(), "CAFÉ".lower())
print("über".upper(), "ÜBER".lower())
print("αβγ".upper(), "ΑΒΓ".lower())
print("привет".upper(), "ПРИВЕТ".lower())

// 7. Generators
fn count(limit: int) {
    let mut i = 0
    while i < limit {
        yield i * 2
        i += 1
    }
}
let g = count(5)
print(g.next(), g.next())
g.close()
print(g.next())
let mut sum_g = 0
for v in count(4) {
    sum_g += v
}
print("sum_g", sum_g)

// 8. Missing map keys
let m = {"a": 10}
print(m["missing"], m["missing"] == none, m["missing"] != none, m["a"] == none, m["a"] != none)
let opt_v: int? = m["missing"]
let fallback = m["missing"] ?? 99
print(opt_v, fallback)
try {
    let bad = m["missing"] + 1
    print(bad)
} catch e {
    print("missing_err")
}
`)
}
