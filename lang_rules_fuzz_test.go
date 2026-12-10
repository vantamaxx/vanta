// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// ctlFuzzGen generates deterministic programs that nest match (as a
// statement and as a value), for/while loops, if, break, continue and return
// in random ways. Every loop terminates and the output depends only on the
// program, so all four backends must print the same thing.
type ctlFuzzGen struct {
	r     *rand.Rand
	sb    strings.Builder
	vars  int
	depth int
}

func (g *ctlFuzzGen) line(ind int, format string, args ...interface{}) {
	g.sb.WriteString(strings.Repeat("    ", ind))
	fmt.Fprintf(&g.sb, format, args...)
	g.sb.WriteString("\n")
}

func (g *ctlFuzzGen) fresh(p string) string {
	g.vars++
	return fmt.Sprintf("%s%d", p, g.vars)
}

// intExpr is a small int expression over the visible int variables.
func (g *ctlFuzzGen) intExpr(vars []string) string {
	if len(vars) == 0 || g.r.Intn(3) == 0 {
		return fmt.Sprint(g.r.Intn(5))
	}
	v := vars[g.r.Intn(len(vars))]
	switch g.r.Intn(3) {
	case 0:
		return v
	case 1:
		return fmt.Sprintf("%s + %d", v, g.r.Intn(4))
	}
	return fmt.Sprintf("%s %% 3", v)
}

func (g *ctlFuzzGen) stmts(ind int, vars []string, inLoop bool, n int) {
	for i := 0; i < n; i++ {
		g.stmt(ind, vars, inLoop)
	}
}

func (g *ctlFuzzGen) stmt(ind int, vars []string, inLoop bool) {
	choice := g.r.Intn(10)
	if g.depth >= 4 {
		choice = g.r.Intn(3) // leaves only
	}
	g.depth++
	defer func() { g.depth-- }()
	switch choice {
	case 0, 1:
		g.line(ind, "acc = (acc * 3 + %s) %% 10007", g.intExpr(vars))
	case 2:
		switch {
		case inLoop && g.r.Intn(2) == 0:
			g.line(ind, "if acc %% %d == %d { break }", 2+g.r.Intn(3), g.r.Intn(2))
		case inLoop:
			g.line(ind, "if acc %% %d == %d { continue }", 2+g.r.Intn(3), g.r.Intn(2))
		case g.r.Intn(3) == 0:
			g.line(ind, "if acc > %d { return acc + %d }", 5+g.r.Intn(40), g.r.Intn(9))
		default:
			g.line(ind, "acc += 1")
		}
	case 3:
		v := g.fresh("v")
		g.line(ind, "for %s in [%d, %d, %d] {", v, g.r.Intn(4), g.r.Intn(4), g.r.Intn(4))
		g.stmts(ind+1, append(vars, v), true, 1+g.r.Intn(3))
		g.line(ind, "}")
	case 4:
		v := g.fresh("i")
		g.line(ind, "for %s in 0..%d {", v, 1+g.r.Intn(3))
		g.stmts(ind+1, append(vars, v), true, 1+g.r.Intn(3))
		g.line(ind, "}")
	case 5:
		w := g.fresh("w")
		g.line(ind, "let mut %s = 0", w)
		g.line(ind, "while %s < %d {", w, 1+g.r.Intn(3))
		g.line(ind+1, "%s += 1", w)
		g.stmts(ind+1, append(vars, w), true, 1+g.r.Intn(3))
		g.line(ind, "}")
	case 6, 7:
		// match as a statement, arms are blocks
		g.line(ind, "match %s {", g.intExpr(vars))
		for k := 0; k < 1+g.r.Intn(2); k++ {
			g.line(ind+1, "%d => {", k)
			g.stmts(ind+2, vars, inLoop, 1+g.r.Intn(2))
			g.line(ind+1, "},")
		}
		if g.r.Intn(2) == 0 {
			g.line(ind+1, "_ => {")
			g.stmts(ind+2, vars, inLoop, 1+g.r.Intn(2))
		} else {
			// a binding arm, with a local declared before the nested statements
			b, l := g.fresh("b"), g.fresh("l")
			g.line(ind+1, "%s => {", b)
			g.line(ind+2, "let %s = [%s, %d]", l, b, g.r.Intn(3))
			g.line(ind+2, "for e in %s { acc = (acc + e) %% 10007 }", l)
			g.stmts(ind+2, append(vars, b), inLoop, 1+g.r.Intn(2))
		}
		g.line(ind+1, "},")
		g.line(ind, "}")
	case 8:
		// match as a value
		t := g.fresh("m")
		g.line(ind, "let %s = match %s {", t, g.intExpr(vars))
		g.line(ind+1, "0 => {")
		g.stmts(ind+2, vars, inLoop, 1+g.r.Intn(2))
		g.line(ind+2, "acc + 1")
		g.line(ind+1, "},")
		g.line(ind+1, "_ => %s,", g.intExpr(vars))
		g.line(ind, "}")
		g.line(ind, "acc = (acc + %s) %% 10007", t)
	case 9:
		g.line(ind, "if %s > 1 {", g.intExpr(vars))
		g.stmts(ind+1, vars, inLoop, 1+g.r.Intn(2))
		g.line(ind, "} else {")
		g.stmts(ind+1, vars, inLoop, 1)
		g.line(ind, "}")
	}
}

