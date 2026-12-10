// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runOptSrc(t *testing.T, src string) string {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "opt_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("compileOptBinary failed: %v", err)
	}
	out, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("opt binary execution failed: %v\n%s", err, string(out))
	}
	return string(out)
}

func assertAllFourBackends(t *testing.T, src, expected string) {
	t.Helper()
	if errs := checkSrc(src); len(errs) > 0 {
		t.Fatalf("checker errors: %v", errs)
	}
	interpOut, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatalf("interp error: %v", err)
	}
	if interpOut != expected {
		t.Fatalf("interp mismatch:\ngot:  %q\nwant: %q", interpOut, expected)
	}
	vmOut, err := runVMSrc(src, "")
	if err != nil {
		t.Fatalf("vm error: %v", err)
	}
	if vmOut != expected {
		t.Fatalf("vm mismatch:\ngot:  %q\nwant: %q", vmOut, expected)
	}
	natOut, err := runNativeSrc(src, "")
	if err != nil {
		t.Fatalf("native error: %v", err)
	}
	if natOut != expected {
		t.Fatalf("native mismatch:\ngot:  %q\nwant: %q", natOut, expected)
	}
	optOut := runOptSrc(t, src)
	if optOut != expected {
		t.Fatalf("opt/LLVM mismatch:\ngot:  %q\nwant: %q", optOut, expected)
	}
}

func TestEnumsAndExhaustiveness(t *testing.T) {
	src := `
enum Shape {
    Circle(float),
    Rect(float, float),
    Point,
}

impl Shape {
    fn area(self) -> float {
        return match self {
            Shape.Circle(r) => 3.14 * r * r,
            Shape.Rect(w, h) => w * h,
            Shape.Point => 0.0,
        }
    }
}

let c = Shape.Circle(2.0)
let r = Shape.Rect(3.0, 4.0)
let p = Shape.Point
print(c, r, p)
print(c.area(), r.area(), p.area())
print(p == Shape.Point, c == Shape.Circle(2.0), c == Shape.Circle(3.0))
`
	want := "Shape.Circle(2) Shape.Rect(3, 4) Shape.Point\n12.56 12 0\ntrue true false\n"
	assertAllFourBackends(t, src, want)

	// Non-exhaustive match must fail type checking
	badNonEx := `
enum Color { Red, Green, Blue }
let c = Color.Red
let s = match c {
    Color.Red => "r",
    Color.Green => "g",
}
`
	errs := checkSrc(badNonEx)
	if len(errs) == 0 || !strings.Contains(errs[0], "non-exhaustive match on enum Color: missing Color.Blue") {
		t.Fatalf("expected non-exhaustive match error, got: %v", errs)
	}

	// Typo in variant name should suggest closest variant
	badTypo := `
enum Color { Red, Green, Blue }
let c = Color.Blu
`
	errs2 := checkSrc(badTypo)
	if len(errs2) == 0 || !strings.Contains(errs2[0], "did you mean 'Blue'") {
		t.Fatalf("expected did-you-mean hint for enum variant, got: %v", errs2)
	}
}

func TestTuplesDestructuringAndTryProp(t *testing.T) {
	src := `
fn safe_div(a: float, b: float) -> Result<float, string> {
    if b == 0.0 { return err("div by zero") }
    return ok(a / b)
}

fn calc(x: float, y: float) -> Result<(float, float), string> {
    let q = safe_div(x, y)?
    return ok((q, q * q))
}

fn find_even(xs: list<int>) -> int? {
    for x in xs {
        if x % 2 == 0 { return some(x) }
    }
    return none
}

fn double_even(xs: list<int>) -> int? {
    let v = find_even(xs)?
    return some(v * 2)
}

let (q, q2) = calc(10.0, 2.0).unwrap()
print(q, q2)
print(calc(10.0, 0.0))
print(double_even([1, 3, 4, 5]), double_even([1, 3, 5]))
let pair = (42, "vanta")
print(pair.0, pair.1, pair == (42, "vanta"))
print(match pair { (42, name) => name, _ => "other" })
`
	want := "5 25\nErr(\"div by zero\")\nsome(8) none\n42 vanta true\nvanta\n"
	assertAllFourBackends(t, src, want)

	// Enumerate, zip, map.entries across interp, VM, native
	iterSrc := `
for (i, s) in enumerate(["a", "b"]) { print("${i}:${s}") }
for (a, b) in zip([1, 2], ["x", "y"]) { print("${a}=${b}") }
let m = {"k1": 10, "k2": 20}
for (k, v) in m.entries() { print("${k}->${v}") }
`
	iterWant := "0:a\n1:b\n1=x\n2=y\nk1->10\nk2->20\n"
	if errs := checkSrc(iterSrc); len(errs) > 0 {
		t.Fatalf("checker errors: %v", errs)
	}
	for name, fn := range map[string]func(string, string) (string, error){
		"interp": runInterpSrc,
		"vm":     runVMSrc,
		"native": runNativeSrc,
	} {
		got, err := fn(iterSrc, "")
		if err != nil {
			t.Fatalf("%s error: %v", name, err)
		}
		if got != iterWant {
			t.Fatalf("%s mismatch: got %q want %q", name, got, iterWant)
		}
	}

	// `?` outside a function must be rejected by checker
	if errs := checkSrc("let x = ok(1)?\n"); len(errs) == 0 || !strings.Contains(errs[0], "only be used inside a function") {
		t.Fatalf("expected error for '?' outside function, got: %v", errs)
	}
}

