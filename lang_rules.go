// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"sort"
	"strings"
)

// Language rules added after writing the official packages (see
// docs/packages-friction.md): checks that turn silent misbehaviour into
// compile errors. Each helper is called from one place in checker.go.

// checkAssertCond: the condition of `assert(cond)` / `assert(cond, msg)` must
// be a bool. A non-bool (an option, a string, a number) used to be accepted
// and tested for truthiness, so `assert(m[k] ?? "" == "x")` could pass
// whatever the value was. `any` is still accepted (its type is only known at
// run time).
func (c *Checker) checkAssertCond(argTypes []*VType, ex *CallExpr) {
	if len(argTypes) == 0 || len(ex.Args) == 0 {
		return
	}
	t := argTypes[0]
	if t == nil || t.Kind == "any" || t.Kind == "bool" || t.Kind == "typevar" {
		return
	}
	c.errAt(ex.Args[0].GetSpan(), "assert condition must be a bool, got %s (compare explicitly, e.g. `assert(x == y)` or `assert(v != none)`)", t)
}

// stdlibModule is the checker type of an imported stdlib module. Its member
// list is exact (TestStdlibModuleMembersMatchRuntime keeps it in step with the
// runtime), so an unknown member is a compile error.
func (c *Checker) stdlibModule(path string) *VType {
	mt := stdlibModuleType(path)
	if c.stdMods == nil {
		c.stdMods = map[*VType]bool{}
	}
	c.stdMods[mt] = true
	return mt
}

// unknownModuleMember reports `mod.name` where a stdlib module has no member
// `name`. File modules keep their permissive behaviour (their export list
// does not cover every kind of top-level declaration).
func (c *Checker) unknownModuleMember(mt *VType, name string, span Span) {
	if !c.stdMods[mt] {
		return
	}
	names := make([]string, 0, len(mt.Members))
	for n := range mt.Members {
		names = append(names, n)
	}
	sort.Strings(names)
	if hint := didYouMean(name, names); hint != "" {
		c.errAt(span, "module %s has no member '%s' (did you mean '%s'?)", mt.Name, name, hint)
		return
	}
	c.errAt(span, "module %s has no member '%s' (it has: %s)", mt.Name, name, strings.Join(names, ", "))
}

// checkModuleShadowing rejects a declaration in the same statement list as an
// import that reuses the import's name (`import "json"` then `fn json(...)`).
// At run time the later binding replaced the module on every backend, so
// `json.stringify` inside the file failed with "fn has no method".
func (c *Checker) checkModuleShadowing(stmts []Stmt) {
	imports := map[string]*ImportStmt{}
	for _, st := range stmts {
		if d, ok := st.(*ImportStmt); ok {
			if c.shadowDone[d] {
				return // this statement list was already checked
			}
			if c.shadowDone == nil {
				c.shadowDone = map[*ImportStmt]bool{}
			}
			c.shadowDone[d] = true
			if _, dup := imports[importAlias(d)]; !dup {
				imports[importAlias(d)] = d
			}
		}
	}
	if len(imports) == 0 {
		return
	}
	report := func(name, what string, span Span) {
		imp, ok := imports[name]
		if !ok {
			return
		}
		c.errAt(span, "%s '%s' has the same name as the module imported at line %d (`import \"%s\"`), which it would hide; rename it, or import the module under another name (`import \"%s\" as %s_mod`)", what, name, imp.Pos.Line, imp.Path, imp.Path, name)
	}
	for _, st := range stmts {
		switch d := st.(type) {
		case *FnDecl:
			report(d.Name, "function", d.GetSpan())
		case *StructDecl:
			report(d.Name, "struct", d.GetSpan())
		case *EnumDecl:
			report(d.Name, "enum", d.GetSpan())
		case *InterfaceDecl:
			report(d.Name, "interface", d.GetSpan())
		case *LetStmt:
			what := "variable"
			if d.Const {
				what = "constant"
			}
			report(d.Name, what, d.GetSpan())
		case *LetTupleStmt:
			for _, n := range d.Names {
				report(n, "variable", d.GetSpan())
			}
		case *ImportStmt:
			if first := imports[importAlias(d)]; first != d {
				report(importAlias(d), "import", d.GetSpan())
			}
		}
	}
}

