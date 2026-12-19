// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// --opt coverage: builtins and language features the core code generator
// (opt_codegen.go) lacks, so that every program the interpreter runs also
// builds under --opt with identical output.
//
//   - str(x) / "${x}" of any printable type: the value's print code runs with
//     stdout redirected into a memory stream (vrt_out_redirect), so str()
//     always agrees with print. eprint() redirects to stderr the same way.
//   - type(x), exit(), join(xs, sep), sorted / sort on every comparable list,
//     list.contains / `in`, float(string), time.sleep, array.u8, printing of
//     functions and byte buffers.
//   - deep == / != on structs, lists, maps, options, results and sets
//     (opt_cover_eq.go), recursive types (opt_cover_types.go), sets
//     (opt_cover_set.go).

type optCovState struct {
	quoteUni bool              // a quoted string may be printed: Go strconv.Quote for non-ASCII
	capture  bool              // str() capture helpers are used
	fnNames  map[string]string // C function (thunk) name -> Vanta name, for printing fn values
	eqFns    map[string]string // C type -> deep-equality helper
	cmpFns   map[string]string // C type -> three-way comparison helper
	sleep    bool
	sets     map[string]string // elem C type -> set struct name
	globals  map[string]bool   // top-level variables hoisted to C globals
	hoisted  map[*LetStmt]bool // their declarations

	poly                map[string]*optCovPoly // functions specialized per call site
	nameRefs, nameCalls map[string]int
	badCall             map[string]bool
	declCount           map[string]int
	typeVars            map[*optVar][]string // locals bound to type(x): the names x may have

	ifaces    map[string]*optIfaceBox // interface name -> box type (opt_cover_iface.go)
	ifaceFrom map[string]string       // box|concrete -> boxing helper
	ifaceBusy map[string]bool         // interface method return inference in progress
}

func (g *optCodegen) covInit() *optCovState {
	if g.cov == nil {
		g.cov = &optCovState{fnNames: map[string]string{}, eqFns: map[string]string{}, cmpFns: map[string]string{}, sets: map[string]string{}, globals: map[string]bool{}, ifaces: map[string]*optIfaceBox{}, ifaceFrom: map[string]string{}, ifaceBusy: map[string]bool{}}
	}
	return g.cov
}

// covBuiltinFree reports whether name refers to the builtin (no user
// definition shadows it).
func (g *optCodegen) covBuiltinFree(name string) bool {
	v := g.lookupVar(name)
	return v == nil
}

