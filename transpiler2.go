// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strconv"
	"strings"
)

// ---------- Statements ----------

func (t *transpiler) genStmts(stmts []Stmt) {
	for _, st := range stmts {
		t.genStmt(st)
	}
}

// genStmtsValueAssign generates stmts whose trailing expression value is
// assigned to the named Go variable (for if/match/block expression contexts).
func (t *transpiler) genStmtsValueAssign(stmts []Stmt, target string, targetType *VType) {
	if len(stmts) == 0 {
		return
	}
	for _, st := range stmts[:len(stmts)-1] {
		t.genStmt(st)
	}
	last := stmts[len(stmts)-1]
	if es, ok := last.(*ExprStmt); ok {
		if isStmtFormExpr(es.Expr) {
			t.genValueAssignStmt(es.Expr, target, targetType)
			return
		}
		if t.exprIsVoid(es.Expr) {
			t.genStmt(last)
			return
		}
		code := t.genExpr(es.Expr)
		t.markMovedGo(es.Expr)
		t.emit(target + " = " + t.convert(code, t.typesOf(es.Expr), targetType))
		return
	}
	t.genStmt(last)
}

func (t *transpiler) genStmt(st Stmt) {
	span := st.GetSpan()
	switch d := st.(type) {
	case *ExprStmt:
		if ae, ok := d.Expr.(*AssignExpr); ok {
			t.genAssignStmt(ae)
			return
		}
		if isStmtFormExpr(d.Expr) {
			t.genExprStmtForm(d.Expr)
			return
		}
		code := t.genExpr(d.Expr)
		if _, isCall := d.Expr.(*CallExpr); isCall {
			t.emit(code)
		} else {
			t.emit("_ = " + code)
		}
	case *LetStmt:
		vt := t.letValueType(t.curMod, d)
		if vt == nil {
			vt = tAny
		}
		if d.Type == nil {
			if lt := t.nativeGenericLitType(d.Value, vt); lt != nil {
				vt = lt
			}
		} else {
			t.noteLitWant(d.Value, vt)
		}
		goName := goIdent(d.Name)
		// package-level lets are pre-declared vars: assignment form
		if vi := t.lookupVar(d.Name); vi != nil && t.isPackageVar(vi) {
			if d.Value != nil {
				t.emit(vi.goName + " = " + t.convert(t.voidCallValue(d.Value, t.genExpr(d.Value)), t.typesOf(d.Value), vi.typ))
				t.markMovedGo(d.Value)
			}
			return
		}
		vi := &varInfo{goName: goName, typ: vt, mut: d.Mutable}
		if d.Value != nil && isStmtFormExpr(d.Value) {
			t.emit("var " + goName + " " + t.goType(vt) + " = " + zeroGo(t, vt))
			t.genValueAssignStmt(d.Value, goName, vt)
		} else if d.Value != nil {
			valCode := t.convert(t.voidCallValue(d.Value, t.genExpr(d.Value)), t.typesOf(d.Value), vt)
			t.markMovedGo(d.Value)
			t.emit("var " + goName + " " + t.goType(vt) + " = " + valCode)
		} else {
			t.emit("var " + goName + " " + t.goType(vt) + " = " + zeroGo(t, vt))
		}
		t.defineVar(d.Name, vi)
		t.registerDropVar(d.Name, vt)
		// Go rejects unused locals; Vanta does not
		if goName != "_" {
			t.emit("_ = " + goName)
		}
	case *FnDecl:
		// nested function declaration -> closure variable
		params := t.resolveParams(t.curMod, d.Generics, d.Params)
		inferred := t.inferReturnType(t.curMod, d.Body)
		retType := t.resolveRet(t.curMod, d.Generics, d.RetType, inferred)
		goName := goIdent(d.Name)
		var ps []string
		for _, p := range params {
			ps = append(ps, goIdent(p.name)+" "+p.goT)
		}
		retGo := ""
		if retType != nil && retType.Kind != "void" {
			retGo = " " + t.goType(retType)
		}
		fnType := &VType{Kind: "fn", Ret: retType}
		var pgo []string
		for _, p := range params {
			fnType.Params = append(fnType.Params, p.typ)
			pgo = append(pgo, p.goT)
		}
		// declare before generating the body so the function can call itself
		t.defineVar(d.Name, &varInfo{goName: goName, typ: fnType})
		t.emit(fmt.Sprintf("var %s func(%s)%s", goName, strings.Join(pgo, ", "), retGo))
		t.emit("_ = " + goName)
		body := t.genFunctionLike(t.curMod, params, d.Body, retType)
		t.emit(fmt.Sprintf("%s = func(%s)%s {\n%s}", goName, strings.Join(ps, ", "), retGo, body))
	case *ReturnStmt:
		t.genReturnStmt(d, span)
	case *WhileStmt:
		cond := t.genCondition(d.Cond)
		t.emit("for " + cond + " {")
		t.pushScope()
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	case *ForStmt:
		t.genFor(d, span)
	case *BreakStmt:
		if t.breakNeedsCtl() {
			t.emit("__ctl = vCtlBreak{}")
			t.emitCtlReturn()
			return
		}
		t.emitLoopScopeDrops()
		t.emit("break")
	case *ContinueStmt:
		if t.breakNeedsCtl() {
			t.emit("__ctl = vCtlContinue{}")
			t.emitCtlReturn()
			return
		}
		t.emitLoopScopeDrops()
		t.emit("continue")
	case *DeferStmt:
		if t.iifeDepth > 0 || t.inTryContext() {
			t.fail(span, "defer inside a try/match/if expression is not supported by the native backend (use --fast)")
		}
		t.emit("defer " + t.genExpr(d.Expr))
	case *YieldStmt:
		if !t.inGen {
			t.fail(span, "native backend: 'yield' outside a generator function (use --fast)")
		}
		t.emit("pGenYield(__gen, " + t.genExpr(d.Value) + ")")
	case *UnsafeStmt:
		t.emit("{")
		t.pushScope()
		t.genStmts(d.Body)
		t.popScope()
		t.emit("}")
	case *ThrowStmt:
		t.emit("panic(pThrowUser(" + t.genExpr(d.Value) + "))")
	case *TryStmt:
		t.genTry(d, span)
	case *BlockStmt:
		t.emit("{")
		t.pushScope()
		t.genStmts(d.Stmts)
		t.popScope()
		t.emit("}")
	case *ImportStmt:
		call := t.importInitCall(d)
		if call != "" {
			t.emit(call)
		}
		alias := aliasForImport(d.Path, d.Alias)
		if stdlibNames[d.Path] {
			t.defineVar(alias, &varInfo{goName: alias, typ: &VType{Kind: "module", Name: d.Path}, mod: &moduleRef{stdlib: d.Path, idx: -1}})
		} else {
			idx, err := t.ensureModuleFile(d.Path, t.curMod.dir)
			if err != nil {
				t.fail(span, "import %s: %v", d.Path, err)
			}
			t.defineVar(alias, &varInfo{goName: alias, typ: &VType{Kind: "module", Name: alias}, mod: &moduleRef{idx: idx}})
		}
	case *LetTupleStmt:
		vt := t.typesOf(d.Value)
		tmp := t.temp()
		t.emit(tmp + " := any(" + t.genExpr(d.Value) + ")")
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			var et *VType = tAny
			if vt != nil && vt.Kind == "tuple" && i < len(vt.Params) {
				et = vt.Params[i]
			} else if vt != nil && vt.Kind == "list" && vt.Elem != nil {
				et = vt.Elem
			}
			goN := goIdent(name)
			if _, exists := t.scopes[len(t.scopes)-1][name]; exists {
				goN = t.temp() + "_" + goIdent(name)
			}
			t.defineVar(name, &varInfo{goName: goN, typ: et, mut: d.Mutable})
			t.emit("var " + goN + " " + t.goType(et) + " = " + t.convert(fmt.Sprintf("vTupleGet(%s, %d)", tmp, i), tAny, et))
			if goN != "_" {
				t.emit("_ = " + goN)
			}
		}
	case *InterfaceDecl, *LinkDirectiveStmt:
		// erased: interface-typed values are `any` holding a struct value; link directives apply in --opt
	case *StructDecl, *EnumDecl, *ImplDecl:
		t.fail(span, "struct/enum/impl declarations inside functions are not supported by the native backend")
	default:
		t.fail(span, "native backend: unhandled statement %T", st)
	}
}

