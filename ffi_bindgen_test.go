// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Tests for C interop: extern fn under --opt, the @link / @header /
// @include / @cname attributes, --opt module flattening, `vanta bindgen`, and
// the packages/sqlite package.

func ffiNeedCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err == nil {
		return
	}
	if _, err := exec.LookPath("cc"); err == nil {
		return
	}
	t.Skip("no C compiler in PATH")
}

// ffiRunOpt writes src to dir/name, compiles it with --opt and runs it.
func ffiRunOpt(t *testing.T, dir, name, src string) (stdout, stderr string, code int) {
	t.Helper()
	ffiNeedCC(t)
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, strings.TrimSuffix(name, ".vt")+"_bin")
	if err := compileOptBinary(src, file, bin); err != nil {
		t.Fatalf("--opt build failed: %v", err)
	}
	var out, errb bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running: %v", err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errb.String(), code
}

func ffiCheckErrs(t *testing.T, src string) string {
	t.Helper()
	prog, err := ParseSource(src, "ffi.vt")
	if err != nil {
		return err.Error()
	}
	return strings.Join(CheckProgram(prog, "ffi.vt"), "\n")
}

var (
	sqliteOnce sync.Once
	sqliteOK   bool
)

// sqliteAvailable reports whether sqlite3.h and libsqlite3 can be used.
func sqliteAvailable(t *testing.T) bool {
	t.Helper()
	sqliteOnce.Do(func() {
		cc, err := exec.LookPath("clang")
		if err != nil {
			if cc, err = exec.LookPath("cc"); err != nil {
				return
			}
		}
		dir, err := os.MkdirTemp("", "vanta-sqlite-probe-*")
		if err != nil {
			return
		}
		defer os.RemoveAll(dir)
		c := filepath.Join(dir, "probe.c")
		os.WriteFile(c, []byte("#include <sqlite3.h>\nint main(void) { return sqlite3_libversion_number() > 0 ? 0 : 1; }\n"), 0644)
		out := filepath.Join(dir, "probe")
		if err := exec.Command(cc, "-o", out, c, "-lsqlite3").Run(); err != nil {
			return
		}
		sqliteOK = exec.Command(out).Run() == nil
	})
	return sqliteOK
}

// ---- extern fn type conversions under --opt ----

func TestFFIExternConversionsOpt(t *testing.T) {
	src := `extern fn labs(x: i64) -> i64
@cname("abs") extern fn c_abs(x: i32) -> i32
extern fn abs(x: i32) -> i32
extern fn strlen(s: cstr) -> usize
extern fn atoi(s: cstr) -> i32
extern fn frexp(x: f64, e: &mut i32) -> f64
extern fn sqrtf(x: f32) -> f32
extern fn strdup(s: cstr) -> owned_cstr
extern fn getenv(name: cstr) -> cstr
extern fn strtol(s: cstr, end: cptr, base: i32) -> i64
extern fn strtoull(s: cstr, end: cptr, base: i32) -> u64
extern fn toupper(c: i32) -> i32
extern fn putchar(c: u8) -> i32

print(labs(-5000000000))
print(c_abs(-7), abs(-3))
print(strlen("h\xc3\xa9llo"))
print(atoi("  42xyz"))
let mut e = 0
print(frexp(8.0, &mut e), e)
print(sqrtf(2.25))
print(strdup("copy me"))
print(getenv("VANTA_FFI_TEST_SURELY_UNSET") == "")
print(strtol("ff", none, 16))
print(strtoull("42", none, 10))
let p: cptr = none
print(p.is_null(), cptr(4096).addr())
try { print(c_abs(2147483648)) } catch err { print("E1", err) }
try { print(toupper(-2147483649)) } catch err { print("E2", err) }
try { print(strlen("a\x00b")) } catch err { print("E3", err) }
try { print(strtoull("18446744073709551615", none, 10)) } catch err { print("E4", err) }
let mut big = 4294967296
try { print(frexp(1.0, &mut big)) } catch err { print("E5", err) }
try { print(putchar(256)) } catch err { print("E6", err) }
try { print(putchar(-1)) } catch err { print("E7", err) }
print("done")
`
	out, stderr, code := ffiRunOpt(t, t.TempDir(), "conv.vt", src)
	if code != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, stderr)
	}
	want := `5000000000
7 3
6
42
0.5 4
1.5
copy me
true
255
42
true 4096
E1 extern abs: argument 1 does not fit i32 (got 2147483648)
E2 extern toupper: argument 1 does not fit i32 (got -2147483649)
E3 extern strlen: argument 1 contains a NUL byte and cannot be passed as a C string
E4 extern strtoull: returned value 18446744073709551615 does not fit int
E5 extern frexp: argument 2 does not fit i32 (got 4294967296)
E6 extern putchar: argument 1 does not fit u8 (got 256)
E7 extern putchar: argument 1 does not fit u8 (got -1)
done
`
	if out != want {
		t.Fatalf("output mismatch\n got:\n%s\nwant:\n%s", out, want)
	}
}

