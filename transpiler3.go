// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strconv"
	"strings"
)

// ---------- Calls ----------

func (t *transpiler) genCallArgs(ex *CallExpr, paramTypes []*VType) []string {
	borrowOnly := false
	if ve, ok := ex.Fn.(*VarExpr); ok && t.lookupVar(ve.Name) == nil {
		switch ve.Name {
		case "print", "eprint", "str", "__vanta_str", "len", "type":
			borrowOnly = true
		}
	}
	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		code := t.genExpr(a)
		if !borrowOnly {
			t.markMovedGo(a)
		}
		var pt *VType
		if paramTypes != nil && i < len(paramTypes) {
			pt = paramTypes[i]
		} else {
			pt = t.typesOf(a)
		}
		args[i] = t.convert(code, t.typesOf(a), pt)
	}
	return args
}

func (t *transpiler) genCall(ex *CallExpr, span Span) string {
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		return t.genMethodCallEx(fe, ex, span)
	}
	if ve, ok := ex.Fn.(*VarExpr); ok {
		name := ve.Name
		// struct construction?
		if vt := t.typesOf(ve); vt != nil && vt.Kind == "structtype" {
			return t.genStructConstruct(vt.Name, ex, span)
		}
		vi := t.lookupVar(name)
		if vi != nil && vi.mod != nil {
			t.fail(span, "native backend: cannot call module '%s'", name)
		}
		if vi == nil {
			// constructors
			switch name {
			case "some", "Some":
				if len(ex.Args) == 1 {
					return "vOptNorm(" + t.genExpr(ex.Args[0]) + ")"
				}
			case "ok", "Ok":
				if len(ex.Args) == 1 {
					return "VResult{Ok: true, Val: " + t.genExpr(ex.Args[0]) + "}"
				}
			case "err", "Err":
				if len(ex.Args) == 1 {
					return "VResult{Ok: false, Val: " + t.genExpr(ex.Args[0]) + "}"
				}
			}
			if code, ok := t.genBuiltinCall(name, ex, span); ok {
				return code
			}
			if code, ok := t.genParityBuiltinCall(name, ex); ok {
				return code
			}
			t.fail(span, "native backend: undefined function '%s'", name)
		}
		// user function or closure variable
		if vi.typ != nil && vi.typ.Kind == "fn" {
			var pts []*VType
			if vi.typ != nil {
				pts = vi.typ.Params
			}
			args := t.genCallArgs(ex, pts)
			callName := vi.goName
			if len(vi.genNames) > 0 {
				callName += t.inferCallTypeArgs(vi, ex)
			}
			return callName + "(" + strings.Join(args, ", ") + ")"
		}
		if vi.typ != nil && vi.typ.Kind == "structtype" {
			return t.genStructConstruct(vi.typ.Name, ex, span)
		}
		if vi.typ == nil || vi.typ.Kind == "any" {
			parts := []string{vi.goName}
			for _, a := range ex.Args {
				parts = append(parts, t.genExpr(a))
			}
			return "vCall(" + strings.Join(parts, ", ") + ")"
		}
		t.fail(span, "native backend: cannot call '%s' (type %s)", name, vi.typ)
	}
	// general callee expression
	ft := t.typesOf(ex.Fn)
	code := t.genExpr(ex.Fn)
	if ft != nil && ft.Kind == "fn" && !isAnyReturningCall(code) {
		args := t.genCallArgs(ex, ft.Params)
		return "(" + code + ")(" + strings.Join(args, ", ") + ")"
	}
	parts := []string{code}
	for _, a := range ex.Args {
		parts = append(parts, t.genExpr(a))
	}
	return "vCall(" + strings.Join(parts, ", ") + ")"
}

func (t *transpiler) genBuiltinCall(name string, ex *CallExpr, span Span) (string, bool) {
	raw := func(i int) string {
		if i < len(ex.Args) {
			return t.genExpr(ex.Args[i])
		}
		return "nil"
	}
	joinArgs := func() string {
		parts := make([]string, len(ex.Args))
		for i := range ex.Args {
			parts[i] = raw(i)
		}
		return strings.Join(parts, ", ")
	}
	convArg := func(i int, to *VType) string {
		if i >= len(ex.Args) {
			return "nil"
		}
		return t.convert(raw(i), t.typesOf(ex.Args[i]), to)
	}
	switch name {
	case "print":
		return "vPrint(" + joinArgs() + ")", true
	case "eprint":
		return "vEprint(" + joinArgs() + ")", true
	case "len":
		return "vLen(" + raw(0) + ")", true
	case "str", "__vanta_str":
		return "vStr(" + raw(0) + ")", true
	case "int":
		return "vPInt(" + raw(0) + ")", true
	case "float":
		return "vPFloat(" + raw(0) + ")", true
	case "bool":
		return "vTruthy(" + raw(0) + ")", true
	case "type", "typeof":
		return "vTypeName(" + raw(0) + ")", true
	case "abs":
		return "vAbs(" + raw(0) + ")", true
	case "min":
		return "vMinMax(true, " + joinArgs() + ")", true
	case "max":
		return "vMinMax(false, " + joinArgs() + ")", true
	case "sum":
		return "vSumList(" + raw(0) + ")", true
	case "range", "__range":
		return "vRangeList([]any{" + joinArgs() + "}, false)", true
	case "__range_incl":
		return "vRangeList([]any{" + joinArgs() + "}, true)", true
	case "map":
		return "vMapList(" + raw(0) + ", " + t.adapter1(ex.Args[1]) + ")", true
	case "filter":
		return "vFilterList(" + raw(0) + ", " + t.adapter1(ex.Args[1]) + ")", true
	case "reduce":
		return "vReduceList(" + raw(0) + ", " + t.adapter2(ex.Args[1]) + ", " + raw(2) + ")", true
	case "sorted":
		return "vSortedList(" + raw(0) + ")", true
	case "keys":
		return "vKeysOf(" + raw(0) + ")", true
	case "values":
		return "vValuesOf(" + raw(0) + ")", true
	case "contains":
		return "vContains(" + raw(0) + ", " + raw(1) + ")", true
	case "push":
		return "vPush(" + raw(0) + ", " + raw(1) + ")", true
	case "pop":
		return "vCallMethod(" + raw(0) + ", \"pop\")", true
	case "join":
		return "vJoinList(" + raw(0) + ", " + raw(1) + ")", true
	case "split":
		return "vSplitStr(" + raw(0) + ", " + raw(1) + ")", true
	case "exit":
		code := "0"
		if len(ex.Args) > 0 {
			code = "int(" + convArg(0, tInt) + ")"
		}
		return "os.Exit(" + code + ")", true
	case "input":
		prompt := ""
		if len(ex.Args) > 0 {
			prompt = "fmt.Fprint(os.Stdout, " + convArg(0, tString) + "); "
		}
		return "(func() any { " + prompt + "return vReadline() })()", true
	case "__make_chan":
		if len(ex.Args) == 0 {
			return "make(chan any)", true
		}
		return "vMakeChan(" + convArg(0, tInt) + ")", true
	case "int8":
		return "pWrapInt(" + raw(0) + ", 8, false)", true
	case "int16":
		return "pWrapInt(" + raw(0) + ", 16, false)", true
	case "int32":
		return "pWrapInt(" + raw(0) + ", 32, false)", true
	case "int64":
		return "pWrapInt(" + raw(0) + ", 64, false)", true
	case "uint8":
		return "pWrapInt(" + raw(0) + ", 8, true)", true
	case "uint16":
		return "pWrapInt(" + raw(0) + ", 16, true)", true
	case "uint32":
		return "pWrapInt(" + raw(0) + ", 32, true)", true
	case "uint64":
		return "pWrapInt(" + raw(0) + ", 64, true)", true
	case "wrapping_add":
		return "pWrapAdd(" + convArg(0, tInt) + ", " + convArg(1, tInt) + ")", true
	case "wrapping_sub":
		return "pWrapSub(" + convArg(0, tInt) + ", " + convArg(1, tInt) + ")", true
	case "wrapping_mul":
		return "pWrapMul(" + convArg(0, tInt) + ", " + convArg(1, tInt) + ")", true
	case "set":
		return "pMakeSet(" + joinArgs() + ")", true
	case "bigint":
		return "pBigIntOf(" + raw(0) + ")", true
	case "decimal":
		return "pDecimalOf(" + raw(0) + ")", true
	case "assert":
		msg := "nil"
		if len(ex.Args) > 1 {
			msg = raw(1)
		}
		return "pAssert(" + raw(0) + ", " + msg + ")", true
	case "assert_eq":
		msg := "nil"
		if len(ex.Args) > 2 {
			msg = raw(2)
		}
		return "pAssertEq(" + raw(0) + ", " + raw(1) + ", " + msg + ")", true
	case "assert_ne":
		msg := "nil"
		if len(ex.Args) > 2 {
			msg = raw(2)
		}
		return "pAssertNe(" + raw(0) + ", " + raw(1) + ", " + msg + ")", true
	case "sleep":
		return "pTimeSleep(" + raw(0) + ")", true
	case "__vanta_ret":
		return "vCtlRet{V: " + raw(0) + "}", true
	case "__is_ret":
		return "(func() bool { _, ok := (" + raw(0) + ").(vCtlRet); return ok })()", true
	case "__ret_val":
		return "(func() any { __t := " + raw(0) + "; if __c, ok := __t.(vCtlRet); ok { return __c.V }; return __t })()", true
	case "some", "Some":
		return "vOptNorm(" + raw(0) + ")", true
	case "ok", "Ok":
		return "VResult{Ok: true, Val: " + raw(0) + "}", true
	case "err", "Err":
		return "VResult{Ok: false, Val: " + raw(0) + "}", true
	case "enumerate":
		return "vEnumerate(" + raw(0) + ")", true
	case "zip":
		return "vZip(" + raw(0) + ", " + raw(1) + ")", true
	case "dbg":
		return "pDbg(" + raw(0) + ")", true
	case "copy":
		return t.convert("pCopyAny(any("+raw(0)+"))", tAny, t.typesOf(ex)), true
	case "memo_stats":
		if ve, ok := ex.Args[0].(*VarExpr); ok {
			if vi := t.lookupVar(ve.Name); vi != nil {
				return fmt.Sprintf("pMemoStats(%q)", vi.goName), true
			}
		}
		return `pMemoStats("")`, true
	case "memo_clear":
		if ve, ok := ex.Args[0].(*VarExpr); ok {
			if vi := t.lookupVar(ve.Name); vi != nil {
				return fmt.Sprintf("pMemoClear(%q)", vi.goName), true
			}
		}
		return "", true
	}
	return "", false
}