func (t *transpiler) isPackageVar(vi *varInfo) bool {
	if t.curMod == nil {
		return false
	}
	gv, ok := t.curMod.globals[vi.goName]
	_ = gv
	// package vars are exactly the module globals with our prefix
	prefix := t.curMod.varPrefix()
	return ok && strings.HasPrefix(vi.goName, prefix)
}

func (t *transpiler) genReturnStmt(d *ReturnStmt, span Span) {
	if d.Value != nil && isStmtFormExpr(d.Value) {
		// assign to a temp (arms/branches may contain returns, emitted
		// natively), then return the temp
		rt := t.retType
		if rt == nil {
			rt = tAny
		}
		tmp := t.temp()
		t.emit("var " + tmp + " " + t.goType(rt) + " = " + zeroGo(t, rt))
		t.genValueAssignStmt(d.Value, tmp, rt)
		t.markMovedGo(d.Value)
		if t.inTryContext() {
			t.emit("__ctl = vCtlRet{V: " + tmp + "}")
			t.emitCtlReturn()
			return
		}
		if t.retGo == "" {
			t.emit("return")
			return
		}
		t.emit("return " + tmp)
		return
	}
	var code string
	var from *VType = tVoid
	if d.Value != nil {
		code = t.genExpr(d.Value)
		from = t.typesOf(d.Value)
	} else {
		code = "nil"
	}
	t.markMovedGo(d.Value)
	if t.inTryContext() {
		t.emit("__ctl = vCtlRet{V: " + code + "}")
		t.emitCtlReturn()
		return
	}
	if t.retGo == "" {
		if d.Value != nil {
			// `return expr` in a void function (an arrow callback used
			// where no result is wanted): keep the expression's effects
			t.emitDiscarded(code, d.Value)
		}
		if len(t.curEnsures) > 0 {
			_ = t.emitGoEnsures("nil", tAny)
		}
		t.emit("return")
		return
	}
	conv := t.convert(code, from, t.retType)
	if len(t.curEnsures) > 0 {
		conv = t.emitGoEnsures(conv, t.retType)
	}
	t.emit("return " + conv)
}

func (t *transpiler) genCondition(e Expr) string {
	code := t.genExpr(e)
	ct := t.typesOf(e)
	if ct != nil && ct.Kind == "bool" && !isAnyReturningCall(code) {
		return code
	}
	return "vTruthy(" + code + ")"
}

