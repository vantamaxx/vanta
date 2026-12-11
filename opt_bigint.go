// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "fmt"

// bigint / decimal support for the --opt (C) backend.
//
// Semantics mirror the interpreter (value.go): VBigInt is an exact signed
// integer (/ and % truncate toward zero, ** with a negative exponent is a
// float), VDecimal is an exact rational printed as a terminating decimal
// when the reduced denominator is 2^a*5^b and as a/b otherwise
// (decimalString), and int() conversion truncates with "integer overflow"
// errors. The C runtime below is emitted (once, when the program uses
// either type) after the coverage runtime; see TranspileOptCEx. Values are
// heap objects treated as immutable: every operation allocates a fresh
// result and never mutates an operand, and results are never freed (the
// program is short-lived, like other allocations in the generated code).

func (g *optCodegen) bigNeed(span Span) {
	if g.opts.Freestanding {
		g.fail(span, "bigint and decimal are not supported in --freestanding mode")
	}
	g.usesBigInt = true
}

// bigIntRuntime is the emission hook used by TranspileOptCEx.
func (g *optCodegen) bigIntRuntime() string {
	if !g.usesBigInt {
		return ""
	}
	return optBigIntRuntimeC
}

func optIsBigDecKind(k string) bool { return k == "bigint" || k == "decimal" }

func optIsNumBigKind(k string) bool {
	switch k {
	case "int", "float", "bigint", "decimal":
		return true
	}
	return false
}

// bigResultKind is the exact-numeric result kind of an operation on lt/rt:
// decimal if either side is decimal, else bigint if either is bigint.
func bigResultKind(lt, rt *VType) string {
	if lt != nil && lt.Kind == "decimal" || rt != nil && rt.Kind == "decimal" {
		return "decimal"
	}
	if lt != nil && lt.Kind == "bigint" || rt != nil && rt.Kind == "bigint" {
		return "bigint"
	}
	return ""
}

func bigCmpFn(kind string) string {
	if kind == "decimal" {
		return "vd_cmp"
	}
	return "vb_cmp"
}

func bigCmpQFn(kind string) string {
	if kind == "decimal" {
		return "vrt_cmp_decimalv_q"
	}
	return "vrt_cmp_bigintv_q"
}

// bigToBigC converts a C expression of type from to VBigInt*.
func (g *optCodegen) bigToBigC(code string, from *VType, span Span) string {
	g.bigNeed(span)
	if from != nil && from.Kind == "ref" {
		code = "(*(" + code + "))"
		from = from.Elem
	}
	switch {
	case from == nil:
		return "vb_from_i64((int64_t)(" + code + "))"
	case from.Kind == "bigint":
		return code
	case from.Kind == "decimal":
		return "vb_from_decimal(" + code + ")"
	case from.Kind == "float":
		return "vb_from_f64(" + code + ")"
	case from.Kind == "string":
		return "vb_from_str(" + code + ")"
	case from.Kind == "bool":
		return "vb_from_i64((int64_t)(" + code + "))"
	default: // int and anything int-like
		return "vb_from_i64((int64_t)(" + code + "))"
	}
}

// bigToDecC converts a C expression of type from to VDecimal*.
func (g *optCodegen) bigToDecC(code string, from *VType, span Span) string {
	g.bigNeed(span)
	if from != nil && from.Kind == "ref" {
		code = "(*(" + code + "))"
		from = from.Elem
	}
	switch {
	case from == nil:
		return "vd_from_i64((int64_t)(" + code + "))"
	case from.Kind == "decimal":
		return code
	case from.Kind == "bigint":
		return "vd_from_bigint(" + code + ")"
	case from.Kind == "float":
		return "vd_from_f64(" + code + ")"
	case from.Kind == "string":
		return "vd_from_str(" + code + ")"
	default:
		return "vd_from_i64((int64_t)(" + code + "))"
	}
}

// bigToF64C converts a numeric/big/decimal C expression to double.
func (g *optCodegen) bigToF64C(code string, from *VType, span Span) string {
	g.bigNeed(span)
	if from != nil && from.Kind == "ref" {
		code = "(*(" + code + "))"
		from = from.Elem
	}
	switch {
	case from != nil && from.Kind == "bigint":
		return "vb_to_f64(" + code + ")"
	case from != nil && from.Kind == "decimal":
		return "vd_to_f64(" + code + ")"
	default:
		return "((double)(" + code + "))"
	}
}

// bigArithC handles + - * / % ** with a bigint/decimal operand. The second
// result is false when neither operand is one (the caller uses the scalar
// path). A float operand (or a negative literal exponent) makes the result
// a float, exactly as the checker's result type for the expression says.
func (g *optCodegen) bigArithC(op, lc, rc string, lt, rt *VType, rightE Expr, span Span) (string, bool) {
	kind := bigResultKind(lt, rt)
	if kind == "" {
		return "", false
	}
	g.bigNeed(span)
	ltK, rtK := "", ""
	if lt != nil {
		ltK = lt.Kind
	}
	if rt != nil {
		rtK = rt.Kind
	}
	if ltK == "ref" && lt.Elem != nil {
		ltK = lt.Elem.Kind
	}
	if rtK == "ref" && rt.Elem != nil {
		rtK = rt.Elem.Kind
	}
	isFloat := ltK == "float" || rtK == "float"
	if op == "**" && rightE != nil {
		if cv, ok := optIntConst(rightE); ok && cv < 0 {
			isFloat = true
		}
	}
	switch op {
	case "&", "|", "^", "<<", ">>":
		// The interpreter's bitBinary requires int64 operands.
		bad := "vb_bad_bitop"
		if kind == "decimal" {
			bad = "vd_bad_bitop"
		}
		return fmt.Sprintf("((void)(%s), (void)(%s), %s(%s, %s, %s))", lc, rc, bad, cQuote(op), cQuote(optTypeName(lt)), cQuote(optTypeName(rt))), true
	}
	if isFloat {
		a := g.bigToF64C(lc, lt, span)
		b := g.bigToF64C(rc, rt, span)
		switch op {
		case "%":
			return fmt.Sprintf("fmod(%s, %s)", a, b), true
		case "**":
			return fmt.Sprintf("pow(%s, %s)", a, b), true
		case "+", "-", "*", "/":
			return fmt.Sprintf("((%s) %s (%s))", a, op, b), true
		}
		return "", false
	}
	if kind == "decimal" {
		a := g.bigToDecC(lc, lt, span)
		b := g.bigToDecC(rc, rt, span)
		switch op {
		case "+":
			return "vd_add(" + a + ", " + b + ")", true
		case "-":
			return "vd_sub(" + a + ", " + b + ")", true
		case "*":
			return "vd_mul(" + a + ", " + b + ")", true
		case "/":
			return "vd_div(" + a + ", " + b + ")", true
		case "%":
			return "vd_mod(" + a + ", " + b + ")", true
		case "**":
			return "vd_pow(" + a + ", " + b + ")", true
		}
		return "", false
	}
	a := g.bigToBigC(lc, lt, span)
	b := g.bigToBigC(rc, rt, span)
	switch op {
	case "+":
		return "vb_add(" + a + ", " + b + ")", true
	case "-":
		return "vb_sub(" + a + ", " + b + ")", true
	case "*":
		return "vb_mul(" + a + ", " + b + ")", true
	case "/":
		return "vb_div(" + a + ", " + b + ")", true
	case "%":
		return "vb_mod(" + a + ", " + b + ")", true
	case "**":
		return "vb_pow(" + a + ", " + b + ")", true
	}
	return "", false
}

