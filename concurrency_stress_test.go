// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Deterministic concurrency stress: ROADMAP P0 ("Continuous correctness
// testing", concurrency stress slice).
//
// genConcurrencyStress turns a fixed seed into one bounded Vanta program
// exercising, in order:
//
//   - fan-in: P producers -> one chan<int> (capacity C1), main receives
//     exactly P*K values, prints sum and sum-of-squares;
//   - channel close semantics on that channel (receive / send / re-close
//     after close, all caught; messages per TestFiberPrograms CloseAndRange);
//   - fan-out with close: 1 producer -> chan<int> (capacity C2) -> W racing
//     consumers ranging until close, partial sums summed in main;
//   - spawn + join: M fibers joined in spawn order, plus await + done;
//   - unbuffered (capacity 0) rendezvous in both directions;
//   - par for with checker-sanctioned slot writes (out[i] = f(i) into a
//     pre-sized list; no other shared mutation — see safety_audit_test.go).
//
// Capacities C1/C2 cycle through {0, 1, 8} by seed index so every capacity
// is covered deterministically. All sizes come from a math/rand source seeded
// per program (fixed seed list below): the same seeds generate the same
// programs on every machine and every run (no flake), and sizes stay small
// (<= 4 producers x 40 msgs, <= 3 consumers, <= 8 join fibers, par-for
// n <= 256) so the whole suite — 8 seeds x (interp + VM + native build +
// opt build) by default — finishes in well under ~3 minutes.
//
// Determinism discipline: a program never prints from inside a fiber and
// never prints values whose order depends on scheduling. Every printed
// number is an aggregate (sum, sum of squares, joined-in-order results,
// slot-indexed par-for results) that is identical under any interleaving.
// Termination is structural: every bounded send has a matching bounded
// receive, producers close their channels after a bounded loop, and
// consumers only range over channels that get closed. No program here can
// block forever unless a backend scheduler is broken — which is the point:
// a hang surfaces as a timeout failure (15 s in-process, 20 s for --opt
// subprocess runs, 30 s for native) instead of a hung suite.
//
// Backend coverage follows docs/capability-matrix.md: fibers + channels and
// par-for are supported on all four backends (interp, VM, native, opt), so
// no feature-based skips are expected. The only skips are toolchain skips
// (no `go` for native, no clang/cc for opt), reported via the existing
// fuzzRunNative/fuzzRunOpt runners. Freestanding is out of scope: it
// rejects fibers/channels by design (capability matrix).
//
// Runner reuse: outcomes are captured with the fuzz_diff_test.go harness
// (fuzzRunInterp/fuzzRunVM under fuzzWithTimeout; fuzzRunNative;
// fuzzRunOpt; fuzzDescribe). Byte-identical stdout against the interpreter
// oracle is required on every backend; for the in-process VM the error
// category must also match (all generated programs are expected to succeed
// — any non-ok category is a failure, not a divergence to shrug at).
//
// How to run:
//
//	go test -run TestConcurrencyStress -count=1 -v .
//	go test -race -run TestConcurrencyStress -count=1 -v .
//	VANTA_STRESS_N=16 go test -run TestConcurrencyStress -count=1 .
//	VANTA_STRESS_SEED=910000 go test -run TestConcurrencyStress -count=1 -v .
//
// Environment knobs:
//
//	VANTA_STRESS_N       number of seeds (default 8; 3 under -short)
//	VANTA_STRESS_SEED    run only this seed (reproducing a failure)

// ---------------------------------------------------------------------------
// Generator
// ---------------------------------------------------------------------------

type stressGen struct {
	r  *rand.Rand
	sb strings.Builder
	n  int
}

func (g *stressGen) fresh(p string) string {
	g.n++
	return fmt.Sprintf("%s%d", p, g.n)
}

func (g *stressGen) line(format string, args ...interface{}) {
	fmt.Fprintf(&g.sb, format, args...)
	g.sb.WriteByte('\n')
}