func (t *transpiler) genFor(d *ForStmt, span Span) {
	// counting-loop fast path for ranges (mirrors VM compiler)
	if call, ok := d.Iter.(*CallExpr); ok {
		if ve, ok := call.Fn.(*VarExpr); ok && len(call.Args) == 2 {
			if ve.Name == "__range" || ve.Name == "range" || ve.Name == "__range_incl" {
				incl := ve.Name == "__range_incl"
				loT := t.temp()
				hiT := t.temp()
				curT := t.temp()
				t.emit(fmt.Sprintf("var %s int64 = %s", loT, t.convert(t.genExpr(call.Args[0]), t.typesOf(call.Args[0]), tInt)))
				t.emit(fmt.Sprintf("var %s int64 = %s", hiT, t.convert(t.genExpr(call.Args[1]), t.typesOf(call.Args[1]), tInt)))
				// done-flag loop: a plain `cur <= hi; cur++` wraps past
				// INT64_MAX and never terminates for `..=INT64_MAX`.
				doneT := t.temp()
				if d.Parallel {
					plo := t.temp()
					phi := t.temp()
					t.emit(fmt.Sprintf("pParRange(%s, %s, %v, func(%s, %s int64) {", loT, hiT, incl, plo, phi))
					savedW := t.w
					var parB strings.Builder
					t.w = &parB
					savedTop := t.curTopFn
					t.topFnSeq++
					t.curTopFn = t.topFnSeq
					savedParDrops := t.enterDropClosure()
					t.emit(fmt.Sprintf("var %s int64 = %s", curT, plo))
					t.emit(fmt.Sprintf("var %s bool = %s > %s", doneT, plo, phi))
					t.emit(fmt.Sprintf("for ; !%s; %s, %s = pRangeStep(%s, %s, true) {", doneT, curT, doneT, curT, phi))
					t.pushScope()
					t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: tInt})
					t.emit(fmt.Sprintf("var %s int64 = %s", goIdent(d.Var), curT))
					if d.Var != "_" {
						t.emit("_ = " + goIdent(d.Var))
					}
					t.enterLoop()
					t.genStmts(d.Body)
					t.leaveLoop()
					t.popScope()
					t.emit("}")
					parDropName, parDropUsed := t.leaveDropClosure(savedParDrops)
					t.curTopFn = savedTop
					t.w = savedW
					if parDropUsed {
						t.w.WriteString(fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", parDropName, parDropName))
					}
					t.w.WriteString(parB.String())
					t.emit("})")
					return
				}
				t.emit(fmt.Sprintf("var %s int64 = %s", curT, loT))
				if incl {
					t.emit(fmt.Sprintf("var %s bool = %s > %s", doneT, loT, hiT))
				} else {
					t.emit(fmt.Sprintf("var %s bool = %s >= %s", doneT, loT, hiT))
				}
				t.emit(fmt.Sprintf("for ; !%s; %s, %s = pRangeStep(%s, %s, %v) {", doneT, curT, doneT, curT, hiT, incl))
				t.pushScope()
				t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: tInt})
				t.emit(fmt.Sprintf("var %s int64 = %s", goIdent(d.Var), curT))
				if d.Var != "_" {
					if d.Var != "_" {
						t.emit("_ = " + goIdent(d.Var))
					}
				}
				t.enterLoop()
				t.genStmts(d.Body)
				t.leaveLoop()
				t.popScope()
				t.emit("}")
				return
			}
		}
	}
	// generator iteration
	if itT := t.typesOf(d.Iter); itT != nil && itT.Kind == "generator" {
		elemT := itT.Elem
		if elemT == nil {
			elemT = tAny
		}
		coll := t.temp()
		valT := t.temp()
		okT := t.temp()
		t.emit(fmt.Sprintf("var %s *VGenerator = %s", coll, t.convert(t.genExpr(d.Iter), itT, itT)))
		t.emit("for {")
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
		t.emit(fmt.Sprintf("%s, %s := pGenNext(%s)", valT, okT, coll))
		t.emit(fmt.Sprintf("if !%s { break }", okT))
		t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), t.goType(elemT), t.convert(valT, tAny, elemT)))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
		return
	}
	// channel iteration: receive until the channel is closed and drained
	if itT := t.typesOf(d.Iter); itT != nil && itT.Kind == "chan" {
		elemT := itT.Elem
		if elemT == nil {
			elemT = tAny
		}
		coll := t.temp()
		valT := t.temp()
		t.emit(fmt.Sprintf("var %s chan any = %s", coll, t.convert(t.genExpr(d.Iter), itT, itT)))
		t.emit(fmt.Sprintf("for %s := range %s {", valT, coll))
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
		t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), t.goType(elemT), t.convert(valT, tAny, elemT)))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
		return
	}
	// generic iteration
	collCode := t.genExpr(d.Iter)
	collT := t.typesOf(d.Iter)
	if collT != nil && collT.Kind == "ref" && collT.Elem != nil {
		// `for x in xs` with xs: &list<T> / &mut array<f64>: iterate the referent
		inner := collT.Elem
		collCode = t.convert("vDeref("+t.convert(collCode, collT, collT)+")", tAny, inner)
		collT = inner
	}
	coll := t.temp()
	collGoT := "any"
	if collT != nil {
		collGoT = t.goType(collT)
	}
	t.emit(fmt.Sprintf("var %s %s = %s", coll, collGoT, t.convert(collCode, collT, collT)))
	if t.usesArena {
		t.emit("pCheckArenaOf(" + coll + ")")
	}
	elemT := tAny
	if collT != nil && collT.Kind == "list" {
		elemT = collT.Elem
	} else if collT != nil && collT.Kind == "array" {
		if collT.Name == "f64" {
			elemT = tFloat
		} else {
			elemT = tInt
		}
	} else if collT != nil && collT.Kind == "map" {
		elemT = collT.Key
	}
	if collT != nil && collT.Kind == "fixedarray" {
		elemT = tInt
		if collT.Name == "f64" {
			elemT = tFloat
		}
	}
	gt := t.goType(elemT)
	switch {
	case collT != nil && collT.Kind == "fixedarray":
		idx := t.temp()
		t.emit(fmt.Sprintf("for %s := 0; %s < %s.Len(); %s++ {", idx, idx, coll, idx))
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
		valExpr := fmt.Sprintf("%s.I[%s]", coll, idx)
		if collT.Name == "f64" {
			valExpr = fmt.Sprintf("%s.F[%s]", coll, idx)
		}
		t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), gt, valExpr))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	case collT != nil && collT.Kind == "array":
		if t.usesArena {
			idx := t.temp()
			t.emit(fmt.Sprintf("for %s := int64(0); %s < int64(%s.Len()); %s++ {", idx, idx, coll, idx))
			t.pushScope()
			t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
			valExpr := fmt.Sprintf("%s.I[%s]", coll, idx)
			if collT.Name == "f64" {
				valExpr = fmt.Sprintf("%s.F[%s]", coll, idx)
			}
			t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), gt, valExpr))
			if d.Var != "_" {
				t.emit("_ = " + goIdent(d.Var))
			}
			t.enterLoop()
			t.genStmts(d.Body)
			t.leaveLoop()
			t.popScope()
			t.emit("}")
		} else {
			idx := t.temp()
			t.emit(fmt.Sprintf("for _, %s := range %s {", idx, coll))
			t.pushScope()
			t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
			valExpr := idx
			if collT.Name == "u8" {
				valExpr = "int64(" + idx + ")"
			}
			t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), gt, valExpr))
			if d.Var != "_" {
				t.emit("_ = " + goIdent(d.Var))
			}
			t.enterLoop()
			t.genStmts(d.Body)
			t.leaveLoop()
			t.popScope()
			t.emit("}")
		}
	case collT != nil && collT.Kind == "list":
		idx := t.temp()
		t.emit(fmt.Sprintf("for %s := int64(0); %s < int64(len(%s.Elems)); %s++ {", idx, idx, coll, idx))
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
		t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), gt, t.convert(fmt.Sprintf("%s.Elems[%s]", coll, idx), tAny, elemT)))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	case collT != nil && collT.Kind == "string":
		chT := t.temp()
		t.emit(fmt.Sprintf("for _, %s := range %s {", chT, coll))
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: tString})
		t.emit(fmt.Sprintf("var %s string = string(%s)", goIdent(d.Var), chT))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	case collT != nil && collT.Kind == "map":
		// keys are visited in sorted order, the same order keys() reports
		keyT := t.temp()
		t.emit(fmt.Sprintf("for _, %s := range vIterKeys(%s) {", keyT, coll))
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: elemT})
		t.emit(fmt.Sprintf("var %s %s = %s", goIdent(d.Var), gt, t.convert(keyT, tAny, elemT)))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	case collT == nil || collT.Kind == "any":
		// dynamically typed collection: resolve the items at run time
		nextT := t.temp()
		itemT := t.temp()
		okT := t.temp()
		t.emit(fmt.Sprintf("%s := vIterator(%s)", nextT, coll))
		t.emit("for {")
		t.pushScope()
		t.defineVar(d.Var, &varInfo{goName: goIdent(d.Var), typ: tAny})
		t.emit(fmt.Sprintf("%s, %s := %s()", itemT, okT, nextT))
		t.emit(fmt.Sprintf("if !%s { break }", okT))
		t.emit(fmt.Sprintf("var %s any = %s", goIdent(d.Var), itemT))
		if d.Var != "_" {
			t.emit("_ = " + goIdent(d.Var))
		}
		t.enterLoop()
		t.genStmts(d.Body)
		t.leaveLoop()
		t.popScope()
		t.emit("}")
	default:
		t.fail(span, "native backend: iteration over %s is not supported", collT)
	}
}