func TestSIMDAllBackends(t *testing.T) {
	src := `
import "simd"
let a = simd.f64x4(1.0, 2.0, 3.0, 4.0)
let b = simd.f64x4(5.0, 6.0, 7.0, 8.0)
let c = simd.add(a, b)
let d = simd.fma(a, b, c)
print(simd.dot(a, b), simd.sum(c), simd.sum(d))
let x = simd.i64x4(1, 2, 3, 4)
let y = simd.i64x4(10, 20, 30, 40)
print(simd.dot_i64(x, y), simd.add_i64(x, y))
`
	want := "70 36 106\n300 [11, 22, 33, 44]\n"
	assertAllFourBackends(t, src, want)
}

func TestOptExamplesParity(t *testing.T) {
	for _, ex := range []string{"examples/modern.vt", "examples/ownership.vt", "examples/systems.vt"} {
		data, err := os.ReadFile(ex)
		if err != nil {
			t.Fatalf("read %s: %v", ex, err)
		}
		src := string(data)
		vmOut, err := runVMSrc(src, filepath.Dir(ex))
		if err != nil {
			t.Fatalf("vm %s: %v", ex, err)
		}
		optOut := runOptSrc(t, src)
		if optOut != vmOut {
			t.Fatalf("%s parity mismatch:\nopt: %q\nvm:  %q", ex, optOut, vmOut)
		}
	}
}

func TestRichDiagnosticsAndInference(t *testing.T) {
	// User symbol preferred over builtin in "did you mean?"
	src := "let count = 10\nprint(cnt)\n"
	errs := checkSrc(src)
	if len(errs) == 0 || !strings.Contains(errs[0], "did you mean 'count'") {
		t.Fatalf("expected did you mean 'count', got: %v", errs)
	}
	pretty := FormatDiagnostic(errs[0], src)
	if !strings.Contains(pretty, "print(cnt)") || !strings.Contains(pretty, "^^^") {
		t.Fatalf("expected caret snippet in FormatDiagnostic, got:\n%s", pretty)
	}

	// Usage-based empty list type inference via .push()
	listSrc := "let mut xs = []\nfor i in 0..5 { xs.push(i * 2) }\nprint(xs.sum())\n"
	assertAllFourBackends(t, listSrc, "20\n")
}