func (t *transpiler) adapter1(fnExpr Expr) string {
	ft := t.typesOf(fnExpr)
	code := t.genExpr(fnExpr)
	if ft != nil && ft.Kind == "fn" && len(ft.Params) >= 1 {
		conv := t.convert("a", tAny, ft.Params[0])
		if fnValueIsVoid(code, ft) {
			return fmt.Sprintf("func(a any) any { (%s)(%s); return nil }", code, conv)
		}
		return fmt.Sprintf("func(a any) any { return (%s)(%s) }", code, conv)
	}
	return fmt.Sprintf("func(a any) any { return vCall1(%s, a) }", code)
}

func (t *transpiler) adapter2(fnExpr Expr) string {
	ft := t.typesOf(fnExpr)
	code := t.genExpr(fnExpr)
	if ft != nil && ft.Kind == "fn" && len(ft.Params) >= 2 {
		c1 := t.convert("a", tAny, ft.Params[0])
		c2 := t.convert("b", tAny, ft.Params[1])
		if fnValueIsVoid(code, ft) {
			return fmt.Sprintf("func(a, b any) any { (%s)(%s, %s); return nil }", code, c1, c2)
		}
		return fmt.Sprintf("func(a, b any) any { return (%s)(%s, %s) }", code, c1, c2)
	}
	return fmt.Sprintf("func(a, b any) any { return vCall2(%s, a, b) }", code)
}

func (t *transpiler) genStructConstruct(name string, ex *CallExpr, span Span) string {
	prefer := -1
	if t.curMod != nil {
		prefer = t.curMod.idx
	}
	gi := t.structInfoFor(name, prefer)
	if gi == nil {
		t.fail(span, "native backend: unknown struct '%s'", name)
	}
	hasNamed := false
	for _, n := range ex.ArgNames {
		if n != "" {
			hasNamed = true
		}
	}
	// the field each argument initializes
	argField := make([]int, len(ex.Args))
	if !hasNamed {
		if len(ex.Args) != len(gi.fields) {
			t.fail(span, "struct %s expects %d field(s), got %d", name, len(gi.fields), len(ex.Args))
		}
		for i := range ex.Args {
			argField[i] = i
		}
	} else {
		for i := range ex.Args {
			fname := ""
			if i < len(ex.ArgNames) {
				fname = ex.ArgNames[i]
			}
			if fname == "" {
				t.fail(span, "native backend: mixed named/positional struct args")
			}
			idx, ok := gi.fieldIdx[fname]
			if !ok {
				t.fail(span, "struct %s has no field '%s'", name, fname)
			}
			argField[i] = idx
		}
	}
	// type arguments of a generic struct: from the checker's type of the
	// literal, else from the argument types (inside a generic function they
	// are the function's own type parameters)
	typeArgs := ""
	subst := map[string]*VType{}
	if len(gi.generics) > 0 {
		var rtArgs []*VType
		if rt := t.typesOf(ex); rt != nil && len(rt.TypeArgs) == len(gi.generics) {
			rtArgs = rt.TypeArgs
		}
		if w := t.litWant[ex]; w != nil && w.Name == name && len(w.TypeArgs) == len(gi.generics) {
			rtArgs = append([]*VType(nil), rtArgs...)
			for i, a := range w.TypeArgs {
				if i >= len(rtArgs) {
					rtArgs = append(rtArgs, nil)
				}
				if rtArgs[i] == nil || rtArgs[i].Kind == "any" {
					rtArgs[i] = a
				}
			}
		}
		bound := map[string]*VType{}
		for i, a := range ex.Args {
			nativeBindTypeVars(gi.fields[argField[i]].typ, t.nativeGenericArgType(a), bound)
		}
		ta := make([]string, len(gi.generics))
		for i, gn := range gi.generics {
			var at *VType
			if rtArgs != nil && rtArgs[i] != nil && rtArgs[i].Kind != "any" {
				at = rtArgs[i]
			} else if b, ok := bound[gn]; ok {
				at = b
			}
			if at != nil {
				subst[gn] = at
				ta[i] = t.goType(at)
			} else {
				ta[i] = "any"
			}
		}
		typeArgs = "[" + strings.Join(ta, ", ") + "]"
	}
	values := map[string]string{}
	for i, a := range ex.Args {
		f := gi.fields[argField[i]]
		ft := f.typ
		if len(subst) > 0 {
			ft = substTypeVarsDeep(ft, subst)
		}
		values[f.vanta] = t.convert(t.genExpr(a), t.typesOf(a), ft)
	}
	var parts []string
	for _, f := range gi.fields {
		v, ok := values[f.vanta]
		if !ok {
			t.fail(span, "missing field '%s' for struct %s", f.vanta, name)
		}
		parts = append(parts, f.goName+": "+v)
	}
	return gi.goName + typeArgs + "{" + strings.Join(parts, ", ") + "}"
}

