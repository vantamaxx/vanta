package main

import (
	"fmt"
	"reflect"
	"strings"
)

// Functions with unannotated parameters.
//
// `fn longest(a, b) { ... }` accepts any argument types on the other
// backends. --opt specializes such a function per call site: each distinct
// tuple of argument types gets its own C function (fn_longest__p1,
// fn_longest__p2, ...), whose parameters have those concrete types. This
// applies to functions that are only ever called directly by name (a
// function used as a value needs one fixed signature and keeps the older
// inference from its call sites).

type optCovPoly struct {
	decl    *FnDecl
	name    string // Vanta name (T.m for a method)
	cPrefix string // fn_f, or S_T_m for a method
	base    *VType // the declared signature (self first for a method)
	dyn     []bool // per parameter: specialized to the argument's type
	argOff  int    // 1 for a method: parameter i takes argument i-1
	specs   map[string]*optCovPolySpec
}

type optCovPolySpec struct {
	cName     string
	sig       *VType
	inferring bool
	emitted   bool
}

// covNameUses counts, over the whole program, how often each name is
// referenced and how often it is the callee of a plain positional call.
func covNameUses(prog []Stmt) (refs, calls map[string]int, badCall map[string]bool) {
	refs, calls, badCall = map[string]int{}, map[string]int{}, map[string]bool{}
	// a method name m is counted as ".m"

	exprT := reflect.TypeOf((*Expr)(nil)).Elem()
	stmtT := reflect.TypeOf((*Stmt)(nil)).Elem()
	seen := map[uintptr]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Ptr:
			if v.IsNil() {
				return
			}
			if seen[v.Pointer()] {
				return
			}
			seen[v.Pointer()] = true
			switch n := v.Interface().(type) {
			case *VarExpr:
				refs[n.Name]++
			case *FieldExpr:
				refs["."+n.Name]++
			case *CallExpr:
				key := ""
				switch fn := n.Fn.(type) {
				case *VarExpr:
					key = fn.Name
				case *FieldExpr:
					key = "." + fn.Name
				}
				if key != "" {
					calls[key]++
					for _, an := range n.ArgNames {
						if an != "" {
							badCall[key] = true
						}
					}
				}
			}
			walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				f := v.Field(i)
				if !f.CanInterface() && f.Kind() != reflect.Struct {
					continue
				}
				walk(f)
			}
		case reflect.Slice, reflect.Array:
			et := v.Type().Elem()
			if et.Kind() == reflect.Uint8 || et.Kind() == reflect.String || et.Kind() == reflect.Int {
				return
			}
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		case reflect.Map:
			if v.Type().Key().Implements(exprT) || v.Type().Elem().Implements(exprT) || v.Type().Elem().Implements(stmtT) {
				for _, k := range v.MapKeys() {
					walk(k)
					walk(v.MapIndex(k))
				}
			}
		}
	}
	for _, st := range prog {
		walk(reflect.ValueOf(st))
	}
	return
}

// covPolyInit computes the program-wide facts the decisions below use.
func (g *optCodegen) covPolyInit(prog []Stmt) *optCovState {
	cov := g.covInit()
	if cov.nameRefs == nil {
		cov.nameRefs, cov.nameCalls, cov.badCall = covNameUses(prog)
		cov.poly = map[string]*optCovPoly{}
		cov.declCount = map[string]int{}
		for _, st := range prog {
			if fd, ok := st.(*FnDecl); ok {
				cov.declCount[fd.Name]++
			}
		}
	}
	return cov
}

