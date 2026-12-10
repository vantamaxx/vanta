// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBorrowCheckerErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "double_mut_borrow",
			src:  "let mut x = 1\nlet a = &mut x\nlet b = &mut x\nprint(*a, *b)\n",
			want: "already borrowed",
		},
		{
			name: "shared_then_mut",
			src:  "let mut x = 1\nlet a = &x\nlet b = &mut x\nprint(*a, *b)\n",
			want: "already borrowed",
		},
		{
			name: "mut_then_shared",
			src:  "let mut x = 1\nlet a = &mut x\nlet b = &x\nprint(*a, *b)\n",
			want: "mutably borrowed",
		},
		{
			name: "read_while_mut_borrowed",
			src:  "let mut x = 1\nlet a = &mut x\nprint(x)\n",
			want: "mutably borrowed",
		},
		{
			name: "assign_while_borrowed",
			src:  "let mut x = 1\nlet a = &x\nx = 2\nprint(*a)\n",
			want: "because it is borrowed",
		},
		{
			name: "mut_borrow_of_immutable",
			src:  "let x = 1\nlet a = &mut x\nprint(*a)\n",
			want: "immutable variable",
		},
		{
			name: "assign_through_imm_ref",
			src:  "fn f(p: &int) { *p = 2 }\nlet x = 1\nf(&x)\n",
			want: "immutable reference",
		},
		{
			name: "mutating_method_on_imm_ref",
			src:  "fn f(xs: &list<int>) { xs.push(1) }\nlet xs = [1]\nf(&xs)\n",
			want: "mutating method",
		},
		{
			name: "conflicting_call_args_mut_mut",
			src:  "fn f(a: &mut int, b: &mut int) { *a += 1; *b += 1 }\nlet mut x = 1\nf(&mut x, &mut x)\n",
			want: "more than once at a time",
		},
		{
			name: "conflicting_call_args_imm_mut",
			src:  "fn f(a: &int, b: &mut int) { *b = *a }\nlet mut x = 1\nf(&x, &mut x)\n",
			want: "also borrowed as immutable",
		},
		{
			name: "dangling_ref_return",
			src:  "fn bad() -> &int { let x = 5\n return &x }\n",
			want: "dangling reference",
		},
		{
			name: "dangling_local_ref_var_return",
			src:  "fn bad() -> &int { let x = 5\n let r = &x\n return r }\n",
			want: "dangling reference",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, err := ParseSource(tc.src, tc.name+".vanta")
			if err != nil {
				t.Fatalf("parse failed: %v", err)
			}
			errs := CheckProgram(prog, tc.name+".vanta")
			if len(errs) == 0 {
				t.Fatalf("expected borrow-checker error containing %q, got none", tc.want)
			}
			joined := strings.Join(errs, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("expected error containing %q, got:\n%s", tc.want, joined)
			}
		})
	}
}

func TestBorrowCheckerRuntimeAllBackends(t *testing.T) {
	src := `
struct Counter {
    val: int
}
fn inc(p: &mut int, d: int) {
    *p += d
}
fn bump_counter(c: &mut Counter) {
    c.val += 5
}
fn fill(xs: &mut list<int>) {
    xs.push(10)
    xs.push(20)
}
fn sum_ref(xs: &list<int>) -> int {
    return xs[0] + xs[1] + xs[2] + xs.len()
}
let mut n = 30
inc(&mut n, 12)
// Sequential sibling scopes release borrows cleanly
{
    let r1 = &mut n
    *r1 += 1
}
{
    let r2 = &n
    let r3 = &n
    if *r2 != *r3 { print("bad") }
}
let mut c = Counter(val: 7)
bump_counter(&mut c)
let mut xs = [1]
fill(&mut xs)
print(n, c.val, sum_ref(&xs))
`
	assertAllFourBackends(t, src, "43 12 34\n")
}

