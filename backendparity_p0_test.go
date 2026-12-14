// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the P0 backend-consistency review (2026-12-13):
// every program below was reproduced diverging across backends on HEAD
// dac5a6a and must now produce identical documented output on
// interp/VM/native/opt (assertAllFourBackends), except where a test
// explicitly documents a clean --opt rejection.

func TestP0LenOfSet(t *testing.T) {
	assertAllFourBackends(t, `
let s = set([1, 2, 3])
print(len(s))
print(s.len())
`, "3\n3\n")
}

func TestP0OptFreeFunctionForms(t *testing.T) {
	assertAllFourBackends(t, `
let m = {"b": 2, "a": 1}
print(keys(m))
print(values(m))
let mut xs = [1, 2]
print(pop(xs))
print(xs)
print(split("a,b", ","))
print(bool(1))
print(bool(""))
print(bool([]))
print(bool([1]))
`, "[\"a\", \"b\"]\n[1, 2]\n2\n[1]\n[\"a\", \"b\"]\ntrue\nfalse\nfalse\ntrue\n")
}

func TestP0EmptyCatchAndFinally(t *testing.T) {
	assertAllBackendsEmptyCatch(t)
}

func assertAllBackendsEmptyCatch(t *testing.T) {
	t.Helper()
	assertAllFourBackends(t, `
try { throw "x" } catch e {
}
print("survived")
try { throw "y" } catch e { print("caught", e) }
try { print("t") } finally {
}
print("after")
`, "survived\ncaught y\nt\nafter\n")
	// The formatter must retain an empty catch clause (it used to drop
	// it, changing semantics), and the formatted program must run.
	src := "try { throw \"x\" } catch e {\n}\nprint(\"survived\")\n"
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatal(err)
	}
	formatted := FormatProgram(prog)
	if !strings.Contains(formatted, "catch e") {
		t.Fatalf("formatted output dropped the empty catch:\n%s", formatted)
	}
	out, err := runInterpSrc(formatted, "")
	if err != nil || out != "survived\n" {
		t.Fatalf("formatted empty-catch run: out=%q err=%v\n%s", out, err, formatted)
	}
}

func TestP0VMLetInsideMatchArm(t *testing.T) {
	// Friction 43: a let after a call inside a later match arm read
	// back as none on the VM (failed arms leaked their bind slots).
	assertAllFourBackends(t, `
enum E { A(bool), B(int), C(float), D(list<int>) }
fn sink(xs: list<int>, n: int) { print(n) }
fn f(v: E) {
    match v {
        E.A(_) => {},
        E.B(n) => print(n),
        E.C(x) => print(x),
        E.D(xs) => {
            sink(xs, len(xs))
            let mut i = 0
            print(i)
        },
    }
}
f(E.D([104, 105]))
f(E.B(7))
`, "2\n0\n7\n")
}

func TestP0RangeToInt64Max(t *testing.T) {
	// AGENTS pitfall 7 (fixed): inclusive ranges ending at INT64_MAX
	// wrapped around and never terminated on interp/native.
	assertAllFourBackends(t, `
for i in 9223372036854775806..=9223372036854775807 { print(i) }
print("done")
let mut c = 0
for i in 0..=9223372036854775807 { c = c + 1; if c >= 2 { break } }
print(c)
for i in 0..3 { print(i) }
let mut s = 0
for i in 0..5 { if i == 2 { continue }; s = s + i }
print(s)
`, "9223372036854775806\n9223372036854775807\ndone\n2\n0\n1\n2\n8\n")
}

func TestP0EncodingTypedResults(t *testing.T) {
	// Friction 45: native encoding.* returned any, breaking typed
	// assignments in the generated Go.
	assertAllFourBackends(t, `
import "encoding"
let s: string = encoding.base64_encode("hi")
print(s)
let h: string = encoding.hex_encode("hi")
print(h)
let u: string = encoding.base64_url_encode("hi")
print(u)
let b = encoding.base64_decode("aGk=")
print(b.to_string())
let c = encoding.hex_decode("6869")
print(c.to_string())
`, "aGk=\n6869\naGk=\nhi\nhi\n")
}