// nativeBindTypeVars records what each type parameter in pat stands for in
// actual (a known type or a type parameter of the enclosing generic
// function); unknown (any) parts bind nothing.
func nativeBindTypeVars(pat, actual *VType, m map[string]*VType) {
	if pat == nil || actual == nil || actual.Kind == "any" {
		return
	}
	if pat.Kind == "typevar" {
		if _, ok := m[pat.Name]; !ok {
			m[pat.Name] = actual
		}
		return
	}
	if pat.Elem != nil && actual.Elem != nil {
		nativeBindTypeVars(pat.Elem, actual.Elem, m)
	}
	if pat.Key != nil && actual.Key != nil {
		nativeBindTypeVars(pat.Key, actual.Key, m)
	}
	if pat.Val != nil && actual.Val != nil {
		nativeBindTypeVars(pat.Val, actual.Val, m)
	}
	if (pat.Kind == "fn" || pat.Kind == "tuple") && pat.Kind == actual.Kind && len(pat.Params) == len(actual.Params) {
		for i := range pat.Params {
			nativeBindTypeVars(pat.Params[i], actual.Params[i], m)
		}
		if pat.Ret != nil && actual.Ret != nil && actual.Ret.Kind != "void" {
			nativeBindTypeVars(pat.Ret, actual.Ret, m)
		}
	}
	if (pat.Kind == "struct" || pat.Kind == "enum") && pat.Kind == actual.Kind && pat.Name == actual.Name && len(pat.TypeArgs) == len(actual.TypeArgs) {
		for i := range pat.TypeArgs {
			nativeBindTypeVars(pat.TypeArgs[i], actual.TypeArgs[i], m)
		}
	}
}

// genMethodCallEx handles calls whose callee is a field access.
func (t *transpiler) genMethodCallEx(fe *FieldExpr, ex *CallExpr, span Span) string {
	// module member?
	if ve, ok := fe.Obj.(*VarExpr); ok {
		if vi := t.lookupVar(ve.Name); vi != nil && vi.mod != nil {
			return t.genModuleMemberCall(vi.mod, fe.Name, ex, span)
		}
	}
	recvType := t.effectiveRecvType(fe.Obj, t.typesOf(fe.Obj))
	if fe.Optional && recvType != nil && recvType.Kind == "none" {
		return "(func() any { _ = " + t.genExpr(fe.Obj) + "; return nil })()"
	}
	if fe.Optional {
		recvCode := t.genExpr(fe.Obj)
		innerT := recvType
		if recvType != nil && recvType.Kind == "option" {
			innerT = recvType.Elem
		}
		if innerT == nil {
			innerT = tAny
		}
		// options are flat: a present receiver is the value itself
		core := t.genMethodCallCore(t.convert("__r", tAny, innerT), innerT, fe.Name, ex, span, fe)
		return "(func() any { __r := vOptNorm(any(" + recvCode + ")); if __r == nil { return nil }; return " + core + " })()"
	}
	recvCode := t.genExpr(fe.Obj)
	return t.genMethodCallCore(recvCode, recvType, fe.Name, ex, span, fe)
}

