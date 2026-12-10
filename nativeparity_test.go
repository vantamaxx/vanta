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

// Regression tests for --native output parity with the interpreter. Each
// program runs on the interpreter (the reference) and as a native build;
// both must print want. The programs are also part of the native corpus
// (native_coverage_test.go).
var nativeParityCases = []struct {
	name string
	src  string
	want string
}{
	{"struct_print_quotes_strings", `
struct P { s: string, n: int, l: list<string> }
struct Box<T> { v: T }
let p = P(s: "hi", n: 1, l: ["a"])
print(p)
print("${p}", str(p), [p])
print(Box(v: "q"), Box(v: 2))
`, "P(s: \"hi\", n: 1, l: [\"a\"])\n" +
		"P(s: \"hi\", n: 1, l: [\"a\"]) P(s: \"hi\", n: 1, l: [\"a\"]) [P(s: \"hi\", n: 1, l: [\"a\"])]\n" +
		"Box(v: \"q\") Box(v: 2)\n"},

	{"struct_type_names", `
struct P { x: int }
struct Box<T> { v: T }
print(type(P(x: 1)), type(Box(v: 1)), type(Box(v: "s")))
fn get(p) { return p.y }
try { print(get(P(x: 1))) } catch e { print(e) }
try { print(get((1, 2))) } catch e { print(e) }
try { print(get([1])) } catch e { print(e) }
`, "P Box Box\nstruct P has no field or method 'y'\ntuple has no field 'y'\nlist has no field or method 'y'\n"},

	{"json_stringify_struct", `
import "json"
struct Inner { k: string }
struct P { x: int, inner: Inner, tags: list<string> }
print(json.stringify(P(x: 1, inner: Inner(k: "v"), tags: ["a", "b"])))
`, "{\"inner\":{\"k\":\"v\"},\"tags\":[\"a\",\"b\"],\"x\":1}\n"},

	{"index_type_errors", `
import "json"
let d = json.parse("[1, 2]")
try { print(d["a"]) } catch e { print(e) }
fn at(s, i) { return s[i] }
try { print(at("abc", "x")) } catch e { print(e) }
print(at([5, 6], 1), at("abc", 2))
`, "list index must be int, got string\nstring index must be int, got string\n6 c\n"},

	{"match_non_exhaustive_message", `
fn m(x) { return match x { 1 => "a" } }
try { print(m(5)) } catch e { print(e) }
`, "match is non-exhaustive: no pattern matched 5\n"},

	{"datetime_fields_compare", `
import "datetime"
let now = datetime.now()
print(now.year >= 2024, now.month <= 12, now.day > 0)
`, "true true true\n"},

	{"join_builtin_in_concat", `
let xs = ["a", "b"]
print("[" + join(xs, ",") + "]")
`, "[a,b]\n"},

	{"crypto_accepts_u8_array", `
import "crypto"
import "array"
let b = array.u8([104, 105, 33])
print(crypto.sha256_hex(b) == crypto.sha256_hex("hi!"))
print(crypto.md5_hex(b) == crypto.md5_hex("hi!"), crypto.hmac_sha256_hex("k", b) == crypto.hmac_sha256_hex("k", "hi!"))
`, "true\ntrue true\n"},

	{"generic_methods", `
struct Box<T> { v: T }
impl Box<T> {
    fn get(self) -> T { return self.v }
    fn map<U>(self, f: fn(T) -> U) -> Box<U> { return Box(v: f(self.v)) }
}
struct Counter { n: int }
impl Counter {
    fn apply<R>(self, f: fn(int) -> R) -> R { return f(self.n) }
}
fn lift<T>(x: T) -> Box<T> {
    let b = Box(v: x)
    return b.map(fn(y: T) -> T => y)
}
let c = Box(v: 21).map(fn(x: int) -> string => "v=${x * 2}")
print(c.get(), c.map(fn(s: string) -> int => len(s)).v)
let k = Counter(n: 5)
print(k.apply(fn(x: int) -> float => float(x) / 2.0), k.apply(fn(x: int) -> bool => x > 3))
print(lift(8).v, lift("w").v)
`, "v=42 4\n2.5 true\n8 w\n"},

	{"fn_values_adapt", `
fn conv(f: fn(int) -> string, x: int) -> string { return f(x) }
print(conv(str, 2))
fn each(xs: list<int>, cb: fn(int)) { for x in xs { cb(x) } }
each([1], fn(v: int) -> int => v + 1)
each([7], x => print(x))
fn grow(l: &mut list<int>) { l.push(1) }
let g2 = grow
let mut xs = [1]
g2(&mut xs)
print(xs)
let g = fn(v) { print("g", v) }
let r = g(3)
print(r)
`, "2\n7\n[1, 1]\ng 3\nnone\n"},

	{"dynamic_field_assignment", `
struct Job { id: int, done: bool }
fn finish(j) {
    let mut job = j
    job.done = true
    return job
}
print(finish(Job(id: 1, done: false)))
try { finish(5) } catch e { print(e) }
`, "Job(id: 1, done: true)\nint has no field 'done'\n"},

	{"uncaught_throw_reports_thrown", `
fn f() { throw "deep failure" }
try { f() } catch e { print("caught", e) }
`, "caught deep failure\n"},

	{"list_compound_concat", `
let mut xs = [1]
xs += [2, 3]
print(xs)
`, "[1, 2, 3]\n"},

	{"drop_method_receivers", `
struct R { name: string }
impl R {
    fn drop(self) { print("drop", self.name) }
    fn peek(self) -> int { return len(self.name) }
}
fn mk(n: string) -> R { return R(name: n) }
fn take(r: R) -> int { return len(r.name) }
fn main() {
    print(R(name: "tmp").peek())
    print(mk("tmp2").peek())
    let c = R(name: "c")
    print(take(c))
    let d = R(name: "d")
    print(d.peek(), d.peek())
    print("end")
}
main()
let top = R(name: "top")
print(top.peek())
print("after")
`, "drop tmp\n3\ndrop tmp2\n4\ndrop c\n1\n1 1\nend\ndrop d\n3\nafter\ndrop top\n"},

	{"extern_without_ffi_is_runtime_error", `
extern type handle
extern fn c_open(name: string, h: &mut handle) -> i32
try { print(cptr(-1)) } catch e { print(e) }
let mut h: handle = none
try { print(c_open("x", &mut h)) } catch e { print(e) }
print("built")
`, "cptr(): C pointers need a compiled backend (vanta run --opt)\n" +
		"extern function 'c_open' is implemented in C and needs a compiled backend (vanta run --opt or vanta build --opt; vanta build --native links it only from an ffi.go)\n" +
		"built\n"},
}

