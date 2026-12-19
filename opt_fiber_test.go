package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Differential tests for spawn, fibers and typed channels. Every program
// runs on the tree-walker, the VM, the Go transpiler (--native) and the C
// backend (--opt) and must print the same thing. The --opt leg is skipped
// cleanly when no C compiler is installed, and --native when go is missing.

type fiberCase struct {
	name, src, want string
}

// fiberHaveCC reports whether a C compiler for the --opt backend exists.
func fiberHaveCC() bool {
	if _, err := exec.LookPath("clang"); err == nil {
		return true
	}
	_, err := exec.LookPath("cc")
	return err == nil
}

type fiberRun struct {
	stdout, stderr string
	code           int
}

// fiberExec runs a binary with an empty stdin and a timeout, so a scheduler
// bug shows up as a test failure instead of a hung suite.
func fiberExec(t *testing.T, env []string, bin string, args ...string) fiberRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdin = strings.NewReader("")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// GOTRACEBACK=system: if the program hangs, the SIGQUIT below makes a
	// Go binary dump every goroutine, runtime ones included, so a CI-only
	// hang is diagnosable from the log alone.
	cmd.Env = append(append(os.Environ(), "GOTRACEBACK=system"), env...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("running %s: %v", bin, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(120 * time.Second):
		cmd.Process.Signal(syscall.SIGQUIT)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		t.Fatalf("%s timed out (hang?); sent SIGQUIT\nstdout: %s\nstderr: %s", bin, stdout.String(), stderr.String())
	}
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running %s: %v", bin, err)
		}
		code = ee.ExitCode()
	}
	return fiberRun{stdout.String(), stderr.String(), code}
}