func TestOptMapsTryCatchAndLambdas(t *testing.T) {
	src := `
let mut scores = {"alice": 10, "bob": 20}
scores["carol"] = 30
scores["alice"] += 5
let had_bob = "bob" in scores
scores.delete("bob")
let mut total = 0
for (k, v) in scores.entries() {
    total += v
}

let mut caught = ""
fn risky(x: int) -> int {
    if x < 0 { throw "negative" }
    return x * 2
}
try {
    let _ = risky(-5)
} catch e {
    caught = e
}

fn apply(f: fn(int) -> int, x: int) -> int { return f(x) }
fn triple(x: int) -> int { return x * 3 }
let r1 = apply(triple, 7)
let r2 = apply(fn(x: int) -> int => x + 100, 23)
let xs = [1, 2, 3, 4, 5]
let ys = xs.filter(fn(x: int) -> bool => x % 2 == 1).map(fn(x: int) -> int => x * 10)
print(scores.len(), had_bob, total, caught, r1, r2, ys.sum())
`
	assertAllFourBackends(t, src, "2 true 45 negative 21 123 90\n")
}

func TestOptDwarfDebugBuild(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "dbg_demo.vanta")
	src := "fn add(a: int, b: int) -> int {\n    return a + b\n}\nprint(add(19, 23))\n"
	if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	// Verify #line directives are emitted when debugInfo=true
	prog, err := ParseSource(src, srcFile)
	if err != nil {
		t.Fatal(err)
	}
	cSrc, err := TranspileOptCWithOpts(prog, srcFile, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cSrc, "#line 2 ") {
		t.Fatalf("expected #line directive in debug C source")
	}
	bin := filepath.Join(dir, "dbg_demo")
	var out, errBuf bytes.Buffer
	rc := cmdBuild([]string{"--opt", "--debug", srcFile, "-o", bin}, &out, &errBuf)
	if rc != 0 {
		t.Fatalf("vanta build --opt --debug failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "DWARF debug") {
		t.Fatalf("expected DWARF debug build notice, got %q", out.String())
	}
	runOut, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("debug binary failed: %v", err)
	}
	if string(runOut) != "42\n" {
		t.Fatalf("debug binary output: got %q, want 42\\n", string(runOut))
	}
}

func TestProfilerAndTrace(t *testing.T) {
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "prof.vanta")
	traceFile := filepath.Join(dir, "trace.json")
	src := `
fn work(n: int) -> int {
    let mut s = 0
    for i in 0..n { s += i }
    return s
}
fn driver() -> int {
    return work(50) + work(50)
}
print(driver())
`
	if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	rc := cmdProfile([]string{"--trace", traceFile, srcFile}, strings.NewReader(""), &out, &errBuf)
	if rc != 0 {
		t.Fatalf("vanta profile failed (%d): %s", rc, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "=== Vanta Profile") || !strings.Contains(text, "work") || !strings.Contains(text, "driver") {
		t.Fatalf("unexpected profile output:\n%s", text)
	}
	traceBytes, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("missing trace file: %v", err)
	}
	var parsed struct {
		TraceEvents []chromeTraceEvent `json:"traceEvents"`
	}
	if err := json.Unmarshal(traceBytes, &parsed); err != nil {
		t.Fatalf("invalid Chrome Trace JSON: %v", err)
	}
	// driver (B+E) + 2*work (B+E) = 6 events
	if len(parsed.TraceEvents) < 6 {
		t.Fatalf("expected >= 6 trace events, got %d", len(parsed.TraceEvents))
	}
}

func TestInteractiveDebugger(t *testing.T) {
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "step.vanta")
	src := `fn double(n: int) -> int {
    let res = n * 2
    return res
}
let x = 21
let y = double(x)
print(y)
`
	if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	// Script: set breakpoint at line 3 (inside double), continue, inspect locals + eval + bt, then continue to finish
	script := "b 3\nc\nlocals\np res + 1\nbt\nc\n"
	var out, errBuf bytes.Buffer
	rc := cmdDebug([]string{srcFile}, strings.NewReader(script), &out, &errBuf)
	if rc != 0 {
		t.Fatalf("vanta debug failed (%d): %s", rc, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"breakpoint set", "res = 42", "43", "double", "program finished."} {
		if !strings.Contains(got, want) {
			t.Fatalf("debugger output missing %q:\n%s", want, got)
		}
	}
}