// covGenCall handles the builtin calls and methods listed above; ok=false
// leaves the call to the core code generator.
func (g *optCodegen) covGenCall(ex *CallExpr, span Span) (string, bool) {
	g.covInit()
	if c, ok := g.covPolyCall(ex, span); ok {
		return c, true
	}
	if ve, ok := ex.Fn.(*VarExpr); ok && g.covBuiltinFree(ve.Name) {
		switch ve.Name {
		case "eprint":
			return g.covEprint(ex, span), true
		case "exit":
			code := "0"
			if len(ex.Args) > 0 {
				code = g.genExpr(ex.Args[0])
			}
			if g.opts.Freestanding {
				return "", false
			}
			return fmt.Sprintf("vrt_exit(%s)", code), true
		case "type", "typeof":
			if len(ex.Args) != 1 {
				return "", false
			}
			return g.covTypeName(ex.Args[0], span), true
		case "str", "__vanta_str":
			if len(ex.Args) != 1 || g.opts.Freestanding {
				return "", false
			}
			if _, mt := g.optMapIndexExpr(ex.Args[0]); mt != nil {
				return "", false // m[k]: an option on the interpreter, handled by the core
			}
			at := g.typeOf(ex.Args[0])
			switch at.Kind {
			case "int", "float", "bool", "string", "json":
				return "", false
			}
			if optIsSysKind(at) || optIsRawOpt(at) {
				return "", false
			}
			code := g.genExpr(ex.Args[0])
			return g.covStrOf(code, at, span), true
		case "join":
			if len(ex.Args) != 2 {
				return "", false
			}
			lt := g.covDeref(g.typeOf(ex.Args[0]))
			if lt.Kind != "list" {
				return "", false
			}
			lc := g.covDerefCode(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]))
			return g.covJoin(lc, lt, g.genExpr(ex.Args[1]), span), true
		case "sorted":
			if len(ex.Args) != 1 {
				return "", false
			}
			lt := g.covDeref(g.typeOf(ex.Args[0]))
			if lt.Kind != "list" {
				return "", false
			}
			lc := g.covDerefCode(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]))
			return g.covSorted(lc, lt, span), true
		case "push":
			return g.covPush(ex, span)
		case "sum":
			return g.covSum(ex, span)
		case "min":
			return g.covMinMax(ex, span, true)
		case "max":
			return g.covMinMax(ex, span, false)
		case "enumerate":
			return g.covEnumerate(ex, span)
		case "zip":
			return g.covZip(ex, span)
		case "range", "__range":
			return g.covRange(ex, span, false)
		case "__range_incl":
			return g.covRange(ex, span, true)
		case "float":
			if len(ex.Args) != 1 {
				return "", false
			}
			at := g.typeOf(ex.Args[0])
			switch at.Kind {
			case "string":
				return fmt.Sprintf("vrt_s2f(%s)", g.genExpr(ex.Args[0])), true
			case "bool":
				return fmt.Sprintf("((%s) ? 1.0 : 0.0)", g.genExpr(ex.Args[0])), true
			}
			return "", false
		case "contains":
			if len(ex.Args) != 2 {
				return "", false
			}
			return g.covContains(ex.Args[0], ex.Args[1], span)
		case "set":
			return g.covSetCtor(ex, span)
		case "sleep":
			if len(ex.Args) == 1 {
				return g.covSleep(ex.Args[0]), true
			}
		case "assert", "assert_eq", "assert_ne":
			if g.opts.Freestanding {
				return "", false
			}
			return g.covAssert(ve.Name, ex, span)
		}
		return "", false
	}
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return "", false
	}
	if ve, ok := fe.Obj.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.isMod != "" {
			switch {
			case v.isMod == "time" && fe.Name == "sleep" && len(ex.Args) == 1:
				return g.covSleep(ex.Args[0]), true
			case v.isMod == "os" && fe.Name == "getenv" && len(ex.Args) == 1:
				return "vrt_getenv(" + g.genExpr(ex.Args[0]) + ")", true
			case v.isMod == "array" && fe.Name == "u8" && len(ex.Args) == 1:
				return g.covArrayU8(ex.Args[0], span), true
			case v.isMod == "io" && (fe.Name == "eprint" || fe.Name == "print"):
				if fe.Name == "eprint" {
					return g.covEprint(ex, span), true
				}
			}
			return "", false
		}
	}
	rt0 := g.typeOf(fe.Obj)
	rt := g.covDeref(rt0)
	recv := func() string { return g.covDerefCode(g.genExpr(fe.Obj), rt0) }
	switch rt.Kind {
	case "list":
		switch fe.Name {
		case "sort", "sorted":
			if len(ex.Args) == 0 {
				if fe.Name == "sort" {
					return g.covSort(recv(), rt, span), true
				}
				return g.covSorted(recv(), rt, span), true
			}
		case "contains":
			if len(ex.Args) == 1 {
				return g.covContains(fe.Obj, ex.Args[0], span)
			}
		case "index_of", "index":
			if len(ex.Args) == 1 {
				return g.covIndexOf(recv(), rt, ex.Args[0], span), true
			}
		case "join":
			if len(ex.Args) == 1 && rt.Elem != nil && rt.Elem.Kind != "string" {
				return g.covJoin(recv(), rt, g.genExpr(ex.Args[0]), span), true
			}
		case "first", "last":
			if len(ex.Args) == 0 {
				return g.covFirstLast(recv(), rt, fe.Name == "first", span), true
			}
		case "reverse", "reversed":
			if len(ex.Args) == 0 {
				return g.covReversed(recv(), rt, span), true
			}
		case "to_list":
			if len(ex.Args) == 0 {
				return recv(), true
			}
		}
	case "array":
		switch fe.Name {
		case "min", "max":
			if len(ex.Args) == 0 {
				return g.covMinMaxList(recv(), fe.Obj, rt, fe.Name == "min", span)
			}
		case "to_list":
			if len(ex.Args) == 0 {
				c := g.cType(rt, span)
				lt := listOf(tInt)
				if rt.Name == "f64" {
					lt = listOf(tFloat)
				}
				lc := g.cType(lt, span)
				if c == lc {
					return fmt.Sprintf("%s_slice(%s, 0, 0, false, false)", c, recv()), true
				}
				src, dst, i := g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s_new();", c, src, recv(), lc, dst, lc))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) %s_push(&%s, (int64_t)%s.data[%s]);", i, i, src, i, lc, dst, src, i))
				return dst, true
			}
		}
	case "string":
		switch fe.Name {
		case "contains":
			if len(ex.Args) == 1 {
				return fmt.Sprintf("v_str_contains(%s, %s)", recv(), g.genExpr(ex.Args[0])), true
			}
		}
	case "set":
		return g.covSetMethod(fe, ex, rt, recv, span)
	}
	return "", false
}