// emitCtlReturn emits a return appropriate to the current Go func literal
// (bare in void defer closures, `return nil` inside try IIFEs).
func (t *transpiler) emitCtlReturn() {
	if t.ctlRetVal == "" {
		t.emit("return")
	} else {
		t.emit("return " + t.ctlRetVal)
	}
}

func (t *transpiler) genTry(d *TryStmt, span Span) {
	hasCatch := d.HasCatchClause()
	hasFinally := d.HasFinallyClause()
	t.emit("__ctl = nil")
	t.emit("func() any {")
	// finally defer registered first (runs last)
	// catch/finally bodies live in void deferred closures: control transfers
	// out of them use a bare return (the try body's closure returns nil)
	savedCtl := t.ctlRetVal
	t.ctlRetVal = ""
	if hasFinally {
		t.emit("defer func() {")
		savedW := t.w
		var sbFin strings.Builder
		t.w = &sbFin
		savedFinDrops := t.enterDropClosure()
		t.constructs = append(t.constructs, "try")
		t.pushScope()
		t.genStmts(d.Finally)
		t.popScope()
		t.constructs = t.constructs[:len(t.constructs)-1]
		finDropName, finDropUsed := t.leaveDropClosure(savedFinDrops)
		t.w = savedW
		if finDropUsed {
			t.w.WriteString(fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", finDropName, finDropName))
		}
		t.w.WriteString(sbFin.String())
		t.emit("}()")
	}
	// catch/recover defer. Raw Go panics (runtime errors) are caught like
	// thrown values; generator shutdown keeps unwinding.
	if hasCatch {
		recT := t.temp()
		valT := t.temp()
		okT := t.temp()
		t.emit("defer func() {")
		t.emit(fmt.Sprintf("if %s := recover(); %s != nil {", recT, recT))
		t.emit(fmt.Sprintf("%s, %s := pCatchVal(%s)", valT, okT, recT))
		t.emit(fmt.Sprintf("if !%s { panic(%s) }", okT, recT))
		savedW := t.w
		var sbCatch strings.Builder
		t.w = &sbCatch
		savedCatchDrops := t.enterDropClosure()
		t.constructs = append(t.constructs, "try")
		t.pushScope()
		t.defineVar(d.CatchVar, &varInfo{goName: goIdent(d.CatchVar), typ: tAny})
		t.emit("var " + goIdent(d.CatchVar) + " any = " + valT)
		t.emit("_ = " + goIdent(d.CatchVar))
		t.genStmts(d.CatchBody)
		t.popScope()
		t.constructs = t.constructs[:len(t.constructs)-1]
		catchDropName, catchDropUsed := t.leaveDropClosure(savedCatchDrops)
		t.w = savedW
		if catchDropUsed {
			t.w.WriteString(fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", catchDropName, catchDropName))
		}
		t.w.WriteString(sbCatch.String())
		t.emit("}")
		t.emit("}()")
	}
	// body
	t.ctlRetVal = "nil"
	savedBodyW := t.w
	var sbTry strings.Builder
	t.w = &sbTry
	savedTryDrops := t.enterDropClosure()
	t.constructs = append(t.constructs, "try")
	t.pushScope()
	t.genStmts(d.Body)
	t.popScope()
	t.constructs = t.constructs[:len(t.constructs)-1]
	tryDropName, tryDropUsed := t.leaveDropClosure(savedTryDrops)
	t.w = savedBodyW
	if tryDropUsed {
		t.w.WriteString(fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", tryDropName, tryDropName))
	}
	t.w.WriteString(sbTry.String())
	t.ctlRetVal = savedCtl
	t.emit("return nil")
	t.emit("}()")
	// ctl dispatch
	needBreak, needContinue := t.enclosingLoopNeeds()
	if t.retGo == "" {
		t.emit("if _, ok := __ctl.(vCtlRet); ok { return }")
	} else {
		t.emit("if __c, ok := __ctl.(vCtlRet); ok {")
		t.emit("return " + t.convert("__c.V", tAny, t.retType))
		t.emit("}")
	}
	if needBreak {
		t.emit("if _, ok := __ctl.(vCtlBreak); ok {")
		t.emitLoopScopeDrops()
		t.emit("break }")
	}
	if needContinue {
		t.emit("if _, ok := __ctl.(vCtlContinue); ok {")
		t.emitLoopScopeDrops()
		t.emit("continue }")
	}
	t.emit("__ctl = nil")
}

func (t *transpiler) enclosingLoopNeeds() (brk, cont bool) {
	// is there a loop between the innermost fn and here?
	for i := len(t.constructs) - 1; i >= 0; i-- {
		if t.constructs[i] == "loop" {
			return true, true
		}
		if t.constructs[i] == "fn" {
			return false, false
		}
	}
	return false, false
}

// ---------- Expressions ----------

func (t *transpiler) genExpr(e Expr) string {
	code := t.genExprInner(e)
	if w := e.DynWant(); w != nil {
		// vDynCheck returns `any`; only wrap when the recorded static
		// type is dynamic. A concrete recorded type means an earlier
		// speculative check annotated the node, and the value already
		// has the right Go type.
		if et := t.typesOf(e); et == nil || et.Kind == "any" || et.Kind == "typevar" {
			if d := nativeDynDesc(w); d != "" {
				return "vDynCheck(" + code + ", " + strconv.Quote(d) + ")"
			}
		}
	}
	return code
}

func (t *transpiler) genExprInner(e Expr) string {
	span := e.GetSpan()
	switch ex := e.(type) {
	case *IntLit:
		return "int64(" + strconv.FormatInt(ex.Val, 10) + ")"
	case *FloatLit:
		return "float64(" + strconv.FormatFloat(ex.Val, 'g', -1, 64) + ")"
	case *StringLit:
		return strconv.Quote(ex.Val)
	case *BoolLit:
		if ex.Val {
			return "true"
		}
		return "false"
	case *NilLit:
		return "nil"
	case *ListLit:
		if len(ex.Elems) == 0 {
			return "vNewList()"
		}
		parts := make([]string, len(ex.Elems))
		for i, el := range ex.Elems {
			parts[i] = t.genExpr(el)
		}
		return "&VList{Elems: []any{" + strings.Join(parts, ", ") + "}}"
	case *TupleLit:
		parts := make([]string, len(ex.Elems))
		for i, el := range ex.Elems {
			parts[i] = "pCloneFixed(" + t.genExpr(el) + ")"
		}
		return "&VTuple{Elems: []any{" + strings.Join(parts, ", ") + "}}"
	case *TryPropExpr:
		et := t.typesOf(ex.Expr)
		resT := t.typesOf(ex)
		if resT == nil {
			resT = tAny
		}
		code := t.genExpr(ex.Expr)
		rv := t.temp()
		outV := t.temp()
		t.emit(fmt.Sprintf("var %s %s = %s", outV, t.goType(resT), zeroGo(t, resT)))
		t.emit(fmt.Sprintf("switch __vr := vOptNorm(any(%s)).(type) {", code))
		if !ex.OnOption {
			// VResult case (an option holding a result is a present option)
			t.emit("case VResult:")
			t.emit("if !__vr.Ok {")
			retCodeRes := t.convert("__vr", &VType{Kind: "result", Elem: tAny, Val: tAny}, t.retType)
			if t.inTryContext() {
				t.emit("__ctl = vCtlRet{V: " + retCodeRes + "}")
				t.emitCtlReturn()
			} else if t.retGo == "" {
				t.emit("return")
			} else {
				t.emit("return " + retCodeRes)
			}
			t.emit("}")
			t.emit(fmt.Sprintf("%s = %s", outV, t.convert("__vr.Val", tAny, resT)))
		}
		retCodeOpt := zeroGo(t, t.retType)
		// nil case
		t.emit("case nil:")
		if t.inTryContext() {
			t.emit("__ctl = vCtlRet{V: " + retCodeOpt + "}")
			t.emitCtlReturn()
		} else if t.retGo == "" {
			t.emit("return")
		} else {
			t.emit("return " + retCodeOpt)
		}
		t.emit("default:")
		// a present option is the value it holds
		t.emit(fmt.Sprintf("%s = %s", outV, t.convert("__vr", tAny, resT)))
		t.emit("}")
		_ = rv
		_ = et
		return outV
	case *DictLit:
		// build via IIFE so unhashable keys panic as VThrow
		res := t.temp()
		var b strings.Builder
		b.WriteString("(func() *VDict { ")
		b.WriteString(res + " := vNewDict(); ")
		for i, k := range ex.Keys {
			b.WriteString(fmt.Sprintf("%s.M[vHashKey(%s)] = %s; ", res, t.genExpr(k), t.genExpr(ex.Values[i])))
		}
		b.WriteString("return " + res + " })()")
		return b.String()
	case *VarExpr:
		return t.genVar(ex, span)
	case *BinaryExpr:
		return t.genBinary(ex, span)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			isMut := ex.Op == "&mut"
			if ve, ok := ex.Expr.(*VarExpr); ok {
				if vi := t.lookupVar(ve.Name); vi != nil {
					return fmt.Sprintf("&VRef{Mut: %v, Get: func() any { return %s }, Set: func(__v any) { %s = %s }}",
						isMut, vi.goName, vi.goName, t.convert("__v", tAny, vi.typ))
				}
			}
			if ix, ok := ex.Expr.(*IndexExpr); ok {
				if code := t.nativeElemRef(ix, isMut); code != "" {
					return code
				}
			}
			code := t.genExpr(ex.Expr)
			return fmt.Sprintf("(func() *VRef { __cell := any(%s); return &VRef{Mut: %v, Get: func() any { return __cell }, Set: func(__v any) { __cell = __v }} })()", code, isMut)
		}
		code := t.genExpr(ex.Expr)
		et := t.typesOf(ex.Expr)
		if ex.Op == "*" {
			if et != nil && et.Kind == "ref" && et.Elem != nil && et.Elem.Kind != "any" {
				return t.convert("vDeref("+code+")", tAny, et.Elem)
			}
			return "vDeref(" + code + ")"
		}
		if ex.Op == "-" {
			if et != nil && et.Kind == "int" && !isAnyReturningCall(code) {
				if _, isLit := ex.Expr.(*IntLit); isLit {
					return "(-" + code + ")"
				}
				return "nxNeg(" + code + ")"
			}
			if et != nil && et.Kind == "float" && !isAnyReturningCall(code) {
				if fl, ok := ex.Expr.(*FloatLit); ok && fl.Val == 0 {
					return "math.Copysign(0, -1)" // Go constants have no -0.0
				}
				return "(-" + code + ")"
			}
			return "vNeg(" + code + ")"
		}
		if ex.Op == "~" {
			if et != nil && et.Kind == "int" && !isAnyReturningCall(code) {
				return "(^" + code + ")"
			}
			return "vBitNot(" + code + ")"
		}
		if et != nil && et.Kind == "bool" && !isAnyReturningCall(code) {
			return "(!" + code + ")"
		}
		return "(!vTruthy(" + code + "))"
	case *CallExpr:
		return t.genCall(ex, span)
	case *IndexExpr:
		if !t.usesArena && isVarExpr(ex.Obj) {
			if ot := t.typesOf(ex.Obj); ot != nil && ot.Kind == "array" {
				oc := t.genExpr(ex.Obj)
				ic := t.genExpr(ex.Index)
				if acc := t.nativeIndexRead(ex, oc, ic, ot.Name); acc != "" {
					return acc
				}
				switch ot.Name {
				case "i64":
					return "pIdxI64(" + oc + ", " + ic + ")"
				case "f64":
					return "pIdxF64(" + oc + ", " + ic + ")"
				case "u8":
					return "pIdxU8(" + oc + ", " + ic + ")"
				}
			}
		}
		return "vIndex(" + t.genExpr(ex.Obj) + ", " + t.genExpr(ex.Index) + ")"
	case *SliceExpr:
		var loCode, hiCode string = "nil", "nil"
		if ex.Lo != nil {
			loCode = t.genExpr(ex.Lo)
		}
		if ex.Hi != nil {
			hiCode = t.genExpr(ex.Hi)
		}
		if !t.usesArena && isVarExpr(ex.Obj) {
			if ot := t.typesOf(ex.Obj); ot != nil && ot.Kind == "array" {
				oc := t.genExpr(ex.Obj)
				switch ot.Name {
				case "i64":
					return "pSliceI64(" + oc + ", " + loCode + ", " + hiCode + ")"
				case "f64":
					return "pSliceF64(" + oc + ", " + loCode + ", " + hiCode + ")"
				case "u8":
					return "pSliceU8(" + oc + ", " + loCode + ", " + hiCode + ")"
				}
			}
		}
		return "vSlice(" + t.genExpr(ex.Obj) + ", " + loCode + ", " + hiCode + ")"
	case *FieldExpr:
		return t.genField(ex, span)
	case *AssignExpr:
		// value context: IIFE assigning then returning the value
		tmp := t.temp()
		resT := t.typesOf(ex)
		valT := t.typesOf(ex.Value)
		if valT == nil || valT.Kind == "any" {
			valT = t.nativeGenericArgType(ex.Value) // a value of a type parameter
		}
		retGo := t.goType(resT)
		valGo := t.goType(valT)
		resTmp := t.temp()
		var b strings.Builder
		b.WriteString("(func() " + retGo + " { ")
		b.WriteString("var " + tmp + " " + valGo + " = " + t.convert(t.genExpr(ex.Value), valT, valT) + "; ")
		b.WriteString("var " + resTmp + " " + retGo + "; ")
		// genAssignStmts writes to t.w — swap builder
		saved := t.w
		var sb strings.Builder
		t.w = &sb
		t.genAssignWithValue(ex, tmp, resTmp)
		t.w = saved
		b.WriteString(sb.String())
		if ex.Op == "=" {
			b.WriteString(resTmp + " = " + t.convert(tmp, valT, resT) + "; ")
		}
		b.WriteString("return " + resTmp + " })()")
		return b.String()
	case *IfExpr:
		return t.genIfExpr(ex, span)
	case *BlockExpr:
		return t.genBlockExpr(ex, span)
	case *FnExpr:
		return t.genFnExpr(ex, span)
	case *MatchExpr:
		return t.genMatch(ex, span)
	case *SpawnExpr:
		return t.genSpawn(ex, span)
	case *RecvExpr:
		chCode := t.genExpr(ex.Ch)
		if ct := t.typesOf(ex.Ch); ct == nil || ct.Kind != "chan" {
			chCode = "vAssert[chan any](" + chCode + ")"
		}
		// native channels carry any; `chan<T>` gives the receive a static
		// type, so convert back to it
		return t.convert("vChanRecv("+chCode+")", tAny, t.typesOf(ex))
	}
	t.fail(span, "native backend: unhandled expression %T", e)
	return "nil"
}

func (t *transpiler) genVar(ex *VarExpr, span Span) string {
	if vi := t.lookupVar(ex.Name); vi != nil {
		if t.curMod != nil && t.curMod.chk != nil && t.curMod.chk.NarrowUses[ex] != nil {
			// flow-narrowed option: the variable holds the present value
			if nt := t.typesOf(ex); nt != nil && nt.Kind != "option" && (vi.typ == nil || vi.typ.Kind == "option" || vi.typ.Kind == "any") {
				return t.convert(vi.goName, tAny, nt)
			}
		}
		return vi.goName
	}
	if ex.Name == "args" {
		return "vArgs"
	}
	if code, ok := builtinValueCode(ex.Name); ok {
		return code
	}
	if _, isStruct := t.curMod.chk.Structs[ex.Name]; isStruct {
		// struct type as a value: only valid as constructor callee (handled in genCall)
		t.fail(span, "native backend: struct type '%s' used as a value", ex.Name)
	}
	t.fail(span, "native backend: undefined variable '%s'", ex.Name)
	return "nil"
}

func builtinValueCode(name string) (string, bool) {
	switch name {
	case "print":
		return "vPrint", true
	case "eprint":
		return "vEprint", true
	case "len":
		return "vLen", true
	case "str", "__vanta_str":
		return "vStr", true
	case "int":
		return "vPInt", true
	case "float":
		return "vPFloat", true
	case "bool":
		return "vTruthy", true
	case "type", "typeof":
		return "vTypeName", true
	case "abs":
		return "vAbs", true
	}
	return "", false
}

func (t *transpiler) genBinary(ex *BinaryExpr, span Span) string {
	lt := t.typesOf(ex.Left)
	rt := t.typesOf(ex.Right)
	lc := func() string { return t.genExpr(ex.Left) }
	rc := func() string { return t.genExpr(ex.Right) }
	// tl/tr: operands for natively typed Go operators (any-typed Go values
	// such as indexing or ?? results are adapted to the static type first)
	tl := func() string { return t.typedOperand(lc(), lt) }
	tr := func() string { return t.typedOperand(rc(), rt) }
	switch ex.Op {
	case "&&":
		if lt.Kind == "bool" && rt.Kind == "bool" {
			return "(" + tl() + " && " + tr() + ")"
		}
		return "(vTruthy(" + lc() + ") && vTruthy(" + rc() + "))"
	case "||":
		if lt.Kind == "bool" && rt.Kind == "bool" {
			return "(" + tl() + " || " + tr() + ")"
		}
		return "(vTruthy(" + lc() + ") || vTruthy(" + rc() + "))"
	case "??":
		return "(func() any { __v := any(" + lc() + "); switch __t := __v.(type) { case VOption: if __t.Some { return __t.Val }; return " + rc() + "; case nil: return " + rc() + "; default: return __v } })()"
	case "<-":
		chCode := lc()
		if lt == nil || lt.Kind != "chan" {
			chCode = "vAssert[chan any](" + chCode + ")"
		}
		var val string
		if lt != nil && lt.Kind == "chan" && lt.Elem != nil && lt.Elem.Kind != "any" {
			// store the value as the channel's element type (e.g. wrap T in T?)
			val = t.convert(rc(), t.typesOf(ex.Right), lt.Elem)
		} else {
			val = rc()
		}
		code := "(func() any { vChanSend(" + chCode + ", " + val + "); return nil })()"
		t.markMovedGo(ex.Right) // the receiver owns a sent value with a destructor
		return code
	case "+":
		if lt.Kind == "string" && rt.Kind == "string" {
			return "(" + tl() + " + " + tr() + ")"
		}
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			return t.nativeArith("+", ex, lt, rt)
		}
		return "vAdd(" + lc() + ", " + rc() + ")"
	case "-", "*":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			return t.nativeArith(ex.Op, ex, lt, rt)
		}
		return "vNumOp(" + strconv.Quote(ex.Op) + ", " + lc() + ", " + rc() + ")"
	case "/", "%":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			return t.nativeArith(ex.Op, ex, lt, rt)
		}
		return "vNumOp(" + strconv.Quote(ex.Op) + ", " + lc() + ", " + rc() + ")"
	case "**":
		return "vNumOp(\"**\", " + lc() + ", " + rc() + ")"
	case "==", "!=":
		eq := "vEqual(" + lc() + ", " + rc() + ")"
		if lt.Kind == "int" && rt.Kind == "int" {
			eq = "(" + tl() + " == " + tr() + ")"
		} else if lt.Kind == "float" || rt.Kind == "float" {
			if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
				eq = "(" + t.numOperand(lc(), lt, true) + " == " + t.numOperand(rc(), rt, true) + ")"
			}
		} else if lt.Kind == "string" && rt.Kind == "string" {
			eq = "(" + tl() + " == " + tr() + ")"
		} else if lt.Kind == "bool" && rt.Kind == "bool" {
			eq = "(" + tl() + " == " + tr() + ")"
		} else if lt.Kind == "struct" && rt.Kind == "struct" {
			if gi := t.structInfoFor(lt.Name, t.curMod.idx); gi != nil {
				eqName := "pEq" + gi.goName
				if len(gi.generics) > 0 && len(lt.TypeArgs) == len(gi.generics) {
					ta := make([]string, len(lt.TypeArgs))
					for i, a := range lt.TypeArgs {
						ta[i] = t.goType(a)
					}
					eqName += "[" + strings.Join(ta, ", ") + "]"
				}
				eq = eqName + "(" + lc() + ", " + rc() + ")"
			}
		}
		if ex.Op == "!=" {
			return "(!" + eq + ")"
		}
		return eq
	case "<", "<=", ">", ">=":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			flt := lt.Kind == "float" || rt.Kind == "float"
			return "(" + t.numOperand(lc(), lt, flt) + " " + ex.Op + " " + t.numOperand(rc(), rt, flt) + ")"
		}
		if lt.Kind == "string" && rt.Kind == "string" {
			return "(" + tl() + " " + ex.Op + " " + tr() + ")"
		}
		return "(vCompare(" + lc() + ", " + rc() + ") " + ex.Op + " 0)"
	case "in":
		return "vContains(" + rc() + ", " + lc() + ")"
	case "&", "|", "^", "<<", ">>":
		if lt.Kind == "int" && rt.Kind == "int" {
			return t.nativeArith(ex.Op, ex, lt, rt)
		}
		return "vBitOp(" + strconv.Quote(ex.Op) + ", " + lc() + ", " + rc() + ")"
	}
	t.fail(span, "native backend: unknown operator %s", ex.Op)
	return "nil"
}

