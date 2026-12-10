// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"math"
	"strings"
)

// VerifyInfo stores facts proved by the static contract & bounds verifier:
//   - ProvenBounds: array/list/fixedarray index expressions proven 0 <= idx < len
//   - ProvenEnsures: postcondition clauses statically verified at all returns
//   - ProvenRequires: call sites whose callee preconditions are statically met
//   - DisjointVars: per-expression active pairs (a != b) used by borrow checking
//   - StaticViolations: diagnostics for provably violated bounds or contracts
type VerifyInfo struct {
	ProvenBounds     map[*IndexExpr]bool
	ProvenEnsures    map[*FnDecl][]bool
	ProvenRequires   map[*CallExpr]bool
	DisjointVars     map[Expr]map[string]map[string]bool
	StaticViolations []string

	BoundsTotal    int
	BoundsProved   int
	EnsuresTotal   int
	EnsuresProved  int
	RequiresTotal  int
	RequiresProved int
}

func (v *VerifyInfo) Summary() string {
	return fmt.Sprintf("verified: %d/%d bounds proved, %d/%d requires proved, %d/%d ensures proved, %d static violation(s)",
		v.BoundsProved, v.BoundsTotal, v.RequiresProved, v.RequiresTotal, v.EnsuresProved, v.EnsuresTotal, len(v.StaticViolations))
}

type absVal struct {
	known   bool
	lo, hi  int64
	ltLenOf string // non-empty: proven < len(ltLenOf)
	leLenOf string // non-empty: proven <= len(leLenOf)
}

func absTop() absVal {
	return absVal{lo: math.MinInt64, hi: math.MaxInt64}
}

func absConst(n int64) absVal {
	return absVal{known: true, lo: n, hi: n}
}

func absRange(lo, hi int64) absVal {
	if lo > hi {
		return absTop()
	}
	return absVal{known: true, lo: lo, hi: hi}
}

func absJoin(a, b absVal) absVal {
	if !a.known && !b.known {
		out := absTop()
		if a.ltLenOf != "" && a.ltLenOf == b.ltLenOf {
			out.ltLenOf = a.ltLenOf
		}
		if a.leLenOf != "" && a.leLenOf == b.leLenOf {
			out.leLenOf = a.leLenOf
		}
		return out
	}
	lo := int64(math.MinInt64)
	hi := int64(math.MaxInt64)
	if a.known && b.known {
		lo = a.lo
		if b.lo < lo {
			lo = b.lo
		}
		hi = a.hi
		if b.hi > hi {
			hi = b.hi
		}
	}
	out := absVal{known: a.known && b.known, lo: lo, hi: hi}
	if a.ltLenOf != "" && a.ltLenOf == b.ltLenOf {
		out.ltLenOf = a.ltLenOf
	}
	if a.leLenOf != "" && a.leLenOf == b.leLenOf {
		out.leLenOf = a.leLenOf
	}
	return out
}

func absAdd(a, b absVal) absVal {
	if !a.known || !b.known {
		return absTop()
	}
	lo, ok1 := checkedAdd64(a.lo, b.lo)
	hi, ok2 := checkedAdd64(a.hi, b.hi)
	if !ok1 || !ok2 {
		return absTop()
	}
	return absRange(lo, hi)
}

func absSub(a, b absVal) absVal {
	if !a.known || !b.known {
		return absTop()
	}
	lo, ok1 := checkedSub64(a.lo, b.hi)
	hi, ok2 := checkedSub64(a.hi, b.lo)
	if !ok1 || !ok2 {
		return absTop()
	}
	out := absRange(lo, hi)
	// Subtracting a positive constant preserves strict `< len(x)` when result stays non-negative.
	if a.ltLenOf != "" && b.lo >= 0 {
		out.ltLenOf = a.ltLenOf
	}
	if a.leLenOf != "" && b.lo >= 1 {
		out.ltLenOf = a.leLenOf
	}
	return out
}

func absNeg64(a int64) (int64, bool) {
	if a == math.MinInt64 {
		return 0, false
	}
	return -a, true
}

func absMul(a, b absVal) absVal {
	if !a.known || !b.known {
		return absTop()
	}
	p1, ok1 := checkedMul64(a.lo, b.lo)
	p2, ok2 := checkedMul64(a.lo, b.hi)
	p3, ok3 := checkedMul64(a.hi, b.lo)
	p4, ok4 := checkedMul64(a.hi, b.hi)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return absTop()
	}
	lo := p1
	for _, p := range []int64{p2, p3, p4} {
		if p < lo {
			lo = p
		}
	}
	hi := p1
	for _, p := range []int64{p2, p3, p4} {
		if p > hi {
			hi = p
		}
	}
	return absRange(lo, hi)
}

type absEnv struct {
	vars map[string]absVal
	lens map[string]absVal
	neq  map[string]map[string]bool
	lt   map[string]map[string]bool
}

func newAbsEnv() *absEnv {
	return &absEnv{
		vars: map[string]absVal{},
		lens: map[string]absVal{},
		neq:  map[string]map[string]bool{},
		lt:   map[string]map[string]bool{},
	}
}

