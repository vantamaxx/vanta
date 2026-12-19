// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// VerifyInfo stores facts proved by the static contract & bounds verifier.
//
// Every fact is a proof about all executions on every backend; code
// generators may rely on them (--opt drops the bounds check of a proven
// index, see bce.go). The verifier is an abstract interpreter over the
// domain in verifier_domain.go; when it cannot follow something (an
// unknown call, a closure, aliasing it cannot rule out, a loop that does
// not stabilise) it forgets facts rather than guess.
type VerifyInfo struct {
	// ProvenBounds: list/array/fixed-array index expressions proven
	// 0 <= index < len every time they are evaluated.
	ProvenBounds map[*IndexExpr]bool
	// ProvenEnsures: per function, which postconditions hold on every
	// return path.
	ProvenEnsures map[*FnDecl][]bool
	// ProvenRequires: call sites (of a top-level function) whose callee's
	// preconditions provably hold.
	ProvenRequires map[*CallExpr]bool
	// IndexNeq[b][a] (IndexEq[b][a]): every time index expression b is
	// evaluated, its index provably differs from (equals) the index that
	// expression a, on the same container variable, had at a's most recent
	// evaluation. Only recorded for the index expressions the checker asks
	// about (operands of & / &mut and element assignments).
	IndexNeq map[*IndexExpr]map[*IndexExpr]bool
	IndexEq  map[*IndexExpr]map[*IndexExpr]bool
	// PureCalls: calls that resolve, at every evaluation, to one of the
	// side-effect-free builtins len, min, max, abs (not shadowed by a user
	// definition). Code generators use it to know that evaluating an index
	// expression cannot change a container (bce.go).
	PureCalls map[*CallExpr]bool
	// StaticViolations: a bounds, contract or arithmetic (overflow /
	// division-by-zero / shift-count) obligation that fails whenever
	// it is reached -- a proven violation, i.e. a "violated"
	// ProofObligation (see ProofObligations). Each entry
	// is "<span>: <detail>".
	StaticViolations []string

	// obligations is the structured form of every proof site (see
	// ProofObligations); unexported so the maps above stay the
	// authoritative facts for code generators.
	obligations []ProofObligation

	BoundsTotal    int
	BoundsProved   int
	EnsuresTotal   int
	EnsuresProved  int
	RequiresTotal  int
	RequiresProved int
	// verifiedGaps and analyzed back the @verified check (verified.go):
	// unanalyzable direct calls of @verified functions with requires, and
	// the function declarations whose bodies the verifier analyzed.
	verifiedGaps []ProofObligation
	analyzed     map[*FnDecl]bool

	// Aborted is set when the program was too large to analyse within the
	// verifier's budget; nothing is proved then.
	Aborted bool
}

func (v *VerifyInfo) Summary() string {
	return fmt.Sprintf("verified: %d/%d bounds proved, %d/%d requires proved, %d/%d ensures proved, %d static violation(s)",
		v.BoundsProved, v.BoundsTotal, v.RequiresProved, v.RequiresTotal, v.EnsuresProved, v.EnsuresTotal, len(v.StaticViolations))
}

// verifierBudget bounds the work (statement visits) spent on one program.
var verifierBudget = 4_000_000

const verifierMaxLoopIters = 12

type svLoop struct {
	brk, cont    *vEnv
	finallyDepth int
	scopeDepth   int
}

// counterPat is a recognized monotonic-counter loop (see
// recognizeCounter and rangeLoop): a counter variable compared
// against a stable bound in the guard and advanced by a constant
// step in the body. It never changes a verdict by itself -- status
// still comes from the interval/zone domain -- it identifies the
// derivation for explanations and for the step-overflow edge rule.
type counterPat struct {
	Var     string
	Step    int64 // signed: +2 increasing, -1 decreasing
	Guard   string
	GuardOp string // guard operator ("<", "!=" , ...)
	Counter *VarExpr
	Bound   Expr
	NeqSafe bool // != guard with entry-interval proof (see whileLoop)
}

func (p *counterPat) desc() string {
	return fmt.Sprintf("monotonic counter %s (guard %s, step %+d)", p.Var, p.Guard, p.Step)
}

// counterForIndex returns the innermost recognized counter loop
// whose counter variable occurs in ix's index expression.
func (v *staticVerifier) counterForIndex(ix *IndexExpr) *counterPat {
	if len(v.counterPats) == 0 {
		return nil
	}
	names := map[string]bool{}
	walkExprNames(ix.Index, func(n string) { names[n] = true })
	for i := len(v.counterPats) - 1; i >= 0; i-- {
		if names[v.counterPats[i].Var] {
			return v.counterPats[i]
		}
	}
	return nil
}

type svFn struct {
	decl     *FnDecl
	ensureOK bool
	rows     [][]int
}

type staticVerifier struct {
	chk  *Checker
	info *VerifyInfo

	// @verified support (verified.go): owner maps each obligation site
	// (*IndexExpr, reqClauseKey, arithmetic Expr) to the innermost named
	// function whose body contains it (closures belong to their enclosing
	// function); verifiedGaps are direct calls of @verified functions with
	// requires clauses that the verifier could not line up with the callee.
	curOwner     *FnDecl
	owner        map[interface{}]*FnDecl
	verifiedGaps []ProofObligation

	// program-wide facts from the pre-pass
	topFns      map[string]*FnDecl // nil value: ambiguous name
	topLets     map[string]bool
	escaped     map[string]bool // names a call may modify (captured / global state)
	neverTrack  map[string]bool // names modified behind the verifier's back
	contMutFns  bool            // some function body may shrink a container a caller can share
	contGrowFns bool            // some function body may grow one
	hasSpawn    bool
	parUnsafe   map[*ForStmt]bool
	snapIdx     map[*IndexExpr]bool
	snapRoots   map[string][]*IndexExpr

	// analysis state
	rec       bool
	work      int
	aborted   bool
	tmpN      int
	noShared  int
	fn        *svFn
	loops     []*svLoop
	tries     []*vEnv
	finallies [][]Stmt
	scopes    []map[string]bool
	fnDone    map[interface{}]bool

	boundsSt   map[*IndexExpr]int8
	reqSt      map[*CallExpr]int8
	neqSt      map[*IndexExpr]map[*IndexExpr]int8
	pureSt     map[*CallExpr]int8
	eqSt       map[*IndexExpr]map[*IndexExpr]int8
	ensuresFns []*FnDecl
	ensuresRes map[*FnDecl][]bool
	violSeen   map[string]bool

	// proof-obligation recording (verifier_proof.go): proven-violation
	// details per site, plus the per-clause/per-arithmetic-site
	// recording states.
	boundsViol  map[*IndexExpr]string
	reqClauseSt map[reqClauseKey]int8
	reqInfo     map[reqClauseKey]reqClauseInfo
	reqViol     map[reqClauseKey]string
	ensViol     map[ensClauseKey]string
	arithSt     map[Expr]int8
	arithKind   map[Expr]string
	arithViol   map[Expr]string

	// explanation snapshots (ProofExplanation), first recording
	// evaluation per site; counterPats is the stack of recognized
	// monotonic-counter loops enclosing the current analysis point.
	boundsExplain map[*IndexExpr]*proofExplainInfo
	ensExplain    map[ensClauseKey]*proofExplainInfo
	arithExplain  map[Expr]*proofExplainInfo
	counterPats   []*counterPat
}

func runStaticVerifier(prog []Stmt, chk *Checker) *VerifyInfo {
	info := &VerifyInfo{
		ProvenBounds:   map[*IndexExpr]bool{},
		ProvenEnsures:  map[*FnDecl][]bool{},
		ProvenRequires: map[*CallExpr]bool{},
		IndexNeq:       map[*IndexExpr]map[*IndexExpr]bool{},
		IndexEq:        map[*IndexExpr]map[*IndexExpr]bool{},
		PureCalls:      map[*CallExpr]bool{},
	}
	v := &staticVerifier{
		chk: chk, info: info,
		topFns: map[string]*FnDecl{}, topLets: map[string]bool{},
		escaped: map[string]bool{}, neverTrack: map[string]bool{},
		parUnsafe: map[*ForStmt]bool{}, snapIdx: map[*IndexExpr]bool{}, snapRoots: map[string][]*IndexExpr{},
		fnDone:   map[interface{}]bool{},
		boundsSt: map[*IndexExpr]int8{}, reqSt: map[*CallExpr]int8{},
		neqSt: map[*IndexExpr]map[*IndexExpr]int8{}, eqSt: map[*IndexExpr]map[*IndexExpr]int8{}, pureSt: map[*CallExpr]int8{},
		ensuresRes: map[*FnDecl][]bool{}, violSeen: map[string]bool{},
		boundsViol:  map[*IndexExpr]string{},
		reqClauseSt: map[reqClauseKey]int8{}, reqInfo: map[reqClauseKey]reqClauseInfo{}, reqViol: map[reqClauseKey]string{},
		ensViol: map[ensClauseKey]string{},
		owner:   map[interface{}]*FnDecl{},
		arithSt: map[Expr]int8{}, arithKind: map[Expr]string{}, arithViol: map[Expr]string{},
		boundsExplain: map[*IndexExpr]*proofExplainInfo{},
		ensExplain:    map[ensClauseKey]*proofExplainInfo{},
		arithExplain:  map[Expr]*proofExplainInfo{},
	}
	v.scanProgram(prog)
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(verifierAbort); !ok {
					if os.Getenv("VANTA_VERIFIER_PANIC") != "" {
						panic(r)
					}
				}
				v.aborted = true
			}
		}()
		v.rec = true
		v.scopes = []map[string]bool{{}}
		for name := range v.topLets {
			v.scopes[0][name] = true
		}
		env := newVEnv()
		v.fn = &svFn{}
		v.stmtList(prog, env)
	}()
	if v.aborted {
		return &VerifyInfo{ProvenBounds: map[*IndexExpr]bool{}, ProvenEnsures: map[*FnDecl][]bool{},
			ProvenRequires: map[*CallExpr]bool{}, IndexNeq: map[*IndexExpr]map[*IndexExpr]bool{},
			IndexEq: map[*IndexExpr]map[*IndexExpr]bool{}, PureCalls: map[*CallExpr]bool{}, Aborted: true}
	}
	for ix, st := range v.boundsSt {
		info.BoundsTotal++
		if st > 0 {
			info.ProvenBounds[ix] = true
			info.BoundsProved++
		}
	}
	for ce, st := range v.reqSt {
		info.RequiresTotal++
		if st > 0 {
			info.ProvenRequires[ce] = true
			info.RequiresProved++
		}
	}
	for ce, st := range v.pureSt {
		if st > 0 {
			info.PureCalls[ce] = true
		}
	}
	for b, m := range v.neqSt {
		for a, st := range m {
			if st > 0 {
				if info.IndexNeq[b] == nil {
					info.IndexNeq[b] = map[*IndexExpr]bool{}
				}
				info.IndexNeq[b][a] = true
			}
		}
	}
	for b, m := range v.eqSt {
		for a, st := range m {
			if st > 0 {
				if info.IndexEq[b] == nil {
					info.IndexEq[b] = map[*IndexExpr]bool{}
				}
				info.IndexEq[b][a] = true
			}
		}
	}
	for _, d := range v.ensuresFns {
		res := v.ensuresRes[d]
		info.ProvenEnsures[d] = res
		info.EnsuresTotal += len(res)
		for _, ok := range res {
			if ok {
				info.EnsuresProved++
			}
		}
	}
	v.buildProofObligations()
	info.verifiedGaps = v.verifiedGaps
	info.analyzed = map[*FnDecl]bool{}
	for k := range v.fnDone {
		if d, ok := k.(*FnDecl); ok {
			info.analyzed[d] = true
		}
	}
	sort.Strings(info.StaticViolations)
	return info
}

type verifierAbort struct{}

func (v *staticVerifier) tick() {
	v.work++
	if v.work > verifierBudget {
		panic(verifierAbort{})
	}
}

func (v *staticVerifier) tmp() string {
	v.tmpN++
	return fmt.Sprintf("#t%d", v.tmpN)
}

// ---- types ----

func (v *staticVerifier) typeOf(e Expr) *VType {
	if v.chk == nil || v.chk.exprT == nil || e == nil {
		return nil
	}
	return v.chk.exprT[e]
}

func (v *staticVerifier) isInt(e Expr) bool {
	t := v.typeOf(e)
	return t != nil && t.Kind == "int"
}

// contKind classifies a container type for length tracking: 'l' list,
// 'a' typed array (a reference type), 'f' fixed array, 0 otherwise. A
// reference is looked through.
func contKind(t *VType) byte {
	if t == nil {
		return 0
	}
	if t.Kind == "ref" {
		t = t.Elem
		if t == nil {
			return 0
		}
	}
	switch t.Kind {
	case "list":
		return 'l'
	case "array":
		return 'a'
	case "fixedarray":
		return 'f'
	}
	return 0
}

// ---- tracking policy ----

func (v *staticVerifier) noSharedMode() bool { return v.hasSpawn || v.noShared > 0 }

// trackInt reports whether facts about int variable name may be kept.
func (v *staticVerifier) trackInt(name string) bool {
	if v.neverTrack[name] {
		return false
	}
	if v.noSharedMode() && v.escaped[name] {
		return false
	}
	return true
}

func (v *staticVerifier) isFresh(env *vEnv, name string) bool {
	return env.fresh[name] && !v.escaped[name] && !v.neverTrack[name]
}

// trackLen reports whether facts about the length of container name may be
// kept.
func (v *staticVerifier) trackLen(env *vEnv, name string) bool {
	if v.neverTrack[name] {
		return false
	}
	if root, _, isPath := strings.Cut(name, "."); isPath {
		// A field path x.f is tracked only while x itself could be.
		if v.neverTrack[root] || (v.noSharedMode() && v.escaped[root]) {
			return false
		}
	}
	if v.noSharedMode() && (v.escaped[name] || !v.isFresh(env, name)) {
		return false
	}
	return true
}

// ---- state changes ----

// mutated is called after every change to a state: it lets the enclosing
// try blocks see every state an exception could leave behind.
func (v *staticVerifier) mutated(env *vEnv) {
	if env.dead {
		return
	}
	for i, acc := range v.tries {
		v.tries[i] = vJoin(acc, env)
	}
}

func (v *staticVerifier) havocName(env *vEnv, name string) {
	env.project(name)
	env.project(lenTerm(name))
	delete(env.fresh, name)
	delete(env.kind, name)
	v.havocPaths(env, name)
}

