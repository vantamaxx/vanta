// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// ---------- Match ----------

// genMatchAssign emits match arms as statements assigning into res.
func (t *transpiler) genMatchAssign(ex *MatchExpr, res string, rt *VType) {
	scrutT := t.temp()
	matched := t.temp()
	scrutType := t.typesOf(ex.Scr)
	t.emit(fmt.Sprintf("var %s %s = %s", scrutT, t.goType(scrutType), t.convert(t.genExpr(ex.Scr), t.typesOf(ex.Scr), scrutType)))
	t.emit(matched + " := false")
	for _, arm := range ex.Arms {
		t.pushScope()
		var bindNames []string
		seen := map[string]bool{}
		for _, p := range arm.Patterns {
			collectPatBinds(p, &bindNames, seen)
		}
		bindTypes := map[string]*VType{}
		var findBindType func(p Pattern)
		findBindType = func(p Pattern) {
			switch pp := p.(type) {
			case *PatVar:
				if _, ok := bindTypes[pp.Name]; !ok {
					if pt, ok2 := t.curMod.patTypes[p]; ok2 {
						bindTypes[pp.Name] = pt
					} else {
						bindTypes[pp.Name] = tAny
					}
				}
			case *PatSome:
				findBindType(pp.Inner)
			case *PatOk:
				findBindType(pp.Inner)
			case *PatErr:
				findBindType(pp.Inner)
			case *PatList:
				for _, e := range pp.Elems {
					findBindType(e)
				}
			case *PatTuple:
				for _, e := range pp.Elems {
					findBindType(e)
				}
			case *PatStruct:
				for _, f := range pp.Fields {
					if f.Pat != nil {
						findBindType(f.Pat)
					}
				}
			case *PatEnum:
				for _, a := range pp.Args {
					findBindType(a)
				}
			}
		}
		for _, p := range arm.Patterns {
			findBindType(p)
		}
		t.emit(fmt.Sprintf("if !%s {", matched))
		for _, bn := range bindNames {
			bt := bindTypes[bn]
			if bt == nil {
				bt = tAny
			}
			t.defineVar(bn, &varInfo{goName: goIdent(bn), typ: bt})
			t.emit(fmt.Sprintf("var %s %s = %s", goIdent(bn), t.goType(bt), zeroGo(t, bt)))
		}
		okVar := t.temp() + "ok"
		t.emit(okVar + " := true")
		for altIdx, pat := range arm.Patterns {
			if altIdx > 0 {
				t.emit(fmt.Sprintf("if !%s {", matched))
			}
			t.emit(okVar + " = true")
			t.genPatternSteps(pat, scrutT, scrutType, okVar)
			for _, bn := range bindNames {
				t.emit("_ = " + goIdent(bn))
			}
			cond := okVar
			if arm.Guard != nil {
				cond += " && " + t.genCondition(arm.Guard)
			}
			t.emit("if " + cond + " {")
			t.emit(matched + " = true")
			t.pushScope()
			if isStmtFormExpr(arm.Body) {
				t.genValueAssignStmt(arm.Body, res, rt)
			} else if t.exprIsVoid(arm.Body) {
				t.emit(t.genExpr(arm.Body))
			} else {
				code := t.genExpr(arm.Body)
				t.markMovedGo(arm.Body)
				t.emit(res + " = " + t.convert(code, t.typesOf(arm.Body), rt))
			}
			t.popScope()
			t.emit("}")
			if altIdx > 0 {
				t.emit("}")
			}
		}
		t.emit("}")
		t.popScope()
	}
	t.emit(fmt.Sprintf("if !%s { vThrowf(\"match is non-exhaustive: no pattern matched %%s\", vStr(%s)) }", matched, scrutT))
}