func fiberWriteSrc(t *testing.T, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prog.vt")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

var (
	fiberVantaOnce sync.Once
	fiberVantaBin  string
	fiberVantaErr  error
)

// fiberVanta builds the vanta command once, without the race detector. The
// tree-walker and VM legs of the big programs and of the deadlock programs
// run in it: a deadlock kills the whole Go process, and the race detector
// cannot hold the 10k+ live goroutines the big programs create.
func fiberVanta(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	fiberVantaOnce.Do(func() {
		dir, err := os.MkdirTemp("", "vanta-fiber-test")
		if err != nil {
			fiberVantaErr = err
			return
		}
		fiberVantaBin = filepath.Join(dir, "vanta")
		// CGO_ENABLED=0 like the release build: a cgo-linked binary on Linux
		// keeps an extra M that Go's deadlock detector counts as running,
		// so the interpreter's "all goroutines are asleep" never fired.
		cmd := exec.Command(goBin, "build", "-o", fiberVantaBin, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			fiberVantaErr = err
			fiberVantaBin = string(out)
		}
	})
	if fiberVantaErr != nil {
		t.Fatalf("building vanta: %v\n%s", fiberVantaErr, fiberVantaBin)
	}
	return fiberVantaBin
}

// fiberNative transpiles to Go, builds and runs the program.
func fiberNative(t *testing.T, src string) fiberRun {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if errs := CheckProgram(prog, "test.vt"); len(errs) > 0 {
		t.Fatalf("checker: %v", errs)
	}
	goSrc, err := TranspileProgram(prog, "test.vt")
	if err != nil {
		t.Fatalf("transpile: %v", err)
	}
	dir := t.TempDir()
	mainGo := filepath.Join(dir, "main.go")
	if err := os.WriteFile(mainGo, []byte(goSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "prog")
	// Same environment as `vanta build --native` (CGO_ENABLED=0 here).
	build := exec.Command(goBin, "build", "-o", bin, mainGo)
	build.Env = nativeBuildEnv(nil)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return fiberExec(t, nil, bin)
}

// fiberOpt compiles the program with the C backend and runs it; env is
// added to both the compile (VANTA_OPT_TSAN) and the run.
func fiberOpt(t *testing.T, src string, env ...string) fiberRun {
	t.Helper()
	if !fiberHaveCC() {
		t.Skip("no C compiler in PATH: --opt leg skipped")
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	bin := filepath.Join(t.TempDir(), "opt_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("--opt compile: %v", err)
	}
	return fiberExec(t, nil, bin)
}

func fiberExpect(t *testing.T, backend string, r fiberRun, want string) {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("%s exited %d\nstdout: %s\nstderr: %s", backend, r.code, r.stdout, r.stderr)
	}
	if r.stdout != want {
		t.Fatalf("%s mismatch:\ngot:\n%s\nwant:\n%s", backend, r.stdout, want)
	}
}

func TestFiberPrograms(t *testing.T) {
	for _, tc := range fiberCases {
		t.Run(tc.name, func(t *testing.T) {
			if errs := checkSrc(tc.src); len(errs) > 0 {
				t.Fatalf("checker errors: %v", errs)
			}
			got, err := runInterpSrc(tc.src, "")
			if err != nil {
				t.Fatalf("interp error: %v\n%s", err, got)
			}
			fiberExpect(t, "interp", fiberRun{stdout: got}, tc.want)
			got, err = runVMSrc(tc.src, "")
			if err != nil {
				t.Fatalf("vm error: %v\n%s", err, got)
			}
			fiberExpect(t, "vm", fiberRun{stdout: got}, tc.want)
			t.Run("native", func(t *testing.T) { fiberExpect(t, "native", fiberNative(t, tc.src), tc.want) })
			t.Run("opt", func(t *testing.T) { fiberExpect(t, "opt", fiberOpt(t, tc.src), tc.want) })
		})
	}
}

// TestFiberBigPrograms: 10k-fiber fan-in/fan-out and the stress test. The
// tree-walker and VM legs run out of process (see fiberVanta).
func TestFiberBigPrograms(t *testing.T) {
	for _, tc := range fiberBigCases {
		t.Run(tc.name, func(t *testing.T) {
			if errs := checkSrc(tc.src); len(errs) > 0 {
				t.Fatalf("checker errors: %v", errs)
			}
			vanta := fiberVanta(t)
			path := fiberWriteSrc(t, tc.src)
			fiberExpect(t, "interp", fiberExec(t, nil, vanta, "run", "--interp", path), tc.want)
			fiberExpect(t, "vm", fiberExec(t, nil, vanta, "run", path), tc.want)
			t.Run("native", func(t *testing.T) { fiberExpect(t, "native", fiberNative(t, tc.src), tc.want) })
			t.Run("opt", func(t *testing.T) {
				fiberExpect(t, "opt", fiberOpt(t, tc.src), tc.want)
				// The scheduler must give the same answer with any number
				// of workers, including a single one.
				bin := filepath.Join(t.TempDir(), "opt_prog")
				if err := compileOptBinary(tc.src, "test.vt", bin); err != nil {
					t.Fatalf("--opt compile: %v", err)
				}
				for _, n := range []string{"1", "2", "3", "16"} {
					fiberExpect(t, "opt workers="+n, fiberExec(t, []string{"VANTA_FIBER_WORKERS=" + n}, bin), tc.want)
				}
			})
		})
	}
}

const fiberDeadlockMsg = "fatal error: all goroutines are asleep - deadlock!"

// fiberExpectDeadlock: same stdout, exit status 2 and the Go runtime's
// deadlock message as the first stderr line (the Go backends follow it with
// goroutine dumps, which are not compared).
func fiberExpectDeadlock(t *testing.T, backend string, r fiberRun, want string) {
	t.Helper()
	if r.stdout != want {
		t.Fatalf("%s stdout mismatch:\ngot:\n%s\nwant:\n%s", backend, r.stdout, want)
	}
	if r.code != 2 {
		t.Fatalf("%s exit code %d, want 2\nstderr: %s", backend, r.code, r.stderr)
	}
	first, _, _ := strings.Cut(r.stderr, "\n")
	if first != fiberDeadlockMsg {
		t.Fatalf("%s stderr starts %q, want %q", backend, first, fiberDeadlockMsg)
	}
}

func TestFiberDeadlock(t *testing.T) {
	for _, tc := range fiberDeadlockCases {
		t.Run(tc.name, func(t *testing.T) {
			if errs := checkSrc(tc.src); len(errs) > 0 {
				t.Fatalf("checker errors: %v", errs)
			}
			vanta := fiberVanta(t)
			path := fiberWriteSrc(t, tc.src)
			fiberExpectDeadlock(t, "interp", fiberExec(t, nil, vanta, "run", "--interp", path), tc.want)
			fiberExpectDeadlock(t, "vm", fiberExec(t, nil, vanta, "run", path), tc.want)
			t.Run("native", func(t *testing.T) { fiberExpectDeadlock(t, "native", fiberNative(t, tc.src), tc.want) })
			t.Run("opt", func(t *testing.T) {
				fiberExpectDeadlock(t, "opt", fiberOpt(t, tc.src), tc.want)
				bin := filepath.Join(t.TempDir(), "opt_prog")
				if err := compileOptBinary(tc.src, "test.vt", bin); err != nil {
					t.Fatalf("--opt compile: %v", err)
				}
				fiberExpectDeadlock(t, "opt workers=1", fiberExec(t, []string{"VANTA_FIBER_WORKERS=1"}, bin), tc.want)
			})
		})
	}
}

type fiberLockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *fiberLockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *fiberLockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestFiberConcurrentPrints: print from many fibers at once. Line order is
// up to the scheduler, but every line must come out whole.
func TestFiberConcurrentPrints(t *testing.T) {
	src := strings.Replace(fiberPrintsSrc, "chatter(k, 3000)", "chatter(k, 500)", 1)
	var want []string
	for k := 0; k < 8; k++ {
		for i := 0; i < 500; i++ {
			ks, is := strconv.Itoa(k), strconv.Itoa(i)
			want = append(want, "fiber "+ks+" line "+is+" ["+ks+", "+is+"] "+strconv.Itoa(k*1000000+i))
		}
	}
	sort.Strings(want)
	check := func(t *testing.T, backend, out string) {
		t.Helper()
		got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: printed lines differ (%d lines, want %d)", backend, len(got), len(want))
		}
	}
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// Fibers print concurrently: give the in-process backends a writer that
	// is safe for that, as os.Stdout is.
	var iout fiberLockedBuf
	if err := NewInterpreter(&iout, &iout, strings.NewReader(""), nil).Run(prog, ""); err != nil {
		t.Fatalf("interp: %v", err)
	}
	check(t, "interp", iout.String())
	prog, err = ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var vout fiberLockedBuf
	if _, err := RunVMProgram(prog, "test.vt", "", strings.NewReader(""), &vout, &vout, nil); err != nil {
		t.Fatalf("vm: %v", err)
	}
	check(t, "vm", vout.String())
	t.Run("native", func(t *testing.T) { check(t, "native", fiberNative(t, src).stdout) })
	t.Run("opt", func(t *testing.T) { check(t, "opt", fiberOpt(t, src).stdout) })
}

// TestFiberOptDeepRecursion: each fiber has its own call-depth budget and an
// 8 MB guarded stack; runaway recursion in a fiber is a catchable error at
// join, not a crash. (--opt only: the backends' recursion limits differ.)
func TestFiberOptDeepRecursion(t *testing.T) {
	fiberExpect(t, "opt", fiberOpt(t, fiberDeepSrc), fiberDeepWant)
}

// TestFiberExampleProgram runs examples/concurrent.vt on all four backends.
func TestFiberExampleProgram(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("examples", "concurrent.vt"))
	if err != nil {
		t.Skip("examples/concurrent.vt not present")
	}
	src := string(data)
	want, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatalf("interp: %v", err)
	}
	got, err := runVMSrc(src, "")
	if err != nil {
		t.Fatalf("vm: %v", err)
	}
	fiberExpect(t, "vm", fiberRun{stdout: got}, want)
	t.Run("native", func(t *testing.T) { fiberExpect(t, "native", fiberNative(t, src), want) })
	t.Run("opt", func(t *testing.T) { fiberExpect(t, "opt", fiberOpt(t, src), want) })
}