func (e *absEnv) clone() *absEnv {
	c := newAbsEnv()
	for k, v := range e.vars {
		c.vars[k] = v
	}
	for k, v := range e.lens {
		c.lens[k] = v
	}
	for k, m := range e.neq {
		nm := make(map[string]bool, len(m))
		for k2, v := range m {
			nm[k2] = v
		}
		c.neq[k] = nm
	}
	for k, m := range e.lt {
		nm := make(map[string]bool, len(m))
		for k2, v := range m {
			nm[k2] = v
		}
		c.lt[k] = nm
	}
	return c
}

func (e *absEnv) join(o *absEnv) *absEnv {
	out := newAbsEnv()
	for k, va := range e.vars {
		if vb, ok := o.vars[k]; ok {
			out.vars[k] = absJoin(va, vb)
		}
	}
	for k, la := range e.lens {
		if lb, ok := o.lens[k]; ok {
			out.lens[k] = absJoin(la, lb)
		}
	}
	for k, m := range e.neq {
		if om, ok := o.neq[k]; ok {
			for k2 := range m {
				if om[k2] {
					out.addNeq(k, k2)
				}
			}
		}
	}
	for k, m := range e.lt {
		if om, ok := o.lt[k]; ok {
			for k2 := range m {
				if om[k2] {
					out.addLt(k, k2)
				}
			}
		}
	}
	return out
}

func (e *absEnv) addNeq(a, b string) {
	if a == "" || b == "" || a == b {
		return
	}
	if e.neq[a] == nil {
		e.neq[a] = map[string]bool{}
	}
	if e.neq[b] == nil {
		e.neq[b] = map[string]bool{}
	}
	e.neq[a][b] = true
	e.neq[b][a] = true
}

func (e *absEnv) addLt(a, b string) {
	if a == "" || b == "" || a == b {
		return
	}
	if e.lt[a] == nil {
		e.lt[a] = map[string]bool{}
	}
	e.lt[a][b] = true
	e.addNeq(a, b)
}

func (e *absEnv) invalidateVar(name string) {
	delete(e.vars, name)
	delete(e.neq, name)
	for _, m := range e.neq {
		delete(m, name)
	}
	delete(e.lt, name)
	for _, m := range e.lt {
		delete(m, name)
	}
}

func (e *absEnv) invalidateLen(container string) {
	delete(e.lens, container)
	for vn, av := range e.vars {
		if av.ltLenOf == container || av.leLenOf == container {
			av.ltLenOf = ""
			av.leLenOf = ""
			e.vars[vn] = av
		}
	}
}

func (e *absEnv) snapshotNeq() map[string]map[string]bool {
	if len(e.neq) == 0 {
		return nil
	}
	out := make(map[string]map[string]bool, len(e.neq))
	for k, m := range e.neq {
		if len(m) == 0 {
			continue
		}
		cp := make(map[string]bool, len(m))
		for k2, v := range m {
			if v {
				cp[k2] = true
			}
		}
		if len(cp) > 0 {
			out[k] = cp
		}
	}
	return out
}

type staticVerifier struct {
	chk             *Checker
	info            *VerifyInfo
	curFn           *FnDecl
	ensResults      [][]bool
	unreachableCode bool
}

func runStaticVerifier(prog []Stmt, chk *Checker) *VerifyInfo {
	info := &VerifyInfo{
		ProvenBounds:   map[*IndexExpr]bool{},
		ProvenEnsures:  map[*FnDecl][]bool{},
		ProvenRequires: map[*CallExpr]bool{},
		DisjointVars:   map[Expr]map[string]map[string]bool{},
	}
	v := &staticVerifier{chk: chk, info: info}
	topEnv := newAbsEnv()
	v.verifyStmts(prog, topEnv)
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			if !d.Extern || d.Body != nil {
				v.verifyFn(d)
			}
		case *ImplDecl:
			for _, m := range d.Methods {
				v.verifyFn(m)
			}
		}
	}
	return info
}

func (v *staticVerifier) verifyFn(d *FnDecl) {
	env := newAbsEnv()
	for _, p := range d.Params {
		env.vars[p.Name] = absTop()
	}
	for _, req := range d.Requires {
		v.narrowCond(req, true, env)
	}
	savedFn, savedEns := v.curFn, v.ensResults
	v.curFn = d
	v.ensResults = nil
	v.verifyStmts(d.Body, env)
	// Also handle trailing implicit return expression statement if present
	if len(d.Ensures) > 0 && len(d.Body) > 0 {
		if es, ok := d.Body[len(d.Body)-1].(*ExprStmt); ok {
			rv := v.evalAbsPure(es.Expr, env)
			v.checkEnsuresAtReturn(es.Expr, rv, env)
		}
	}
	if len(d.Ensures) > 0 {
		proven := make([]bool, len(d.Ensures))
		if len(v.ensResults) > 0 {
			for i := range d.Ensures {
				allOK := true
				for _, r := range v.ensResults {
					if i >= len(r) || !r[i] {
						allOK = false
						break
					}
				}
				proven[i] = allOK
			}
		}
		v.info.ProvenEnsures[d] = proven
		v.info.EnsuresTotal += len(d.Ensures)
		for _, ok := range proven {
			if ok {
				v.info.EnsuresProved++
			}
		}
	}
	v.curFn = savedFn
	v.ensResults = savedEns
}

