// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func sbQ(s string) string { return strconv.Quote(s) }

// sbRunBoth runs src on the interpreter and the VM under cfg and returns the
// combined (stdout, error-string) per backend.
func sbRunBoth(t *testing.T, src string, cfg *SandboxConfig) (interpOut, interpErr, vmOut, vmErr string) {
	t.Helper()
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var iout, ierr bytes.Buffer
	it := NewInterpreter(&iout, &ierr, strings.NewReader(""), nil)
	it.SetSandbox(cfg)
	if rerr := it.Run(prog, ""); rerr != nil {
		interpErr = rerr.Error()
	}
	interpOut = iout.String()
	prog2, _ := ParseSource(src, "test.vt")
	var vout, verr bytes.Buffer
	if _, rerr := RunVMProgramSandbox(prog2, "test.vt", "", strings.NewReader(""), &vout, &verr, nil, cfg); rerr != nil {
		vmErr = rerr.Error()
	}
	vmOut = vout.String()
	return interpOut, interpErr, vmOut, vmErr
}

func sbExpectDeniedBoth(t *testing.T, name, src string, cfg *SandboxConfig, want string) {
	t.Helper()
	iout, ierr, vout, verr := sbRunBoth(t, src, cfg)
	if !strings.Contains(ierr, want) {
		t.Fatalf("%s interp: want error containing %q, got err=%q out=%q", name, want, ierr, iout)
	}
	if !strings.Contains(verr, want) {
		t.Fatalf("%s vm: want error containing %q, got err=%q out=%q", name, want, verr, vout)
	}
}

func sbExpectOKBoth(t *testing.T, name, src string, cfg *SandboxConfig, wantOut string) {
	t.Helper()
	iout, ierr, vout, verr := sbRunBoth(t, src, cfg)
	if ierr != "" {
		t.Fatalf("%s interp: unexpected err=%q out=%q", name, ierr, iout)
	}
	if verr != "" {
		t.Fatalf("%s vm: unexpected err=%q out=%q", name, verr, vout)
	}
	if !strings.Contains(iout, wantOut) || !strings.Contains(vout, wantOut) {
		t.Fatalf("%s: want out containing %q, interp=%q vm=%q", name, wantOut, iout, vout)
	}
}

func TestSandboxDenyWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "out.txt")
	src := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"x\")\nprint(\"wrote\")\n"
	sbExpectDeniedBoth(t, "write", src, &SandboxConfig{Enabled: true}, sandboxErrWrite)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("denied write created %s (err=%v)", target, err)
	}
	// allowed variant
	sbExpectOKBoth(t, "write-allowed", src, &SandboxConfig{Enabled: true, AllowWrite: true}, "wrote")
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "x" {
		t.Fatalf("allowed write content = %q err=%v", b, err)
	}
	// mkdir_all / remove are writes too
	sub := filepath.Join(dir, "sub")
	sbExpectDeniedBoth(t, "mkdir", "import \"os\"\nos.mkdir_all("+sbQ(sub)+")\nprint(\"made\")\n", &SandboxConfig{Enabled: true}, sandboxErrWrite)
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Fatalf("denied mkdir_all created %s", sub)
	}
	victim := filepath.Join(dir, "victim.txt")
	os.WriteFile(victim, []byte("v"), 0644)
	sbExpectDeniedBoth(t, "remove", "import \"os\"\nos.remove("+sbQ(victim)+")\nprint(\"gone\")\n", &SandboxConfig{Enabled: true}, sandboxErrWrite)
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("denied remove deleted %s: %v", victim, err)
	}
}

func TestSandboxReadAllowedAndNoSandboxUnaffected(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "data.txt")
	os.WriteFile(f, []byte("payload"), 0644)
	src := "import \"io\"\nimport \"os\"\nprint(io.read_file(" + sbQ(f) + "))\nprint(os.exists(" + sbQ(f) + "))\nprint(len(os.list_dir(" + sbQ(dir) + ")))\n"
	sbExpectOKBoth(t, "read", src, &SandboxConfig{Enabled: true}, "payload")
	// Without a sandbox the same write/proc programs work (existing behavior).
	target := filepath.Join(dir, "free.txt")
	ws := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"y\")\nprint(\"ok\")\n"
	sbExpectOKBoth(t, "no-sandbox-write", ws, nil, "ok")
}