// checkPatternNames rejects a bare capitalised identifier used as a pattern.
// Such a pattern is a catch-all variable binding, so `None => ...` (instead
// of `none`) or `Red => ...` (instead of `Color.Red`) silently matched every
// value. A binding name must start with a lowercase letter or `_`; enum
// variants are always written qualified (`Color.Red`), and the option/result
// patterns are `none`, `Some(x)`, `Ok(x)` and `Err(e)`. No program in
// examples/, packages/ or the tests used a capitalised binding, so the rule
// applies to every capitalised name, with a did-you-mean where one is known.
// Struct-pattern field shorthand (`P { Name }`) keeps the field's own name.
func (c *Checker) checkPatternNames(p Pattern) {
	switch q := p.(type) {
	case *PatVar:
		c.checkPatVarName(q)
	case *PatSome:
		c.checkPatternNames(q.Inner)
	case *PatOk:
		c.checkPatternNames(q.Inner)
	case *PatErr:
		c.checkPatternNames(q.Inner)
	case *PatList:
		for _, e := range q.Elems {
			c.checkPatternNames(e)
		}
	case *PatTuple:
		for _, e := range q.Elems {
			c.checkPatternNames(e)
		}
	case *PatEnum:
		for _, e := range q.Args {
			c.checkPatternNames(e)
		}
	case *PatStruct:
		for _, f := range q.Fields {
			if v, ok := f.Pat.(*PatVar); ok && v.Name == f.Name {
				continue // field shorthand
			}
			c.checkPatternNames(f.Pat)
		}
	}
}

func (c *Checker) checkPatVarName(v *PatVar) {
	if v.Name == "" || v.Name[0] < 'A' || v.Name[0] > 'Z' {
		return
	}
	if c.patNameDone[v] {
		return
	}
	if c.patNameDone == nil {
		c.patNameDone = map[*PatVar]bool{}
	}
	c.patNameDone[v] = true
	name := v.Name
	const why = "a bare capitalised name in a pattern would bind any value"
	switch {
	case strings.EqualFold(name, "none") || name == "Nil" || name == "Null":
		c.errAt(v.GetSpan(), "unknown pattern '%s': did you mean `none`? (%s)", name, why)
		return
	case name == "Some" || name == "Ok" || name == "Err":
		c.errAt(v.GetSpan(), "pattern '%s' needs its payload: did you mean `%s(_)`? (%s)", name, name, why)
		return
	}
	var cands []string
	var enumNames []string
	for en := range c.enums {
		enumNames = append(enumNames, en)
	}
	sort.Strings(enumNames)
	for _, en := range enumNames {
		for _, vn := range c.enums[en].variantOrder {
			if strings.EqualFold(vn, name) {
				cands = append(cands, "`"+en+"."+vn+"`")
			}
		}
	}
	if len(cands) > 0 {
		c.errAt(v.GetSpan(), "unknown pattern '%s': did you mean %s? (enum variants are written qualified; %s)", name, strings.Join(cands, " or "), why)
		return
	}
	c.errAt(v.GetSpan(), "unknown pattern '%s': a binding must start with a lowercase letter or `_`, and an enum variant is written qualified (`Enum.%s`) (%s)", name, name, why)
}

// voidBody is the body the interpreter and VM run for a function declared
// `-> void`: a trailing expression statement is only a statement there, so
// its value is discarded and the call returns none (as it does on the native
// and --opt backends, where a void function has no result).
func voidBody(body []Stmt, ret *TypeExpr) []Stmt {
	if ret == nil || ret.Kind != TypNamed || ret.Name != "void" || len(body) == 0 {
		return body
	}
	last, ok := body[len(body)-1].(*ExprStmt)
	if !ok {
		return body
	}
	rs := &ReturnStmt{}
	rs.Pos = last.GetSpan()
	out := make([]Stmt, 0, len(body)+1)
	out = append(out, body...)
	return append(out, rs)
}

// iterElemExtra is the element type of `for x in v` for the iterables the
// checker's main switch does not list: typed arrays (`array<f64>` yields
// float, `array<i64>`/`array<u8>` yield int), fixed arrays `[T; N]`, and a
// reference to any iterable (`&list<T>`, `&mut array<f64>`), which every
// backend auto-dereferences.
func iterElemExtra(t *VType) (*VType, bool) {
	if t == nil {
		return nil, false
	}
	switch t.Kind {
	case "array":
		if t.Name == "f64" {
			return tFloat, true
		}
		return tInt, true
	case "fixedarray":
		if t.Elem != nil {
			return t.Elem, true
		}
		return tAny, true
	case "ref":
		inner := t.Elem
		if inner == nil {
			return nil, false
		}
		switch inner.Kind {
		case "list", "generator", "chan":
			return inner.Elem, true
		case "map":
			return inner.Key, true
		case "string":
			return tString, true
		case "any", "typevar":
			return tAny, true
		}
		return iterElemExtra(inner)
	}
	return nil, false
}