func TestFFIUncaughtRangeErrorExits(t *testing.T) {
	src := "extern fn abs(x: i32) -> i32\nprint(abs(1))\nprint(abs(-9999999999))\nprint(\"unreachable\")\n"
	out, stderr, code := ffiRunOpt(t, t.TempDir(), "uncaught.vt", src)
	if code == 0 || out != "1\n" || !strings.Contains(stderr, "extern abs: argument 1 does not fit i32 (got -9999999999)") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
}

func TestFFIHeaderAndLinkAttributes(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "inc"), 0755)
	os.WriteFile(filepath.Join(dir, "inc", "twice.h"), []byte("static inline int twice(int x) { return 2 * x; }\n#define twice_macro(x) never_called(x)\n"), 0644)
	src := `@header("math.h")
@header("twice.h")
@include("inc")
@link("m")
extern fn cos(x: f64) -> f64
extern fn twice(x: i32) -> i32
extern fn never_used_symbol_xyz(x: i32) -> i32
print(cos(0.0), twice(21))
`
	out, stderr, code := ffiRunOpt(t, dir, "hdr.vt", src)
	if code != 0 || out != "1 42\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	prog, err := ParseSource(src, filepath.Join(dir, "hdr.vt"))
	if err != nil {
		t.Fatal(err)
	}
	cflags, ldflags := optFFIFlags(prog, filepath.Join(dir, "hdr.vt"))
	if len(cflags) != 1 || cflags[0] != "-I"+filepath.Join(dir, "inc") {
		t.Fatalf("cflags = %q", cflags)
	}
	if len(ldflags) != 1 || ldflags[0] != "-lm" {
		t.Fatalf("ldflags = %q", ldflags)
	}
	csrc, err := TranspileOptC(prog, filepath.Join(dir, "hdr.vt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#include <math.h>", "#include <twice.h>", "(cos)(", "(twice)("} {
		if !strings.Contains(csrc, want) {
			t.Errorf("generated C lacks %q", want)
		}
	}
	if strings.Contains(csrc, "never_used_symbol_xyz") && strings.Contains(csrc, "(never_used_symbol_xyz)(") {
		t.Errorf("an unreferenced extern got a wrapper")
	}
}

func TestFFILinkFlagForms(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "libfoo.a"), []byte("!<arch>\n"), 0644)
	src := "@link(\"sqlite3\")\n@link(\"libz\")\n@link(\"-framework Foundation\")\n@link(\"libfoo.a\")\n@link(\"sqlite3\")\n"
	prog, err := ParseSource(src, filepath.Join(dir, "m.vt"))
	if err != nil {
		t.Fatal(err)
	}
	_, ld := optFFIFlags(prog, filepath.Join(dir, "m.vt"))
	want := []string{"-lsqlite3", "-lz", "-framework", "Foundation", filepath.Join(dir, "libfoo.a")}
	if strings.Join(ld, " ") != strings.Join(want, " ") {
		t.Fatalf("ldflags = %q, want %q", ld, want)
	}
}

func TestFFIAsmLabelWithoutHeader(t *testing.T) {
	prog, err := ParseSource("extern fn labs(x: i64) -> i64\nprint(labs(-1))\n", "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	csrc, err := TranspileOptC(prog, "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(csrc, `extern int64_t vx_ext_labs(int64_t) __asm__(VRT_FFI_SYM("labs"));`) {
		t.Fatalf("missing asm-labelled prototype:\n%s", csrc[strings.Index(csrc, "C interop"):])
	}
}

func TestFFIOptRejectsUnrepresentableExterns(t *testing.T) {
	cases := []struct{ src, want string }{
		{"extern fn f(xs: list<int>) -> i32\nprint(f([1]))\n", "cannot be passed to C"},
		{"extern fn f(x) -> i32\nprint(f(1))\n", "needs a type"},
		{"extern fn f() -> list<int>\nprint(f())\n", "cannot be returned from C"},
		{"@cname(\"not-a-symbol\") extern fn f() -> i32\nprint(f())\n", "not a valid C symbol"},
		{"extern fn f<T>(x: T) -> i32\nprint(f(1))\n", "generic extern"},
	}
	for _, c := range cases {
		prog, err := ParseSource(c.src, "test.vt")
		if err != nil {
			t.Fatalf("parse %q: %v", c.src, err)
		}
		_, err = TranspileOptC(prog, "test.vt")
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "internal compiler error") {
			t.Errorf("%q: got %v, want an error containing %q", c.src, err, c.want)
		}
	}
}