// bigCmpExpr handles == != < <= > >= with a bigint/decimal operand.
func (g *optCodegen) bigCmpExpr(op, lc, rc string, lt, rt *VType, span Span) (string, bool) {
	kind := bigResultKind(lt, rt)
	isEq := op == "==" || op == "!="
	if kind == "" {
		// bigint/decimal against none (or a non-numeric): never equal,
		// like valuesEqual across kinds.
		ltK, rtK := "", ""
		if lt != nil {
			ltK = lt.Kind
		}
		if rt != nil {
			rtK = rt.Kind
		}
		if !isEq || !(ltK == "none" || rtK == "none") {
			return "", false
		}
		g.bigNeed(span)
		v := "false"
		if op == "!=" {
			v = "true"
		}
		return fmt.Sprintf("((void)(%s), (void)(%s), %s)", lc, rc, v), true
	}
	g.bigNeed(span)
	ltK, rtK := lt.Kind, rt.Kind
	if isEq && (!optIsNumBigKind(ltK) || !optIsNumBigKind(rtK)) {
		v := "false"
		if op == "!=" {
			v = "true"
		}
		return fmt.Sprintf("((void)(%s), (void)(%s), %s)", lc, rc, v), true
	}
	if ltK == "float" || rtK == "float" {
		a := g.bigToF64C(lc, lt, span)
		b := g.bigToF64C(rc, rt, span)
		return fmt.Sprintf("((%s) %s (%s))", a, op, b), true
	}
	var cmp string
	if kind == "decimal" {
		cmp = fmt.Sprintf("vd_cmp(%s, %s)", g.bigToDecC(lc, lt, span), g.bigToDecC(rc, rt, span))
	} else {
		cmp = fmt.Sprintf("vb_cmp(%s, %s)", g.bigToBigC(lc, lt, span), g.bigToBigC(rc, rt, span))
	}
	switch op {
	case "==":
		return "(" + cmp + " == 0)", true
	case "!=":
		return "(" + cmp + " != 0)", true
	case "<":
		return "(" + cmp + " < 0)", true
	case "<=":
		return "(" + cmp + " <= 0)", true
	case ">":
		return "(" + cmp + " > 0)", true
	case ">=":
		return "(" + cmp + " >= 0)", true
	}
	return "", false
}

// bigConvertC handles numeric conversions to/from bigint and decimal
// (compatible() widenings int->bigint/decimal and bigint->decimal, plus
// checked int()/float() style conversions used by internal paths).
func (g *optCodegen) bigConvertC(code string, from, to *VType, span Span) (string, bool) {
	if from == nil || to == nil {
		return "", false
	}
	if from.Kind == "ref" && from.Elem != nil {
		code = "(*(" + code + "))"
		from = from.Elem
	}
	if from.Kind == "any" || from.Kind == "typevar" || to.Kind == "any" || to.Kind == "typevar" {
		return "", false
	}
	fromBig := optIsBigDecKind(from.Kind)
	toBig := optIsBigDecKind(to.Kind)
	if !fromBig && !toBig {
		return "", false
	}
	if from.String() == to.String() {
		g.bigNeed(span)
		return code, true
	}
	switch to.Kind {
	case "bigint":
		if from.Kind == "any" {
			return "", false
		}
		return g.bigToBigC(code, from, span), true
	case "decimal":
		return g.bigToDecC(code, from, span), true
	case "int":
		if from.Kind == "bigint" {
			g.bigNeed(span)
			return "vb_to_i64(" + code + ")", true
		}
		if from.Kind == "decimal" {
			g.bigNeed(span)
			return "vd_to_i64(" + code + ")", true
		}
	case "float":
		if fromBig {
			return g.bigToF64C(code, from, span), true
		}
	case "string":
		if from.Kind == "bigint" {
			g.bigNeed(span)
			return "vb_to_str(" + code + ")", true
		}
		if from.Kind == "decimal" {
			g.bigNeed(span)
			return "vd_to_str(" + code + ")", true
		}
	}
	return "", false
}

// bigGenCall handles bigint/decimal builtin calls, conversions of them,
// min/max/sum/sorted over them, and their methods. It runs before the
// coverage calls in genCall; ok=false leaves the call to the other paths.
func (g *optCodegen) bigGenCall(ex *CallExpr, span Span) (string, bool) {
	if ve, ok := ex.Fn.(*VarExpr); ok && g.lookupVar(ve.Name) == nil && g.genericFns[ve.Name] == nil {
		name := ve.Name
		argCode := func(i int) (string, *VType, *VType) {
			at0 := g.typeOf(ex.Args[i])
			ac := g.genExpr(ex.Args[i])
			at := at0
			if at != nil && at.Kind == "ref" {
				ac = "(*(" + ac + "))"
				at = at.Elem
			}
			return ac, at0, at
		}
		switch name {
		case "bigint", "decimal":
			if len(ex.Args) != 1 {
				return "", false
			}
			g.bigNeed(span)
			ac, _, at := argCode(0)
			if at == nil || at.Kind == "any" || at.Kind == "typevar" || at.Kind == "json" {
				g.fail(span, "%s() of a dynamically typed value is not supported in --opt (annotate its type, or use --native)", name)
			}
			if name == "bigint" {
				switch at.Kind {
				case "bigint":
					return "vb_clone(" + ac + ")", true
				case "int", "bool":
					return "vb_from_i64((int64_t)(" + ac + "))", true
				case "float":
					return "vb_from_f64(" + ac + ")", true
				case "string":
					return "vb_from_str(" + ac + ")", true
				}
				return fmt.Sprintf("((void)(%s), vb_bad_bigint(NULL, %s))", ac, cQuote(optTypeName(at))), true
			}
			switch at.Kind {
			case "decimal":
				return "vd_clone(" + ac + ")", true
			case "int":
				return "vd_from_i64((int64_t)(" + ac + "))", true
			case "bigint":
				return "vd_from_bigint(" + ac + ")", true
			case "float":
				return "vd_from_f64(" + ac + ")", true
			case "string":
				return "vd_from_str(" + ac + ")", true
			}
			return fmt.Sprintf("((void)(%s), vd_bad_decimal(NULL, %s))", ac, cQuote(optTypeName(at))), true
		case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
			if len(ex.Args) != 1 {
				return "", false
			}
			at := g.covDeref(g.typeOf(ex.Args[0]))
			if at == nil || !optIsBigDecKind(at.Kind) {
				return "", false
			}
			g.bigNeed(span)
			ac, _, _ := argCode(0)
			fn := "vb_to_i64"
			if at.Kind == "decimal" {
				fn = "vd_to_i64"
			}
			iv := fn + "(" + ac + ")"
			if name == "int" {
				return iv, true
			}
			cCast := map[string]string{
				"int8": "int8_t", "int16": "int16_t", "int32": "int32_t", "int64": "int64_t",
				"uint8": "uint8_t", "uint16": "uint16_t", "uint32": "uint32_t", "uint64": "uint64_t",
			}[name]
			return fmt.Sprintf("((int64_t)((%s)%s))", cCast, iv), true
		case "float":
			if len(ex.Args) != 1 {
				return "", false
			}
			at := g.covDeref(g.typeOf(ex.Args[0]))
			if at == nil || !optIsBigDecKind(at.Kind) {
				return "", false
			}
			ac, _, _ := argCode(0)
			// float() of a bigint/decimal is a catchable runtime error
			// in the interpreter, not a conversion.
			return fmt.Sprintf("((void)(%s), vf_bad_float(%s))", ac, cQuote(at.Kind)), true
		case "abs":
			if len(ex.Args) != 1 {
				return "", false
			}
			at := g.covDeref(g.typeOf(ex.Args[0]))
			if at == nil || !optIsBigDecKind(at.Kind) {
				return "", false
			}
			g.bigNeed(span)
			ac, _, _ := argCode(0)
			if at.Kind == "decimal" {
				return "vd_abs(" + ac + ")", true
			}
			return "vb_abs(" + ac + ")", true
		case "bool":
			if len(ex.Args) != 1 {
				return "", false
			}
			at := g.covDeref(g.typeOf(ex.Args[0]))
			if at == nil || !optIsBigDecKind(at.Kind) {
				return "", false
			}
			g.bigNeed(span)
			ac, _, _ := argCode(0)
			fn := "vb_is_zero"
			if at.Kind == "decimal" {
				fn = "vd_is_zero"
			}
			return "(!" + fn + "(" + ac + "))", true
		case "sum":
			if len(ex.Args) != 1 {
				return "", false
			}
			at0 := g.typeOf(ex.Args[0])
			at := g.covDeref(at0)
			if at == nil || at.Kind != "list" || at.Elem == nil || !optIsBigDecKind(at.Elem.Kind) {
				return "", false
			}
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
			if !optPure(ex.Args[0]) {
				lc = g.covTmp(at, lc, span)
			}
			return g.bigSumListC(lc, at, span), true
		case "sorted":
			if len(ex.Args) != 1 {
				return "", false
			}
			at0 := g.typeOf(ex.Args[0])
			at := g.covDeref(at0)
			if at == nil || at.Kind != "list" || at.Elem == nil || !optIsBigDecKind(at.Elem.Kind) {
				return "", false
			}
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
			if !optPure(ex.Args[0]) {
				lc = g.covTmp(at, lc, span)
			}
			return g.bigSortedListC(lc, at, span), true
		case "min", "max":
			return g.bigMinMaxCall(ex, span, name == "min")
		}
		return "", false
	}
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return "", false
	}
	// math.abs / math.min / math.max over a bigint/decimal value.
	if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
		if v := g.lookupVar(ve.Name); v != nil && v.isMod == "math" {
			if fe.Name == "abs" && len(ex.Args) == 1 {
				at := g.covDeref(g.typeOf(ex.Args[0]))
				if at != nil && optIsBigDecKind(at.Kind) {
					g.bigNeed(span)
					ac := g.genExpr(ex.Args[0])
					if g.typeOf(ex.Args[0]).Kind == "ref" {
						ac = "(*(" + ac + "))"
					}
					if at.Kind == "decimal" {
						return "vd_abs(" + ac + ")", true
					}
					return "vb_abs(" + ac + ")", true
				}
			}
			if (fe.Name == "min" || fe.Name == "max") && len(ex.Args) >= 1 {
				if c, ok3 := g.bigMinMaxCall(ex, span, fe.Name == "min"); ok3 {
					return c, true
				}
			}
			return "", false
		}
	}
	rt0 := g.typeOf(fe.Obj)
	rt := g.covDeref(rt0)
	if rt == nil {
		return "", false
	}
	if optIsBigDecKind(rt.Kind) {
		switch fe.Name {
		case "to_int":
			if len(ex.Args) != 0 {
				return "", false
			}
			g.bigNeed(span)
			ac := g.covDerefCode(g.genExpr(fe.Obj), rt0)
			if rt.Kind == "decimal" {
				return "vd_to_i64(" + ac + ")", true
			}
			return "vb_to_i64(" + ac + ")", true
		case "abs":
			if len(ex.Args) != 0 {
				return "", false
			}
			g.bigNeed(span)
			ac := g.covDerefCode(g.genExpr(fe.Obj), rt0)
			if rt.Kind == "decimal" {
				return "vd_abs(" + ac + ")", true
			}
			return "vb_abs(" + ac + ")", true
		}
		return "", false
	}
	if rt.Kind == "list" && rt.Elem != nil && optIsBigDecKind(rt.Elem.Kind) {
		switch fe.Name {
		case "sort", "sorted":
			if len(ex.Args) != 0 {
				return "", false
			}
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(fe.Obj), rt0)
			if !optPure(fe.Obj) {
				lc = g.covTmp(rt, lc, span)
			}
			return g.bigSortedListC(lc, rt, span), true
		case "sum":
			if len(ex.Args) != 0 {
				return "", false
			}
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(fe.Obj), rt0)
			if !optPure(fe.Obj) {
				lc = g.covTmp(rt, lc, span)
			}
			return g.bigSumListC(lc, rt, span), true
		case "min", "max":
			if len(ex.Args) != 0 {
				return "", false
			}
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(fe.Obj), rt0)
			if !optPure(fe.Obj) {
				lc = g.covTmp(rt, lc, span)
			}
			return g.bigMinMaxListC(lc, rt, fe.Name == "min", span), true
		}
	}
	return "", false
}