func (g *optCodegen) covDeref(t *VType) *VType {
	if t != nil && t.Kind == "ref" && t.Elem != nil {
		return t.Elem
	}
	return t
}

func (g *optCodegen) covDerefCode(code string, t *VType) string {
	if t != nil && t.Kind == "ref" {
		return "(*(" + code + "))"
	}
	return code
}

// covTmp evaluates code once into a fresh C temporary.
func (g *optCodegen) covTmp(t *VType, code string, span Span) string {
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(t, span), tmp, code))
	return tmp
}

// covEprint compiles eprint(args...): exactly print's code, written to stderr.
func (g *optCodegen) covEprint(ex *CallExpr, span Span) string {
	saved := g.cur
	var b strings.Builder
	g.cur = &b
	g.genCall(&CallExpr{BaseExpr: ex.BaseExpr, Fn: &VarExpr{BaseExpr: ex.BaseExpr, Name: "print"}, Args: ex.Args}, span)
	g.cur = saved
	text := b.String()
	text = strings.Replace(text, "    VRT_PRINT_LOCK();\n", "    VRT_PRINT_LOCK(); fflush(stdout); vrt_out_redirect = stderr;\n", 1)
	text = strings.Replace(text, "    VRT_PRINT_UNLOCK();\n", "    vrt_out_redirect = NULL; VRT_PRINT_UNLOCK();\n", 1)
	g.cur.WriteString(text)
	return ""
}

// covStrOf renders a value of static type t the way print does.
func (g *optCodegen) covStrOf(code string, t *VType, span Span) string {
	g.covInit().capture = true
	tmp := code
	if !optCovSimpleC(code) {
		tmp = g.covTmp(t, code, span)
	}
	cap, res := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    VCap %s; vrt_capture_begin(&%s);", cap, cap))
	g.emitPrintValue(g.cur, tmp, t, span, false)
	g.emit(fmt.Sprintf("    VStr %s = vrt_capture_end(&%s);", res, cap))
	return res
}

// optCovSimpleC reports whether a C expression is a plain identifier (safe to
// evaluate more than once).
func optCovSimpleC(code string) bool {
	if code == "" {
		return false
	}
	for _, r := range code {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// covTypeName is type(x): the name the interpreter's typeNameOf reports.
func (g *optCodegen) covTypeName(e Expr, span Span) string {
	t := g.typeOf(e)
	lit := func(s string) string { return fmt.Sprintf("v_str_lit(%s, %d)", cQuote(s), len(s)) }
	keep := func() {
		if !optPure(e) {
			if c := g.genExpr(e); c != "" && t.Kind != "void" {
				g.emit("    (void)(" + c + ");")
			}
		}
	}
	switch t.Kind {
	case "json":
		return fmt.Sprintf("v_json_type(%s)", g.genExpr(e))
	case "option":
		c := g.genExpr(e)
		tmp := g.covTmp(t, c, span)
		return fmt.Sprintf("(%s.some ? %s : %s)", tmp, lit("option"), lit("none"))
	case "iface":
		box := g.ifaceBoxOf(t, span)
		tmp := g.covTmp(t, g.genExpr(e), span)
		expr := lit(t.Name)
		for i := len(box.concretes) - 1; i >= 0; i-- {
			expr = fmt.Sprintf("(%s.tag == %d ? %s : %s)", tmp, i, lit(box.concretes[i]), expr)
		}
		return expr
	}
	name := g.covTypeNameStatic(t)
	keep()
	return lit(name)
}

func (g *optCodegen) covTypeNameStatic(t *VType) string {
	t = g.genLower(t)
	switch t.Kind {
	case "int", "float", "bool", "string", "list", "map", "set", "tuple", "none", "result", "fn", "array", "fiber", "chan", "generator", "datetime", "regex", "bigint", "decimal":
		return t.Kind
	case "void":
		return "none"
	case "ref":
		return "ref"
	case "rawbuf":
		return "bytes"
	case "cptr":
		return "rawptr"
	case "struct", "enum":
		if g.gen != nil {
			if inst := g.gen.insts[t.Name]; inst != nil {
				if i := strings.IndexAny(inst.display, "<["); i > 0 {
					return inst.display[:i]
				}
				return inst.display
			}
		}
		return t.Name
	}
	return t.Kind
}

// covJoin joins the str() forms of a list's elements with sep.
func (g *optCodegen) covJoin(listC string, lt *VType, sepC string, span Span) string {
	if lt.Elem != nil && lt.Elem.Kind == "string" {
		return fmt.Sprintf("v_vec_str_join(%s, %s)", listC, sepC)
	}
	src := g.covTmp(lt, listC, span)
	parts, i := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    VVec_str %s = VVec_str_new();", parts))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", i, i, src, i))
	s := g.covElemStr(fmt.Sprintf("%s.data[%s]", src, i), lt.Elem, span)
	g.emit(fmt.Sprintf("    VVec_str_push(&%s, %s);", parts, s))
	g.emit("    }")
	return fmt.Sprintf("v_vec_str_join(%s, %s)", parts, sepC)
}