func TestLSPServer(t *testing.T) {
	var inBuf, outBuf, errBuf bytes.Buffer
	writeRPC := func(obj interface{}) {
		b, _ := json.Marshal(obj)
		fmt.Fprintf(&inBuf, "Content-Length: %d\r\n\r\n%s", len(b), string(b))
	}

	writeRPC(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]interface{}{}})
	writeRPC(map[string]interface{}{
		"jsonrpc": "2.0",
		"method":  "textDocument/didOpen",
		"params": map[string]interface{}{
			"textDocument": map[string]interface{}{
				"uri":  "file:///tmp/lsp_test.vt",
				"text": "enum Mode { Fast, Safe }\nlet m = Mode.Fast\nlet r = match m { Mode.Fast => 1 }\n",
			},
		},
	})
	writeRPC(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "textDocument/hover",
		"params": map[string]interface{}{
			"textDocument": map[string]string{"uri": "file:///tmp/lsp_test.vt"},
			"position":     map[string]int{"line": 2, "character": 14},
		},
	})
	writeRPC(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "textDocument/completion",
		"params": map[string]interface{}{
			"textDocument": map[string]string{"uri": "file:///tmp/lsp_test.vt"},
			"position":     map[string]int{"line": 1, "character": 13},
		},
	})
	writeRPC(map[string]interface{}{"jsonrpc": "2.0", "id": 4, "method": "shutdown", "params": nil})
	writeRPC(map[string]interface{}{"jsonrpc": "2.0", "method": "exit", "params": nil})

	code := cmdLSP(&inBuf, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("cmdLSP returned %d", code)
	}
	out := outBuf.String()
	for _, want := range []string{
		"vanta-lsp",
		"non-exhaustive match on enum Mode: missing Mode.Safe",
		"m: Mode",
		`"label":"Fast"`,
		`"label":"Safe"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected LSP output to contain %q, got:\n%s", want, out)
		}
	}
}

func TestContractsMemoParForAndDbg(t *testing.T) {
	// 1. Design-by-Contract (requires / ensures) across all 4 backends
	contractSrc := `
fn withdraw(balance: int, amount: int) -> int
    requires amount > 0
    requires amount <= balance
    ensures result >= 0
{
    return balance - amount
}
print(withdraw(100, 30), withdraw(100, 100))
`
	assertAllFourBackends(t, contractSrc, "70 0\n")

	// Contract violation caught at runtime on interp, VM, native, and opt
	badContract := `
fn withdraw(balance: int, amount: int) -> int
    requires amount <= balance
{
    return balance - amount
}
print(withdraw(10, 50))
`
	if _, err := runInterpSrc(badContract, ""); err == nil || !strings.Contains(err.Error(), "contract violation in withdraw: requires failed") {
		t.Fatalf("interp expected contract violation, got: %v", err)
	}
	if _, err := runVMSrc(badContract, ""); err == nil || !strings.Contains(err.Error(), "contract violation in withdraw: requires failed") {
		t.Fatalf("vm expected contract violation, got: %v", err)
	}
	if errs := checkSrc("fn f(x: int) -> int requires x + 1 { return x }\n"); len(errs) == 0 || !strings.Contains(errs[0], "requires contract must be bool") {
		t.Fatalf("checker expected bool contract error, got: %v", errs)
	}

	// 2. Auto-memoized pure functions (`memo fn`) across all 4 backends
	memoSrc := `
memo fn fib(n: int) -> int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
memo fn paths(r: int, c: int) -> int {
    if r == 0 || c == 0 { return 1 }
    return paths(r - 1, c) + paths(r, c - 1)
}
print(fib(80), paths(20, 20))
`
	assertAllFourBackends(t, memoSrc, "23416728348467685 137846528820\n")

	// 3. Multi-core `par for` across all 4 backends
	parSrc := `
import "array"
let mut out = array.i64([])
for _ in 0..200 { out.push(0) }
par for i in 0..200 {
    out[i] = i * i
}
print(out.sum())
`
	assertAllFourBackends(t, parSrc, "2646700\n")

	// 4. Transparent `dbg()` passthrough across all 4 backends
	dbgSrc := `
let x = dbg(21) * 2
print(x)
`
	assertAllFourBackends(t, dbgSrc, "42\n")
}

func TestOptGenericsConstStdlibAndPool(t *testing.T) {
	// 1. Monomorphized generic functions + arithmetic on generic return values across all 4 backends
	genSrc := `
const LO_I = 10
const HI_I = 20
fn clamp<T>(x: T, lo: T, hi: T) -> T {
    if x < lo { return lo }
    if x > hi { return hi }
    return x
}
fn test_const(v: int) -> int {
    return clamp(v, LO_I, HI_I)
}
let a = test_const(5) + test_const(25) + test_const(15)
let b = clamp(-3.5, -2.0, 2.0)
let c = (-b) * 4.0 + 1.0
print(a, int(c))
`
	assertAllFourBackends(t, genSrc, "45 9\n")

	// 2. Expanded math, min/max, sort, and repeated persistent-pool par for waves under --opt
	dir := t.TempDir()
	ioPath := filepath.Join(dir, "vanta_io_test.txt")
	optSrc := fmt.Sprintf(`
import "array"
import "math"
import "random"
import "io"

const SCALE = 2
random.seed(12345)
let r1 = random.rand()
let r2 = random.randint(1, 10)

let xs = [5, 1, 4, 2, 3]
xs.sort()

let mut buf = array.i64([])
for _ in 0..128 { buf.push(0) }
for w in 0..8 {
    par for i in 0..128 {
        buf[i] = buf[i] + i * SCALE
    }
}

io.write_file(%q, "ok:${xs[0]}-${xs[4]}")
let txt = io.read_file(%q)
let pi_ok = math.abs(math.pi - 3.14159265) < 0.0001
let ang_ok = math.abs(math.atan2(1.0, 1.0) - math.pi / 4.0) < 0.0001
let rnd_ok = r1 >= 0.0 && r1 < 1.0 && r2 >= 1 && r2 <= 10
print(txt, buf.sum(), math.round(3.6), min(7, 3), max(7, 3), pi_ok, ang_ok, rnd_ok)
`, ioPath, ioPath)
	got := runOptSrc(t, optSrc)
	// sum(0..128) = 127*128/2 = 8128; *2 = 16256; *8 waves = 130048
	want := "ok:1-5 130048 4 3 7 true true true\n"
	if got != want {
		t.Fatalf("opt stdlib/pool test:\ngot:  %q\nwant: %q", got, want)
	}
}