// ---- checker rules ----

func TestFFICheckerRules(t *testing.T) {
	ok := []string{
		"extern type h\nextern fn mk(out: &mut h) -> i32\nlet mut p: h = none\nprint(mk(&mut p), p.is_null(), p.addr())\n",
		"extern fn f(a: i8, b: u16, c: isize, d: usize, e: f32, g: f64, s: cstr, o: cstr?, p: cptr) -> owned_cstr\n",
		"let x: i32 = 5\nlet y: f64 = 1.5\nprint(x, y)\n",
		"extern type a\nextern fn take(p: cptr)\nlet x: a = none\ntake(x)\n",
	}
	for _, src := range ok {
		if errs := ffiCheckErrs(t, src); errs != "" {
			t.Errorf("unexpected errors for %q:\n%s", src, errs)
		}
	}
	bad := []struct{ src, want string }{
		{"let s: cstr = \"x\"\n", "only valid in extern fn signatures"},
		{"fn f(s: owned_cstr) { }\n", "only valid in extern fn signatures"},
		{"extern type a\nextern type b\nextern fn fa(x: a)\nlet y: b = none\nfa(y)\n", "b"},
		{"print(cptr(\"x\"))\n", "cptr() takes an int"},
		{"extern type h\nlet p: h = none\nprint(p.deref())\n", "is_null() and addr()"},
		{"struct h { x: int }\nextern type h\n", "clashes with a struct"},
	}
	for _, c := range bad {
		errs := ffiCheckErrs(t, c.src)
		if errs == "" || !strings.Contains(errs, c.want) {
			t.Errorf("%q: errors %q, want one containing %q", c.src, errs, c.want)
		}
	}
}

func TestFFIAttributesFormatRoundTrip(t *testing.T) {
	src := `@header("sqlite3.h")
@include("vendor/include")
@link("sqlite3")
extern type sqlite3
@cname("sqlite3_open")
extern fn open_db(name: cstr, out: &mut sqlite3) -> i32
`
	got, err := FormatSource(src, "a.vt")
	if err != nil {
		t.Fatal(err)
	}
	if got != src {
		t.Fatalf("format changed the source:\n%s", got)
	}
	prog, err := ParseSource(src, "a.vt")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, st := range prog {
		if d, ok := st.(*LinkDirectiveStmt); ok {
			kinds = append(kinds, d.Kind+"="+d.Value)
		}
		if d, ok := st.(*FnDecl); ok && (d.CName != "sqlite3_open" || !d.Extern) {
			t.Fatalf("cname not recorded: %+v", d)
		}
	}
	if strings.Join(kinds, ",") != "header=sqlite3.h,include=vendor/include,link=sqlite3,type=sqlite3" {
		t.Fatalf("directives = %v", kinds)
	}
}

// The interpreter and the VM cannot call C: a bodiless extern reports that it
// needs a compiled backend, however it is reached.
func TestFFIInterpAndVMReportCompiledBackend(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "cmod.vt"), []byte("extern type h\nextern fn c_thing(x: i32) -> i32\nfn wrapped(x: int) -> int { return c_thing(x) }\n"), 0644)
	os.WriteFile(filepath.Join(dir, "mid.vt"), []byte("import \"./cmod.vt\" as c\nfn go_on() -> int { return c.wrapped(1) }\n"), 0644)
	progs := map[string]string{
		"direct.vt":   "extern fn c_thing(x: i32) -> i32\nprint(c_thing(1))\n",
		"module.vt":   "import \"./cmod.vt\" as c\nprint(c.c_thing(1))\n",
		"nested.vt":   "import \"./mid.vt\" as m\nprint(m.go_on())\n",
		"fnvalue.vt":  "extern fn c_thing(x: i32) -> i32\nlet f = c_thing\nprint(f(2))\n",
		"withbody.vt": "extern fn twice(x: int) -> int { return x * 2 }\nprint(twice(21))\n",
	}
	for name, src := range progs {
		path := filepath.Join(dir, name)
		os.WriteFile(path, []byte(src), 0644)
		for _, mode := range [][]string{{"run"}, {"run", "--interp"}} {
			var out, errb bytes.Buffer
			code := runMain(append(append([]string{}, mode...), path), strings.NewReader(""), &out, &errb)
			if name == "withbody.vt" {
				if code != 0 || out.String() != "42\n" {
					t.Errorf("%s %v: code=%d out=%q err=%q", name, mode, code, out.String(), errb.String())
				}
				continue
			}
			if code == 0 || !strings.Contains(errb.String(), "extern function 'c_thing' is implemented in C and needs a compiled backend") {
				t.Errorf("%s %v: code=%d out=%q err=%q", name, mode, code, out.String(), errb.String())
			}
		}
	}
}