// havocPaths forgets the lengths tracked for field paths under root
// (root.f, root.f.g): root was reassigned, mutated by a method, passed
// as &mut, or may have been changed by a call.
func (v *staticVerifier) havocPaths(env *vEnv, root string) {
	prefix := root + "."
	for _, n := range v.lenNames(env) {
		if strings.HasPrefix(n, prefix) {
			env.project(lenTerm(n))
			delete(env.fresh, n)
			delete(env.kind, n)
		}
	}
}

// fieldPath names a list/array field of a struct variable, x.f, so the
// verifier can track its length like a variable's. Only one level, only
// a plain (non-reference) struct variable: every way x.f's length can
// change -- assigning x or x.f, a method call on x, &mut x, a call that
// reaches x (escaped), push/pop on x.f -- goes through havocName /
// havocPaths or the container-method rules.
func (v *staticVerifier) fieldPath(e Expr) (string, bool) {
	fe, ok := e.(*FieldExpr)
	if !ok {
		return "", false
	}
	root, ok := fe.Obj.(*VarExpr)
	if !ok {
		return "", false
	}
	if rt := v.typeOf(root); rt == nil || rt.Kind != "struct" {
		return "", false
	}
	if k := contKind(v.typeOf(fe)); k != 'l' && k != 'a' {
		return "", false
	}
	return root.Name + "." + fe.Name, true
}

func (v *staticVerifier) havocAll(env *vEnv) {
	dead := env.dead
	*env = *newVEnv()
	env.dead = dead
}

// havocCall applies what an opaque call may do: modify anything a function
// body can reach (globals and captured variables), grow typed arrays
// (reference types) and, if some function modifies a container it can
// reach or the call gets a &mut, change the length of any container whose
// storage may be shared.
func (v *staticVerifier) havocCall(env *vEnv, mutRefs []string) {
	if env.dead {
		return
	}
	for name := range v.escaped {
		v.havocName(env, name)
	}
	shrink := v.contMutFns || len(mutRefs) > 0
	for _, name := range v.lenNames(env) {
		if v.isFresh(env, name) {
			continue
		}
		switch {
		case shrink || env.kind[name] == 0:
			env.project(lenTerm(name))
		case env.kind[name] == 'a' || v.contGrowFns:
			env.growOnly(lenTerm(name))
		}
	}
	for _, n := range mutRefs {
		v.havocName(env, n)
	}
	v.mutated(env)
}

