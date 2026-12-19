// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// optRangePushFill compiles the list-initialisation idiom
//
//	for _ in lo..hi { xs.push(LIT) }      (or lo..=hi, any unused loop var)
//
// where xs is a plain list<int|float|bool> variable and LIT a numeric or
// bool literal, as one exact-size grow plus a fill loop that clang turns
// into memset/vector stores, instead of a push (with a capacity check)
// per iteration. The result is the same list: same length, same
// elements, same order; only the capacity differs (exact instead of
// doubling). lo and hi are evaluated once, in order, as in the general
// range loop. It reports false (emitting nothing) when the loop does not
// have exactly that shape.
func (g *optCodegen) optRangePushFill(d *ForStmt, lo, hi string, incl bool, span Span) bool {
	if len(d.Body) != 1 || d.Parallel {
		return false
	}
	es, ok := d.Body[0].(*ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.Expr.(*CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	for _, n := range call.ArgNames {
		if n != "" {
			return false
		}
	}
	fe, ok := call.Fn.(*FieldExpr)
	if !ok || fe.Optional || (fe.Name != "push" && fe.Name != "append") {
		return false
	}
	ve, ok := fe.Obj.(*VarExpr)
	if !ok || ve.Name == d.Var {
		return false
	}
	v := g.lookupVar(ve.Name)
	if v == nil || v.boxed || v.isMod != "" || v.isDirectFn || v.movedAway {
		return false
	}
	rt := g.refAwareType(fe.Obj)
	if rt == nil || rt.Kind != "list" || rt.Elem == nil {
		return false
	}
	switch rt.Elem.Kind {
	case "int", "float", "bool":
	default:
		return false
	}
	if !optIsScalarLiteral(call.Args[0]) {
		return false
	}
	ct := g.cType(rt, span)
	ec := g.cType(rt.Elem, span)
	if rt.Elem.Kind == "bool" {
		ec = "uint8_t"
	}
	val := g.genExprAs(call.Args[0], rt.Elem, span)
	place := g.genExpr(fe.Obj)
	loT, hiT, nT, needT, cT, kT := g.temp(), g.temp(), g.temp(), g.temp(), g.temp(), g.temp()
	cmp, extra := "<", ""
	if incl {
		cmp, extra = "<=", " + 1u"
	}
	g.emit(fmt.Sprintf("    { int64_t %s = %s; int64_t %s = %s;", loT, lo, hiT, hi))
	g.emit(fmt.Sprintf("    if (%s %s %s) {", loT, cmp, hiT))
	g.covStmtPos(d.Body[0])
	// n >= 1; for lo..=hi over the whole int64 range it wraps to 0, which,
	// like any count beyond what fits next to xs.len, cannot be allocated.
	g.emit(fmt.Sprintf("    uint64_t %s = (uint64_t)%s - (uint64_t)%s%s;", nT, hiT, loT, extra))
	g.emit(fmt.Sprintf("    if (%s == 0 || %s > (uint64_t)(INT64_MAX - %s.len)) vrt_die(\"out of memory\");", nT, nT, place))
	g.emit(fmt.Sprintf("    int64_t %s = %s.len + (int64_t)%s;", needT, place, nT))
	g.emit(fmt.Sprintf("    if (%s > %s.cap) %s_grow(&%s, %s);", needT, place, ct, place, needT))
	g.emit(fmt.Sprintf("    %s %s = (%s)(%s);", ec, cT, ec, val))
	g.emit(fmt.Sprintf("    for (int64_t %s = %s.len; %s < %s; %s++) %s.data[%s] = %s;", kT, place, kT, needT, kT, place, kT, cT))
	g.emit(fmt.Sprintf("    %s.len = %s;", place, needT))
	g.emit("    } }")
	return true
}

func optIsScalarLiteral(e Expr) bool {
	switch x := e.(type) {
	case *IntLit, *FloatLit, *BoolLit:
		return e.DynWant() == nil
	case *UnaryExpr:
		if x.Op == "-" {
			switch x.Expr.(type) {
			case *IntLit, *FloatLit:
				return e.DynWant() == nil
			}
		}
	}
	return false
}

// optCondIncrement compiles `if c { x += 1 }` (no else, x a plain int
// variable) branch-free as `x = x + (int64_t)c` with the usual overflow
// check: adding 0 when c is false never overflows, so the result and the
// error behaviour are unchanged, and a data-dependent branch inside hot
// counting loops (`for p in xs { if p { n += 1 } }`) disappears. The
// statement's error position is still recorded only when c holds.
func (g *optCodegen) optCondIncrement(ie *IfExpr) bool {
	if g.opts.Freestanding || ie.Else != nil || len(ie.Then) != 1 {
		return false
	}
	es, ok := ie.Then[0].(*ExprStmt)
	if !ok {
		return false
	}
	ae, ok := es.Expr.(*AssignExpr)
	if !ok || ae.Op != "+=" || ae.DynWant() != nil {
		return false
	}
	lit, ok := ae.Value.(*IntLit)
	if !ok || lit.Val != 1 || lit.DynWant() != nil {
		return false
	}
	tv, ok := ae.Target.(*VarExpr)
	if !ok {
		return false
	}
	v := g.lookupVar(tv.Name)
	if v == nil || v.boxed || v.isMod != "" || v.typ == nil || v.typ.Kind != "int" {
		return false
	}
	if ct := g.typeOf(ie.Cond); ct == nil || ct.Kind != "bool" {
		return false
	}
	// What the then-statement would record as its position, if anything
	// (covStmtPos emits at most one `vrt_pos = "<span>"; ` store).
	saved := g.cur
	g.cur = &strings.Builder{}
	g.covStmtPos(ie.Then[0])
	posStmt := strings.TrimSpace(g.cur.String())
	g.cur = saved
	pos := ""
	if posStmt != "" {
		if !strings.HasPrefix(posStmt, "vrt_pos = ") || !strings.HasSuffix(posStmt, ";") || strings.Count(posStmt, ";") != 1 {
			return false
		}
		pos = strings.TrimSuffix(strings.TrimPrefix(posStmt, "vrt_pos = "), ";")
	}
	cT := g.temp()
	g.emit(fmt.Sprintf("    bool %s = %s;", cT, g.genCond(ie.Cond)))
	if pos != "" {
		g.emit(fmt.Sprintf("    vrt_pos = %s ? %s : vrt_pos;", cT, pos))
	}
	g.emit(fmt.Sprintf("    %s = %s;", v.cName, g.arithC("+", v.cName, "(int64_t)("+cT+")", tInt, tInt, nil, ae.GetSpan())))
	return true
}