// fiberHaveTSan reports whether the C compiler can build and link a
// ThreadSanitizer program.
func fiberHaveTSan(t *testing.T) bool {
	cc := "clang"
	if _, err := exec.LookPath(cc); err != nil {
		return false
	}
	dir := t.TempDir()
	c := filepath.Join(dir, "t.c")
	if err := os.WriteFile(c, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		return false
	}
	return exec.Command(cc, "-fsanitize=thread", "-o", filepath.Join(dir, "t"), c).Run() == nil
}

// TestFiberOptTSan builds the concurrency programs with VANTA_OPT_TSAN=1
// (clang -fsanitize=thread, with the runtime telling TSan about every fiber
// switch) and fails on any report. Skipped with -short or without TSan.
func TestFiberOptTSan(t *testing.T) {
	if testing.Short() {
		t.Skip("TSan run skipped in -short mode")
	}
	if !fiberHaveCC() || !fiberHaveTSan(t) {
		t.Skip("clang with -fsanitize=thread not available")
	}
	run := func(t *testing.T, tc fiberCase, deadlock bool) {
		bin := filepath.Join(t.TempDir(), "opt_tsan")
		t.Setenv("VANTA_OPT_TSAN", "1")
		if err := compileOptBinary(tc.src, "test.vt", bin); err != nil {
			t.Fatalf("--opt TSan compile: %v", err)
		}
		r := fiberExec(t, []string{"TSAN_OPTIONS=halt_on_error=1 exitcode=66"}, bin)
		if strings.Contains(r.stderr, "ThreadSanitizer") {
			t.Fatalf("TSan report:\n%s", r.stderr)
		}
		if deadlock {
			fiberExpectDeadlock(t, "opt+tsan", r, tc.want)
		} else {
			fiberExpect(t, "opt+tsan", r, tc.want)
		}
	}
	for _, tc := range fiberCases {
		t.Run(tc.name, func(t *testing.T) { run(t, tc, false) })
	}
	for _, tc := range fiberBigCases {
		t.Run(tc.name, func(t *testing.T) { run(t, tc, false) })
	}
	t.Run("deadlock", func(t *testing.T) { run(t, fiberDeadlockCases[1], true) })
}

