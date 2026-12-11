// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Sanitizer builds of the --opt backend (Roadmap Milestone B): compile
// representative programs (fibers stress, arena/raw churn, collections and
// string building) with clang sanitizers and fail on any report. The
// sanitizer arguments live in opt_fiber.go (optTSanArgs / optASanArgs /
// optUBSanArgs); compileOptArtifact selects them from the environment and
// reuses them on its retry path, so a sanitizer test can never silently
// degrade to a non-sanitized binary.
//
// How to run (each suite is env-gated and skips otherwise):
//
//	VANTA_OPT_ASAN=1  go test -run TestOptSanitizerASan  -count=1 -v .
//	VANTA_OPT_UBSAN=1 go test -run TestOptSanitizerUBSan -count=1 -v .
//	VANTA_OPT_TSAN=1  go test -run TestOptSanitizerTSan  -count=1 -v .
//	VANTA_OPT_TSAN=1  go test -run TestFiberOptTSan      -count=1 -v .  # fiber corpus
//
// Each test first computes the expected stdout on the interpreter, then
// requires the sanitized --opt binary to produce byte-identical stdout with
// no sanitizer report on stderr and exit code 0. ASan/UBSan are mutually
// exclusive with TSan (optSanitizerArgs gives TSan priority).

type sanCase struct {
	name string
	src  string
}

var sanCases = []sanCase{
	{
		name: "fibers-stress",
		src: `
fn worker(c: chan<int>, base: int, cnt: int) {
    let mut s = 0
    for i in base..base + cnt { s += i }
    c <- s
}
let ch = chan<int>(8)
spawn { worker(ch, 0, 200) }
spawn { worker(ch, 200, 200) }
spawn { worker(ch, 400, 200) }
spawn { worker(ch, 600, 200) }
let ping = chan<int>(0)
let pong = chan<int>(0)
let done = chan<string>(2)
fn player(name: string, inbox: chan<int>, outbox: chan<int>, donec: chan<string>) {
    for ball in inbox {
        if ball >= 10 {
            donec <- name + " wins at " + str(ball)
            outbox.close()
            return
        }
        outbox <- ball + 1
    }
    donec <- name + " saw close"
}
spawn { player("ping", ping, pong, done) }
spawn { player("pong", pong, ping, done) }
ping <- 0
print(<-done)
print(<-done)
let mut total = 0
for _ in 0..4 { total += <-ch }
print(total)
`,
	},
	{
		name: "arena-raw",
		src: `
import "arena"
import "raw"
struct P { x: int, y: int }
let a = arena.new()
let mut sum = 0
for i in 0..10 {
    let p = a.alloc(P(x: i, y: i * 2))
    sum += p.x + p.y
}
print(sum)
let mut bytes = a.alloc(raw.alloc(64))
for i in 0..16 { bytes.put_u32(i * 4, i * 7) }
let mut picked = 0
for i in 0..16 { picked += bytes.u32_at(i * 4) }
print(picked, bytes[4])
a.free()
print("done")
`,
	},
	{
		name: "collections-churn",
		src: `
let mut xs = [5, 3, 9, 1]
for i in 0..50 {
    xs.push(i % 7)
    if xs.len() > 12 { xs.pop() }
}
print(xs.len(), xs.sum(), xs.sorted())
let mut m = {"a": 1}
for i in 0..20 { m["k${i}"] = i }
let mut total = 0
for (k, v) in m.entries() { total += v }
print(m.len(), total, m.get("k7"), m.has("k19"))
let mut s = set(1, 2, 3)
for i in 0..10 { s.add(i % 4) }
print(s.len(), s.to_list(), s.union(set(99)).len())
`,
	},
	{
		name: "string-building",
		src: `
let mut b = ""
for i in 0..30 { b += "x${i % 5}, " }
print(b.len(), b.contains("x3"))
let parts = b.split(", ")
print(parts.len(), parts[0], "-".join(parts))
print(b.upper().len(), "  pad  ".trim())
`,
	},
	{
		name: "drop-churn",
		src: `
struct Res { name: string }
impl Res { fn drop(self) { print("drop ${self.name}") } }
fn make(n: int) -> Res {
    let r = Res(name: "r${n}")
    return r
}
for i in 0..5 {
    let v = make(i)
    print("use ${v.name}")
}
print("end")
`,
	},
}