func TestNativeParity(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	for _, tc := range nativeParityCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interpOut, err := runInterpSrc(tc.src, "")
			if err != nil {
				t.Fatalf("interp error: %v\noutput: %s", err, interpOut)
			}
			if interpOut != tc.want {
				t.Fatalf("interp output mismatch:\n got: %q\nwant: %q", interpOut, tc.want)
			}
			nativeOut, err := runNativeSrc(tc.src, "")
			if err != nil {
				t.Fatalf("native error: %v\noutput: %s", err, nativeOut)
			}
			if nativeOut != tc.want {
				t.Fatalf("native output differs from interp:\nnative: %q\ninterp: %q", nativeOut, interpOut)
			}
		})
	}
}

// An uncaught throw is reported as "thrown: <value>" by the interpreter and
// by native builds (assert failures and Err unwraps too); runtime errors
// are reported by their message alone.
func TestNativeUncaughtThrowMessage(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	cases := []struct{ src, want string }{
		{"fn f() { throw \"deep failure\" }\nf()\n", "thrown: deep failure"},
		{"assert(1 == 2, \"bad math\")\n", "thrown: bad math"},
		{"fn e() -> Result<int, string> { return Err(\"boom\") }\nprint(e().unwrap())\n", "thrown: boom"},
		{"let xs = [1]\nprint(xs[5])\n", "list index out of range"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		file := filepath.Join(dir, "main.vt")
		if err := os.WriteFile(file, []byte(tc.src), 0644); err != nil {
			t.Fatal(err)
		}
		_, iErr := runInterpSrc(tc.src, dir)
		if iErr == nil || !strings.Contains(formatErr(iErr), tc.want) {
			t.Fatalf("interp: want error containing %q, got %v", tc.want, iErr)
		}
		prog, err := ParseSource(tc.src, file)
		if err != nil {
			t.Fatal(err)
		}
		goSrc, err := TranspileProgram(prog, file)
		if err != nil {
			t.Fatal(err)
		}
		_, stderr, runErr := buildAndRunNativeGo(t, goSrc)
		if runErr == nil || !strings.HasPrefix(stderr, "error: "+tc.want) {
			t.Fatalf("native: want stderr starting %q, got %q (err %v)", "error: "+tc.want, stderr, runErr)
		}
	}
}

// With an ffi.go that implements only some extern functions, the native
// build links those and the others raise the interpreter's error when
// called; cptr values reach ffi.go functions.
func TestNativePartialFFI(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	src := `extern type handle
extern fn c_twice(x: int) -> int
extern fn c_addr(p: cptr) -> int
extern fn c_missing(p: cptr, h: handle) -> int
print(c_twice(21))
let p = cptr(-1)
print(p.addr(), p.is_null(), c_addr(p))
try { print(c_missing(p, none)) } catch e { print("E", e) }
`
	ffi := `package main

func Ext_c_twice(x int64) int64 { return x * 2 }

func Ext_c_addr(p any) int64 { return p.(VCPtr).Addr * 10 }
`
	file := filepath.Join(dir, "main.vt")
	os.WriteFile(file, []byte(src), 0644)
	os.WriteFile(filepath.Join(dir, "ffi.go"), []byte(ffi), 0644)
	bin := filepath.Join(dir, "prog")
	var out, errOut strings.Builder
	if rc := runMain([]string{"build", "--native", file, "-o", bin}, strings.NewReader(""), &out, &errOut); rc != 0 {
		t.Fatalf("build failed: %s%s", out.String(), errOut.String())
	}
	got, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	want := "42\n-1 false -10\nE " + externNeedsCompiledBackend("c_missing") + "\n"
	if string(got) != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