// covPolyDecl decides whether d is specialized per call site; if so it
// registers the function's name (no fixed C function is declared).
func (g *optCodegen) covPolyDecl(d *FnDecl, prog []Stmt) bool {
	if g.opts.Freestanding || d.Memo || d.Extern || len(d.Generics) > 0 || isCExtern(d) || d.CName != "" {
		return false
	}
	sig := g.chk.fnSigOfDecl(d, "")
	dyn := make([]bool, len(d.Params))
	any := false
	for i := range d.Params {
		if sig.Params[i] != nil && sig.Params[i].Kind == "any" {
			dyn[i], any = true, true
		}
	}
	if !any {
		return false
	}
	cov := g.covPolyInit(prog)
	// (a function nobody calls is never emitted)
	if cov.declCount[d.Name] != 1 || cov.nameRefs[d.Name] != cov.nameCalls[d.Name] || cov.badCall[d.Name] {
		return false
	}
	if !covCallArity(prog, d.Name, false, len(d.Params)) {
		return false
	}
	for i := range d.Params {
		if dyn[i] {
			if inf := g.inferParamFromCalls(d.Name, i); inf != nil {
				sig.Params[i] = inf
			}
		}
	}
	g.fnSigs[d.Name] = sig
	cov.poly[d.Name] = &optCovPoly{decl: d, name: d.Name, cPrefix: "fn_" + d.Name, base: sig, dyn: dyn, specs: map[string]*optCovPolySpec{}}
	g.defineVar(d.Name, &optVar{cName: "fn_" + d.Name, typ: sig, isDirectFn: true})
	return true
}

// covPolyMethodDecl is covPolyDecl for a struct method; sig is its
// signature with the receiver's type first.
func (g *optCodegen) covPolyMethodDecl(typeName string, m *FnDecl, sig *VType, prog []Stmt) bool {
	if g.opts.Freestanding || len(m.Generics) > 0 || m.Name == "drop" || g.structInfos[typeName] == nil || len(m.Params) == 0 {
		return false
	}
	dyn := make([]bool, len(m.Params))
	any := false
	for i := 1; i < len(m.Params) && i < len(sig.Params); i++ {
		if sig.Params[i] != nil && sig.Params[i].Kind == "any" {
			dyn[i], any = true, true
		}
	}
	if !any {
		return false
	}
	cov := g.covPolyInit(prog)
	key := "." + m.Name
	if cov.nameRefs[key] != cov.nameCalls[key] || cov.badCall[key] {
		return false
	}
	if !covCallArity(prog, m.Name, true, len(m.Params)-1) {
		return false
	}
	cov.poly[typeName+"."+m.Name] = &optCovPoly{decl: m, name: typeName + "." + m.Name, cPrefix: "S_" + typeName + "_" + m.Name, base: sig, dyn: dyn, argOff: 1, specs: map[string]*optCovPolySpec{}}
	return true
}

// covIsPolyMethod reports whether a method's body is emitted per call site.
func (g *optCodegen) covIsPolyMethod(typeName string, m *FnDecl) bool {
	return g.cov != nil && g.cov.poly != nil && g.cov.poly[typeName+"."+m.Name] != nil && g.cov.poly[typeName+"."+m.Name].decl == m
}

// covCallArity reports whether every call of name (a method name when
// method) passes exactly n arguments.
func covCallArity(prog []Stmt, name string, method bool, n int) bool {
	ok := true
	var walk func([]Stmt)
	walk = func(body []Stmt) {
		optWalkExprs(body, func(e Expr) {
			switch ex := e.(type) {
			case *CallExpr:
				if ve, isVar := ex.Fn.(*VarExpr); !method && isVar && ve.Name == name && len(ex.Args) != n {
					ok = false
				}
				if fe, isField := ex.Fn.(*FieldExpr); method && isField && fe.Name == name && len(ex.Args) != n {
					ok = false
				}
			case *FnExpr:
				walk(ex.Body)
			case *SpawnExpr:
				walk(ex.Body)
			}
		})
	}
	var top []Stmt
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			walk(d.Body)
		case *ImplDecl:
			for _, m := range d.Methods {
				walk(m.Body)
			}
		default:
			top = append(top, st)
		}
	}
	walk(top)
	return ok
}

// covIsPoly reports whether d's body is emitted per call site instead of once.
func (g *optCodegen) covIsPoly(d *FnDecl) bool {
	return g.cov != nil && g.cov.poly != nil && g.cov.poly[d.Name] != nil && g.cov.poly[d.Name].decl == d
}