// covElemStr is str() of an element expression (no side effects).
func (g *optCodegen) covElemStr(code string, t *VType, span Span) string {
	switch t.Kind {
	case "int":
		return "v_i64_str(" + code + ")"
	case "float":
		return "v_f64_str(" + code + ")"
	case "bool":
		if g.cType(t, span) == "bool" {
			return "v_bool_str(" + code + ")"
		}
		return "v_bool_str((" + code + ") != 0)"
	case "string":
		return code
	}
	return g.covStrOf(code, t, span)
}

// covSort sorts the receiver's buffer in place (sort() semantics:
// the mutation is visible through every alias sharing the buffer)
// and returns the list header.
func (g *optCodegen) covSort(listC string, lt *VType, span Span) string {
	ct := g.cType(lt, span)
	el := lt.Elem
	if el == nil {
		return listC
	}
	cmp := g.covCmpFn(el, span)
	if cmp == "" {
		g.fail(span, "sort requires comparable elements (got list<%s>)", el)
	}
	out := g.temp()
	ec := g.cType(el, span)
	if ct == "VVec_bool" {
		ec = "uint8_t"
	}
	g.emit(fmt.Sprintf("    %s %s = %s;", ct, out, listC))
	g.emit("    " + covSortCall(out, ec, cmp) + ";")
	return out
}

// covSortCall sorts list header out in place. Ints use the radix sort
// (equal ints are indistinguishable, so stability is moot); floats use a
// typed copy of the stable merge sort (same order, no indirect calls);
// everything else the generic stable merge sort with a comparator.
func covSortCall(out, ec, cmp string) string {
	switch {
	case ec == "int64_t" && cmp == "vrt_cmp_i64v":
		return fmt.Sprintf("v_sort_i64(%s.data, %s.len)", out, out)
	case ec == "double" && cmp == "vrt_cmp_f64v":
		return fmt.Sprintf("vrt_msort_f64(%s.data, %s.len)", out, out)
	}
	return fmt.Sprintf("vrt_msort(%s.data, %s.len, sizeof(%s), %s_q)", out, out, ec, cmp)
}

// covSorted returns a sorted copy of a list (the receiver is not modified).
func (g *optCodegen) covSorted(listC string, lt *VType, span Span) string {
	ct := g.cType(lt, span)
	el := lt.Elem
	if el == nil {
		return listC
	}
	cmp := g.covCmpFn(el, span)
	if cmp == "" {
		g.fail(span, "sort requires comparable elements (got list<%s>)", el)
	}
	out := g.temp()
	ec := g.cType(el, span)
	if ct == "VVec_bool" {
		ec = "uint8_t"
	}
	g.emit(fmt.Sprintf("    %s %s = %s_slice(%s, 0, 0, false, false);", ct, out, ct, listC))
	g.emit("    " + covSortCall(out, ec, cmp) + ";")
	return out
}

// covPush compiles push(list, v): appends in place, returns the list.
func (g *optCodegen) covPush(ex *CallExpr, span Span) (string, bool) {
	if len(ex.Args) != 2 {
		return "", false
	}
	at0 := g.typeOf(ex.Args[0])
	lt := g.covDeref(at0)
	if lt.Kind != "list" || lt.Elem == nil {
		// push on a non-list: the interpreter's runtime error (reached
		// through dynamic clones), evaluating both arguments first.
		for _, a := range ex.Args {
			if !optPure(a) {
				ac := g.genExpr(a)
				if ac != "" {
					g.emit(fmt.Sprintf("    (void)(%s);", ac))
				}
			}
		}
		g.emit(fmt.Sprintf("    vrt_rt_error(\"push list must be a list, got %s\");", optTypeName(lt)))
		if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
			return g.zeroC(zt, span), true
		}
		if !g.opts.Freestanding {
			g.dataInit()
			return g.zeroC(tJSON, span), true
		}
		return "0", true
	}
	vc := g.genExprAs(ex.Args[1], lt.Elem, span)
	vecC := g.cType(lt, span)
	if ve, ok := ex.Args[0].(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && !v.movedAway {
			if at0.Kind == "ref" {
				rc := g.genExpr(ex.Args[0])
				g.emit(fmt.Sprintf("    %s_push(%s, %s);", vecC, rc, vc))
				return "(*(" + rc + "))", true
			}
			if v.boxed {
				g.emit(fmt.Sprintf("    %s_push(%s, %s);", vecC, v.cName, vc))
				return "(*(" + v.cName + "))", true
			}
			g.emit(fmt.Sprintf("    %s_push(&%s, %s);", vecC, v.cName, vc))
			return v.cName, true
		}
	}
	lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
	if !optPure(ex.Args[0]) {
		lc = g.covTmp(lt, lc, span)
	}
	g.emit(fmt.Sprintf("    %s_push(&%s, %s);", vecC, lc, vc))
	return lc, true
}