func (t *transpiler) genMethodCallCore(recvCode string, recvType *VType, name string, ex *CallExpr, span Span, fe *FieldExpr) string {
	if recvType == nil {
		recvType = tAny
	}
	refCode := ""
	if recvType.Kind == "ref" {
		refCode = recvCode
		recvCode = t.convert("vDeref("+recvCode+")", tAny, recvType.Elem)
		recvType = recvType.Elem
		if recvType == nil {
			recvType = tAny
		}
	}
	if recvType.Kind == "option" && optionMethods[name] {
		// option methods are resolved statically: the receiver is the
		// present value itself or nil
		all := []string{"any(" + recvCode + ")", strconv.Quote(name)}
		for _, a := range ex.Args {
			all = append(all, t.genExpr(a))
		}
		return t.convert("vOptMethod("+strings.Join(all, ", ")+")", tAny, t.typesOf(ex))
	}
	if recvType.Kind == "arena" {
		switch name {
		case "alloc":
			if len(ex.Args) == 1 {
				argT := t.typesOf(ex.Args[0])
				argCode := t.convert(t.genExpr(ex.Args[0]), argT, argT)
				return "pArenaAlloc(" + recvCode + ", " + argCode + ")"
			}
		case "free":
			return "pArenaFree(" + recvCode + ")"
		}
	}
	if recvType.Kind == "enumtype" {
		ei := t.enumInfoFor(recvType.Name, t.curMod.idx)
		if ei == nil {
			t.fail(span, "native backend: unknown enum '%s'", recvType.Name)
		}
		fts := ei.variants[name]
		args := t.genCallArgs(ex, fts)
		if len(args) == 0 {
			return fmt.Sprintf("%s{Variant: %q}", ei.goName, name)
		}
		return fmt.Sprintf("%s{Variant: %q, Fields: []any{%s}}", ei.goName, name, strings.Join(args, ", "))
	}
	recvCode = t.structRecv(recvCode, recvType)
	if recvType.Kind == "enum" {
		ei := t.enumInfoFor(recvType.Name, t.curMod.idx)
		if ei != nil {
			if sig, ok := ei.methods[name]; ok {
				var pts []*VType
				if len(sig.Params) > 0 {
					pts = sig.Params[1:]
				}
				// enum methods are not generic in Go: their type
				// variables are any
				erased := make([]*VType, len(pts))
				for i := range pts {
					erased[i] = t.eraseOuterTypeVars(pts[i])
				}
				pts = erased
				args := t.genCallArgs(ex, pts)
				return recvCode + "." + goFieldName(name) + "(" + strings.Join(args, ", ") + ")"
			}
		}
	}
	// struct methods / fields
	if recvType.Kind == "struct" {
		gi := t.structInfoFor(recvType.Name, t.curMod.idx)
		if gi != nil {
			if sig, ok := gi.methods[name]; ok {
				if md := t.findMethodDecl(gi, name); md != nil && len(md.Generics) > 0 {
					return t.genGenericMethodCall(gi, md, sig, recvCode, recvType, ex, fe, span)
				}
				var pts []*VType
				if len(sig.Params) > 0 {
					pts = sig.Params[1:]
				}
				args := t.genCallArgs(ex, pts)
				argStr := strings.Join(args, ", ")
				if gi.pointer[name] && refCode != "" {
					// self-mutating method through a reference: call it on the
					// referent's value and store the result back through the
					// reference
					retGo, retKw, resDecl := "", "", ""
					if sig.Ret != nil && sig.Ret.Kind != "void" {
						retGo = " " + t.goType(sig.Ret)
						retKw = "return __res"
						resDecl = "__res := "
					}
					st := t.goType(recvType)
					return "(func()" + retGo + " { __p := any(" + refCode + "); __r := vAssert[" + st + "](vDeref(__p)); " +
						resDecl + "__r." + goFieldName(name) + "(" + argStr + "); if __pr, __ok := __p.(*VRef); __ok && __pr.Mut { __pr.Set(__r) }; " + retKw + " })()"
				}
				if gi.pointer[name] && !isVarExpr(fe.Obj) && t.addressableFieldPath(fe.Obj) && !strings.ContainsAny(recvCode, "()[") {
					// a field path through struct values rooted at a variable
					// is addressable in Go: the method modifies it in place
					return recvCode + "." + goFieldName(name) + "(" + argStr + ")"
				}
				if gi.pointer[name] && !isVarExpr(fe.Obj) {
					// self-mutating method on a non-variable receiver: call
					// it on a copy; for an indexed element (whose Go value
					// is not addressable at all) store the copy back
					retGo, retKw, resDecl := "", "", ""
					if sig.Ret != nil && sig.Ret.Kind != "void" {
						retGo = " " + t.goType(sig.Ret)
						retKw = "return __res"
						resDecl = "__res := "
					}
					if ie, ok := fe.Obj.(*IndexExpr); ok && !fe.Optional {
						st := t.goType(recvType)
						return "(func()" + retGo + " { __o := any(" + t.genExpr(ie.Obj) + "); __i := any(" + t.genExpr(ie.Index) + "); __r := vAssert[" + st + "](vIndex(__o, __i)); " +
							resDecl + "__r." + goFieldName(name) + "(" + argStr + "); vSetIndex(__o, __i, __r); " + retKw + " })()"
					}
					return "(func()" + retGo + " { __r := " + recvCode + "; " + resDecl + "__r." + goFieldName(name) + "(" + argStr + "); " + retKw + " })()"
				}
				if c, ok := t.tempReceiverDropCall(gi, recvCode, recvType, name, argStr, sig, fe); ok {
					return c
				}
				return recvCode + "." + goFieldName(name) + "(" + argStr + ")"
			}
			if idx, ok := gi.fieldIdx[name]; ok {
				f := gi.fields[idx]
				if f.typ != nil && f.typ.Kind == "fn" {
					rc := recvCode
					if t.usesArena || (t.curMod != nil && t.curMod.taints[fe] != 0) {
						rc = "pArenaTouch(" + rc + ")"
					}
					args := t.genCallArgs(ex, f.typ.Params)
					return "(" + rc + "." + f.goName + ")(" + strings.Join(args, ", ") + ")"
				}
				t.fail(span, "native backend: field '%s' of %s is not callable", name, recvType.Name)
			}
		}
	}
	// list fast paths for variable receivers
	if recvType.Kind == "list" && isVarExpr(fe.Obj) {
		switch name {
		case "push", "append":
			return "(func() *VList { " + recvCode + ".Elems = append(" + recvCode + ".Elems, " + t.argRaw(ex, 0) + "); return " + recvCode + " })()"
		case "pop":
			return "(func() any { if len(" + recvCode + ".Elems) == 0 { return nil }; __e := " + recvCode + ".Elems[len(" + recvCode + ".Elems)-1]; " + recvCode + ".Elems = " + recvCode + ".Elems[:len(" + recvCode + ".Elems)-1]; return __e })()"
		case "len":
			return "int64(len(" + recvCode + ".Elems))"
		case "sum":
			return "vSumList(" + recvCode + ")"
		}
	}
	// string fast paths
	if recvType.Kind == "string" && (isVarExpr(fe.Obj) || isCallExprNode(fe.Obj)) {
		if !isVarExpr(fe.Obj) {
			recvCode = t.convert(recvCode, tAny, tString)
		}
		switch name {
		case "upper":
			return "strings.ToUpper(" + recvCode + ")"
		case "lower":
			return "strings.ToLower(" + recvCode + ")"
		case "trim":
			return "strings.TrimSpace(" + recvCode + ")"
		case "trim_left", "ltrim":
			return "strings.TrimLeft(" + recvCode + ", \" \\t\\r\\n\")"
		case "trim_right", "rtrim":
			return "strings.TrimRight(" + recvCode + ", \" \\t\\r\\n\")"
		case "contains":
			return "strings.Contains(" + recvCode + ", " + t.argCode(ex, 0, tString) + ")"
		case "starts_with":
			return "strings.HasPrefix(" + recvCode + ", " + t.argCode(ex, 0, tString) + ")"
		case "ends_with":
			return "strings.HasSuffix(" + recvCode + ", " + t.argCode(ex, 0, tString) + ")"
		case "replace":
			return "strings.ReplaceAll(" + recvCode + ", " + t.argCode(ex, 0, tString) + ", " + t.argCode(ex, 1, tString) + ")"
		case "repeat":
			return "pStringsRepeat(" + recvCode + ", " + t.argRaw(ex, 0) + ")"
		case "split":
			return "pStringsSplit(" + recvCode + ", " + t.argRaw(ex, 0) + ")"
		case "join":
			return "pStringsJoin(" + t.argRaw(ex, 0) + ", " + recvCode + ")"
		case "len":
			return "int64(len([]rune(" + recvCode + ")))"
		}
	}
	if recvType.Kind == "http-server" && name == "addr" {
		return recvCode + ".Addr"
	}
	if recvType.Kind == "listener" && name == "addr" {
		return recvCode + ".L.Addr().String()"
	}
	// typed array fast paths (native []int64/[]float64/[]byte locals)
	if !t.usesArena && recvType.Kind == "array" && isVarExpr(fe.Obj) {
		elemGo := map[string]string{"i64": "int64", "f64": "float64", "u8": "int64"}[recvType.Name]
		_ = elemGo
		switch name {
		case "len":
			return "int64(len(" + recvCode + "))"
		case "get":
			h := map[string]string{"i64": "pIdxI64", "f64": "pIdxF64", "u8": "pIdxU8"}[recvType.Name]
			if h != "" {
				return h + "(" + recvCode + ", " + t.argRaw(ex, 0) + ")"
			}
		case "set":
			h := map[string]string{"i64": "pSetIdxI64", "f64": "pSetIdxF64", "u8": "pSetIdxU8"}[recvType.Name]
			if h != "" {
				return h + "(" + recvCode + ", " + t.argRaw(ex, 0) + ", " + t.argRaw(ex, 1) + ")"
			}
		case "push":
			switch recvType.Name {
			case "i64":
				return "(func() []int64 { " + recvCode + " = append(" + recvCode + ", " + t.argCode(ex, 0, tInt) + "); return " + recvCode + " })()"
			case "f64":
				return "(func() []float64 { " + recvCode + " = append(" + recvCode + ", " + t.argCode(ex, 0, tFloat) + "); return " + recvCode + " })()"
			case "u8":
				return "(func() []byte { " + recvCode + " = append(" + recvCode + ", byte(" + t.argCode(ex, 0, tInt) + ")); return " + recvCode + " })()"
			}
		case "sum":
			switch recvType.Name {
			case "i64":
				return "pSumI64(" + recvCode + ")"
			case "f64":
				return "pSumF64(" + recvCode + ")"
			case "u8":
				return "(func() int64 { __t := int64(0); for _, __x := range " + recvCode + " { __t += int64(__x) }; return __t })()"
			}
		case "min", "max":
			isMin := name == "min"
			fnName := "pMin"
			if !isMin {
				fnName = "pMax"
			}
			switch recvType.Name {
			case "i64":
				return fnName + "I64(" + recvCode + ")"
			case "f64":
				return fnName + "F64(" + recvCode + ")"
			case "u8":
				cmpOp := "<"
				if !isMin {
					cmpOp = ">"
				}
				return "(func() int64 { if len(" + recvCode + ") == 0 { vThrowf(\"" + name + " of empty array\") }; __m := int64(" + recvCode + "[0]); for _, __x := range " + recvCode + " { if int64(__x) " + cmpOp + " __m { __m = int64(__x) } }; return __m })()"
			}
		case "to_list":
			switch recvType.Name {
			case "i64":
				return "pIntsToList(" + recvCode + ")"
			case "f64":
				return "pFloatsToList(" + recvCode + ")"
			case "u8":
				return "pBytesToList(" + recvCode + ")"
			}
		}
	}
	// generic dispatch (lists/maps/options/results/fibers/any)
	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		args[i] = t.genExpr(a)
	}
	all := append([]string{recvCode, strconv.Quote(name)}, args...)
	return "vCallMethod(" + strings.Join(all, ", ") + ")"
}