var fiberCases = []fiberCase{
	{name: "PingPong", src: `fn player(name: string, inbox: chan<int>, outbox: chan<int>, done: chan<string>) {
    for ball in inbox {
        if ball >= 10 {
            done <- name + " wins at " + str(ball)
            outbox.close()
            return
        }
        outbox <- ball + 1
    }
    done <- name + " saw close"
}

fn main() {
    let ping = chan<int>(0)
    let pong = chan<int>(0)
    let done = chan<string>(2)
    spawn { player("ping", ping, pong, done) }
    spawn { player("pong", pong, ping, done) }
    ping <- 0
    print(<-done)
    print(<-done)
}
main()
`,
		want: `ping wins at 10
pong saw close
`},
	{name: "BufferedVsUnbuffered", src: `fn main() {
    // buffered: sends complete without a receiver until the buffer is full
    let b = chan<int>(3)
    b <- 1
    b <- 2
    b <- 3
    print(<-b, <-b, <-b)
    // unbuffered: a send waits for its receiver (rendezvous)
    let u = chan<string>(0)
    let log = chan<string>(10)
    let f = spawn {
        log <- "sender: before"
        u <- "hello"
        log <- "sender: after"
        return 7
    }
    let got = <-u
    print(got)
    print(f.join())
    log.close()
    for line in log { print(line) }
    // capacity is checked
    try {
        let bad = chan<int>(-1)
    } catch e {
        print("caught:", e)
    }
}
main()
`,
		want: `1 2 3
hello
7
sender: before
sender: after
caught: chan capacity must be >= 0
`},
	{name: "CloseAndRange", src: `fn produce(out: chan<string>, n: int) {
    for i in 0..n { out <- "item" + str(i) }
    out.close()
}

fn main() {
    let c = chan<string>(2)
    spawn { produce(c, 5) }
    let mut seen = 0
    for s in c {
        print(s)
        seen += 1
    }
    print("seen", seen)
    try { let x = <-c } catch e { print("recv:", e) }
    try { c <- "x" } catch e { print("send:", e) }
    try { c.close() } catch e { print("close:", e) }
    // receivers blocked on a channel wake up when it closes
    let gate = chan<int>(0)
    let waiters = chan<string>(3)
    for k in 0..3 {
        spawn {
            let mut n = 0
            for v in gate { n += v }
            waiters <- "drained"
        }
    }
    gate.close()
    for k in 0..3 { print(<-waiters) }
}
main()
`,
		want: `item0
item1
item2
item3
item4
seen 5
recv: receive from closed channel
send: send on closed channel
close: close of closed channel
drained
drained
drained
`},
	{name: "ThrowInFiber", src: `fn risky(n: int) -> int {
    if n == 3 { throw "bad input " + str(n) }
    return n * 10
}

fn main() {
    let mut fs: list<fiber<int>> = []
    for i in 0..5 {
        fs.push(spawn { return risky(i) })
    }
    for f in fs {
        try {
            print(f.join())
        } catch e {
            print("caught:", e)
        }
    }
    // runtime errors inside a fiber are caught at join too
    let g = spawn {
        let xs = [1, 2]
        return xs[5]
    }
    try { print(g.join()) } catch e { print("caught:", e) }
    // a try inside the fiber stays inside the fiber
    let h = spawn {
        try { throw "inner" } catch e { return "handled " + str(e) }
        return "unreachable"
    }
    print(h.join())
    print(g.done(), h.done())
}
main()
`,
		want: `0
10
20
caught: bad input 3
40
caught: list index out of range (len 2)
handled inner
true true
`},
	{name: "ChannelOfDropStructs", src: `struct Res {
    name: string,
}

impl Res {
    fn drop(self) {
        print("drop", self.name)
    }
}

fn main() {
    let c = chan<Res>(2)
    let r1 = Res(name: "a")
    c <- r1
    c <- Res(name: "b")
    let f = spawn {
        let x = <-c
        print("got " + x.name)
        let y = <-c
        print("got " + y.name)
        return 1
    }
    print(f.join())
    let d = chan<Res>(0)
    spawn {
        d <- Res(name: "c")
    }
    let z = <-d
    print("main got " + z.name)
    print("end")
}
main()
`,
		want: `got a
got b
drop b
drop a
1
main got c
end
drop c
`},
	{name: "ParForInsideFiber", src: `fn main() {
    let n = 64
    let results = chan<int>(n)
    let mut out: list<int> = []
    for i in 0..n { out.push(0) }
    par for i in 0..n {
        out[i] = i * i
    }
    let mut fs: list<fiber<int>> = []
    for i in 0..8 {
        fs.push(spawn {
            let mut part: list<int> = []
            for j in 0..8 { part.push(0) }
            par for j in 0..8 {
                part[j] = (i * 8 + j) * 2
            }
            let mut s = 0
            for v in part { s += v }
            return s
        })
    }
    let mut total = 0
    for f in fs { total += f.join() }
    let mut s2 = 0
    for v in out { s2 += v }
    print(total, s2)
}
main()
`,
		want: `4032 85344
`},
	{name: "SpawnInsideParFor", src: `fn main() {
    let c = chan<int>(100)
    par for i in 0..10 {
        spawn { c <- i * 3 }
    }
    let mut s = 0
    for k in 0..10 { s += <-c }
    print(s)
}
main()
`,
		want: `135
`},
	{name: "DeferAndRecursionPerFiber", src: `fn depth(n: int) -> int {
    if n == 0 { return 0 }
    return 1 + depth(n - 1)
}

fn send(out: chan<string>, s: string) {
    out <- s
}

fn work(tag: string, out: chan<string>) {
    defer send(out, tag + " deferred")
    out <- tag + " body"
}

fn main() {
    let out = chan<string>(10)
    let f = spawn { work("f1", out) }
    f.join()
    print(<-out)
    print(<-out)
    // each fiber has its own recursion budget
    let mut fs: list<fiber<int>> = []
    for i in 0..4 {
        fs.push(spawn { return depth(3000) })
    }
    for g in fs { print(g.join()) }
    print(depth(3000))
}
main()
`,
		want: `f1 body
f1 deferred
3000
3000
3000
3000
3000
`},
	{name: "GeneratorsAndFibers", src: `fn counter(n: int) {
    for i in 0..n { yield i }
}

fn main() {
    let c = chan<int>(4)
    let f = spawn {
        let mut s = 0
        for v in counter(5) { s += v }
        c <- s
    }
    print(<-c)
    f.join()
    let mut s2 = 0
    for v in counter(4) {
        let g = spawn { return v * 10 }
        s2 += g.join()
    }
    print(s2)
}
main()
`,
		want: `10
60
`},
	{name: "FloatPipeline", src: `fn acc(inp: chan<float>, out: chan<float>) {
    let mut a = 0.5
    let mut b = 1.25
    for v in inp {
        a = a * 1.0001 + v
        b = b + a / 3.0
    }
    out <- a + b
}

fn main() {
    let mut ins: list<chan<float>> = []
    let out = chan<float>(8)
    for k in 0..8 {
        let c = chan<float>(0)
        ins.push(c)
        spawn { acc(c, out) }
    }
    for i in 0..2000 {
        for c in ins { c <- 0.001 * float(i) }
    }
    for c in ins { c.close() }
    let mut tot = 0.0
    for k in 0..8 { tot += <-out }
    print(tot)
}
main()
`,
		want: `3.760570323644608e+06
`},
	{name: "ChannelElementTypes", src: `enum Msg {
    Num(int),
    Text(string),
    Stop,
}

struct Job {
    id: int,
    tags: list<string>,
    weight: float,
}

fn handler(inbox: chan<Msg>, out: chan<string>) {
    for m in inbox {
        match m {
            Msg.Num(n) => out <- "num " + str(n * 2),
            Msg.Text(t) => out <- "text " + t,
            Msg.Stop => out <- "stop",
        }
    }
    out.close()
}

fn spawn_adder(base: int) -> fiber<int> {
    let f = fn(x: int) -> int => x + base
    return spawn {
        let inner = spawn { return f(1) }
        return inner.join() + f(2)
    }
}

fn main() {
    let inbox = chan<Msg>(4)
    let out = chan<string>(4)
    spawn { handler(inbox, out) }
    inbox <- Msg.Num(21)
    inbox <- Msg.Text("hi")
    inbox <- Msg.Stop
    inbox.close()
    for s in out { print(s) }

    let jobs = chan<Job>(2)
    let lists = chan<list<int>>(1)
    let maps = chan<map<string, int>>(1)
    let pairs = chan<(int, string)>(1)
    let opts = chan<int?>(2)
    let bools = chan<bool>(1)
    let f = spawn {
        let j = <-jobs
        print(j.id, j.tags, j.weight)
        let xs = <-lists
        print(xs.sum(), len(xs))
        let m = <-maps
        print(m["b"])
        let (a, b) = <-pairs
        print(a, b)
        let o1 = <-opts
        let o2 = <-opts
        print(o1 ?? -1, o2 ?? -1)
        print(<-bools)
        return j.id
    }
    jobs <- Job(id: 7, tags: ["x", "y"], weight: 2.5)
    lists <- [1, 2, 3, 4]
    maps <- {"a": 1, "b": 2}
    pairs <- (3, "three")
    opts <- 5
    opts <- none
    bools <- true
    print(f.join())

    // a channel of channels: reply-to pattern
    let requests = chan<chan<int>>(0)
    let server = spawn {
        for k in 0..3 {
            let reply = <-requests
            reply <- k * 100
        }
    }
    for k in 0..3 {
        let r = chan<int>(0)
        requests <- r
        print(<-r)
    }
    server.join()
    print(spawn_adder(10).join())
}
main()
`,
		want: `num 42
text hi
stop
7 ["x", "y"] 2.5
10 4
2
3 three
5 -1
true
7
0
100
200
23
`},
}