func TestSandboxDenyProc(t *testing.T) {
	src := "import \"proc\"\nlet r = proc.run([\"echo\", \"hi\"])\nprint(r[\"stdout\"])\n"
	sbExpectDeniedBoth(t, "proc", src, &SandboxConfig{Enabled: true}, sandboxErrProc)
	sbExpectOKBoth(t, "proc-allowed", src, &SandboxConfig{Enabled: true, AllowProc: true}, "hi")
	shell := "import \"proc\"\nlet r = proc.run_shell(\"echo shell-hi\")\nprint(r[\"stdout\"])\n"
	sbExpectDeniedBoth(t, "proc-shell", shell, &SandboxConfig{Enabled: true}, sandboxErrProc)
	sbExpectOKBoth(t, "proc-shell-allowed", shell, &SandboxConfig{Enabled: true, AllowProc: true}, "shell-hi")
}

func TestSandboxDenyNet(t *testing.T) {
	sbExpectDeniedBoth(t, "http-get", "import \"http\"\nlet r = http.get(\"http://127.0.0.1:9/\")\nprint(r.status)\n", &SandboxConfig{Enabled: true}, sandboxErrNetwork)
	sbExpectDeniedBoth(t, "http-post", "import \"http\"\nlet r = http.post(\"http://127.0.0.1:9/\", \"b\")\nprint(r.status)\n", &SandboxConfig{Enabled: true}, sandboxErrNetwork)
	sbExpectDeniedBoth(t, "net-dial", "import \"net\"\nlet c = net.dial(\"127.0.0.1:9\")\nprint(\"dialed\")\n", &SandboxConfig{Enabled: true}, sandboxErrNetwork)
	sbExpectDeniedBoth(t, "net-listen", "import \"net\"\nlet l = net.listen(\"127.0.0.1:0\")\nprint(\"listening\")\nl.close()\n", &SandboxConfig{Enabled: true}, sandboxErrNetwork)
	sbExpectDeniedBoth(t, "http-listen", "import \"http\"\nlet s = http.listen(\"127.0.0.1:0\", fn(req) { return \"ok\" })\nprint(\"listening\")\ns.close()\n", &SandboxConfig{Enabled: true}, sandboxErrNetwork)

	// allowed variant: full local server+client round trip
	roundTrip := `
import "http"
let srv = http.listen("127.0.0.1:0", fn(req) { return "hello-sandbox" })
let r = http.get("http://" + srv.addr() + "/")
print(r.status, r.body)
srv.close()
`
	sbExpectOKBoth(t, "net-allowed", roundTrip, &SandboxConfig{Enabled: true, AllowNet: true}, "200 hello-sandbox")
}

func TestSandboxExtern(t *testing.T) {
	src := "extern fn triple(x: int) -> int\nprint(triple(2))\n"
	iout, ierr, vout, verr := sbRunBoth(t, src, &SandboxConfig{Enabled: true})
	if !strings.Contains(ierr, sandboxErrFFI) || !strings.Contains(verr, sandboxErrFFI) {
		t.Fatalf("sandbox extern: interp err=%q vm err=%q (outs %q %q)", ierr, verr, iout, vout)
	}
	// Without a sandbox the historical compiled-backend error is unchanged.
	_, ierr2, _, verr2 := sbRunBoth(t, src, nil)
	if !strings.Contains(ierr2, "needs a compiled backend") || !strings.Contains(verr2, "needs a compiled backend") {
		t.Fatalf("no-sandbox extern: interp err=%q vm err=%q", ierr2, verr2)
	}
}

// sbRunTimeout runs f on a goroutine so a broken limit fails the test
// instead of hanging it.
func sbRunTimeout(t *testing.T, d time.Duration, f func() string) string {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- f() }()
	select {
	case s := <-done:
		return s
	case <-time.After(d):
		t.Fatalf("program did not stop within %s", d)
		return ""
	}
}

