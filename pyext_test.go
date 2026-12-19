// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Tests for the Python extension build (`vanta build --opt --lib --python`
// and `vanta pyext`) and the extended C-ABI library exports. Python-side
// tests are gated on python3 (and a C compiler) being present; the NumPy
// checks inside the driver skip cleanly when NumPy is unavailable.

func pyExtPython3(t *testing.T) string {
	t.Helper()
	ffiNeedCC(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found in PATH")
	}
	return py
}

func TestPyExtExample(t *testing.T) {
	py := pyExtPython3(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "vmath")
	var stdout, stderr bytes.Buffer
	rc := cmdBuild([]string{"--opt", "--lib", "--python", filepath.Join("examples", "pyext", "vmath.vt"), "-o", out}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("vanta build --opt --lib --python: rc=%d\nstdout:\n%s\nstderr:\n%s", rc, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "CPython extension") {
		t.Fatalf("unexpected build message: %q", stdout.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var so string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".so") || strings.HasSuffix(e.Name(), ".pyd") {
			so = filepath.Join(dir, e.Name())
		}
	}
	if so == "" {
		t.Fatalf("no extension module built in %s: %v", dir, entries)
	}
	// The combined C source and the C-ABI header are kept beside the module.
	for _, name := range []string{"vmath_pyext.c", "vmath.h"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
		if name == "vmath.h" && !strings.Contains(string(data), "double vanta_dot_array(VVec_f64") {
			t.Fatalf("header lacks the extended export:\n%s", string(data))
		}
	}
	// The generated module docstring documents ownership/lifetimes.
	src, _ := os.ReadFile(filepath.Join(dir, "vmath_pyext.c"))
	for _, want := range []string{"PyInit_vmath", "Ownership and lifetimes", "zero-copy"} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("generated wrapper lacks %q", want)
		}
	}

	var drvOut, drvErr bytes.Buffer
	// -X faulthandler: a crash in the extension prints the Python stack.
	cmd := exec.Command(py, "-X", "faulthandler", filepath.Join("examples", "pyext", "driver.py"), dir)
	cmd.Stdout, cmd.Stderr = &drvOut, &drvErr
	if err := cmd.Run(); err != nil {
		t.Fatalf("python driver failed: %v\nstdout:\n%s\nstderr:\n%s", err, drvOut.String(), drvErr.String())
	}
	if !strings.Contains(drvOut.String(), "vmath driver ok") {
		t.Fatalf("driver did not report success:\n%s\n%s", drvOut.String(), drvErr.String())
	}
}

func TestPyExtSubcommandAndErrors(t *testing.T) {
	pyExtPython3(t)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	// The pyext subcommand is an alias for build --opt --lib --python.
	if rc := runMain([]string{"pyext", filepath.Join("examples", "pyext", "vmath.vt"), "-o", filepath.Join(dir, "vmath")}, strings.NewReader(""), &stdout, &stderr); rc != 0 {
		t.Fatalf("vanta pyext: rc=%d\n%s\n%s", rc, stdout.String(), stderr.String())
	}
	// --freestanding and --python are incompatible (dynamic builds only).
	stdout.Reset()
	stderr.Reset()
	if rc := cmdBuild([]string{"--opt", "--lib", "--python", "--freestanding", filepath.Join("examples", "pyext", "vmath.vt"), "-o", filepath.Join(dir, "x")}, &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "--freestanding is not supported") {
		t.Fatalf("freestanding+python: rc=%d stderr=%q", rc, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if rc := runMain([]string{"pyext"}, strings.NewReader(""), &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "missing file") {
		t.Fatalf("pyext without file: rc=%d stderr=%q", rc, stderr.String())
	}
	// An invalid module name is rejected at generation time.
	stdout.Reset()
	stderr.Reset()
	src := filepath.Join(dir, "tiny.vt")
	os.WriteFile(src, []byte("fn one() -> int { return 1 }\n"), 0644)
	if rc := cmdBuild([]string{"--opt", "--python", src, "-o", filepath.Join(dir, "123bad")}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "not a valid Python identifier") {
		t.Fatalf("bad module name: rc=%d stderr=%q", rc, stderr.String())
	}
}

func TestPyExtUnsupportedTypeErrors(t *testing.T) {
	pyExtPython3(t)
	dir := t.TempDir()
	cases := []struct{ name, src, want string }{
		{"any map value", "fn bad(m: map<string, any>) -> int { return len(m) }\n", "unsupported type"},
		{"fn return", "fn inc(x: int) -> int { return x + 1 }\nfn bad() -> fn(int) -> int { return inc }\n", "cannot be returned"},
		{"generic", "fn bad<T>(x: T) -> int { return 1 }\n", "generic"},
	}
	for _, c := range cases {
		file := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "_")+".vt")
		os.WriteFile(file, []byte(c.src), 0644)
		var stdout, stderr bytes.Buffer
		rc := cmdBuild([]string{"--opt", "--python", file, "-o", filepath.Join(dir, "badmod")}, &stdout, &stderr)
		if rc == 0 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: rc=%d stderr=%q, want a generation error containing %q", c.name, rc, stderr.String(), c.want)
		}
	}
}