// ---- --opt module flattening ----

func TestOptModuleImports(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "deep.vt"), []byte("fn base() -> int { return 100 }\n"), 0644)
	os.WriteFile(filepath.Join(dir, "util.vt"), []byte(`import "./deep.vt" as d
import "math"
const K = 10
struct Pair { a: int, b: int }
fn helper(x: int) -> int { return x * K + d.base() }
fn shadow(x: int) -> int {
    let helper = 1
    let K = 2
    return x * K + helper
}
fn make(a: int) -> Pair { return Pair(a: a, b: helper(a)) }
fn root(x: float) -> float { return math.sqrt(x) }
`), 0644)
	src := `import "./util.vt" as u
import "./deep.vt"
fn helper(x: int) -> int { return -x }
let p = u.make(3)
print(u.helper(2), u.shadow(5), u.K, helper(4), deep.base())
print(p.a, p.b, u.root(16.0))
let q = u.Pair(a: 7, b: 8)
print(q.a + q.b)
`
	out, stderr, code := ffiRunOpt(t, dir, "main.vt", src)
	want := "120 11 10 -4 100\n3 130 4\n15\n"
	if code != 0 || out != want {
		t.Fatalf("code=%d\nstdout=%q\nwant  =%q\nstderr=%s", code, out, want, stderr)
	}
	// same program on the reference backend
	var vout, verr bytes.Buffer
	if rc := runMain([]string{"run", "--interp", filepath.Join(dir, "main.vt")}, strings.NewReader(""), &vout, &verr); rc != 0 || vout.String() != want {
		t.Fatalf("--interp: rc=%d out=%q err=%q", rc, vout.String(), verr.String())
	}
	prog, _ := ParseSource("import \"./util.vt\" as u\nprint(u.nope(1))\n", filepath.Join(dir, "bad.vt"))
	if _, err := optFlattenImports(prog, filepath.Join(dir, "bad.vt")); err == nil || !strings.Contains(err.Error(), "module 'u' has no member 'nope'") {
		t.Fatalf("unknown member: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "cyc_a.vt"), []byte("import \"./cyc_b.vt\" as b\nfn fa() -> int { return 1 }\n"), 0644)
	os.WriteFile(filepath.Join(dir, "cyc_b.vt"), []byte("import \"./cyc_a.vt\" as a\nfn fb() -> int { return 2 }\n"), 0644)
	prog, _ = ParseSource("import \"./cyc_a.vt\" as a\nprint(a.fa())\n", filepath.Join(dir, "cyc.vt"))
	if _, err := optFlattenImports(prog, filepath.Join(dir, "cyc.vt")); err == nil || !strings.Contains(err.Error(), "import cycle") {
		t.Fatalf("cycle: %v", err)
	}
}

func TestOptMethodDoesNotDropReceiver(t *testing.T) {
	src := `struct Res { id: int }
impl Res {
    fn drop(self) { print("drop", self.id) }
    fn get(self) -> int { return self.id }
    fn show(self) { print("show", self.id) }
}
let r = Res(id: 1)
print(r.get())
r.show()
print(r.get())
print("end")
`
	optfixSame(t, src)
}

// ---- bindgen ----

