// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// Deep equality, ordering and printing for the value kinds the core --opt
// code generator lacks (see opt_cover.go).

// covEq is a == b for structs, lists, arrays, maps, options, results, sets
// and none: structural, element by element, like the interpreter's
// valuesEqual. Helpers are generated once per C type, with prototypes, so
// recursive types (a struct holding a list of itself) work.
func (g *optCodegen) covEq(lc, rc string, t *VType, span Span) (string, bool) {
	t = g.genLower(t)
	switch t.Kind {
	case "none", "void":
		return "true", true
	case "struct", "list", "array", "map", "option", "result", "set", "fixedarray", "iface":
	default:
		return "", false
	}
	fn := g.covEqFn(t, span)
	if fn == "" {
		return "", false
	}
	return fmt.Sprintf("%s(%s, %s)", fn, lc, rc), true
}

func (g *optCodegen) covEqFn(t *VType, span Span) string {
	cov := g.covInit()
	ct := g.cType(t, span)
	if fn, ok := cov.eqFns[ct]; ok {
		return fn
	}
	fn := fmt.Sprintf("vrt_deq_%d", len(cov.eqFns)+1)
	cov.eqFns[ct] = fn
	fmt.Fprintf(&g.fnDecls, "static bool %s(%s a, %s b);\n", fn, ct, ct)
	var w strings.Builder
	fmt.Fprintf(&w, "static bool %s(%s a, %s b) {\n", fn, ct, ct)
	switch t.Kind {
	case "struct":
		info := g.structInfos[t.Name]
		if info == nil {
			g.fail(span, "equality on %s not yet supported in --opt", t)
		}
		for _, f := range info.fieldOrder {
			fc := cIdent(f)
			fmt.Fprintf(&w, "    if (!%s) return false;\n", g.eqExpr("a."+fc, "b."+fc, info.fields[f], span))
		}
		w.WriteString("    return true;\n")
	case "list", "array", "fixedarray":
		et := optElemType(t)
		ea, eb := "a.data[i]", "b.data[i]"
		if ct == "VVec_bool" {
			ea, eb = "(a.data[i] != 0)", "(b.data[i] != 0)"
		}
		if t.Kind == "array" && t.Name == "u8" {
			et = tInt
			ea, eb = "(int64_t)a.data[i]", "(int64_t)b.data[i]"
		}
		w.WriteString("    if (a.len != b.len) return false;\n")
		fmt.Fprintf(&w, "    for (int64_t i = 0; i < a.len; i++) if (!%s) return false;\n", g.eqExpr(ea, eb, et, span))
		w.WriteString("    return true;\n")
	case "map":
		kt, vt := t.Key, t.Val
		if kt == nil || kt.Kind == "any" {
			kt = tString
		}
		if vt == nil || vt.Kind == "any" {
			vt = tInt
		}
		w.WriteString("    if (a.len != b.len) return false;\n")
		fmt.Fprintf(&w, "    for (int64_t i = 0; i < a.cap; i++) {\n        if (a.states[i] != 1) continue;\n        if (!%s_has(b, a.keys[i])) return false;\n", ct)
		fmt.Fprintf(&w, "        %s bv = %s_get(b, a.keys[i], %s);\n", g.cType(vt, span), ct, g.zeroC(vt, span))
		fmt.Fprintf(&w, "        if (!%s) return false;\n    }\n    return true;\n", g.eqExpr("a.vals[i]", "bv", vt, span))
	case "option":
		et := t.Elem
		if et == nil || et.Kind == "any" {
			et = tInt
		}
		fmt.Fprintf(&w, "    if (a.some != b.some) return false;\n    return !a.some || %s;\n", g.eqExpr("a.val", "b.val", et, span))
	case "result":
		okT, errT := t.Elem, t.Val
		if okT == nil || okT.Kind == "any" {
			okT = tInt
		}
		if errT == nil || errT.Kind == "any" {
			errT = tString
		}
		fmt.Fprintf(&w, "    if (a.ok != b.ok) return false;\n    return a.ok ? %s : %s;\n", g.eqExpr("a.ok_val", "b.ok_val", okT, span), g.eqExpr("a.err_val", "b.err_val", errT, span))
	case "iface":
		box := g.ifaceBoxOf(t, span)
		w.WriteString("    if (a.tag != b.tag) return false;\n")
		if len(box.concretes) == 0 {
			w.WriteString("    return true;\n")
		} else {
			w.WriteString("    switch (a.tag) {\n")
			for i, conc := range box.concretes {
				fmt.Fprintf(&w, "    case %d: return %s;\n", i, g.eqExpr(fmt.Sprintf("(*a.v%d)", i), fmt.Sprintf("(*b.v%d)", i), &VType{Kind: "struct", Name: conc}, span))
			}
			w.WriteString("    default: return true;\n    }\n")
		}
	case "set":
		w.WriteString("    if (a == b) return true;\n    if (!a || !b) return false;\n    if (a->items.len != b->items.len) return false;\n")
		fmt.Fprintf(&w, "    for (int64_t i = 0; i < a->items.len; i++) if (!%s_has(b, a->items.data[i])) return false;\n    return true;\n", strings.TrimSuffix(ct, "*"))
	}
	w.WriteString("}\n")
	g.copyDefs.WriteString(w.String())
	return fn
}