func (v *staticVerifier) checkEnsuresAtReturn(valExpr Expr, rv absVal, env *absEnv) {
	if v.curFn == nil || len(v.curFn.Ensures) == 0 {
		return
	}
	sub := env.clone()
	sub.vars["result"] = rv
	row := make([]bool, len(v.curFn.Ensures))
	for i, ens := range v.curFn.Ensures {
		st := v.evalCondStatic(ens, sub)
		if st == 1 {
			row[i] = true
		} else if st == -1 {
			pos := ens.GetSpan()
			if valExpr != nil {
				pos = valExpr.GetSpan()
			}
			v.info.StaticViolations = append(v.info.StaticViolations,
				fmt.Sprintf("%s: static contract violation in %s: ensures '%s' is false for this return path",
					pos.String(), v.curFn.Name, contractExprText(ens)))
		}
	}
	v.ensResults = append(v.ensResults, row)
}

// evalAbsPure computes the abstract value of an expression without mutating env
// or recording side-effect counters (used inside static requires/ensures evaluation).
func (v *staticVerifier) evalAbsPure(e Expr, env *absEnv) absVal {
	if e == nil {
		return absTop()
	}
	switch ex := e.(type) {
	case *IntLit:
		return absConst(ex.Val)
	case *VarExpr:
		if av, ok := env.vars[ex.Name]; ok {
			return av
		}
		return absTop()
	case *UnaryExpr:
		if ex.Op == "-" {
			iv := v.evalAbsPure(ex.Expr, env)
			if !iv.known {
				return absTop()
			}
			nlo, ok1 := absNeg64(iv.hi)
			nhi, ok2 := absNeg64(iv.lo)
			if !ok1 || !ok2 {
				return absTop()
			}
			return absRange(nlo, nhi)
		}
	case *BinaryExpr:
		lv := v.evalAbsPure(ex.Left, env)
		rv := v.evalAbsPure(ex.Right, env)
		switch ex.Op {
		case "+":
			return absAdd(lv, rv)
		case "-":
			return absSub(lv, rv)
		case "*":
			return absMul(lv, rv)
		case "/":
			if lv.known && rv.known && rv.lo > 0 && rv.hi > 0 && lv.lo >= 0 {
				return absRange(lv.lo/rv.hi, lv.hi/rv.lo)
			}
		case "%":
			if rv.known && rv.lo > 0 {
				if lv.known && lv.lo >= 0 {
					return absRange(0, rv.hi-1)
				}
				return absRange(-(rv.hi - 1), rv.hi-1)
			}
		}
	case *CallExpr:
		if cn, ok := lenCallTarget(ex); ok {
			if lt := v.containerLen(ex.Args, cn, env); lt.known {
				return lt
			}
			return absRange(0, math.MaxInt64)
		}
	case *ListLit:
		return absConst(int64(len(ex.Elems)))
	}
	return absTop()
}

func lenCallTarget(e Expr) (string, bool) {
	ce, ok := e.(*CallExpr)
	if !ok || len(ce.Args) > 1 {
		return "", false
	}
	if ve, ok := ce.Fn.(*VarExpr); ok && ve.Name == "len" && len(ce.Args) == 1 {
		if target, ok2 := ce.Args[0].(*VarExpr); ok2 {
			return target.Name, true
		}
	}
	if fe, ok := ce.Fn.(*FieldExpr); ok && fe.Name == "len" && len(ce.Args) == 0 {
		if target, ok2 := fe.Obj.(*VarExpr); ok2 {
			return target.Name, true
		}
	}
	return "", false
}