// nativeArith emits a statically typed int/float binary operation. Division,
// modulo and shifts go through prelude helpers that raise catchable Vanta
// errors (division by zero, negative shift count) and give float % its
// math.Mod meaning. When both operands are Go constant expressions the left
// one is passed through nxI/nxF so the Go compiler evaluates the operation
// at run time (wrapping) instead of rejecting an overflowing constant.
func (t *transpiler) nativeArith(op string, ex *BinaryExpr, lt, rt *VType) string {
	flt := lt.Kind == "float" || rt.Kind == "float"
	l := t.numOperand(t.genExpr(ex.Left), lt, flt)
	r := t.numOperand(t.genExpr(ex.Right), rt, flt)
	return nativeArithCode(op, l, r, flt, isGoConstExpr(ex.Left) && isGoConstExpr(ex.Right))
}

func nativeArithCode(op, l, r string, flt, bothConst bool) string {
	if flt {
		switch op {
		case "/":
			return "nxFDiv(" + l + ", " + r + ")"
		case "%":
			return "nxFMod(" + l + ", " + r + ")"
		}
		if bothConst {
			l = "nxF(" + l + ")"
		}
		if op == "*" {
			// the explicit conversion stops Go fusing x*y+z into an FMA
			// (arm64 and others), which rounds differently from the
			// interpreter and VM
			return "float64(" + l + " * " + r + ")"
		}
		return "(" + l + " " + op + " " + r + ")"
	}
	switch op {
	case "+":
		return "nxAdd(" + l + ", " + r + ")"
	case "-":
		return "nxSub(" + l + ", " + r + ")"
	case "*":
		return "nxMul(" + l + ", " + r + ")"
	case "/":
		return "nxDiv(" + l + ", " + r + ")"
	case "%":
		return "nxMod(" + l + ", " + r + ")"
	case "<<":
		return "nxShl(" + l + ", " + r + ")"
	case ">>":
		return "nxShr(" + l + ", " + r + ")"
	}
	if bothConst {
		l = "nxI(" + l + ")"
	}
	return "(" + l + " " + op + " " + r + ")"
}

