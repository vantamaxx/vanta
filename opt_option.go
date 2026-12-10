// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strconv"
	"strings"
)

// --opt support for the option semantics in option_sema.go. An option keeps
// its C representation (a {some, val} struct per element type), but behaves
// like the other backends: it prints as the value it holds, compares equal to
// that value, a list<T> / map<K, T> is accepted where list<T?> / map<K, T?>
// is expected, and a variable narrowed by the checker (`if x != none`) is read
// as its value.

// optOptEq compares two values of which at least one has option type.
func (g *optCodegen) optOptEq(left, right Expr, lt, rt *VType, span Span) string {
	ot := lt
	if ot.Kind != "option" {
		ot = rt
	}
	ct := g.cType(ot, span)
	name, done := g.optHelper("v_opteq", ct)
	if !done {
		fmt.Fprintf(&g.fnDecls, "static bool %s(%s a, %s b);\n", name, ct, ct)
		var b strings.Builder
		fmt.Fprintf(&b, "static bool %s(%s a, %s b) {\n", name, ct, ct)
		fmt.Fprintf(&b, "    if (a.some != b.some) return false;\n    if (!a.some) return true;\n")
		fmt.Fprintf(&b, "    return %s;\n}\n", g.eqExpr("a.val", "b.val", ot.Elem, span))
		g.copyDefs.WriteString(b.String())
	}
	return fmt.Sprintf("%s(%s, %s)", name, g.genExprAs(left, ot, span), g.genExprAs(right, ot, span))
}

// optHelper names a generated per-C-type helper; done reports that it was
// already emitted.
func (g *optCodegen) optHelper(prefix, ct string) (string, bool) {
	if g.optHelpers == nil {
		g.optHelpers = map[string]string{}
	}
	key := prefix + "|" + ct
	if n, ok := g.optHelpers[key]; ok {
		return n, true
	}
	n := fmt.Sprintf("%s_%d", prefix, len(g.optHelpers)+1)
	g.optHelpers[key] = n
	return n, false
}

// optNeedsLift reports whether a value of type from must be converted
// element-wise to be used as type to (T -> T? inside a list or map).
func optNeedsLift(from, to *VType) bool {
	if from == nil || to == nil {
		return false
	}
	switch to.Kind {
	case "option":
		return from.Kind != "option" && from.Kind != "none" && from.Kind != "json"
	case "list":
		return from.Kind == "list" && optNeedsLift(from.Elem, to.Elem)
	case "map":
		return from.Kind == "map" && optNeedsLift(from.Val, to.Val)
	}
	return false
}

// optLiftConv converts a list<T> / map<K, T> to list<T?> / map<K, T?>
// (recursively); ok is false when no conversion applies.
func (g *optCodegen) optLiftConv(code string, from, to *VType, span Span) (string, bool) {
	if (to.Kind != "list" && to.Kind != "map") || !optNeedsLift(from, to) {
		return "", false
	}
	fc, tc := g.cType(from, span), g.cType(to, span)
	name, done := g.optHelper("v_optlift", fc+">"+tc)
	if !done {
		fmt.Fprintf(&g.fnDecls, "static %s %s(%s v);\n", tc, name, fc)
		var b strings.Builder
		fmt.Fprintf(&b, "static %s %s(%s v) {\n    %s r = %s_new();\n", tc, name, fc, tc, tc)
		if to.Kind == "list" {
			el := g.convertC("v.data[i]", from.Elem, to.Elem, span)
			fmt.Fprintf(&b, "    for (int64_t i = 0; i < v.len; i++) %s_push(&r, %s);\n", tc, el)
		} else {
			el := g.convertC("v.vals[i]", from.Val, to.Val, span)
			fmt.Fprintf(&b, "    for (int64_t i = 0; i < v.cap; i++) if (v.states[i] == 1) %s_set(&r, v.keys[i], %s);\n", tc, el)
		}
		b.WriteString("    return r;\n}\n")
		g.copyDefs.WriteString(b.String())
	}
	return name + "(" + code + ")", true
}