// derefBuiltinArgs reads through references passed to a built-in function on
// the interpreter and VM, so `len(out)` with `out: &mut list<int>` sees the
// list (as on the native and --opt backends). `type` reports "ref", `dbg`
// returns its argument unchanged and `copy` keeps its argument type, so they
// keep the reference; internal
// helpers (`__...`) manage references themselves.
func derefBuiltinArgs(name string, args []Value) []Value {
	switch name {
	case "type", "dbg", "copy":
		return args
	}
	if strings.HasPrefix(name, "__") {
		return args
	}
	var out []Value
	for i, a := range args {
		if _, isRef := a.(*VRef); isRef {
			if out == nil {
				out = make([]Value, len(args))
				copy(out, args)
			}
			out[i] = unwrapRef(a)
		}
	}
	if out == nil {
		return args
	}
	return out
}

// hoistTopLevelFns returns the statements of a file (main program or module)
// with its top-level `fn` declarations moved to the front, in their original
// order, so a call above a declaration finds the function on the interpreter
// and VM, as it does on the native and --opt backends (which compile
// functions separately from the top-level code). Only functions move:
// `let`, `const`, structs, imports and every other statement keep their
// order. A hoisted function that reads a top-level `let` before it is
// initialised is rejected by the checker (checkTopLevelInitOrder).
func hoistTopLevelFns(prog []Stmt) []Stmt {
	n := 0
	for _, st := range prog {
		if _, ok := st.(*FnDecl); ok {
			n++
		}
	}
	if n == 0 {
		return prog
	}
	out := make([]Stmt, 0, len(prog))
	for _, st := range prog {
		if _, ok := st.(*FnDecl); ok {
			out = append(out, st)
		}
	}
	for _, st := range prog {
		if _, ok := st.(*FnDecl); !ok {
			out = append(out, st)
		}
	}
	return out
}

// hoistForCompile is hoistTopLevelFns for the bytecode compiler. A hoisted
// function body may size a fixed array with a top-level `const` declared
// further down, so those constants are recorded first (the compiler records
// the same literal values when it reaches the declarations).
func (c *Compiler) hoistForCompile(prog []Stmt) []Stmt {
	for _, st := range prog {
		d, ok := st.(*LetStmt)
		if !ok || !d.Const {
			continue
		}
		if il, ok := d.Value.(*IntLit); ok {
			c.constInts[d.Name] = int(il.Val)
		}
		if ue, ok := d.Value.(*UnaryExpr); ok && ue.Op == "-" {
			if il, ok2 := ue.Expr.(*IntLit); ok2 {
				c.constInts[d.Name] = -int(il.Val)
			}
		}
	}
	return hoistTopLevelFns(prog)
}