// lenNames lists the container variables the state has length facts for.
func (v *staticVerifier) lenNames(env *vEnv) []string {
	seen := map[string]bool{}
	add := func(t string) {
		if isLenTerm(t) {
			seen[termOwner(t)] = true
		}
	}
	for t := range env.iv {
		add(t)
	}
	for a, m := range env.ed {
		add(a)
		for b := range m {
			add(b)
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// sharedLenChange: the length of a container whose storage may be shared
// changed (receiver not fresh); any other non-fresh container may see it.
func (v *staticVerifier) sharedLenChange(env *vEnv, except string, growOnly bool) {
	for _, name := range v.lenNames(env) {
		if name == except || v.isFresh(env, name) {
			continue
		}
		if growOnly || env.kind[name] == 'a' {
			env.growOnly(lenTerm(name))
		} else {
			env.project(lenTerm(name))
		}
	}
}

func (v *staticVerifier) bindInt(env *vEnv, name string, val aval) {
	if !v.trackInt(name) {
		v.havocName(env, name)
		return
	}
	env.project(lenTerm(name))
	delete(env.fresh, name)
	delete(env.kind, name)
	env.bindTerm(name, val, v.tmp())
	v.mutated(env)
}

func (v *staticVerifier) bindCont(env *vEnv, name string, kind byte, l aval, fresh bool) {
	env.project(name)
	if v.neverTrack[name] {
		v.havocName(env, name)
		return
	}
	env.bindTerm(lenTerm(name), l, v.tmp())
	delete(env.fresh, name)
	if fresh {
		env.fresh[name] = true
	}
	if kind != 0 {
		env.kind[name] = kind
	} else {
		delete(env.kind, name)
	}
	if !v.trackLen(env, name) {
		v.havocName(env, name)
	}
	v.mutated(env)
}

// ---- scopes ----

func (v *staticVerifier) pushScope() { v.scopes = append(v.scopes, map[string]bool{}) }

// popScope ends a block: names it declared are no longer the ones the
// state's facts describe, so they are forgotten.
func (v *staticVerifier) popScope(env *vEnv) {
	top := v.scopes[len(v.scopes)-1]
	v.scopes = v.scopes[:len(v.scopes)-1]
	names := make([]string, 0, len(top))
	for n := range top {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		v.havocName(env, n)
	}
}

func (v *staticVerifier) declare(name string) {
	if name != "" && name != "_" && len(v.scopes) > 0 {
		v.scopes[len(v.scopes)-1][name] = true
	}
}

func (v *staticVerifier) declared(name string) bool {
	for _, s := range v.scopes {
		if s[name] {
			return true
		}
	}
	return false
}

// resolveTopFn returns the top-level function a call by name reaches, if
// no local binding can shadow it.
func (v *staticVerifier) resolveTopFn(name string) *FnDecl {
	d := v.topFns[name]
	if d == nil || v.topLets[name] || v.declared(name) {
		return nil
	}
	return d
}

func (v *staticVerifier) isBuiltin(name string) bool {
	if _, ok := BuiltinCheckSigs[name]; !ok {
		return false
	}
	_, user := v.topFns[name]
	return !user && !v.topLets[name] && !v.declared(name)
}

// ---- recording ----

// violationAt records a proven violation at span with the given
// detail (without the span prefix); the legacy StaticViolations
// entry is "<span>: <detail>". Callers also record the structured
// obligation detail (boundsViol/reqViol/ensViol/arithViol) so
// buildProofObligations can classify the site as violated.
func (v *staticVerifier) violationAt(span Span, detail string) {
	if !v.rec {
		return
	}
	msg := fmt.Sprintf("%s: %s", span.String(), detail)
	if v.violSeen[msg] {
		return
	}
	v.violSeen[msg] = true
	v.info.StaticViolations = append(v.info.StaticViolations, msg)
}

func recordAnd(m map[*IndexExpr]int8, k *IndexExpr, ok bool) {
	if ok {
		if m[k] == 0 {
			m[k] = 1
		}
		return
	}
	m[k] = -1
}

// ---- statements ----

func (v *staticVerifier) stmtList(list []Stmt, env *vEnv) aval {
	last := avTop()
	for i, st := range list {
		if env.dead {
			break
		}
		if i == len(list)-1 {
			if es, ok := st.(*ExprStmt); ok {
				v.tick()
				last = v.expr(es.Expr, env)
				v.mutated(env)
				continue
			}
		}
		v.stmt(st, env)
	}
	return last
}

// block analyses a nested block in its own scope, returning the value of a
// trailing expression.
func (v *staticVerifier) block(list []Stmt, env *vEnv) aval {
	v.pushScope()
	val := v.stmtList(list, env)
	v.popScope(env)
	if val.symbolic() {
		val = val.plain() // its symbols may name variables the block declared
	}
	return val
}

func (v *staticVerifier) stmt(st Stmt, env *vEnv) {
	v.tick()
	if env.dead {
		return
	}
	switch d := st.(type) {
	case *ExprStmt:
		v.expr(d.Expr, env)
	case *LetStmt:
		v.letStmt(d, env)
	case *LetTupleStmt:
		v.letTuple(d.Names, d.Value, env)
	case *FnDecl:
		if v.topFns[d.Name] != d {
			v.declare(d.Name) // a nested function's name is a local binding
		}
		v.analyzeFnDecl(d)
	case *ImplDecl:
		for _, m := range d.Methods {
			v.analyzeFnDecl(m)
		}
	case *StructDecl, *EnumDecl, *InterfaceDecl, *ImportStmt, *LinkDirectiveStmt:
	case *ReturnStmt:
		var rv aval
		if d.Value != nil {
			rv = v.expr(d.Value, env)
		} else {
			rv = avTop()
		}
		if !env.dead {
			v.returnPath(rv, env)
		}
		env.dead = true
	case *WhileStmt:
		v.whileLoop(d, env)
	case *ForStmt:
		v.forLoop(d, env)
	case *BreakStmt:
		if n := len(v.loops); n > 0 {
			lf := v.loops[n-1]
			lf.brk = vJoin(lf.brk, v.leaveLoop(env, lf))
		}
		env.dead = true
	case *ContinueStmt:
		if n := len(v.loops); n > 0 {
			lf := v.loops[n-1]
			lf.cont = vJoin(lf.cont, v.leaveLoop(env, lf))
		}
		env.dead = true
	case *UnsafeStmt:
		v.block(d.Body, env)
	case *BlockStmt:
		v.block(d.Stmts, env)
	case *DeferStmt:
		// The call's arguments are evaluated now on every backend; the call
		// itself runs at function exit, after every check made here.
		if ce, ok := d.Expr.(*CallExpr); ok {
			if fe, ok2 := ce.Fn.(*FieldExpr); ok2 {
				v.exprObj(fe.Obj, env)
			} else {
				v.expr(ce.Fn, env)
			}
			v.args(ce.Args, env, true)
		} else {
			v.expr(d.Expr, env)
		}
	case *ThrowStmt:
		v.expr(d.Value, env)
		env.dead = true
	case *YieldStmt:
		if d.Value != nil {
			v.expr(d.Value, env)
		}
		v.havocCall(env, nil) // the consumer runs while the generator is suspended
	case *TryStmt:
		v.tryStmt(d, env)
	default:
		v.havocAll(env)
	}
}

// leaveLoop is the state a break/continue carries to its loop: what the
// finally blocks it passes may change is forgotten, and so is every
// variable declared inside the loop (out of scope there).
func (v *staticVerifier) leaveLoop(env *vEnv, lf *svLoop) *vEnv {
	s := env.clone()
	v.exitThroughFinally(s, lf.finallyDepth)
	for i := lf.scopeDepth; i < len(v.scopes); i++ {
		for n := range v.scopes[i] {
			v.havocName(s, n)
		}
	}
	return s
}

// exitThroughFinally applies, to a state leaving the enclosing try blocks
// above depth (by return, break or continue), what their finally blocks may
// change.
func (v *staticVerifier) exitThroughFinally(env *vEnv, depth int) {
	for i := len(v.finallies) - 1; i >= depth; i-- {
		v.applyEffects(env, v.finallies[i])
	}
}

// applyEffects forgets everything stmts may change (a syntactic
// over-approximation, used where control flow is not followed).
func (v *staticVerifier) applyEffects(env *vEnv, stmts []Stmt) {
	names, calls := collectEffects(stmts)
	for _, n := range names {
		v.havocName(env, n)
	}
	if calls {
		v.havocCall(env, nil)
		v.sharedLenChange(env, "", false)
	}
}

func (v *staticVerifier) letStmt(d *LetStmt, env *vEnv) {
	if d.Value == nil {
		v.havocName(env, d.Name)
		v.declare(d.Name)
		return
	}
	vt := v.typeOf(d.Value)
	switch {
	case vt != nil && vt.Kind == "int":
		val := v.expr(d.Value, env)
		v.declare(d.Name)
		v.bindInt(env, d.Name, val)
	case contKind(vt) == 'l' || contKind(vt) == 'a':
		l, fresh := v.lenOf(d.Value, env)
		v.declare(d.Name)
		if vt.Kind == "ref" {
			fresh = false
		}
		v.bindCont(env, d.Name, contKind(vt), l, fresh)
	default:
		v.expr(d.Value, env)
		v.declare(d.Name)
		v.havocName(env, d.Name)
		v.mutated(env)
	}
}

func (v *staticVerifier) letTuple(names []string, value Expr, env *vEnv) {
	tl, isLit := value.(*TupleLit)
	if !isLit || len(tl.Elems) != len(names) {
		v.expr(value, env)
		for _, n := range names {
			v.declare(n)
			v.havocName(env, n)
		}
		v.mutated(env)
		return
	}
	// Evaluate every element first, then bind (let (a, b) = (b, a)).
	type pending struct {
		kind  byte
		val   aval
		fresh bool
		isInt bool
	}
	ps := make([]pending, len(names))
	for i, el := range tl.Elems {
		t := v.typeOf(el)
		switch {
		case t != nil && t.Kind == "int":
			ps[i] = pending{val: v.expr(el, env).plain(), isInt: true}
		case contKind(t) == 'l' || contKind(t) == 'a':
			l, fr := v.lenOf(el, env)
			ps[i] = pending{kind: contKind(t), val: l.plain(), fresh: fr && t.Kind != "ref"}
		default:
			v.expr(el, env)
			ps[i] = pending{val: avTop()}
		}
	}
	for i, n := range names {
		if n == "_" {
			continue
		}
		v.declare(n)
		switch {
		case ps[i].isInt:
			v.bindInt(env, n, ps[i].val)
		case ps[i].kind != 0:
			v.bindCont(env, n, ps[i].kind, ps[i].val, ps[i].fresh)
		default:
			v.havocName(env, n)
		}
	}
	v.mutated(env)
}

// ---- functions ----

func (v *staticVerifier) analyzeFnDecl(d *FnDecl) {
	if d == nil || d.Body == nil || v.fnDone[d] {
		return
	}
	v.fnDone[d] = true
	v.analyzeBody(d.Params, d.Body, d)
}

func (v *staticVerifier) analyzeClosure(params []Param, body []Stmt, key interface{}) {
	if !v.rec || v.fnDone[key] {
		return
	}
	v.fnDone[key] = true
	v.analyzeBody(params, body, nil)
}

// analyzeBody verifies a function-like body from a state that knows nothing
// (every caller and every captured variable is possible).
func (v *staticVerifier) analyzeBody(params []Param, body []Stmt, decl *FnDecl) {
	savedFn, savedLoops, savedTries, savedFin := v.fn, v.loops, v.tries, v.finallies
	savedRec, savedNoShared := v.rec, v.noShared
	savedOwner := v.curOwner
	if decl != nil {
		v.curOwner = decl
	}
	v.loops, v.tries, v.finallies = nil, nil, nil
	v.rec = true
	v.noShared = 0
	v.pushScope()
	ctx := &svFn{decl: decl}
	v.fn = ctx
	env := newVEnv()
	for _, p := range params {
		v.declare(p.Name)
	}
	if decl != nil {
		for _, req := range decl.Requires {
			v.narrowPure(req, true, env)
		}
		ctx.ensureOK = len(decl.Ensures) > 0 && ensuresAnalyzable(decl)
	}
	last := v.stmtList(body, env)
	if !env.dead {
		// Falling off the end returns the trailing expression's value.
		rv := avTop()
		if n := len(body); n > 0 {
			if _, ok := body[n-1].(*ExprStmt); ok {
				rv = last
			}
		}
		v.returnPath(rv, env)
	}
	if decl != nil && len(decl.Ensures) > 0 {
		res := make([]bool, len(decl.Ensures))
		if ctx.ensureOK && len(ctx.rows) > 0 {
			for i := range decl.Ensures {
				ok := true
				for _, r := range ctx.rows {
					if r[i] != 1 {
						ok = false
						break
					}
				}
				res[i] = ok
			}
		}
		if _, seen := v.ensuresRes[decl]; !seen {
			v.ensuresFns = append(v.ensuresFns, decl)
		}
		v.ensuresRes[decl] = res
	}
	v.popScope(env)
	v.fn, v.loops, v.tries, v.finallies = savedFn, savedLoops, savedTries, savedFin
	v.rec, v.noShared = savedRec, savedNoShared
	v.curOwner = savedOwner
}

// ensuresAnalyzable: the verifier evaluates a postcondition in the state at
// each return. Backends evaluate it in the function's top scope (the
// interpreter) or at the return (the VM); they agree, and match the
// verifier, only if no name the postcondition uses is re-declared in the
// body, and if no finally block runs between the return and the check.
func ensuresAnalyzable(d *FnDecl) bool {
	names := map[string]bool{"result": true}
	for _, e := range d.Ensures {
		walkExprNames(e, func(n string) { names[n] = true })
	}
	ok := true
	walkDecls(d.Body, func(n string) {
		if names[n] {
			ok = false
		}
	}, func() { ok = false })
	return ok
}

func (v *staticVerifier) returnPath(rv aval, env *vEnv) {
	ctx := v.fn
	if ctx == nil || ctx.decl == nil || len(ctx.decl.Ensures) == 0 || !v.rec || env.dead {
		return
	}
	row := make([]int, len(ctx.decl.Ensures))
	if ctx.ensureOK {
		sub := env.clone()
		v.havocName(sub, "result")
		sub.bindTerm("result", rv, v.tmp())
		for i, ens := range ctx.decl.Ensures {
			row[i] = v.condStatic(ens, sub)
			key0 := ensClauseKey{decl: ctx.decl, idx: i}
			if v.ensExplain[key0] == nil {
				iv, has, as := v.clauseExplain(ctx.decl, ens, sub, true)
				if !has {
					iv, has = sub.bounds(aval{r: sub.get("result"), sym: "result"}), true
				}
				v.ensExplain[key0] = &proofExplainInfo{
					interval: iv, hasInterval: has, assumptions: as, callee: ctx.decl.Name,
				}
			}
			if row[i] == -1 {
				detail := fmt.Sprintf("static contract violation in %s: ensures '%s' is false for this return path",
					ctx.decl.Name, ContractExprText(ens))
				key := ensClauseKey{decl: ctx.decl, idx: i}
				if _, ok := v.ensViol[key]; !ok {
					v.ensViol[key] = detail
				}
				v.violationAt(ens.GetSpan(), detail)
			}
		}
	}
	ctx.rows = append(ctx.rows, row)
}

// ---- loops ----

func (v *staticVerifier) whileLoop(d *WhileStmt, env *vEnv) {
	pat := v.recognizeCounter(d)
	entry := env.clone()
	// Light `!=` counter detection (see recognizeNeqCounter): the full
	// pattern above rejects bodies whose calls merely mention the bound
	// (e.g. print(xs[i])), which is too strict for the entry-checked
	// unit-step narrowing below.
	neqCounter, neqBound, neqStep, neqOK := v.recognizeNeqCounter(d)
	neqSafe := false
	if neqOK {
		ca := v.expr(neqCounter, entry)
		ba := v.expr(neqBound, entry)
		cb, bb := entry.bounds(ca), entry.bounds(ba)
		if neqStep == 1 {
			neqSafe = cb.hi != vPosInf && bb.lo != vNegInf && cb.hi <= bb.lo
		} else {
			neqSafe = cb.lo != vNegInf && bb.hi != vPosInf && cb.lo >= bb.hi
		}
	}
	iterate := func(head *vEnv) (back, exit *vEnv) {
		s := head.clone()
		t, f := v.cond(d.Cond, s)
		if neqSafe {
			ca := v.expr(neqCounter, t)
			ba := v.expr(neqBound, t)
			if neqStep == 1 {
				v.assumeLE(t, ca, ba, 1)
			} else {
				v.assumeLE(t, ba, ca, 1)
			}
		}
		lf := v.enterLoop()
		if pat != nil {
			v.counterPats = append(v.counterPats, pat)
		}
		v.block(d.Body, t)
		if pat != nil {
			v.counterPats = v.counterPats[:len(v.counterPats)-1]
		}
		v.loops = v.loops[:len(v.loops)-1]
		return vJoin(t, lf.cont), vJoin(f, lf.brk)
	}
	*env = *v.loopFix(entry, iterate)
}

// recognizeCounter reports whether d is a simple monotonic-counter
// loop `while c < B { ...; c += STEP; ... }` (or the mirrored /
// decreasing forms): the guard compares one variable against a pure
// bound expression that does not mention the counter, the body
// advances the counter by the same non-zero constant step exactly
// once, never writes the counter or anything the bound reads in any
// other way, and the counter is not captured by a nested body or
// fiber. Anything else returns nil: the general fixpoint in loopFix
// still applies, just without the counter derivation.
func (v *staticVerifier) recognizeCounter(d *WhileStmt) *counterPat {
	cond, ok := d.Cond.(*BinaryExpr)
	if !ok {
		return nil
	}
	var counter *VarExpr
	var bound Expr
	increasing := false
	guardOp := cond.Op
	switch cond.Op {
	case "<", "<=":
		if ve, ok := cond.Left.(*VarExpr); ok {
			counter, bound, increasing = ve, cond.Right, true
		}
	case ">", ">=":
		if ve, ok := cond.Left.(*VarExpr); ok {
			counter, bound = ve, cond.Right
		}
	case "!=":
		if ve, ok := cond.Left.(*VarExpr); ok {
			counter, bound, increasing = ve, cond.Right, true
		}
	}
	if counter == nil {
		// Mirrored: B > c means increasing, B < c decreasing.
		switch cond.Op {
		case "<", "<=":
			if ve, ok := cond.Right.(*VarExpr); ok {
				counter, bound = ve, cond.Left
			}
		case ">", ">=":
			if ve, ok := cond.Right.(*VarExpr); ok {
				counter, bound, increasing = ve, cond.Left, true
			}
		case "!=":
			if ve, ok := cond.Right.(*VarExpr); ok {
				counter, bound, increasing = ve, cond.Left, true
			}
		}
	}
	if counter == nil || counter.Name == "" || counter.Name == "_" {
		return nil
	}
	if !v.pureBoundExpr(bound) {
		return nil
	}
	boundVars := map[string]bool{}
	walkExprNames(bound, func(n string) { boundVars[n] = true })
	if boundVars[counter.Name] {
		return nil
	}
	if v.escaped[counter.Name] || v.neverTrack[counter.Name] {
		return nil
	}
	steps := 0
	var stepVal int64
	bad := false
	w := &AstWalker{}
	w.VisitS = func(s Stmt) bool {
		switch st := s.(type) {
		case *LetStmt:
			if st.Name == counter.Name || boundVars[st.Name] {
				bad = true
			}
		case *LetTupleStmt:
			for _, n := range st.Names {
				if n == counter.Name || boundVars[n] {
					bad = true
				}
			}
		case *ForStmt:
			if st.Var == counter.Name || boundVars[st.Var] {
				bad = true
			}
		case *FnDecl:
			if st.Name == counter.Name || boundVars[st.Name] {
				bad = true
			}
		case *TryStmt:
			if st.CatchVar == counter.Name || boundVars[st.CatchVar] {
				bad = true
			}
		}
		return !bad
	}
	w.VisitE = func(e Expr) bool {
		switch ex := e.(type) {
		case *AssignExpr:
			root := placeRootName(ex.Target)
			if root == counter.Name {
				st, ok := v.counterStep(ex, counter.Name, increasing)
				if !ok && guardOp == "!=" {
					st, ok = v.counterStep(ex, counter.Name, false)
				}
				if ok {
					steps++
					stepVal = st
				} else {
					bad = true
				}
			} else if boundVars[root] {
				bad = true
			}
		case *UnaryExpr:
			if ex.Op == "&mut" {
				root := placeRootName(ex.Expr)
				if root == counter.Name || boundVars[root] {
					bad = true
				}
			}
		case *CallExpr:
			if !v.pureBuiltinCall(ex) {
				// An opaque call may mutate a bound variable it
				// can reach: passing it, or calling a method on
				// it, disqualifies the pattern.
				if fe, ok := ex.Fn.(*FieldExpr); ok && boundVars[placeRootName(fe.Obj)] {
					bad = true
				}
				for _, a := range ex.Args {
					mentions := false
					walkExprNames(a, func(n string) {
						if boundVars[n] {
							mentions = true
						}
					})
					if mentions {
						bad = true
					}
				}
			}
		case *SpawnExpr:
			bad = true
		case *MatchExpr:
			for _, arm := range ex.Arms {
				for _, p := range arm.Patterns {
					for _, n := range patternNames(p) {
						if n == counter.Name || boundVars[n] {
							bad = true
						}
					}
				}
			}
		}
		return !bad
	}
	w.Stmts(d.Body)
	if bad || steps != 1 {
		return nil
	}
	return &counterPat{Var: counter.Name, Step: stepVal, Guard: ContractExprText(d.Cond),
		GuardOp: guardOp, Counter: counter, Bound: bound}
}

// recognizeNeqCounter detects `while c != B { ...; c += 1; ... }` (or
// the -1 / mirrored forms) for entry-checked loop narrowing: c is
// advanced by exactly one unit step, B is pure and counter-free, and
// the body never writes c (beyond the step), B's variables, or passes
// either to an opaque call. Builtin print is whitelisted: it cannot
// mutate its arguments. Anything else returns ok=false and the general
// fixpoint applies without the != narrowing.
func (v *staticVerifier) recognizeNeqCounter(d *WhileStmt) (*VarExpr, Expr, int64, bool) {
	cond, ok := d.Cond.(*BinaryExpr)
	if !ok || cond.Op != "!=" {
		return nil, nil, 0, false
	}
	var counter *VarExpr
	var bound Expr
	if ve, ok := cond.Left.(*VarExpr); ok {
		counter, bound = ve, cond.Right
	} else if ve, ok := cond.Right.(*VarExpr); ok {
		counter, bound = ve, cond.Left
	}
	if counter == nil || counter.Name == "" || counter.Name == "_" {
		return nil, nil, 0, false
	}
	if !v.pureBoundExpr(bound) {
		return nil, nil, 0, false
	}
	boundVars := map[string]bool{}
	walkExprNames(bound, func(n string) { boundVars[n] = true })
	if boundVars[counter.Name] || v.escaped[counter.Name] || v.neverTrack[counter.Name] {
		return nil, nil, 0, false
	}
	steps := 0
	var stepVal int64
	bad := false
	mentionsAny := func(e Expr, set map[string]bool) bool {
		found := false
		walkExprNames(e, func(n string) {
			if set[n] {
				found = true
			}
		})
		return found
	}
	w := &AstWalker{}
	w.VisitS = func(s Stmt) bool {
		switch st := s.(type) {
		case *LetStmt:
			if st.Name == counter.Name || boundVars[st.Name] {
				bad = true
			}
		case *LetTupleStmt:
			for _, n := range st.Names {
				if n == counter.Name || boundVars[n] {
					bad = true
				}
			}
		case *ForStmt:
			if st.Var == counter.Name || boundVars[st.Var] {
				bad = true
			}
		case *FnDecl:
			if st.Name == counter.Name || boundVars[st.Name] {
				bad = true
			}
		case *TryStmt:
			if st.CatchVar == counter.Name || boundVars[st.CatchVar] {
				bad = true
			}
		}
		return !bad
	}
	w.VisitE = func(e Expr) bool {
		switch ex := e.(type) {
		case *AssignExpr:
			root := placeRootName(ex.Target)
			if root == counter.Name {
				st, ok := v.counterStep(ex, counter.Name, true)
				if !ok {
					st, ok = v.counterStep(ex, counter.Name, false)
				}
				if ok {
					steps++
					stepVal = st
				} else {
					bad = true
				}
			} else if boundVars[root] {
				bad = true
			}
		case *UnaryExpr:
			if ex.Op == "&mut" {
				root := placeRootName(ex.Expr)
				if root == counter.Name || boundVars[root] {
					bad = true
				}
			}
		case *CallExpr:
			if v.pureBuiltinCall(ex) {
				break
			}
			if fv, ok := ex.Fn.(*VarExpr); ok && fv.Name == "print" && v.isBuiltin("print") {
				break
			}
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				r := placeRootName(fe.Obj)
				if boundVars[r] || r == counter.Name {
					bad = true
				}
			}
			for _, a := range ex.Args {
				if mentionsAny(a, boundVars) {
					bad = true
				}
				names := map[string]bool{counter.Name: true}
				if mentionsAny(a, names) {
					bad = true
				}
			}
		case *SpawnExpr:
			bad = true
		}
		return !bad
	}
	w.Stmts(d.Body)
	if bad || steps != 1 || (stepVal != 1 && stepVal != -1) {
		return nil, nil, 0, false
	}
	return counter, bound, stepVal, true
}

// counterStep reports whether assignment ae advances counter name by
// a fixed step in the guard's direction, returning the signed step.
func (v *staticVerifier) counterStep(ae *AssignExpr, name string, increasing bool) (int64, bool) {
	lit := func(e Expr) (int64, bool) {
		if il, ok := e.(*IntLit); ok {
			return il.Val, true
		}
		return 0, false
	}
	isCounter := func(e Expr) bool {
		ve, ok := e.(*VarExpr)
		return ok && ve.Name == name
	}
	if increasing {
		if ae.Op == "+=" {
			if n, ok := lit(ae.Value); ok && n > 0 {
				return n, true
			}
			return 0, false
		}
		if ae.Op == "=" {
			if be, ok := ae.Value.(*BinaryExpr); ok && be.Op == "+" {
				if isCounter(be.Left) {
					if n, ok2 := lit(be.Right); ok2 && n > 0 {
						return n, true
					}
				}
				if isCounter(be.Right) {
					if n, ok2 := lit(be.Left); ok2 && n > 0 {
						return n, true
					}
				}
			}
		}
		return 0, false
	}
	if ae.Op == "-=" {
		if n, ok := lit(ae.Value); ok && n > 0 {
			return -n, true
		}
		return 0, false
	}
	if ae.Op == "=" {
		if be, ok := ae.Value.(*BinaryExpr); ok && be.Op == "-" && isCounter(be.Left) {
			if n, ok2 := lit(be.Right); ok2 && n > 0 {
				return -n, true
			}
		}
	}
	return 0, false
}

// pureBoundExpr reports whether e is a side-effect-free bound
// expression over literals, variables, arithmetic and len/min/max/
// abs calls -- the shapes whose value the body scan can keep stable.
func (v *staticVerifier) pureBoundExpr(e Expr) bool {
	switch ex := e.(type) {
	case *IntLit, *VarExpr:
		return true
	case *UnaryExpr:
		return ex.Op == "-" && v.pureBoundExpr(ex.Expr)
	case *BinaryExpr:
		return v.pureBoundExpr(ex.Left) && v.pureBoundExpr(ex.Right)
	case *CallExpr:
		if !v.pureBuiltinCall(ex) {
			return false
		}
		if fe, ok := ex.Fn.(*FieldExpr); ok && !v.pureBoundExpr(fe.Obj) {
			return false
		}
		for _, a := range ex.Args {
			if !v.pureBoundExpr(a) {
				return false
			}
		}
		return true
	}
	return false
}

// loopFix computes a loop head invariant by iterating the body (without
// recording proofs) with widening, then analyses the body once more from
// the invariant, recording. It returns the state after the loop.
func (v *staticVerifier) loopFix(entry *vEnv, iterate func(head *vEnv) (back, exit *vEnv)) *vEnv {
	savedRec := v.rec
	v.rec = false
	head := entry.clone()
	for i := 0; ; i++ {
		back, _ := iterate(head)
		next := vJoin(head, back)
		if i >= 2 {
			next = vWiden(head, next)
		}
		if vEqual(next, head) {
			break
		}
		head = next
		if i >= verifierMaxLoopIters {
			head = newVEnv() // give up on this loop: assume nothing
			head.dead = entry.dead
			break
		}
	}
	v.rec = savedRec
	_, exit := iterate(head)
	return exit
}

func (v *staticVerifier) enterLoop() *svLoop {
	lf := &svLoop{brk: deadVEnv(), cont: deadVEnv(), finallyDepth: len(v.finallies), scopeDepth: len(v.scopes)}
	v.loops = append(v.loops, lf)
	return lf
}

func (v *staticVerifier) forLoop(d *ForStmt, env *vEnv) {
	parUnsafe := d.Parallel && v.parUnsafe[d]
	if rc, ok := d.Iter.(*CallExpr); ok && len(rc.Args) == 2 {
		if fv, ok2 := rc.Fn.(*VarExpr); ok2 && (fv.Name == "__range" || fv.Name == "__range_incl" || (fv.Name == "range" && v.isBuiltin("range"))) &&
			v.isInt(rc.Args[0]) && v.isInt(rc.Args[1]) {
			v.rangeLoop(d, rc, fv.Name == "__range_incl", parUnsafe, env)
			return
		}
	}
	// Any other iterable: the loop variable is an element (or a generator's
	// next value: each step runs foreign code).
	it := derefT(v.typeOf(d.Iter))
	foreign := it == nil || !(it.Kind == "list" || it.Kind == "array" || it.Kind == "fixedarray" || it.Kind == "map" || it.Kind == "set" || it.Kind == "string")
	if _, ok := d.Iter.(*VarExpr); !ok || foreign {
		v.expr(d.Iter, env) // iterating a variable reads it without sharing it
	}
	entry := env.clone()
	iterate := func(head *vEnv) (back, exit *vEnv) {
		s := head.clone()
		if foreign {
			v.havocCall(s, nil) // a generator's body runs for every element
		}
		exit = s.clone()
		lf := v.enterLoop()
		v.pushScope()
		v.declare(d.Var)
		v.havocName(s, d.Var)
		if parUnsafe {
			v.noShared++
			v.havocCall(s, nil)
			v.sharedLenChange(s, "", false)
		}
		v.block(d.Body, s)
		if parUnsafe {
			v.noShared--
		}
		v.popScope(s)
		v.loops = v.loops[:len(v.loops)-1]
		return vJoin(s, lf.cont), vJoin(exit, lf.brk)
	}
	*env = *v.loopFix(entry, iterate)
	if parUnsafe {
		v.havocCall(env, nil)
		v.sharedLenChange(env, "", false)
	}
}

// rangeLoop models `for x in lo..hi` (and ..=) as a counter c from lo while
// c < hi (c <= hi), with hi evaluated once; x is bound to c each iteration.
func (v *staticVerifier) rangeLoop(d *ForStmt, rc *CallExpr, incl, parUnsafe bool, env *vEnv) {
	lo := v.expr(rc.Args[0], env)
	hiV := v.expr(rc.Args[1], env)
	if env.dead {
		return
	}
	cTerm := fmt.Sprintf("#c%p", d)
	hTerm := fmt.Sprintf("#h%p", d)
	env.project(cTerm)
	env.project(hTerm)
	env.bindTerm(hTerm, hiV, v.tmp())
	env.bindTerm(cTerm, lo, v.tmp())
	v.mutated(env)
	cV := func(e *vEnv) aval { return aval{r: e.get(cTerm), sym: cTerm} }
	hV := func(e *vEnv) aval { return aval{r: e.get(hTerm), sym: hTerm} }
	entry := env.clone()
	iterate := func(head *vEnv) (back, exit *vEnv) {
		s := head.clone()
		f := head.clone()
		if incl {
			v.assumeLE(s, cV(s), hV(s), 0)
			v.assumeLE(f, hV(f), cV(f), 1)
		} else {
			v.assumeLE(s, cV(s), hV(s), 1)
			v.assumeLE(f, hV(f), cV(f), 0)
		}
		lf := v.enterLoop()
		v.pushScope()
		v.declare(d.Var)
		v.bindInt(s, d.Var, cV(s))
		if parUnsafe {
			v.noShared++
			v.havocCall(s, nil)
			v.sharedLenChange(s, "", false)
		}
		v.block(d.Body, s)
		if parUnsafe {
			v.noShared--
		}
		v.popScope(s)
		v.loops = v.loops[:len(v.loops)-1]
		back = vJoin(s, lf.cont)
		back.shift(cTerm, 1)
		return back, vJoin(f, lf.brk)
	}
	out := v.loopFix(entry, iterate)
	out.project(cTerm)
	out.project(hTerm)
	*env = *out
	if parUnsafe {
		v.havocCall(env, nil)
		v.sharedLenChange(env, "", false)
	}
	v.mutated(env)
}

// ---- try / catch / finally ----

func (v *staticVerifier) tryStmt(d *TryStmt, env *vEnv) {
	pre := env.clone()
	if d.HasFinallyClause() {
		v.finallies = append(v.finallies, d.Finally)
	}
	// Any state reached inside the try body may be the one an exception
	// leaves for the catch block.
	v.tries = append(v.tries, pre.clone())
	tEnv := env.clone()
	v.block(d.Body, tEnv)
	acc := v.tries[len(v.tries)-1]
	v.tries = v.tries[:len(v.tries)-1]
	for _, n := range declNames(d.Body) {
		v.havocName(acc, n) // out of scope in the catch block
	}
	exc := vJoin(acc, pre)
	result := tEnv
	if d.HasCatchClause() {
		cEnv := exc.clone()
		v.pushScope()
		v.declare(d.CatchVar)
		v.havocName(cEnv, d.CatchVar)
		var cAcc *vEnv
		if d.HasFinallyClause() {
			v.tries = append(v.tries, cEnv.clone())
		}
		v.stmtList(d.CatchBody, cEnv)
		if d.HasFinallyClause() {
			cAcc = v.tries[len(v.tries)-1]
			v.tries = v.tries[:len(v.tries)-1]
			for _, n := range append(declNames(d.CatchBody), d.CatchVar) {
				v.havocName(cAcc, n)
			}
			exc = vJoin(exc, cAcc)
		}
		v.popScope(cEnv)
		result = vJoin(tEnv, cEnv)
	}
	if d.HasFinallyClause() {
		v.finallies = v.finallies[:len(v.finallies)-1]
		// The finally block runs after normal completion and while an
		// exception (or return/break) passes through; analyse it from all.
		fEnv := vJoin(result, exc)
		v.block(d.Finally, fEnv)
		if result.dead {
			*env = *deadVEnv()
			return
		}
		fin := result.clone()
		v.block(d.Finally, fin)
		*env = *fin
		return
	}
	*env = *result
}

// ---- expressions ----

// expr evaluates e for its effects and returns its abstract value (top for
// anything that is not an int). A container variable used as a whole value
// here may become shared, so it stops being fresh.
func (v *staticVerifier) expr(e Expr, env *vEnv) aval {
	if e == nil || env.dead {
		return avTop()
	}
	switch ex := e.(type) {
	case *IntLit:
		if v.isInt(ex) || v.typeOf(ex) == nil {
			return avConst(ex.Val)
		}
		return avTop()
	case *FloatLit, *StringLit, *BoolLit, *NilLit:
		return avTop()
	case *VarExpr:
		t := v.typeOf(ex)
		if t != nil && t.Kind == "int" {
			if !v.trackInt(ex.Name) {
				return avTop()
			}
			return aval{r: env.get(ex.Name), sym: ex.Name}
		}
		if ck := contKind(t); ck == 'l' || ck == 'a' {
			delete(env.fresh, ex.Name)
		} else if t == nil || !scalarKind(t.Kind) {
			delete(env.fresh, ex.Name)
		}
		return avTop()
	case *UnaryExpr:
		switch ex.Op {
		case "&":
			if ve, ok := ex.Expr.(*VarExpr); ok {
				_ = ve // a shared borrow neither modifies nor shares storage
				return avTop()
			}
			v.place(ex.Expr, env)
			return avTop()
		case "&mut":
			if _, ok := ex.Expr.(*VarExpr); ok {
				return avTop() // havocked by the call that receives it (or never tracked)
			}
			v.place(ex.Expr, env)
			return avTop()
		case "-":
			x := v.expr(ex.Expr, env)
			if !v.isInt(ex) {
				return avTop()
			}
			v.recordNeg(ex, x, env)
			return avRange(itvNeg(x.r))
		default:
			v.expr(ex.Expr, env)
			return avTop()
		}
	case *BinaryExpr:
		return v.binary(ex, env)
	case *CallExpr:
		return v.call(ex, env)
	case *IndexExpr:
		v.index(ex, env, false)
		return avTop()
	case *SliceExpr:
		v.exprObj(ex.Obj, env)
		v.expr(ex.Lo, env)
		v.expr(ex.Hi, env)
		return avTop()
	case *FieldExpr:
		v.exprObj(ex.Obj, env)
		return avTop()
	case *ListLit:
		for _, el := range ex.Elems {
			v.expr(el, env)
		}
		return avTop()
	case *TupleLit:
		for _, el := range ex.Elems {
			v.expr(el, env)
		}
		return avTop()
	case *DictLit:
		for i := range ex.Keys {
			v.expr(ex.Keys[i], env)
			v.expr(ex.Values[i], env)
		}
		return avTop()
	case *AssignExpr:
		v.assign(ex, env)
		return avTop()
	case *IfExpr:
		t, f := v.cond(ex.Cond, env)
		tv := v.block(ex.Then, t)
		fv := avTop()
		if ex.Else != nil {
			fv = v.block(ex.Else, f)
		}
		res := avTop()
		if ex.Else != nil && v.isInt(ex) {
			switch {
			case t.dead:
				res = fv
			case f.dead:
				res = tv
			default:
				res = avHull(tv, fv)
			}
		}
		*env = *vJoin(t, f)
		return res
	case *BlockExpr:
		val := v.block(ex.Stmts, env)
		if !v.isInt(ex) {
			return avTop()
		}
		return val
	case *MatchExpr:
		return v.match(ex, env)
	case *TryPropExpr:
		v.expr(ex.Expr, env)
		// `e?` may return early: a return path with an unknown value.
		if v.fn != nil && v.fn.decl != nil && len(v.fn.decl.Ensures) > 0 && v.rec {
			v.fn.rows = append(v.fn.rows, make([]int, len(v.fn.decl.Ensures)))
		}
		return avTop()
	case *FnExpr:
		v.analyzeClosure(ex.Params, ex.Body, ex)
		return avTop()
	case *SpawnExpr:
		v.analyzeClosure(nil, ex.Body, ex)
		v.havocCall(env, nil)
		return avTop()
	case *RecvExpr:
		v.expr(ex.Ch, env)
		v.havocCall(env, nil)
		return avTop()
	}
	v.havocAll(env)
	return avTop()
}

func scalarKind(k string) bool {
	switch k {
	case "int", "float", "bool", "string", "none", "void":
		return true
	}
	return false
}

// exprObj evaluates the object of a field access or slice: reading through
// a variable does not share it.
func (v *staticVerifier) exprObj(e Expr, env *vEnv) {
	if _, ok := e.(*VarExpr); ok {
		return
	}
	v.expr(e, env)
}

// place evaluates an assignable place (x, x.f, x[i], *r) without sharing
// its root.
func (v *staticVerifier) place(e Expr, env *vEnv) {
	switch p := e.(type) {
	case *VarExpr:
	case *FieldExpr:
		v.place(p.Obj, env)
	case *IndexExpr:
		v.index(p, env, false)
	case *UnaryExpr:
		if p.Op == "*" {
			v.place(p.Expr, env)
			return
		}
		v.expr(p, env)
	default:
		v.expr(p, env)
	}
}

func (v *staticVerifier) binary(ex *BinaryExpr, env *vEnv) aval {
	switch ex.Op {
	case "&&", "and", "||", "or":
		t, f := v.cond(ex, env)
		*env = *vJoin(t, f)
		return avTop()
	case "??":
		v.expr(ex.Left, env)
		alt := env.clone()
		v.expr(ex.Right, alt)
		*env = *vJoin(env, alt)
		return avTop()
	case "<-":
		v.expr(ex.Left, env)
		v.expr(ex.Right, env)
		v.havocCall(env, nil)
		return avTop()
	}
	l := v.expr(ex.Left, env)
	r := v.expr(ex.Right, env)
	if !v.isInt(ex) || env.dead {
		return avTop()
	}
	if v.mutatedBetween(ex.Right) {
		l = l.plain() // the right operand may have changed what l's symbols name
	}
	if m, ok := v.midpoint(ex, l, env); ok {
		return m
	}
	v.recordArith(ex, ex.Op, l, r, env)
	return v.arith(ex.Op, l, r)
}

// midpoint recognizes the overflow-safe midpoint a + (b - a) / k (k >= 2
// a constant, a the same int variable on both sides, b pure). When the
// state proves 0 <= a <= b, the result lies in [a, b] -- and in [a, b)
// when a < b -- so the addition cannot overflow, and the result keeps
// zone edges to a and b (binary search indexes xs[mid] with
// 0 <= lo <= mid < hi <= len(xs)). The operands were already evaluated
// (and their own obligations recorded) by the caller. The classic
// (a + b) / 2 is deliberately not matched: a + b can overflow.
func (v *staticVerifier) midpoint(ex *BinaryExpr, a aval, env *vEnv) (aval, bool) {
	if ex.Op != "+" || env.dead {
		return aval{}, false
	}
	av, ok := ex.Left.(*VarExpr)
	if !ok || !v.isInt(av) {
		return aval{}, false
	}
	div, ok := ex.Right.(*BinaryExpr)
	if !ok || div.Op != "/" {
		return aval{}, false
	}
	k, ok := div.Right.(*IntLit)
	if !ok || k.Val < 2 {
		return aval{}, false
	}
	sub, ok := div.Left.(*BinaryExpr)
	if !ok || sub.Op != "-" {
		return aval{}, false
	}
	if a2, ok := sub.Right.(*VarExpr); !ok || a2.Name != av.Name {
		return aval{}, false
	}
	if mutatedBetweenAny(sub.Left) || !v.isInt(sub.Left) {
		return aval{}, false
	}
	b := v.pureVal(sub.Left, env)
	ba, bb := env.bounds(a), env.bounds(b)
	if a.sym == "" || b.sym == "" || ba.lo < 0 || !env.proveLE(a, b, 0) {
		return aval{}, false
	}
	res := aval{r: itv{ba.lo, bb.hi}}
	res.lb = []tbound{{t: a.sym, w: a.off}} // a <= res
	strict := env.proveLE(a, b, 1)
	if strict {
		res.ub = []tbound{{t: b.sym, w: 1 - b.off}} // res + 1 <= b
		if bb.hi != vPosInf {
			res.r.hi = bb.hi - 1
		}
	} else {
		res.ub = []tbound{{t: b.sym, w: -b.off}} // res <= b
	}
	if v.rec {
		rel := "<="
		if strict {
			rel = "<"
		}
		v.recordArithResult(ex, ProofKindOverflow, true, "", &proofExplainInfo{
			interval: res.r, hasInterval: true,
			assumptions: []string{fmt.Sprintf("midpoint %s + (b - %s) / %d with 0 <= %s %s b stays in [%s, b]", av.Name, av.Name, k.Val, av.Name, rel, av.Name)},
		})
	}
	return res, true
}

// mutatedBetween reports whether evaluating e may change any variable (so
// symbolic values computed before it are stale).
// mutatedBetween reports whether evaluating e may change a variable: it
// contains an assignment, a channel operation, a statement-bearing
// expression or a call other than the len/min/max/abs builtins.
func (v *staticVerifier) mutatedBetween(e Expr) bool {
	m := false
	walkExpr(e, func(x Expr) bool {
		switch y := x.(type) {
		case *CallExpr:
			if !v.pureBuiltinCall(y) {
				m = true
			}
		case *AssignExpr, *SpawnExpr, *RecvExpr, *MatchExpr, *IfExpr, *BlockExpr:
			m = true
		case *BinaryExpr:
			if y.Op == "<-" {
				m = true
			}
		}
		return !m
	})
	return m
}

// pureBuiltinCall: ce calls len/min/max/abs (not shadowed) or x.len() on a
// list, array or string.
func (v *staticVerifier) pureBuiltinCall(ce *CallExpr) bool {
	switch fn := ce.Fn.(type) {
	case *VarExpr:
		switch fn.Name {
		case "len", "min", "max", "abs":
			return v.isBuiltin(fn.Name)
		}
	case *FieldExpr:
		if fn.Name == "len" && len(ce.Args) == 0 {
			if k := derefT(v.typeOf(fn.Obj)); k != nil && (k.Kind == "list" || k.Kind == "array" || k.Kind == "string") {
				return true
			}
		}
	}
	return false
}

func mutatedBetweenAny(e Expr) bool {
	m := false
	walkExpr(e, func(x Expr) bool {
		switch y := x.(type) {
		case *AssignExpr, *CallExpr, *SpawnExpr, *RecvExpr, *MatchExpr, *IfExpr, *BlockExpr:
			m = true
		case *BinaryExpr:
			if y.Op == "<-" {
				m = true
			}
		}
		return !m
	})
	return m
}

// arith is the abstract semantics of int operators (checked i64: an
// overflowing operation raises, so results are exact when they exist).
func (v *staticVerifier) arith(op string, l, r aval) aval {
	switch op {
	case "+":
		if r.r.isConst() {
			return l.addConst(r.r.lo)
		}
		if l.r.isConst() {
			return r.addConst(l.r.lo)
		}
		return avRange(itvAdd(l.r, r.r))
	case "-":
		if r.r.isConst() && r.r.lo != vNegInf {
			return l.addConst(-r.r.lo)
		}
		return avRange(itvSub(l.r, r.r))
	case "*":
		return avRange(itvMul(l.r, r.r))
	case "/":
		return avRange(itvDiv(l.r, r.r))
	case "%":
		res := avRange(itvMod(l.r, r.r))
		if l.r.lo >= 0 && r.r.lo > 0 {
			if r.sym != "" { // res <= sym + off - 1
				if w, ok := checkedSub64(1, r.off); ok {
					res.ub = append(res.ub, tbound{r.sym, w})
				}
			}
			if l.sym != "" { // res <= l
				if w, ok := checkedSub64(0, l.off); ok {
					res.ub = append(res.ub, tbound{l.sym, w})
				}
			}
		}
		return res
	case "&":
		res := avRange(itvAnd(l.r, r.r))
		for _, x := range []aval{l, r} {
			if x.r.lo >= 0 && x.sym != "" { // res <= x
				if w, ok := checkedSub64(0, x.off); ok {
					res.ub = append(res.ub, tbound{x.sym, w})
				}
			}
		}
		return res
	case "|", "^":
		if l.r.lo >= 0 && r.r.lo >= 0 {
			m := l.r.hi
			if r.r.hi > m {
				m = r.r.hi
			}
			return avRange(itv{0, pow2Ceil(m)})
		}
	case ">>":
		if l.r.lo >= 0 && r.r.isConst() && r.r.lo >= 0 && r.r.lo < 64 {
			s := uint(r.r.lo)
			hi := l.r.hi
			if hi != vPosInf {
				hi >>= s
			}
			return avRange(itv{l.r.lo >> s, hi})
		}
	}
	return avTop()
}

func pow2Ceil(m int64) int64 {
	if m == vPosInf || m < 0 {
		return vPosInf
	}
	p := int64(1)
	for p <= m && p > 0 {
		p <<= 1
	}
	if p <= 0 {
		return vPosInf
	}
	return p - 1
}

func itvDiv(a, b itv) itv {
	if b.lo > 0 && a.lo != vNegInf && a.hi != vPosInf && b.hi != vPosInf {
		c := []int64{a.lo / b.lo, a.lo / b.hi, a.hi / b.lo, a.hi / b.hi}
		out := itv{c[0], c[0]}
		for _, x := range c[1:] {
			if x < out.lo {
				out.lo = x
			}
			if x > out.hi {
				out.hi = x
			}
		}
		return out
	}
	if b.lo > 0 && a.lo >= 0 {
		hi := a.hi
		if hi != vPosInf {
			hi = a.hi / b.lo
		}
		return itv{0, hi}
	}
	return itvFull
}

func itvMod(a, b itv) itv {
	if b.lo <= 0 || b.hi == vPosInf {
		if b.lo > 0 && a.lo >= 0 {
			return itv{0, a.hi}
		}
		return itvFull
	}
	m := b.hi - 1
	if a.lo >= 0 {
		hi := m
		if a.hi < hi {
			hi = a.hi
		}
		return itv{0, hi}
	}
	return itv{-m, m}
}

func itvAnd(a, b itv) itv {
	switch {
	case a.lo >= 0 && b.lo >= 0:
		h := a.hi
		if b.hi < h {
			h = b.hi
		}
		return itv{0, h}
	case a.lo >= 0:
		return itv{0, a.hi}
	case b.lo >= 0:
		return itv{0, b.hi}
	}
	return itvFull
}

// ---- conditions ----

// cond evaluates a condition for its effects and returns the states in
// which it is true and false. && and || short-circuit: the right operand
// is evaluated only in the state where it runs.
func (v *staticVerifier) cond(e Expr, env *vEnv) (*vEnv, *vEnv) {
	if env.dead {
		return env.clone(), env.clone()
	}
	switch c := e.(type) {
	case *BoolLit:
		if c.Val {
			return env.clone(), deadVEnv()
		}
		return deadVEnv(), env.clone()
	case *UnaryExpr:
		if c.Op == "!" {
			t, f := v.cond(c.Expr, env)
			return f, t
		}
	case *BinaryExpr:
		switch c.Op {
		case "&&", "and":
			t1, f1 := v.cond(c.Left, env)
			t2, f2 := v.cond(c.Right, t1)
			return t2, vJoin(f1, f2)
		case "||", "or":
			t1, f1 := v.cond(c.Left, env)
			t2, f2 := v.cond(c.Right, f1)
			return vJoin(t1, t2), f2
		case "<", "<=", ">", ">=", "==", "!=":
			if v.isInt(c.Left) && v.isInt(c.Right) {
				l := v.expr(c.Left, env)
				r := v.expr(c.Right, env)
				if v.mutatedBetween(c.Right) {
					l = l.plain()
				}
				t, f := env.clone(), env.clone()
				v.assumeCmp(t, l, c.Op, r)
				v.assumeCmp(f, l, negCmp(c.Op), r)
				v.productRule(t, c, true)
				v.productRule(f, c, false)
				return t, f
			}
		}
	}
	v.expr(e, env)
	return env.clone(), env.clone()
}

func negCmp(op string) string {
	switch op {
	case "<":
		return ">="
	case "<=":
		return ">"
	case ">":
		return "<="
	case ">=":
		return "<"
	case "==":
		return "!="
	case "!=":
		return "=="
	}
	return ""
}

// assumeCmp narrows env to the states where l op r.
func (v *staticVerifier) assumeCmp(env *vEnv, l aval, op string, r aval) {
	switch op {
	case "<":
		v.assumeLE(env, l, r, 1)
	case "<=":
		v.assumeLE(env, l, r, 0)
	case ">":
		v.assumeLE(env, r, l, 1)
	case ">=":
		v.assumeLE(env, r, l, 0)
	case "==":
		v.assumeLE(env, l, r, 0)
		v.assumeLE(env, r, l, 0)
	case "!=":
		if env.proveEQ(l, r) {
			env.dead = true
			return
		}
		if l.sym != "" && r.sym != "" && l.off == r.off {
			env.addNe(l.sym, r.sym)
		}
		// Trim a constant from the end of the other side's interval.
		for _, p := range [][2]aval{{l, r}, {r, l}} {
			x, c := p[0], env.bounds(p[1])
			if !c.isConst() || x.sym == "" {
				continue
			}
			bx := env.termBounds(x.sym)
			val, ok := checkedSub64(c.lo, x.off)
			if !ok {
				continue
			}
			if bx.lo == val && val != vPosInf {
				env.meetItv(x.sym, itv{val + 1, vPosInf})
			} else if bx.hi == val && val != vNegInf {
				env.meetItv(x.sym, itv{vNegInf, val - 1})
			}
		}
	}
}

// assumeLE narrows env to the states where x + k <= y.
func (v *staticVerifier) assumeLE(env *vEnv, x, y aval, k int64) {
	if env.dead {
		return
	}
	bx, by := env.bounds(x), env.bounds(y)
	// Infeasible already?
	if bx.lo != vNegInf && by.hi != vPosInf {
		if s, ok := checkedAdd64(bx.lo, k); ok && s > by.hi {
			env.dead = true
			return
		}
	}
	if env.proveLE(y, x, 1-k) && k > 0 || (k <= 0 && env.proveLE(y, x, 1-k)) {
		// y + (1 - k) <= x  contradicts  x + k <= y
		env.dead = true
		return
	}
	// x.sym + x.off + k <= y.sym + y.off
	if x.sym != "" && y.sym != "" {
		if w, ok := checkedAdd64(x.off, k); ok {
			if w2, ok2 := checkedSub64(w, y.off); ok2 {
				env.addEdge(x.sym, y.sym, w2)
			}
		}
	}
	if x.sym != "" && by.hi != vPosInf { // x.sym <= y.hi - k - x.off
		if h, ok := checkedSub64(by.hi, k); ok {
			if h2, ok2 := checkedSub64(h, x.off); ok2 {
				env.meetItv(x.sym, itv{vNegInf, h2})
			}
		}
	}
	if y.sym != "" && bx.lo != vNegInf { // y.sym >= x.lo + k - y.off
		if l, ok := checkedAdd64(bx.lo, k); ok {
			if l2, ok2 := checkedSub64(l, y.off); ok2 {
				env.meetItv(y.sym, itv{l2, vPosInf})
			}
		}
	}
	// Symbolic bounds of x (x <= T - w) combined with a symbolic y: if
	// x has an exact lower bound term, relate it too.
	for _, b := range x.lb { // b.t + b.w <= x  and  x + k <= y  =>  b.t + (b.w + k) <= y
		if y.sym != "" {
			if w, ok := checkedAdd64(b.w, k); ok {
				if w2, ok2 := checkedSub64(w, y.off); ok2 {
					env.addEdge(b.t, y.sym, w2)
				}
			}
		}
	}
	for _, b := range y.ub { // x + k <= y and y + b.w <= b.t  =>  x.sym + (x.off + k + b.w) <= b.t
		if x.sym != "" {
			if w, ok := checkedAdd64(x.off, k); ok {
				if w2, ok2 := checkedAdd64(w, b.w); ok2 {
					env.addEdge(x.sym, b.t, w2)
				}
			}
		}
	}
}

// productRule: from x * y <= z with x, y >= 1 it follows that x <= z and
// y <= z (the usual `while i * i <= n` loop guard).
func (v *staticVerifier) productRule(env *vEnv, c *BinaryExpr, truth bool) {
	if env.dead {
		return
	}
	op := c.Op
	if !truth {
		op = negCmp(op)
	}
	var prod *BinaryExpr
	var other Expr
	switch op {
	case "<=", "<":
		prod, _ = c.Left.(*BinaryExpr)
		other = c.Right
	case ">=", ">":
		prod, _ = c.Right.(*BinaryExpr)
		other = c.Left
	default:
		return
	}
	if prod == nil || prod.Op != "*" {
		return
	}
	z := v.pureVal(other, env)
	if z.sym == "" && !z.r.isConst() {
		return
	}
	k := int64(0)
	if op == "<" || op == ">" {
		k = 1
	}
	for _, f := range []Expr{prod.Left, prod.Right} {
		g := prod.Right
		if f == prod.Right {
			g = prod.Left
		}
		fv, gv := v.pureVal(f, env), v.pureVal(g, env)
		if env.bounds(fv).lo >= 1 && env.bounds(gv).lo >= 1 {
			v.assumeLE(env, fv, z, k)
		}
	}
}

// narrowPure narrows env by a condition without evaluating it (contracts).
func (v *staticVerifier) narrowPure(e Expr, truth bool, env *vEnv) {
	switch c := e.(type) {
	case *UnaryExpr:
		if c.Op == "!" {
			v.narrowPure(c.Expr, !truth, env)
		}
	case *BinaryExpr:
		switch c.Op {
		case "&&", "and":
			if truth {
				v.narrowPure(c.Left, true, env)
				v.narrowPure(c.Right, true, env)
			}
		case "||", "or":
			if !truth {
				v.narrowPure(c.Left, false, env)
				v.narrowPure(c.Right, false, env)
			}
		case "<", "<=", ">", ">=", "==", "!=":
			if v.isInt(c.Left) && v.isInt(c.Right) {
				op := c.Op
				if !truth {
					op = negCmp(op)
				}
				v.assumeCmp(env, v.pureVal(c.Left, env), op, v.pureVal(c.Right, env))
			}
		}
	}
}

// pureVal is the abstract value of a side-effect-free int expression (in
// contracts), or top.
func (v *staticVerifier) pureVal(e Expr, env *vEnv) aval {
	switch ex := e.(type) {
	case *IntLit:
		if v.isInt(ex) {
			return avConst(ex.Val)
		}
	case *VarExpr:
		if v.isInt(ex) && v.trackInt(ex.Name) {
			return aval{r: env.get(ex.Name), sym: ex.Name}
		}
	case *UnaryExpr:
		if ex.Op == "-" && v.isInt(ex) {
			return avRange(itvNeg(v.pureVal(ex.Expr, env).r))
		}
	case *BinaryExpr:
		if v.isInt(ex) && v.isInt(ex.Left) && v.isInt(ex.Right) {
			return v.arith(ex.Op, v.pureVal(ex.Left, env), v.pureVal(ex.Right, env))
		}
	case *CallExpr:
		if n, ok := v.fixedLenCall(ex); ok {
			return avConst(n)
		}
		if n, ok := v.lenTarget(ex); ok {
			if v.trackLen(env, n) {
				// Record the container kind as call() does: a requires
				// clause such as len(a) == len(b) may be the only place
				// len(b) appears, and havocCall forgets the length of a
				// container of unknown kind after every call.
				v.noteLenKind(ex, n, env)
				return aval{r: env.get(lenTerm(n)), sym: lenTerm(n)}
			}
			return avRange(itv{0, vPosInf})
		}
	}
	return avTop()
}

// noteLenKind records the static container kind of n (the target of the
// len call ce) the first time its length is tracked.
func (v *staticVerifier) noteLenKind(ce *CallExpr, n string, env *vEnv) {
	if _, has := env.kind[n]; has {
		return
	}
	var tv Expr
	if fv, ok := ce.Fn.(*VarExpr); ok && fv.Name == "len" {
		tv = ce.Args[0]
	} else {
		tv = ce.Fn.(*FieldExpr).Obj
	}
	if k := contKind(v.typeOf(tv)); k != 0 {
		env.kind[n] = k
	}
}

// lenTarget recognises len(x) / x.len() of a list or array variable.
func (v *staticVerifier) lenTarget(ce *CallExpr) (string, bool) {
	var target Expr
	if fv, ok := ce.Fn.(*VarExpr); ok && fv.Name == "len" && len(ce.Args) == 1 && v.isBuiltin("len") {
		target = ce.Args[0]
	} else if fe, ok := ce.Fn.(*FieldExpr); ok && fe.Name == "len" && len(ce.Args) == 0 {
		target = fe.Obj
	}
	if p, ok := v.fieldPath(target); ok {
		return p, true
	}
	tv, ok := target.(*VarExpr)
	if !ok {
		return "", false
	}
	if k := contKind(v.typeOf(tv)); k != 'l' && k != 'a' {
		return "", false
	}
	return tv.Name, true
}

// condStatic: +1 provably true, -1 provably false, 0 unknown.
func (v *staticVerifier) condStatic(e Expr, env *vEnv) int {
	switch c := e.(type) {
	case *BoolLit:
		if c.Val {
			return 1
		}
		return -1
	case *UnaryExpr:
		if c.Op == "!" {
			return -v.condStatic(c.Expr, env)
		}
	case *BinaryExpr:
		switch c.Op {
		case "&&", "and":
			l := v.condStatic(c.Left, env)
			if l == -1 {
				return -1
			}
			if l == 0 {
				if v.condStatic(c.Right, env) == -1 {
					// Only safe to call it false if the right side is
					// evaluated: it is, whenever the left is true.
					return -1
				}
				return 0
			}
			sub := env.clone()
			v.narrowPure(c.Left, true, sub)
			return v.condStatic(c.Right, sub)
		case "||", "or":
			l := v.condStatic(c.Left, env)
			if l == 1 {
				return 1
			}
			sub := env.clone()
			v.narrowPure(c.Left, false, sub)
			r := v.condStatic(c.Right, sub)
			if l == -1 {
				return r
			}
			if r == 1 {
				return 1
			}
			return 0
		case "<", "<=", ">", ">=", "==", "!=":
			if !v.isInt(c.Left) || !v.isInt(c.Right) {
				return 0
			}
			l, r := v.pureVal(c.Left, env), v.pureVal(c.Right, env)
			if v.cmpHolds(env, l, c.Op, r) {
				return 1
			}
			if v.cmpHolds(env, l, negCmp(c.Op), r) {
				return -1
			}
		}
	}
	return 0
}

func (v *staticVerifier) cmpHolds(env *vEnv, l aval, op string, r aval) bool {
	switch op {
	case "<":
		return env.proveLE(l, r, 1)
	case "<=":
		return env.proveLE(l, r, 0)
	case ">":
		return env.proveLE(r, l, 1)
	case ">=":
		return env.proveLE(r, l, 0)
	case "==":
		return env.proveEQ(l, r)
	case "!=":
		return env.proveNE(l, r)
	}
	return false
}

// ---- match ----

func (v *staticVerifier) match(ex *MatchExpr, env *vEnv) aval {
	v.expr(ex.Scr, env)
	out := deadVEnv()
	res := avTop()
	first := true
	intRes := v.isInt(ex)
	for _, arm := range ex.Arms {
		a := env.clone()
		v.pushScope()
		for _, p := range arm.Patterns {
			for _, n := range patternNames(p) {
				v.declare(n)
				v.havocName(a, n)
			}
		}
		if arm.Guard != nil {
			a, _ = v.cond(arm.Guard, a)
		}
		val := v.expr(arm.Body, a)
		v.popScope(a)
		if val.symbolic() {
			val = val.plain()
		}
		if !a.dead {
			if first {
				res = val
				first = false
			} else {
				res = avHull(res, val)
			}
		}
		out = vJoin(out, a)
	}
	// A match that matches nothing raises; arms cover the rest.
	*env = *out
	if !intRes {
		return avTop()
	}
	return res
}

func patternNames(p Pattern) []string {
	var out []string
	var walk func(Pattern)
	walk = func(p Pattern) {
		switch q := p.(type) {
		case *PatVar:
			out = append(out, q.Name)
		case *PatSome:
			walk(q.Inner)
		case *PatOk:
			walk(q.Inner)
		case *PatErr:
			walk(q.Inner)
		case *PatList:
			for _, e := range q.Elems {
				walk(e)
			}
		case *PatTuple:
			for _, e := range q.Elems {
				walk(e)
			}
		case *PatStruct:
			for _, f := range q.Fields {
				if f.Pat == nil {
					out = append(out, f.Name)
				} else {
					walk(f.Pat)
				}
			}
		case *PatEnum:
			for _, e := range q.Args {
				walk(e)
			}
		}
	}
	walk(p)
	return out
}

// ---- indexing ----

// index checks one index expression: records whether it is provably in
// range, reports a provably-out-of-range access, and narrows the state by
// the fact that an access that did not raise was in range.
func (v *staticVerifier) index(ix *IndexExpr, env *vEnv, _ bool) {
	objName := ""
	if ve, ok := ix.Obj.(*VarExpr); ok {
		objName = ve.Name
	} else {
		v.expr(ix.Obj, env)
		if p, ok := v.fieldPath(ix.Obj); ok {
			objName = p
		}
	}
	ot := v.typeOf(ix.Obj)
	ck := contKind(ot)
	idx := v.expr(ix.Index, env)
	if env.dead || ck == 0 || !v.isInt(ix.Index) {
		return
	}
	var lenV aval
	known := false
	if ck == 'f' {
		if ft := derefT(ot); ft != nil && ft.Len >= 0 {
			lenV, known = avConst(int64(ft.Len)), true
		}
	} else if objName != "" && v.trackLen(env, objName) {
		lt := lenTerm(objName)
		lenV, known = aval{r: env.get(lt), sym: lt}, true
		if _, has := env.kind[objName]; !has && (ck == 'l' || ck == 'a') {
			env.kind[objName] = ck
		}
	}
	if !known {
		lenV = avRange(itv{0, vPosInf})
	}
	proven := known && env.bounds(idx).lo >= 0 && env.proveLE(idx, lenV, 1)
	if v.rec && !proven {
	}
	if v.rec {
		if v.boundsExplain[ix] == nil {
			objText := objName
			if objText == "" {
				objText = ContractExprText(ix.Obj)
			}
			info := &proofExplainInfo{
				interval: env.bounds(idx), hasInterval: true,
				lenInterval: env.bounds(lenV), hasLen: true, lenKnown: known,
				obj: objText, callee: idx.src,
			}
			if pat := v.counterForIndex(ix); pat != nil {
				info.derivation = ProofDerivLoopCounter
				info.assumptions = append(info.assumptions, pat.desc())
			}
			v.boundsExplain[ix] = info
		}
		v.noteOwner(ix)
		recordAnd(v.boundsSt, ix, proven)
		if known && !proven {
			if env.proveLE(lenV, idx, 0) {
				detail := "static index out of bounds: index is always >= the length"
				if _, ok := v.boundsViol[ix]; !ok {
					v.boundsViol[ix] = detail
				}
				v.violationAt(ix.GetSpan(), detail)
			} else if bi, bl := env.bounds(idx), env.bounds(lenV); bi.hi != vPosInf && bl.hi != vPosInf {
				if s, ok := checkedAdd64(bi.hi, bl.hi); ok && s < 0 {
					detail := "static negative index out of bounds: index is always < -length"
					if _, ok := v.boundsViol[ix]; !ok {
						v.boundsViol[ix] = detail
					}
					v.violationAt(ix.GetSpan(), detail)
				}
			}
		}
	}
	if v.snapIdx[ix] && objName != "" {
		v.recordIndexRel(ix, objName, idx, env)
	}
	// After the access, -len <= index < len.
	if known {
		v.assumeLE(env, idx, lenV, 1)
		if env.dead {
			// The access always raises: nothing after it runs.
			return
		}
	}
}

func snapTerm(ix *IndexExpr) string { return fmt.Sprintf("#ix%p", ix) }

func (v *staticVerifier) recordIndexRel(ix *IndexExpr, root string, idx aval, env *vEnv) {
	if v.rec {
		for _, a := range v.snapRoots[root] {
			if a == ix {
				continue
			}
			st := snapTerm(a)
			av := aval{r: env.get(st), sym: st}
			known := false
			if _, ok := env.iv[st]; ok {
				known = true
			} else if len(env.ed[st]) > 0 {
				known = true
			} else {
				for _, m := range env.ed {
					if _, ok := m[st]; ok {
						known = true
						break
					}
				}
			}
			if v.neqSt[ix] == nil {
				v.neqSt[ix] = map[*IndexExpr]int8{}
				v.eqSt[ix] = map[*IndexExpr]int8{}
			}
			recordAnd(v.neqSt[ix], a, known && env.proveNE(idx, av))
			recordAnd(v.eqSt[ix], a, known && env.proveEQ(idx, av))
		}
	}
	env.project(snapTerm(ix))
	env.bindTerm(snapTerm(ix), idx, v.tmp())
}

// ---- containers ----

// lenOf evaluates a container-valued expression and returns the abstract
// value of its length and whether the result is fresh storage (shared with
// nothing else).
func (v *staticVerifier) lenOf(e Expr, env *vEnv) (aval, bool) {
	unknown := avRange(itv{0, vPosInf})
	switch ex := e.(type) {
	case *ListLit:
		for _, el := range ex.Elems {
			v.expr(el, env)
		}
		return avConst(int64(len(ex.Elems))), true
	case *VarExpr:
		v.expr(ex, env) // shares it
		if vt := v.typeOf(ex); vt != nil && vt.Kind == "fixedarray" {
			return avConst(int64(vt.Len)), false
		}
		if k := contKind(v.typeOf(ex)); (k == 'l' || k == 'a') && v.trackLen(env, ex.Name) {
			lt := lenTerm(ex.Name)
			return aval{r: env.get(lt), sym: lt}, false
		}
		return unknown, false
	case *FieldExpr:
		v.expr(ex, env) // shares it
		if p, ok := v.fieldPath(ex); ok && v.trackLen(env, p) {
			lt := lenTerm(p)
			return aval{r: env.get(lt), sym: lt}, false
		}
		return unknown, false
	case *CallExpr:
		if fv, ok := ex.Fn.(*VarExpr); ok && fv.Name == "copy" && len(ex.Args) == 1 && v.isBuiltin("copy") {
			if av, ok2 := ex.Args[0].(*VarExpr); ok2 {
				if k := contKind(v.typeOf(av)); (k == 'l' || k == 'a') && v.trackLen(env, av.Name) {
					lt := lenTerm(av.Name)
					return aval{r: env.get(lt), sym: lt}, true
				}
				return unknown, true
			}
			v.expr(ex.Args[0], env)
			return unknown, true
		}
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			if mv, ok2 := fe.Obj.(*VarExpr); ok2 {
				if mt := v.typeOf(mv); mt != nil && mt.Kind == "module" && mv.Name == "array" {
					switch fe.Name {
					case "zeros":
						if len(ex.Args) == 1 && v.isInt(ex.Args[0]) {
							n := v.expr(ex.Args[0], env)
							v.mutated(env)
							return n, true
						}
					case "i64", "f64", "u8":
						if len(ex.Args) == 1 {
							if ll, ok3 := ex.Args[0].(*ListLit); ok3 {
								for _, el := range ll.Elems {
									v.expr(el, env)
								}
								return avConst(int64(len(ll.Elems))), true
							}
						}
					}
				}
			}
			// Methods that build a new container of the receiver's length.
			if rv, ok2 := fe.Obj.(*VarExpr); ok2 && (fe.Name == "map" || fe.Name == "sorted") && contKind(v.typeOf(rv)) == 'l' && v.trackLen(env, rv.Name) {
				// The result has the receiver's length, provided a callback
				// did not change the receiver meanwhile: remember the length
				// in a snapshot and check it survived the call.
				lt := lenTerm(rv.Name)
				snap := v.tmp()
				env.bindTerm(snap, aval{r: env.get(lt), sym: lt}, v.tmp())
				v.call(ex, env)
				l := unknown
				if v.trackLen(env, rv.Name) && env.proveEQ(aval{r: env.get(snap), sym: snap}, aval{r: env.get(lt), sym: lt}) {
					l = aval{r: env.get(lt), sym: lt}
				}
				env.project(snap)
				return l, true
			}
		}
	}
	v.expr(e, env)
	return unknown, false
}

// ---- assignment ----

func (v *staticVerifier) assign(ae *AssignExpr, env *vEnv) {
	switch t := ae.Target.(type) {
	case *VarExpr:
		tt := v.typeOf(t)
		if tt == nil {
			tt = v.typeOf(ae.Value) // assignment targets may carry no recorded type
		}
		if tt != nil && tt.Kind == "int" {
			var val aval
			if ae.Op == "=" {
				val = v.expr(ae.Value, env)
			} else {
				cur := aval{r: env.get(t.Name), sym: t.Name}
				if !v.trackInt(t.Name) {
					cur = avTop()
				}
				rhs := v.expr(ae.Value, env)
				val = v.arith(ae.Op[:len(ae.Op)-1], cur, rhs)
				if v.mutatedBetween(ae.Value) {
					val = avTop() // which value of x the operator reads is backend detail
				} else {
					v.recordArith(ae, ae.Op[:len(ae.Op)-1], cur, rhs, env)
				}
			}
			if env.dead {
				return
			}
			v.bindInt(env, t.Name, val)
			return
		}
		if ck := contKind(tt); (ck == 'l' || ck == 'a') && ae.Op == "=" {
			l, fresh := v.lenOf(ae.Value, env)
			if env.dead {
				return
			}
			if tt.Kind == "ref" {
				fresh = false
			}
			v.bindCont(env, t.Name, ck, l, fresh)
			return
		}
		v.expr(ae.Value, env)
		if ck := contKind(tt); ck == 'l' || ck == 'a' {
			// x += ...: modifies x in place
			if !v.isFresh(env, t.Name) {
				v.sharedLenChange(env, t.Name, false)
			}
		}
		v.havocName(env, t.Name)
		v.mutated(env)
	case *IndexExpr:
		v.expr(ae.Value, env)
		v.index(t, env, true)
		v.mutated(env)
	case *FieldExpr:
		if p, ok := v.fieldPath(t); ok && ae.Op == "=" {
			// x.f = <list>: x.f now has the value's length (storage
			// possibly shared, so never fresh).
			l, _ := v.lenOf(ae.Value, env)
			if env.dead {
				return
			}
			v.place(t.Obj, env)
			v.havocName(env, p)
			v.bindCont(env, p, contKind(v.typeOf(t)), l, false)
			v.mutated(env)
			return
		}
		v.expr(ae.Value, env)
		v.place(t.Obj, env)
		// Any other write under a struct variable (x.f += ..., x.s.g = ...,
		// x.s = ...) forgets the field lengths tracked beneath it.
		if root := rootVarOfExpr(t); root != "" {
			v.havocPaths(env, root)
		}
		v.mutated(env)
	case *UnaryExpr:
		v.expr(ae.Value, env)
		if t.Op == "*" {
			v.place(t.Expr, env)
			// Writing through a reference replaces the referent: forget
			// what we know about it under the reference's name. A scalar
			// referent (an int element, say) is no container whose length
			// anything tracks.
			rt := v.typeOf(t)
			if rt == nil {
				rt = derefT(v.typeOf(t.Expr))
			}
			if rt == nil || !scalarKind(rt.Kind) {
				if rv, ok := t.Expr.(*VarExpr); ok {
					env.project(lenTerm(rv.Name))
				}
				v.sharedLenChange(env, "", false)
			}
		}
		v.mutated(env)
	default:
		v.expr(ae.Value, env)
		v.havocAll(env)
	}
}

// ---- calls ----

// lenPreserving are container methods that never change the receiver's
// length.
var lenPreserving = map[string]bool{
	"len": true, "get": true, "set": true, "contains": true, "index": true, "first": true, "last": true,
	"sum": true, "min": true, "max": true, "join": true, "map": true, "filter": true, "reduce": true,
	"sorted": true, "reverse": true, "sort": true, "slice": true, "to_list": true, "is_empty": true,
}

// fixedLenCall returns the compile-time length when ce is len(x) /
// x.len() over a fixed-array-typed variable.
func (v *staticVerifier) fixedLenCall(ce *CallExpr) (int64, bool) {
	var target Expr
	if fv, ok := ce.Fn.(*VarExpr); ok && fv.Name == "len" && len(ce.Args) == 1 {
		target = ce.Args[0]
	} else if fe, ok := ce.Fn.(*FieldExpr); ok && fe.Name == "len" && len(ce.Args) == 0 {
		target = fe.Obj
	}
	if tv, ok := target.(*VarExpr); ok {
		if t := v.typeOf(tv); t != nil && t.Kind == "fixedarray" {
			return int64(t.Len), true
		}
		// Fallback for passes where this VarExpr node has no recorded
		// type (e.g. method receivers in cloned/speculative passes):
		// use the length only when every recorded type for this name
		// agrees on one fixed length.
		if v.chk != nil && v.chk.exprT != nil {
			length, seen, conflict := int64(-1), false, false
			for e, t := range v.chk.exprT {
				ve, isVar := e.(*VarExpr)
				if !isVar || ve.Name != tv.Name || t == nil || t.Kind != "fixedarray" {
					continue
				}
				if !seen {
					length, seen = int64(t.Len), true
				} else if int64(t.Len) != length {
					conflict = true
					break
				}
			}
			if seen && !conflict {
				return length, true
			}
		}
	}
	return 0, false
}

func (v *staticVerifier) call(ce *CallExpr, env *vEnv) aval {
	v.notePure(ce)
	if n, ok := v.fixedLenCall(ce); ok {
		return avConst(n)
	}
	// len(x) / x.len()
	if n, ok := v.lenTarget(ce); ok {
		if v.trackLen(env, n) {
			lt := lenTerm(n)
			v.noteLenKind(ce, n, env)
			return aval{r: env.get(lt), sym: lt}
		}
		return avRange(itv{0, vPosInf})
	}
	switch fn := ce.Fn.(type) {
	case *VarExpr:
		name := fn.Name
		if v.isBuiltin(name) {
			return v.builtinCall(ce, name, env)
		}
		args, mutRefs, callbacks := v.args(ce.Args, env, true)
		res := avTop()
		if decl := v.resolveTopFn(name); decl != nil {
			v.checkRequires(ce, decl, args, env)
			// The result interval follows from the callee's ensures
			// over the caller arguments (before the call havocs).
			res = v.ensuresResult(ce, decl, args, env)
		}
		_ = callbacks
		v.havocCall(env, mutRefs)
		return res
	case *FieldExpr:
		rt := v.typeOf(fn.Obj)
		dt := derefT(rt)
		kind := ""
		if dt != nil {
			kind = dt.Kind
		}
		switch kind {
		case "module":
			_, mutRefs, callbacks := v.args(ce.Args, env, false)
			if len(mutRefs) > 0 || callbacks {
				v.havocCall(env, mutRefs)
			}
			return avTop()
		case "list", "array":
			return v.containerMethod(ce, fn, kind, env)
		case "map", "set", "string", "option", "result", "tuple", "regex", "bigint", "decimal", "datetime", "rawbuf", "rawptr", "fixedarray":
			v.exprObj(fn.Obj, env)
			_, mutRefs, callbacks := v.args(ce.Args, env, false)
			if len(mutRefs) > 0 || callbacks {
				v.havocCall(env, mutRefs)
			}
			return avTop()
		}
		v.exprObj(fn.Obj, env)
		_, mutRefs, _ := v.args(ce.Args, env, true)
		v.havocCall(env, mutRefs)
		// A method may mutate its receiver in place (self.items.push).
		if root := rootVarOfExpr(fn.Obj); root != "" {
			v.havocPaths(env, root)
		}
		return avTop()
	}
	v.expr(ce.Fn, env)
	_, mutRefs, _ := v.args(ce.Args, env, true)
	v.havocCall(env, mutRefs)
	return avTop()
}

// args evaluates call arguments in order. It returns their abstract values
// (symbolic only while no later argument can have changed them), the
// variables passed as &mut, and whether a function value is passed.
func (v *staticVerifier) args(list []Expr, env *vEnv, share bool) ([]aval, []string, bool) {
	vals := make([]aval, len(list))
	var mutRefs []string
	callbacks := false
	for i, a := range list {
		if u, ok := a.(*UnaryExpr); ok && (u.Op == "&mut" || u.Op == "&") {
			if ve, ok2 := u.Expr.(*VarExpr); ok2 {
				if u.Op == "&mut" {
					mutRefs = append(mutRefs, ve.Name)
				}
				vals[i] = avTop()
				continue
			}
			// &mut x.f (or deeper): the callee may change anything under x.
			if _, isField := u.Expr.(*FieldExpr); isField && u.Op == "&mut" {
				if root := rootVarOfExpr(u.Expr); root != "" {
					v.expr(u.Expr, env)
					mutRefs = append(mutRefs, root)
					vals[i] = avTop()
					continue
				}
			}
		}
		if t := v.typeOf(a); t != nil && t.Kind == "fn" {
			callbacks = true
		}
		if !share {
			if ve, ok := a.(*VarExpr); ok && contKind(v.typeOf(ve)) != 0 {
				vals[i] = avTop()
				continue
			}
		}
		vals[i] = v.expr(a, env)
		if v.mutatedBetween(a) {
			for j := 0; j < i; j++ {
				vals[j] = vals[j].plain()
			}
		}
	}
	return vals, mutRefs, callbacks
}

// notePure records whether ce is a call of a side-effect-free builtin
// (see VerifyInfo.PureCalls); a site that is ever not one is never pure.
func (v *staticVerifier) notePure(ce *CallExpr) {
	pure := false
	switch fn := ce.Fn.(type) {
	case *VarExpr:
		switch fn.Name {
		case "len", "min", "max", "abs":
			pure = v.isBuiltin(fn.Name)
		}
	case *FieldExpr:
		if fn.Name == "len" && len(ce.Args) == 0 {
			switch k := derefT(v.typeOf(fn.Obj)); {
			case k == nil:
			case k.Kind == "list" || k.Kind == "array" || k.Kind == "string":
				pure = true
			}
		}
	}
	if !pure {
		v.pureSt[ce] = -1
	} else if v.pureSt[ce] == 0 {
		v.pureSt[ce] = 1
	}
}

func (v *staticVerifier) builtinCall(ce *CallExpr, name string, env *vEnv) aval {
	switch name {
	case "min", "max":
		if len(ce.Args) == 2 && v.isInt(ce.Args[0]) && v.isInt(ce.Args[1]) {
			a := v.expr(ce.Args[0], env)
			b := v.expr(ce.Args[1], env)
			if v.mutatedBetween(ce.Args[1]) {
				a = a.plain()
			}
			res := avTop()
			if name == "min" {
				res = avRange(itv{minI(a.r.lo, b.r.lo), minI(a.r.hi, b.r.hi)})
				for _, x := range []aval{a, b} { // res <= x
					if x.sym != "" {
						if w, ok := checkedSub64(0, x.off); ok {
							res.ub = append(res.ub, tbound{x.sym, w})
						}
					}
					res.ub = append(res.ub, x.ub...)
				}
			} else {
				res = avRange(itv{maxI(a.r.lo, b.r.lo), maxI(a.r.hi, b.r.hi)})
				for _, x := range []aval{a, b} { // x <= res
					if x.sym != "" {
						res.lb = append(res.lb, tbound{x.sym, x.off})
					}
					res.lb = append(res.lb, x.lb...)
				}
			}
			return res
		}
	case "abs":
		if len(ce.Args) == 1 && v.isInt(ce.Args[0]) {
			a := v.expr(ce.Args[0], env)
			v.recordAbs(ce, a, env)
			if a.r.lo >= 0 {
				return avRange(a.r)
			}
			n := itvNeg(a.r)
			r := a.r.hull(n)
			if r.lo < 0 {
				r.lo = 0
			}
			return avRange(r)
		}
	case "copy":
		if len(ce.Args) == 1 {
			if _, ok := ce.Args[0].(*VarExpr); ok {
				return avTop()
			}
		}
	}
	// Other built-ins do not modify the caller's variables. They may return
	// (part of) an argument, so a container argument becomes shared unless
	// the result is a scalar.
	rt := v.typeOf(ce)
	share := rt == nil || !scalarKind(rt.Kind)
	_, mutRefs, callbacks := v.args(ce.Args, env, share)
	if len(mutRefs) > 0 || callbacks {
		v.havocCall(env, mutRefs)
	}
	return avTop()
}

func minI(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func maxI(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (v *staticVerifier) containerMethod(ce *CallExpr, fe *FieldExpr, kind string, env *vEnv) aval {
	recvName := ""
	recv, isVar := fe.Obj.(*VarExpr)
	if isVar {
		recvName = recv.Name
	} else {
		v.expr(fe.Obj, env)
		// self.items.push(x): track the field path like a variable.
		if p, ok := v.fieldPath(fe.Obj); ok {
			recvName, isVar = p, true
		}
	}
	method := fe.Name
	share := !(lenPreserving[method] && method != "first" && method != "last" && method != "get")
	_, mutRefs, callbacks := v.args(ce.Args, env, true)
	_ = share
	if env.dead {
		return avTop()
	}
	if method == "split_at_mut" && isVar {
		delete(env.fresh, recvName) // the halves share its storage
	}
	if callbacks || len(mutRefs) > 0 {
		v.havocCall(env, mutRefs)
	}
	if lenPreserving[method] || method == "split_at_mut" {
		return avTop()
	}
	freshRecv := isVar && v.isFresh(env, recvName)
	switch {
	case (method == "push" || method == "append") && len(ce.Args) == 1:
		if isVar && v.trackLen(env, recvName) {
			env.shift(lenTerm(recvName), 1)
		}
		if !freshRecv {
			except := ""
			if isVar {
				except = recvName
			}
			v.sharedLenChange(env, except, true)
		}
	case method == "pop" && len(ce.Args) == 0:
		if isVar && v.trackLen(env, recvName) {
			lt := lenTerm(recvName)
			if env.termBounds(lt).lo >= 1 {
				env.shift(lt, -1)
			} else {
				tmp := v.tmp()
				env.rename(lt, tmp)
				env.addEdge(lt, tmp, 0)  // new <= old
				env.addEdge(tmp, lt, -1) // old - 1 <= new
				env.meetItv(lt, itv{0, vPosInf})
				env.project(tmp)
			}
		}
		if !freshRecv {
			except := ""
			if isVar {
				except = recvName
			}
			v.sharedLenChange(env, except, false)
		}
	default:
		if isVar {
			env.project(lenTerm(recvName))
		}
		if !freshRecv {
			v.sharedLenChange(env, "", false)
		}
	}
	v.mutated(env)
	return avTop()
}

// ---- contracts at call sites ----

func (v *staticVerifier) checkRequires(ce *CallExpr, decl *FnDecl, args []aval, env *vEnv) {
	if len(decl.Requires) == 0 || env.dead || !v.rec {
		return
	}
	if len(ce.Args) != len(decl.Params) {
		v.verifiedGap(ce, decl, "argument count does not match the parameters")
		return
	}
	sub := v.contractSubEnv(ce, decl, args, env)
	if sub == nil {
		v.verifiedGap(ce, decl, "arguments could not be mapped onto the parameters")
		return
	}
	if sub.dead {
		return
	}
	all := 1
	for i, req := range decl.Requires {
		st := v.condStaticIn(req, sub, decl)
		if st != 1 {
			all = 0
		}
		key := reqClauseKey{call: ce, idx: i}
		v.noteOwner(key)
		if _, ok := v.reqInfo[key]; !ok {
			iv, has, as := v.clauseExplain(decl, req, sub, false)
			v.reqInfo[key] = reqClauseInfo{
				decl: decl, req: req,
				explain: &proofExplainInfo{
					interval: iv, hasInterval: has, assumptions: as, callee: decl.Name,
				},
			}
		}
		if st == 1 {
			if v.reqClauseSt[key] == 0 {
				v.reqClauseSt[key] = 1
			}
		} else {
			v.reqClauseSt[key] = -1
		}
		if st == -1 {
			detail := fmt.Sprintf("static contract violation calling %s: requires '%s' fails",
				decl.Name, ContractExprText(req))
			if _, ok := v.reqViol[key]; !ok {
				v.reqViol[key] = detail
			}
			v.violationAt(ce.GetSpan(), detail)
		}
	}
	if all == 1 {
		if v.reqSt[ce] == 0 {
			v.reqSt[ce] = 1
		}
	} else {
		v.reqSt[ce] = -1
	}
}

// contractSubEnv builds the callee-parameter state for a call site
// (requires at entry, ensuresResult for the return value): each int
// parameter gets the caller's interval for the argument, each
// container parameter the caller's length facts (for a variable
// argument, or a list literal's syntactic length), and pairwise
// relations the caller proves are transferred as zone edges. Params
// the caller knows nothing about stay unconstrained. Returns nil
// when the shapes do not line up.
func (v *staticVerifier) contractSubEnv(ce *CallExpr, decl *FnDecl, args []aval, env *vEnv) *vEnv {
	if len(ce.Args) != len(decl.Params) || len(args) != len(decl.Params) {
		return nil
	}
	type mapped struct {
		caller aval
		callee string
	}
	sub := newVEnv()
	var ms []mapped
	for i, p := range decl.Params {
		a := ce.Args[i]
		pt := v.paramType(decl, i)
		if pt != nil && pt.Kind == "int" && v.isInt(a) {
			sub.meetItv(p.Name, env.bounds(args[i]))
			if args[i].sym != "" {
				ms = append(ms, mapped{args[i], p.Name})
			}
		}
		argName := ""
		if ve, ok := a.(*VarExpr); ok {
			argName = ve.Name
		} else if fp, ok := v.fieldPath(a); ok {
			argName = fp
		}
		if argName != "" {
			if k := contKind(v.typeOf(a)); (k == 'l' || k == 'a') && contKind(pt) == k && v.trackLen(env, argName) {
				lt := lenTerm(argName)
				la := aval{r: env.get(lt), sym: lt}
				sub.meetItv(lenTerm(p.Name), env.bounds(la))
				ms = append(ms, mapped{la, lenTerm(p.Name)})
			}
		}
		if ll, ok := a.(*ListLit); ok && contKind(pt) != 0 {
			// The elements were evaluated as arguments already;
			// a call that is reached has this length.
			n := int64(len(ll.Elems))
			sub.meetItv(lenTerm(p.Name), itvConst(n))
			ms = append(ms, mapped{avConst(n), lenTerm(p.Name)})
		}
	}
	for i := range ms {
		for j := range ms {
			if i == j || ms[i].callee == ms[j].callee {
				continue
			}
			for _, k := range []int64{1, 0} {
				if env.proveLE(ms[i].caller, ms[j].caller, k) {
					sub.addEdge(ms[i].callee, ms[j].callee, k)
					break
				}
			}
			if env.proveNE(ms[i].caller, ms[j].caller) {
				sub.addNe(ms[i].callee, ms[j].callee)
			}
		}
	}
	return sub
}

// ensuresResult derives the call's result interval from the callee's
// ensures clauses: a call that returns normally has satisfied them
// (a violated ensures throws, so caller continuation implies them),
// narrowed over the caller intervals from contractSubEnv. Only pure
// clauses over int parameters and result propagate (see
// clausePropagable); clauses mentioning len(...) or a parameter the
// callee body assigns are skipped, because the callee may have
// changed what they denote between entry and return. The returned
// value is a plain interval (no symbolic term leaks into the caller
// env), tagged with src = the callee for explanations. avTop when
// nothing sound can be derived.
func (v *staticVerifier) ensuresResult(ce *CallExpr, decl *FnDecl, args []aval, env *vEnv) aval {
	if decl == nil || decl.Body == nil || decl.Extern || decl.Memo ||
		len(decl.Ensures) == 0 || len(ce.Args) != len(decl.Params) || env.dead {
		return avTop()
	}
	if rt := v.typeOf(ce); rt == nil || rt.Kind != "int" {
		return avTop()
	}
	for i := range decl.Ensures {
		if _, bad := v.ensViol[ensClauseKey{decl: decl, idx: i}]; bad {
			return avTop() // the call never returns normally on this path
		}
	}
	sub := v.contractSubEnv(ce, decl, args, env)
	if sub == nil || sub.dead {
		return avTop()
	}
	mutated := v.mutatedParams(decl)
	applied := false
	for _, ens := range decl.Ensures {
		if !v.clausePropagable(decl, ens, mutated) {
			continue
		}
		v.narrowPureIn(ens, sub, decl)
		applied = true
		if sub.dead {
			return avTop()
		}
	}
	if !applied {
		return avTop()
	}
	res := sub.bounds(aval{r: sub.get("result"), sym: "result"})
	if res == itvFull {
		return avTop()
	}
	return aval{r: res, src: decl.Name}
}

// narrowPureIn narrows sub by e holding, with e's names read as the
// callee's parameters (see condStaticIn).
func (v *staticVerifier) narrowPureIn(e Expr, sub *vEnv, decl *FnDecl) {
	saved := v.scopes
	v.scopes = []map[string]bool{{}}
	for _, p := range decl.Params {
		v.scopes[0][p.Name] = true
	}
	v.narrowPure(e, true, sub)
	v.scopes = saved
}

// clausePropagable reports whether assuming clause e (an ensures of
// decl) in the caller is sound: every name is a parameter or result,
// calls are min/max/abs only (len() is excluded -- the callee may
// have grown or shrunk a container before returning), and no name is
// a parameter the callee body assigns (ensures sees the value at
// return, not at entry).
func (v *staticVerifier) clausePropagable(decl *FnDecl, e Expr, mutated map[string]bool) bool {
	allowed := map[string]bool{"result": true}
	for _, p := range decl.Params {
		if !mutated[p.Name] {
			allowed[p.Name] = true
		}
	}
	var rec func(Expr) bool
	rec = func(x Expr) bool {
		switch y := x.(type) {
		case *VarExpr:
			return allowed[y.Name]
		case *IntLit, *BoolLit:
			return true
		case *UnaryExpr:
			return (y.Op == "-" || y.Op == "!") && rec(y.Expr)
		case *BinaryExpr:
			return rec(y.Left) && rec(y.Right)
		case *CallExpr:
			if v.isLenCall(y) || !v.pureBuiltinCall(y) {
				return false
			}
			if fe, ok := y.Fn.(*FieldExpr); ok && !rec(fe.Obj) {
				return false
			}
			for _, a := range y.Args {
				if !rec(a) {
					return false
				}
			}
			return true
		}
		return false
	}
	return rec(e)
}

func (v *staticVerifier) isLenCall(ce *CallExpr) bool {
	switch fn := ce.Fn.(type) {
	case *VarExpr:
		return fn.Name == "len"
	case *FieldExpr:
		return fn.Name == "len"
	}
	return false
}

// mutatedParams returns the parameters decl's body may assign or
// pass by &mut (including from nested bodies, which capture them).
func (v *staticVerifier) mutatedParams(decl *FnDecl) map[string]bool {
	out := map[string]bool{}
	if decl == nil {
		return out
	}
	(&AstWalker{IntoFns: true, VisitE: func(e Expr) bool {
		switch y := e.(type) {
		case *AssignExpr:
			if ve, ok := y.Target.(*VarExpr); ok {
				out[ve.Name] = true
			}
		case *UnaryExpr:
			if y.Op == "&mut" {
				if ve, ok := y.Expr.(*VarExpr); ok {
					out[ve.Name] = true
				}
			}
		}
		return true
	}}).Stmts(decl.Body)
	return out
}

// clauseExplain snapshots, for a contract clause, the interval of
// the first mentioned parameter (or result) with facts in env, plus
// one assumption string per mentioned name that has facts.
func (v *staticVerifier) clauseExplain(decl *FnDecl, clause Expr, env *vEnv, includeResult bool) (itv, bool, []string) {
	mentioned := map[string]bool{}
	walkExprNames(clause, func(n string) { mentioned[n] = true })
	var first itv
	has := false
	var as []string
	add := func(label string, iv itv) {
		if iv == itvFull {
			return
		}
		as = append(as, fmt.Sprintf("%s in %s", label, proofIntervalString(iv)))
		if !has {
			first, has = iv, true
		}
	}
	for i, p := range decl.Params {
		if !mentioned[p.Name] {
			continue
		}
		pt := v.paramType(decl, i)
		switch {
		case pt != nil && pt.Kind == "int":
			add(p.Name, env.bounds(aval{r: env.get(p.Name), sym: p.Name}))
		case contKind(pt) == 'l' || contKind(pt) == 'a' || contKind(pt) == 'f':
			add("len("+p.Name+")", env.bounds(aval{r: env.get(lenTerm(p.Name)), sym: lenTerm(p.Name)}))
		}
	}
	if includeResult && mentioned["result"] {
		add("result", env.bounds(aval{r: env.get("result"), sym: "result"}))
	}
	return first, has, as
}

// condStaticIn evaluates a callee's contract in a state over its params;
// names other than the params are unknown there.
func (v *staticVerifier) condStaticIn(e Expr, sub *vEnv, decl *FnDecl) int {
	saved := v.scopes
	v.scopes = []map[string]bool{{}}
	for _, p := range decl.Params {
		v.scopes[0][p.Name] = true
	}
	defer func() { v.scopes = saved }()
	return v.condStatic(e, sub)
}

func (v *staticVerifier) paramType(decl *FnDecl, i int) *VType {
	if v.chk == nil {
		return nil
	}
	if fi := v.chk.fnInfos[decl]; fi != nil && fi.sig != nil && i < len(fi.sig.Params) {
		return fi.sig.Params[i]
	}
	return nil
}

// rootVarOfExpr returns the variable at the root of a field/index chain
// (x for x.f, x.f.g, x.f[i]), or "".
func rootVarOfExpr(e Expr) string {
	for {
		switch x := e.(type) {
		case *VarExpr:
			return x.Name
		case *FieldExpr:
			e = x.Obj
		case *IndexExpr:
			e = x.Obj
		default:
			return ""
		}
	}
}
