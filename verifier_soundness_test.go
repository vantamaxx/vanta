// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The static verifier's proofs are only worth something if they are never
// false. Each case below is a program for which an earlier version of
// verifier.go claimed a proof (an index in range, a precondition met, a
// postcondition established) that running the program shows to be false.
// The interpreter is the oracle: boundsOracle sees every index it evaluates,
// and contract failures name the contract that failed.

// verifyForTest parses and checks src, returning the program and its
// verification facts. Checker errors fail the test.
func verifyForTest(t *testing.T, src string) ([]Stmt, *VerifyInfo) {
	t.Helper()
	prog, err := ParseSource(src, "sound.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	errs, _, _, _, chk := CheckAndCollect(prog, "sound.vt")
	if len(errs) > 0 {
		t.Fatalf("checker rejected the program:\n%s", strings.Join(errs, "\n"))
	}
	if chk.Verify == nil {
		t.Fatalf("verifier did not run")
	}
	return prog, chk.Verify
}

var boundsOracleMu sync.Mutex

// runWithBoundsOracle runs prog on the interpreter and reports every index
// expression the verifier proved in range that was evaluated with an index
// outside 0 <= i < len (a negative index is out of range for this purpose:
// an eliminated bounds check would read before the buffer).
func runWithBoundsOracle(t *testing.T, prog []Stmt, info *VerifyInfo) (out string, runErr error, bad []string) {
	t.Helper()
	boundsOracleMu.Lock()
	defer boundsOracleMu.Unlock()
	var mu sync.Mutex
	SetBoundsOracle(func(ix *IndexExpr, obj, idx Value) {
		if !info.ProvenBounds[ix] {
			return
		}
		n := -1
		switch o := unwrapRef(obj).(type) {
		case *VList:
			n = o.Len()
		case *VArray:
			n = o.Len()
		}
		i, ok := idx.(int64)
		if n < 0 || !ok {
			return
		}
		if i < 0 || i >= int64(n) {
			mu.Lock()
			bad = append(bad, fmt.Sprintf("%s: verifier proved this index in range, but it evaluated to %d with len %d", ix.GetSpan(), i, n))
			mu.Unlock()
		}
	})
	defer func() { SetBoundsOracle(nil) }()
	var stdout, stderr bytes.Buffer
	it := NewInterpreter(&stdout, &stderr, strings.NewReader(""), nil)
	runErr = it.Run(prog, ".")
	return stdout.String(), runErr, bad
}

type soundCase struct {
	name string
	src  string
	// wantErr is a substring of the runtime error the program must raise,
	// showing the counterexample is real ("" = the program must succeed;
	// the oracle alone catches the false proof).
	wantErr string
}

// boundsCounterexamples are programs whose index the old verifier "proved".
var boundsCounterexamples = []soundCase{
	{"try_body_effects_dropped", `
fn main() {
  let mut xs = [1, 2, 3]
  try { xs.pop()
        xs.pop()
        throw "stop" } catch e { print(e) }
  print(xs[2])
}
main()
`, "index out of range"},
	{"match_arm_effects_dropped", `
fn main() {
  let mut xs = [1, 2, 3]
  let k = 1
  let v = match k { 1 => xs.pop(), _ => 0 }
  print(v)
  print(xs[2])
}
main()
`, "index out of range"},
	{"while_condition_evaluated_after_narrowing", `
let xs = [1, 2, 3]
let mut i = 0
while xs[i] > 0 && i < len(xs) { i += 1 }
print(i)
`, "index out of range"},
	{"break_ignored_by_exit_narrowing", `
let xs = [1, 2, 3]
let mut i = 10
while i != 0 {
  if i == 5 { break }
  i -= 1
}
print(xs[i])
`, "index out of range"},
	{"block_scoped_shadow_leaks_out", `
let xs = [1]
if len(xs) > 0 {
  let xs = [1, 2, 3]
  print(xs)
} else {
  let xs = [1, 2, 3]
  print(xs)
}
print(xs[2])
`, "index out of range"},
	{"let_with_unknown_length_keeps_stale_length", `
fn main() {
  let big = [1, 2, 3]
  let small = [1]
  print(big)
  let big = small
  print(big[2])
}
main()
`, "index out of range"},
	{"reassignment_keeps_stale_length", `
fn main() {
  let mut xs = [1, 2, 3]
  let ys = [1]
  xs = ys
  print(xs[2])
}
main()
`, "index out of range"},
	{"index_fact_survives_container_reassignment", `
fn f(i: int) {
  let mut xs = [1, 2, 3, 4, 5]
  if i >= 0 && i < len(xs) {
    xs = [1]
    print(xs[i])
  }
}
f(3)
`, "index out of range"},
	{"pop_inside_let_missed_by_loop_scan", `
fn main() {
  let mut xs = [1, 2, 3]
  for i in 0..len(xs) {
    print(xs[i])
    let v = xs.pop()
    print(v)
  }
}
main()
`, "index out of range"},
	{"mut_ref_argument_mutation_ignored", `
fn shrink(v: &mut list<int>) { v.pop() }
fn main() {
  let mut xs = [1, 2, 3]
  shrink(&mut xs)
  print(xs[2])
}
main()
`, "index out of range"},
	{"global_mutated_by_callee", `
let mut g = [1, 2, 3]
fn shrink() { g.pop() }
shrink()
print(g[2])
`, "index out of range"},
	{"closure_captures_by_reference", `
let mut xs = [1, 2, 3]
let f = fn() { xs.pop() }
f()
print(xs[2])
`, "index out of range"},
	{"for_in_list_loop_variable_not_rebound", `
let ys = [1, 2, 3]
let x = 0
print(x)
for x in [5, 6, 7] { print(ys[x]) }
`, "index out of range"},
	{"match_pattern_binding_keeps_outer_fact", `
let xs = [1, 2, 3]
let n = 0
print(n)
let r = match 7 { n => xs[n] }
print(r)
`, "index out of range"},
	{"assignment_in_match_arm_missed_by_loop_scan", `
let xs = [1, 2, 3]
let mut k = 0
let mut n = 0
while n < 3 {
  print(xs[k])
  match n { 0 => { k = 7 }, _ => { } }
  n += 1
}
`, "index out of range"},
	{"tuple_let_shadow_keeps_stale_length", `
fn main() {
  let xs = [1, 2, 3]
  print(xs)
  let (xs, n) = ([1], 0)
  print(n)
  print(xs[2])
}
main()
`, "index out of range"},
	{"by_value_param_shares_storage_with_mutated_global", `
let mut G = [1, 2, 3]
fn f(xs: list<int>) -> int {
  let ys = xs
  if 2 < len(ys) {
    G.pop()
    return ys[2]
  }
  return 0
}
print(f(G))
`, "index out of range"},
}

func TestVerifierSoundnessBoundsCounterexamples(t *testing.T) {
	for _, tc := range boundsCounterexamples {
		t.Run(tc.name, func(t *testing.T) {
			prog, info := verifyForTest(t, tc.src)
			_, runErr, bad := runWithBoundsOracle(t, prog, info)
			if tc.wantErr != "" && (runErr == nil || !strings.Contains(runErr.Error(), tc.wantErr)) {
				t.Fatalf("counterexample did not fail as expected: err=%v", runErr)
			}
			if len(bad) > 0 {
				t.Fatalf("unsound bounds proof:\n%s", strings.Join(bad, "\n"))
			}
		})
	}
}

// contractCase: the program fails a requires/ensures of function fn at run
// time; the verifier must not have claimed that contract proved.
type contractCase struct {
	name string
	src  string
	fn   string
	kind string // "requires" or "ensures"
}

var contractCounterexamples = []contractCase{
	{"for_loop_variable_keeps_outer_relation", `
fn need(a: int, b: int) requires a < b { print(a) }
let i = 0
let j = 1
if i < j { for i in 0..5 { need(i, j) } }
`, "need", "requires"},
	{"compound_assignment_keeps_relation", `
fn need(a: int, b: int) requires a < b { print(a) }
fn f(i0: int, j: int) {
  let mut i = i0
  if i < j {
    i += 10
    need(i, j)
  }
}
f(0, 1)
`, "need", "requires"},
	{"loop_widening_keeps_relation", `
fn need(a: int, b: int) requires a < b { print(a) }
fn f(j: int) {
  let mut i = 0
  if i < j {
    while i < 100 {
      need(i, j)
      i += 1
    }
  }
}
f(1)
`, "need", "requires"},
	{"float_narrowed_as_integer", `
fn g(f: float) -> float
  requires f < 3
  ensures result <= 2
{ return f }
print(g(2.5))
`, "g", "ensures"},
	{"float_division_as_integer_division", `
fn h(x: float) -> float
  requires x == 3
  ensures result <= 1
{ return x / 2 }
print(h(3.0))
`, "h", "ensures"},
}

func TestVerifierSoundnessContractCounterexamples(t *testing.T) {
	for _, tc := range contractCounterexamples {
		t.Run(tc.name, func(t *testing.T) {
			prog, info := verifyForTest(t, tc.src)
			_, runErr, bad := runWithBoundsOracle(t, prog, info)
			if len(bad) > 0 {
				t.Fatalf("unsound bounds proof:\n%s", strings.Join(bad, "\n"))
			}
			want := tc.kind + " failed"
			if runErr == nil || !strings.Contains(runErr.Error(), want) || !strings.Contains(runErr.Error(), "in "+tc.fn) {
				t.Fatalf("counterexample did not fail %s of %s: err=%v", tc.kind, tc.fn, runErr)
			}
			var decl *FnDecl
			for _, st := range prog {
				if d, ok := st.(*FnDecl); ok && d.Name == tc.fn {
					decl = d
				}
			}
			if decl == nil {
				t.Fatalf("no fn %s", tc.fn)
			}
			switch tc.kind {
			case "ensures":
				for i, ok := range info.ProvenEnsures[decl] {
					if ok {
						t.Fatalf("unsound: verifier proved ensures #%d of %s, which fails at run time", i, tc.fn)
					}
				}
			case "requires":
				for ce := range info.ProvenRequires {
					if ve, ok := ce.Fn.(*VarExpr); ok && ve.Name == tc.fn {
						t.Fatalf("unsound: verifier proved the requires of %s at %s, which fails at run time", tc.fn, ce.GetSpan())
					}
				}
			}
		})
	}
}

// A static violation makes `vanta build --strict-contracts` reject the
// program, so it must only be reported for a contract that really fails.
func TestVerifierNoFalseStaticViolations(t *testing.T) {
	cases := []struct{ name, src string }{
		{"shadowed_function_name", `
fn need(a: int) requires a > 0 { print(a) }
fn main() {
  let need = fn(a: int) { print(a) }
  need(-1)
}
main()
need(1)
`},
		{"unreachable_branch", `
fn main() {
  let xs = [1, 2, 3]
  let n = len(xs)
  if n > 5 { print(xs[4]) }
  print(xs[0])
}
main()
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, info := verifyForTest(t, tc.src)
			if _, err := runWithBoundsOracleNoFail(prog); err != nil {
				t.Fatalf("program should run cleanly: %v", err)
			}
			if len(info.StaticViolations) > 0 {
				t.Fatalf("false static violation(s):\n%s", strings.Join(info.StaticViolations, "\n"))
			}
		})
	}
}

func runWithBoundsOracleNoFail(prog []Stmt) (string, error) {
	var stdout, stderr bytes.Buffer
	it := NewInterpreter(&stdout, &stderr, strings.NewReader(""), nil)
	err := it.Run(prog, ".")
	return stdout.String(), err
}

// ---- random programs ----

// genIndexProgram returns a random, terminating Vanta program built from
// the constructs whose interaction the verifier has to get right: int
// arithmetic, len, push/pop through the receiver and through &mut
// helpers, reassignment, copies, shadowing, nested for/while loops with
// break and continue, if/else, match, try/catch, and index reads and
// writes, some guarded and some not (an unguarded one may fail; that is
// part of the test). Loops are bounded: a `for` over len(L) never grows a
// container in its body and every other loop runs at most 6 times.
func genIndexProgram(seed int64) string { return genIndexProgramMode(seed, false) }

// genIndexProgramMode with rich set also uses constructs only the
// interpreter needs to support: a global list changed by top-level
// functions and by closures, a generated helper function with early
// returns over a &mut parameter, and &mut element references.
func genIndexProgramMode(seed int64, rich bool) string {
	g := &idxGen{r: rand.New(rand.NewSource(seed)), rich: rich}
	g.line("import \"array\"")
	if rich {
		g.line("let mut gl = " + g.listLit(1))
		g.line("fn gpop() {")
		g.line("    if len(gl) > 0 { gl.pop() }")
		g.line("}")
		g.line("fn gpush(v: int) {")
		g.line("    gl.push(v)")
		g.line("}")
		// a helper whose body is itself random
		g.line("fn work(l: &mut list<int>, n: int) -> int {")
		g.ind = 1
		g.push()
		g.scopes[0] = append(g.scopes[0], idxVar{name: "l", kind: 'l', mut: true, ref: true})
		g.declInt("n", false)
		g.line("let mut acc = n")
		g.declInt("acc", true)
		g.inWork = true
		g.budget = 4 + g.r.Intn(8)
		for g.budget > 0 {
			g.stmt(1)
		}
		g.inWork = false
		g.line("return acc")
		g.pop()
		g.ind = 0
		g.line("}")
	}
	g.line("fn trim(l: &mut list<int>) {")
	g.line("    if l.len() > 0 { l.pop() }")
	g.line("}")
	g.line("fn grow(l: &mut list<int>, v: int) {")
	g.line("    l.push(v)")
	g.line("}")
	g.line("fn get(l: &list<int>, k: int) -> int {")
	g.line("    if k >= 0 && k < l.len() { return l[k] }")
	g.line("    return -1")
	g.line("}")
	g.line("fn sumto(l: &list<int>, n: int) -> int {")
	g.line("    let mut s = 0")
	g.line("    for i in 0..min(n, l.len()) { s += l[i] }")
	g.line("    return s")
	g.line("}")
	g.line("fn main() {")
	g.ind = 1
	g.push()
	g.line("let mut xs = " + g.listLit(1))
	g.line("let mut ys: list<int> = " + g.listLit(0))
	g.line("let mut ar = array.i64(" + g.listLit(1) + ")")
	g.declCont("xs", 'l')
	g.declCont("ys", 'l')
	g.declCont("ar", 'a')
	if rich {
		g.declCont("gl", 'l')
		g.line("let mut cl = fn() { if len(xs) > 0 { xs.pop() } }")
		g.line("let mut cg = fn(v: int) { ys.push(v) }")
	}
	g.line("let mut acc = 0")
	g.declInt("acc", true)
	g.budget = 18 + g.r.Intn(18)
	for g.budget > 0 {
		g.stmt(0)
	}
	g.line("print(acc, len(xs), len(ys), len(ar))")
	g.ind = 0
	g.line("}")
	g.line("main()")
	return g.sb.String()
}

type idxVar struct {
	name string
	kind byte // 'i' int, 'l' list<int>, 'a' array<i64>
	mut  bool
	ref  bool // a &mut list<int> parameter
}

// arg passes list v to a helper taking &list (mut false) or &mut list.
func (v idxVar) arg(mut bool) string {
	if v.ref {
		return v.name
	}
	if mut {
		return "&mut " + v.name
	}
	return "&" + v.name
}

type idxGen struct {
	r      *rand.Rand
	sb     strings.Builder
	ind    int
	scopes [][]idxVar
	n      int
	budget int
	loops  int
	noGrow int // > 0 inside the body of a loop bounded by a container length
	rich   bool
	inWork bool // generating the body of work()
}

func (g *idxGen) line(s string) {
	g.sb.WriteString(strings.Repeat("    ", g.ind))
	g.sb.WriteString(s)
	g.sb.WriteString("\n")
}

func (g *idxGen) push() { g.scopes = append(g.scopes, nil) }
func (g *idxGen) pop()  { g.scopes = g.scopes[:len(g.scopes)-1] }

func (g *idxGen) declInt(name string, mut bool) {
	g.scopes[len(g.scopes)-1] = append(g.scopes[len(g.scopes)-1], idxVar{name: name, kind: 'i', mut: mut})
}

func (g *idxGen) declCont(name string, kind byte) {
	g.scopes[len(g.scopes)-1] = append(g.scopes[len(g.scopes)-1], idxVar{name: name, kind: kind, mut: true})
}

// visible returns the innermost binding of every name in scope.
func (g *idxGen) visible() []idxVar {
	seen := map[string]bool{}
	var out []idxVar
	for i := len(g.scopes) - 1; i >= 0; i-- {
		for j := len(g.scopes[i]) - 1; j >= 0; j-- {
			v := g.scopes[i][j]
			if !seen[v.name] {
				seen[v.name] = true
				out = append(out, v)
			}
		}
	}
	return out
}

func (g *idxGen) pick(pred func(idxVar) bool) (idxVar, bool) {
	var c []idxVar
	for _, v := range g.visible() {
		if pred(v) {
			c = append(c, v)
		}
	}
	if len(c) == 0 {
		return idxVar{}, false
	}
	return c[g.r.Intn(len(c))], true
}

func (g *idxGen) cont() idxVar {
	v, _ := g.pick(func(v idxVar) bool { return v.kind != 'i' })
	return v
}

func (g *idxGen) list() (idxVar, bool) {
	return g.pick(func(v idxVar) bool { return v.kind == 'l' })
}

func (g *idxGen) fresh(p string) string {
	g.n++
	return fmt.Sprintf("%s%d", p, g.n)
}

func (g *idxGen) listLit(min int) string {
	n := min + g.r.Intn(6)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprint(g.r.Intn(9) - 1)
	}
	if n == 0 {
		return "[]"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pure returns a side-effect-free int expression (it may be repeated).
func (g *idxGen) pure(d int) string {
	switch k := g.r.Intn(10); {
	case k < 3:
		if v, ok := g.pick(func(v idxVar) bool { return v.kind == 'i' }); ok {
			return v.name
		}
		return fmt.Sprint(g.r.Intn(6))
	case k < 5:
		return fmt.Sprint(g.r.Intn(9) - 2)
	case k < 7:
		return "len(" + g.cont().name + ")"
	}
	if d > 1 {
		return fmt.Sprint(g.r.Intn(5))
	}
	a, b := g.pure(d+1), g.pure(d+1)
	switch g.r.Intn(7) {
	case 0:
		return "(" + a + " + " + b + ")"
	case 1:
		return "(" + a + " - " + b + ")"
	case 2:
		return "(" + a + " * " + fmt.Sprint(g.r.Intn(3)) + ")"
	case 3:
		return "(" + a + " % " + fmt.Sprint(1+g.r.Intn(5)) + ")"
	case 4:
		return "min(" + a + ", " + b + ")"
	case 5:
		return "max(" + a + ", " + b + ")"
	}
	return "(" + a + " / " + fmt.Sprint(1+g.r.Intn(3)) + ")"
}

// expr returns an int expression that may call helpers or index.
func (g *idxGen) expr(d int) string {
	if d > 1 {
		return g.pure(d)
	}
	switch g.r.Intn(8) {
	case 0:
		if l, ok := g.list(); ok {
			return "get(" + l.arg(false) + ", " + g.pure(d+1) + ")"
		}
	case 1:
		if l, ok := g.list(); ok {
			return "sumto(" + l.arg(false) + ", " + g.pure(d+1) + ")"
		}
	case 2:
		c := g.cont()
		return c.name + "[" + g.pure(d+1) + "]"
	case 3:
		return "(" + g.expr(d+1) + " + " + g.expr(d+1) + ")"
	}
	return g.pure(d)
}

func (g *idxGen) cond(d int) string {
	if d < 1 && g.r.Intn(4) == 0 {
		op := []string{" && ", " || "}[g.r.Intn(2)]
		return "(" + g.cond(d+1) + op + g.cond(d+1) + ")"
	}
	ops := []string{" < ", " <= ", " > ", " >= ", " == ", " != "}
	return g.pure(1) + ops[g.r.Intn(len(ops))] + g.pure(1)
}

func (g *idxGen) block(d int, body func()) {
	g.ind++
	g.push()
	body()
	g.pop()
	g.ind--
}

func (g *idxGen) stmts(d int) {
	n := 1 + g.r.Intn(3)
	for i := 0; i < n && g.budget > 0; i++ {
		g.stmt(d)
	}
}

func (g *idxGen) stmt(d int) {
	g.budget--
	if d > 2 {
		g.simple()
		return
	}
	switch g.r.Intn(16) {
	case 0, 1:
		// the BCE pattern: a loop over a container's indices
		c := g.cont()
		i := g.fresh("i")
		lo := "0"
		if g.r.Intn(4) == 0 {
			lo = g.pure(1)
		}
		g.line(fmt.Sprintf("for %s in %s..len(%s) {", i, lo, c.name))
		g.loops++
		g.noGrow++
		g.block(d, func() {
			g.declInt(i, false)
			if g.r.Intn(2) == 0 {
				g.line(fmt.Sprintf("acc += %s[%s]", c.name, i))
			}
			g.stmts(d + 1)
			if g.r.Intn(2) == 0 {
				g.line(fmt.Sprintf("%s[%s] = %s", c.name, i, g.pure(1)))
			}
		})
		g.noGrow--
		g.loops--
		g.line("}")
	case 2:
		i := g.fresh("i")
		g.line(fmt.Sprintf("for %s in max(%s, -3)..min(%s, 6) {", i, g.pure(1), g.pure(1)))
		g.loops++
		g.block(d, func() {
			g.declInt(i, false)
			g.stmts(d + 1)
		})
		g.loops--
		g.line("}")
	case 3:
		w := g.fresh("w")
		g.line("let mut " + w + " = 0")
		g.declInt(w, false) // only the loop advances it
		g.line(fmt.Sprintf("while %s < %d && %s {", w, 1+g.r.Intn(6), g.cond(0)))
		g.loops++
		g.block(d, func() {
			g.line(w + " += 1")
			g.stmts(d + 1)
		})
		g.loops--
		g.line("}")
	case 4, 5:
		// Branches and match arms end in `acc += 0` so that, when the
		// statement is the last of a block, all of them have one type.
		g.line("if " + g.cond(0) + " {")
		g.block(d, func() { g.stmts(d + 1); g.line("acc += 0") })
		if g.r.Intn(2) == 0 {
			g.line("} else {")
			g.block(d, func() { g.stmts(d + 1); g.line("acc += 0") })
		}
		g.line("}")
	case 6:
		g.line("try {")
		g.block(d, func() { g.stmts(d + 1) })
		g.line("} catch e {")
		g.block(d, func() { g.line("print(\"caught\")") })
		g.line("}")
	case 7:
		g.line("match " + g.pure(1) + " % 3 {")
		g.ind++
		g.line("0 => {")
		g.block(d, func() { g.stmts(d + 1); g.line("acc += 0") })
		g.line("}")
		m := g.fresh("m")
		g.line(m + " if " + m + " > 0 => {")
		g.block(d, func() {
			g.declInt(m, false)
			g.stmts(d + 1)
			g.line("acc += 0")
		})
		g.line("}")
		g.line("_ => {")
		g.block(d, func() { g.stmts(d + 1); g.line("acc += 0") })
		g.line("}")
		g.ind--
		g.line("}")
	case 8:
		g.line("{")
		g.block(d, func() {
			// shadow something visible, sometimes
			if v, ok := g.pick(func(v idxVar) bool { return v.kind == 'i' }); ok && g.r.Intn(2) == 0 {
				g.line("let mut " + v.name + " = " + g.pure(1))
				g.declInt(v.name, true)
			} else if l, ok := g.list(); ok && g.r.Intn(2) == 0 {
				g.line("let mut " + l.name + ": list<int> = " + g.listLit(0))
				g.declCont(l.name, 'l')
			}
			g.stmts(d + 1)
		})
		g.line("}")
	default:
		g.simple()
	}
}

// simple emits one straight-line statement.
func (g *idxGen) simple() {
	grow := g.noGrow == 0
	switch g.r.Intn(16) {
	case 0:
		v := g.fresh("v")
		g.line("let mut " + v + " = " + g.expr(0))
		g.declInt(v, true)
	case 1:
		if v, ok := g.pick(func(v idxVar) bool { return v.kind == 'i' && v.mut }); ok {
			op := []string{" = ", " += ", " -= "}[g.r.Intn(3)]
			g.line(v.name + op + g.pure(1))
			return
		}
		g.line("print(" + g.pure(1) + ")")
	case 2:
		if grow {
			c := g.cont()
			g.line(c.name + ".push(" + g.pure(1) + ")")
			return
		}
		g.line("acc += " + g.pure(1))
	case 3:
		if l, ok := g.list(); ok {
			g.line("if len(" + l.name + ") > 0 { " + l.name + ".pop() }")
		}
	case 4:
		if l, ok := g.list(); ok {
			g.line("trim(" + l.arg(true) + ")")
		}
	case 5:
		if l, ok := g.list(); ok && grow {
			g.line("grow(" + l.arg(true) + ", " + g.pure(1) + ")")
		}
	case 6:
		if l, ok := g.list(); ok && grow && !l.ref {
			if g.r.Intn(2) == 0 {
				g.line(l.name + " = " + g.listLit(0))
			} else {
				o, _ := g.list()
				g.line(l.name + " = copy(" + o.name + ")")
			}
		}
	case 7:
		g.line("print(" + g.expr(0) + ")")
	case 8:
		c := g.cont()
		g.line(c.name + "[" + g.pure(1) + "] = " + g.pure(1))
	case 9, 10:
		c := g.cont()
		k := g.pure(1)
		g.line(fmt.Sprintf("if %s >= 0 && %s < len(%s) {", k, k, c.name))
		g.ind++
		g.line(fmt.Sprintf("acc += %s[%s]", c.name, k))
		if g.r.Intn(2) == 0 {
			g.line(fmt.Sprintf("%s[%s] = %s", c.name, k, g.pure(1)))
		}
		g.ind--
		g.line("}")
	case 11:
		c := g.cont()
		k := g.pure(1)
		g.line(fmt.Sprintf("if %s < len(%s) {", k, c.name))
		g.ind++
		g.line(fmt.Sprintf("print(%s[%s])", c.name, k))
		g.ind--
		g.line("}")
	case 12:
		if l, ok := g.list(); ok && grow {
			g.line("let mut " + g.fresh("c") + " = copy(" + l.name + ")")
		}
	case 14:
		if !g.rich {
			g.line("acc += " + g.expr(0))
			return
		}
		switch k := g.r.Intn(6); {
		case g.inWork && k < 2:
			g.line("if " + g.cond(0) + " { return " + g.pure(1) + " }")
		case k == 0 || k == 1:
			if l, ok := g.list(); ok && grow && l.name != "gl" {
				g.line("acc += work(" + l.arg(true) + ", " + g.pure(1) + ")")
			} else {
				g.line("gpop()")
			}
		case k == 2:
			g.line("gpop()")
		case k == 3 && grow:
			g.line("gpush(" + g.pure(1) + ")")
		case k == 4 && !g.inWork:
			g.line("cl()")
		case k == 5 && !g.inWork && grow:
			g.line("cg(" + g.pure(1) + ")")
		default:
			c := g.cont()
			k := g.pure(1)
			g.line(fmt.Sprintf("if %s >= 0 && %s < len(%s) {", k, k, c.name))
			g.ind++
			g.line("let tv = " + g.pure(1))
			g.line(fmt.Sprintf("let r = &mut %s[%s]", c.name, k))
			g.line("*r = tv")
			g.ind--
			g.line("}")
		}
	case 13:
		if g.loops > 0 {
			g.line("if " + g.cond(0) + " { " + []string{"break", "continue"}[g.r.Intn(2)] + " }")
			return
		}
		g.line("acc += " + g.expr(0))
	default:
		g.line("acc += " + g.expr(0))
	}
}

// fuzzCount returns the number of random programs a fuzz test runs: def,
// or $env when set (to run a longer campaign by hand).
func fuzzCount(env string, def int) int {
	if s := os.Getenv(env); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	if testing.Short() {
		return def / 4
	}
	return def
}

// TestVerifierSoundnessRandomPrograms runs random programs on the
// interpreter with the bounds oracle: no index the verifier proved may ever
// be evaluated out of range.
func TestVerifierSoundnessRandomPrograms(t *testing.T) {
	t.Setenv("VANTA_VERIFIER_PANIC", "1") // a verifier crash is a test failure, not a silent abort
	n := fuzzCount("VANTA_VERIFIER_FUZZ_N", 400)
	accepted, proved, total, failed := 0, 0, 0, 0
	var rejects []string
	for seed := int64(1); seed <= int64(n); seed++ {
		src := genIndexProgramMode(seed, seed%2 == 0)
		prog, err := ParseSource(src, "sound.vt")
		if err != nil {
			t.Fatalf("seed %d: generated program does not parse: %v\n%s", seed, err, src)
		}
		errs, _, _, _, chk := CheckAndCollect(prog, "sound.vt")
		if len(errs) > 0 {
			if len(rejects) < 3 {
				rejects = append(rejects, fmt.Sprintf("seed %d: %s", seed, errs[0]))
			}
			continue
		}
		accepted++
		info := chk.Verify
		proved += info.BoundsProved
		total += info.BoundsTotal
		_, runErr, bad := runWithBoundsOracle(t, prog, info)
		if runErr != nil {
			failed++
		}
		if len(bad) > 0 {
			t.Fatalf("seed %d: unsound bounds proof:\n%s\nprogram:\n%s", seed, strings.Join(bad, "\n"), src)
		}
	}
	t.Logf("%d/%d programs accepted by the checker (%d stopped on a runtime error); %d/%d index sites proved",
		accepted, n, failed, proved, total)
	if accepted < n*3/4 {
		t.Fatalf("generator produced too many rejected programs (%d/%d accepted), e.g.:\n%s", accepted, n, strings.Join(rejects, "\n"))
	}
	if proved == 0 {
		t.Fatalf("no index proved in any program: the test is vacuous")
	}
}