// checkTopLevelInitOrder: top-level functions are hoisted on every backend
// (a call may come before the declaration), but top-level `let`s are still
// initialised in order. A call made by top-level code to a function that
// reads (directly or through the functions it calls) a top-level `let`
// declared at or below the call would see an uninitialised variable: the
// interpreter reported "undefined variable", the VM computed with `none` and
// the native backend with a zero value. That is a compile error now.
// Function values that are stored and called later, closures and spawn
// bodies are not followed (no false positives).
func (c *Checker) checkTopLevelInitOrder(prog []Stmt) {
	type letDecl struct {
		idx  int
		line int
	}
	lets := map[string]letDecl{}
	fns := map[string]*FnDecl{}
	for i, st := range prog {
		switch d := st.(type) {
		case *LetStmt:
			if _, dup := lets[d.Name]; !dup {
				lets[d.Name] = letDecl{i, d.Pos.Line}
			}
		case *LetTupleStmt:
			for _, n := range d.Names {
				if _, dup := lets[n]; !dup {
					lets[n] = letDecl{i, d.Pos.Line}
				}
			}
		case *FnDecl:
			fns[d.Name] = d
		}
	}
	if len(lets) == 0 || len(fns) == 0 {
		return
	}
	// direct effects of each function body
	reads := map[string]map[string]bool{}
	calls := map[string]map[string]bool{}
	for name, fd := range fns {
		bound := boundNames(fd.Body)
		for _, p := range fd.Params {
			bound[p.Name] = true
		}
		r, cl := map[string]bool{}, map[string]bool{}
		walkFnBody(fd.Body, func(Stmt) {}, func(e Expr) {
			switch x := e.(type) {
			case *VarExpr:
				if _, isLet := lets[x.Name]; isLet && !bound[x.Name] {
					r[x.Name] = true
				}
			case *CallExpr:
				if ve, ok := x.Fn.(*VarExpr); ok && fns[ve.Name] != nil && !bound[ve.Name] {
					cl[ve.Name] = true
				}
			}
		})
		reads[name], calls[name] = r, cl
	}
	// transitive closure over calls
	for changed := true; changed; {
		changed = false
		for f, cl := range calls {
			for g := range cl {
				for l := range reads[g] {
					if !reads[f][l] {
						reads[f][l] = true
						changed = true
					}
				}
			}
		}
	}
	for i, st := range prog {
		switch st.(type) {
		case *FnDecl, *StructDecl, *EnumDecl, *InterfaceDecl, *ImplDecl, *ImportStmt:
			continue
		}
		bound := boundNames([]Stmt{st})
		walkFnBody([]Stmt{st}, func(Stmt) {}, func(e Expr) {
			call, ok := e.(*CallExpr)
			if !ok {
				return
			}
			ve, ok := call.Fn.(*VarExpr)
			if !ok || fns[ve.Name] == nil || bound[ve.Name] {
				return
			}
			var late []string
			for l := range reads[ve.Name] {
				if ld := lets[l]; ld.idx >= i {
					late = append(late, l)
				}
			}
			if len(late) == 0 {
				return
			}
			sort.Strings(late)
			l := late[0]
			via := ""
			if !fnReadsDirect(reads, calls, ve.Name, l) {
				via = " (through the functions it calls)"
			}
			c.errAt(ve.GetSpan(), "call to '%s' reads top-level variable '%s'%s before it is initialised: '%s' is declared at line %d, after this call; move the call below that line or the declaration above it", ve.Name, l, via, l, lets[l].line)
		})
	}
}

// fnReadsDirect reports whether f's own body reads l (calls is only used to
// tell direct reads from inherited ones; reads is already transitive).
func fnReadsDirect(reads, calls map[string]map[string]bool, f, l string) bool {
	for g := range calls[f] {
		if reads[g][l] {
			return false
		}
	}
	return reads[f][l]
}

// boundNames collects every name bound inside stmts (lets, loop variables,
// pattern bindings, catch variables, closure parameters), so that a use of
// one of them is never mistaken for the top-level variable it shadows.
func boundNames(stmts []Stmt) map[string]bool {
	bound := map[string]bool{}
	var pat func(p Pattern)
	pat = func(p Pattern) {
		switch q := p.(type) {
		case *PatVar:
			bound[q.Name] = true
		case *PatSome:
			pat(q.Inner)
		case *PatOk:
			pat(q.Inner)
		case *PatErr:
			pat(q.Inner)
		case *PatList:
			for _, e := range q.Elems {
				pat(e)
			}
		case *PatTuple:
			for _, e := range q.Elems {
				pat(e)
			}
		case *PatEnum:
			for _, e := range q.Args {
				pat(e)
			}
		case *PatStruct:
			for _, f := range q.Fields {
				pat(f.Pat)
			}
		}
	}
	walkDeep(stmts, func(e Expr) {
		switch x := e.(type) {
		case *MatchExpr:
			for _, a := range x.Arms {
				for _, p := range a.Patterns {
					pat(p)
				}
			}
		case *FnExpr:
			for _, p := range x.Params {
				bound[p.Name] = true
			}
		}
	})
	walkFnBody(stmts, func(st Stmt) {
		switch d := st.(type) {
		case *LetStmt:
			bound[d.Name] = true
		case *LetTupleStmt:
			for _, n := range d.Names {
				bound[n] = true
			}
		case *ForStmt:
			for _, n := range strings.FieldsFunc(d.Var, func(r rune) bool { return !isIdentByte(byte(r)) }) {
				bound[n] = true
			}
		case *TryStmt:
			if d.CatchVar != "" {
				bound[d.CatchVar] = true
			}
		}
	}, func(Expr) {})
	return bound
}