func (t *transpiler) argCode(ex *CallExpr, i int, to *VType) string {
	if i >= len(ex.Args) {
		return "nil"
	}
	return t.convert(t.genExpr(ex.Args[i]), t.typesOf(ex.Args[i]), to)
}

func (t *transpiler) argRaw(ex *CallExpr, i int) string {
	if i >= len(ex.Args) {
		return "nil"
	}
	return t.genExpr(ex.Args[i])
}

func isCallExprNode(e Expr) bool {
	_, ok := e.(*CallExpr)
	return ok
}

// addressableFieldPath reports whether e is `v.f.g...` where every step
// selects a field of a struct value (so the Go expression is addressable).
func (t *transpiler) addressableFieldPath(e Expr) bool {
	fe, ok := e.(*FieldExpr)
	if !ok || fe.Optional {
		return false
	}
	ot := t.effectiveRecvType(fe.Obj, t.typesOf(fe.Obj))
	if ot == nil || ot.Kind != "struct" {
		return false
	}
	return isVarExpr(fe.Obj) || t.addressableFieldPath(fe.Obj)
}

func isVarExpr(e Expr) bool {
	_, ok := e.(*VarExpr)
	return ok
}

func (t *transpiler) genModuleMemberCall(ref *moduleRef, name string, ex *CallExpr, span Span) string {
	if ref.stdlib != "" {
		return t.genStdlibCall(ref.stdlib, name, ex, span)
	}
	mod := t.mods[ref.idx]
	// struct construction via member?
	if vt := t.typesOf(ex.Fn); vt != nil && vt.Kind == "structtype" {
		return t.genStructConstruct(vt.Name, ex, span)
	}
	if sig, ok := mod.fnSigs[name]; ok {
		args := t.genCallArgs(ex, sig.Params)
		return mod.fnPrefix() + goIdent(name) + "(" + strings.Join(args, ", ") + ")"
	}
	if vi, ok := mod.globals[name]; ok && vi.typ != nil && vi.typ.Kind == "fn" {
		args := t.genCallArgs(ex, vi.typ.Params)
		return vi.goName + "(" + strings.Join(args, ", ") + ")"
	}
	// struct in module without recorded structtype (fallback)
	for _, st := range mod.prog {
		if sd, ok := st.(*StructDecl); ok && sd.Name == name {
			return t.genStructConstruct(name, ex, span)
		}
	}
	t.fail(span, "native backend: module has no callable member '%s'", name)
	return "nil"
}