// covSum compiles sum(xs) for numeric lists/arrays.
func (g *optCodegen) covSum(ex *CallExpr, span Span) (string, bool) {
	if len(ex.Args) != 1 {
		return "", false
	}
	at0 := g.typeOf(ex.Args[0])
	at := g.covDeref(at0)
	if at.Kind != "list" && at.Kind != "array" {
		return "", false
	}
	elemT := optElemType(at)
	if elemT.Kind != "int" && elemT.Kind != "float" {
		return "", false
	}
	lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
	switch g.cType(at, span) {
	case "VVec_i64":
		return fmt.Sprintf("v_vec_i64_sum(%s)", lc), true
	case "VVec_f64":
		return fmt.Sprintf("v_vec_f64_sum(%s)", lc), true
	}
	if !optPure(ex.Args[0]) {
		lc = g.covTmp(at, lc, span)
	}
	acc := g.temp()
	idx := g.temp()
	zero := "0"
	if elemT.Kind == "float" {
		zero = "0.0"
	}
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(elemT, span), acc, zero))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idx, idx, lc, idx))
	if elemT.Kind == "float" {
		g.emit(fmt.Sprintf("        %s += (double)%s.data[%s];", acc, lc, idx))
	} else {
		g.emit(fmt.Sprintf("        %s = vrt_iadd(%s, (int64_t)%s.data[%s]);", acc, acc, lc, idx))
	}
	g.emit("    }")
	return acc, true
}

// covMinMax compiles min/max: one list/array argument, or variadic numeric
// arguments (the winning value keeps its own numeric type).
func (g *optCodegen) covMinMax(ex *CallExpr, span Span, isMin bool) (string, bool) {
	name := "max"
	op := ">"
	if isMin {
		name = "min"
		op = "<"
	}
	if len(ex.Args) == 0 {
		g.emit(fmt.Sprintf("    vrt_rt_error(\"%s expects at least 1 argument\");", name))
		return "0", true
	}
	at0 := g.typeOf(ex.Args[0])
	at := g.covDeref(at0)
	if len(ex.Args) == 1 && (at.Kind == "list" || at.Kind == "array") {
		elemT := optElemType(at)
		if elemT.Kind != "int" && elemT.Kind != "float" {
			return "", false
		}
		lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
		if !optPure(ex.Args[0]) {
			lc = g.covTmp(at, lc, span)
		}
		acc := g.temp()
		idx := g.temp()
		g.emit(fmt.Sprintf("    if (__builtin_expect(%s.len == 0, 0)) vrt_rt_error(\"%s of empty list\");", lc, name))
		conv := ""
		if elemT.Kind == "float" {
			conv = "(double)"
		}
		g.emit(fmt.Sprintf("    %s %s = %s%s.data[0];", g.cType(elemT, span), acc, conv, lc))
		g.emit(fmt.Sprintf("    for (int64_t %s = 1; %s < %s.len; %s++) {", idx, idx, lc, idx))
		g.emit(fmt.Sprintf("        if (%s%s.data[%s] %s %s) %s = %s%s.data[%s];", conv, lc, idx, op, acc, acc, conv, lc, idx))
		g.emit("    }")
		return acc, true
	}
	isFloat := false
	for _, a := range ex.Args {
		at := g.covDeref(g.typeOf(a))
		if at.Kind == "float" {
			isFloat = true
		} else if at.Kind != "int" {
			return "", false
		}
	}
	resT := tInt
	if isFloat {
		resT = tFloat
	}
	acc := g.temp()
	first := g.genExprAs(ex.Args[0], resT, span)
	if !optPure(ex.Args[0]) {
		first = g.covTmp(resT, first, span)
	}
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(resT, span), acc, first))
	for _, a := range ex.Args[1:] {
		vc := g.genExprAs(a, resT, span)
		if !optPure(a) {
			vc = g.covTmp(resT, vc, span)
		}
		g.emit(fmt.Sprintf("    if (%s %s %s) %s = %s;", vc, op, acc, acc, vc))
	}
	return acc, true
}