// typedSelfParams gives an unannotated `self` parameter of a struct method
// the impl's type (`P`, or `Box<T>` inside `impl Box<T>`), so field types,
// typos and method signatures are checked inside methods. It returns a copy:
// the declaration itself keeps its unannotated `self`, so the code
// generators see the program unchanged. (Enum impls already annotate self.)
func (c *Checker) typedSelfParams(d *ImplDecl, m *FnDecl) []Param {
	if len(m.Params) == 0 || m.Params[0].Name != "self" || m.Params[0].Type != nil {
		return m.Params
	}
	info := c.structs[d.TypeName]
	if info == nil || c.enums[d.TypeName] != nil {
		return m.Params
	}
	te := &TypeExpr{Kind: TypNamed, Name: d.TypeName, Pos: m.Params[0].Pos}
	for _, g := range c.implGenerics(d) {
		te.Args = append(te.Args, &TypeExpr{Kind: TypNamed, Name: g, Pos: m.Params[0].Pos})
	}
	params := append([]Param(nil), m.Params...)
	params[0].Type = te
	return params
}

// importedTypes are the struct and enum names a module exports, for
// qualified type names (`fn f(p: geo.Point)`).
type importedTypes struct {
	path  string
	types map[string]bool
}

func (c *Checker) noteModuleTypes(alias, path string, exports map[string]*VType) {
	if c.modTypes == nil {
		c.modTypes = map[string]*importedTypes{}
	}
	it := &importedTypes{path: path, types: map[string]bool{}}
	for name, t := range exports {
		if t != nil && (t.Kind == "structtype" || t.Kind == "enumtype") {
			it.types[name] = true
		}
	}
	c.modTypes[alias] = it
}

// checkQualifiedType validates `mod.Type` in a type annotation: `mod` must be
// an imported module that declares the struct or enum `Type`. The type then
// resolves like the unqualified name. (A struct or enum of an imported module
// is also visible unqualified, a convenience the packages rely on; the
// qualified spelling documents where it comes from and is checked.)
func (c *Checker) checkQualifiedType(te *TypeExpr) {
	if c.qualDone[te] {
		return
	}
	if c.qualDone == nil {
		c.qualDone = map[*TypeExpr]bool{}
	}
	c.qualDone[te] = true
	mod := c.modTypes[te.Qual]
	if mod == nil {
		c.errAt(te.Pos, "unknown module '%s' in type '%s.%s' (import it first: `import \"%s\"`)", te.Qual, te.Qual, te.Name, te.Qual)
		return
	}
	if mod.types[te.Name] {
		return
	}
	var names []string
	for n := range mod.types {
		names = append(names, n)
	}
	sort.Strings(names)
	if hint := didYouMean(te.Name, names); hint != "" {
		c.errAt(te.Pos, "module %s has no type '%s' (did you mean '%s.%s'?)", te.Qual, te.Name, te.Qual, hint)
		return
	}
	if len(names) == 0 {
		c.errAt(te.Pos, "module %s declares no struct or enum types, so '%s.%s' is not a type", te.Qual, te.Qual, te.Name)
		return
	}
	c.errAt(te.Pos, "module %s has no type '%s' (it declares: %s)", te.Qual, te.Name, strings.Join(names, ", "))
}

// unqualifiedModuleCtor reports `Point(...)` where Point is a struct declared
// in an imported module and not in this file. The checker shares struct
// definitions across modules, so it used to accept the call, but no backend
// binds the bare name at run time ("undefined variable 'Point'"); the
// constructor must be written `geo.Point(...)`. (In type annotations the bare
// name stays accepted.)
func (c *Checker) unqualifiedModuleCtor(ve *VarExpr) {
	var owners []string
	for alias, mt := range c.modTypes {
		if mt.types[ve.Name] {
			owners = append(owners, alias)
		}
	}
	sort.Strings(owners)
	if len(owners) == 0 {
		return
	}
	c.errAt(ve.GetSpan(), "struct '%s' is declared in module %s: construct it as `%s.%s(...)` (only type annotations may use the bare name)", ve.Name, owners[0], owners[0], ve.Name)
}