// covPolyOf returns the specialized function a call refers to, if any.
func (g *optCodegen) covPolyOf(ex *CallExpr) *optCovPoly {
	if g.cov == nil || g.cov.poly == nil {
		return nil
	}
	ve, ok := ex.Fn.(*VarExpr)
	if !ok {
		return nil
	}
	p := g.cov.poly[ve.Name]
	if p == nil || p.argOff != 0 {
		return nil
	}
	v := g.lookupVar(ve.Name)
	if v == nil || !v.isDirectFn {
		return nil // shadowed by a local
	}
	if v.cName != "fn_"+ve.Name {
		// Inside the emission of one of p's own clones the function's
		// name is bound to that clone's C function (covPolyEnsure), so
		// self-calls arrive with a clone cName. They still belong to p:
		// covPolySpec picks (or creates) the clone matching the actual
		// argument types at this call site, which may differ from the
		// enclosing clone (e.g. a json.parse result passed on).
		isClone := false
		for _, s := range p.specs {
			if s.cName == v.cName {
				isClone = true
				break
			}
		}
		if !isClone {
			return nil // shadowed by a local
		}
	}
	return p
}

// covPolySpec returns the specialization of p for the argument types of
// args, computing its signature (but not emitting it).
func (g *optCodegen) covPolySpec(p *optCovPoly, args []Expr) *optCovPolySpec {
	params := make([]*VType, len(p.decl.Params))
	anyMapped := false
	for i := range p.decl.Params {
		pt := p.base.Params[i]
		ai := i - p.argOff
		if p.dyn[i] && ai >= 0 && ai < len(args) && len(p.specs) < 32 {
			if at := g.genLower(g.typeOf(args[ai])); covConcrete(at) && (g.optGenConcrete(at) || at.Kind == "iface") {
				pt = at
			}
		}
		params[i] = pt
	}
	// A lambda passed for a dynamic parameter has no concrete fn type of
	// its own (its parameters are unannotated), so the pass above leaves
	// the parameter boxed as json and calling it in the body fails.
	// Refine it from the way the body calls that parameter and the other
	// argument types at this call site (apply(fn(s) => len(s), "hi")).
	if p.argOff == 0 {
		for i := range p.decl.Params {
			if !p.dyn[i] || i >= len(args) {
				continue
			}
			fx, ok := args[i].(*FnExpr)
			if !ok {
				continue
			}
			if pt := params[i]; pt != nil && pt.Kind == "fn" && covConcrete(pt) && g.optGenConcrete(pt) {
				continue
			}
			if ft := g.covPolyInferLambdaSig(p, i, fx, params); ft != nil {
				params[i] = ft
			}
		}
	}
	// If one dynamic parameter's argument is a dynamic (json) value, box
	// the other non-function dynamic parameters to json as well. A mixed
	// clone (json, list<int>) cannot compile a body that guards on the
	// runtime types agreeing (diff_into indexes want[i] in its list
	// branch, generated whenever got may be a list). Function-typed
	// parameters keep their concrete signature: calling them is the
	// point of the specialization.
	if !g.opts.Freestanding {
		hasJSON := false
		for i := range p.decl.Params {
			if p.dyn[i] && params[i] != nil && params[i].Kind == "json" {
				hasJSON = true
				break
			}
		}
		if hasJSON {
			for i := range p.decl.Params {
				if p.dyn[i] && params[i] != nil && params[i].Kind != "fn" && params[i].Kind != "json" {
					params[i] = tJSON
				}
			}
		}
	}
	var key []string
	for i := range p.decl.Params {
		pt := params[i]
		if pt != nil && pt.Kind == "any" && !g.opts.Freestanding {
			pt = tJSON
			anyMapped = true
		}
		params[i] = pt
		key = append(key, pt.String())
	}
	k := strings.Join(key, ", ")
	if s := p.specs[k]; s != nil {
		return s
	}
	s := &optCovPolySpec{cName: fmt.Sprintf("%s__p%d", p.cPrefix, len(p.specs)+1), sig: &VType{Kind: "fn", Params: params, Ret: p.base.Ret}}
	p.specs[k] = s
	if p.decl.RetType == nil {
		s.inferring = true
		s.sig.Ret = g.covPolyInferRet(p.decl, params)
		s.inferring = false
	}
	if s.sig.Ret != nil && s.sig.Ret.Kind == "any" && !g.opts.Freestanding {
		s.sig.Ret = tJSON
		anyMapped = true
	}
	if anyMapped {
		g.dataInit()
	}
	return s
}

