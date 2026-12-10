package main

import "fmt"

// Type tests resolved at compile time.
//
// In a function specialized per call site (opt_cover_poly.go) a parameter's
// static type is exact, so `type(v) == "list"` is a constant. Branches whose
// condition is a known constant are not generated at all: the code for the
// other types (indexing an int, .keys() on a string) never has to compile.
// A dynamic json value can only be one of the json kinds, which also settles
// tests against any other type name.

var covJSONKinds = []string{"none", "bool", "int", "float", "string", "list", "map"}

// covTypeSet returns the type names e (a `type(x)` call, or a local bound to
// one) can evaluate to, or nil when unknown.
func (g *optCodegen) covTypeSet(e Expr) []string {
	switch ex := e.(type) {
	case *CallExpr:
		ve, ok := ex.Fn.(*VarExpr)
		if !ok || (ve.Name != "type" && ve.Name != "typeof") || len(ex.Args) != 1 || !g.covBuiltinFree(ve.Name) {
			return nil
		}
		t := g.typeOf(ex.Args[0])
		if t == nil {
			return nil
		}
		switch t.Kind {
		case "json":
			return covJSONKinds
		case "option":
			return []string{"option", "none"}
		case "any", "typevar", "":
			return nil
		}
		if !optPure(ex.Args[0]) {
			return nil // the argument must still be evaluated
		}
		return []string{g.covTypeNameStatic(t)}
	case *VarExpr:
		if g.cov == nil || g.cov.typeVars == nil {
			return nil
		}
		if v := g.lookupVar(ex.Name); v != nil {
			return g.cov.typeVars[v]
		}
	}
	return nil
}

// covStaticBool evaluates a condition at compile time when it only depends
// on statically known type names.
func (g *optCodegen) covStaticBool(e Expr) (val, known bool) {
	switch ex := e.(type) {
	case *BoolLit:
		return ex.Val, true
	case *UnaryExpr:
		if ex.Op == "!" {
			if v, ok := g.covStaticBool(ex.Expr); ok {
				return !v, true
			}
		}
	case *BinaryExpr:
		switch ex.Op {
		case "&&":
			l, lok := g.covStaticBool(ex.Left)
			if lok && !l {
				return false, true
			}
			r, rok := g.covStaticBool(ex.Right)
			if lok && rok {
				return l && r, true
			}
			if rok && !r && optPure(ex.Left) {
				return false, true
			}
		case "||":
			l, lok := g.covStaticBool(ex.Left)
			if lok && l {
				return true, true
			}
			r, rok := g.covStaticBool(ex.Right)
			if lok && rok {
				return l || r, true
			}
			if rok && r && optPure(ex.Left) {
				return true, true
			}
		case "==", "!=":
			var set []string
			var lit *StringLit
			if s, ok := ex.Right.(*StringLit); ok {
				lit, set = s, g.covTypeSet(ex.Left)
			} else if s, ok := ex.Left.(*StringLit); ok {
				lit, set = s, g.covTypeSet(ex.Right)
			} else if a, b := g.covTypeSet(ex.Left), g.covTypeSet(ex.Right); len(a) == 1 && len(b) == 1 {
				return (a[0] == b[0]) == (ex.Op == "=="), true
			}
			if lit == nil || set == nil {
				return false, false
			}
			in := false
			for _, n := range set {
				if n == lit.Val {
					in = true
				}
			}
			switch {
			case !in:
				return ex.Op == "!=", true
			case len(set) == 1:
				return ex.Op == "==", true
			}
		}
	}
	return false, false
}

// covStaticIf generates only the live branch of an if statement whose
// condition is a compile-time constant.
func (g *optCodegen) covStaticIf(ie *IfExpr) bool {
	v, ok := g.covStaticBool(ie.Cond)
	if !ok {
		return false
	}
	body := ie.Then
	if !v {
		body = ie.Else
	}
	g.emit("    {")
	g.pushScope()
	for _, s := range body {
		g.genStmt(s)
	}
	g.popScope()
	g.emit("    }")
	return true
}

// covStaticIfValue is covStaticIf for an if used as a value.
func (g *optCodegen) covStaticIfValue(ie *IfExpr, tmp string, rt *VType) bool {
	v, ok := g.covStaticBool(ie.Cond)
	if !ok {
		return false
	}
	body := ie.Then
	if !v {
		body = ie.Else
	}
	g.emit("    {")
	g.pushScope()
	g.genStmtsAssign(body, tmp, rt)
	g.popScope()
	g.emit("    }")
	return true
}

// covTypeLet declares `let t = type(x)` for a statically known x, recording
// the possible names so later tests of t are constants too.
func (g *optCodegen) covTypeLet(d *LetStmt, span Span) bool {
	if d.Mutable || d.Value == nil || (d.Type != nil && d.Type.Name != "string") || g.boxLocals[d.Name] {
		return false
	}
	set := g.covTypeSet(d.Value)
	if set == nil {
		return false
	}
	if _, isCall := d.Value.(*CallExpr); !isCall {
		return false
	}
	code := g.genExpr(d.Value)
	cn := cIdent(d.Name)
	if _, exists := g.scopes[len(g.scopes)-1][d.Name]; exists {
		cn = g.temp() + "_" + d.Name
	}
	g.emit(fmt.Sprintf("    VStr %s = %s;", cn, code))
	v := &optVar{cName: cn, typ: tString}
	g.defineVar(d.Name, v)
	cov := g.covInit()
	if cov.typeVars == nil {
		cov.typeVars = map[*optVar][]string{}
	}
	cov.typeVars[v] = set
	return true
}