func (t *transpiler) genMatch(ex *MatchExpr, span Span) string {
	t.iifeDepth++
	defer func() { t.iifeDepth-- }()
	if containsControlTransfer(ex) {
		t.fail(span, "return/break inside match expression is not supported by the native backend in this position (use --fast)")
	}
	rt := t.typesOf(ex)
	if rt == nil {
		rt = tAny
	}
	resGo := t.goType(rt)
	res := t.temp()
	var b strings.Builder
	fmt.Fprintf(&b, "(func() %s { var %s %s = %s; ", resGo, res, resGo, zeroGo(t, rt))
	savedW := t.w
	var sb strings.Builder
	t.w = &sb
	savedMatchDrops := t.enterDropClosure()
	t.genMatchAssign(ex, res, rt)
	matchDropName, matchDropUsed := t.leaveDropClosure(savedMatchDrops)
	t.w = savedW
	if matchDropUsed {
		fmt.Fprintf(&b, "var %s []func()\ndefer pRunDrops(&%s)\n", matchDropName, matchDropName)
	}
	b.WriteString(sb.String())
	b.WriteString("return " + res + " })()")
	return b.String()
}

// isStmtFormExpr reports whether an expression should be generated in
// statement form (native if/block/match) rather than as an IIFE, so that
// return/break/continue inside it keep their native meaning.
func isStmtFormExpr(e Expr) bool {
	switch e.(type) {
	case *IfExpr, *BlockExpr, *MatchExpr:
		return true
	}
	return false
}

// genValueAssignStmt assigns an expression's value to a Go variable using
// statement-form generation for if/block/match.
func (t *transpiler) genValueAssignStmt(e Expr, target string, targetType *VType) {
	switch ex := e.(type) {
	case *IfExpr:
		t.emit("if " + t.genCondition(ex.Cond) + " {")
		t.pushScope()
		t.genStmtsValueAssign(ex.Then, target, targetType)
		t.popScope()
		if ex.Else != nil {
			t.emit("} else {")
			t.pushScope()
			t.genStmtsValueAssign(ex.Else, target, targetType)
			t.popScope()
		}
		t.emit("}")
	case *BlockExpr:
		t.emit("{")
		t.pushScope()
		t.genStmtsValueAssign(ex.Stmts, target, targetType)
		t.popScope()
		t.emit("}")
	case *MatchExpr:
		t.genMatchAssign(ex, target, targetType)
	default:
		code := t.genExpr(e)
		t.markMovedGo(e)
		t.emit(target + " = " + t.convert(code, t.typesOf(e), targetType))
	}
}

// genExprStmtForm generates if/block/match used as a statement (value dropped).
func (t *transpiler) genExprStmtForm(e Expr) {
	switch ex := e.(type) {
	case *IfExpr:
		t.emit("if " + t.genCondition(ex.Cond) + " {")
		t.pushScope()
		t.genStmts(ex.Then)
		t.popScope()
		if ex.Else != nil {
			t.emit("} else {")
			t.pushScope()
			t.genStmts(ex.Else)
			t.popScope()
		}
		t.emit("}")
	case *BlockExpr:
		t.emit("{")
		t.pushScope()
		t.genStmts(ex.Stmts)
		t.popScope()
		t.emit("}")
	case *MatchExpr:
		tmp := t.temp()
		t.emit("var " + tmp + " any")
		t.emit("_ = " + tmp) // every arm may be a statement (a send, a void call)
		t.genMatchAssign(ex, tmp, tAny)
	}
}