func (v *staticVerifier) evalAbs(e Expr, env *absEnv) absVal {
	if e == nil {
		return absTop()
	}
	switch ex := e.(type) {
	case *IntLit:
		return absConst(ex.Val)
	case *VarExpr:
		if av, ok := env.vars[ex.Name]; ok {
			return av
		}
		return absTop()
	case *UnaryExpr:
		if ex.Op == "-" {
			iv := v.evalAbs(ex.Expr, env)
			if !iv.known {
				return absTop()
			}
			nlo, ok1 := absNeg64(iv.hi)
			nhi, ok2 := absNeg64(iv.lo)
			if !ok1 || !ok2 {
				return absTop()
			}
			return absRange(nlo, nhi)
		}
		if ex.Op == "&" || ex.Op == "&mut" {
			v.evalExprSideEffects(ex.Expr, env)
			v.recordDisjoint(ex, env)
			return absTop()
		}
		v.evalExprSideEffects(ex.Expr, env)
	case *BinaryExpr:
		lv := v.evalAbs(ex.Left, env)
		rv := v.evalAbs(ex.Right, env)
		switch ex.Op {
		case "+":
			return absAdd(lv, rv)
		case "-":
			return absSub(lv, rv)
		case "*":
			return absMul(lv, rv)
		case "/":
			if lv.known && rv.known && rv.lo > 0 && rv.hi > 0 && lv.lo >= 0 {
				return absRange(lv.lo/rv.hi, lv.hi/rv.lo)
			}
		case "%":
			if rv.known && rv.lo > 0 {
				if lv.known && lv.lo >= 0 {
					return absRange(0, rv.hi-1)
				}
				return absRange(-(rv.hi - 1), rv.hi-1)
			}
		}
	case *CallExpr:
		if cn, ok := lenCallTarget(ex); ok {
			if lt := v.containerLen(ex.Args, cn, env); lt.known {
				return lt
			}
			return absRange(0, math.MaxInt64)
		}
		v.checkCallContractsStatic(ex, env)
	case *IndexExpr:
		v.checkIndexStatic(ex, env)
	case *SliceExpr:
		v.evalAbs(ex.Obj, env)
		v.evalAbs(ex.Lo, env)
		v.evalAbs(ex.Hi, env)
	case *FieldExpr:
		v.evalAbs(ex.Obj, env)
	case *ListLit:
		for _, el := range ex.Elems {
			v.evalAbs(el, env)
		}
		return absConst(int64(len(ex.Elems)))
	case *TupleLit:
		for _, el := range ex.Elems {
			v.evalAbs(el, env)
		}
	case *DictLit:
		for i := range ex.Keys {
			v.evalAbs(ex.Keys[i], env)
			v.evalAbs(ex.Values[i], env)
		}
	case *AssignExpr:
		v.verifyAssign(ex, env)
	case *IfExpr:
		v.evalAbs(ex.Cond, env)
		tEnv := env.clone()
		v.narrowCond(ex.Cond, true, tEnv)
		v.verifyStmts(ex.Then, tEnv)
		if ex.Else != nil {
			fEnv := env.clone()
			v.narrowCond(ex.Cond, false, fEnv)
			v.verifyStmts(ex.Else, fEnv)
			*env = *tEnv.join(fEnv)
		} else {
			*env = *tEnv.join(env)
		}
	case *BlockExpr:
		v.verifyStmts(ex.Stmts, env)
	case *MatchExpr:
		v.evalAbs(ex.Scr, env)
		for _, a := range ex.Arms {
			ae := env.clone()
			v.evalAbs(a.Guard, ae)
			v.evalAbs(a.Body, ae)
		}
	case *TryPropExpr:
		return v.evalAbs(ex.Expr, env)
	case *FnExpr:
		v.verifyFn(&FnDecl{Name: ex.Name, Params: ex.Params, Body: ex.Body})
	case *SpawnExpr:
		se := env.clone()
		v.verifyStmts(ex.Body, se)
	case *RecvExpr:
		v.evalAbs(ex.Ch, env)
	}
	return absTop()
}

func (v *staticVerifier) evalExprSideEffects(e Expr, env *absEnv) {
	v.evalAbs(e, env)
}

func (v *staticVerifier) containerLen(_ []Expr, varName string, env *absEnv) absVal {
	if lv, ok := env.lens[varName]; ok {
		return lv
	}
	return absRange(0, math.MaxInt64)
}

func (v *staticVerifier) recordDisjoint(e Expr, env *absEnv) {
	if snap := env.snapshotNeq(); len(snap) > 0 {
		v.info.DisjointVars[e] = snap
	}
}

func (v *staticVerifier) checkCallContractsStatic(ce *CallExpr, env *absEnv) {
	for _, a := range ce.Args {
		v.evalAbs(a, env)
	}
	if fe, ok := ce.Fn.(*FieldExpr); ok {
		v.evalAbs(fe.Obj, env)
		if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
			switch fe.Name {
			case "push", "append":
				if old, has := env.lens[ve.Name]; has && old.known {
					if nhi, ok3 := checkedAdd64(old.hi, 1); ok3 {
						nlo, _ := checkedAdd64(old.lo, 1)
						env.invalidateLen(ve.Name)
						env.lens[ve.Name] = absRange(nlo, nhi)
						return
					}
				}
				env.invalidateLen(ve.Name)
			case "pop", "clear", "delete", "remove", "insert", "extend":
				env.invalidateLen(ve.Name)
			}
		} else {
			env.invalidateLen("")
		}
		if fe.Name == "zeros" && len(ce.Args) == 1 {
			if ov, ok2 := fe.Obj.(*VarExpr); ok2 && ov.Name == "array" {
				// Return length tracked by caller LetStmt/AssignExpr via evalAbs
			}
		}
		return
	}
	v.evalAbs(ce.Fn, env)
	ve, ok := ce.Fn.(*VarExpr)
	if !ok {
		return
	}
	if ve.Name == "push" && len(ce.Args) >= 1 {
		if tv, ok2 := ce.Args[0].(*VarExpr); ok2 {
			env.invalidateLen(tv.Name)
		}
	}
	if v.chk == nil || v.chk.fnByName == nil {
		return
	}
	decl, ok := v.chk.fnByName[ve.Name]
	if !ok || len(decl.Requires) == 0 || len(ce.Args) != len(decl.Params) {
		return
	}
	v.info.RequiresTotal++
	sub := newAbsEnv()
	for i, prm := range decl.Params {
		sub.vars[prm.Name] = v.evalAbs(ce.Args[i], env)
	}
	// Preserve relational facts among variable arguments passed to distinct params
	for i, a := range ce.Args {
		va, okA := a.(*VarExpr)
		if !okA {
			continue
		}
		for j, b := range ce.Args {
			vb, okB := b.(*VarExpr)
			if !okB || i == j {
				continue
			}
			if env.lt[va.Name] != nil && env.lt[va.Name][vb.Name] {
				sub.addLt(decl.Params[i].Name, decl.Params[j].Name)
			} else if env.neq[va.Name] != nil && env.neq[va.Name][vb.Name] {
				sub.addNeq(decl.Params[i].Name, decl.Params[j].Name)
			}
		}
	}
	allProved := true
	for _, req := range decl.Requires {
		st := v.evalCondStatic(req, sub)
		if st != 1 {
			allProved = false
		}
		if st == -1 {
			v.info.StaticViolations = append(v.info.StaticViolations,
				fmt.Sprintf("%s: static contract violation calling %s: requires '%s' fails",
					ce.GetSpan().String(), decl.Name, contractExprText(req)))
		}
	}
	if allProved {
		v.info.ProvenRequires[ce] = true
		v.info.RequiresProved++
	}
}