func (t *transpiler) genStdlibCall(stdlib, name string, ex *CallExpr, span Span) string {
	raw := func(i int) string { return t.argRaw(ex, i) }
	pair := func() (string, string) { return raw(0), raw(1) }
	switch stdlib {
	case "crypto":
		switch name {
		case "sha256_hex":
			return "pCryptoSha256Hex(" + raw(0) + ")"
		case "sha1_hex":
			return "pCryptoSha1Hex(" + raw(0) + ")"
		case "md5_hex":
			return "pCryptoMd5Hex(" + raw(0) + ")"
		case "hmac_sha256_hex":
			a, b := pair()
			return "pCryptoHmacSha256Hex(" + a + ", " + b + ")"
		case "sha512_hex":
			return "pCryptoSha512Hex(" + raw(0) + ")"
		case "sha256":
			return "pCryptoSha256(" + raw(0) + ")"
		case "sha512":
			return "pCryptoSha512(" + raw(0) + ")"
		case "pbkdf2":
			return "pCryptoPbkdf2(" + raw(0) + ", " + raw(1) + ", " + raw(2) + ", " + raw(3) + ")"
		case "random_bytes":
			return "pRandomBytes(" + raw(0) + ")"
		}
	case "encoding":
		switch name {
		case "base64_encode":
			return "pEncodingBase64Encode(" + raw(0) + ")"
		case "base64_decode":
			return "pEncodingBase64Decode(" + raw(0) + ")"
		case "base64_url_encode":
			return "pEncodingBase64URLEncode(" + raw(0) + ")"
		case "base64_url_decode":
			return "pEncodingBase64URLDecode(" + raw(0) + ")"
		case "hex_encode":
			return "pEncodingHexEncode(" + raw(0) + ")"
		case "hex_decode":
			return "pEncodingHexDecode(" + raw(0) + ")"
		}
	case "simd":
		switch name {
		case "f64x4":
			return "[]float64{" + t.argCode(ex, 0, tFloat) + ", " + t.argCode(ex, 1, tFloat) + ", " + t.argCode(ex, 2, tFloat) + ", " + t.argCode(ex, 3, tFloat) + "}"
		case "i64x4":
			return "[]int64{" + t.argCode(ex, 0, tInt) + ", " + t.argCode(ex, 1, tInt) + ", " + t.argCode(ex, 2, tInt) + ", " + t.argCode(ex, 3, tInt) + "}"
		case "dot":
			a, b := pair()
			return "pSimdDot(" + a + ", " + b + ")"
		case "sum":
			return "pSimdSum(" + raw(0) + ")"
		case "add":
			a, b := pair()
			return "pSimdAdd(" + a + ", " + b + ")"
		case "sub":
			a, b := pair()
			return "pSimdSub(" + a + ", " + b + ")"
		case "mul":
			a, b := pair()
			return "pSimdMul(" + a + ", " + b + ")"
		case "scale":
			a, b := pair()
			return "pSimdScale(" + a + ", " + b + ")"
		case "fma":
			return "pSimdFma(" + raw(0) + ", " + raw(1) + ", " + raw(2) + ")"
		case "dot_i64":
			a, b := pair()
			return "pSimdDotI64(" + a + ", " + b + ")"
		case "add_i64":
			a, b := pair()
			return "pSimdAddI64(" + a + ", " + b + ")"
		case "div":
			a, b := pair()
			return "pSimdDiv(" + a + ", " + b + ")"
		case "min":
			a, b := pair()
			return "pSimdMin(" + a + ", " + b + ")"
		case "max":
			a, b := pair()
			return "pSimdMax(" + a + ", " + b + ")"
		case "sqrt":
			return "pSimdSqrt(" + raw(0) + ")"
		case "exp":
			return "pSimdExp(" + raw(0) + ")"
		case "relu":
			return "pSimdRelu(" + raw(0) + ")"
		case "matmul":
			return "pSimdMatmul(" + raw(0) + ", " + raw(1) + ", " + raw(2) + ", " + raw(3) + ", " + raw(4) + ")"
		case "backend":
			return "pSimdBackend()"
		case "gpu_available":
			return "pSimdGpuAvailable()"
		}
	case "url":
		switch name {
		case "parse":
			return "pURLParse(" + raw(0) + ")"
		case "encode_query":
			return "pURLEncodeQuery(" + raw(0) + ")"
		case "decode_query":
			return "pURLDecodeQuery(" + raw(0) + ")"
		}
	case "proc":
		switch name {
		case "run":
			return "pProcRun(" + raw(0) + ")"
		case "run_shell":
			return "pProcRunShell(" + raw(0) + ")"
		}
	case "arena":
		if name == "new" {
			return "pArenaNew()"
		}
	case "raw":
		switch name {
		case "alloc":
			return "pRawAlloc(" + raw(0) + ")"
		case "from_string":
			return "pRawFromString(" + raw(0) + ")"
		case "ptr":
			a, b := pair()
			return "pRawPtr(" + a + ", " + b + ")"
		}
	case "array":
		switch name {
		case "i64":
			return "pArrayI64(" + raw(0) + ")"
		case "f64":
			return "pArrayF64(" + raw(0) + ")"
		case "u8":
			return "pArrayU8(" + raw(0) + ")"
		case "zeros":
			return "pArrayZeros(" + raw(0) + ")"
		}
	case "net":
		switch name {
		case "listen":
			return "pNetListen(" + raw(0) + ")"
		case "dial":
			return "pNetDial(" + raw(0) + ")"
		}
	case "http":
		switch name {
		case "listen":
			return "pHTTPListen(" + raw(0) + ", " + t.adapter1(ex.Args[1]) + ")"
		case "get":
			return "pHTTPGet(" + raw(0) + ")"
		case "post":
			hd := "nil"
			if len(ex.Args) > 2 {
				hd = raw(2)
			}
			return "pHTTPPost(" + raw(0) + ", " + raw(1) + ", " + hd + ")"
		case "response":
			hd := "nil"
			if len(ex.Args) > 2 {
				hd = raw(2)
			}
			return "pHTTPResponse(" + raw(0) + ", " + raw(1) + ", " + hd + ")"
		}
	case "re":
		switch name {
		case "compile":
			return "pReCompile(" + raw(0) + ")"
		case "match":
			a, b := pair()
			return "pReMatch(" + a + ", " + b + ")"
		case "find":
			a, b := pair()
			return "pReFind(" + a + ", " + b + ")"
		case "find_all":
			a, b := pair()
			return "pReFindAll(" + a + ", " + b + ")"
		case "replace":
			return "pReReplace(" + raw(0) + ", " + raw(1) + ", " + raw(2) + ")"
		}
	case "datetime":
		switch name {
		case "now":
			return "pDTNow()"
		case "from_timestamp":
			return "pDTFromTimestamp(" + raw(0) + ")"
		case "parse":
			a, b := pair()
			return "pDTParse(" + a + ", " + b + ")"
		case "parse_rfc3339":
			return "pDTParseRFC3339(" + raw(0) + ")"
		}
	case "math":
		switch name {
		case "sqrt":
			return "pMathSqrt(" + raw(0) + ")"
		case "floor":
			return "pMathFloor(" + raw(0) + ")"
		case "ceil":
			return "pMathCeil(" + raw(0) + ")"
		case "round":
			return "pMathRound(" + raw(0) + ")"
		case "pow":
			a, b := pair()
			return "pMathPow(" + a + ", " + b + ")"
		case "atan2":
			a, b := pair()
			return "pMathAtan2(" + a + ", " + b + ")"
		case "sin":
			return "pMathSin(" + raw(0) + ")"
		case "cos":
			return "pMathCos(" + raw(0) + ")"
		case "tan":
			return "pMathTan(" + raw(0) + ")"
		case "exp":
			return "pMathExp(" + raw(0) + ")"
		case "log":
			return "pMathLog(" + raw(0) + ")"
		case "log10":
			return "pMathLog10(" + raw(0) + ")"
		case "tanh":
			return "pMathTanh(" + raw(0) + ")"
		case "sinh":
			return "pMathSinh(" + raw(0) + ")"
		case "cosh":
			return "pMathCosh(" + raw(0) + ")"
		case "abs":
			return "vAbs(" + raw(0) + ")"
		case "max":
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = raw(i)
			}
			return "vMinMax(false, " + strings.Join(parts, ", ") + ")"
		case "min":
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = raw(i)
			}
			return "vMinMax(true, " + strings.Join(parts, ", ") + ")"
		}
	case "strings":
		switch name {
		case "upper":
			return "pStringsUpper(" + raw(0) + ")"
		case "lower":
			return "pStringsLower(" + raw(0) + ")"
		case "trim":
			return "pStringsTrim(" + raw(0) + ")"
		case "trim_left":
			return "pStringsTrimLeft(" + raw(0) + ")"
		case "trim_right":
			return "pStringsTrimRight(" + raw(0) + ")"
		case "reverse":
			return "pStringsReverse(" + raw(0) + ")"
		case "split":
			a, b := pair()
			return "pStringsSplit(" + a + ", " + b + ")"
		case "join":
			a, b := pair()
			return "pStringsJoin(" + a + ", " + b + ")"
		case "contains":
			a, b := pair()
			return "pStringsContains(" + a + ", " + b + ")"
		case "find":
			a, b := pair()
			return "pStringsFind(" + a + ", " + b + ")"
		case "rfind":
			a, b := pair()
			return "pStringsRFind(" + a + ", " + b + ")"
		case "count":
			a, b := pair()
			return "pStringsCount(" + a + ", " + b + ")"
		case "starts_with":
			a, b := pair()
			return "pStringsStartsWith(" + a + ", " + b + ")"
		case "ends_with":
			a, b := pair()
			return "pStringsEndsWith(" + a + ", " + b + ")"
		case "replace":
			return "pStringsReplace(" + raw(0) + ", " + raw(1) + ", " + raw(2) + ")"
		case "repeat":
			a, b := pair()
			return "pStringsRepeat(" + a + ", " + b + ")"
		case "len":
			return "vLen(" + raw(0) + ")"
		}
	case "json":
		if name == "parse" {
			return "pJSONParse(" + raw(0) + ")"
		}
		if name == "stringify" {
			return "pJSONStringify(" + raw(0) + ")"
		}
	case "os":
		switch name {
		case "join":
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = raw(i)
			}
			return "pOSJoin(" + strings.Join(parts, ", ") + ")"
		case "dirname":
			return "filepath.Dir(" + raw(0) + ")"
		case "basename":
			return "filepath.Base(" + raw(0) + ")"
		case "extname":
			return "filepath.Ext(" + raw(0) + ")"
		case "exists":
			return "pOSExists(" + raw(0) + ")"
		case "is_dir":
			return "pOSIsDir(" + raw(0) + ")"
		case "list_dir":
			return "pOSListDir(" + raw(0) + ")"
		case "mkdir_all":
			return "pOSMkdirAll(" + raw(0) + ")"
		case "remove":
			return "pOSRemove(" + raw(0) + ")"
		case "stat":
			return "pOSStat(" + raw(0) + ")"
		case "rename":
			a, b := pair()
			return "pOSRename(" + a + ", " + b + ")"
		case "walk":
			return "pOSWalk(" + raw(0) + ")"
		case "getenv":
			return "pOSGetenv(" + raw(0) + ")"
		case "env":
			return "pOSEnv()"
		case "cwd":
			return "pOSCwd()"
		case "exit":
			return "os.Exit(int(" + t.argCode(ex, 0, tInt) + "))"
		}
	case "io":
		switch name {
		case "readline":
			return "vReadline()"
		case "read_file":
			return "pIOReadFile(" + raw(0) + ")"
		case "write_file":
			a, b := pair()
			return "pIOWriteFile(" + a + ", " + b + ")"
		case "print":
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = raw(i)
			}
			return "vPrint(" + strings.Join(parts, ", ") + ")"
		case "eprint":
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = raw(i)
			}
			return "vEprint(" + strings.Join(parts, ", ") + ")"
		}
	case "time":
		if name == "now" || name == "time" {
			return "pTimeNow()"
		}
		if name == "sleep" {
			return "pTimeSleep(" + raw(0) + ")"
		}
	case "random":
		switch name {
		case "rand":
			return "pRandomRand()"
		case "randint":
			a, b := pair()
			return "pRandomRandint(" + a + ", " + b + ")"
		case "seed":
			return "pRandomSeed(" + raw(0) + ")"
		case "choice":
			return "pRandomChoice(" + raw(0) + ")"
		case "shuffle":
			return "pRandomShuffle(" + raw(0) + ")"
		}
	}
	t.fail(span, "native backend: %s.%s is not supported", stdlib, name)
	return "nil"
}

