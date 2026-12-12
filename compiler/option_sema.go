// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Option semantics shared by the checker and the four backends (see
// "Options" in VANTA_SPEC.md).
//
// A value of type T? is either `none` or a value of type T: there is no
// wrapper. some(v) is v, options do not nest (T?? is T?), a present option
// prints, compares and serializes exactly like the value it holds, and a
// `some(p)` pattern matches every value except none.
//
// This file holds the checker's part:
//   - flow narrowing: after `if x == none { return }`, inside
//     `if x != none { ... }` (and the right operand of `x != none && ...`),
//     a local x of type T? has type T. Uses of a narrowed variable are
//     recorded (Checker.NarrowUses) so the typed backends (--native, --opt)
//     unwrap their option representation there.
//   - option method calls (`o.map(f)` on list<int>?, `o.unwrap()` on a
//     result?) and `?` on an option are marked on the AST so the untyped
//     backends (interpreter, VM) dispatch them as option operations even when
//     the held value is a list or a result.
//   - dynamic boundaries: an expression of static type `any` (json values,
//     `any` parameters) flowing into an annotated let, a typed parameter or a
//     typed return is marked with the type it must have, and every backend
//     checks (and converts int -> float) at run time with the same error,
//     "expected int value, got string".

// ---------- flow narrowing ----------

// optFacts lists the variables known to be present (not none).
type optFacts []*sym

// condFacts returns the option variables a condition proves present when it
// is true and when it is false.
func (c *Checker) condFacts(e Expr, s *scope) (whenTrue, whenFalse optFacts) {
	switch ex := e.(type) {
	case *BinaryExpr:
		switch ex.Op {
		case "==", "!=":
			var v *VarExpr
			if _, isNil := ex.Right.(*NilLit); isNil {
				v, _ = ex.Left.(*VarExpr)
			} else if _, isNil := ex.Left.(*NilLit); isNil {
				v, _ = ex.Right.(*VarExpr)
			}
			if v == nil {
				return nil, nil
			}
			sy := c.optSym(v.Name, s)
			if sy == nil {
				return nil, nil
			}
			if ex.Op == "!=" {
				return optFacts{sy}, nil
			}
			return nil, optFacts{sy}
		case "&&":
			lt, _ := c.condFacts(ex.Left, s)
			rt, _ := c.condFacts(ex.Right, s)
			return append(append(optFacts{}, lt...), rt...), nil
		case "||":
			_, lf := c.condFacts(ex.Left, s)
			_, rf := c.condFacts(ex.Right, s)
			return nil, append(append(optFacts{}, lf...), rf...)
		}
	case *UnaryExpr:
		if ex.Op == "!" {
			t, f := c.condFacts(ex.Expr, s)
			return f, t
		}
	case *CallExpr:
		// x.is_some() / x.is_none()
		if fe, ok := ex.Fn.(*FieldExpr); ok && len(ex.Args) == 0 && !fe.Optional {
			if v, ok := fe.Obj.(*VarExpr); ok {
				if sy := c.optSym(v.Name, s); sy != nil {
					switch fe.Name {
					case "is_some":
						return optFacts{sy}, nil
					case "is_none":
						return nil, optFacts{sy}
					}
				}
			}
		}
	}
	return nil, nil
}

// optSym resolves name to a local variable of option type (narrowing applies
// to variables only, never to fields or calls).
func (c *Checker) optSym(name string, s *scope) *sym {
	sy, ok := s.lookup(name)
	if !ok || sy == nil || sy.Builtin || sy.isConst || sy.Typ == nil || sy.Typ.Kind != "option" || sy.Typ.Elem == nil {
		return nil
	}
	if c.narrowed != nil && c.narrowed[sy] != nil {
		return nil // already narrowed
	}
	return sy
}

// narrowIn applies facts for the region regions (statement lists / expressions
// evaluated while the facts hold) and returns a function restoring the
// previous state. A variable is narrowed only when nothing in the region can
// make it none again: it is not assigned or mutably borrowed there, and (for a
// mutable variable) no function or closure anywhere assigns a variable of that
// name from outside its own body.
func (c *Checker) narrowIn(facts optFacts, stmts []Stmt, exprs ...Expr) func() {
	if len(facts) == 0 {
		return func() {}
	}
	var applied []*sym
	for _, sy := range facts {
		if c.narrowed != nil && c.narrowed[sy] != nil {
			continue
		}
		if sy.mutable || sy.isParam {
			if c.capAssigned[sy.Name] || regionAssigns(sy.Name, stmts, exprs) {
				continue
			}
		}
		if c.narrowed == nil {
			c.narrowed = map[*sym]*VType{}
		}
		c.narrowed[sy] = sy.Typ.Elem
		applied = append(applied, sy)
	}
	return func() {
		for _, sy := range applied {
			delete(c.narrowed, sy)
		}
	}
}

// narrowedType is the narrowed type of a variable use (nil if not narrowed);
// it records the use for the typed backends.
func (c *Checker) narrowedType(ex *VarExpr, sy *sym) *VType {
	if c.narrowed == nil {
		return nil
	}
	nt := c.narrowed[sy]
	if nt == nil {
		return nil
	}
	if c.keepOption == ex {
		c.keepOption = nil
		return nil
	}
	if c.NarrowUses == nil {
		c.NarrowUses = map[Expr]*VType{}
	}
	c.NarrowUses[ex] = sy.Typ
	return nt
}

// keepOptionRecv: an option method (unwrap, is_some, map, ...) called on a
// narrowed variable keeps its option meaning, so code written before
// narrowing existed (`if x.is_some() && x.unwrap() > 0`) is unchanged.
func (c *Checker) keepOptionRecv(fe *FieldExpr) {
	if fe.Optional || !OptionMethods[fe.Name] {
		return
	}
	if v, ok := fe.Obj.(*VarExpr); ok {
		c.keepOption = v
	}
}