func (v *staticVerifier) checkIndexStatic(ix *IndexExpr, env *absEnv) {
	v.evalAbs(ix.Obj, env)
	iv := v.evalAbs(ix.Index, env)
	v.recordDisjoint(ix, env)

	var ot *VType
	if v.chk != nil && v.chk.exprT != nil {
		ot = v.chk.exprT[ix.Obj]
		if ot != nil && ot.Kind == "ref" {
			ot = ot.Elem
		}
	}
	isSeq := ot == nil || ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "fixedarray"
	if !isSeq {
		return
	}
	if ot != nil && (ot.Kind == "map" || ot.Kind == "string" || ot.Kind == "any") {
		return
	}
	v.info.BoundsTotal++

	objName := ""
	if ve, ok := ix.Obj.(*VarExpr); ok {
		objName = ve.Name
	}
	var lenVal absVal
	hasFixedLen := ot != nil && ot.Kind == "fixedarray" && ot.Len >= 0
	if hasFixedLen {
		lenVal = absConst(int64(ot.Len))
	} else if objName != "" {
		if lv, ok := env.lens[objName]; ok {
			lenVal = lv
		}
	}

	// Prove 0 <= idx < len(obj)
	if iv.known && iv.lo >= 0 {
		proven := false
		if objName != "" && iv.ltLenOf == objName {
			proven = true
		} else if lenVal.known && iv.hi < lenVal.lo {
			proven = true
		} else if lenVal.known && lenVal.lo == lenVal.hi && iv.hi < lenVal.lo {
			proven = true
		}
		if proven {
			v.info.ProvenBounds[ix] = true
			v.info.BoundsProved++
			return
		}
	}

	// Static out-of-bounds violation detection when exact intervals refute bounds
	if iv.known && lenVal.known && lenVal.lo >= 0 {
		if iv.lo >= lenVal.hi {
			v.info.StaticViolations = append(v.info.StaticViolations,
				fmt.Sprintf("%s: static index out of bounds: index in [%d, %d] >= length [%d, %d]",
					ix.GetSpan().String(), iv.lo, iv.hi, lenVal.lo, lenVal.hi))
		} else if iv.hi < -lenVal.hi {
			v.info.StaticViolations = append(v.info.StaticViolations,
				fmt.Sprintf("%s: static negative index out of bounds: index in [%d, %d] below -%d",
					ix.GetSpan().String(), iv.lo, iv.hi, lenVal.hi))
		}
	}
}

// evalCondStatic returns +1 if cond is provably true, -1 if provably false, 0 if unknown.
func (v *staticVerifier) evalCondStatic(cond Expr, env *absEnv) int {
	if cond == nil {
		return 0
	}
	switch c := cond.(type) {
	case *BoolLit:
		if c.Val {
			return 1
		}
		return -1
	case *UnaryExpr:
		if c.Op == "!" {
			return -v.evalCondStatic(c.Expr, env)
		}
	case *BinaryExpr:
		switch c.Op {
		case "&&", "and":
			l := v.evalCondStatic(c.Left, env)
			if l == -1 {
				return -1
			}
			r := v.evalCondStatic(c.Right, env)
			if l == 1 && r == 1 {
				return 1
			}
			if r == -1 {
				return -1
			}
			return 0
		case "||", "or":
			l := v.evalCondStatic(c.Left, env)
			if l == 1 {
				return 1
			}
			r := v.evalCondStatic(c.Right, env)
			if r == 1 {
				return 1
			}
			if l == -1 && r == -1 {
				return -1
			}
			return 0
		case "==", "!=", "<", "<=", ">", ">=":
			// Symbolic check: a < b / a != b
			if lv, okL := c.Left.(*VarExpr); okL {
				if rv, okR := c.Right.(*VarExpr); okR {
					if c.Op == "<" && env.lt[lv.Name] != nil && env.lt[lv.Name][rv.Name] {
						return 1
					}
					if c.Op == ">" && env.lt[rv.Name] != nil && env.lt[rv.Name][lv.Name] {
						return 1
					}
					if c.Op == "!=" && env.neq[lv.Name] != nil && env.neq[lv.Name][rv.Name] {
						return 1
					}
				}
				if cn, okLen := lenCallTarget(c.Right); okLen && c.Op == "<" {
					if env.vars[lv.Name].ltLenOf == cn {
						return 1
					}
				}
			}
			la := v.evalAbsPure(c.Left, env)
			ra := v.evalAbsPure(c.Right, env)
			if !la.known || !ra.known {
				return 0
			}
			switch c.Op {
			case "<":
				if la.hi < ra.lo {
					return 1
				}
				if la.lo >= ra.hi {
					return -1
				}
			case "<=":
				if la.hi <= ra.lo {
					return 1
				}
				if la.lo > ra.hi {
					return -1
				}
			case ">":
				if la.lo > ra.hi {
					return 1
				}
				if la.hi <= ra.lo {
					return -1
				}
			case ">=":
				if la.lo >= ra.hi {
					return 1
				}
				if la.hi < ra.lo {
					return -1
				}
			case "==":
				if la.lo == la.hi && ra.lo == ra.hi && la.lo == ra.lo {
					return 1
				}
				if la.hi < ra.lo || ra.hi < la.lo {
					return -1
				}
			case "!=":
				if la.hi < ra.lo || ra.hi < la.lo {
					return 1
				}
				if la.lo == la.hi && ra.lo == ra.hi && la.lo == ra.lo {
					return -1
				}
			}
		}
	}
	return 0
}

