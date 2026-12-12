// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// vmfixBoth runs src on the tree-walking interpreter and the bytecode VM
// and requires both to print exactly want.
func vmfixBoth(t *testing.T, name, src, want string) {
	t.Helper()
	gotI, errI := runInterpSrc(src, ".")
	if errI != nil {
		t.Errorf("%s: interp error: %v (output %q)", name, errI, gotI)
	} else if gotI != want {
		t.Errorf("%s: interp output\n got: %q\nwant: %q", name, gotI, want)
	}
	gotV, errV := runVMSrc(src, ".")
	if errV != nil {
		t.Errorf("%s: vm error: %v (output %q)", name, errV, gotV)
	} else if gotV != want {
		t.Errorf("%s: vm output\n got: %q\nwant: %q", name, gotV, want)
	}
}

// vmfixBothErr runs src on both backends, requiring the output want and
// an error containing errSub (and not containing notSub, when set).
func vmfixBothErr(t *testing.T, name, src, want, errSub, notSub string) {
	t.Helper()
	check := func(backend, got string, err error) {
		if got != want {
			t.Errorf("%s: %s output\n got: %q\nwant: %q", name, backend, got, want)
		}
		if err == nil {
			t.Errorf("%s: %s: expected an error containing %q, got none", name, backend, errSub)
			return
		}
		if !strings.Contains(err.Error(), errSub) {
			t.Errorf("%s: %s: error %q does not contain %q", name, backend, err.Error(), errSub)
		}
		if notSub != "" && strings.Contains(err.Error(), notSub) {
			t.Errorf("%s: %s: error %q must not contain %q", name, backend, err.Error(), notSub)
		}
	}
	gotI, errI := runInterpSrc(src, ".")
	check("interp", gotI, errI)
	gotV, errV := runVMSrc(src, ".")
	check("vm", gotV, errV)
}

// Bug 1: return/break/continue out of a try without finally must pop the
// try's handler, so a later throw never runs the dead catch block.
func TestVMFixEarlyExitPopsHandler(t *testing.T) {
	vmfixBothErr(t, "return from try/catch", `
fn early(x: int) -> int {
    try { return x } catch e { print("handler ran:", e) }
    return 0
}
print(early(5))
throw "uncaught"
print("unreachable")
`, "5\n", "uncaught", "index out of range")

	vmfixBothErr(t, "return from try/catch then throw in callee", `
fn early(x: int) -> int {
    try { return x } catch e { print("handler ran:", e) }
    return 0
}
fn boom() { throw "from boom" }
print(early(5))
boom()
print("after boom")
`, "5\n", "from boom", "index out of range")

	vmfixBothErr(t, "break from try/catch", `
for i in 0..3 {
    try { if i == 1 { break } } catch e { print("handler ran:", e, "i =", i) }
}
print("loop done")
throw "uncaught"
print("unreachable")
`, "loop done\n", "uncaught", "")

	vmfixBoth(t, "continue from try/catch, outer try still live", `
fn run() -> int {
    let mut n = 0
    try {
        for i in 0..4 {
            try {
                if i % 2 == 0 { continue }
                n = n + i
            } catch e { print("inner (dead):", e) }
        }
        throw "after loop"
    } catch e {
        print("outer caught:", e)
    }
    return n
}
print(run())
`, "outer caught: after loop\n4\n")

	vmfixBoth(t, "return through nested tries", `
fn nested(x: int) -> int {
    try {
        try {
            try { return x } catch a { print("a", a) }
        } catch b { print("b", b) }
    } catch c { print("c", c) }
    return -1
}
fn outer() -> int {
    try {
        let v = nested(7)
        throw "boom"
    } catch e {
        print("outer caught:", e)
        return 1
    }
    return 0
}
print(outer())
`, "outer caught: boom\n1\n")

	vmfixBoth(t, "break leaves the try that encloses the loop installed", `
fn f() -> string {
    try {
        for i in 0..3 {
            try { if i == 1 { break } } catch e { print("inner", e) }
        }
        throw "late"
    } catch e {
        return "caught " + e
    } finally {
        print("finally once")
    }
    return "none"
}
print(f())
`, "finally once\ncaught late\n")

	vmfixBoth(t, "mixed finally and plain tries on return", `
fn g() -> int {
    try {
        try {
            try { return 3 } catch e { print("dead", e) }
        } finally { print("fin inner") }
    } catch e { print("dead2", e) }
    return 0
}
print(g())
try { throw "x" } catch e { print("top caught", e) }
`, "fin inner\n3\ntop caught x\n")
}