func TestP0RecursiveStructIteration(t *testing.T) {
	// Friction 28: elements of a recursive struct field were any.
	assertAllFourBackends(t, `
struct Node { name: string, kids: list<Node> }
fn names(n: Node) -> string {
    let mut s = n.name
    for k in n.kids { s = s + "/" + k.name }
    return s
}
print(names(Node(name: "a", kids: [Node(name: "b", kids: []), Node(name: "c", kids: [])])))
`, "a/b/c\n")
}

func TestP0MathHyperbolic(t *testing.T) {
	// Friction 42: math.tanh (and sinh/cosh) now exist everywhere.
	assertAllFourBackends(t, `
import "math"
print(math.tanh(0.5))
print(math.sinh(0.5))
print(math.cosh(0.5))
print(math.tanh(0.0))
`, "0.46211715726000974\n0.5210953054937474\n1.1276259652063807\n0\n")
}

func TestP0OptStructSelfCopy(t *testing.T) {
	// Friction 24: `let mut c: C = self` in a method produced invalid
	// C in --opt (S_C initialized from S_C*). Only the returned value
	// is asserted: whether the caller's original observes the push is
	// the documented shared-storage caveat (AGENTS.md), not semantics
	// to rely on.
	assertAllFourBackends(t, `
struct C { flags: list<string>, n: int }
impl C {
    fn add(self, f: string) -> C {
        let mut c: C = self
        c.flags.push(f)
        return c
    }
    fn me(self) -> C { return self }
}
let mut c = C(flags: [], n: 7)
let r = c.add("x")
print(r.flags)
print(c.me().n)
`, "[\"x\"]\n7\n")
}

func TestP0HeterogeneousListAndFor(t *testing.T) {
	assertAllFourBackends(t, `
print([1, "a", true, 1.5, none])
for v in [1, "a", true] { print(v) }
let xs = [1, "a"]
for v in xs { print(v) }
print({"a": 1, "b": "x"})
`, "[1, \"a\", true, 1.5, none]\n1\na\ntrue\n1\na\n{\"a\": 1, \"b\": \"x\"}\n")
}

func TestP0SomeOnDynamicRejectedInOpt(t *testing.T) {
	// Friction 4 (remaining opt limitation): Some patterns on a
	// dynamically typed (any/json) value are a clean --opt error,
	// while typed option matching works on every backend.
	assertAllFourBackends(t, `
fn f(x: int) -> int? { if x > 0 { return x } return none }
match f(1) {
    Some(n) => print("some", n),
    none => print("none"),
}
print(f(0))
`, "some 1\nnone\n")
	src := `
import "json"
let v = json.parse("1")
match v {
    Some(n) => print("some", n),
    _ => print("other"),
}
`
	dir := t.TempDir()
	bin := filepath.Join(dir, "prog")
	if err := compileOptBinary(src, "test.vt", bin); err == nil {
		t.Fatal("opt unexpectedly accepted Some pattern on a json value")
	} else if !strings.Contains(err.Error(), "not supported in --opt") {
		t.Fatalf("opt error is not the clean unsupported message: %v", err)
	}
}

func TestP0SortInPlaceGuard(t *testing.T) {
	// list.sort() in-place semantics (fixed just before this review).
	assertAllFourBackends(t, `
let mut xs = [3, 1, 2]
xs.sort()
print(xs)
let ys = [3, 1, 2]
print(sorted(ys))
print(ys)
`, "[1, 2, 3]\n[1, 2, 3]\n[3, 1, 2]\n")
}