// ---------- Fields ----------

// structRecv adapts a receiver whose Go value is `any` (an indexed list or
// map element, a dynamic call result, ...) to its concrete struct/enum type
// so fields and methods can be selected on it.
func (t *transpiler) structRecv(code string, typ *VType) string {
	if typ == nil || (typ.Kind != "struct" && typ.Kind != "enum") || !isAnyReturningCall(code) {
		return code
	}
	if gt := t.goType(typ); gt != "any" {
		return "vAssert[" + gt + "](" + code + ")"
	}
	return code
}

// isAddressableExpr reports whether e is generated as an addressable Go
// expression (a variable, or a field chain rooted at one), i.e. whether a
// field of it can be assigned in place.
func (t *transpiler) isAddressableExpr(e Expr) bool {
	switch ex := e.(type) {
	case *VarExpr:
		return true
	case *FieldExpr:
		rt := t.effectiveRecvType(ex.Obj, t.typesOf(ex.Obj))
		return rt != nil && rt.Kind == "struct" && t.isAddressableExpr(ex.Obj)
	}
	return false
}

// assertFor wraps an any-typed value with a Go type assertion when the
// static type is a concrete struct (needed after VOption unwrapping).
func (t *transpiler) assertFor(code string, typ *VType) string {
	if typ != nil && typ.Kind == "struct" {
		return code + ".(" + t.goType(typ) + ")"
	}
	return code
}

func (t *transpiler) genField(ex *FieldExpr, span Span) string {
	// module member access
	if ve, ok := ex.Obj.(*VarExpr); ok {
		if vi := t.lookupVar(ve.Name); vi != nil && vi.mod != nil {
			return t.genModuleMemberValue(vi.mod, ex.Name, span)
		}
	}
	recvType := t.effectiveRecvType(ex.Obj, t.typesOf(ex.Obj))
	if recvType != nil && recvType.Kind == "enumtype" {
		ei := t.enumInfoFor(recvType.Name, t.curMod.idx)
		if ei == nil {
			t.fail(span, "native backend: unknown enum '%s'", recvType.Name)
		}
		fts := ei.variants[ex.Name]
		if len(fts) == 0 {
			return fmt.Sprintf("%s{Variant: %q}", ei.goName, ex.Name)
		}
		// constructor closure for higher-order usage
		var ps, as []string
		for i, ft := range fts {
			ps = append(ps, fmt.Sprintf("a%d %s", i, t.goType(ft)))
			as = append(as, fmt.Sprintf("a%d", i))
		}
		return fmt.Sprintf("(func(%s) %s { return %s{Variant: %q, Fields: []any{%s}} })", strings.Join(ps, ", "), ei.goName, ei.goName, ex.Name, strings.Join(as, ", "))
	}
	recvCode := t.genExpr(ex.Obj)
	if recvType != nil && recvType.Kind == "ref" {
		recvCode = t.convert("vDeref("+recvCode+")", tAny, recvType.Elem)
		recvType = recvType.Elem
	}
	recvCode = t.structRecv(recvCode, recvType)
	if recvType != nil && recvType.Kind == "struct" && (t.usesArena || (t.curMod != nil && t.curMod.taints[ex] != 0)) {
		recvCode = "pArenaTouch(" + recvCode + ")"
	}
	if ex.Optional && recvType != nil && recvType.Kind == "none" {
		return "(func() any { _ = " + recvCode + "; return nil })()"
	}
	if ex.Optional {
		innerT := recvType
		if recvType != nil && recvType.Kind == "option" {
			innerT = recvType.Elem
		}
		lhs1 := t.assertFor("__t.Val", innerT)
		lhs2 := t.assertFor("__r", innerT)
		if t.usesArena && innerT != nil && innerT.Kind == "struct" {
			lhs1 = "pArenaTouch(" + lhs1 + ")"
			lhs2 = "pArenaTouch(" + lhs2 + ")"
		}
		core1 := t.fieldCore(lhs1, innerT, ex.Name, span)
		core2 := t.fieldCore(lhs2, innerT, ex.Name, span)
		return "(func() any { __r := any(" + recvCode + "); switch __t := __r.(type) { case nil: return nil; case VOption: if !__t.Some { return nil }; return " + core1 + "; default: return " + core2 + " } })()"
	}
	return t.fieldCore(recvCode, recvType, ex.Name, span)
}

func (t *transpiler) fieldCore(recvCode string, recvType *VType, name string, span Span) string {
	if recvType != nil && recvType.Kind == "tuple" {
		var idx int
		if _, err := fmt.Sscanf(name, "%d", &idx); err == nil && itoa(idx) == name {
			var et *VType = tAny
			if idx >= 0 && idx < len(recvType.Params) {
				et = recvType.Params[idx]
			}
			return t.convert(fmt.Sprintf("vTupleGet(%s, %d)", recvCode, idx), tAny, et)
		}
	}
	if recvType != nil && recvType.Kind == "struct" {
		gi := t.structInfoFor(recvType.Name, t.curMod.idx)
		if gi != nil {
			if idx, ok := gi.fieldIdx[name]; ok {
				return recvCode + "." + gi.fields[idx].goName
			}
			if sig, ok := gi.methods[name]; ok {
				// bound method -> typed closure
				recv := t.temp()
				var ps []fnParam
				var pts []*VType
				if len(sig.Params) > 1 {
					pts = sig.Params[1:]
				}
				for i, pt := range pts {
					_ = i
					ps = append(ps, fnParam{name: fmt.Sprintf("a%d", i), goT: t.goType(pt), typ: pt})
				}
				var plist []string
				var alist []string
				for i, p := range ps {
					plist = append(plist, fmt.Sprintf("a%d %s", i, p.goT))
					alist = append(alist, fmt.Sprintf("a%d", i))
				}
				retGo := ""
				if sig.Ret != nil && sig.Ret.Kind != "void" {
					retGo = " " + t.goType(sig.Ret)
				}
				if gi.pointer[name] {
					return fmt.Sprintf("(func(%s *%s) func(%s)%s { return func(%s)%s { return %s.%s(%s) } })(%s)", recv, gi.goName, strings.Join(plist, ", "), retGo, strings.Join(plist, ", "), retGo, recv, goFieldName(name), strings.Join(alist, ", "), recvCode)
				}
				return fmt.Sprintf("(func(%s %s) func(%s)%s { return func(%s)%s { return %s.%s(%s) } })(%s)", recv, gi.goName, strings.Join(plist, ", "), retGo, strings.Join(plist, ", "), retGo, recv, goFieldName(name), strings.Join(alist, ", "), recvCode)
			}
		}
	}
	if isBuiltinMethodType(recvType, name) {
		return fmt.Sprintf("func(args ...any) any { return vCallMethod(%s, %q, args...) }", recvCode, name)
	}
	if recvType != nil && (recvType.Kind == "http-request" || recvType.Kind == "http-response") {
		goNames := map[string]string{"method": "Method", "path": "Path", "headers": "Headers", "body": "Body", "status": "Status", "proto": "Proto"}
		if gn, ok := goNames[name]; ok {
			if isAnyReturningCall(recvCode) || strings.HasPrefix(recvCode, "pHTTP") {
				recvCode = "vAssert[" + t.goType(recvType) + "](" + recvCode + ")"
			}
			return recvCode + "." + gn
		}
	}
	if recvType != nil && recvType.Kind == "datetime" {
		switch name {
		case "year", "month", "day", "hour", "minute", "second":
			return "vGetProp(" + recvCode + ", " + strconv.Quote(name) + ")"
		}
	}
	if recvType == nil || recvType.Kind == "any" || recvType.Kind == "typevar" {
		return "vGetProp(" + recvCode + ", " + strconv.Quote(name) + ")"
	}
	t.fail(span, "native backend: field access '%s' on %s is not supported", name, recvType)
	return "nil"
}