// covCmpFn returns the name of a three-way comparison (and its qsort-style
// "_q" wrapper) for list elements of type t, or "" when the interpreter
// cannot order such values.
func (g *optCodegen) covCmpFn(t *VType, span Span) string {
	switch t.Kind {
	case "int":
		return "vrt_cmp_i64v"
	case "float":
		return "vrt_cmp_f64v"
	case "string":
		return "vrt_cmp_strv"
	case "bool":
		return "vrt_cmp_boolv"
	}
	return ""
}

// covBinary handles the binary operators the core lacks: `in` on lists,
// strings and sets, and + on lists.
func (g *optCodegen) covBinary(ex *BinaryExpr, span Span) (string, bool) {
	switch ex.Op {
	case "in":
		rt := g.covDeref(g.typeOf(ex.Right))
		switch rt.Kind {
		case "list", "array", "string", "set":
			return g.covContains(ex.Right, ex.Left, span)
		}
	case "+":
		lt0, rt0 := g.typeOf(ex.Left), g.typeOf(ex.Right)
		lt, rt := g.covDeref(lt0), g.covDeref(rt0)
		if lt.Kind == "list" && rt.Kind == "list" {
			ct := g.cType(lt, span)
			a := g.covTmp(lt, g.covDerefCode(g.genExpr(ex.Left), lt0), span)
			b := g.covTmp(lt, g.covDerefCode(g.genExpr(ex.Right), rt0), span)
			out, i := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s_slice(%s, 0, 0, false, false);", ct, out, ct, a))
			g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) %s_push(&%s, %s.data[%s]);", i, i, b, i, ct, out, b, i))
			return out, true
		}
	case "==", "!=":
		lt, rt := g.typeOf(ex.Left), g.typeOf(ex.Right)
		if lt == nil || rt == nil {
			return "", false
		}
		_, nilL := ex.Left.(*NilLit)
		_, nilR := ex.Right.(*NilLit)
		if nilL || nilR {
			return "", false
		}
		if optCovStaticallyDistinct(g.genLower(lt), g.genLower(rt)) {
			// values of different kinds are never equal on the interpreter
			for _, e := range []Expr{ex.Left, ex.Right} {
				if !optPure(e) {
					if c := g.genExpr(e); c != "" {
						g.emit("    (void)(" + c + ");")
					}
				}
			}
			if ex.Op == "==" {
				return "false", true
			}
			return "true", true
		}
	}
	return "", false
}

// optCovStaticallyDistinct reports whether two static types can never hold
// equal values (ints and floats compare by value, so they are not distinct).
func optCovStaticallyDistinct(a, b *VType) bool {
	num := func(k string) bool { return k == "int" || k == "float" }
	simple := map[string]bool{"int": true, "float": true, "bool": true, "string": true, "list": true, "map": true, "tuple": true, "struct": true, "enum": true, "set": true}
	if !simple[a.Kind] || !simple[b.Kind] {
		return false
	}
	if num(a.Kind) && num(b.Kind) {
		return false
	}
	if a.Kind != b.Kind {
		return true
	}
	if (a.Kind == "struct" || a.Kind == "enum") && a.Name != b.Name {
		return true
	}
	return false
}

// covPrint prints the value kinds the core cannot; false leaves t to it.
func (g *optCodegen) covPrint(w *strings.Builder, code string, t *VType, span Span, quoted bool) bool {
	switch t.Kind {
	case "string":
		if quoted {
			g.covInit().quoteUni = true
		}
		return false
	case "fn":
		fmt.Fprintf(w, "    vrt_print_fn((void*)(%s).fn);\n", code)
		return true
	case "rawbuf":
		fmt.Fprintf(w, "    printf(\"<bytes %%lld>\", (long long)(%s).len);\n", code)
		return true
	case "void":
		fmt.Fprintf(w, "    fputs(\"none\", stdout);\n")
		return true
	case "iface":
		box := g.ifaceBoxOf(t, span)
		if len(box.concretes) == 0 {
			fmt.Fprintf(w, "    fputs(%s, stdout);\n", cQuote(t.Name))
			return true
		}
		tmp := g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; switch (%s.tag) { ", box.cName, tmp, code, tmp)
		for i, conc := range box.concretes {
			fmt.Fprintf(w, "case %d: v_print_S_%s(*%s.v%d); break; ", i, conc, tmp, i)
		}
		fmt.Fprintf(w, "default: fputs(\"?\", stdout); } }\n")
		return true
	case "array":
		if t.Name == "u8" {
			tmp, i := g.temp(), g.temp()
			fmt.Fprintf(w, "    { VVec_u8 %s = %s; putchar('['); for (int64_t %s = 0; %s < %s.len; %s++) { if (%s > 0) fputs(\", \", stdout); v_print_i64((int64_t)%s.data[%s]); } putchar(']'); }\n", tmp, code, i, i, tmp, i, i, tmp, i)
			return true
		}
	case "set":
		tmp, i := g.temp(), g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; putchar('{'); for (int64_t %s = 0; %s && %s < %s->items.len; %s++) { if (%s > 0) fputs(\", \", stdout);\n", g.cType(t, span), tmp, code, i, tmp, i, tmp, i, i)
		g.emitPrintValue(w, fmt.Sprintf("%s->items.data[%s]", tmp, i), t.Elem, span, true)
		fmt.Fprintf(w, "    } putchar('}'); }\n")
		return true
	}
	return false
}