func TestSandboxTimeLimit(t *testing.T) {
	src := "let mut i = 0\nwhile true { i += 1 }\nprint(i)\n"
	cfg := &SandboxConfig{Enabled: true, TimeLimitSec: 0.2}
	ierr := sbRunTimeout(t, 20*time.Second, func() string {
		_, e, _, _ := sbRunBoth(t, src, cfg)
		return e
	})
	// sbRunBoth runs interp first; run the VM separately to check both.
	verr := sbRunTimeout(t, 20*time.Second, func() string {
		prog, _ := ParseSource(src, "test.vt")
		var out, errOut bytes.Buffer
		_, rerr := RunVMProgramSandbox(prog, "test.vt", "", strings.NewReader(""), &out, &errOut, nil, cfg)
		if rerr != nil {
			return rerr.Error()
		}
		return ""
	})
	if !strings.Contains(ierr, sandboxErrTime) {
		t.Fatalf("interp time limit: err=%q", ierr)
	}
	if !strings.Contains(verr, sandboxErrTime) {
		t.Fatalf("vm time limit: err=%q", verr)
	}
	// A program that finishes inside the limit is unaffected.
	sbExpectOKBoth(t, "within-time", "print(\"quick\")\n", cfg, "quick")
}

func TestSandboxMemLimit(t *testing.T) {
	src := `
let mut xs = []
let mut i = 0
let chunk = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
while i < 200000 {
  push(xs, chunk + "${i}")
  i += 1
}
print("done")
`
	cfg := &SandboxConfig{Enabled: true, MemLimitMB: 1}
	ierr := sbRunTimeout(t, 30*time.Second, func() string {
		prog, _ := ParseSource(src, "test.vt")
		var out, errOut bytes.Buffer
		it := NewInterpreter(&out, &errOut, strings.NewReader(""), nil)
		it.SetSandbox(cfg)
		if rerr := it.Run(prog, ""); rerr != nil {
			return rerr.Error()
		}
		return out.String()
	})
	verr := sbRunTimeout(t, 30*time.Second, func() string {
		prog, _ := ParseSource(src, "test.vt")
		var out, errOut bytes.Buffer
		_, rerr := RunVMProgramSandbox(prog, "test.vt", "", strings.NewReader(""), &out, &errOut, nil, cfg)
		if rerr != nil {
			return rerr.Error()
		}
		return out.String()
	})
	if !strings.Contains(ierr, sandboxErrMemory) {
		t.Fatalf("interp mem limit: got %q", ierr)
	}
	if !strings.Contains(verr, sandboxErrMemory) {
		t.Fatalf("vm mem limit: got %q", verr)
	}
	sbExpectOKBoth(t, "within-mem", "print(\"small\")\n", &SandboxConfig{Enabled: true, MemLimitMB: 64}, "small")
}

func TestSandboxFlagParsing(t *testing.T) {
	cfg, rest, err := extractSandboxFlags([]string{"--sandbox", "--allow-net", "--mem-limit=128", "--time-limit", "2", "prog.vt", "-o", "out"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg == nil || !cfg.Enabled || !cfg.AllowNet || cfg.MemLimitMB != 128 || cfg.TimeLimitSec != 2 {
		t.Fatalf("cfg=%+v", cfg)
	}
	if strings.Join(rest, " ") != "prog.vt -o out" {
		t.Fatalf("rest=%v", rest)
	}
	// any single allow flag enables the sandbox; --cpu-limit is an alias
	cfg2, _, err := extractSandboxFlags([]string{"--allow-proc", "--cpu-limit=3", "a.vt"})
	if err != nil || cfg2 == nil || !cfg2.Enabled || !cfg2.AllowProc || cfg2.TimeLimitSec != 3 {
		t.Fatalf("cfg2=%+v err=%v", cfg2, err)
	}
	// --allow-fs-write alias, and flags after -- are not parsed
	cfg3, rest3, err := extractSandboxFlags([]string{"--allow-fs-write", "--", "--sandbox"})
	if err != nil || cfg3 == nil || !cfg3.AllowWrite || len(rest3) != 2 || rest3[1] != "--sandbox" {
		t.Fatalf("cfg3=%+v rest=%v err=%v", cfg3, rest3, err)
	}
	// no flags -> nil config
	cfg4, _, _ := extractSandboxFlags([]string{"prog.vt"})
	if cfg4 != nil {
		t.Fatalf("cfg4=%+v want nil", cfg4)
	}
	// invalid values are errors
	if _, _, err := extractSandboxFlags([]string{"--mem-limit=banana"}); err == nil {
		t.Fatal("want error for --mem-limit=banana")
	}
	if _, _, err := extractSandboxFlags([]string{"--mem-limit"}); err == nil {
		t.Fatal("want error for bare --mem-limit")
	}
	if _, _, err := extractSandboxFlags([]string{"--time-limit=-1"}); err == nil {
		t.Fatal("want error for --time-limit=-1")
	}
}

func TestSandboxRunCLI(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "cli.txt")
	src := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"x\")\nprint(\"wrote\")\n"
	var out, errb bytes.Buffer
	if code := runMain([]string{"run", "--sandbox", "-e", src}, strings.NewReader(""), &out, &errb); code != 1 || !strings.Contains(errb.String(), sandboxErrWrite) {
		t.Fatalf("sandbox run: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := runMain([]string{"run", "--sandbox", "--allow-write", "-e", src}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("allowed run: code=%d err=%q", code, errb.String())
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("allowed run did not write: %v", err)
	}
	// bad flag value -> usage error (2), no program run
	out.Reset()
	errb.Reset()
	if code := runMain([]string{"run", "--mem-limit=banana", "-e", "print(1)"}, strings.NewReader(""), &out, &errb); code != 2 {
		t.Fatalf("bad flag: code=%d err=%q", code, errb.String())
	}
}

func sbExec(t *testing.T, bin string, timeout time.Duration) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %s: %v (out=%q)", bin, err, combined.String())
		}
	}
	if ctx.Err() != nil {
		t.Fatalf("run %s timed out after %s (out=%q)", bin, timeout, combined.String())
	}
	return combined.String(), code
}