// isGoConstExpr reports whether e is generated as a Go constant expression
// (numeric literals combined by unary minus / bitwise not).
func isGoConstExpr(e Expr) bool {
	switch ex := e.(type) {
	case *IntLit, *FloatLit:
		return true
	case *UnaryExpr:
		return (ex.Op == "-" || ex.Op == "~") && isGoConstExpr(ex.Expr)
	}
	return false
}

// typedOperand adapts an operand whose Go value is `any` to its static type.
func (t *transpiler) typedOperand(code string, typ *VType) string {
	if isAnyReturningCall(code) {
		return t.convert(code, tAny, typ)
	}
	return code
}

// numOperand adapts an operand for a native numeric operation: handles
// any-returning subexpressions and int->float widening.
func (t *transpiler) numOperand(code string, typ *VType, wantFloat bool) string {
	if isAnyReturningCall(code) {
		if wantFloat {
			return "vAsFloat64(" + code + ")"
		}
		return "vAsInt64(" + code + ")"
	}
	if wantFloat {
		if typ != nil && typ.Kind == "int" {
			return "float64(" + code + ")"
		}
		return code
	}
	return code
}

func (t *transpiler) numConv(code string, typ *VType) string {
	if typ == nil {
		return "vAsFloat64(" + code + ")"
	}
	switch typ.Kind {
	case "float":
		return code
	case "int":
		if isAnyReturningCall(code) {
			return "vAsFloat64(" + code + ")"
		}
		return "float64(" + code + ")"
	default:
		return "vAsFloat64(" + code + ")"
	}
}

