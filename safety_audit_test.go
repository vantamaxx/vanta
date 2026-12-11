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

func runAuditNative(t *testing.T, src string) (string, string, int) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go compiler not in PATH")
	}
	prog, err := ParseSource(src, "audit.vt")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if errs := CheckProgram(prog, "audit.vt"); len(errs) > 0 {
		t.Fatalf("checker failed: %v", errs)
	}
	goSrc, err := TranspileProgram(prog, "audit.vt")
	if err != nil {
		t.Fatalf("TranspileProgram failed: %v", err)
	}
	tmp := t.TempDir()
	mainGo := filepath.Join(tmp, "main.go")
	if err := os.WriteFile(mainGo, []byte(goSrc), 0644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "prog")
	if out, err := exec.Command(goBin, "build", "-o", bin, mainGo).CombinedOutput(); err != nil {
		t.Fatalf("go build native failed: %v\n%s", err, string(out))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running native binary failed: %v", err)
		}
		code = ee.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func runAuditOpt(t *testing.T, src string, debugInfo bool) (string, string, int) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	bin := filepath.Join(t.TempDir(), "opt_prog")
	if err := compileOptBinaryWithOpts(src, "audit.vt", bin, debugInfo); err != nil {
		t.Fatalf("compileOptBinaryWithOpts(debug=%v) failed: %v", debugInfo, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running opt binary failed: %v", err)
		}
		code = ee.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func assertAuditAllBackends(t *testing.T, src, want string) {
	t.Helper()
	gotI, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interp failed: %v (stdout=%q)", err, gotI)
	}
	if want != "" && gotI != want {
		t.Fatalf("interp stdout = %q, want %q", gotI, want)
	}
	gotVM, err := runVMSrc(src, ".")
	if err != nil {
		t.Fatalf("vm failed: %v (stdout=%q)", err, gotVM)
	}
	if gotVM != gotI {
		t.Fatalf("vm stdout = %q, want %q", gotVM, gotI)
	}
	gotN, errN, codeN := runAuditNative(t, src)
	if codeN != 0 {
		t.Fatalf("native exited %d: stdout=%q stderr=%q", codeN, gotN, errN)
	}
	if gotN != gotI {
		t.Fatalf("native stdout = %q, want %q", gotN, gotI)
	}
	gotO, errO, codeO := runAuditOpt(t, src, false)
	if codeO != 0 {
		t.Fatalf("opt exited %d: stdout=%q stderr=%q", codeO, gotO, errO)
	}
	if gotO != gotI {
		t.Fatalf("opt stdout = %q, want %q", gotO, gotI)
	}
}

func assertAuditAllBackendsFail(t *testing.T, src, wantErr, forbiddenOut string) {
	t.Helper()
	outI, errI := runInterpSrc(src, ".")
	if errI == nil || !strings.Contains(errI.Error(), wantErr) {
		t.Fatalf("interp expected error containing %q, got out=%q err=%v", wantErr, outI, errI)
	}
	if forbiddenOut != "" && strings.Contains(outI, forbiddenOut) {
		t.Fatalf("interp unexpectedly printed %q in %q", forbiddenOut, outI)
	}

	outV, errV := runVMSrc(src, ".")
	if errV == nil || !strings.Contains(errV.Error(), wantErr) {
		t.Fatalf("vm expected error containing %q, got out=%q err=%v", wantErr, outV, errV)
	}
	if forbiddenOut != "" && strings.Contains(outV, forbiddenOut) {
		t.Fatalf("vm unexpectedly printed %q in %q", forbiddenOut, outV)
	}

	outN, errN, codeN := runAuditNative(t, src)
	if codeN == 0 || !strings.Contains(errN, wantErr) {
		t.Fatalf("native expected exit!=0 & %q, got code=%d out=%q stderr=%q", wantErr, codeN, outN, errN)
	}
	if forbiddenOut != "" && strings.Contains(outN, forbiddenOut) {
		t.Fatalf("native unexpectedly printed %q in %q", forbiddenOut, outN)
	}

	outO, errO, codeO := runAuditOpt(t, src, false)
	if codeO == 0 || !strings.Contains(errO, wantErr) {
		t.Fatalf("opt expected exit!=0 & %q, got code=%d out=%q stderr=%q", wantErr, codeO, outO, errO)
	}
	if forbiddenOut != "" && strings.Contains(outO, forbiddenOut) {
		t.Fatalf("opt unexpectedly printed %q in %q", forbiddenOut, outO)
	}
}