func isBuiltinMethodType(rt *VType, name string) bool {
	if rt == nil {
		return false
	}
	switch rt.Kind {
	case "list":
		return listMethods[name]
	case "string":
		return stringMethods[name]
	case "map":
		return mapMethods[name]
	case "option":
		return optionMethods[name]
	case "result":
		return resultMethods[name]
	case "fiber":
		return fiberMethods[name]
	}
	return false
}

func (t *transpiler) genModuleMemberValue(ref *moduleRef, name string, span Span) string {
	if ref.stdlib != "" {
		switch ref.stdlib {
		case "math":
			switch name {
			case "pi":
				return "math.Pi"
			case "e":
				return "math.E"
			case "tau":
				return "(2 * math.Pi)"
			}
		case "os":
			if name == "args" {
				return "vArgs"
			}
		}
		t.fail(span, "native backend: %s.%s (value) is not supported", ref.stdlib, name)
	}
	mod := t.mods[ref.idx]
	if vi, ok := mod.globals[name]; ok {
		if vi.typ != nil && vi.typ.Kind == "structtype" {
			t.fail(span, "native backend: struct type '%s' used as a value", name)
		}
		return vi.goName
	}
	t.fail(span, "native backend: module has no member '%s'", name)
	return "nil"
}

// inferCallTypeArgs computes explicit Go type arguments for a generic call
// from recorded argument/return types.
func (t *transpiler) inferCallTypeArgs(vi *varInfo, ex *CallExpr) string {
	m := map[string]*VType{}
	for i, pt := range vi.typ.Params {
		if i < len(ex.Args) {
			nativeBindTypeVars(pt, t.typesOf(ex.Args[i]), m)
		}
	}
	if vi.typ.Ret != nil {
		nativeBindTypeVars(vi.typ.Ret, t.typesOf(ex), m)
	}
	parts := make([]string, len(vi.genNames))
	for i, gn := range vi.genNames {
		if mt, ok := m[gn]; ok && mt != nil {
			parts[i] = t.goType(mt)
		} else {
			parts[i] = "any"
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// nativeGenericArgType is the static type of e for inferring a generic struct
// literal's type arguments. Inside a generic function the checker records
// values of a type parameter as any; the declared types of the enclosing
// function's variables (and of the fields reached through them) still name
// the type parameters.
func (t *transpiler) nativeGenericArgType(e Expr) *VType {
	at := t.typesOf(e)
	if at != nil && at.Kind != "any" && !(at.Kind == "list" && (at.Elem == nil || at.Elem.Kind == "any")) {
		return at
	}
	switch x := e.(type) {
	case *VarExpr:
		if vi := t.lookupVar(x.Name); vi != nil && vi.typ != nil {
			return vi.typ
		}
	case *FieldExpr:
		ot := t.nativeGenericArgType(x.Obj)
		if ot != nil && ot.Kind == "ref" && ot.Elem != nil {
			ot = ot.Elem
		}
		if ot != nil && ot.Kind == "struct" {
			prefer := -1
			if t.curMod != nil {
				prefer = t.curMod.idx
			}
			if gi := t.structInfoFor(ot.Name, prefer); gi != nil {
				if idx, ok := gi.fieldIdx[x.Name]; ok {
					ft := gi.fields[idx].typ
					if len(gi.generics) > 0 && len(ot.TypeArgs) == len(gi.generics) {
						m := map[string]*VType{}
						for i, gn := range gi.generics {
							m[gn] = ot.TypeArgs[i]
						}
						ft = substTypeVarsDeep(ft, m)
					}
					return ft
				}
			}
		}
	case *ListLit:
		if len(x.Elems) > 0 {
			if et := t.nativeGenericArgType(x.Elems[0]); et != nil && et.Kind != "any" {
				return listOf(et)
			}
		}
	}
	return at
}

// noteLitWant records the annotated type of a generic struct literal bound
// by a let, so type arguments its fields leave open (`Vec(data: [], n: 0)`)
// come from the annotation.
func (t *transpiler) noteLitWant(value Expr, vt *VType) {
	if value == nil || vt == nil || vt.Kind != "struct" || len(vt.TypeArgs) == 0 {
		return
	}
	if t.litWant == nil {
		t.litWant = map[Expr]*VType{}
	}
	t.litWant[value] = vt
}

// nativeGenericLitType gives a generic struct literal whose checker type has
// unknown (any) type arguments the arguments inferred from its fields, so a
// binding inside a generic function gets the function's type parameters.
func (t *transpiler) nativeGenericLitType(e Expr, vt *VType) *VType {
	ce, ok := e.(*CallExpr)
	if !ok || vt == nil || vt.Kind != "struct" {
		return nil
	}
	ve, ok := ce.Fn.(*VarExpr)
	if !ok || ve.Name != vt.Name {
		return nil
	}
	known := len(vt.TypeArgs) > 0
	for _, a := range vt.TypeArgs {
		if a == nil || a.Kind == "any" {
			known = false
		}
	}
	if known {
		return nil
	}
	prefer := -1
	if t.curMod != nil {
		prefer = t.curMod.idx
	}
	gi := t.structInfoFor(ve.Name, prefer)
	if gi == nil || len(gi.generics) == 0 {
		return nil
	}
	bound := map[string]*VType{}
	for i, a := range ce.Args {
		idx := i
		if i < len(ce.ArgNames) && ce.ArgNames[i] != "" {
			fi, ok := gi.fieldIdx[ce.ArgNames[i]]
			if !ok {
				return nil
			}
			idx = fi
		}
		if idx >= len(gi.fields) {
			return nil
		}
		nativeBindTypeVars(gi.fields[idx].typ, t.nativeGenericArgType(a), bound)
	}
	nt := *vt
	nt.TypeArgs = make([]*VType, len(gi.generics))
	for i, gn := range gi.generics {
		b, ok := bound[gn]
		if !ok {
			return nil
		}
		nt.TypeArgs[i] = b
	}
	return &nt
}
