package main

import "fmt"

// Top-level variables that named functions use.
//
// A top-level `let` normally becomes a local of C main(), which keeps the
// hot loops of a script in registers. When a named function (or method)
// refers to it, the variable is hoisted to a C global instead: the
// declaration in main becomes an assignment, and every function sees (and
// mutates) the same storage, as on the other backends.

// covNamesUsedInFns returns the identifiers that function and method bodies
// of prog mention (including inside nested lambdas and spawn blocks).
func covNamesUsedInFns(prog []Stmt) map[string]bool {
	used := map[string]bool{}
	var walk func([]Stmt)
	walk = func(body []Stmt) {
		optWalkExprs(body, func(e Expr) {
			switch ex := e.(type) {
			case *VarExpr:
				used[ex.Name] = true
			case *FnExpr:
				walk(ex.Body)
			case *SpawnExpr:
				walk(ex.Body)
			}
		})
	}
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			walk(d.Body)
		case *ImplDecl:
			for _, m := range d.Methods {
				walk(m.Body)
			}
		}
	}
	return used
}

// covHoistGlobals pre-registers the top-level variables of prog that
// functions refer to as C globals (called after imports and constants are
// registered, before function bodies are generated).
func (g *optCodegen) covHoistGlobals(prog []Stmt) {
	if g.opts.Freestanding {
		return
	}
	count := map[string]int{}
	for _, st := range prog {
		switch d := st.(type) {
		case *LetStmt:
			count[d.Name]++
		case *LetTupleStmt:
			for _, n := range d.Names {
				count[n]++
			}
		}
	}
	var used map[string]bool
	for _, st := range prog {
		d, ok := st.(*LetStmt)
		if !ok || g.topConsts[d.Name] || count[d.Name] != 1 || d.Name == "_" {
			continue
		}
		if used == nil {
			used = covNamesUsedInFns(prog)
		}
		if !used[d.Name] {
			continue
		}
		if v := g.lookupVar(d.Name); v != nil {
			continue // a function, module or constant of the same name
		}
		var vt *VType
		if d.Type != nil {
			vt = g.genResolveType(d.Type)
		} else if d.Value != nil {
			vt = g.typeOf(d.Value)
		}
		if vt == nil || vt.Kind == "any" || vt.Kind == "" || vt.Kind == "void" || vt.Kind == "typevar" {
			continue
		}
		if vt.Kind == "struct" && g.structDrops[vt.Name] {
			continue
		}
		if vt.Kind == "iface" && g.ifaceAnyDrop(vt.Name) {
			continue // like struct-drop globals: dropped at main-scope exit
		}
		ok, ct := g.covTryCType(vt, d.GetSpan())
		if !ok {
			continue
		}
		cov := g.covInit()
		if cov.hoisted == nil {
			cov.hoisted = map[*LetStmt]bool{}
		}
		cn := "vg_" + d.Name
		cov.hoisted[d] = true
		cov.globals[d.Name] = true
		if ce, _ := g.arenaAllocParts(d.Value); ce != nil {
			// Arena-backed global: a pointer into an arena chunk, so
			// reads after free fault like the interpreter's error.
			fmt.Fprintf(&g.globals, "static %s* %s;\n", ct, cn)
			g.defineVar(d.Name, &optVar{cName: cn, typ: vt, boxed: true})
			continue
		}
		fmt.Fprintf(&g.globals, "static %s %s;\n", ct, cn)
		g.defineVar(d.Name, &optVar{cName: cn, typ: vt})
	}
}

// covTryCType is cType without failing the compilation: types the backend
// cannot represent yet are reported as !ok.
func (g *optCodegen) covTryCType(t *VType, span Span) (ok bool, ct string) {
	defer func() {
		if r := recover(); r != nil {
			if _, isFail := r.(optError); !isFail {
				panic(r)
			}
			ok, ct = false, ""
		}
	}()
	return true, g.cType(t, span)
}