// genConcurrencyStress builds the stress program for seed. idx is the
// position of the seed in the run list and only selects channel capacities
// (idx%3, (idx+1)%3 over {0,1,8}); everything else derives from seed, so
// VANTA_STRESS_SEED reproduces a program byte-for-byte regardless of N.
func genConcurrencyStress(seed int64) string {
	g := &stressGen{r: rand.New(rand.NewSource(seed))}
	caps := []int{0, 1, 8}
	// idx from seed offset below keeps capacity choice seed-derived too:
	idx := int((seed - 910000) / 7919)
	if idx < 0 {
		idx = int(seed % 3)
	}
	capA := caps[idx%3]
	capB := caps[(idx+1)%3]

	prods := 2 + g.r.Intn(3)     // 2..4 fan-in producers
	perProd := 10 + g.r.Intn(31) // 10..40 messages each
	stepA := 1 + g.r.Intn(20)
	consumers := 2 + g.r.Intn(2) // 2..3 fan-out consumers
	jobs := 20 + g.r.Intn(41)    // 20..60 jobs
	mulB := 1 + g.r.Intn(9)
	joinFibers := 4 + g.r.Intn(5) // 4..8 spawn+join fibers
	offC := g.r.Intn(50)
	modC := 90 + g.r.Intn(20)
	parN := 64 + g.r.Intn(193) // 64..256 par-for iterations
	multE := 1 + g.r.Intn(7)
	addE := g.r.Intn(20)
	modE := 50 + g.r.Intn(50)
	rvA := 1 + g.r.Intn(90)
	rvB := 1 + g.r.Intn(90)

	g.line("print(\"stress seed %d\")", seed)

	// --- fan-in over chan<int>(capA), then close semantics ---
	wk := g.fresh("wk")
	g.line("fn %s(c: chan<int>, id: int, k: int, step: int) {", wk)
	g.line("    for i in 0..k { c <- id * 1000 + i * step }")
	g.line("}")
	chA := g.fresh("CH")
	g.line("let %s = chan<int>(%d)", chA, capA)
	for p := 0; p < prods; p++ {
		g.line("spawn { %s(%s, %d, %d, %d) }", wk, chA, p, perProd, stepA)
	}
	totA, sqA := g.fresh("tot"), g.fresh("sq")
	g.line("let mut %s = 0", totA)
	g.line("let mut %s = 0", sqA)
	g.line("for _ in 0..%d { let v = <- %s %s += v %s += v * v }", prods*perProd, chA, totA, sqA)
	g.line("print(\"fanin\", %s, %s)", totA, sqA)
	g.line("%s.close()", chA)
	g.line("try { let x = <- %s } catch e { print(\"closed-recv:\", e) }", chA)
	g.line("try { %s <- 1 } catch e { print(\"closed-send:\", e) }", chA)
	g.line("try { %s.close() } catch e { print(\"closed-close:\", e) }", chA)

	// --- fan-out: producer closes jobsB; racing consumers drain by range ---
	prod, cons := g.fresh("prod"), g.fresh("cons")
	g.line("fn %s(out: chan<int>, n: int, mul: int) {", prod)
	g.line("    for i in 0..n { out <- i * mul + 7 }")
	g.line("    out.close()")
	g.line("}")
	g.line("fn %s(inp: chan<int>, out: chan<int>) {", cons)
	g.line("    let mut s = 0")
	g.line("    for v in inp { s += v }")
	g.line("    out <- s")
	g.line("}")
	jobsB, resB := g.fresh("CH"), g.fresh("CH")
	g.line("let %s = chan<int>(%d)", jobsB, capB)
	g.line("let %s = chan<int>(%d)", resB, consumers) // cap >= W: consumers never block reporting
	g.line("spawn { %s(%s, %d, %d) }", prod, jobsB, jobs, mulB)
	for w := 0; w < consumers; w++ {
		g.line("spawn { %s(%s, %s) }", cons, jobsB, resB)
	}
	totB := g.fresh("tot")
	g.line("let mut %s = 0", totB)
	g.line("for _ in 0..%d { %s += <- %s }", consumers, totB, resB)
	g.line("print(\"fanout\", %s)", totB)

	// --- spawn + join in spawn order, await + done ---
	fsC := g.fresh("fs")
	g.line("let mut %s: list<fiber<int>> = []", fsC)
	g.line("for i in 0..%d { %s.push(spawn { return (i * i + %d) %% %d }) }", joinFibers, fsC, offC, modC)
	totC := g.fresh("tot")
	g.line("let mut %s = 0", totC)
	g.line("for f in %s { %s += f.join() }", fsC, totC)
	g.line("print(\"join\", %s)", totC)
	fC := g.fresh("F")
	g.line("let %s = spawn { return %d }", fC, rvA)
	g.line("print(\"await\", %s.await(), %s.done())", fC, fC)

	// --- unbuffered rendezvous both directions ---
	ping, pong, fD := g.fresh("ping"), g.fresh("pong"), g.fresh("F")
	g.line("let %s = chan<int>(0)", ping)
	g.line("let %s = chan<int>(0)", pong)
	g.line("let %s = spawn { let v = <- %s %s <- v + 1 return v + 2 }", fD, ping, pong)
	g.line("%s <- %d", ping, rvB)
	g.line("print(\"rendezvous\", <- %s, %s.join())", pong, fD)

	// --- par for, slot writes only ---
	outE := g.fresh("out")
	g.line("let mut %s: list<int> = []", outE)
	g.line("for i in 0..%d { %s.push(0) }", parN, outE)
	g.line("par for i in 0..%d { %s[i] = (i * %d + %d) %% %d }", parN, outE, multE, addE, modE)
	totE := g.fresh("tot")
	g.line("let mut %s = 0", totE)
	g.line("for v in %s { %s += v }", outE, totE)
	g.line("print(\"parfor\", %s)", totE)

	g.line("print(\"end\")")
	return g.sb.String()
}