// Bug 2: `return f(x)` inside a try, or in a function with a pending
// defer, must not be tail-call-optimised.
func TestVMFixNoTailCallInTryOrDefer(t *testing.T) {
	vmfixBoth(t, "catch sees throw from returned call", `
fn f(b: int) -> int { throw "boom" }
fn g(x: int) -> int {
    try { return f(x) } catch e { print("caught:", e) }
    return -1
}
print(g(0))
`, "caught: boom\n-1\n")

	vmfixBoth(t, "finally and defer run after the callee", `
fn f() -> int { print("in f") return 1 }
fn g() -> int {
    try { return f() } finally { print("finally") }
    return 0
}
print(g())
fn h() -> int {
    defer print("deferred")
    return f()
}
print(h())
`, "in f\nfinally\n1\nin f\ndeferred\n1\n")

	vmfixBoth(t, "return call inside catch body runs before finally", `
fn f(tag: string) -> string { print("in f", tag) return tag }
fn g() -> string {
    try { throw "x" } catch e { return f("from catch") } finally { print("finally") }
    return "none"
}
print(g())
`, "in f from catch\nfinally\nfrom catch\n")

	vmfixBoth(t, "conditional defer, method tail call", `
struct C { n: int }
impl C {
    fn get(self) -> int { print("get") return self.n }
}
fn h(c: C, d: bool) -> int {
    if d { defer print("deferred") }
    return c.get()
}
print(h(C(n: 4), true))
print(h(C(n: 5), false))
`, "get\ndeferred\n4\nget\n5\n")

	vmfixBoth(t, "deep self tail recursion still optimised", `
fn count(n: int, acc: int) -> int {
    if n == 0 { return acc }
    return count(n - 1, acc + 1)
}
print(count(300000, 0))
`, "300000\n")
}

// Bug 3: option methods work on a bare none.
func TestVMFixOptionMethodsOnNone(t *testing.T) {
	vmfixBoth(t, "none methods", `
let o: int? = none
print(o.is_none())
print(o.is_some())
print(o.unwrap_or(1))
let s: int? = some(3)
print(s.is_none(), s.is_some(), s.unwrap_or(1), s.unwrap())
`, "true\nfalse\n1\nfalse true 3 3\n")

	vmfixBothErr(t, "unwrap on none", `
let o: int? = none
print("before")
print(o.unwrap())
`, "before\n", "unwrap on none", "")
}

// Bug 4: a Go panic inside the VM surfaces as a Vanta internal error
// with a source line, not a bare Go runtime message.
func TestVMFixInternalPanicReported(t *testing.T) {
	prog, err := ParseSource(`
let a = 1
let b = 2
`, "internal.vt")
	if err != nil {
		t.Fatal(err)
	}
	p, err := CompileProgram(prog, "internal.vt", ".")
	if err != nil {
		t.Fatal(err)
	}
	// corrupt the bytecode: popping a handler that was never pushed
	p.Script.Chunk.Code[0].Op = OpPopHandler
	var out, errOut strings.Builder
	code, rerr := RunCompiledProgram(p, strings.NewReader(""), &out, &errOut, nil)
	if code == 0 || rerr == nil {
		t.Fatalf("expected a non-zero exit and an error, got code=%d err=%v", code, rerr)
	}
	msg := rerr.Error()
	if !strings.Contains(msg, "internal VM error") || !strings.Contains(msg, "internal.vt:") {
		t.Errorf("internal error not reported cleanly: %q", msg)
	}
}