// bigMinMaxCall compiles min/max when any argument (or the single list
// argument's element) is bigint/decimal.
func (g *optCodegen) bigMinMaxCall(ex *CallExpr, span Span, isMin bool) (string, bool) {
	if len(ex.Args) == 0 {
		return "", false
	}
	if len(ex.Args) == 1 {
		at0 := g.typeOf(ex.Args[0])
		at := g.covDeref(at0)
		if at != nil && at.Kind == "list" && at.Elem != nil && optIsBigDecKind(at.Elem.Kind) {
			g.bigNeed(span)
			lc := g.covDerefCode(g.genExpr(ex.Args[0]), at0)
			if !optPure(ex.Args[0]) {
				lc = g.covTmp(at, lc, span)
			}
			return g.bigMinMaxListC(lc, at, isMin, span), true
		}
	}
	hasBig, hasDec, hasFloat := false, false, false
	for _, a := range ex.Args {
		at := g.covDeref(g.typeOf(a))
		if at == nil {
			return "", false
		}
		switch at.Kind {
		case "bigint":
			hasBig = true
		case "decimal":
			hasBig, hasDec = true, true
		case "float":
			hasFloat = true
		case "int":
		default:
			return "", false
		}
	}
	if !hasBig {
		return "", false
	}
	g.bigNeed(span)
	var resT *VType
	if hasFloat {
		resT = tFloat
	} else if hasDec {
		resT = &VType{Kind: "decimal"}
	} else {
		resT = &VType{Kind: "bigint"}
	}
	cmpFn := bigCmpFn(resT.Kind)
	acc := g.temp()
	for i, a := range ex.Args {
		vc := g.genExprAs(a, resT, span)
		if !optPure(a) {
			vc = g.covTmp(resT, vc, span)
		}
		if i == 0 {
			g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(resT, span), acc, vc))
			continue
		}
		if hasFloat {
			op := ">"
			if isMin {
				op = "<"
			}
			g.emit(fmt.Sprintf("    if (%s %s %s) %s = %s;", vc, op, acc, acc, vc))
		} else {
			rel := ">"
			if isMin {
				rel = "<"
			}
			g.emit(fmt.Sprintf("    if (%s(%s, %s) %s 0) %s = %s;", cmpFn, vc, acc, rel, acc, vc))
		}
	}
	return acc, true
}

func (g *optCodegen) bigSumListC(listC string, lt *VType, span Span) string {
	elem := lt.Elem
	addFn := "vb_add"
	if elem.Kind == "decimal" {
		addFn = "vd_add"
	}
	acc, idx := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(elem, span), acc, g.zeroC(elem, span)))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idx, idx, listC, idx))
	g.emit(fmt.Sprintf("        %s = %s(%s, %s.data[%s]);", acc, addFn, acc, listC, idx))
	g.emit("    }")
	return acc
}

func (g *optCodegen) bigMinMaxListC(listC string, lt *VType, isMin bool, span Span) string {
	name := "max"
	rel := ">"
	if isMin {
		name, rel = "min", "<"
	}
	elem := lt.Elem
	cmpFn := bigCmpFn(elem.Kind)
	acc, idx := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    if (__builtin_expect(%s.len == 0, 0)) vrt_rt_error(%s);", listC, cQuote(name+" of empty list")))
	g.emit(fmt.Sprintf("    %s %s = %s.data[0];", g.cType(elem, span), acc, listC))
	g.emit(fmt.Sprintf("    for (int64_t %s = 1; %s < %s.len; %s++) {", idx, idx, listC, idx))
	g.emit(fmt.Sprintf("        if (%s(%s.data[%s], %s) %s 0) %s = %s.data[%s];", cmpFn, listC, idx, acc, rel, acc, listC, idx))
	g.emit("    }")
	return acc
}

func (g *optCodegen) bigSortedListC(listC string, lt *VType, span Span) string {
	ct := g.cType(lt, span)
	elemC := g.cType(lt.Elem, span)
	out := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s_slice(%s, 0, 0, false, false);", ct, out, ct, listC))
	g.emit(fmt.Sprintf("    vrt_msort(%s.data, %s.len, sizeof(%s), %s);", out, out, elemC, bigCmpQFn(lt.Elem.Kind)))
	return out
}