// #1: unwrap() on none and err(...) must fail cleanly on all 4 backends (never return 1).
func TestSafetyAuditUnwrapNoneAndErr(t *testing.T) {
	t.Run("uncaught_none", func(t *testing.T) {
		assertAuditAllBackendsFail(t, `
fn mk_none() -> int? { return none }
print(mk_none().unwrap())
`, "none", "1")
	})

	t.Run("uncaught_err", func(t *testing.T) {
		assertAuditAllBackendsFail(t, `
fn mk_err() -> Result<int, string> { return err("boom") }
print(mk_err().unwrap())
`, "boom", "1")
	})

	t.Run("catchable_unwrap", func(t *testing.T) {
		assertAuditAllBackends(t, `
fn mk_none() -> int? { return none }
fn mk_err() -> Result<int, string> { return err("boom") }
let mut a = 0
try { a = mk_none().unwrap() } catch e { print("none:", e) }
print("a=", a)
let mut b = 0
try { b = mk_err().unwrap() } catch e { print("err:", e) }
print("b=", b)
`, "none: called unwrap on none\na= 0\nerr: boom\nb= 0\n")
	})
}

// #2: checked int64 overflow/shifts/conversions and explicit wrapping_* across all 4 backends.
func TestSafetyAuditCheckedInt64AndWrapping(t *testing.T) {
	t.Run("uncaught_overflow", func(t *testing.T) {
		assertAuditAllBackendsFail(t, `
fn id(x: int) -> int { return x }
print(id(9223372036854775807) + id(1))
`, "integer overflow", "")
	})

	t.Run("catchable_overflows_and_ranges", func(t *testing.T) {
		assertAuditAllBackends(t, `
fn id(x: int) -> int { return x }
fn fid(x: float) -> float { return x }
fn sid(x: string) -> string { return x }

let mx = id(9223372036854775807)
let mn = id(-9223372036854775807) - id(1)
let neg1 = id(-1)
let two = id(2)
let one = id(1)
let eight = id(8)
let s64 = id(64)
let sneg = id(-1)

let mut ok = 0
try { let _ = mx + one } catch e { ok += 1 }
try { let _ = mn - one } catch e { ok += 1 }
try { let _ = mx * two } catch e { ok += 1 }
try { let _ = mn / neg1 } catch e { ok += 1 }
try { let _ = mn % neg1 } catch e { ok += 1 }
try { let _ = -mn } catch e { ok += 1 }
try { let _ = abs(mn) } catch e { ok += 1 }
try { let _ = two ** id(63) } catch e { ok += 1 }
try { let _ = one << sneg } catch e { ok += 1 }
try { let _ = one << s64 } catch e { ok += 1 }
try { let _ = eight >> sneg } catch e { ok += 1 }
try { let _ = eight >> s64 } catch e { ok += 1 }
try { let _ = int(fid(0.0) / fid(0.0)) } catch e { ok += 1 }
try { let _ = int(fid(1.0) / fid(0.0)) } catch e { ok += 1 }
try { let _ = int(fid(1e300)) } catch e { ok += 1 }
try { let _ = int(sid("999999999999999999999999")) } catch e { ok += 1 }
print("caught=", ok)
`, "caught= 16\n")
	})

	t.Run("valid_edge_cases_and_wrapping", func(t *testing.T) {
		assertAuditAllBackends(t, `
fn id(x: int) -> int { return x }
fn fid(x: float) -> float { return x }
fn sid(x: string) -> string { return x }
let mx = id(9223372036854775807)
let mn = id(-9223372036854775807) - id(1)
print(id(-2) ** id(63))
print(id(1) << id(63))
print(id(1) ** id(1000000000))
print(int(fid(-9223372036854775808.0)))
print(int(sid("42")))
print(int(sid("-9223372036854775808")))
print(wrapping_add(mx, id(1)))
print(wrapping_sub(mn, id(1)))
print(wrapping_mul(id(4294967296), id(4294967296)))
`, "-9223372036854775808\n-9223372036854775808\n1\n-9223372036854775808\n42\n-9223372036854775808\n-9223372036854775808\n9223372036854775807\n0\n")
	})
}