func TestBindgenConstExpr(t *testing.T) {
	cases := map[string]int64{
		"42": 42, "0x1F": 31, "010": 8, "4000000000LL": 4000000000, "'A'": 65, "'\\n'": 10,
		"(1 << 8) | 3": 259, "-(2 + 3) * 4": -20, "~0": -1, "(int)7u": 7, "1 ? 2 : 3": 2, "10 % 4 == 2": 1,
		"(unsigned long)(5) + 1": 6,
	}
	for expr, want := range cases {
		got, err := evalCConst(cTokenize(expr, nil), func(string) (int64, bool) { return 0, false })
		if err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", expr, got, err, want)
		}
	}
	for _, bad := range []string{"1.5", "((void*)0)", "UNKNOWN + 1", "1 / 0", "0xffffffffffffffff"} {
		if _, err := evalCConst(cTokenize(bad, nil), func(string) (int64, bool) { return 0, false }); err == nil {
			t.Errorf("%s: expected an error", bad)
		}
	}
}

func TestBindgenDeclaratorParsing(t *testing.T) {
	g := newBindgen(bindgenOpts{})
	g.mainFile = ""
	g.toks = cTokenize(`typedef struct S S;
typedef int (*cb_t)(void *, int);
int (*get_handler(int which))(double);
void take_cb(int (*cb)(void *, int), const char *const *names, unsigned long long n[4]);
static inline int helper(int a) { return a + 1; }
extern const char * __attribute__((visibility("default"))) name_of(S *s) __asm__("_name_of");
`, nil)
	for g.pos < len(g.toks) {
		if err := g.topDecl(); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	for _, f := range g.funcs {
		got[f.name] = f.ty.String()
	}
	want := map[string]string{
		"get_handler": "int(double)*(int)",
		"take_cb":     "void(int(void*, int)*, const char**, unsigned long long[])",
		"helper":      "int(int)",
		"name_of":     "const char*(S*)",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
	if g.typedefs["cb_t"] == nil || g.typedefs["cb_t"].kind != "ptr" || g.typedefs["S"].kind != "struct" {
		t.Errorf("typedefs not recorded: %v", g.typedefs)
	}
}

func TestBindgenFixture(t *testing.T) {
	ffiNeedCC(t)
	res, err := runBindgen(bindgenOpts{header: "tests/testdata/bindgen/fixture.h", prefix: "vx_", out: "tests/testdata/bindgen/fixture.vt"})
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("tests/testdata/bindgen/fixture.vt")
	if err != nil {
		t.Fatal(err)
	}
	if res.src != string(golden) {
		t.Fatalf("bindgen output differs from testdata/bindgen/fixture.vt (regenerate with `vanta bindgen tests/testdata/bindgen/fixture.h --prefix vx_ -o tests/testdata/bindgen/fixture.vt`):\n%s", res.src)
	}
	if res.functions != 18 || res.types != 1 || res.constants != 11 {
		t.Errorf("counts: %d functions, %d types, %d constants", res.functions, res.types, res.constants)
	}
	wantSkips := map[string]int{"variadic": 1, "va_list": 1, "struct by value": 2, "union": 1, "unsupported type": 1, "macro": 1}
	for k, v := range wantSkips {
		if res.skipped[k] != v {
			t.Errorf("skipped[%s] = %d, want %d (all: %v)", k, res.skipped[k], v, res.skipped)
		}
	}
	if again, err := FormatSource(res.src, "fixture.vt"); err != nil || again != res.src {
		t.Errorf("output is not vanta-fmt stable: %v", err)
	}
	if errs := CheckProgram(mustParse(t, res.src), "fixture.vt"); len(errs) > 0 {
		t.Errorf("generated bindings do not check: %v", errs)
	}
	// determinism
	res2, err := runBindgen(bindgenOpts{header: "tests/testdata/bindgen/fixture.h", prefix: "vx_", out: "tests/testdata/bindgen/fixture.vt"})
	if err != nil || res2.src != res.src {
		t.Errorf("bindgen is not deterministic")
	}
}

func mustParse(t *testing.T, src string) []Stmt {
	t.Helper()
	p, err := ParseSource(src, "gen.vt")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Generate bindings for the fixture library, link the compiled C code and
// call it from Vanta under --opt.
func TestBindgenFixtureEndToEnd(t *testing.T) {
	ffiNeedCC(t)
	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, _ = exec.LookPath("cc")
	}
	dir := t.TempDir()
	for _, f := range []string{"fixture.h", "fixture.c"} {
		data, err := os.ReadFile(filepath.Join("tests", "testdata", "bindgen", f))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, f), data, 0644)
	}
	obj := filepath.Join(dir, "fixture.o")
	if out, err := exec.Command(cc, "-c", "-fPIC", "-o", obj, filepath.Join(dir, "fixture.c")).CombinedOutput(); err != nil {
		t.Fatalf("compiling fixture.c: %v\n%s", err, out)
	}
	var out, errb bytes.Buffer
	if rc := runMain([]string{"bindgen", filepath.Join(dir, "fixture.h"), "--prefix", "vx_", "--link", "fixture.o", "-o", filepath.Join(dir, "fx.vt")}, strings.NewReader(""), &out, &errb); rc != 0 {
		t.Fatalf("bindgen rc=%d: %s", rc, errb.String())
	}
	if !strings.Contains(out.String(), "18 functions, 1 types, 11 constants, 7 skipped") {
		t.Errorf("summary: %q", out.String())
	}
	src := `import "./fx.vt" as fx
print(fx.vx_add(40, 2), fx.vx_low_byte(511), fx.vx_widen(-3), fx.vx_scale(1.5, 2.0))
print(fx.vx_length("four"), fx.vx_length(none), fx.vx_greeting(), fx.vx_dup_upper("shout"))
let mut c: vx_counter = none
print(fx.vx_counter_new(7, &mut c), c.is_null())
print(fx.vx_counter_next(c), fx.vx_counter_next(c), fx.vx_each(c, none, none))
fx.vx_counter_free(c)
let mut bad: vx_counter = none
print(fx.vx_counter_new(-1, &mut bad) == fx.VX_ERR, bad.is_null())
let mut q = 0
let mut r = 0
print(fx.vx_divmod(17, 5, &mut q, &mut r), q, r)
print(fx.vx_next_color(fx.VX_RED) == fx.VX_GREEN, fx.VX_BLUE, fx.VX_FLAGS, fx.VX_VERSION)
print(fx.vx_is_even(10), fx.vx_is_even(7), fx.vx_sum_bytes(none, 0), fx.vx_inline_helper(1))
try { print(fx.vx_widen(40000)) } catch e { print("E1", e) }
try { print(fx.vx_ull()) } catch e { print("E2", e) }
try { print(fx.vx_low_byte(-1)) } catch e { print("E3", e) }
`
	got, stderr, code := ffiRunOpt(t, dir, "main.vt", src)
	want := `42 255 -3000000 3
4 0 hello from C SHOUT
0 false
7 8 9
true true
0 3 2
true 6 19 1.2.3
true false 0 2
E1 extern vx_widen: argument 1 does not fit i16 (got 40000)
E2 extern vx_ull: returned value 18446744073709551615 does not fit int
E3 extern vx_low_byte: argument 1 does not fit u32 (got -1)
`
	if code != 0 || got != want {
		t.Fatalf("code=%d\n got:\n%s\nwant:\n%s\nstderr: %s", code, got, want, stderr)
	}
}