// covMinMaxList compiles xs.min() / xs.max() for numeric lists/arrays.
func (g *optCodegen) covMinMaxList(recvCode string, recvExpr Expr, at *VType, isMin bool, span Span) (string, bool) {
	elemT := optElemType(at)
	if elemT.Kind != "int" && elemT.Kind != "float" {
		return "", false
	}
	name := "max"
	op := ">"
	if isMin {
		name = "min"
		op = "<"
	}
	lc := recvCode
	if !optPure(recvExpr) {
		lc = g.covTmp(at, lc, span)
	}
	acc := g.temp()
	idx := g.temp()
	conv := ""
	if elemT.Kind == "float" {
		conv = "(double)"
	}
	g.emit(fmt.Sprintf("    if (__builtin_expect(%s.len == 0, 0)) vrt_rt_error(\"%s of empty list\");", lc, name))
	g.emit(fmt.Sprintf("    %s %s = %s%s.data[0];", g.cType(elemT, span), acc, conv, lc))
	g.emit(fmt.Sprintf("    for (int64_t %s = 1; %s < %s.len; %s++) {", idx, idx, lc, idx))
	g.emit(fmt.Sprintf("        if (%s%s.data[%s] %s %s) %s = %s%s.data[%s];", conv, lc, idx, op, acc, acc, conv, lc, idx))
	g.emit("    }")
	return acc, true
}

// covEnumerate compiles enumerate(xs) to a list of (index, element) tuples.
func (g *optCodegen) covEnumerate(ex *CallExpr, span Span) (string, bool) {
	if len(ex.Args) != 1 {
		return "", false
	}
	at0 := g.typeOf(ex.Args[0])
	at := g.covDeref(at0)
	if at.Kind != "list" || at.Elem == nil {
		return "", false
	}
	tupT := &VType{Kind: "tuple", Params: []*VType{tInt, at.Elem}}
	tupC := g.cType(tupT, span)
	vecC := g.cType(listOf(tupT), span)
	lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
	if !optPure(ex.Args[0]) {
		lc = g.covTmp(at, lc, span)
	}
	res := g.temp()
	idx := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s_new();", vecC, res, vecC))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idx, idx, lc, idx))
	g.emit(fmt.Sprintf("        %s_push(&%s, (%s){.f0 = %s, .f1 = %s.data[%s]});", vecC, res, tupC, idx, lc, idx))
	g.emit("    }")
	return res, true
}

// covZip compiles zip(a, b) to a list of (a[i], b[i]) tuples.
func (g *optCodegen) covZip(ex *CallExpr, span Span) (string, bool) {
	if len(ex.Args) != 2 {
		return "", false
	}
	at0 := g.covDeref(g.typeOf(ex.Args[0]))
	bt0 := g.covDeref(g.typeOf(ex.Args[1]))
	if at0.Kind != "list" || bt0.Kind != "list" || at0.Elem == nil || bt0.Elem == nil {
		return "", false
	}
	tupT := &VType{Kind: "tuple", Params: []*VType{at0.Elem, bt0.Elem}}
	tupC := g.cType(tupT, span)
	vecC := g.cType(listOf(tupT), span)
	acode := g.covDerefCode(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]))
	if !optPure(ex.Args[0]) {
		acode = g.covTmp(at0, acode, span)
	}
	bcode := g.covDerefCode(g.genExpr(ex.Args[1]), g.typeOf(ex.Args[1]))
	if !optPure(ex.Args[1]) {
		bcode = g.covTmp(bt0, bcode, span)
	}
	res := g.temp()
	idx := g.temp()
	n := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s_new();", vecC, res, vecC))
	g.emit(fmt.Sprintf("    int64_t %s = %s.len < %s.len ? %s.len : %s.len;", n, acode, bcode, acode, bcode))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s; %s++) {", idx, idx, n, idx))
	g.emit(fmt.Sprintf("        %s_push(&%s, (%s){.f0 = %s.data[%s], .f1 = %s.data[%s]});", vecC, res, tupC, acode, idx, bcode, idx))
	g.emit("    }")
	return res, true
}