func TestSandboxOptGuardsAndLimits(t *testing.T) {
	dir := t.TempDir()
	denyNet := &SandboxConfig{Enabled: true}
	// network denied in compiled binary
	src := "import \"http\"\nlet r = http.get(\"http://127.0.0.1:9/\")\nprint(r.status)\n"
	bin := filepath.Join(dir, "netbin")
	if err := compileOptBinarySandbox(src, "test.vt", bin, denyNet); err != nil {
		t.Fatalf("compile net-denied: %v", err)
	}
	out, code := sbExec(t, bin, 30*time.Second)
	if code == 0 || !strings.Contains(out, sandboxErrNetwork) {
		t.Fatalf("opt net denied: code=%d out=%q", code, out)
	}
	// write denied, write allowed
	target := filepath.Join(dir, "opt.txt")
	wsrc := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"x\")\nprint(\"wrote\")\n"
	bin = filepath.Join(dir, "writebin")
	if err := compileOptBinarySandbox(wsrc, "test.vt", bin, denyNet); err != nil {
		t.Fatalf("compile write-denied: %v", err)
	}
	out, code = sbExec(t, bin, 30*time.Second)
	if code == 0 || !strings.Contains(out, sandboxErrWrite) {
		t.Fatalf("opt write denied: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("opt denied write created file")
	}
	bin = filepath.Join(dir, "writebin2")
	if err := compileOptBinarySandbox(wsrc, "test.vt", bin, &SandboxConfig{Enabled: true, AllowWrite: true}); err != nil {
		t.Fatalf("compile write-allowed: %v", err)
	}
	out, code = sbExec(t, bin, 30*time.Second)
	if code != 0 || !strings.Contains(out, "wrote") {
		t.Fatalf("opt write allowed: code=%d out=%q", code, out)
	}
	// proc denied
	psrc := "import \"proc\"\nlet r = proc.run([\"echo\", \"hi\"])\nprint(r[\"stdout\"])\n"
	bin = filepath.Join(dir, "procbin")
	if err := compileOptBinarySandbox(psrc, "test.vt", bin, denyNet); err != nil {
		t.Fatalf("compile proc-denied: %v", err)
	}
	out, code = sbExec(t, bin, 30*time.Second)
	if code == 0 || !strings.Contains(out, sandboxErrProc) {
		t.Fatalf("opt proc denied: code=%d out=%q", code, out)
	}
	// time limit kills an infinite loop (RLIMIT_CPU)
	loop := "let mut i = 0\nwhile true { i += 1 }\nprint(i)\n"
	bin = filepath.Join(dir, "loopbin")
	if err := compileOptBinarySandbox(loop, "test.vt", bin, &SandboxConfig{Enabled: true, TimeLimitSec: 1}); err != nil {
		t.Fatalf("compile loop: %v", err)
	}
	if _, code := sbExec(t, bin, 30*time.Second); code == 0 {
		t.Fatalf("opt time limit: loop exited 0")
	}
	// memory limit kills an allocating loop (arena accounting + RLIMIT_AS)
	alloc := "let mut s = \"\"\nlet mut i = 0\nwhile i < 100000000 {\n  s = s + \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\"\n  i += 1\n}\nprint(\"len ${len(s)}\")\n"
	bin = filepath.Join(dir, "allocbin")
	if err := compileOptBinarySandbox(alloc, "test.vt", bin, &SandboxConfig{Enabled: true, MemLimitMB: 64}); err != nil {
		t.Fatalf("compile alloc: %v", err)
	}
	out, code = sbExec(t, bin, 60*time.Second)
	if code == 0 || !strings.Contains(out, sandboxErrMemory) {
		t.Fatalf("opt mem limit: code=%d out=%q", code, out)
	}
}

func TestSandboxOptFFI(t *testing.T) {
	dir := t.TempDir()
	src := "extern fn puts(s: cstr) -> i32\nputs(\"hello-ffi\")\n"
	bin := filepath.Join(dir, "ffibin")
	if err := compileOptBinarySandbox(src, "test.vt", bin, &SandboxConfig{Enabled: true}); err == nil || !strings.Contains(err.Error(), sandboxErrFFI) {
		t.Fatalf("opt ffi denied: err=%v", err)
	}
	if err := compileOptBinarySandbox(src, "test.vt", bin, &SandboxConfig{Enabled: true, AllowFFI: true}); err != nil {
		t.Fatalf("opt ffi allowed compile: %v", err)
	}
	out, code := sbExec(t, bin, 30*time.Second)
	if code != 0 || !strings.Contains(out, "hello-ffi") {
		t.Fatalf("opt ffi allowed run: code=%d out=%q", code, out)
	}
}

func TestSandboxNativeGuardsAndWatchdog(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nat.txt")
	src := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"x\")\nprint(\"wrote\")\n"
	srcFile := filepath.Join(dir, "w.vt")
	os.WriteFile(srcFile, []byte(src), 0644)
	var out, errb bytes.Buffer
	bin := filepath.Join(dir, "natbin")
	if code := cmdBuildNativeSandbox([]string{srcFile, "-o", bin}, &out, &errb, &SandboxConfig{Enabled: true}); code != 0 {
		t.Fatalf("native build denied: code=%d err=%q out=%q", code, errb.String(), out.String())
	}
	combined, code := sbExec(t, bin, 30*time.Second)
	if code == 0 || !strings.Contains(combined, sandboxErrWrite) {
		t.Fatalf("native write denied: code=%d out=%q", code, combined)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("native denied write created file")
	}
	// time-limit watchdog kills an infinite loop
	loopFile := filepath.Join(dir, "loop.vt")
	os.WriteFile(loopFile, []byte("let mut i = 0\nwhile true { i += 1 }\nprint(i)\n"), 0644)
	bin2 := filepath.Join(dir, "natloop")
	out.Reset()
	errb.Reset()
	if code := cmdBuildNativeSandbox([]string{loopFile, "-o", bin2}, &out, &errb, &SandboxConfig{Enabled: true, TimeLimitSec: 1}); code != 0 {
		t.Fatalf("native loop build: code=%d err=%q", code, errb.String())
	}
	combined, code = sbExec(t, bin2, 30*time.Second)
	if code == 0 || !strings.Contains(combined, sandboxErrTime) {
		t.Fatalf("native time limit: code=%d out=%q", code, combined)
	}
}

// TestSandboxBytecodeEmbedding checks the build-time config survives gob
// serialization and is honored by RunCompiledProgram without an explicit
// runtime config (the standalone-binary path).
func TestSandboxBytecodeEmbedding(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "bc.txt")
	src := "import \"io\"\nio.write_file(" + sbQ(target) + ", \"x\")\nprint(\"wrote\")\n"
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatal(err)
	}
	p, err := CompileProgram(prog, "test.vt", dir)
	if err != nil {
		t.Fatal(err)
	}
	p.Sandbox = &SandboxConfig{Enabled: true}
	payload, err := SerializeProgram(p)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := DeserializeProgram(payload)
	if err != nil {
		t.Fatal(err)
	}
	if p2.Sandbox == nil || !p2.Sandbox.Enabled || p2.Sandbox.AllowWrite {
		t.Fatalf("round-tripped sandbox = %+v", p2.Sandbox)
	}
	var out, errb bytes.Buffer
	if _, rerr := RunCompiledProgram(p2, strings.NewReader(""), &out, &errb, nil); rerr == nil || !strings.Contains(rerr.Error(), sandboxErrWrite) {
		t.Fatalf("embedded sandbox run: err=%v out=%q", rerr, out.String())
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("embedded denied write created file")
	}
}