// covPolyInferLambdaSig infers a concrete fn type for the lambda fx passed
// at call site args[i] of p, whose other parameter types are params. The
// lambda's parameter types come from the arguments p's body passes to its
// i-th parameter: another parameter of p (typed by this call site), a
// literal, or the result of calling the parameter itself (twice's f(f(x))).
func (g *optCodegen) covPolyInferLambdaSig(p *optCovPoly, idx int, fx *FnExpr, params []*VType) *VType {
	if idx >= len(p.decl.Params) {
		return nil
	}
	paramName := p.decl.Params[idx].Name
	var calls []*CallExpr
	optWalkExprs(p.decl.Body, func(e Expr) {
		ce, ok := e.(*CallExpr)
		if !ok || len(ce.Args) != len(fx.Params) {
			return
		}
		if ve, ok := ce.Fn.(*VarExpr); ok && ve.Name == paramName {
			calls = append(calls, ce)
		}
	})
	if len(calls) == 0 {
		return nil
	}
	concrete := func(t *VType) bool {
		return t != nil && t.Kind != "any" && t.Kind != "typevar" && covConcrete(t) && g.optGenConcrete(t)
	}
	scopeWithParams := func(mutate func()) {
		if len(g.scopes) == 0 {
			mutate()
			return
		}
		saved := g.scopes
		scope := map[string]*optVar{}
		for j, prm := range p.decl.Params {
			if j < len(params) && params[j] != nil {
				scope[prm.Name] = &optVar{cName: cIdent(prm.Name), typ: params[j]}
			}
		}
		g.scopes = append(append([]map[string]*optVar{}, saved...), scope)
		mutate()
		g.scopes = saved
	}
	argType := func(e Expr, retGuess *VType) *VType {
		if ve, ok := e.(*VarExpr); ok {
			for j, prm := range p.decl.Params {
				if prm.Name == ve.Name && j < len(params) {
					if t := g.genLower(params[j]); concrete(t) {
						return t
					}
					return nil
				}
			}
		}
		if ce, ok := e.(*CallExpr); ok {
			if ve, ok2 := ce.Fn.(*VarExpr); ok2 && ve.Name == paramName {
				if concrete(retGuess) {
					return retGuess
				}
				return nil
			}
		}
		var t *VType
		scopeWithParams(func() { t = g.genLower(g.typeOf(e)) })
		if concrete(t) {
			return t
		}
		return nil
	}
	infer := func(retGuess *VType) *VType {
		pts := make([]*VType, len(fx.Params))
		for k, prm := range fx.Params {
			if prm.Type != nil {
				pts[k] = g.genResolveType(prm.Type)
			} else {
				for _, ce := range calls {
					if t := argType(ce.Args[k], retGuess); t != nil {
						pts[k] = t
						break
					}
				}
			}
			if !concrete(pts[k]) {
				return nil
			}
		}
		var ret *VType
		if fx.RetType != nil {
			ret = g.genResolveType(fx.RetType)
		} else {
			scope := map[string]*optVar{}
			for k, prm := range fx.Params {
				scope[prm.Name] = &optVar{cName: cIdent(prm.Name), typ: pts[k]}
			}
			saved := g.scopes
			if len(saved) > 0 {
				g.scopes = append(append([]map[string]*optVar{}, saved...), scope)
			} else {
				g.scopes = []map[string]*optVar{scope}
			}
			ret = g.genInferRet(fx.Body)
			g.scopes = saved
		}
		if ret == nil {
			ret = tVoid
		}
		ret = g.genLower(ret)
		if ret.Kind != "void" && !concrete(ret) {
			return nil
		}
		return fnType(pts, ret)
	}
	ft := infer(nil)
	if ft == nil {
		return nil
	}
	// A second pass feeds the inferred result type into calls of the form
	// f(f(x)), whose outer argument is typed by the inner call's result.
	if ft2 := infer(ft.Ret); ft2 != nil && ft2.String() != ft.String() {
		ft = ft2
	}
	return ft
}