// sanRunProg compiles src through the sanitizer selected by setEnv and runs
// it, returning stdout, stderr and exit code. A compile failure under a
// sanitizer the platform cannot build at all skips the test.
func sanRunProg(t *testing.T, setEnv string, src string) (string, string, int) {
	t.Helper()
	t.Setenv(setEnv, "1")
	dir := t.TempDir()
	bin := filepath.Join(dir, "san_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "-fsanitize") || strings.Contains(msg, "Sanitizer") || strings.Contains(msg, "unsupported") ||
			strings.Contains(msg, "library not found") || strings.Contains(msg, "cannot find -l") {
			t.Skipf("sanitizer build unavailable on this platform: %v", err)
		}
		t.Fatalf("sanitized --opt compile: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	switch setEnv {
	case "VANTA_OPT_ASAN":
		cmd.Env = append(os.Environ(), "ASAN_OPTIONS=halt_on_error=1:detect_leaks=0:exitcode=66")
	case "VANTA_OPT_UBSAN":
		cmd.Env = append(os.Environ(), "UBSAN_OPTIONS=halt_on_error=1:print_stacktrace=1:exitcode=66")
	case "VANTA_OPT_TSAN":
		cmd.Env = append(os.Environ(), "TSAN_OPTIONS=halt_on_error=1:exitcode=66")
	}
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	if ctx.Err() != nil {
		t.Fatalf("sanitized binary timed out\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String(), code
}

func sanAssertClean(t *testing.T, setEnv, name, gotOut, gotErr string, code int, wantOut string) {
	t.Helper()
	for _, marker := range []string{"Sanitizer", "runtime error:", "AddressSanitizer", "UndefinedBehaviorSanitizer", "ThreadSanitizer", "SEGV on unknown"} {
		if strings.Contains(gotErr, marker) {
			t.Fatalf("%s under %s: sanitizer report (exit %d):\n%s\nstdout:\n%s", name, setEnv, code, gotErr, gotOut)
		}
	}
	if code != 0 {
		t.Fatalf("%s under %s: binary exited %d\nstderr:\n%s\nstdout:\n%s", name, setEnv, code, gotErr, gotOut)
	}
	if gotOut != wantOut {
		t.Fatalf("%s under %s: stdout differs from interpreter:\ngot:  %q\nwant: %q", name, setEnv, gotOut, wantOut)
	}
}

func sanRunSuite(t *testing.T, setEnv string) {
	if os.Getenv(setEnv) == "" {
		t.Skipf("set %s=1 to run the sanitizer suite", setEnv)
	}
	for _, tc := range sanCases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := runInterpSrc(tc.src, "")
			if err != nil {
				t.Fatalf("interpreter (oracle) error: %v", err)
			}
			gotOut, gotErr, code := sanRunProg(t, setEnv, tc.src)
			sanAssertClean(t, setEnv, tc.name, gotOut, gotErr, code, want)
		})
	}
}

// TestOptSanitizerASan: --opt binary under AddressSanitizer + UBSan
// (VANTA_OPT_ASAN=1; see optASanArgs).
func TestOptSanitizerASan(t *testing.T) { sanRunSuite(t, "VANTA_OPT_ASAN") }

// TestOptSanitizerUBSan: --opt binary under UBSan alone (VANTA_OPT_UBSAN=1;
// see optUBSanArgs).
func TestOptSanitizerUBSan(t *testing.T) { sanRunSuite(t, "VANTA_OPT_UBSAN") }

// TestOptSanitizerTSan: --opt binary under ThreadSanitizer (VANTA_OPT_TSAN=1;
// see optTSanArgs). Complements TestFiberOptTSan (opt_fiber_test.go), which
// runs the fiber corpus; this suite adds the non-fiber stress programs.
func TestOptSanitizerTSan(t *testing.T) { sanRunSuite(t, "VANTA_OPT_TSAN") }