func TestRegistryServerPublishAndGet(t *testing.T) {
	regDir := t.TempDir()
	srv := httptest.NewServer(newRegistryHandler(regDir))
	defer srv.Close()

	// Create a publishable package
	pkgDir := t.TempDir()
	os.WriteFile(filepath.Join(pkgDir, "vanta.toml"), []byte("name = \"mathx\"\nversion = \"1.2.0\"\n"), 0644)
	os.WriteFile(filepath.Join(pkgDir, "mathx.vt"), []byte("fn cube(x: int) -> int { return x * x * x }\n"), 0644)

	t.Setenv("VANTA_REGISTRY", srv.URL+"/index.json")

	// 1. Publish to live HTTP registry
	var out, errBuf bytes.Buffer
	if rc := cmdPublish([]string{"--dir", pkgDir}, &out, &errBuf); rc != 0 {
		t.Fatalf("vanta publish failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "published mathx@1.2.0") {
		t.Fatalf("unexpected publish output: %s", out.String())
	}

	// 2. Search live HTTP registry
	out.Reset()
	errBuf.Reset()
	if rc := cmdSearch([]string{"math"}, &out, &errBuf); rc != 0 {
		t.Fatalf("vanta search failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "mathx 1.2.0") {
		t.Fatalf("unexpected search output: %s", out.String())
	}

	// 3. Install into a consumer project via `vanta get mathx@1.2.0`
	appDir := t.TempDir()
	os.WriteFile(filepath.Join(appDir, "vanta.toml"), []byte("name = \"app\"\nversion = \"0.1.0\"\n"), 0644)
	origWd, _ := os.Getwd()
	os.Chdir(appDir)
	defer os.Chdir(origWd)

	out.Reset()
	errBuf.Reset()
	if rc := cmdGet([]string{"mathx@1.2.0"}, &out, &errBuf); rc != 0 {
		t.Fatalf("vanta get failed (%d): %s", rc, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(appDir, "vendor", "mathx", "mathx.vt")); err != nil {
		t.Fatalf("expected vendored package file: %v", err)
	}
}

func TestEvalCompletionsAndVersion(t *testing.T) {
	// 1. Inline -e on default VM and --opt
	var out, errBuf bytes.Buffer
	if rc := runMain([]string{"-e", "print(21 * 2)"}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("vanta -e failed (%d): %s", rc, errBuf.String())
	}
	if out.String() != "42\n" {
		t.Fatalf("vanta -e: got %q, want 42\\n", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if rc := runMain([]string{"run", "--opt", "-e", "print(6 * 7)"}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("vanta run --opt -e failed (%d): %s", rc, errBuf.String())
	}
	if out.String() != "42\n" {
		t.Fatalf("vanta run --opt -e: got %q, want 42\\n", out.String())
	}

	// 2. Version --verbose
	out.Reset()
	errBuf.Reset()
	if rc := runMain([]string{"version", "--verbose"}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("vanta version --verbose failed (%d): %s", rc, errBuf.String())
	}
	for _, want := range []string{"vanta " + vantaVersion, "commit:", "runtime:", "opt-cc:"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("version --verbose missing %q:\n%s", want, out.String())
		}
	}

	// 3. Shell completions for bash, zsh, fish
	for _, sh := range []string{"bash", "zsh", "fish"} {
		out.Reset()
		errBuf.Reset()
		if rc := runMain([]string{"completion", sh}, strings.NewReader(""), &out, &errBuf); rc != 0 {
			t.Fatalf("vanta completion %s failed (%d): %s", sh, rc, errBuf.String())
		}
		if !strings.Contains(out.String(), "vanta") {
			t.Fatalf("completion %s missing vanta script", sh)
		}
	}
}

func TestOptCABILibAndFreestanding(t *testing.T) {
	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, err = exec.LookPath("cc")
		if err != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "vmath.vanta")
	src := `
fn add_mul(a: int, b: int, c: int) -> int {
    return (a + b) * c
}
fn hypot2(x: float, y: float) -> float {
    return x * x + y * y
}
`
	if err := os.WriteFile(srcFile, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. C-ABI static library (.a + .h) linked and called from a real C host program
	libPath := filepath.Join(dir, "libvmath.a")
	var out, errBuf bytes.Buffer
	if rc := cmdBuild([]string{"--opt", "--lib", srcFile, "-o", libPath}, &out, &errBuf); rc != 0 {
		t.Fatalf("vanta build --opt --lib failed (%d): %s", rc, errBuf.String())
	}
	hdrBytes, err := os.ReadFile(filepath.Join(dir, "libvmath.h"))
	if err != nil {
		t.Fatalf("missing generated C header: %v", err)
	}
	if !strings.Contains(string(hdrBytes), "int64_t vanta_add_mul(") {
		t.Fatalf("unexpected header:\n%s", string(hdrBytes))
	}
	cHost := filepath.Join(dir, "host.c")
	hostSrc := `#include <stdio.h>
#include "libvmath.h"
int main(void) {
    printf("%lld %.1f\n", (long long)vanta_add_mul(2, 5, 6), vanta_hypot2(3.0, 4.0));
    return 0;
}
`
	os.WriteFile(cHost, []byte(hostSrc), 0644)
	hostBin := filepath.Join(dir, "host")
	if cout, cerr := exec.Command(cc, "-I", dir, cHost, libPath, "-lm", "-pthread", "-o", hostBin).CombinedOutput(); cerr != nil {
		t.Fatalf("linking C host against Vanta .a failed: %v\n%s", cerr, string(cout))
	}
	runOut, err := exec.Command(hostBin).Output()
	if err != nil {
		t.Fatalf("C host execution failed: %v", err)
	}
	if string(runOut) != "42 25.0\n" {
		t.Fatalf("C host calling Vanta lib: got %q, want 42 25.0\\n", string(runOut))
	}

	// 2. Freestanding zero-libc object (.o + .h) compiled with -ffreestanding -fno-builtin
	objPath := filepath.Join(dir, "kernel_math.o")
	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{"--opt", "--freestanding", srcFile, "-o", objPath}, &out, &errBuf); rc != 0 {
		t.Fatalf("vanta build --opt --freestanding failed (%d): %s", rc, errBuf.String())
	}
	prog, _ := ParseSource(src, srcFile)
	fsC, _, err := TranspileOptCEx(prog, srcFile, optBuildOpts{Freestanding: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fsC, "<stdio.h>") || strings.Contains(fsC, "<stdlib.h>") || strings.Contains(fsC, "malloc(") {
		t.Fatalf("freestanding C must not reference libc headers or malloc")
	}
	// Link freestanding .o directly into a C host and invoke it!
	fsBin := filepath.Join(dir, "fs_host")
	cHost2 := filepath.Join(dir, "fs_host.c")
	os.WriteFile(cHost2, []byte(`#include <stdio.h>
#include "kernel_math.h"
int main(void) {
    printf("%lld\n", (long long)vanta_add_mul(3, 4, 6));
    return 0;
}
`), 0644)
	if cout, cerr := exec.Command(cc, "-I", dir, cHost2, objPath, "-o", fsBin).CombinedOutput(); cerr != nil {
		t.Fatalf("linking C host against freestanding Vanta .o failed: %v\n%s", cerr, string(cout))
	}
	fsOut, err := exec.Command(fsBin).Output()
	if err != nil {
		t.Fatalf("freestanding host execution failed: %v", err)
	}
	if string(fsOut) != "42\n" {
		t.Fatalf("freestanding host output: got %q, want 42\\n", string(fsOut))
	}
}