func invertCmpOp(op string) string {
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

func flipCmpOp(op string) string {
	switch op {
	case "<":
		return ">"
	case "<=":
		return ">="
	case ">":
		return "<"
	case ">=":
		return "<="
	case "==":
		return "=="
	case "!=":
		return "!="
	}
	return ""
}

func (v *staticVerifier) narrowCond(cond Expr, truth bool, env *absEnv) {
	if cond == nil {
		return
	}
	switch c := cond.(type) {
	case *UnaryExpr:
		if c.Op == "!" {
			v.narrowCond(c.Expr, !truth, env)
		}
	case *BinaryExpr:
		switch c.Op {
		case "&&", "and":
			if truth {
				v.narrowCond(c.Left, true, env)
				v.narrowCond(c.Right, true, env)
			}
		case "||", "or":
			if !truth {
				v.narrowCond(c.Left, false, env)
				v.narrowCond(c.Right, false, env)
			}
		case "==", "!=", "<", "<=", ">", ">=":
			op := c.Op
			if !truth {
				op = invertCmpOp(op)
			}
			v.narrowCmp(c.Left, op, c.Right, env)
			if rev := flipCmpOp(op); rev != "" {
				v.narrowCmp(c.Right, rev, c.Left, env)
			}
		}
	}
}

func (v *staticVerifier) narrowCmp(lhs Expr, op string, rhs Expr, env *absEnv) {
	if ln, ok := lenCallTarget(lhs); ok {
		cur := v.containerLen(nil, ln, env)
		ra := v.evalAbs(rhs, env)
		env.lens[ln] = intersectOp(cur, op, ra)
		return
	}
	lv, ok := lhs.(*VarExpr)
	if !ok {
		return
	}
	name := lv.Name
	cur, hasCur := env.vars[name]
	if !hasCur {
		cur = absTop()
	}
	if rn, okLen := lenCallTarget(rhs); okLen {
		switch op {
		case "<":
			cur.ltLenOf = rn
			cur.leLenOf = rn
		case "<=":
			cur.leLenOf = rn
		}
	}
	if rv, okR := rhs.(*VarExpr); okR {
		switch op {
		case "<":
			env.addLt(name, rv.Name)
		case "!=":
			env.addNeq(name, rv.Name)
		}
	}
	ra := v.evalAbs(rhs, env)
	next := intersectOp(cur, op, ra)
	if next.ltLenOf == "" {
		next.ltLenOf = cur.ltLenOf
	}
	if next.leLenOf == "" {
		next.leLenOf = cur.leLenOf
	}
	env.vars[name] = next
}

func intersectOp(cur absVal, op string, rhs absVal) absVal {
	if !rhs.known && op != "!=" {
		return cur
	}
	lo, hi := cur.lo, cur.hi
	known := cur.known
	if !known {
		lo, hi = math.MinInt64, math.MaxInt64
	}
	switch op {
	case "<":
		if rhs.known && rhs.hi > math.MinInt64 && rhs.hi-1 < hi {
			hi = rhs.hi - 1
		}
		if rhs.known && lo > math.MinInt64 {
			known = true
		} else if rhs.known && lo == math.MinInt64 {
			known = true
		}
	case "<=":
		if rhs.known && rhs.hi < hi {
			hi = rhs.hi
		}
		if rhs.known {
			known = true
		}
	case ">":
		if rhs.known && rhs.lo < math.MaxInt64 && rhs.lo+1 > lo {
			lo = rhs.lo + 1
		}
		if rhs.known {
			known = true
		}
	case ">=":
		if rhs.known && rhs.lo > lo {
			lo = rhs.lo
		}
		if rhs.known {
			known = true
		}
	case "==":
		if rhs.known {
			if rhs.lo > lo {
				lo = rhs.lo
			}
			if rhs.hi < hi {
				hi = rhs.hi
			}
			known = true
		}
	case "!=":
		if rhs.known && rhs.lo == rhs.hi {
			if lo == rhs.lo && lo < math.MaxInt64 {
				lo++
			}
			if hi == rhs.lo && hi > math.MinInt64 {
				hi--
			}
		}
	}
	if known && lo > hi {
		return cur
	}
	out := absVal{known: known, lo: lo, hi: hi, ltLenOf: cur.ltLenOf, leLenOf: cur.leLenOf}
	return out
}

func assignedVarsInStmts(stmts []Stmt) map[string]bool {
	out := map[string]bool{}
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *AssignExpr:
			if ve, ok := ex.Target.(*VarExpr); ok {
				out[ve.Name] = true
			}
			walkE(ex.Value)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				out[d.Name] = true
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				out[d.Var] = true
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			}
		}
	}
	walkS(stmts)
	return out
}