var fiberBigCases = []fiberCase{
	{name: "FanInFanOut10k", src: `fn square_all(jobs: chan<int>, results: chan<int>) {
    for j in jobs {
        results <- j * j
    }
}

fn main() {
    let n = 10000
    let jobs = chan<int>(64)
    let results = chan<int>(64)
    let mut workers: list<fiber> = []
    for w in 0..8 {
        workers.push(spawn { square_all(jobs, results) })
    }
    let feeder = spawn {
        for i in 0..n { jobs <- i }
        jobs.close()
    }
    // fan-out: 10k short-lived fibers each send one value
    let singles = chan<int>(0)
    for i in 0..n {
        spawn { singles <- i % 7 }
    }
    let mut total = 0
    for i in 0..n { total += <-results }
    let mut s7 = 0
    for i in 0..n { s7 += <-singles }
    feeder.join()
    for w in workers { w.join() }
    print(total)
    print(s7)
}
main()
`,
		want: `333283335000
29994
`},
	{name: "Stress", src: `fn relay(inp: chan<int>, out: chan<int>) {
    for v in inp { out <- v + 1 }
    out.close()
}

fn producer(id: int, n: int, out: chan<int>) {
    for i in 0..n { out <- id * 1000 + i }
}

fn main() {
    // a 500-stage pipeline of unbuffered channels, 200 tokens through it
    let first = chan<int>(0)
    let mut cur = first
    for s in 0..500 {
        let next = chan<int>(0)
        let a = cur
        let b = next
        spawn { relay(a, b) }
        cur = next
    }
    let last = cur
    let feeder = spawn {
        for t in 0..200 { first <- t }
        first.close()
    }
    let mut psum = 0
    for v in last { psum += v }
    feeder.join()
    print("pipeline", psum)

    // 300 producers x 300 messages, 6 consumers on one buffered channel
    let work = chan<int>(16)
    let sums = chan<int>(6)
    let mut prods: list<fiber> = []
    for p in 0..300 {
        prods.push(spawn { producer(p, 300, work) })
    }
    for c in 0..6 {
        spawn {
            let mut s = 0
            for v in work { s += v % 1000 }
            sums <- s
        }
    }
    for p in prods { p.join() }
    work.close()
    let mut total = 0
    for c in 0..6 { total += <-sums }
    print("consumers", total)

    // 20000 fibers joined in spawn order
    let mut fs: list<fiber<int>> = []
    for i in 0..20000 {
        fs.push(spawn { return i % 13 })
    }
    let mut jsum = 0
    for f in fs { jsum += f.join() }
    print("joined", jsum)
}
main()
`,
		want: `pipeline 119900
consumers 13455000
joined 119979
`},
}