// covRange compiles range(end) / range(start, end[, step]) to a list<int>.
func (g *optCodegen) covRange(ex *CallExpr, span Span, incl bool) (string, bool) {
	if len(ex.Args) < 1 || len(ex.Args) > 3 {
		g.fail(span, "range expects 1-3 arguments, got %d", len(ex.Args))
		return "", false
	}
	start, end, step := "0LL", "", "1LL"
	switch len(ex.Args) {
	case 1:
		end = g.genExprAs(ex.Args[0], tInt, span)
	case 2:
		start = g.genExprAs(ex.Args[0], tInt, span)
		end = g.genExprAs(ex.Args[1], tInt, span)
	case 3:
		start = g.genExprAs(ex.Args[0], tInt, span)
		end = g.genExprAs(ex.Args[1], tInt, span)
		step = g.genExprAs(ex.Args[2], tInt, span)
	}
	vecC := g.cType(listOf(tInt), span)
	res := g.temp()
	cur := g.temp()
	endT := g.temp()
	stepT := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s_new();", vecC, res, vecC))
	g.emit(fmt.Sprintf("    int64_t %s = %s;", cur, start))
	g.emit(fmt.Sprintf("    int64_t %s = %s;", endT, end))
	g.emit(fmt.Sprintf("    int64_t %s = %s;", stepT, step))
	g.emit(fmt.Sprintf("    if (__builtin_expect(%s == 0, 0)) vrt_rt_error(\"range step cannot be zero\");", stepT))
	fwdOp, bwdOp := "<", ">"
	if incl {
		fwdOp, bwdOp = "<=", ">="
	}
	g.emit(fmt.Sprintf("    if (%s > 0) { for (; %s %s %s; %s += %s) %s_push(&%s, %s); }", stepT, cur, fwdOp, endT, cur, stepT, vecC, res, cur))
	g.emit(fmt.Sprintf("    else { for (; %s %s %s; %s += %s) %s_push(&%s, %s); }", cur, bwdOp, endT, cur, stepT, vecC, res, cur))
	return res, true
}

// covContains is xs.contains(x) / contains(xs, x) / x in xs on lists,
// strings and sets.
func (g *optCodegen) covContains(coll, item Expr, span Span) (string, bool) {
	ct0 := g.typeOf(coll)
	ct := g.covDeref(ct0)
	switch ct.Kind {
	case "string":
		return fmt.Sprintf("v_str_contains(%s, %s)", g.genExpr(coll), g.genExpr(item)), true
	case "set":
		return g.covSetHas(g.covDerefCode(g.genExpr(coll), ct0), ct, item, span), true
	case "map":
		mc := g.cType(ct, span)
		return fmt.Sprintf("%s_has(%s, %s)", mc, g.covDerefCode(g.genExpr(coll), ct0), g.convertC(g.genExpr(item), g.typeOf(item), ct.Key, span)), true
	case "list", "array":
		lc := g.covDerefCode(g.genExpr(coll), ct0)
		idx := g.covIndexOf(lc, ct, item, span)
		return "(" + idx + " >= 0)", true
	}
	return "", false
}

// covIndexOf returns the index of the first element equal to item, or -1.
func (g *optCodegen) covIndexOf(listC string, lt *VType, item Expr, span Span) string {
	et := optElemType(lt)
	src := g.covTmp(lt, listC, span)
	it := g.typeOf(item)
	ic := g.genExpr(item)
	var x string
	if it.Kind == "int" && et.Kind == "float" {
		x = g.covTmp(tFloat, "((double)("+ic+"))", span)
	} else if it.Kind == "float" && et.Kind == "int" {
		// an int list never holds a non-integral float
		xf := g.covTmp(tFloat, ic, span)
		res, i := g.temp(), g.temp()
		g.emit(fmt.Sprintf("    int64_t %s = -1; for (int64_t %s = 0; %s < %s.len; %s++) { if ((double)%s.data[%s] == %s) { %s = %s; break; } }", res, i, i, src, i, src, i, xf, res, i))
		return res
	} else {
		x = g.covTmp(et, g.convertC(ic, it, et, span), span)
	}
	res, i := g.temp(), g.temp()
	elem := fmt.Sprintf("%s.data[%s]", src, i)
	if lt.Kind == "list" && et.Kind == "bool" {
		elem = "(" + elem + " != 0)"
	}
	g.emit(fmt.Sprintf("    int64_t %s = -1; for (int64_t %s = 0; %s < %s.len; %s++) { if (%s) { %s = %s; break; } }", res, i, i, src, i, g.eqExpr(elem, x, et, span), res, i))
	return res
}

// covFirstLast is xs.first() / xs.last(): the element, or none when empty.
func (g *optCodegen) covFirstLast(listC string, lt *VType, first bool, span Span) string {
	et := optElemType(lt)
	src := g.covTmp(lt, listC, span)
	ot := optionOf(et)
	oc := g.cType(ot, span)
	idx := "0"
	if !first {
		idx = src + ".len - 1"
	}
	val := fmt.Sprintf("%s.data[%s]", src, idx)
	if lt.Kind == "list" && et.Kind == "bool" {
		val = "(" + val + " != 0)"
	}
	return fmt.Sprintf("(%s.len > 0 ? (%s){.some = true, .val = %s} : (%s){.some = false})", src, oc, val, oc)
}