// containsControlTransfer reports whether e contains a return/break/continue
// that targets outside e (stopping at FnExpr/SpawnExpr boundaries).
func containsControlTransfer(e Expr) bool {
	transfer := false
	loopDepth := 0
	var walkE func(e Expr)
	var walkS func(stmts []Stmt)
	walkE = func(e Expr) {
		if e == nil || transfer {
			return
		}
		switch ex := e.(type) {
		case *FnExpr, *SpawnExpr:
			// boundaries
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, a := range ex.Arms {
				walkE(a.Guard)
				walkE(a.Body)
			}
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
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *RecvExpr:
			walkE(ex.Ch)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			if transfer {
				return
			}
			switch d := st.(type) {
			case *ReturnStmt:
				transfer = true
			case *BreakStmt, *ContinueStmt:
				if loopDepth == 0 {
					transfer = true
				}
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *BlockStmt:
				walkS(d.Stmts)
			case *WhileStmt:
				walkE(d.Cond)
				loopDepth++
				walkS(d.Body)
				loopDepth--
			case *ForStmt:
				walkE(d.Iter)
				loopDepth++
				walkS(d.Body)
				loopDepth--
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkE(e)
	return transfer
}

func (t *transpiler) genPatternSteps(p Pattern, cur string, curType *VType, okVar string) {
	switch pp := p.(type) {
	case *PatWildcard:
		// matches
	case *PatVar:
		if vi := t.lookupVar(pp.Name); vi != nil {
			t.emit(vi.goName + " = " + t.convert(cur, tAny, vi.typ))
		}
	case *PatLiteral:
		t.emit(fmt.Sprintf("%s = %s && vEqual(%s, %s)", okVar, okVar, cur, t.genExpr(pp.Value)))
	case *PatSome:
		nt := t.temp()
		t.emit(fmt.Sprintf("%s = %s && vIsSome(%s)", okVar, okVar, cur))
		t.emit(fmt.Sprintf("if %s { %s := vUnwrapSome(%s); _ = %s;", okVar, nt, cur, nt))
		t.genPatternSteps(pp.Inner, nt, nil, okVar)
		t.emit("}")
	case *PatOk:
		nt := t.temp()
		t.emit(fmt.Sprintf("%s = %s && vIsOk(%s)", okVar, okVar, cur))
		t.emit(fmt.Sprintf("if %s { %s := vUnwrapOk(%s); _ = %s;", okVar, nt, cur, nt))
		t.genPatternSteps(pp.Inner, nt, nil, okVar)
		t.emit("}")
	case *PatErr:
		nt := t.temp()
		t.emit(fmt.Sprintf("%s = %s && vIsErr(%s)", okVar, okVar, cur))
		t.emit(fmt.Sprintf("if %s { %s := vUnwrapErr(%s); _ = %s;", okVar, nt, cur, nt))
		t.genPatternSteps(pp.Inner, nt, nil, okVar)
		t.emit("}")
	case *PatList:
		t.emit(fmt.Sprintf("%s = %s && vIsList(%s) && vLen(%s) == int64(%d)", okVar, okVar, cur, cur, len(pp.Elems)))
		for i, el := range pp.Elems {
			nt := t.temp()
			t.emit(fmt.Sprintf("if %s { %s := vIndex(%s, int64(%d)); _ = %s;", okVar, nt, cur, i, nt))
			t.genPatternSteps(el, nt, nil, okVar)
			t.emit("}")
		}
	case *PatTuple:
		t.emit(fmt.Sprintf("%s = %s && vIsTuple(%s) && vLen(%s) == int64(%d)", okVar, okVar, cur, cur, len(pp.Elems)))
		for i, el := range pp.Elems {
			nt := t.temp()
			var et *VType = tAny
			if curType != nil && curType.Kind == "tuple" && i < len(curType.Params) {
				et = curType.Params[i]
			}
			t.emit(fmt.Sprintf("if %s { %s := %s; _ = %s;", okVar, nt, t.convert(fmt.Sprintf("vTupleGet(%s, %d)", cur, i), tAny, et), nt))
			t.genPatternSteps(el, nt, et, okVar)
			t.emit("}")
		}
	case *PatEnum:
		ei := t.enumInfoFor(pp.EnumName, t.curMod.idx)
		fts := []*VType(nil)
		if ei != nil {
			fts = ei.variants[pp.Variant]
		}
		if curType != nil && curType.Kind == "enum" && curType.Name == pp.EnumName {
			t.emit(fmt.Sprintf("%s = %s && %s.Variant == %q && len(%s.Fields) == %d", okVar, okVar, cur, pp.Variant, cur, len(pp.Args)))
			for i, ap := range pp.Args {
				nt := t.temp()
				var ft *VType = tAny
				if i < len(fts) {
					ft = fts[i]
				}
				t.emit(fmt.Sprintf("if %s { %s := %s; _ = %s;", okVar, nt, t.convert(fmt.Sprintf("%s.Fields[%d]", cur, i), tAny, ft), nt))
				t.genPatternSteps(ap, nt, ft, okVar)
				t.emit("}")
			}
		} else {
			fs := t.temp()
			ok2 := t.temp() + "ok"
			t.emit(fmt.Sprintf("%s, %s := vEnumMatch(%s, %q, %q); %s = %s && %s && len(%s) == %d", fs, ok2, cur, pp.EnumName, pp.Variant, okVar, okVar, ok2, fs, len(pp.Args)))
			for i, ap := range pp.Args {
				nt := t.temp()
				var ft *VType = tAny
				if i < len(fts) {
					ft = fts[i]
				}
				t.emit(fmt.Sprintf("if %s { %s := %s; _ = %s;", okVar, nt, t.convert(fmt.Sprintf("%s[%d]", fs, i), tAny, ft), nt))
				t.genPatternSteps(ap, nt, ft, okVar)
				t.emit("}")
			}
		}
	case *PatStruct:
		gi := t.structInfoFor(pp.Name, t.curMod.idx)
		if gi == nil {
			t.emit(okVar + " = false")
			return
		}
		sv := t.temp()
		if curType != nil && curType.Kind == "struct" {
			t.emit(fmt.Sprintf("%s := %s", sv, cur))
		} else {
			t.emit(fmt.Sprintf("var %s %s; var %s bool; %s, %s = %s.(%s); %s = %s && %s", sv, gi.goName, sv+"ok", sv, sv+"ok", cur, gi.goName, okVar, okVar, sv+"ok"))
		}
		for _, f := range pp.Fields {
			var goField string
			if len(f.Name) > 2 && f.Name[:2] == "__" {
				var idx int
				fmt.Sscanf(f.Name[2:], "%d", &idx)
				if idx < 0 || idx >= len(gi.fields) {
					continue
				}
				goField = gi.fields[idx].goName
			} else {
				fi, ok := gi.fieldIdx[f.Name]
				if !ok {
					continue
				}
				goField = gi.fields[fi].goName
			}
			nt := t.temp()
			t.emit(fmt.Sprintf("if %s { %s := %s.%s; _ = %s;", okVar, nt, sv, goField, nt))
			if f.Pat != nil {
				t.genPatternSteps(f.Pat, nt, nil, okVar)
			}
			t.emit("}")
		}
	}
}

// ---------- Assignment ----------

func (t *transpiler) genAssignStmt(ex *AssignExpr) {
	if isStmtFormExpr(ex.Value) {
		vt := t.typesOf(ex.Value)
		tmp := t.temp()
		t.emit("var " + tmp + " " + t.goType(vt) + " = " + zeroGo(t, vt))
		t.genValueAssignStmt(ex.Value, tmp, vt)
		t.genAssignWithValue(ex, tmp, "")
		return
	}
	t.genAssignWithValue(ex, t.genExpr(ex.Value), "")
}

func (t *transpiler) genAssignWithValue(ex *AssignExpr, valCode string, valTemp string) {
	if ve, ok := ex.Value.(*VarExpr); ok {
		if src := t.lookupVar(ve.Name); src != nil {
			if !isVarExpr(ex.Target) || ex.Target.(*VarExpr).Name != ve.Name {
				src.movedAway = true
			}
		}
	}
	span := ex.GetSpan()
	valType := t.typesOf(ex.Value)
	if ex.Op != "=" {
		// compound: load current, combine, store
		curCode, curType := t.genTargetLoad(ex.Target, span)
		resType := t.typesOf(ex)
		if resType == nil {
			resType = curType
		}
		curT := t.temp()
		newT := t.temp()
		op := ex.Op[:len(ex.Op)-1]
		curCode = t.compoundIndexLoad(op, curCode, curType, valType)
		t.emit(fmt.Sprintf("var %s %s = %s", curT, t.goType(curType), t.convert(curCode, curType, curType)))
		comb := t.combineBinary(op, curT, valCode, curType, valType)
		t.emit(fmt.Sprintf("var %s %s = %s", newT, t.goType(resType), t.convert(comb, resType, resType)))
		t.genAssignStore(ex.Target, newT, resType, span)
		if valTemp != "" {
			t.emit(valTemp + " = " + newT)
		}
		return
	}
	_ = valTemp
	t.genAssignStore(ex.Target, valCode, valType, span)
}

func (t *transpiler) combineBinary(op, lc, rc string, lt, rt *VType) string {
	if lt == nil {
		lt = tAny
	}
	if rt == nil {
		rt = tAny
	}
	switch op {
	case "+":
		if lt.Kind == "string" && rt.Kind == "string" {
			return "(" + t.typedOperand(lc, lt) + " + " + t.typedOperand(rc, rt) + ")"
		}
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			flt := lt.Kind == "float" || rt.Kind == "float"
			return nativeArithCode(op, t.numOperand(lc, lt, flt), t.numOperand(rc, rt, flt), flt, false)
		}
		return "vAdd(" + lc + ", " + rc + ")"
	case "-", "*", "/", "%", "**":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) && op != "**" {
			flt := lt.Kind == "float" || rt.Kind == "float"
			return nativeArithCode(op, t.numOperand(lc, lt, flt), t.numOperand(rc, rt, flt), flt, false)
		}
		return "vNumOp(" + strconv_Quote(op) + ", " + lc + ", " + rc + ")"
	case "&", "|", "^", "<<", ">>":
		if lt.Kind == "int" && rt.Kind == "int" {
			return nativeArithCode(op, t.numOperand(lc, lt, false), t.numOperand(rc, rt, false), false, false)
		}
		return "vBitOp(" + strconv_Quote(op) + ", " + lc + ", " + rc + ")"
	}
	return rc
}

func strconv_Quote(s string) string {
	return "\"" + s + "\""
}

func (t *transpiler) genTargetLoad(target Expr, span Span) (string, *VType) {
	switch tgt := target.(type) {
	case *VarExpr:
		vi := t.lookupVar(tgt.Name)
		if vi == nil {
			t.fail(span, "native backend: assignment to undefined '%s'", tgt.Name)
		}
		return vi.goName, vi.typ
	case *UnaryExpr:
		if tgt.Op == "*" {
			rt := t.typesOf(tgt.Expr)
			var inner *VType = tAny
			if rt != nil && rt.Kind == "ref" && rt.Elem != nil {
				inner = rt.Elem
			}
			return t.convert("vDeref("+t.genExpr(tgt.Expr)+")", tAny, inner), inner
		}
	case *IndexExpr:
		return "vIndex(" + t.genExpr(tgt.Obj) + ", " + t.genExpr(tgt.Index) + ")", t.typesOf(target)
	case *FieldExpr:
		rt := t.effectiveRecvType(tgt.Obj, t.typesOf(tgt.Obj))
		objCode := t.genExpr(tgt.Obj)
		if rt != nil && rt.Kind == "ref" {
			objCode = t.convert("vDeref("+objCode+")", tAny, rt.Elem)
			rt = rt.Elem
		}
		objCode = t.structRecv(objCode, rt)
		if rt != nil && rt.Kind == "struct" {
			if t.usesArena {
				objCode = "pArenaTouch(" + objCode + ")"
			}
			gi := t.structInfoFor(rt.Name, t.curMod.idx)
			if gi != nil {
				if idx, ok := gi.fieldIdx[tgt.Name]; ok {
					return objCode + "." + gi.fields[idx].goName, gi.fields[idx].typ
				}
			}
		}
		t.fail(span, "native backend: field load on %s is not supported", rt)
	}
	t.fail(span, "invalid assignment target")
	return "nil", tAny
}

func (t *transpiler) genAssignStore(target Expr, valCode string, valType *VType, span Span) {
	switch tgt := target.(type) {
	case *VarExpr:
		vi := t.lookupVar(tgt.Name)
		if vi == nil {
			t.fail(span, "native backend: assignment to undefined '%s'", tgt.Name)
		}
		t.emit(vi.goName + " = " + t.convert(valCode, valType, vi.typ))
	case *UnaryExpr:
		if tgt.Op == "*" {
			t.emit("vStoreRef(" + t.genExpr(tgt.Expr) + ", " + valCode + ")")
			return
		}
		t.fail(span, "invalid assignment target")
	case *IndexExpr:
		if !t.usesArena && isVarExpr(tgt.Obj) {
			if ot := t.typesOf(tgt.Obj); ot != nil && ot.Kind == "array" {
				oc := t.genExpr(tgt.Obj)
				ic := t.genExpr(tgt.Index)
				switch ot.Name {
				case "i64":
					t.emit("pSetIdxI64(" + oc + ", " + ic + ", " + valCode + ")")
					return
				case "f64":
					t.emit("pSetIdxF64(" + oc + ", " + ic + ", " + valCode + ")")
					return
				case "u8":
					t.emit("pSetIdxU8(" + oc + ", " + ic + ", " + valCode + ")")
					return
				}
			}
		}
		t.emit("vSetIndex(" + t.genExpr(tgt.Obj) + ", " + t.genExpr(tgt.Index) + ", " + valCode + ")")
	case *FieldExpr:
		rt := t.effectiveRecvType(tgt.Obj, t.typesOf(tgt.Obj))
		rawObj := t.genExpr(tgt.Obj)
		isRef := false
		objCode := rawObj
		if rt != nil && rt.Kind == "ref" {
			isRef = true
			objCode = t.convert("vDeref("+rawObj+")", tAny, rt.Elem)
			rt = rt.Elem
		}
		if rt != nil && rt.Kind == "struct" {
			gi := t.structInfoFor(rt.Name, t.curMod.idx)
			if gi != nil {
				if idx, ok := gi.fieldIdx[tgt.Name]; ok {
					f := gi.fields[idx]
					if isRef {
						tmp := t.temp()
						check := ""
						if t.usesArena {
							check = fmt.Sprintf("pCheckArena(%s._arena); ", tmp)
						}
						t.emit(fmt.Sprintf("%s := %s; %s%s.%s = %s; vStoreRef(%s, %s)", tmp, objCode, check, tmp, f.goName, t.convert(valCode, valType, f.typ), rawObj, tmp))
						return
					}
					if !t.isAddressableExpr(tgt.Obj) {
						// the struct lives inside a container (list/map
						// element, ...): update a copy and store it back
						tmp := t.temp()
						recv := t.structRecv(objCode, rt)
						if t.usesArena {
							recv = "pArenaTouch(" + recv + ")"
						}
						t.emit(fmt.Sprintf("%s := %s", tmp, recv))
						t.emit(fmt.Sprintf("%s.%s = %s", tmp, f.goName, t.convert(valCode, valType, f.typ)))
						switch tgt.Obj.(type) {
						case *IndexExpr, *FieldExpr:
							t.genAssignStore(tgt.Obj, tmp, rt, span)
						default:
							t.emit("_ = " + tmp)
						}
						return
					}
					addrObj := t.addrPlaceCode(tgt.Obj, span)
					t.emit(addrObj + "." + f.goName + " = " + t.convert(valCode, valType, f.typ))
					return
				}
			}
		}
		if rt == nil || rt.Kind == "any" {
			t.genDynFieldStore(tgt, rawObj, valCode, valType, span)
			return
		}
		t.fail(span, "native backend: field assignment on %s is not supported", rt)
	default:
		t.fail(span, "invalid assignment target")
	}
}

// addrPlaceCode renders an addressable variable/struct-field lvalue without
// wrapping subexpressions in value calls, emitting runtime arena checks at each
// struct hop when the program imports arena.
func (t *transpiler) addrPlaceCode(e Expr, span Span) string {
	switch ex := e.(type) {
	case *VarExpr:
		code := t.genVar(ex, span)
		if t.usesArena {
			if vt := t.effectiveRecvType(ex, t.typesOf(ex)); vt != nil && vt.Kind == "struct" {
				t.emit("pCheckArena(" + code + "._arena)")
			}
		}
		return code
	case *FieldExpr:
		base := t.addrPlaceCode(ex.Obj, span)
		rt := t.effectiveRecvType(ex.Obj, t.typesOf(ex.Obj))
		fieldGo := goFieldName(ex.Name)
		if rt != nil && rt.Kind == "struct" {
			if gi := t.structInfoFor(rt.Name, t.curMod.idx); gi != nil {
				if idx, ok := gi.fieldIdx[ex.Name]; ok {
					fieldGo = gi.fields[idx].goName
				}
			}
		}
		res := base + "." + fieldGo
		if t.usesArena {
			if ft := t.typesOf(ex); ft != nil && ft.Kind == "struct" {
				t.emit("pCheckArena(" + res + "._arena)")
			}
		}
		return res
	}
	return t.genExpr(e)
}