// ---------------------------------------------------------------------------
// Test
// ---------------------------------------------------------------------------

func stressSeeds(t *testing.T) []int64 {
	t.Helper()
	if s := os.Getenv("VANTA_STRESS_SEED"); s != "" {
		seed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("VANTA_STRESS_SEED=%q: not an integer", s)
		}
		return []int64{seed}
	}
	n := 8
	if testing.Short() {
		n = 3
	}
	if s := os.Getenv("VANTA_STRESS_N"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 0 {
			t.Fatalf("VANTA_STRESS_N=%q: not a non-negative integer", s)
		}
		n = v
	}
	seeds := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		seeds = append(seeds, int64(910000+i*7919))
	}
	return seeds
}

func stressRunInProc(src string, vm bool) fuzzOutcome {
	return fuzzWithTimeout(15*time.Second, func() fuzzOutcome {
		if vm {
			return fuzzRunVM(src)
		}
		return fuzzRunInterp(src)
	})
}

// stressExpect requires o to be a successful run with stdout byte-identical
// to the interpreter oracle want.
func stressExpect(t *testing.T, backend string, o fuzzOutcome, want, src string) {
	t.Helper()
	if o.cat == "panic" {
		t.Fatalf("%s: backend panic: %s\nprogram:\n%s", backend, o.msg, src)
	}
	if o.cat != "ok" {
		t.Fatalf("%s: expected ok, got cat=%s msg=%q\nprogram:\n%s", backend, o.cat, o.msg, src)
	}
	if o.stdout != want {
		t.Fatalf("%s: stdout mismatch:\ngot:\n%q\nwant:\n%q\nprogram:\n%s", backend, o.stdout, want, src)
	}
}

// TestConcurrencyStress: every generated seed must check cleanly and produce
// byte-identical stdout on the interpreter, VM, native and --opt backends.
func TestConcurrencyStress(t *testing.T) {
	seeds := stressSeeds(t)
	for _, seed := range seeds {
		src := genConcurrencyStress(seed)
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			if errs := checkSrc(src); len(errs) > 0 {
				t.Fatalf("generated program does not check: %v\nprogram:\n%s", errs, src)
			}
			interp := stressRunInProc(src, false)
			stressExpect(t, "interp", interp, interp.stdout, src)
			want := interp.stdout

			vm := stressRunInProc(src, true)
			stressExpect(t, "vm", vm, want, src)

			t.Run("native", func(t *testing.T) {
				nat := fuzzRunNative(src)
				if nat.cat == "skip" {
					t.Skipf("native backend unavailable: %s", nat.msg)
				}
				stressExpect(t, "native", nat, want, src)
			})
			t.Run("opt", func(t *testing.T) {
				opt := fuzzRunOpt(src)
				if opt.cat == "skip" {
					t.Skipf("opt backend unavailable: %s", opt.msg)
				}
				stressExpect(t, "opt", opt, want, src)
			})
		})
	}
}