var fiberDeadlockCases = []fiberCase{
	{name: "MainBlocksAlone", src: `fn main() {
    let c = chan<int>(0)
    print("waiting")
    let v = <-c
    print(v)
}
main()
`,
		want: `waiting
`},
	{name: "CycleWithFiber", src: `fn main() {
    let a = chan<int>(0)
    let b = chan<int>(0)
    let f = spawn {
        let x = <-a
        b <- x
    }
    print("start")
    let y = <-b
    a <- y
    print("never")
}
main()
`,
		want: `start
`},
	{name: "LastFiberExits", src: `fn main() {
    let c = chan<int>(1)
    let f = spawn { c <- 1 }
    f.join()
    print(<-c)
    let g = spawn { return 2 }
    print(g.join())
    // the last fiber finishes while main still waits for a value nobody sends
    let h = spawn { print("helper done") }
    print(<-c)
}
main()
`,
		want: `1
2
helper done
`},
}

const fiberPrintsSrc = `fn chatter(k: int, n: int) {
    for i in 0..n {
        print("fiber", k, "line", i, [k, i], k * 1000000 + i)
    }
}

fn main() {
    let mut fs: list<fiber> = []
    for k in 0..8 {
        fs.push(spawn { chatter(k, 3000) })
    }
    for f in fs { f.join() }
}
main()
`

const fiberDeepSrc = `fn guarded(n: int) -> int {
    if n == 0 { return 0 }
    let mut r = 0
    try {
        r = 1 + guarded(n - 1)
    } catch e {
        throw e
    }
    return r
}

fn depth(n: int) -> int {
    if n == 0 { return 0 }
    return 1 + depth(n - 1)
}

fn main() {
    let mut fs: list<fiber<int>> = []
    for i in 0..6 {
        fs.push(spawn { return guarded(4000) })
    }
    for f in fs { print(f.join()) }
    let deep = spawn { return depth(1000000) }
    try { print(deep.join()) } catch e { print("caught:", e) }
    let deep2 = spawn { return guarded(1000000) }
    try { print(deep2.join()) } catch e { print("caught:", e) }
    print(depth(4000))
}
main()
`

const fiberDeepWant = `4000
4000
4000
4000
4000
4000
caught: stack overflow (call depth exceeded)
caught: stack overflow (call depth exceeded)
4000
`