// Bug 5: a generator only advances when its consumer asks for a value,
// so code after a yield (including finally) runs on the next request.
func TestVMFixGeneratorIsLazy(t *testing.T) {
	vmfixBoth(t, "yield inside try/finally", `
fn gg() { for i in 0..2 { try { yield i } finally { print("fin", i) } } }
for x in gg() { print(x) }
`, "0\nfin 0\n1\nfin 1\n")

	vmfixBoth(t, "produce/consume interleave", `
fn gen() {
    for i in 0..3 {
        print("produce", i)
        yield i
        print("resumed", i)
    }
    print("gen done")
}
for x in gen() { print("consume", x) }
print("end")
`, "produce 0\nconsume 0\nresumed 0\nproduce 1\nconsume 1\nresumed 1\nproduce 2\nconsume 2\nresumed 2\ngen done\nend\n")

	vmfixBoth(t, "next/close", `
fn nums() { let mut i = 0 while true { print("make", i) yield i i = i + 1 } }
let g = nums()
print("created")
print(g.next())
print(g.next())
g.close()
print(g.next())
`, "created\nmake 0\n0\nmake 1\n1\nnone\n")
}

// Bug 6: the interpreter accepts the same moderately deep recursion as
// the VM and still fails cleanly on runaway recursion.
func TestVMFixInterpRecursionDepth(t *testing.T) {
	vmfixBoth(t, "depth 20000", `
fn deep(n: int) -> int { if n == 0 { return 0 } return 1 + deep(n - 1) }
print(deep(20000))
`, "20000\n")

	got, err := runInterpSrc(`
fn inf(n: int) -> int { return 1 + inf(n + 1) }
print(inf(0))
`, ".")
	if err == nil || !strings.Contains(err.Error(), "stack overflow") {
		t.Errorf("runaway recursion: want a clean stack overflow error, got output %q err %v", got, err)
	}
}

// A tail-position call must not skip the caller's `ensures` contract.
func TestVMFixEnsuresCheckedOnTailCall(t *testing.T) {
	vmfixBothErr(t, "ensures after returned call", `
fn g(x: int) -> int { return x - 10 }
fn f(x: int) -> int
    ensures result > 0
{
    return g(x)
}
print("start")
print(f(3))
`, "start\n", "ensures failed: result > 0", "")
}

// Regression: locals declared inside a let initializer (if-expr arms,
// loops) must not be offset by the pending outer let slot. Previously
// any loop or nested let inside an if-expression initializer panicked
// the VM with an out-of-range local index while interp was correct.
func TestVMLetInitializerSlots(t *testing.T) {
	vmfixBoth(t, "if-expr nested let", `
fn f() -> int {
    let x = if true {
        let y = 5
        y + 1
    } else { 0 }
    return x
}
print(f())
`, "6\n")
	vmfixBoth(t, "if-expr range loop", `
fn f(n: int) -> int {
    let x = if n >= 2 {
        let mut ss = 0
        for i in 0..n { ss += i }
        ss
    } else { 0 }
    return x
}
print(f(4))
`, "6\n")
	vmfixBoth(t, "if-expr while loop", `
fn f(s: list<float>) -> float {
    let m = 2.5
    let stdv = if len(s) >= 2 {
        let mut ss = 0.0
        let mut i = 0
        while i < len(s) { ss += s[i] - m; i += 1 }
        ss
    } else { 0.0 }
    return stdv
}
print(f([1.0, 2.0, 3.0, 4.0]))
`, "0\n")
	vmfixBoth(t, "if-expr list loop", `
fn f(s: list<float>) -> float {
    let m = 2.5
    let stdv = if len(s) >= 2 {
        let mut ss = 0.0
        for v in s { ss += v - m }
        ss
    } else { 0.0 }
    return stdv
}
print(f([1.0, 2.0]))
`, "-2\n")
}