// covConcrete reports whether t is a usable, fully known value type.
func covConcrete(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "any", "", "none", "void", "typevar":
		return false
	case "list", "array", "option", "set", "fixedarray", "generator", "fiber", "chan":
		if t.Kind == "array" {
			return true
		}
		return t.Elem == nil || covConcrete(t.Elem)
	case "map":
		return covConcrete(t.Key) && covConcrete(t.Val)
	case "ref":
		return covConcrete(t.Elem)
	}
	return true
}

// covPolyInferRet infers a specialization's result type with its parameters
// (and, approximately, its locals) in scope.
func (g *optCodegen) covPolyInferRet(d *FnDecl, params []*VType) *VType {
	savedScopes, savedSubst := g.scopes, g.monoSubst
	g.scopes = []map[string]*optVar{savedScopes[0], {}}
	g.monoSubst = nil
	defer func() { g.scopes, g.monoSubst = savedScopes, savedSubst }()
	for i, prm := range d.Params {
		g.scopes[1][prm.Name] = &optVar{cName: cIdent(prm.Name), typ: params[i]}
	}
	if r := g.genInferRet(d.Body); r != nil && covConcrete(r) && g.optGenConcrete(r) {
		return r
	}
	var found *VType
	sawValue := false
	var walkS func([]Stmt)
	var walkE func(Expr)
	define := func(name string, t *VType) {
		if t != nil && covConcrete(t) {
			g.scopes[1][name] = &optVar{cName: cIdent(name), typ: t}
		}
	}
	walkE = func(e Expr) {
		switch ex := e.(type) {
		case *IfExpr:
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			for _, a := range ex.Arms {
				if be, ok := a.Body.(*BlockExpr); ok {
					walkS(be.Stmts)
				}
			}
		}
	}
	walkS = func(body []Stmt) {
		for _, st := range body {
			if found != nil {
				return
			}
			switch s := st.(type) {
			case *LetStmt:
				if s.Type != nil {
					define(s.Name, g.genResolveType(s.Type))
				} else if s.Value != nil {
					define(s.Name, g.typeOf(s.Value))
				}
			case *ForStmt:
				it := g.typeOf(s.Iter)
				if it != nil && it.Kind == "ref" {
					it = it.Elem
				}
				if it != nil {
					switch it.Kind {
					case "range", "int":
						define(s.Var, tInt)
					case "list", "fixedarray", "set", "generator", "chan":
						define(s.Var, it.Elem)
					case "array":
						define(s.Var, optElemType(it))
					case "string":
						define(s.Var, tString)
					case "map":
						define(s.Var, it.Key)
					}
				}
				walkS(s.Body)
			case *WhileStmt:
				walkS(s.Body)
			case *BlockStmt:
				walkS(s.Stmts)
			case *TryStmt:
				walkS(s.Body)
				walkS(s.CatchBody)
			case *ExprStmt:
				walkE(s.Expr)
			case *ReturnStmt:
				if s.Value == nil {
					continue
				}
				sawValue = true
				if t := g.genLower(g.typeOf(s.Value)); covConcrete(t) && g.optGenConcrete(t) {
					found = t
				}
			}
		}
	}
	walkS(d.Body)
	if found != nil {
		return found
	}
	if !sawValue {
		if r := g.genInferRet(d.Body); r != nil {
			return r
		}
		return tVoid
	}
	return g.genInferRet(d.Body)
}

