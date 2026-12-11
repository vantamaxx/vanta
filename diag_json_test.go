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

func writeVantaTestFile(t *testing.T, dir, name, src string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

// parseJSONReport decodes the single --json document from stderr. It
// decodes into a generic map first so schema field names are pinned
// independently of the structs used to emit them.
func parseJSONReport(t *testing.T, stderrText string) jsonReport {
	t.Helper()
	trimmed := strings.TrimSpace(stderrText)
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		t.Fatalf("stderr is not one JSON document: %v\nstderr:\n%s", err, stderrText)
	}
	for _, k := range []string{"schema", "command", "status", "diagnostics"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("report missing key %q: %v", k, raw)
		}
	}
	if raw["schema"] != "vanta-diagnostics/1" {
		t.Fatalf("schema = %v, want vanta-diagnostics/1", raw["schema"])
	}
	var rep jsonReport
	if err := json.Unmarshal([]byte(trimmed), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	return rep
}

func TestJSONCheckTypeError(t *testing.T) {
	dir := t.TempDir()
	file := writeVantaTestFile(t, dir, "bad.vt", "let x: int = \"s\"\n")
	var out, errBuf bytes.Buffer
	rc := cmdCheck([]string{"--json", file}, &out, &errBuf)
	if rc != 1 {
		t.Fatalf("rc=%d, want 1; stderr=%s", rc, errBuf.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout not empty in --json mode: %q", out.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Command != "check" || rep.Status != "error" || rep.ErrorKind != errKindCompile {
		t.Fatalf("report header: %+v kind=%s", rep, rep.ErrorKind)
	}
	if len(rep.Diagnostics) != 1 {
		t.Fatalf("diagnostics=%v, want 1", rep.Diagnostics)
	}
	d := rep.Diagnostics[0]
	if d.Code != "VANTA001" || d.Severity != "error" || d.Expected != "int" || d.Actual != "string" {
		t.Fatalf("diag=%+v", d)
	}
	if d.File != file || d.Span == nil || d.Span.Line != 1 || d.Span.Col != 1 || d.Span.ByteOffset != 0 || d.Span.ByteEnd != 3 {
		t.Fatalf("diag file/span: %+v span=%+v", d, d.Span)
	}
	// Human mode is unchanged: caret snippet on stderr, rc 1.
	out.Reset()
	errBuf.Reset()
	if rc := cmdCheck([]string{file}, &out, &errBuf); rc != 1 || !strings.Contains(errBuf.String(), "type mismatch") || !strings.Contains(errBuf.String(), "^") {
		t.Fatalf("human check rc=%d stderr=%q", rc, errBuf.String())
	}
}

func TestJSONCheckArgMismatchAndEdit(t *testing.T) {
	dir := t.TempDir()
	argFile := writeVantaTestFile(t, dir, "arg.vt", "fn f(a: int) -> int { return a }\nprint(f(\"s\"))\n")
	var out, errBuf bytes.Buffer
	if rc := cmdCheck([]string{"--json", argFile}, &out, &errBuf); rc != 1 {
		t.Fatalf("arg rc=%d stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	d := rep.Diagnostics[0]
	if d.Code != "VANTA002" || d.Expected != "int" || d.Actual != "string" {
		t.Fatalf("arg diag=%+v", d)
	}
	// Did-you-mean undefined variable carries a mechanical edit.
	undefFile := writeVantaTestFile(t, dir, "undef.vt", "print(nope)\n")
	out.Reset()
	errBuf.Reset()
	if rc := cmdCheck([]string{undefFile, "--json"}, &out, &errBuf); rc != 1 {
		t.Fatalf("undef rc=%d stderr=%s", rc, errBuf.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	d = rep.Diagnostics[0]
	if d.Code != "VANTA010" || d.Edit == nil || d.Edit.Replacement != "copy" {
		t.Fatalf("undef diag=%+v edit=%+v", d, d.Edit)
	}
	if d.Span == nil || d.Span.ByteOffset != 6 || d.Span.ByteEnd != 10 {
		t.Fatalf("undef span=%+v, want bytes 6..10 (nope)", d.Span)
	}
}

func TestJSONCheckBoundsProof(t *testing.T) {
	dir := t.TempDir()
	file := writeVantaTestFile(t, dir, "bounds.vt", "let xs = [1, 2]\nprint(xs[5])\n")
	var out, errBuf bytes.Buffer
	rc := cmdCheck([]string{"--verify", "--json", file}, &out, &errBuf)
	if rc != 1 {
		t.Fatalf("rc=%d stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	d := rep.Diagnostics[0]
	if d.Code != "VANTA020" || d.Proof == nil || d.Proof.Status != "violated" || d.Proof.Kind != "bounds" {
		t.Fatalf("bounds diag=%+v proof=%+v", d, d.Proof)
	}
}

func TestJSONCheckOKAndUsage(t *testing.T) {
	dir := t.TempDir()
	file := writeVantaTestFile(t, dir, "ok.vt", "print(1)\n")
	var out, errBuf bytes.Buffer
	if rc := cmdCheck([]string{"--json", file}, &out, &errBuf); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errBuf.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout=%q, want empty", out.String())
	}
	if rep := parseJSONReport(t, errBuf.String()); rep.Status != "ok" || len(rep.Diagnostics) != 0 {
		t.Fatalf("ok report=%+v", rep)
	}
	out.Reset()
	errBuf.Reset()
	if rc := cmdCheck([]string{"--json"}, &out, &errBuf); rc != 2 {
		t.Fatalf("usage rc=%d, want 2", rc)
	}
	rep := parseJSONReport(t, errBuf.String())
	if len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "VANTA080" {
		t.Fatalf("usage diag=%+v", rep.Diagnostics)
	}
}

func TestJSONRun(t *testing.T) {
	dir := t.TempDir()
	good := writeVantaTestFile(t, dir, "hello.vt", "print(\"hello\", 42)\n")
	var out, errBuf bytes.Buffer
	rc := cmdRun([]string{"--json", good}, strings.NewReader(""), &out, &errBuf)
	if rc != 0 || out.String() != "hello 42\n" {
		t.Fatalf("run ok rc=%d stdout=%q stderr=%s", rc, out.String(), errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Command != "run" || rep.Status != "ok" || rep.Backend != "vm" {
		t.Fatalf("run report=%+v", rep)
	}
	// Type error: stdout untouched (empty), one JSON doc, exit 1.
	bad := writeVantaTestFile(t, dir, "bad.vt", "let x: int = \"s\"\n")
	out.Reset()
	errBuf.Reset()
	rc = cmdRun([]string{"--json", bad}, strings.NewReader(""), &out, &errBuf)
	if rc != 1 || out.Len() != 0 {
		t.Fatalf("run type rc=%d stdout=%q", rc, out.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.ErrorKind != errKindCompile || rep.Diagnostics[0].Code != "VANTA001" || rep.Diagnostics[0].Expected != "int" {
		t.Fatalf("run type report=%+v diag=%+v", rep, rep.Diagnostics[0])
	}
	// --opt type error classifies before any C compiler is needed.
	out.Reset()
	errBuf.Reset()
	rc = cmdRun([]string{"--opt", "--json", bad}, strings.NewReader(""), &out, &errBuf)
	if rc != 1 {
		t.Fatalf("run --opt type rc=%d, want 1; stderr=%s", rc, errBuf.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.Backend != "opt" || rep.Diagnostics[0].Code != "VANTA001" {
		t.Fatalf("run --opt report=%+v", rep)
	}
	// Runtime error: VANTA070/runtime, exit 1, stdout keeps prior output.
	boom := writeVantaTestFile(t, dir, "boom.vt", "print(\"before\")\nprint(1 / 0)\n")
	out.Reset()
	errBuf.Reset()
	rc = cmdRun([]string{"--json", boom}, strings.NewReader(""), &out, &errBuf)
	if rc != 1 || out.String() != "before\n" {
		t.Fatalf("run runtime rc=%d stdout=%q", rc, out.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.ErrorKind != errKindRuntime || rep.Diagnostics[0].Code != "VANTA070" {
		t.Fatalf("run runtime report=%+v diag=%+v", rep, rep.Diagnostics[0])
	}
	// Program-requested exit code passes through.
	exiter := writeVantaTestFile(t, dir, "exit.vt", "print(\"x\")\nexit(3)\n")
	out.Reset()
	errBuf.Reset()
	if rc := cmdRun([]string{"--json", exiter}, strings.NewReader(""), &out, &errBuf); rc != 3 || out.String() != "x\n" {
		t.Fatalf("run exit(3) rc=%d stdout=%q stderr=%s", rc, out.String(), errBuf.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.ErrorKind != errKindRuntime {
		t.Fatalf("exit report kind=%s", rep.ErrorKind)
	}
}

func TestJSONRunOptToolchainMissing(t *testing.T) {
	// No clang/cc in PATH: the --opt compile is a toolchain failure (4).
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	good := writeVantaTestFile(t, dir, "hello.vt", "print(\"hello\", 42)\n")
	var out, errBuf bytes.Buffer
	rc := cmdRun([]string{"--opt", "--json", good}, strings.NewReader(""), &out, &errBuf)
	if rc != exitToolchain {
		t.Fatalf("rc=%d, want 4; stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Backend != "opt" || rep.ErrorKind != errKindToolchain || rep.Diagnostics[0].Code != "VANTA091" {
		t.Fatalf("report=%+v diag=%+v", rep, rep.Diagnostics[0])
	}
}

// goOnlyPATH points PATH at a directory containing only a `go` symlink,
// so --opt has no C compiler while --native can still build.
func goOnlyPATH(t *testing.T) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	fakebin := t.TempDir()
	if err := os.Symlink(goBin, filepath.Join(fakebin, "go")); err != nil {
		t.Skipf("symlink go: %v", err)
	}
	t.Setenv("PATH", fakebin)
}

func TestJSONBuildFallbackAndNoFallback(t *testing.T) {
	goOnlyPATH(t)
	dir := t.TempDir()
	good := writeVantaTestFile(t, dir, "hello.vt", "print(\"hello\", 42)\n")
	outBin := filepath.Join(dir, "prog")

	// JSON default chain: opt fails (no C compiler), native succeeds.
	var out, errBuf bytes.Buffer
	rc := cmdBuild([]string{"--json", good, "-o", outBin}, &out, &errBuf)
	if rc != 0 {
		t.Fatalf("fallback build rc=%d stderr=%s", rc, errBuf.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout=%q, want empty in --json mode", out.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Status != "ok" || rep.Backend != "native" {
		t.Fatalf("report=%+v", rep)
	}
	if rep.Fallback == nil || len(rep.Fallback.Attempted) != 1 || rep.Fallback.Attempted[0] != "opt" ||
		rep.Fallback.Used != "native" || rep.Fallback.Reason != "toolchain-missing" || rep.Fallback.Detail == "" {
		t.Fatalf("fallback=%+v", rep.Fallback)
	}
	if len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Severity != "warning" || rep.Diagnostics[0].Code != "VANTA091" {
		t.Fatalf("warning diags=%+v", rep.Diagnostics)
	}

	// Human default chain: existing notice plus the stable line.
	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{good, "-o", outBin}, &out, &errBuf); rc != 0 {
		t.Fatalf("human fallback rc=%d stderr=%s", rc, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "vanta build: --opt backend unavailable; falling back to --native") ||
		!strings.Contains(errBuf.String(), "vanta: fallback opt->native reason=toolchain-missing") {
		t.Fatalf("human fallback stderr=%q", errBuf.String())
	}
	if !strings.Contains(out.String(), "built") {
		t.Fatalf("human fallback stdout=%q", out.String())
	}

	// --no-fallback: the primary (opt) backend fails instead.
	out.Reset()
	errBuf.Reset()
	rc = cmdBuild([]string{"--no-fallback", "--json", good, "-o", outBin}, &out, &errBuf)
	if rc != exitToolchain {
		t.Fatalf("no-fallback rc=%d, want 4; stderr=%s", rc, errBuf.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.Backend != "opt" || rep.Fallback != nil || rep.ErrorKind != errKindToolchain {
		t.Fatalf("no-fallback report=%+v", rep)
	}
	// Explicit opt with no C compiler is also exit 4 (human mode too).
	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{"--opt", good, "-o", outBin}, &out, &errBuf); rc != exitToolchain {
		t.Fatalf("explicit opt rc=%d, want 4; stderr=%s", rc, errBuf.String())
	}
}

func TestJSONBuildBackendSelection(t *testing.T) {
	dir := t.TempDir()
	good := writeVantaTestFile(t, dir, "hello.vt", "print(\"hello\", 42)\n")
	outBin := filepath.Join(dir, "prog")
	var out, errBuf bytes.Buffer
	rc := cmdBuild([]string{"--backend=bytecode", "--json", good, "-o", outBin}, &out, &errBuf)
	if rc != 0 {
		t.Fatalf("backend=bytecode rc=%d stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Backend != "bytecode" || rep.Status != "ok" {
		t.Fatalf("report=%+v", rep)
	}
	// Invalid and conflicting selections are usage errors (2).
	for _, args := range [][]string{
		{"--backend=bogus", "--json", good, "-o", outBin},
		{"--opt", "--backend=native", "--json", good, "-o", outBin},
		{"--backend", "--json", good, "-o", outBin},
	} {
		out.Reset()
		errBuf.Reset()
		if rc := cmdBuild(args, &out, &errBuf); rc != exitUsage {
			t.Fatalf("args %v rc=%d, want 2; stderr=%s", args, rc, errBuf.String())
		}
		rep = parseJSONReport(t, errBuf.String())
		if len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "VANTA080" {
			t.Fatalf("args %v diag=%+v", args, rep.Diagnostics)
		}
	}
}

func TestJSONBuildUnsupportedFreestanding(t *testing.T) {
	dir := t.TempDir()
	file := writeVantaTestFile(t, dir, "defer.vt", "fn cleanup() { print(\"c\") }\ndefer cleanup()\nprint(\"hi\")\n")
	var out, errBuf bytes.Buffer
	rc := cmdBuild([]string{"--opt", "--freestanding", "--json", file, "-o", filepath.Join(dir, "kern.o")}, &out, &errBuf)
	if rc != exitUnsupported {
		t.Fatalf("rc=%d, want 3; stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Backend != "opt" || rep.ErrorKind != errKindUnsupported || rep.Diagnostics[0].Code != "VANTA090" {
		t.Fatalf("report=%+v diag=%+v", rep, rep.Diagnostics[0])
	}
	// Human mode maps the same failure to exit 3.
	out.Reset()
	errBuf.Reset()
	if rc := cmdBuild([]string{"--opt", "--freestanding", file, "-o", filepath.Join(dir, "kern.o")}, &out, &errBuf); rc != exitUnsupported {
		t.Fatalf("human rc=%d, want 3; stderr=%s", rc, errBuf.String())
	}
}

func TestJSONBuildTypeErrorDefaultChain(t *testing.T) {
	dir := t.TempDir()
	bad := writeVantaTestFile(t, dir, "bad.vt", "let x: int = \"s\"\n")
	var out, errBuf bytes.Buffer
	rc := cmdBuild([]string{"--json", bad, "-o", filepath.Join(dir, "prog")}, &out, &errBuf)
	if rc != 1 {
		t.Fatalf("rc=%d, want 1; stderr=%s", rc, errBuf.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.ErrorKind != errKindCompile || rep.Backend != "bytecode" {
		t.Fatalf("report=%+v", rep)
	}
	if len(rep.Diagnostics) != 1 || rep.Diagnostics[0].Code != "VANTA001" || rep.Diagnostics[0].Expected != "int" || rep.Diagnostics[0].Actual != "string" {
		t.Fatalf("diags=%+v", rep.Diagnostics)
	}
	if rep.Fallback != nil {
		t.Fatalf("fallback on total failure=%+v, want nil", rep.Fallback)
	}
}

func TestJSONTestRunner(t *testing.T) {
	dir := t.TempDir()
	writeVantaTestFile(t, dir, "a_test.vt", "fn test_ok() { assert_eq(1 + 1, 2) }\nfn test_bad() { assert_eq(1 + 1, 3) }\n")
	var out, errBuf bytes.Buffer
	rc := cmdTest([]string{"--json", dir}, strings.NewReader(""), &out, &errBuf)
	if rc != 1 {
		t.Fatalf("rc=%d, want 1; stderr=%s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "PASS") {
		t.Fatalf("stdout=%q, want PASS line preserved", out.String())
	}
	rep := parseJSONReport(t, errBuf.String())
	if rep.Command != "test" || rep.Backend != "vm" || rep.ErrorKind != errKindRuntime {
		t.Fatalf("report=%+v", rep)
	}
	found := false
	for _, d := range rep.Diagnostics {
		if d.Code == "VANTA071" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no VANTA071 in %+v", rep.Diagnostics)
	}
	// All-pass: ok document, exit 0.
	writeVantaTestFile(t, dir, "a_test.vt", "fn test_ok() { assert_eq(1 + 1, 2) }\n")
	out.Reset()
	errBuf.Reset()
	if rc := cmdTest([]string{"--json", dir}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("all-pass rc=%d stderr=%s", rc, errBuf.String())
	}
	rep = parseJSONReport(t, errBuf.String())
	if rep.Status != "ok" || len(rep.Diagnostics) != 0 {
		t.Fatalf("all-pass report=%+v", rep)
	}
}

func TestDiagCodeMapping(t *testing.T) {
	cases := []struct{ msg, want string }{
		{"type mismatch: cannot assign string to 'x' of type int", "VANTA001"},
		{"argument 1: expected int, got string", "VANTA002"},
		{"f expects 2 argument(s), got 1", "VANTA003"},
		{"missing return: function is declared to return int but not every path returns a value", "VANTA004"},
		{"non-exhaustive match on enum E: missing A", "VANTA005"},
		{"struct P has no field 'y'", "VANTA006"},
		{"invalid assignment target", "VANTA007"},
		{"undefined variable 'nope'", "VANTA010"},
		{"unknown type 'widget'", "VANTA011"},
		{"cannot assign to immutable 'x' (declare it with 'let mut')", "VANTA012"},
		{"'break' outside a loop", "VANTA013"},
		{"static index out of bounds: index is always >= the length", "VANTA020"},
		{"static contract violation calling f: requires 'x > 0' fails", "VANTA021"},
		{"cannot borrow 'x' as mutable because it is already borrowed", "VANTA040"},
		{"use of moved value 'p'", "VANTA041"},
		{"use of arena value after free", "VANTA042"},
		{"'raw.ptr' requires an unsafe block", "VANTA050"},
		{"something entirely unmapped", "VANTA099"},
	}
	for _, tc := range cases {
		if got := diagCodeForMessage(tc.msg); got != tc.want {
			t.Errorf("diagCodeForMessage(%q)=%s, want %s", tc.msg, got, tc.want)
		}
	}
	// expected/actual extraction
	if exp, act := extractExpectedActual("return type mismatch: expected int, got string"); exp != "int" || act != "string" {
		t.Errorf("return mismatch exp/act=%q/%q", exp, act)
	}
	if exp, act := extractExpectedActual("type mismatch: cannot assign string to 'x' (int)"); exp != "int" || act != "string" {
		t.Errorf("assign paren exp/act=%q/%q", exp, act)
	}
	// classification: tagged errors win, text heuristics classify the rest
	if k := classifyError(wrapBackendError(errKindToolchain, fmt.Errorf("boom"))); k != errKindToolchain {
		t.Errorf("tagged classify=%s", k)
	}
	if k := classifyErrorText("test.vt:1:1: --opt backend: operator \"+\" not supported in --opt"); k != errKindUnsupported {
		t.Errorf("opt fail classify=%s", k)
	}
	if k := classifyErrorText("vanta --opt: neither `clang` nor `cc` found in PATH"); k != errKindToolchain {
		t.Errorf("cc missing classify=%s", k)
	}
	if k := classifyErrorText("test.vt:1:1: type mismatch: cannot assign string to 'x' of type int"); k != errKindCompile {
		t.Errorf("checker classify=%s", k)
	}
	// byte offsets are byte-based like the lexer columns
	if off, ok := byteOffsetForLineCol("ab\ncd\n", 2, 2); !ok || off != 4 {
		t.Errorf("byteOffset(2,2)=%d ok=%v, want 4", off, ok)
	}
	if sp := jsonSpanFor(1, 2, 0, 0, "ab\ncd\n"); sp == nil || sp.ByteOffset != 1 || sp.ByteEnd != 2 || sp.EndCol != 3 {
		t.Errorf("span=%+v", sp)
	}
}