// #3: --opt build must reject par for mutating an outer scalar variable.
func TestSafetyAuditParForRaceRejectedOpt(t *testing.T) {
	src := `
let mut s = 0
par for i in 0..10 {
    s += i
}
print(s)
`
	err := compileOptBinary(src, "race.vt", filepath.Join(t.TempDir(), "race_bin"))
	if err == nil {
		t.Fatalf("expected compileOptBinary to reject data race in par for, succeeded unexpectedly")
	}
	if !strings.Contains(err.Error(), "par for") {
		t.Fatalf("expected par for diagnostic, got: %v", err)
	}
}

// #5: runaway recursion in --opt and --opt --debug fails cleanly with catchable stack overflow.
func TestSafetyAuditOptRecursionStackGuard(t *testing.T) {
	uncaught := `
fn inf(n: int) -> int { return 1 + inf(n + 1) }
print(inf(0))
`
	caught := `
fn inf(n: int) -> int { return 1 + inf(n + 1) }
fn ok_fn(x: int) -> int { return x * 2 }
try {
    print(inf(0))
} catch e {
    print("caught:", e)
}
print(ok_fn(21))
`
	tco := `
fn countdown(n: int, acc: int) -> int {
    if n == 0 { return acc }
    return countdown(n - 1, acc + n)
}
print(countdown(100000, 0))
`
	for _, debugInfo := range []bool{false, true} {
		outU, errU, codeU := runAuditOpt(t, uncaught, debugInfo)
		if codeU <= 0 || !strings.Contains(errU, "stack overflow") {
			t.Fatalf("opt(debug=%v) uncaught recursion: want exit>0 & 'stack overflow', got code=%d out=%q stderr=%q", debugInfo, codeU, outU, errU)
		}
		// The interpreter reports the recursive call site (the '(' at
		// 2:39); --opt must too, not the `n + 1` operator span inside the
		// argument that argument evaluation last recorded.
		if want := "audit.vt:2:39: stack overflow (call depth exceeded)"; !strings.HasPrefix(errU, want) {
			t.Fatalf("opt(debug=%v) uncaught recursion: want stderr prefix %q, got %q", debugInfo, want, errU)
		}
		outC, errC, codeC := runAuditOpt(t, caught, debugInfo)
		if codeC != 0 || outC != "caught: stack overflow (call depth exceeded)\n42\n" {
			t.Fatalf("opt(debug=%v) caught recursion: code=%d out=%q stderr=%q", debugInfo, codeC, outC, errC)
		}
		t.Run("deep_self_tail_recursion", func(t *testing.T) {
			outT, errT, codeT := runAuditOpt(t, tco, debugInfo)
			if codeT != 0 || outT != "5000050000\n" {
				t.Fatalf("opt(debug=%v) self tail recursion: code=%d out=%q stderr=%q", debugInfo, codeT, outT, errT)
			}
		})
	}
}