// optNarrowedVar is the C expression for a use of a variable the checker
// narrowed from T? to T (nil when the use is not narrowed).
func (g *optCodegen) optNarrowedVar(ex *VarExpr, v *optVar, code string) (string, bool) {
	if g.chk == nil || g.chk.narrowUses[ex] == nil || v.typ == nil || v.typ.Kind != "option" {
		return "", false
	}
	return "(" + code + ").val", true
}

// optOptionalField compiles o?.f on an option of a struct or tuple.
func (g *optCodegen) optOptionalField(ex *FieldExpr, oc string, rt *VType, span Span) (string, bool) {
	if !ex.Optional || rt.Kind != "option" || rt.Elem == nil || (rt.Elem.Kind != "struct" && rt.Elem.Kind != "tuple") {
		return "", false
	}
	resT := g.typeOf(ex)
	if resT.Kind != "option" {
		resT = optionOf(resT)
	}
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, oc))
	var field string
	var ft *VType
	if rt.Elem.Kind == "tuple" {
		field = tmp + ".val.f" + ex.Name
		if i, err := strconv.Atoi(ex.Name); err == nil && i >= 0 && i < len(rt.Elem.Params) {
			ft = rt.Elem.Params[i]
		}
	} else {
		field = tmp + ".val." + cIdent(ex.Name)
		if info := g.structInfos[rt.Elem.Name]; info != nil {
			ft = info.fields[ex.Name]
		}
	}
	if ft == nil {
		ft = resT.Elem
	}
	rc := g.cType(resT, span)
	return fmt.Sprintf("(%s.some ? %s : (%s){.some = false})", tmp, g.convertC(field, ft, resT, span), rc), true
}

// optOptStr is str(o) / "${o}" for an option of a scalar: the value's text,
// or "none".
func (g *optCodegen) optOptStr(code string, t *VType, span Span) (string, bool) {
	if t.Kind != "option" || t.Elem == nil {
		return "", false
	}
	var val string
	tmp := g.temp()
	switch t.Elem.Kind {
	case "int":
		val = "v_i64_str(" + tmp + ".val)"
	case "float":
		val = "v_f64_str(" + tmp + ".val)"
	case "bool":
		val = "v_bool_str(" + tmp + ".val)"
	case "string":
		val = tmp + ".val"
	default:
		return "", false
	}
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(t, span), tmp, code))
	return fmt.Sprintf("(%s.some ? %s : v_str_lit(\"none\", 4))", tmp, val), true
}

// optOptionalCall compiles o?.m(args) on an option receiver: the method runs
// on the present value (args are evaluated only then); a none receiver yields
// none.
func (g *optCodegen) optOptionalCall(ex *CallExpr, fe *FieldExpr, span Span) (string, bool) {
	if !fe.Optional {
		return "", false
	}
	rt := g.typeOf(fe.Obj)
	if rt.Kind != "option" || rt.Elem == nil {
		return "", false
	}
	resT := g.typeOf(ex)
	recv := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), recv, g.genExpr(fe.Obj)))
	name := "__optrecv" + recv
	inner := &VarExpr{Name: name}
	inner.Pos = fe.Obj.GetSpan()
	nfe := &FieldExpr{Obj: inner, Name: fe.Name}
	nfe.Pos = fe.Pos
	call := &CallExpr{Fn: nfe, Args: ex.Args}
	call.Pos = ex.Pos
	g.types[inner] = rt.Elem
	if resT.Kind == "option" && resT.Elem != nil {
		g.types[call] = resT.Elem
	}
	g.pushScope()
	g.defineVar(name, &optVar{cName: recv + ".val", typ: rt.Elem})
	defer g.popScope()
	if resT.Kind != "option" || resT.Elem == nil {
		// void / dynamic result: run for effect only
		g.emit(fmt.Sprintf("    if (%s.some) {", recv))
		g.emit("    " + g.genCall(call, span) + ";")
		g.emit("    }")
		return "((void)0)", true
	}
	res := g.temp()
	rc := g.cType(resT, span)
	g.emit(fmt.Sprintf("    %s %s = (%s){.some = false};", rc, res, rc))
	g.emit(fmt.Sprintf("    if (%s.some) {", recv))
	val := g.genCall(call, span)
	g.emit(fmt.Sprintf("    %s = %s;", res, g.convertC(val, resT.Elem, resT, span)))
	g.emit("    }")
	return res, true
}