// covReversed is xs.reverse(): a reversed copy.
func (g *optCodegen) covReversed(listC string, lt *VType, span Span) string {
	ct := g.cType(lt, span)
	src := g.covTmp(lt, listC, span)
	out, i := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s_slice(%s, 0, 0, false, false);", ct, out, ct, src))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) %s.data[%s] = %s.data[%s.len - 1 - %s];", i, i, src, i, out, i, src, src, i))
	return out
}

// covArrayU8 is array.u8([...]): bytes, each value checked to fit.
func (g *optCodegen) covArrayU8(arg Expr, span Span) string {
	at := g.typeOf(arg)
	ac := g.genExpr(arg)
	out, src, i := g.temp(), g.temp(), g.temp()
	if ll, ok := arg.(*ListLit); ok && len(ll.Elems) == 0 {
		return "VVec_u8_new()"
	}
	g.emit(fmt.Sprintf("    %s %s = %s; VVec_u8 %s = VVec_u8_new();", g.cType(at, span), src, ac, out))
	v := fmt.Sprintf("%s.data[%s]", src, i)
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) VVec_u8_push(&%s, (uint8_t)(int64_t)(%s));", i, i, src, i, out, v))
	return out
}

// covSleep is time.sleep(seconds): parks the fiber under the fiber
// scheduler, so the other fibers keep running.
func (g *optCodegen) covSleep(arg Expr) string {
	g.covInit().sleep = true
	at := g.typeOf(arg)
	c := g.genExpr(arg)
	if at.Kind == "int" {
		c = "((double)(" + c + "))"
	}
	return fmt.Sprintf("vrt_sleep(%s)", c)
}

// covAssert compiles assert / assert_eq / assert_ne with the interpreter's
// messages; a failure is a thrown error without a source position.
func (g *optCodegen) covAssert(name string, ex *CallExpr, span Span) (string, bool) {
	min := 1
	if name != "assert" {
		min = 2
	}
	if len(ex.Args) < min {
		return "", false
	}
	var cond string
	var a, b string
	var at, bt *VType
	var pAt, pBt *VType
	if name == "assert" {
		cond = g.genCond(ex.Args[0])
	} else {
		at, bt = g.typeOf(ex.Args[0]), g.typeOf(ex.Args[1])
		useT := at
		if covConcrete(at) {
			a = g.covTmp(at, g.genExpr(ex.Args[0]), span)
			b = g.covTmp(at, g.genExprAs(ex.Args[1], at, span), span)
		} else if covConcrete(bt) {
			useT = bt
			a = g.covTmp(bt, g.genExprAs(ex.Args[0], bt, span), span)
			b = g.covTmp(bt, g.genExpr(ex.Args[1]), span)
		} else {
			a = g.covTmp(at, g.genExpr(ex.Args[0]), span)
			b = g.covTmp(bt, g.genExpr(ex.Args[1]), span)
		}
		var eq string
		pAt, pBt = at, bt
		if covConcrete(at) {
			pBt = at
		} else if covConcrete(bt) {
			pAt = bt
		}
		la, lb := g.genLower(at), g.genLower(bt)
		switch {
		case optCovStaticallyDistinct(la, lb):
			eq = "false"
		case la.Kind == "int" && lb.Kind == "float" || la.Kind == "float" && lb.Kind == "int":
			eq = fmt.Sprintf("((double)(%s) == (double)(%s))", a, b)
		default:
			eq = g.eqExpr(a, b, useT, span)
		}
		cond = eq
		if name == "assert_ne" {
			cond = "!" + eq
		}
	}
	g.emit(fmt.Sprintf("    if (__builtin_expect(!(%s), 0)) {", cond))
	var msg string
	if len(ex.Args) > min {
		mt := g.typeOf(ex.Args[min])
		msg = g.covElemStr(g.genExpr(ex.Args[min]), mt, span)
	} else {
		switch name {
		case "assert":
			msg = `v_str_lit("assertion failed", 16)`
		case "assert_eq":
			msg = fmt.Sprintf(`v_str_concat(v_str_concat(v_str_concat(v_str_lit("expected ", 9), %s), v_str_lit(", got ", 6)), %s)`, g.covElemStr(b, pBt, span), g.covElemStr(a, pAt, span))
		default:
			msg = fmt.Sprintf(`v_str_concat(v_str_lit("expected different values, both were ", 37), %s)`, g.covElemStr(a, pAt, span))
		}
	}
	g.emit(fmt.Sprintf("    vrt_raise(%s, \"\\x01uncaught exception: \");", msg))
	g.emit("    }")
	return "", true
}