// An unannotated parameter whose type is inferred from a unique call
// site exists in the generated C only as a poly variant; pyext exports
// it through that variant when the C signature matches.
func TestPyExtUnannotatedInferred(t *testing.T) {
	py := pyExtPython3(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "inferred.vt")
	os.WriteFile(src, []byte("fn double(x) -> int { return x * 2 }\nfn use_it() -> int { return double(21) }\n"), 0644)
	var stdout, stderr bytes.Buffer
	if rc := cmdBuild([]string{"--opt", "--python", src, "-o", filepath.Join(dir, "infmod")}, &stdout, &stderr); rc != 0 {
		t.Fatalf("build: rc=%d\n%s\n%s", rc, stdout.String(), stderr.String())
	}
	out, err := exec.Command(py, "-c", "import sys; sys.path.insert(0, "+strconv.Quote(dir)+"); import infmod; assert infmod.double(21) == 42; assert infmod.use_it() == 42; print('ok')").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("call inferred exports: %v\n%s", err, out)
	}
}

// The extended --lib exports carry string/list/array/struct signatures in
// both the generated C and the header (scalar-only freestanding output is
// unchanged; see TestOptCABILibAndFreestanding).
func TestOptCABILibExtendedTypes(t *testing.T) {
	ffiNeedCC(t)
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "vext.vanta")
	src := `
import "array"
struct Pair { a: int, b: float, label: string }
fn shout(s: string) -> string { return s + "!" }
fn dot(xs: list<float>, ys: list<float>) -> float {
    let mut s = 0.0
    for i in 0..len(xs) { s += xs[i] * ys[i] }
    return s
}
fn ints(xs: array<i64>) -> array<i64> { return xs }
fn names(xs: list<string>) -> list<string> { return xs }
fn make_pair(a: int) -> Pair { return Pair(a: a, b: 1.5, label: "x") }
`
	os.WriteFile(srcFile, []byte(src), 0644)
	libPath := filepath.Join(dir, "libvext.a")
	var stdout, stderr bytes.Buffer
	if rc := cmdBuild([]string{"--opt", "--lib", srcFile, "-o", libPath}, &stdout, &stderr); rc != 0 {
		t.Fatalf("vanta build --opt --lib: rc=%d\n%s", rc, stderr.String())
	}
	hdr, err := os.ReadFile(filepath.Join(dir, "libvext.h"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"typedef struct { const char* data; int64_t len; } VStr;",
		"typedef struct { double* data; int64_t len; int64_t cap; } VVec_f64;",
		"typedef struct { int64_t* data; int64_t len; int64_t cap; } VVec_i64;",
		"typedef struct { VStr* data; int64_t len; int64_t cap; } VVec_str;",
		"struct S_Pair {",
		"VStr vanta_shout(VStr ",
		"double vanta_dot(VVec_f64 ",
		"VVec_i64 vanta_ints(VVec_i64 ",
		"S_Pair vanta_make_pair(",
	} {
		if !strings.Contains(string(hdr), want) {
			t.Errorf("header lacks %q:\n%s", want, string(hdr))
		}
	}
	// A C host can call the extended exports through the header.
	cc, _ := exec.LookPath("clang")
	if cc == "" {
		cc, _ = exec.LookPath("cc")
	}
	cHost := filepath.Join(dir, "host.c")
	os.WriteFile(cHost, []byte(`#include <stdio.h>
#include "libvext.h"
int main(void) {
    VStr s = vanta_shout((VStr){"hi", 2});
    double xs[2] = {1.0, 2.0}, ys[2] = {3.0, 4.0};
    double d = vanta_dot((VVec_f64){xs, 2, 2}, (VVec_f64){ys, 2, 2});
    S_Pair p = vanta_make_pair(7);
    printf("%.*s %.1f %lld %.1f\n", (int)s.len, s.data, d, (long long)p.v_a, p.v_b);
    return 0;
}
`), 0644)
	hostBin := filepath.Join(dir, "host")
	if out, err := exec.Command(cc, "-I", dir, cHost, libPath, "-lm", "-pthread", "-o", hostBin).CombinedOutput(); err != nil {
		t.Fatalf("linking C host: %v\n%s", err, out)
	}
	out, err := exec.Command(hostBin).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hi! 11.0 7 1.5\n" {
		t.Fatalf("C host output: got %q", string(out))
	}
}