// optBigIntRuntimeC is the C runtime for bigint/decimal: base-10^9 limbs
// (sign + magnitude) for integers, and num/den pairs of them, normalized
// by gcd, for decimals (big.Rat semantics). Decimal parsing follows Go's
// big.Rat.SetString (decimal and 0x/0b/0o float forms, a/b fractions,
// underscores between digits); printing follows decimalString in value.go.
const optBigIntRuntimeC = `
// ==== bigint / decimal runtime (opt_bigint.go) ====
typedef struct VBigInt {
    int sign;
    int len;
    int cap;
    uint32_t* d;
} VBigInt;
typedef struct VDecimal {
    VBigInt* num;
    VBigInt* den;
} VDecimal;
#define VB_BASE 1000000000u

static VBigInt* vb_alloc(int cap) {
    if (cap < 1) cap = 1;
    VBigInt* a = (VBigInt*)malloc(sizeof(VBigInt));
    if (!a) vrt_die("out of memory");
    a->d = (uint32_t*)malloc((size_t)cap * sizeof(uint32_t));
    if (!a->d) vrt_die("out of memory");
    memset(a->d, 0, (size_t)cap * sizeof(uint32_t));
    a->sign = 0; a->len = 0; a->cap = cap;
    return a;
}
static void vb_reserve(VBigInt* a, int need) {
    if (need <= a->cap) return;
    uint32_t* nd = (uint32_t*)realloc(a->d, (size_t)need * sizeof(uint32_t));
    if (!nd) vrt_die("out of memory");
    memset(nd + a->cap, 0, (size_t)(need - a->cap) * sizeof(uint32_t));
    a->d = nd; a->cap = need;
}
static void vb_norm(VBigInt* a) {
    if (!a) return;
    while (a->len > 0 && a->d[a->len - 1] == 0) a->len--;
    if (a->len == 0) a->sign = 0;
}
static VBigInt* vb_zero(void) { return vb_alloc(1); }
static VBigInt* vb_or_zero(VBigInt* a) { return a ? a : vb_zero(); }
static int vb_is_zero(VBigInt* a) { return !a || a->sign == 0 || a->len == 0; }
static VBigInt* vb_clone(VBigInt* a) {
    a = vb_or_zero(a);
    if (a->len == 0) return vb_zero();
    VBigInt* r = vb_alloc(a->len);
    memcpy(r->d, a->d, (size_t)a->len * sizeof(uint32_t));
    r->len = a->len; r->sign = a->sign;
    return r;
}
static VBigInt* vb_from_u64_mag(int sign, uint64_t mag) {
    if (mag == 0 || sign == 0) return vb_zero();
    VBigInt* a = vb_alloc(3);
    int n = 0;
    while (mag) { a->d[n++] = (uint32_t)(mag % VB_BASE); mag /= VB_BASE; }
    a->len = n; a->sign = sign < 0 ? -1 : 1;
    return a;
}
static VBigInt* vb_from_i64(int64_t v) {
    if (v == 0) return vb_zero();
    uint64_t mag = v < 0 ? (uint64_t)(-(v + 1)) + 1u : (uint64_t)v;
    return vb_from_u64_mag(v < 0 ? -1 : 1, mag);
}

// "bigint: invalid integer %q" / "decimal: invalid number %q", as the
// interpreter raises them (the original, untrimmed string, Go-quoted).
static void vb_raise_invalid(const char* prefix, VStr orig) {
    char* p = NULL; size_t len = 0;
    FILE* f = open_memstream(&p, &len);
    if (!f) vrt_die("out of memory");
    fputs(prefix, f);
    vcov_quote_to(f, orig.data, orig.len);
    fclose(f);
    char* m = (char*)malloc(len + 1);
    if (!m) vrt_die("out of memory");
    memcpy(m, p, len); m[len] = '\0';
    free(p);
    vrt_raise(v_str_lit(m, (int64_t)len), "runtime error: ");
}
__attribute__((noinline, cold))
static VBigInt* vb_bad_bigint(void* arg, const char* tname) {
    (void)arg;
    char buf[160];
    snprintf(buf, sizeof(buf), "cannot convert %s to bigint", tname);
    char* m = (char*)malloc(strlen(buf) + 1);
    if (!m) vrt_die("out of memory");
    strcpy(m, buf);
    vrt_raise(v_str_lit(m, (int64_t)strlen(m)), "runtime error: ");
    return NULL;
}
__attribute__((noinline, cold))
static VDecimal* vd_bad_decimal(void* arg, const char* tname) {
    (void)arg;
    char buf[160];
    snprintf(buf, sizeof(buf), "cannot convert %s to decimal", tname);
    char* m = (char*)malloc(strlen(buf) + 1);
    if (!m) vrt_die("out of memory");
    strcpy(m, buf);
    vrt_raise(v_str_lit(m, (int64_t)strlen(m)), "runtime error: ");
    return NULL;
}
// float(bigint/decimal) is a runtime error in the interpreter
// ("cannot convert %s to float"); this is its --opt form.
__attribute__((noinline, cold))
static double vf_bad_float(const char* tname) {
    char buf[160];
    snprintf(buf, sizeof(buf), "cannot convert %s to float", tname);
    char* m = (char*)malloc(strlen(buf) + 1);
    if (!m) vrt_die("out of memory");
    strcpy(m, buf);
    vrt_raise(v_str_lit(m, (int64_t)strlen(m)), "runtime error: ");
    return 0.0;
}
__attribute__((noinline, cold))
static VBigInt* vb_bad_bitop(const char* op, const char* lt, const char* rt) {
    char buf[256];
    snprintf(buf, sizeof(buf), "operator %s requires int operands, got %s and %s", op, lt, rt);
    char* m = (char*)malloc(strlen(buf) + 1);
    if (!m) vrt_die("out of memory");
    strcpy(m, buf);
    vrt_raise(v_str_lit(m, (int64_t)strlen(m)), "runtime error: ");
    return NULL;
}
__attribute__((noinline, cold))
static VDecimal* vd_bad_bitop(const char* op, const char* lt, const char* rt) {
    char buf[256];
    snprintf(buf, sizeof(buf), "operator %s requires int operands, got %s and %s", op, lt, rt);
    char* m = (char*)malloc(strlen(buf) + 1);
    if (!m) vrt_die("out of memory");
    strcpy(m, buf);
    vrt_raise(v_str_lit(m, (int64_t)strlen(m)), "runtime error: ");
    return NULL;
}

// ---- magnitudes (little-endian limbs, sign ignored / positive) ----
static int vb_mag_cmp(VBigInt* a, VBigInt* b) {
    int la = a ? a->len : 0, lb = b ? b->len : 0;
    if (la != lb) return la < lb ? -1 : 1;
    for (int i = la - 1; i >= 0; i--) {
        if (a->d[i] != b->d[i]) return a->d[i] < b->d[i] ? -1 : 1;
    }
    return 0;
}
static VBigInt* vb_mag_add(VBigInt* a, VBigInt* b) {
    int la = a ? a->len : 0, lb = b ? b->len : 0;
    int n = la > lb ? la : lb;
    VBigInt* r = vb_alloc(n + 1);
    uint64_t carry = 0;
    for (int i = 0; i < n; i++) {
        uint64_t t = carry + (uint64_t)(i < la ? a->d[i] : 0) + (uint64_t)(i < lb ? b->d[i] : 0);
        r->d[i] = (uint32_t)(t % VB_BASE);
        carry = t / VB_BASE;
    }
    r->len = n;
    if (carry) { r->d[n] = (uint32_t)carry; r->len = n + 1; }
    if (r->len) r->sign = 1;
    vb_norm(r);
    return r;
}
static VBigInt* vb_mag_sub(VBigInt* a, VBigInt* b) {
    // requires a >= b (magnitude)
    VBigInt* r = vb_alloc(a->len + 1);
    int64_t borrow = 0;
    for (int i = 0; i < a->len; i++) {
        int64_t t = (int64_t)a->d[i] - borrow - (int64_t)(i < b->len ? b->d[i] : 0);
        if (t < 0) { t += VB_BASE; borrow = 1; } else borrow = 0;
        r->d[i] = (uint32_t)t;
    }
    r->len = a->len; r->sign = 1;
    vb_norm(r);
    return r;
}
static VBigInt* vb_mag_mul(VBigInt* a, VBigInt* b) {
    if (!a || !b || a->len == 0 || b->len == 0) return vb_zero();
    VBigInt* r = vb_alloc(a->len + b->len + 1);
    r->len = a->len + b->len + 1; r->sign = 1;
    for (int i = 0; i < a->len; i++) {
        uint64_t carry = 0;
        uint64_t ai = a->d[i];
        for (int j = 0; j < b->len; j++) {
            uint64_t t = (uint64_t)r->d[i + j] + ai * (uint64_t)b->d[j] + carry;
            r->d[i + j] = (uint32_t)(t % VB_BASE);
            carry = t / VB_BASE;
        }
        int k = i + b->len;
        while (carry) {
            uint64_t t = (uint64_t)r->d[k] + carry;
            r->d[k] = (uint32_t)(t % VB_BASE);
            carry = t / VB_BASE;
            k++;
        }
    }
    vb_norm(r);
    return r;
}
static void vb_mag_mul_small_ip(VBigInt* a, uint32_t m) {
    if (a->len == 0) return;
    if (m == 0) { a->len = 0; a->sign = 0; return; }
    uint64_t carry = 0;
    for (int i = 0; i < a->len; i++) {
        uint64_t t = (uint64_t)a->d[i] * (uint64_t)m + carry;
        a->d[i] = (uint32_t)(t % VB_BASE);
        carry = t / VB_BASE;
    }
    while (carry) {
        vb_reserve(a, a->len + 1);
        a->d[a->len++] = (uint32_t)(carry % VB_BASE);
        carry /= VB_BASE;
    }
    a->sign = 1;
}
static void vb_mag_add_small_ip(VBigInt* a, uint32_t digit) {
    uint64_t carry = digit;
    int i = 0;
    while (carry) {
        if (i >= a->len) {
            vb_reserve(a, i + 1);
            a->d[i] = 0; a->len = i + 1;
        }
        uint64_t t = (uint64_t)a->d[i] + carry;
        a->d[i] = (uint32_t)(t % VB_BASE);
        carry = t / VB_BASE;
        i++;
    }
    if (a->len) a->sign = 1;
}
static uint32_t vb_mag_mod_small(VBigInt* a, uint32_t m) {
    uint64_t rem = 0;
    if (!a) return 0;
    for (int i = a->len - 1; i >= 0; i--) rem = (rem * VB_BASE + a->d[i]) % m;
    return (uint32_t)rem;
}
static VBigInt* vb_mag_div_small(VBigInt* a, uint32_t m) {
    if (!a || a->len == 0) return vb_zero();
    VBigInt* r = vb_alloc(a->len);
    uint64_t rem = 0;
    for (int i = a->len - 1; i >= 0; i--) {
        uint64_t cur = rem * VB_BASE + a->d[i];
        r->d[i] = (uint32_t)(cur / m);
        rem = cur % m;
    }
    r->len = a->len; r->sign = 1;
    vb_norm(r);
    return r;
}
static int vb_count_factor(VBigInt** dp, uint32_t p) {
    int n = 0;
    VBigInt* cur = *dp;
    while (cur->len > 0 && vb_mag_mod_small(cur, p) == 0) {
        cur = vb_mag_div_small(cur, p);
        n++;
    }
    *dp = cur;
    return n;
}

// Magnitude divmod by schoolbook long division: one quotient limb at a
// time, each found by binary search (b*q <= rem < b*(q+1), q < BASE).
static void vb_mag_divmod(VBigInt* a, VBigInt* b, VBigInt** qp, VBigInt** rp) {
    if (vb_mag_cmp(a, b) < 0) {
        VBigInt* r = vb_clone(a);
        if (r->len) r->sign = 1;
        *qp = vb_zero(); *rp = r;
        return;
    }
    int na = a->len, nb = b->len;
    int qlen = na - nb + 1;
    VBigInt* q = vb_alloc(qlen);
    q->len = qlen; q->sign = 1;
    VBigInt* rem = vb_alloc(nb + 2);
    rem->len = nb; rem->sign = 1;
    for (int i = 0; i < nb; i++) rem->d[i] = a->d[na - nb + i];
    vb_norm(rem);
    if (rem->len) rem->sign = 1;
    uint32_t* prod = (uint32_t*)malloc((size_t)(nb + 1) * sizeof(uint32_t));
    if (!prod) vrt_die("out of memory");
    for (int pos = qlen - 1; pos >= 0; pos--) {
        if (pos < qlen - 1) {
            int limb = (int)a->d[pos];
            if (rem->len == 0) {
                if (limb) { rem->d[0] = (uint32_t)limb; rem->len = 1; rem->sign = 1; }
            } else {
                vb_reserve(rem, rem->len + 1);
                memmove(&rem->d[1], &rem->d[0], (size_t)rem->len * sizeof(uint32_t));
                rem->d[0] = (uint32_t)limb;
                rem->len++;
            }
        }
        if (vb_mag_cmp(rem, b) < 0) { q->d[pos] = 0; continue; }
        uint32_t lo = 0, hi = VB_BASE - 1, ans = 0;
        while (lo <= hi) {
            uint32_t mid = lo + (hi - lo) / 2;
            uint64_t carry = 0;
            for (int i = 0; i < nb; i++) {
                uint64_t t = (uint64_t)b->d[i] * (uint64_t)mid + carry;
                prod[i] = (uint32_t)(t % VB_BASE);
                carry = t / VB_BASE;
            }
            prod[nb] = (uint32_t)carry;
            int plen = nb + 1;
            while (plen > 0 && prod[plen - 1] == 0) plen--;
            int cmp;
            if (plen != rem->len) cmp = plen < rem->len ? -1 : 1;
            else {
                cmp = 0;
                for (int i = plen - 1; i >= 0; i--) {
                    if (prod[i] != rem->d[i]) { cmp = prod[i] < rem->d[i] ? -1 : 1; break; }
                }
            }
            if (cmp <= 0) {
                ans = mid;
                if (mid == VB_BASE - 1) break;
                lo = mid + 1;
            } else {
                if (mid == 0) break;
                hi = mid - 1;
            }
        }
        q->d[pos] = ans;
        if (ans) {
            uint64_t carry = 0;
            for (int i = 0; i < nb; i++) {
                uint64_t t = (uint64_t)b->d[i] * (uint64_t)ans + carry;
                prod[i] = (uint32_t)(t % VB_BASE);
                carry = t / VB_BASE;
            }
            prod[nb] = (uint32_t)carry;
            int plen = nb + 1;
            while (plen > 0 && prod[plen - 1] == 0) plen--;
            int64_t borrow = 0;
            for (int i = 0; i < rem->len; i++) {
                int64_t t = (int64_t)rem->d[i] - borrow - (int64_t)(i < plen ? (int64_t)prod[i] : 0);
                if (t < 0) { t += VB_BASE; borrow = 1; } else borrow = 0;
                rem->d[i] = (uint32_t)t;
            }
            vb_norm(rem);
            if (rem->len) rem->sign = 1;
        }
    }
    free(prod);
    vb_norm(q);
    *qp = q; *rp = rem;
}
// Signed divmod: quotient truncates toward zero (big.Int Quo) and the
// remainder takes the dividend's sign (big.Int Rem).
static void vb_divmod(VBigInt* a, VBigInt* b, VBigInt** qp, VBigInt** rp) {
    a = vb_or_zero(a); b = vb_or_zero(b);
    int sa = a->sign, sb = b->sign;
    VBigInt* q; VBigInt* r;
    vb_mag_divmod(a, b, &q, &r);
    if (q->len) q->sign = sa * sb;
    if (r->len) r->sign = sa;
    *qp = q; *rp = r;
}
static VBigInt* vb_gcd_mag(VBigInt* a, VBigInt* b) {
    VBigInt* x = vb_clone(a); if (x->len) x->sign = 1;
    VBigInt* y = vb_clone(b); if (y->len) y->sign = 1;
    while (y->len > 0) {
        VBigInt* q; VBigInt* r;
        vb_mag_divmod(x, y, &q, &r);
        x = y; y = r;
    }
    return x;
}
static VBigInt* vb_pow_mag(VBigInt* base, int64_t e) {
    VBigInt* result = vb_from_i64(1);
    VBigInt* b = vb_clone(base);
    if (b->len) b->sign = 1;
    while (e > 0) {
        if (e & 1) result = vb_mag_mul(result, b);
        e >>= 1;
        if (e) b = vb_mag_mul(b, b);
    }
    return result;
}
static VBigInt* vb_pow_signed(VBigInt* base, int64_t e) {
    // e >= 0; the sign follows the base for odd exponents.
    VBigInt* r = vb_pow_mag(base, e);
    if (r->len && base && base->sign < 0 && (e & 1)) r->sign = -1;
    return r;
}
static VBigInt* vb_pow10(int64_t n) { return vb_pow_mag(vb_from_i64(10), n); }
static VBigInt* vb_pow2_mag(int64_t n) { return vb_pow_mag(vb_from_i64(2), n); }

// ---- signed bigint operations ----
static VBigInt* vb_add(VBigInt* a, VBigInt* b) {
    a = vb_or_zero(a); b = vb_or_zero(b);
    if (a->sign == 0) return vb_clone(b);
    if (b->sign == 0) return vb_clone(a);
    if (a->sign == b->sign) {
        VBigInt* r = vb_mag_add(a, b);
        if (r->len) r->sign = a->sign;
        return r;
    }
    int c = vb_mag_cmp(a, b);
    if (c == 0) return vb_zero();
    if (c > 0) {
        VBigInt* r = vb_mag_sub(a, b);
        if (r->len) r->sign = a->sign;
        return r;
    }
    VBigInt* r = vb_mag_sub(b, a);
    if (r->len) r->sign = b->sign;
    return r;
}
static VBigInt* vb_neg(VBigInt* a) {
    VBigInt* r = vb_clone(a);
    if (r->len) r->sign = -r->sign;
    return r;
}
static VBigInt* vb_abs(VBigInt* a) {
    VBigInt* r = vb_clone(a);
    if (r->len && r->sign < 0) r->sign = 1;
    return r;
}
static VBigInt* vb_sub(VBigInt* a, VBigInt* b) { return vb_add(a, vb_neg(b)); }
static VBigInt* vb_mul(VBigInt* a, VBigInt* b) {
    a = vb_or_zero(a); b = vb_or_zero(b);
    if (a->sign == 0 || b->sign == 0) return vb_zero();
    VBigInt* r = vb_mag_mul(a, b);
    if (r->len) r->sign = a->sign * b->sign;
    return r;
}
static VBigInt* vb_div(VBigInt* a, VBigInt* b) {
    if (vb_is_zero(b)) vrt_rt_error("division by zero");
    VBigInt* q; VBigInt* r;
    vb_divmod(a, b, &q, &r);
    return q;
}
static VBigInt* vb_mod(VBigInt* a, VBigInt* b) {
    if (vb_is_zero(b)) vrt_rt_error("modulo by zero");
    VBigInt* q; VBigInt* r;
    vb_divmod(a, b, &q, &r);
    return r;
}
static int vb_cmp(VBigInt* a, VBigInt* b) {
    int sa = a ? a->sign : 0, sb = b ? b->sign : 0;
    if (sa != sb) return sa < sb ? -1 : 1;
    if (sa == 0) return 0;
    int c = vb_mag_cmp(a, b);
    return sa > 0 ? c : -c;
}
static int vb_as_i64(VBigInt* a, int64_t* out) {
    if (!a || a->sign == 0 || a->len == 0) { *out = 0; return 1; }
    uint64_t limit = a->sign < 0 ? (uint64_t)INT64_MAX + 1u : (uint64_t)INT64_MAX;
    uint64_t acc = 0;
    for (int i = a->len - 1; i >= 0; i--) {
        uint64_t limb = a->d[i];
        if (acc > (limit - limb) / VB_BASE) return 0;
        acc = acc * VB_BASE + limb;
    }
    if (a->sign < 0) {
        *out = (acc == (uint64_t)INT64_MAX + 1u) ? INT64_MIN : -(int64_t)acc;
    } else {
        *out = (int64_t)acc;
    }
    return 1;
}
static int64_t vb_to_i64(VBigInt* a) {
    int64_t v;
    if (!vb_as_i64(a, &v)) vrt_rt_error("integer overflow");
    return v;
}
static double vb_to_f64(VBigInt* a) {
    if (!a) return 0.0;
    double r = 0.0;
    for (int i = a->len - 1; i >= 0; i--) r = r * (double)VB_BASE + (double)a->d[i];
    return a->sign < 0 ? -r : r;
}
static VBigInt* vb_from_f64(double d) {
    // Matches Go's int64(float) conversion on this platform (truncation,
    // saturating out-of-range, NaN per the hardware conversion).
    return vb_from_i64((int64_t)d);
}
static VBigInt* vb_pow(VBigInt* a, VBigInt* b) {
    a = vb_or_zero(a); b = vb_or_zero(b);
    if (b->sign < 0) {
        // The interpreter returns a float here; reachable only when the
        // exponent's sign is not known statically (a negative literal is
        // typed float by the checker and never reaches this function).
        return vb_from_f64(pow(vb_to_f64(a), vb_to_f64(b)));
    }
    int64_t e;
    if (!vb_as_i64(b, &e) || e > 100000) vrt_rt_error("exponent too large");
    return vb_pow_signed(a, e);
}

// ---- bigint string conversion ----
static int vb_is_space_c(char c) {
    return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f';
}
static void vb_trim_slice(VStr s, int64_t* lo, int64_t* hi) {
    int64_t a = 0, b = s.len;
    while (a < b && vb_is_space_c(s.data[a])) a++;
    while (b > a && vb_is_space_c(s.data[b - 1])) b--;
    *lo = a; *hi = b;
}
static VBigInt* vb_from_str(VStr s) {
    int64_t lo, hi;
    vb_trim_slice(s, &lo, &hi);
    int64_t i = lo;
    int sign = 1;
    if (i < hi && (s.data[i] == '+' || s.data[i] == '-')) {
        if (s.data[i] == '-') sign = -1;
        i++;
    }
    if (i >= hi) vb_raise_invalid("bigint: invalid integer ", s);
    for (int64_t j = i; j < hi; j++) {
        if (s.data[j] < '0' || s.data[j] > '9') vb_raise_invalid("bigint: invalid integer ", s);
    }
    VBigInt* r = vb_zero();
    int64_t pos = i;
    int first = (int)((hi - i) % 9);
    if (first == 0) first = 9;
    int chunk_idx = 0;
    while (pos < hi) {
        int clen = chunk_idx == 0 ? first : 9;
        uint32_t chunk = 0;
        for (int k = 0; k < clen; k++) chunk = chunk * 10u + (uint32_t)(s.data[pos + k] - '0');
        if (chunk_idx > 0) vb_mag_mul_small_ip(r, VB_BASE);
        vb_mag_add_small_ip(r, chunk);
        pos += clen;
        chunk_idx++;
    }
    if (r->len) r->sign = sign;
    return r;
}
static VStr vb_to_str(VBigInt* a) {
    a = vb_or_zero(a);
    if (a->sign == 0 || a->len == 0) {
        char* p = (char*)malloc(2);
        if (!p) vrt_die("out of memory");
        p[0] = '0'; p[1] = '\0';
        return v_str_lit(p, 1);
    }
    int top = (int)a->d[a->len - 1];
    int topd = 1;
    for (int t = top; t >= 10; t /= 10) topd++;
    int n = topd + (a->len - 1) * 9 + (a->sign < 0 ? 1 : 0);
    char* p = (char*)malloc((size_t)n + 1);
    if (!p) vrt_die("out of memory");
    char* w = p;
    if (a->sign < 0) *w++ = '-';
    {
        char tmp[16]; int tn = 0; int t = top;
        while (t) { tmp[tn++] = (char)('0' + t % 10); t /= 10; }
        while (tn) *w++ = tmp[--tn];
    }
    for (int i = a->len - 2; i >= 0; i--) {
        uint32_t limb = a->d[i];
        for (int k = 8; k >= 0; k--) { w[k] = (char)('0' + (int)(limb % 10u)); limb /= 10u; }
        w += 9;
    }
    *w = '\0';
    return v_str_lit(p, (int64_t)(w - p));
}

// ---- decimals: normalized rationals num/den (den > 0, gcd = 1) ----
static VDecimal* vd_alloc(void) {
    VDecimal* r = (VDecimal*)malloc(sizeof(VDecimal));
    if (!r) vrt_die("out of memory");
    r->num = NULL; r->den = NULL;
    return r;
}
static VDecimal* vd_zero(void) {
    VDecimal* r = vd_alloc();
    r->num = vb_zero();
    r->den = vb_from_i64(1);
    return r;
}
static VDecimal* vd_or_zero(VDecimal* a) { return a ? a : vd_zero(); }
static int vd_is_zero(VDecimal* a) { return !a || !a->num || a->num->sign == 0; }
static VDecimal* vd_clone(VDecimal* a) {
    a = vd_or_zero(a);
    VDecimal* r = vd_alloc();
    r->num = vb_clone(a->num);
    r->den = vb_clone(a->den);
    return r;
}
// Takes ownership of fresh num/den and normalizes them.
static VDecimal* vd_make(VBigInt* num, VBigInt* den) {
    if (!den || den->sign == 0) vrt_rt_error("division by zero");
    if (!num) num = vb_zero();
    if (den->sign < 0) {
        den->sign = -den->sign;
        if (num->len) num->sign = -num->sign;
    }
    VDecimal* r = vd_alloc();
    if (num->sign == 0 || num->len == 0) {
        r->num = vb_zero();
        r->den = vb_from_i64(1);
        return r;
    }
    if (!(den->len == 1 && den->d[0] == 1)) {
        VBigInt* g = vb_gcd_mag(num, den);
        if (!(g->len == 1 && g->d[0] == 1)) {
            VBigInt* q1; VBigInt* r1; VBigInt* q2; VBigInt* r2;
            vb_divmod(num, g, &q1, &r1);
            vb_divmod(den, g, &q2, &r2);
            num = q1; den = q2;
        }
    }
    r->num = num; r->den = den;
    return r;
}
static VDecimal* vd_from_i64(int64_t v) { return vd_make(vb_from_i64(v), vb_from_i64(1)); }
static VDecimal* vd_from_bigint(VBigInt* a) { return vd_make(vb_clone(a), vb_from_i64(1)); }
static VBigInt* vb_from_decimal(VDecimal* a) {
    a = vd_or_zero(a);
    return vb_div(a->num, a->den);
}
static int64_t vd_to_i64(VDecimal* a) {
    // Truncate toward zero (big.Int Quo of num/den), then range-check.
    return vb_to_i64(vb_from_decimal(a));
}
static VDecimal* vd_neg(VDecimal* a) {
    VDecimal* r = vd_clone(a);
    if (r->num->len) r->num->sign = -r->num->sign;
    return r;
}
static VDecimal* vd_abs(VDecimal* a) {
    VDecimal* r = vd_clone(a);
    if (r->num->len && r->num->sign < 0) r->num->sign = 1;
    return r;
}
static int vd_cmp(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    VBigInt* l = vb_mul(a->num, b->den);
    VBigInt* r = vb_mul(b->num, a->den);
    return vb_cmp(l, r);
}
static double vd_to_f64(VDecimal* a) {
    a = vd_or_zero(a);
    return vb_to_f64(a->num) / vb_to_f64(a->den);
}
static VDecimal* vd_add(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    VBigInt* num = vb_add(vb_mul(a->num, b->den), vb_mul(b->num, a->den));
    VBigInt* den = vb_mul(a->den, b->den);
    return vd_make(num, den);
}
static VDecimal* vd_sub(VDecimal* a, VDecimal* b) { return vd_add(a, vd_neg(b)); }
static VDecimal* vd_mul(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    return vd_make(vb_mul(a->num, b->num), vb_mul(a->den, b->den));
}
static VDecimal* vd_div(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    if (vd_is_zero(b)) vrt_rt_error("division by zero");
    return vd_make(vb_mul(a->num, b->den), vb_mul(a->den, b->num));
}
static VDecimal* vd_mod(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    if (vd_is_zero(b)) vrt_rt_error("modulo by zero");
    // a - trunc(a/b)*b, as in decimalBinary.
    VDecimal* q = vd_div(a, b);
    VBigInt* tq = vb_div(q->num, q->den);
    return vd_sub(a, vd_mul(vd_from_bigint(tq), b));
}
static VDecimal* vd_from_f64(double d) {
    if (isnan(d)) vrt_rt_error("cannot convert NaN to decimal");
    if (isinf(d)) vrt_rt_error(signbit(d) ? "cannot convert -inf to decimal" : "cannot convert inf to decimal");
    if (d == 0.0) return vd_zero();
    int e = 0;
    (void)frexp(d, &e);
    int sign = signbit(d) ? -1 : 1;
    // Exact binary rational: mantissa (53 bits) times a power of two.
    double md = ldexp(fabs(d), 53 - e);
    uint64_t mant = (uint64_t)md;
    int64_t bexp = (int64_t)e - 53;
    VBigInt* nummag = vb_from_u64_mag(1, mant);
    VBigInt* num; VBigInt* den;
    if (bexp >= 0) {
        num = vb_mag_mul(nummag, vb_pow2_mag(bexp));
        den = vb_from_i64(1);
    } else {
        num = nummag;
        den = vb_pow2_mag(-bexp);
    }
    if (num->len) num->sign = sign;
    return vd_make(num, den);
}
static VDecimal* vd_pow(VDecimal* a, VDecimal* b) {
    a = vd_or_zero(a); b = vd_or_zero(b);
    if (!(b->den->len == 1 && b->den->d[0] == 1)) {
        // Non-integer exponent: the interpreter returns a float (only
        // reachable here when the exponent's type is not known statically).
        return vd_from_f64(pow(vd_to_f64(a), vd_to_f64(b)));
    }
    int64_t e;
    if (!vb_as_i64(b->num, &e) || e > 1000 || e < -1000) vrt_rt_error("exponent too large");
    if (e >= 0) {
        return vd_make(vb_pow_signed(a->num, e), vb_pow_mag(a->den, e));
    }
    if (a->num->sign == 0) vrt_rt_error("division by zero");
    VBigInt* invnum = vb_clone(a->den);
    if (a->num->sign < 0) invnum->sign = -1;
    VBigInt* invden = vb_clone(a->num);
    if (invden->len) invden->sign = 1;
    return vd_make(vb_pow_signed(invnum, -e), vb_pow_mag(invden, -e));
}

// Decimal string scanning (Go big.Rat.SetString forms). A digit run is
// digits of the base with single underscores between digits (one leading
// underscore is allowed right after a 0x/0b/0o prefix).
static int vb_digit_val(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'z') return c - 'a' + 10;
    if (c >= 'A' && c <= 'Z') return c - 'A' + 10;
    return -1;
}
static int vb_scan_digits(const char* s, int64_t* ppos, int64_t hi, int base, VBigInt* mant, int* ndigits, int allow_lead_us) {
    int64_t pos = *ppos;
    if (allow_lead_us && pos < hi && s[pos] == '_' && pos + 1 < hi) {
        int dv = vb_digit_val(s[pos + 1]);
        if (dv >= 0 && dv < base) pos++;
    }
    int count = 0;
    int prev_digit = 0;
    while (pos < hi) {
        char c = s[pos];
        int dv = vb_digit_val(c);
        if (dv >= 0 && dv < base) {
            vb_mag_mul_small_ip(mant, (uint32_t)base);
            vb_mag_add_small_ip(mant, (uint32_t)dv);
            pos++; count++; prev_digit = 1;
        } else if (c == '_') {
            if (!prev_digit) return 0;
            if (pos + 1 >= hi) return 0;
            int nd = vb_digit_val(s[pos + 1]);
            if (nd < 0 || nd >= base) return 0;
            pos++; prev_digit = 0;
        } else {
            break;
        }
    }
    *ppos = pos;
    *ndigits = count;
    return 1;
}
static VDecimal* vd_from_str(VStr orig) {
    int64_t lo, hi;
    vb_trim_slice(orig, &lo, &hi);
    const char* s = orig.data;
    int64_t pos = lo;
    int sign = 1;
    if (pos < hi && (s[pos] == '+' || s[pos] == '-')) {
        if (s[pos] == '-') sign = -1;
        pos++;
    }
    if (pos >= hi) vb_raise_invalid("decimal: invalid number ", orig);
    int base = 10;
    int prefixed = 0;
    if (hi - pos >= 2 && s[pos] == '0') {
        char pc = s[pos + 1];
        if (pc == 'x' || pc == 'X') { base = 16; prefixed = 1; }
        else if (pc == 'b' || pc == 'B') { base = 2; prefixed = 1; }
        else if (pc == 'o' || pc == 'O') { base = 8; prefixed = 1; }
        if (prefixed) pos += 2;
    }
    VBigInt* mant = vb_zero();
    int ndig_int = 0, ndig_frac = 0;
    if (!vb_scan_digits(s, &pos, hi, base, mant, &ndig_int, prefixed)) vb_raise_invalid("decimal: invalid number ", orig);
    int had_dot = 0;
    if (pos < hi && s[pos] == '.') {
        had_dot = 1; pos++;
        if (!vb_scan_digits(s, &pos, hi, base, mant, &ndig_frac, 0)) vb_raise_invalid("decimal: invalid number ", orig);
    }
    int64_t expv = 0;
    int had_exp = 0;
    if (pos < hi) {
        char c = s[pos];
        int is_exp = (base == 10) ? (c == 'e' || c == 'E') : (c == 'p' || c == 'P');
        if (is_exp) {
            had_exp = 1; pos++;
            int esign = 1;
            if (pos < hi && (s[pos] == '+' || s[pos] == '-')) {
                if (s[pos] == '-') esign = -1;
                pos++;
            }
            VBigInt* em = vb_zero();
            int nexp = 0;
            if (!vb_scan_digits(s, &pos, hi, 10, em, &nexp, 0)) vb_raise_invalid("decimal: invalid number ", orig);
            if (nexp == 0) vb_raise_invalid("decimal: invalid number ", orig);
            int64_t ev;
            if (!vb_as_i64(em, &ev) || ev > 1000000) vb_raise_invalid("decimal: invalid number ", orig);
            expv = (int64_t)esign * ev;
        }
    }
    if (pos < hi && s[pos] == '/' && !had_dot && !had_exp && ndig_int > 0) {
        pos++;
        VBigInt* denm = vb_zero();
        int nden = 0;
        if (!vb_scan_digits(s, &pos, hi, base, denm, &nden, 0)) vb_raise_invalid("decimal: invalid number ", orig);
        if (nden == 0 || pos != hi || denm->sign == 0) vb_raise_invalid("decimal: invalid number ", orig);
        VBigInt* num = vb_clone(mant);
        if (num->len) num->sign = sign;
        return vd_make(num, denm);
    }
    if (pos != hi) vb_raise_invalid("decimal: invalid number ", orig);
    if (ndig_int + ndig_frac == 0) vb_raise_invalid("decimal: invalid number ", orig);
    VBigInt* num; VBigInt* den;
    if (base == 10) {
        int64_t scale = expv - (int64_t)ndig_frac;
        if (scale >= 0) {
            num = vb_mag_mul(mant, vb_pow10(scale));
            den = vb_from_i64(1);
        } else {
            num = vb_clone(mant);
            den = vb_pow10(-scale);
        }
    } else {
        int bits_per = base == 16 ? 4 : (base == 8 ? 3 : 1);
        int64_t bexp = expv - (int64_t)bits_per * (int64_t)ndig_frac;
        if (bexp >= 0) {
            num = vb_mag_mul(mant, vb_pow2_mag(bexp));
            den = vb_from_i64(1);
        } else {
            num = vb_clone(mant);
            den = vb_pow2_mag(-bexp);
        }
    }
    if (num->len) num->sign = sign;
    return vd_make(num, den);
}

// decimalString from value.go: a terminating decimal when the reduced
// denominator is 2^a*5^b, otherwise the fraction a/b.
static VStr vd_to_str(VDecimal* a) {
    a = vd_or_zero(a);
    if (a->num->sign == 0 || a->num->len == 0) {
        char* p = (char*)malloc(2);
        if (!p) vrt_die("out of memory");
        p[0] = '0'; p[1] = '\0';
        return v_str_lit(p, 1);
    }
    VBigInt* den = vb_clone(a->den);
    if (den->len) den->sign = 1;
    int ca = vb_count_factor(&den, 2);
    int cb = vb_count_factor(&den, 5);
    if (!(den->len == 1 && den->d[0] == 1)) {
        VStr ns = vb_to_str(a->num);
        VStr ds = vb_to_str(a->den);
        char* p = (char*)malloc((size_t)(ns.len + 1 + ds.len + 1));
        if (!p) vrt_die("out of memory");
        memcpy(p, ns.data, (size_t)ns.len);
        p[ns.len] = '/';
        memcpy(p + ns.len + 1, ds.data, (size_t)ds.len);
        p[ns.len + 1 + ds.len] = '\0';
        return v_str_lit(p, ns.len + 1 + ds.len);
    }
    int scale = ca > cb ? ca : cb;
    VBigInt* scaled = vb_div(vb_mul(a->num, vb_pow10((int64_t)scale)), a->den);
    int64_t neg = scaled->sign < 0 ? 1 : 0;
    VBigInt* abs_scaled = vb_clone(scaled);
    if (abs_scaled->len) abs_scaled->sign = 1;
    VStr digs = vb_to_str(abs_scaled);
    int64_t need = digs.len;
    if (need <= (int64_t)scale) need = (int64_t)scale + 1;
    char* digits = (char*)malloc((size_t)need + 1);
    if (!digits) vrt_die("out of memory");
    memset(digits, '0', (size_t)(need - digs.len));
    memcpy(digits + (need - digs.len), digs.data, (size_t)digs.len);
    digits[need] = '\0';
    char* out;
    int64_t outlen;
    if (scale == 0) {
        outlen = neg + need;
        out = (char*)malloc((size_t)outlen + 1);
        if (!out) vrt_die("out of memory");
        char* w = out;
        if (neg) *w++ = '-';
        memcpy(w, digits, (size_t)need);
        w += need; *w = '\0';
    } else {
        int64_t intlen = need - (int64_t)scale;
        int64_t fraclen = (int64_t)scale;
        while (fraclen > 0 && digits[intlen + fraclen - 1] == '0') fraclen--;
        if (fraclen == 0) {
            outlen = neg + intlen;
            out = (char*)malloc((size_t)outlen + 1);
            if (!out) vrt_die("out of memory");
            char* w = out;
            if (neg) *w++ = '-';
            memcpy(w, digits, (size_t)intlen);
            w += intlen; *w = '\0';
        } else {
            outlen = neg + intlen + 1 + fraclen;
            out = (char*)malloc((size_t)outlen + 1);
            if (!out) vrt_die("out of memory");
            char* w = out;
            if (neg) *w++ = '-';
            memcpy(w, digits, (size_t)intlen);
            w += intlen;
            *w++ = '.';
            memcpy(w, digits + intlen, (size_t)fraclen);
            w += fraclen; *w = '\0';
        }
    }
    return v_str_lit(out, outlen);
}
static void v_print_bigint(VBigInt* a) {
    VStr s = vb_to_str(a);
    if (s.len > 0) fwrite(s.data, 1, (size_t)s.len, stdout);
}
static void v_print_decimal(VDecimal* a) {
    VStr s = vd_to_str(a);
    if (s.len > 0) fwrite(s.data, 1, (size_t)s.len, stdout);
}
static int vrt_cmp_bigintv(VBigInt* a, VBigInt* b) { return vb_cmp(a, b); }
static int vrt_cmp_decimalv(VDecimal* a, VDecimal* b) { return vd_cmp(a, b); }
static int vrt_cmp_bigintv_q(const void* a, const void* b) { return vb_cmp(*(VBigInt* const*)a, *(VBigInt* const*)b); }
static int vrt_cmp_decimalv_q(const void* a, const void* b) { return vd_cmp(*(VDecimal* const*)a, *(VDecimal* const*)b); }
`