// dropNarrowing forgets a narrowing when the variable is assigned.
func (c *Checker) dropNarrowing(sy *sym) {
	if c.narrowed != nil {
		delete(c.narrowed, sy)
	}
	if sy != nil && sy.FnDepth < c.FnDepth {
		if c.capAssigned == nil {
			c.capAssigned = map[string]bool{}
		}
		c.capAssigned[sy.Name] = true
	}
}

// regionAssigns reports whether the statements / expressions assign name or
// take `&mut name` (including inside nested closures).
func regionAssigns(name string, stmts []Stmt, exprs []Expr) bool {
	found := false
	visit := func(e Expr) {
		if found {
			return
		}
		switch ex := e.(type) {
		case *AssignExpr:
			if v, ok := ex.Target.(*VarExpr); ok && v.Name == name {
				found = true
			}
		case *UnaryExpr:
			if ex.Op == "&mut" {
				if v, ok := ex.Expr.(*VarExpr); ok && v.Name == name {
					found = true
				}
			}
		}
	}
	walkDeep(stmts, visit)
	for _, e := range exprs {
		walkDeep([]Stmt{&ExprStmt{Expr: e}}, visit)
	}
	return found
}

// collectCapturedAssigns records the names that some function or closure
// assigns without declaring them itself (an outer or global variable): such a
// variable can become none during any call, so it is never narrowed.
func (c *Checker) collectCapturedAssigns(stmts []Stmt) {
	var inFn func(params []Param, body []Stmt)
	inFn = func(params []Param, body []Stmt) {
		local := map[string]bool{}
		for _, p := range params {
			local[p.Name] = true
		}
		WalkFnBody(body, func(st Stmt) {
			switch d := st.(type) {
			case *LetStmt:
				local[d.Name] = true
			case *LetTupleStmt:
				for _, n := range d.Names {
					local[n] = true
				}
			case *ForStmt:
				local[d.Var] = true
			case *FnDecl:
				inFn(d.Params, d.Body)
			case *ImplDecl:
				for _, m := range d.Methods {
					inFn(m.Params, m.Body)
				}
			}
		}, func(e Expr) {
			switch ex := e.(type) {
			case *AssignExpr:
				if v, ok := ex.Target.(*VarExpr); ok && !local[v.Name] {
					if c.capAssigned == nil {
						c.capAssigned = map[string]bool{}
					}
					c.capAssigned[v.Name] = true
				}
			case *FnExpr:
				inFn(ex.Params, ex.Body)
			case *SpawnExpr:
				inFn(nil, ex.Body)
			}
		})
	}
	WalkFnBody(stmts, func(st Stmt) {
		switch d := st.(type) {
		case *FnDecl:
			inFn(d.Params, d.Body)
		case *ImplDecl:
			for _, m := range d.Methods {
				inFn(m.Params, m.Body)
			}
		}
	}, func(e Expr) {
		switch ex := e.(type) {
		case *FnExpr:
			inFn(ex.Params, ex.Body)
		case *SpawnExpr:
			inFn(nil, ex.Body)
		}
	})
}

// guardFacts returns the facts that hold after an `if` statement whose one
// branch always leaves the enclosing block (`if x == none { return }`).
func (c *Checker) guardFacts(st Stmt, s *scope) optFacts {
	es, ok := st.(*ExprStmt)
	if !ok {
		return nil
	}
	ie, ok := es.Expr.(*IfExpr)
	if !ok {
		return nil
	}
	thenDiv := stmtsDiverge(ie.Then)
	elseDiv := ie.Else != nil && stmtsDiverge(ie.Else)
	if thenDiv == elseDiv {
		return nil
	}
	t, f := c.condFacts(ie.Cond, s)
	if thenDiv {
		return f
	}
	return t
}

// ---------- option operations on the untyped backends ----------

// noteOptionOp marks method calls on an option receiver and `?` on an option
// operand so the interpreter and the VM treat them as option operations.
func (c *Checker) noteOptionMethod(fe *FieldExpr, recv *VType) {
	if recv != nil && recv.Kind == "option" && OptionMethods[fe.Name] {
		fe.OptRecv = true
	}
}

// ---------- dynamic boundaries ----------

// noteDynBoundary marks e (of static type from) when it flows into a place of
// static type to and its value is only known at run time.
func (c *Checker) noteDynBoundary(e Expr, from, to *VType) {
	if e == nil || from == nil || to == nil {
		return
	}
	if c.sbDepth > 0 {
		// Inside an alias-analysis sandbox (runSandbox): dynWant lives on
		// the shared AST, so annotating here would leak a speculative
		// check's view (e.g. an untyped `self`) into the real program.
		return
	}
	if from.Kind == "int" && to.Kind == "float" {
		// Numeric widening: an int value landing in a float-typed place
		// must become a float64 there, or later int/int arithmetic
		// (e.g. `v / 2` inside the callee) computes in integers on the
		// interpreter and VM while --opt/--native convert.
		SetDynWant(e, to)
		return
	}
	if from.Kind != "any" {
		return
	}
	if !dynCheckable(to) {
		return
	}
	SetDynWant(e, to)
}

// dynCheckable: the run-time check covers these targets (the same set --opt
// decodes from a json value).
func dynCheckable(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "int", "float", "bool", "string":
		return true
	case "option":
		return dynCheckable(t.Elem)
	case "list":
		return dynCheckable(t.Elem)
	case "map":
		return t.Key != nil && t.Key.Kind == "string" && dynCheckable(t.Val)
	}
	return false
}