func loopVarMonotonicNonNeg(stmts []Stmt, varName string) bool {
	valid := true
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil || !valid {
			return
		}
		switch ex := e.(type) {
		case *AssignExpr:
			if ve, ok := ex.Target.(*VarExpr); ok && ve.Name == varName {
				if ex.Op == "+=" {
					if lit, ok2 := ex.Value.(*IntLit); ok2 && lit.Val >= 0 {
						return
					}
				}
				valid = false
			}
			walkE(ex.Value)
		case *IfExpr:
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *WhileStmt:
				walkS(d.Body)
			case *ForStmt:
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			}
		}
	}
	walkS(stmts)
	return valid
}

func containerListInitLen(e Expr, env *absEnv, v *staticVerifier) (absVal, bool) {
	switch ex := e.(type) {
	case *ListLit:
		return absConst(int64(len(ex.Elems))), true
	case *CallExpr:
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			if ov, ok2 := fe.Obj.(*VarExpr); ok2 && ov.Name == "array" {
				if fe.Name == "zeros" && len(ex.Args) == 1 {
					return v.evalAbs(ex.Args[0], env), true
				}
				if (fe.Name == "i64" || fe.Name == "f64" || fe.Name == "u8") && len(ex.Args) == 1 {
					if ll, ok3 := ex.Args[0].(*ListLit); ok3 {
						return absConst(int64(len(ll.Elems))), true
					}
				}
			}
		}
	}
	return absTop(), false
}

func (v *staticVerifier) verifyAssign(ae *AssignExpr, env *absEnv) {
	rhs := v.evalAbs(ae.Value, env)
	if ve, ok := ae.Target.(*VarExpr); ok {
		if ae.Op == "=" {
			env.invalidateVar(ve.Name)
			env.vars[ve.Name] = rhs
			if lv, hasLen := containerListInitLen(ae.Value, env, v); hasLen {
				env.lens[ve.Name] = lv
			}
			return
		}
		cur, okCur := env.vars[ve.Name]
		if !okCur {
			cur = absTop()
		}
		switch ae.Op {
		case "+=":
			env.vars[ve.Name] = absAdd(cur, rhs)
		case "-=":
			env.vars[ve.Name] = absSub(cur, rhs)
		case "*=":
			env.vars[ve.Name] = absMul(cur, rhs)
		default:
			env.invalidateVar(ve.Name)
		}
		return
	}
	if ix, ok := ae.Target.(*IndexExpr); ok {
		v.checkIndexStatic(ix, env)
		return
	}
	v.evalAbs(ae.Target, env)
}

func (v *staticVerifier) verifyStmts(stmts []Stmt, env *absEnv) {
	for _, st := range stmts {
		v.verifyStmt(st, env)
	}
}