// covGlobalLet generates the declaration of a hoisted top-level variable:
// an assignment to its global.
func (g *optCodegen) covGlobalLet(d *LetStmt, span Span) bool {
	if g.cov == nil || !g.cov.hoisted[d] {
		return false
	}
	v := g.scopes[0][d.Name]
	if v == nil {
		return false
	}
	if ce, fe := g.arenaAllocParts(d.Value); ce != nil && v.boxed {
		arc := g.genExpr(fe.Obj)
		if !optPure(fe.Obj) {
			atmp := g.temp()
			g.emit(fmt.Sprintf("    VArena* %s = %s;", atmp, arc))
			arc = atmp
		}
		ct := g.cType(v.typ, span)
		g.emit(fmt.Sprintf("    %s = (%s*)v_arena_alloc_raw(%s, sizeof(%s));", v.cName, ct, arc, ct))
		g.emit(fmt.Sprintf("    *%s = %s;", v.cName, g.genExprAs(ce.Args[0], v.typ, span)))
		g.markMoved(d.Value)
		return true
	}
	var initCode string
	if d.Value != nil {
		initCode = g.genExprAs(d.Value, v.typ, span)
		g.markMoved(d.Value)
	} else {
		initCode = g.zeroC(v.typ, span)
	}
	g.emit(fmt.Sprintf("    %s = %s;", v.cName, initCode))
	return true
}

// covTypeOf refines expression types the checker leaves as any: a call to a
// named function whose result type --opt inferred from its body (an
// unannotated `fn mk(n: int) { return spawn { ... } }`).
func (g *optCodegen) covTypeOf(e Expr) *VType {
	ce, ok := e.(*CallExpr)
	if !ok {
		return nil
	}
	if t := g.covPolyTypeOf(ce); t != nil {
		return t
	}
	if ve, isVar := ce.Fn.(*VarExpr); isVar && ve.Name == "copy" && len(ce.Args) == 1 && g.covBuiltinFree("copy") {
		if t, ok := g.types[e]; ok && t != nil && covConcrete(t) {
			return nil
		}
		if at := g.typeOf(ce.Args[0]); covConcrete(at) {
			if at.Kind == "ref" {
				return at.Elem
			}
			return at
		}
	}
	if fe, isField := ce.Fn.(*FieldExpr); isField && fe.Name == "join" && len(ce.Args) == 0 {
		if t, ok := g.types[e]; ok && t != nil && t.Kind != "any" {
			return nil
		}
		ot := g.typeOf(fe.Obj)
		if ot != nil && ot.Kind == "ref" {
			ot = ot.Elem
		}
		if ot != nil && ot.Kind == "fiber" {
			return g.fiberResultType(ot, fe.GetSpan())
		}
		return nil
	}
	ve, ok := ce.Fn.(*VarExpr)
	if !ok {
		return nil
	}
	if t, ok := g.types[e]; ok && t != nil && t.Kind != "any" {
		return nil
	}
	sig := g.fnSigs[ve.Name]
	if sig == nil || sig.Ret == nil || sig.Ret.Kind == "any" {
		return nil
	}
	if v := g.lookupVar(ve.Name); v == nil || !v.isDirectFn || v.cName != "fn_"+ve.Name {
		return nil
	}
	return sig.Ret
}

// covNoneLet declares a variable bound to a value that is always none (the
// join of a fiber whose body returns nothing): the initializer runs for its
// effects and the variable reads as none.
func (g *optCodegen) covNoneLet(d *LetStmt, span Span) bool {
	if d.Type != nil || d.Value == nil {
		return false
	}
	vt := g.typeOf(d.Value)
	if vt == nil || (vt.Kind != "none" && vt.Kind != "void") {
		return false
	}
	code := g.genExpr(d.Value)
	if code != "" {
		g.emit(fmt.Sprintf("    (void)(%s);", code))
	}
	g.defineVar(d.Name, &optVar{cName: "0", typ: tVoid})
	return true
}