// covPolyCall generates a call of a per-call-site specialized function.
func (g *optCodegen) covPolyCall(ex *CallExpr, span Span) (string, bool) {
	p := g.covPolyOf(ex)
	if p == nil {
		return "", false
	}
	s := g.covPolySpec(p, ex.Args)
	g.covPolyEnsure(p, s)
	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		args[i] = g.genExprAs(a, s.sig.Params[i], span)
		g.markMoved(a)
	}
	return fmt.Sprintf("%s(%s)", s.cName, strings.Join(args, ", ")), true
}

// covPolyMethodCall generates a call of a specialized struct method; self is
// the receiver argument as the method takes it.
func (g *optCodegen) covPolyMethodCall(typeName, method, self string, ex *CallExpr, span Span) (string, bool) {
	if g.cov == nil || g.cov.poly == nil {
		return "", false
	}
	p := g.cov.poly[typeName+"."+method]
	if p == nil || len(ex.Args) != len(p.decl.Params)-1 {
		return "", false
	}
	s := g.covPolySpec(p, ex.Args)
	g.covPolyEnsure(p, s)
	args := []string{self}
	for i, a := range ex.Args {
		args = append(args, g.genExprAs(a, s.sig.Params[i+1], span))
		g.markMoved(a)
	}
	return fmt.Sprintf("%s(%s)", s.cName, strings.Join(args, ", ")), true
}

// covPolyMethodOf returns the specialized method a call refers to, if any.
func (g *optCodegen) covPolyMethodOf(ex *CallExpr) *optCovPoly {
	if g.cov == nil || g.cov.poly == nil {
		return nil
	}
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return nil
	}
	ot := g.typeOf(fe.Obj)
	if ot != nil && ot.Kind == "ref" {
		ot = ot.Elem
	}
	if ot == nil || ot.Kind != "struct" {
		return nil
	}
	return g.cov.poly[ot.Name+"."+fe.Name]
}

func (g *optCodegen) covPolyEnsure(p *optCovPoly, s *optCovPolySpec) {
	if s.emitted {
		return
	}
	s.emitted = true
	d := p.decl
	retC := g.cType(s.sig.Ret, d.GetSpan())
	var ps []string
	for i, prm := range d.Params {
		ps = append(ps, g.cType(s.sig.Params[i], prm.Pos)+" "+cIdent(prm.Name))
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", retC, s.cName, strings.Join(ps, ", "))
	savedSubst := g.monoSubst
	savedReq, savedEns, savedFnN := g.curRequires, g.curEnsures, g.curFnName
	savedScopes, savedDrops := g.scopes, g.dropScopes
	g.monoSubst = nil
	g.curRequires, g.curEnsures, g.curFnName = d.Requires, d.Ensures, p.name
	topScope := savedScopes[0]
	if p.argOff == 0 {
		// Register the clone under the function's own name in the clone
		// body scope, so self tail calls resolve to this C function and
		// emitFnDef's TCO setup (which compares var cName to the emitted
		// function name) can fire.
		if v, ok := topScope[p.name]; ok && v != nil {
			cp := *v
			cp.cName = s.cName
			sc := make(map[string]*optVar, len(topScope)+1)
			for k, val := range topScope {
				sc[k] = val
			}
			sc[p.name] = &cp
			topScope = sc
		}
	}
	g.scopes = []map[string]*optVar{topScope}
	g.dropScopes = [][]string{nil}
	g.emitFnDef(s.cName, d.Params, s.sig, d.Body, d.GetSpan(), false)
	g.scopes, g.dropScopes = savedScopes, savedDrops
	g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedFnN
	g.monoSubst = savedSubst
}

// covPolyTypeOf is the result type of a call of a specialized function or
// method.
func (g *optCodegen) covPolyTypeOf(ex *CallExpr) *VType {
	p := g.covPolyOf(ex)
	if p == nil {
		p = g.covPolyMethodOf(ex)
	}
	if p == nil {
		return nil
	}
	if p.argOff == 1 && len(ex.Args) != len(p.decl.Params)-1 {
		return nil
	}
	s := g.covPolySpec(p, ex.Args)
	if s.inferring {
		return nil // a recursive call met while inferring the result type
	}
	return s.sig.Ret
}