func bindgenHeaderOrSkip(t *testing.T, header string) {
	t.Helper()
	ffiNeedCC(t)
	cc, _ := findCPreprocessor()
	dir := t.TempDir()
	c := filepath.Join(dir, "probe.c")
	os.WriteFile(c, []byte("#include <"+header+">\n"), 0644)
	if err := exec.Command(cc, "-E", "-o", filepath.Join(dir, "probe.i"), c).Run(); err != nil {
		t.Skipf("%s is not available", header)
	}
}

func TestBindgenSqliteHeader(t *testing.T) {
	bindgenHeaderOrSkip(t, "sqlite3.h")
	res, err := runBindgen(bindgenOpts{header: "sqlite3.h", prefix: "sqlite3_", links: []string{"sqlite3"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.functions < 200 || res.types < 8 || res.constants < 300 {
		t.Fatalf("too little output: %s", res.summary())
	}
	for _, want := range []string{
		"extern type sqlite3\n", "extern type sqlite3_stmt\n",
		"extern fn sqlite3_open(filename: cstr?, ppDb: &mut sqlite3) -> i32\n",
		"extern fn sqlite3_prepare_v2(db: sqlite3, zSql: cstr?, nByte: i32, ppStmt: &mut sqlite3_stmt, pzTail: &mut cptr) -> i32\n",
		"extern fn sqlite3_column_int64(", "extern fn sqlite3_errmsg(", "const SQLITE_OK = 0\n", "const SQLITE_ROW = 100\n",
		"@header(\"sqlite3.h\")\n@link(\"sqlite3\")\n", "// skipped sqlite3_mprintf: variadic function\n",
	} {
		if !strings.Contains(res.src, want) {
			t.Errorf("sqlite3 bindings lack %q", want)
		}
	}
	if res.skipped["variadic"] == 0 || res.skipped["va_list"] == 0 {
		t.Errorf("expected variadic and va_list skips: %v", res.skipped)
	}
	if errs := CheckProgram(mustParse(t, res.src), "sqlite3_ffi.vt"); len(errs) > 0 {
		t.Fatalf("generated sqlite bindings do not check: %v", errs[0])
	}
	if again, err := FormatSource(res.src, "s.vt"); err != nil || again != res.src {
		t.Errorf("sqlite bindings are not vanta-fmt stable")
	}
}

func TestBindgenZlibHeader(t *testing.T) {
	bindgenHeaderOrSkip(t, "zlib.h")
	res, err := runBindgen(bindgenOpts{header: "zlib.h", links: []string{"z"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"extern type gzFile\n", "extern fn zlibVersion() -> cstr\n", "extern fn compress(dest: cptr, destLen: &mut u64, source: cptr, sourceLen: u64) -> i32", "const Z_OK = 0\n", "skipped gzprintf: variadic function"} {
		if !strings.Contains(res.src, want) {
			t.Errorf("zlib bindings lack %q", want)
		}
	}
	if errs := CheckProgram(mustParse(t, res.src), "z.vt"); len(errs) > 0 {
		t.Fatalf("generated zlib bindings do not check: %v", errs[0])
	}
}

func TestBindgenCLIErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if rc := runMain([]string{"bindgen"}, strings.NewReader(""), &out, &errb); rc != 2 || !strings.Contains(errb.String(), "missing header") {
		t.Errorf("no header: rc=%d %q", rc, errb.String())
	}
	errb.Reset()
	if rc := runMain([]string{"bindgen", "x.h", "--bogus"}, strings.NewReader(""), &out, &errb); rc != 2 {
		t.Errorf("bad flag: rc=%d", rc)
	}
	ffiNeedCC(t)
	errb.Reset()
	if rc := runMain([]string{"bindgen", "vanta_no_such_header_xyz.h"}, strings.NewReader(""), &out, &errb); rc != 1 || !strings.Contains(errb.String(), "preprocessing") {
		t.Errorf("missing header: rc=%d %q", rc, errb.String())
	}
}

// ---- packages/sqlite ----

func TestSqlitePackage(t *testing.T) {
	ffiNeedCC(t)
	if !sqliteAvailable(t) {
		t.Skip("sqlite3.h / libsqlite3 not available")
	}
	var out, errb bytes.Buffer
	rc := runMain([]string{"test", "--opt", filepath.Join("packages", "sqlite", "tests")}, strings.NewReader(""), &out, &errb)
	if rc != 0 || !strings.Contains(out.String(), "ok: 8 passed, 0 failed") {
		t.Fatalf("vanta test --opt packages/sqlite/tests: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	rc = runMain([]string{"run", "--opt", filepath.Join("packages", "sqlite", "examples", "todo.vt")}, strings.NewReader(""), &out, &errb)
	got := out.String()
	wantPrefix := `inserted 3 rows
updated 2 rows
[x] 1. write the bindings
[x] 2. wrap them safely
[ ] 3. ship it
open: 1
error: sqlite: exec: no such table: nowhere (code 1)
sqlite 3.`
	if rc != 0 || !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("example: rc=%d\n%s\nstderr: %s", rc, got, errb.String())
	}
}

// The package is a normal Vanta package: it checks on every backend, and
// the non-compiled backends report clearly that it needs one.
func TestSqlitePackageOnOtherBackends(t *testing.T) {
	var out, errb bytes.Buffer
	if rc := runMain([]string{"check", filepath.Join("packages", "sqlite", "tests", "sqlite_test.vt")}, strings.NewReader(""), &out, &errb); rc != 0 {
		t.Fatalf("check: %s", errb.String())
	}
	out.Reset()
	errb.Reset()
	rc := runMain([]string{"run", filepath.Join("packages", "sqlite", "examples", "todo.vt")}, strings.NewReader(""), &out, &errb)
	if rc == 0 || !strings.Contains(errb.String(), "extern function 'sqlite3_open_v2' is implemented in C and needs a compiled backend") {
		t.Fatalf("VM: rc=%d %s", rc, errb.String())
	}
}

func TestSqlitePackageVendoredWithGet(t *testing.T) {
	ffiNeedCC(t)
	if !sqliteAvailable(t) {
		t.Skip("sqlite3.h / libsqlite3 not available")
	}
	pkg, err := filepath.Abs(filepath.Join("packages", "sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	os.WriteFile(filepath.Join(proj, "vanta.toml"), []byte("name = \"app\"\nversion = \"0.1.0\"\n"), 0644)
	wd, _ := os.Getwd()
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	var out, errb bytes.Buffer
	if rc := runMain([]string{"get", pkg}, strings.NewReader(""), &out, &errb); rc != 0 {
		t.Fatalf("vanta get: %s", errb.String())
	}
	src := "import \"sqlite\"\nlet db = sqlite.open(\":memory:\")\nprint(db.query_int(\"select 6 * 7\"))\n"
	got, stderr, code := ffiRunOpt(t, proj, "main.vt", src)
	if code != 0 || got != "42\n" {
		t.Fatalf("code=%d out=%q err=%s", code, got, stderr)
	}
}

// ---- packages/blas (bindgen against a system CBLAS) ----

var (
	blasOnce sync.Once
	blasOK   bool
)

// blasAvailable probes for a usable system CBLAS: macOS Accelerate
// (vecLib/cblas.h) first, then a standalone cblas.h with -lblas.
func blasAvailable(t *testing.T) bool {
	t.Helper()
	blasOnce.Do(func() {
		cc, err := exec.LookPath("clang")
		if err != nil {
			if cc, err = exec.LookPath("cc"); err != nil {
				return
			}
		}
		dir, err := os.MkdirTemp("", "vanta-blas-probe-*")
		if err != nil {
			return
		}
		defer os.RemoveAll(dir)
		probes := []struct {
			include string
			flags   []string
		}{
			{"vecLib/cblas.h", []string{"-framework", "Accelerate"}},
			{"cblas.h", []string{"-lblas"}},
		}
		for _, p := range probes {
			c := filepath.Join(dir, "probe.c")
			src := "#include <" + p.include + ">\nint main(void) { double x[2] = {1, 2}, y[2] = {3, 4}; return cblas_ddot(2, x, 1, y, 1) == 11.0 ? 0 : 1; }\n"
			os.WriteFile(c, []byte(src), 0644)
			out := filepath.Join(dir, "probe")
			args := append([]string{"-o", out, c}, p.flags...)
			if err := exec.Command(cc, args...).Run(); err != nil {
				continue
			}
			if exec.Command(out).Run() == nil {
				blasOK = true
				return
			}
		}
	})
	return blasOK
}

func TestBLASPackage(t *testing.T) {
	ffiNeedCC(t)
	if !blasAvailable(t) {
		t.Skip("no system CBLAS (Accelerate vecLib/cblas.h or cblas.h/-lblas) available")
	}
	var out, errb bytes.Buffer
	rc := runMain([]string{"test", "--opt", filepath.Join("packages", "blas", "tests")}, strings.NewReader(""), &out, &errb)
	if rc != 0 || !strings.Contains(out.String(), "ok: 3 passed, 0 failed") {
		t.Fatalf("vanta test --opt packages/blas/tests: rc=%d\n%s\n%s", rc, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	rc = runMain([]string{"run", "--opt", filepath.Join("packages", "blas", "examples", "dot.vt")}, strings.NewReader(""), &out, &errb)
	if rc != 0 || !strings.HasPrefix(out.String(), "32\n") || !strings.HasSuffix(out.String(), "6\n") {
		t.Fatalf("example: rc=%d\n%s\nstderr: %s", rc, out.String(), errb.String())
	}
}

// GCC's preprocessor injects stdc-predef.h as the first file entered
// from the synthetic input.c; mainFile must latch onto the real target
// header entered after it, not the predef header (regression: bindgen
// produced 0 functions on Linux/gcc while working on macOS/clang).
func TestBindgenPredefMainFileSelection(t *testing.T) {
	pp := `# 1 "/tmp/in.c"
# 1 "<built-in>" 1
# 1 "<command-line>" 1
# 1 "/tmp/in.c"
# 1 "/usr/include/stdc-predef.h" 1 3 4
#define __STDC_PREDEF_H 1
# 2 "/tmp/in.c" 2
# 1 "/proj/fixture.h" 1
int vx_add(int a, int b);
# 2 "/tmp/in.c" 2
int vx_other(void);
`
	g := newBindgen(bindgenOpts{header: "fixture.h"})
	if err := g.parsePreprocessed(pp, "/tmp/in.c"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(g.mainFile, "fixture.h") {
		t.Fatalf("mainFile=%q, want .../fixture.h", g.mainFile)
	}
	found := false
	for _, f := range g.funcs {
		if f.name == "vx_add" {
			found = true
		}
	}
	if !found {
		t.Fatalf("vx_add not collected from main file: %v", g.funcs)
	}
}