func (t *transpiler) genIfExpr(ex *IfExpr, span Span) string {
	t.iifeDepth++
	defer func() { t.iifeDepth-- }()
	if containsControlTransfer(ex) {
		t.fail(span, "return/break inside if expression is not supported by the native backend in this position (use --fast)")
	}
	rt := t.typesOf(ex)
	if rt == nil {
		rt = tAny
	}
	resT := rt
	resGo := t.goType(resT)
	res := t.temp()
	var b strings.Builder
	fmt.Fprintf(&b, "(func() %s { var %s %s = %s; ", resGo, res, resGo, zeroGo(t, rt))
	condCode := t.genCondition(ex.Cond)
	saved := t.w
	var sb strings.Builder
	t.w = &sb
	savedIfDrops := t.enterDropClosure()
	t.emit("if " + condCode + " {")
	t.pushScope()
	t.genStmtsValueAssign(ex.Then, res, rt)
	t.popScope()
	t.emit("} else {")
	if ex.Else != nil {
		t.pushScope()
		t.genStmtsValueAssign(ex.Else, res, rt)
		t.popScope()
	}
	t.emit("}")
	ifDropName, ifDropUsed := t.leaveDropClosure(savedIfDrops)
	t.w = saved
	if ifDropUsed {
		fmt.Fprintf(&b, "var %s []func()\ndefer pRunDrops(&%s)\n", ifDropName, ifDropName)
	}
	b.WriteString(sb.String())
	b.WriteString("; return " + res + " })()")
	return b.String()
}