// genCtlFuzzProgram returns a program with nfn generated functions, each
// called with a few arguments.
func genCtlFuzzProgram(seed int64, nfn int) string {
	g := &ctlFuzzGen{r: rand.New(rand.NewSource(seed))}
	for f := 0; f < nfn; f++ {
		g.line(0, "fn f%d(n: int) -> int {", f)
		g.line(1, "let mut acc = n")
		g.stmts(1, []string{"n"}, false, 2+g.r.Intn(3))
		g.line(1, "return acc")
		g.line(0, "}")
	}
	for f := 0; f < nfn; f++ {
		g.line(0, "print(f%d(0), f%d(1), f%d(2))", f, f, f)
	}
	// the same shapes at top level, inside a loop
	g.line(0, "let mut acc = 0")
	g.line(0, "for top in [0, 1, 2] {")
	g.stmts(1, []string{"top"}, true, 3)
	g.line(0, "}")
	g.line(0, "print(acc)")
	return g.sb.String()
}

// TestMatchControlFuzzAllBackends: break/continue/return inside match arms
// nested in loops (and matches inside matches) must agree on every backend.
// The VM compiles such matches as wrapper calls, so this exercises the
// loop-signal protocol in vm_matchctl.go.
func TestMatchControlFuzzAllBackends(t *testing.T) {
	for seed := int64(1); seed <= 12; seed++ {
		src := genCtlFuzzProgram(seed*7919, 3)
		if errs := checkSrc(src); len(errs) > 0 {
			t.Fatalf("seed %d: checker errors: %v\n%s", seed, errs, src)
		}
		interpOut, err := runInterpSrc(src, "")
		if err != nil {
			t.Fatalf("seed %d: interpreter error: %v\n%s", seed, err, src)
		}
		vmOut, err := runVMSrc(src, "")
		if err != nil {
			t.Fatalf("seed %d: VM error: %v\n%s", seed, err, src)
		}
		if vmOut != interpOut {
			t.Fatalf("seed %d: VM != interpreter:\nVM: %q\ninterp: %q\n%s", seed, vmOut, interpOut, src)
		}
		if seed <= 3 {
			natOut, err := runNativeSrc(src, "")
			if err != nil {
				t.Fatalf("seed %d: native error: %v\n%s", seed, err, src)
			}
			if natOut != interpOut {
				t.Fatalf("seed %d: native != interpreter:\nnative: %q\ninterp: %q\n%s", seed, natOut, interpOut, src)
			}
			optOut := runOptSrc(t, src)
			if optOut != interpOut {
				t.Fatalf("seed %d: opt != interpreter:\nopt: %q\ninterp: %q\n%s", seed, optOut, interpOut, src)
			}
		}
	}
}