func (v *staticVerifier) verifyStmt(st Stmt, env *absEnv) {
	switch d := st.(type) {
	case *ExprStmt:
		v.evalAbs(d.Expr, env)
	case *LetStmt:
		rhs := v.evalAbs(d.Value, env)
		env.invalidateVar(d.Name)
		env.vars[d.Name] = rhs
		if lv, hasLen := containerListInitLen(d.Value, env, v); hasLen {
			env.invalidateLen(d.Name)
			env.lens[d.Name] = lv
		}
	case *LetTupleStmt:
		v.evalAbs(d.Value, env)
		for _, n := range d.Names {
			if n != "_" {
				env.invalidateVar(n)
			}
		}
	case *ReturnStmt:
		rv := v.evalAbs(d.Value, env)
		v.checkEnsuresAtReturn(d.Value, rv, env)
	case *WhileStmt:
		assigned := assignedVarsInStmts(d.Body)
		_, mutLens, _ := mutatedLenContainers(d.Body)
		bodyEnv := env.clone()
		for k := range mutLens {
			bodyEnv.invalidateLen(k)
		}
		for k := range assigned {
			if prev, ok := bodyEnv.vars[k]; ok && prev.known && prev.lo >= 0 && loopVarMonotonicNonNeg(d.Body, k) {
				bodyEnv.vars[k] = absRange(prev.lo, math.MaxInt64)
			} else {
				bodyEnv.invalidateVar(k)
			}
		}
		v.narrowCond(d.Cond, true, bodyEnv)
		v.evalAbs(d.Cond, bodyEnv)
		v.verifyStmts(d.Body, bodyEnv)
		for k := range assigned {
			env.invalidateVar(k)
		}
		for k := range mutLens {
			env.invalidateLen(k)
		}
		v.narrowCond(d.Cond, false, env)
	case *ForStmt:
		bodyEnv := env.clone()
		assigned := assignedVarsInStmts(d.Body)
		singlePush, mutLens, _ := mutatedLenContainers(d.Body)
		for k := range mutLens {
			bodyEnv.invalidateLen(k)
		}
		for k := range assigned {
			if k != d.Var {
				bodyEnv.invalidateVar(k)
			}
		}
		if rc, ok := d.Iter.(*CallExpr); ok && len(rc.Args) == 2 {
			if rv, ok2 := rc.Fn.(*VarExpr); ok2 && (rv.Name == "__range" || rv.Name == "__range_incl") {
				loV := v.evalAbs(rc.Args[0], env)
				hiV := v.evalAbs(rc.Args[1], env)
				iv := absTop()
				if loV.known && hiV.known {
					hiBound := hiV.hi
					if rv.Name == "__range" && hiBound > math.MinInt64 {
						hiBound--
					}
					if loV.lo <= hiBound {
						iv = absRange(loV.lo, hiBound)
					} else {
						iv = absRange(loV.lo, loV.lo)
					}
				} else if loV.known {
					iv = absRange(loV.lo, math.MaxInt64)
				}
				if rv.Name == "__range" {
					if ln, okLen := lenCallTarget(rc.Args[1]); okLen && !mutLens[ln] {
						iv.ltLenOf = ln
						iv.leLenOf = ln
					} else if hv, okVar := rc.Args[1].(*VarExpr); okVar {
						// Check if loop upper bound equals a known container length
						for cname, clen := range env.lens {
							if mutLens[cname] {
								continue
							}
							if nlen, okN := env.vars[hv.Name]; okN && clen.known && nlen.known && clen.lo == clen.hi && nlen.lo == nlen.hi && clen.lo == nlen.lo {
								iv.ltLenOf = cname
								iv.leLenOf = cname
								break
							}
						}
					}
				} else if rv.Name == "__range_incl" {
					if ln, okLen := lenCallTarget(rc.Args[1]); okLen && !mutLens[ln] {
						iv.leLenOf = ln
					}
				}
				bodyEnv.vars[d.Var] = iv
				v.verifyStmts(d.Body, bodyEnv)
				for k := range assigned {
					env.invalidateVar(k)
				}
				for k := range mutLens {
					if singlePush == k && rv.Name == "__range" && loV.known && loV.lo == 0 {
						if prevLen, okL := env.lens[k]; okL && prevLen.known && prevLen.lo == 0 && prevLen.hi == 0 && hiV.known && hiV.lo >= 0 {
							env.invalidateLen(k)
							env.lens[k] = hiV
							continue
						}
					}
					env.invalidateLen(k)
				}
				return
			}
		}
		v.evalAbs(d.Iter, env)
		v.verifyStmts(d.Body, bodyEnv)
		for k := range assigned {
			env.invalidateVar(k)
		}
		for k := range mutLens {
			env.invalidateLen(k)
		}
	case *BlockStmt:
		v.verifyStmts(d.Stmts, env)
	case *UnsafeStmt:
		v.verifyStmts(d.Body, env)
	case *DeferStmt:
		v.evalAbs(d.Expr, env)
	case *ThrowStmt:
		v.evalAbs(d.Value, env)
	case *YieldStmt:
		v.evalAbs(d.Value, env)
	case *TryStmt:
		te := env.clone()
		v.verifyStmts(d.Body, te)
		if d.CatchBody != nil {
			ce := env.clone()
			ce.invalidateVar(d.CatchVar)
			v.verifyStmts(d.CatchBody, ce)
		}
		if d.Finally != nil {
			v.verifyStmts(d.Finally, env.clone())
		}
		// Keep variables conservatively invalidated after try/catch
		assigned := assignedVarsInStmts(d.Body)
		for k := range assigned {
			env.invalidateVar(k)
		}
	}
}

func mutatedLenContainers(stmts []Stmt) (singlePush string, mutAll map[string]bool, hasOtherMut bool) {
	mutAll = map[string]bool{}
	var walkS func([]Stmt, bool)
	var walkE func(Expr, bool)
	walkE = func(e Expr, top bool) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *CallExpr:
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
					switch fe.Name {
					case "push", "append":
						mutAll[ve.Name] = true
						if top && singlePush == "" && !hasOtherMut {
							singlePush = ve.Name
						} else {
							hasOtherMut = true
						}
					case "pop", "clear", "delete", "remove", "insert", "extend":
						mutAll[ve.Name] = true
						hasOtherMut = true
					}
				}
			}
			for _, a := range ex.Args {
				if va, okA := a.(*VarExpr); okA {
					if _, isLen := lenCallTarget(ex); !isLen {
						mutAll[va.Name] = true
						hasOtherMut = true
					}
				}
				walkE(a, false)
			}
		case *AssignExpr:
			if ve, ok := ex.Target.(*VarExpr); ok {
				mutAll[ve.Name] = true
				hasOtherMut = true
			}
			walkE(ex.Value, false)
		case *IfExpr:
			walkE(ex.Cond, false)
			walkS(ex.Then, false)
			walkS(ex.Else, false)
		case *BlockExpr:
			walkS(ex.Stmts, false)
		}
	}
	walkS = func(list []Stmt, top bool) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr, top && len(list) == 1)
			case *WhileStmt:
				walkS(d.Body, false)
			case *ForStmt:
				walkS(d.Body, false)
			case *BlockStmt:
				walkS(d.Stmts, false)
			}
		}
	}
	walkS(stmts, true)
	if hasOtherMut {
		singlePush = ""
	}
	return singlePush, mutAll, hasOtherMut
}

func contractExprTextSimple(e Expr) string {
	return strings.TrimSpace(contractExprText(e))
}