func (t *transpiler) genBlockExpr(ex *BlockExpr, span Span) string {
	t.iifeDepth++
	defer func() { t.iifeDepth-- }()
	if containsControlTransfer(ex) {
		t.fail(span, "return/break inside block expression is not supported by the native backend in this position (use --fast)")
	}
	rt := t.typesOf(ex)
	if rt == nil {
		rt = tAny
	}
	resGo := t.goType(rt)
	res := t.temp()
	var b strings.Builder
	fmt.Fprintf(&b, "(func() %s { var %s %s = %s; ", resGo, res, resGo, zeroGo(t, rt))
	saved := t.w
	var sb strings.Builder
	t.w = &sb
	savedBlkDrops := t.enterDropClosure()
	t.pushScope()
	t.genStmtsValueAssign(ex.Stmts, res, rt)
	t.popScope()
	blkDropName, blkDropUsed := t.leaveDropClosure(savedBlkDrops)
	t.w = saved
	if blkDropUsed {
		fmt.Fprintf(&b, "var %s []func()\ndefer pRunDrops(&%s)\n", blkDropName, blkDropName)
	}
	b.WriteString(sb.String())
	b.WriteString("; return " + res + " })()")
	return b.String()
}

func (t *transpiler) genFnExpr(ex *FnExpr, span Span) string {
	// Go func literals cannot declare type parameters: generic closures
	// erase typevars to any (still fully type-safe at the Vanta level).
	savedGenCtx := t.genCtx
	if len(ex.Generics) > 0 {
		t.genCtx = nil
	}
	defer func() { t.genCtx = savedGenCtx }()
	// a non-generic closure inside a generic function may name the
	// enclosing function's type parameters
	scopeGens := ex.Generics
	if len(scopeGens) == 0 {
		scopeGens = t.genCtx
	}
	params := t.resolveParams(t.curMod, scopeGens, ex.Params)
	ft := t.typesOf(ex)
	if ft != nil && ft.Kind == "fn" {
		for i := range params {
			if ex.Params[i].Type == nil && i < len(ft.Params) && ft.Params[i] != nil && ft.Params[i].Kind != "any" && !hasTypeVar(ft.Params[i]) {
				params[i].typ = ft.Params[i]
				params[i].goT = t.goType(ft.Params[i])
			}
		}
	}
	inferred := t.inferReturnType(t.curMod, ex.Body)
	retType := t.resolveRet(t.curMod, scopeGens, ex.RetType, inferred)
	if ex.RetType == nil && (retType == nil || retType.Kind == "any") && ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" && !hasTypeVar(ft.Ret) {
		retType = ft.Ret
	}
	if ContainsYield(ex.Body) {
		retType = &VType{Kind: "generator", Elem: tAny}
	}
	body := t.genFunctionLike(t.curMod, params, ex.Body, retType)
	var ps []string
	for _, p := range params {
		ps = append(ps, goIdent(p.name)+" "+p.goT)
	}
	retGo := ""
	if retType != nil && retType.Kind != "void" {
		retGo = " " + t.goType(retType)
	}
	return fmt.Sprintf("(func(%s)%s {\n%s})", strings.Join(ps, ", "), retGo, body)
}

func (t *transpiler) genSpawn(ex *SpawnExpr, span Span) string {
	// body as zero-arg closure returning any
	savedW := t.w
	var b strings.Builder
	t.w = &b
	savedScopes := t.scopes
	savedConstructs := t.constructs
	savedRet, savedRetGo := t.retType, t.retGo
	savedTopFn := t.curTopFn
	t.topFnSeq++
	t.curTopFn = t.topFnSeq
	savedSpawnDrops := t.enterDropClosure()
	cloned := make([]map[string]*varInfo, len(t.scopes))
	for i, m := range t.scopes {
		nm := map[string]*varInfo{}
		for k, v := range m {
			nm[k] = v
		}
		cloned[i] = nm
	}
	t.scopes = cloned
	t.constructs = []string{"fn"}
	t.retType = tAny
	t.retGo = "any"
	if bodyHasTry(ex.Body) {
		t.emit("var __ctl any")
	}
	// trailing expression value becomes the fiber result
	if len(ex.Body) > 0 {
		for _, st := range ex.Body[:len(ex.Body)-1] {
			t.genStmt(st)
		}
		last := ex.Body[len(ex.Body)-1]
		if es, ok := last.(*ExprStmt); ok {
			if t.exprIsVoid(es.Expr) {
				t.genStmt(last)
				t.emit("return nil")
			} else {
				code := t.genExpr(es.Expr)
				t.markMovedGo(es.Expr)
				t.emit("return " + code)
			}
		} else {
			t.genStmt(last)
			t.emit("return nil")
		}
	} else {
		t.emit("return nil")
	}
	spawnDropName, spawnDropUsed := t.leaveDropClosure(savedSpawnDrops)
	t.curTopFn = savedTopFn
	bodyStr := b.String()
	if spawnDropUsed {
		bodyStr = fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", spawnDropName, spawnDropName) + bodyStr
	}
	t.w = savedW
	t.scopes = savedScopes
	t.constructs = savedConstructs
	t.retType, t.retGo = savedRet, savedRetGo
	return "vSpawn(func() any {\n" + bodyStr + "})"
}

func isAnyReturningCall(code string) bool {
	for _, pfx := range []string{anyIIFEPrefix, "vGetProp(", "vJoinList(", "vPush(", "vCall(", "vNeg(", "vBitNot(", "vBitOp(", "vCallMethod(", "vIndex(", "vSlice(", "vCall1(", "vCall2(", "vNumOp(", "vAdd(", "vPInt(", "vPFloat(", "vAbs(", "vMinMax(", "pMath", "pStrings", "pJSON", "pIO", "pOS", "pTime", "pRandom", "pRe", "pDT", "pNet", "pHTTP", "vReadline(", "vFiberJoin(", "pBigIntOf(", "pDecimalOf("} {
		if strings.HasPrefix(code, pfx) {
			return true
		}
	}
	return false
}