func TestP0StaleFrictionGuards(t *testing.T) {
	// Items verified already-fixed during the P0 review; these guards
	// keep them from regressing (friction 11, 12, 13).
	assertAllFourBackends(t, `
print(g())
fn g() -> int { return 1 }
fn f(out: &mut list<int>) -> void {
    out.push(len(out))
    return
}
let mut xs: list<int> = [7]
f(&mut xs)
print(xs)
for i in [1, 2, 3] {
    match i {
        2 => { continue },
        _ => print(i),
    }
}
`, "1\n[7, 1]\n1\n3\n")
}

func TestP0FreestandingEnumStructPrint(t *testing.T) {
	// AGENTS pitfall 11: printing a struct/enum value under
	// --opt --freestanding used to fail C compilation (fputs/stdout
	// undeclared). Freestanding print helpers are now no-op stubs,
	// like every other freestanding print.
	for name, src := range map[string]string{
		"enum":   "enum E { A(int), B }\nprint(E.A(1))\n",
		"struct": "struct P { x: int }\nprint(P(x: 1))\n",
	} {
		prog, err := ParseSource(src, "test.vt")
		if err != nil {
			t.Fatalf("%s: parse: %v", name, err)
		}
		if errs := CheckProgram(prog, "test.vt"); len(errs) > 0 {
			t.Fatalf("%s: check: %v", name, errs)
		}
		cSrc, _, err := TranspileOptCEx(prog, "test.vt", optBuildOpts{Freestanding: true})
		if err != nil {
			t.Fatalf("%s: transpile: %v", name, err)
		}
		for _, bad := range []string{"fputs(", "putchar(", "stdout"} {
			if strings.Contains(cSrc, bad) {
				t.Fatalf("%s: freestanding C contains %q (would fail C compilation)", name, bad)
			}
		}
		dir := t.TempDir()
		srcFile := filepath.Join(dir, "test.vt")
		if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "prog.o")
		if err := compileOptArtifact(src, srcFile, out, optBuildOpts{Freestanding: true}); err != nil {
			t.Fatalf("%s: freestanding compile failed: %v", name, err)
		}
		if _, err := os.Stat(out); err != nil {
			t.Fatalf("%s: object not produced: %v", name, err)
		}
	}
}

func TestP0ImportedModuleErrorSnippet(t *testing.T) {
	// Friction 30: errors in an imported module showed a snippet from
	// the importing file. The snippet must come from m4.vt.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m4.vt"), []byte("fn bad() -> int {\n    return \"x\"\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(dir, "main.vt")
	if err := os.WriteFile(main, []byte("import \"m4\"\n\nprint(m4.bad())\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prog, err := ParseSource("import \"m4\"\n\nprint(m4.bad())\n", main)
	if err != nil {
		t.Fatal(err)
	}
	errs := CheckProgram(prog, main)
	joined := strings.Join(errs, "\n")
	// CheckProgram errors carry "file:line:col: message"; the CLI's
	// rendered snippet (verified manually against the built binary,
	// and by TestP0ImportedModuleErrorSnippetCLI below) must show
	// m4.vt's own line 2, not main.vt's empty line 2.
	if !strings.Contains(joined, "m4.vt:2:5") {
		t.Fatalf("error location is not m4.vt:2:5:\n%s", joined)
	}
	if !strings.Contains(joined, "expected int, got string") {
		t.Fatalf("unexpected error:\n%s", joined)
	}
	// The CLI diagnostic rendering must show m4.vt's line 2 source.
	var outBuf, errBuf strings.Builder
	if rc := cmdCheck([]string{main}, &outBuf, &errBuf); rc != 1 {
		t.Fatalf("cmdCheck rc=%d out=%q err=%q", rc, outBuf.String(), errBuf.String())
	}
	rendered := outBuf.String() + errBuf.String()
	if !strings.Contains(rendered, "m4.vt:2:5") || !strings.Contains(rendered, "return \"x\"") {
		t.Fatalf("CLI snippet does not show m4.vt line 2:\n%s", rendered)
	}
}