// #6: --native enforces runtime use-after-arena-free across structs, containers, and raw buffers.
func TestSafetyAuditNativeArenaUseAfterFree(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"struct_direct_read", `
import "arena"
struct P { x: int }
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let p = a.alloc(P(x: 7))
drop_arena(a)
print(p.x)
`},
		// Known position delta: the interpreter passes the arena struct by
		// reference, so the fault surfaces at the field read inside getx
		// (5:33). --opt copies the struct at the call, so the fault surfaces
		// at the caller argument (the `p` in `getx(p)`). Matching the
		// interpreter would require reference-passing arena structs through
		// calls; the error itself and exit behaviour are identical.
		{"struct_helper_read", `
import "arena"
struct P { x: int }
fn drop_arena(a: arena) { a.free() }
fn getx(p: P) -> int { return p.x }
let a = arena.new()
let p = a.alloc(P(x: 7))
drop_arena(a)
print(getx(p))
`},
		{"struct_field_write", `
import "arena"
struct P { x: int }
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let mut p = a.alloc(P(x: 7))
drop_arena(a)
p.x = 9
print(p.x)
`},
		{"struct_mutating_method", `
import "arena"
struct P { x: int }
impl P {
    fn bump(self) { self.x += 1 }
}
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let mut p = a.alloc(P(x: 7))
drop_arena(a)
p.bump()
print(p.x)
`},
		{"struct_print", `
import "arena"
struct P { x: int }
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let p = a.alloc(P(x: 7))
drop_arena(a)
print(p)
`},
		{"list", `
import "arena"
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let xs = a.alloc([1, 2])
drop_arena(a)
print(xs[0])
`},
		{"map", `
import "arena"
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let m = a.alloc({"k": 1})
drop_arena(a)
print(m.len())
`},
		{"set", `
import "arena"
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let st = a.alloc(set([1, 2]))
drop_arena(a)
print(st.len())
`},
		{"raw_buf", `
import "arena"
import "raw"
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let rb = a.alloc(raw.alloc(8))
drop_arena(a)
print(rb.len())
`},
		{"typed_array", `
import "arena"
import "array"
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let arr = a.alloc(array.i64([1, 2]))
drop_arena(a)
print(arr[0])
`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, code := runAuditNative(t, tc.src)
			if code == 0 || !strings.Contains(stderr, "use after arena free") {
				t.Fatalf("native(%s): expected non-zero exit & 'use after arena free', got code=%d out=%q stderr=%q", tc.name, code, out, stderr)
			}
		})
	}

	t.Run("copy_detaches_arena", func(t *testing.T) {
		out, stderr, code := runAuditNative(t, `
import "arena"
struct P { x: int }
fn drop_arena(a: arena) { a.free() }
let a = arena.new()
let p = a.alloc(P(x: 42))
let live = copy(p)
drop_arena(a)
print(live.x)
`)
		if code != 0 || out != "42\n" {
			t.Fatalf("copy_detaches_arena: code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

// #7: VM par for runs cleanly in parallel under -race and propagates worker errors.
func TestSafetyAuditVMParForAndErrors(t *testing.T) {
	t.Run("parallel_array_compute", func(t *testing.T) {
		out, err := runVMSrc(`
import "array"
let n = 20000
let mut out = array.i64([])
for _ in 0..n { out.push(0) }
par for i in 0..n {
    out[i] = (i * i) % 97
}
print(out.sum())
`, ".")
		if err != nil {
			t.Fatalf("VM par for failed: %v", err)
		}
		var want int64
		for i := 0; i < 20000; i++ {
			want += int64((i * i) % 97)
		}
		wantOut := strconv.FormatInt(want, 10) + "\n"
		if out != wantOut {
			t.Fatalf("VM par for output = %q, want %q", out, wantOut)
		}
	})

	t.Run("worker_error_uncaught", func(t *testing.T) {
		_, err := runVMSrc(`
let mut xs = [0, 0]
par for i in 0..2000 {
    if i == 500 { throw "worker boom" }
}
`, ".")
		if err == nil || !strings.Contains(err.Error(), "worker boom") {
			t.Fatalf("expected uncaught worker error containing 'worker boom', got %v", err)
		}
	})

	t.Run("worker_error_catchable", func(t *testing.T) {
		out, err := runVMSrc(`
try {
    par for i in 0..2000 {
        if i == 500 { throw "worker boom" }
    }
    print("missed")
} catch e {
    print("caught:", e)
}
`, ".")
		if err != nil {
			t.Fatalf("expected VM par for catch to succeed, got %v (out=%q)", err, out)
		}
		if out != "caught: worker boom\n" {
			t.Fatalf("got %q, want %q", out, "caught: worker boom\n")
		}
	})
}

// #8: x86 uses -march=native while ARM/ARM64 use -mcpu=native.
func TestSafetyAuditOptNativeArchFlag(t *testing.T) {
	cases := []struct {
		arch string
		want string
	}{
		{"arm64", "-mcpu=native"},
		{"arm", "-mcpu=native"},
		{"amd64", "-march=native"},
		{"386", "-march=native"},
	}
	for _, tc := range cases {
		if got := optNativeArchFlag(tc.arch); got != tc.want {
			t.Errorf("optNativeArchFlag(%q) = %q, want %q", tc.arch, got, tc.want)
		}
	}
}
