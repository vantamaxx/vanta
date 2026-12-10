// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// File-module imports for the --opt backend.
//
// The C backend compiles one translation unit, so before code generation the
// imported Vanta files are flattened into the importing program: every
// module's top-level functions and bindings are renamed to <module>__<name>
// (a scope-aware rename, so locals that shadow them are left alone), the
// importer's `alias.name` references are rewritten to those names, and the
// modules' declarations are placed ahead of the importer's own statements in
// dependency order. Struct, enum and interface names are already global in
// Vanta (the checker shares them across modules), so they keep their names.
// An extern fn keeps its C symbol: renaming it records the original name as
// its @cname.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type flatModule struct {
	abs    string
	alias  string
	rename map[string]string // top-level value name -> flattened name
	types  map[string]bool   // struct / enum / interface names
	stmts  []Stmt            // rewritten top-level statements (imports removed)
	stdImp []*ImportStmt
}

type optFlattener struct {
	mods     map[string]*flatModule
	order    []*flatModule
	loading  map[string]bool
	prefixes map[string]bool
}

// optHasFileImports reports whether prog imports any non-stdlib module.
func optHasFileImports(prog []Stmt) bool {
	for _, st := range prog {
		if imp, ok := st.(*ImportStmt); ok && !stdlibNames[imp.Path] {
			return true
		}
	}
	return false
}

// optFlattenImports returns prog with its file-module imports inlined. A
// program without file imports is returned unchanged.
func optFlattenImports(prog []Stmt, file string) ([]Stmt, error) {
	if !optHasFileImports(prog) {
		return prog, nil
	}
	fl := &optFlattener{mods: map[string]*flatModule{}, loading: map[string]bool{}, prefixes: map[string]bool{}}
	dir := "."
	if file != "" && file != "<eval>" && file != "<stdin>" {
		dir = filepath.Dir(file)
	}
	if abs, err := filepath.Abs(file); err == nil {
		fl.loading[abs] = true
	}
	main := &flatModule{rename: map[string]string{}, types: map[string]bool{}}
	if err := fl.process(main, prog, dir, true); err != nil {
		return nil, err
	}
	var out []Stmt
	seenStd := map[string]bool{}
	addStd := func(imps []*ImportStmt) {
		for _, imp := range imps {
			key := imp.Path + "|" + imp.Alias
			if !seenStd[key] {
				seenStd[key] = true
				out = append(out, imp)
			}
		}
	}
	for _, m := range fl.order {
		addStd(m.stdImp)
	}
	addStd(main.stdImp)
	for _, m := range fl.order {
		out = append(out, m.stmts...)
	}
	out = append(out, main.stmts...)
	return out, nil
}

func importAlias(d *ImportStmt) string {
	if d.Alias != "" {
		return d.Alias
	}
	base := filepath.Base(d.Path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func (fl *optFlattener) load(d *ImportStmt, fromDir string) (*flatModule, error) {
	path := resolveImportPath(d.Path, fromDir)
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if m, ok := fl.mods[abs]; ok {
		return m, nil
	}
	if fl.loading[abs] {
		return nil, fmt.Errorf("%s: import cycle through %q", d.GetSpan().String(), d.Path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: import %s: %v", d.GetSpan().String(), d.Path, err)
	}
	prog, err := ParseSource(string(data), path)
	if err != nil {
		return nil, err
	}
	fl.loading[abs] = true
	defer delete(fl.loading, abs)
	m := &flatModule{abs: abs, alias: importAlias(d), rename: map[string]string{}, types: map[string]bool{}}
	base := sanitizeCIdent(strings.TrimSuffix(filepath.Base(abs), filepath.Ext(abs)))
	prefix := base
	for n := 2; fl.prefixes[prefix]; n++ {
		prefix = fmt.Sprintf("%s%d", base, n)
	}
	fl.prefixes[prefix] = true
	for _, st := range prog {
		switch s := st.(type) {
		case *FnDecl:
			m.rename[s.Name] = prefix + "__" + s.Name
		case *LetStmt:
			m.rename[s.Name] = prefix + "__" + s.Name
		case *LetTupleStmt:
			for _, n := range s.Names {
				if n != "_" {
					m.rename[n] = prefix + "__" + n
				}
			}
		case *StructDecl:
			m.types[s.Name] = true
		case *EnumDecl:
			m.types[s.Name] = true
		case *InterfaceDecl:
			m.types[s.Name] = true
		}
	}
	if err := fl.process(m, prog, filepath.Dir(abs), false); err != nil {
		return nil, err
	}
	fl.mods[abs] = m
	fl.order = append(fl.order, m)
	return m, nil
}

func sanitizeCIdent(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "mod"
	}
	return b.String()
}

// process loads m's imports and rewrites its statements.
func (fl *optFlattener) process(m *flatModule, prog []Stmt, dir string, isMain bool) error {
	r := &flatRenamer{top: m.rename, aliases: map[string]*flatModule{}}
	for _, st := range prog {
		imp, ok := st.(*ImportStmt)
		if !ok {
			continue
		}
		if stdlibNames[imp.Path] {
			m.stdImp = append(m.stdImp, imp)
			continue
		}
		dep, err := fl.load(imp, dir)
		if err != nil {
			return err
		}
		r.aliases[importAlias(imp)] = dep
	}
	for _, st := range prog {
		switch s := st.(type) {
		case *ImportStmt:
			continue
		case *LinkDirectiveStmt:
			if !isMain && (s.Kind == "include" || s.Kind == "header" || s.Kind == "link") {
				// paths in a module are relative to the module's own directory
				if p := filepath.Join(dir, s.Value); !filepath.IsAbs(s.Value) && fileOrDirExists(p) {
					if abs, err := filepath.Abs(p); err == nil {
						s.Value = abs
					}
				}
			}
		case *FnDecl:
			if !isMain && s.Extern && s.CName == "" && (s.Body == nil) {
				s.CName = s.Name
			}
		}
		r.topStmt(st)
		if r.err != nil {
			return r.err
		}
		m.stmts = append(m.stmts, st)
	}
	return nil
}

func fileOrDirExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// flatRenamer rewrites one module's references.
type flatRenamer struct {
	top     map[string]string
	aliases map[string]*flatModule
	scopes  []map[string]bool
	err     error
	visit   func(*VarExpr) // when set: called for every variable reference
}

func (r *flatRenamer) push() { r.scopes = append(r.scopes, map[string]bool{}) }
func (r *flatRenamer) pop()  { r.scopes = r.scopes[:len(r.scopes)-1] }
func (r *flatRenamer) bind(n string) {
	if len(r.scopes) > 0 {
		r.scopes[len(r.scopes)-1][n] = true
	}
}
func (r *flatRenamer) bound(n string) bool {
	for i := len(r.scopes) - 1; i >= 0; i-- {
		if r.scopes[i][n] {
			return true
		}
	}
	return false
}

func (r *flatRenamer) fail(span Span, format string, args ...interface{}) {
	if r.err == nil {
		r.err = fmt.Errorf("%s: %s", span.String(), fmt.Sprintf(format, args...))
	}
}

func (r *flatRenamer) topStmt(st Stmt) {
	switch d := st.(type) {
	case *FnDecl:
		if nn, ok := r.top[d.Name]; ok {
			d.Name = nn
		}
		r.fnDecl(d)
	case *LetStmt:
		d.Value = r.expr(d.Value)
		r.typeExpr(d.Type)
		if nn, ok := r.top[d.Name]; ok {
			d.Name = nn
		}
	case *LetTupleStmt:
		d.Value = r.expr(d.Value)
		for i, n := range d.Names {
			if nn, ok := r.top[n]; ok {
				d.Names[i] = nn
			}
		}
	default:
		r.stmt(st)
	}
}

func (r *flatRenamer) fnDecl(d *FnDecl) {
	r.push()
	for _, p := range d.Params {
		r.bind(p.Name)
		r.typeExpr(p.Type)
	}
	r.typeExpr(d.RetType)
	for i := range d.Requires {
		d.Requires[i] = r.expr(d.Requires[i])
	}
	r.push()
	r.bind("result")
	for i := range d.Ensures {
		d.Ensures[i] = r.expr(d.Ensures[i])
	}
	r.pop()
	r.stmts(d.Body)
	r.pop()
}

func (r *flatRenamer) typeExpr(te *TypeExpr) {
	if te == nil {
		return
	}
	if dep, ok := r.aliases[te.Qual]; ok && te.Qual != "" {
		// geo.Point: struct/enum names stay global when flattened
		if !dep.types[te.Name] {
			r.fail(te.Pos, "module '%s' has no type '%s'", te.Qual, te.Name)
		}
		te.Qual = ""
	}
	if te.LenName != "" && !r.bound(te.LenName) {
		if nn, ok := r.top[te.LenName]; ok {
			te.LenName = nn
		}
	}
	if te.LenExpr != nil {
		te.LenExpr = r.expr(te.LenExpr)
	}
	for _, a := range te.Args {
		r.typeExpr(a)
	}
}

func (r *flatRenamer) block(ss []Stmt) {
	r.push()
	r.stmts(ss)
	r.pop()
}

func (r *flatRenamer) stmts(ss []Stmt) {
	for _, st := range ss {
		r.stmt(st)
	}
}

func (r *flatRenamer) stmt(st Stmt) {
	switch d := st.(type) {
	case *ExprStmt:
		d.Expr = r.expr(d.Expr)
	case *LetStmt:
		d.Value = r.expr(d.Value)
		r.typeExpr(d.Type)
		r.bind(d.Name)
	case *LetTupleStmt:
		d.Value = r.expr(d.Value)
		for _, n := range d.Names {
			r.bind(n)
		}
	case *FnDecl:
		r.bind(d.Name)
		r.fnDecl(d)
	case *ImplDecl:
		for _, m := range d.Methods {
			r.fnDecl(m)
		}
	case *StructDecl:
		for _, f := range d.Fields {
			r.typeExpr(f.Type)
		}
	case *EnumDecl:
		for _, v := range d.Variants {
			for _, ft := range v.Fields {
				r.typeExpr(ft)
			}
		}
	case *InterfaceDecl:
		for _, m := range d.Methods {
			for _, p := range m.Params {
				r.typeExpr(p.Type)
			}
			r.typeExpr(m.RetType)
		}
	case *ImportStmt, *LinkDirectiveStmt, *BreakStmt, *ContinueStmt:
	case *ReturnStmt:
		d.Value = r.expr(d.Value)
	case *ThrowStmt:
		d.Value = r.expr(d.Value)
	case *YieldStmt:
		d.Value = r.expr(d.Value)
	case *DeferStmt:
		d.Expr = r.expr(d.Expr)
	case *WhileStmt:
		d.Cond = r.expr(d.Cond)
		r.block(d.Body)
	case *ForStmt:
		d.Iter = r.expr(d.Iter)
		r.push()
		r.bind(d.Var)
		r.stmts(d.Body)
		r.pop()
	case *UnsafeStmt:
		r.block(d.Body)
	case *BlockStmt:
		r.block(d.Stmts)
	case *TryStmt:
		r.block(d.Body)
		r.push()
		if d.CatchVar != "" {
			r.bind(d.CatchVar)
		}
		r.stmts(d.CatchBody)
		r.pop()
		r.block(d.Finally)
	default:
		r.fail(st.GetSpan(), "--opt module flattening: unsupported statement %T", st)
	}
}

func (r *flatRenamer) exprs(es []Expr) {
	for i := range es {
		es[i] = r.expr(es[i])
	}
}

func (r *flatRenamer) bindPattern(p Pattern) {
	switch pt := p.(type) {
	case *PatVar:
		r.bind(pt.Name)
	case *PatSome:
		r.bindPattern(pt.Inner)
	case *PatOk:
		r.bindPattern(pt.Inner)
	case *PatErr:
		r.bindPattern(pt.Inner)
	case *PatList:
		for _, e := range pt.Elems {
			r.bindPattern(e)
		}
	case *PatTuple:
		for _, e := range pt.Elems {
			r.bindPattern(e)
		}
	case *PatStruct:
		for _, f := range pt.Fields {
			if f.Pat == nil {
				r.bind(f.Name)
			} else {
				r.bindPattern(f.Pat)
			}
		}
	case *PatEnum:
		for _, a := range pt.Args {
			r.bindPattern(a)
		}
	}
}

func (r *flatRenamer) expr(e Expr) Expr {
	switch ex := e.(type) {
	case nil:
		return nil
	case *IntLit, *FloatLit, *StringLit, *BoolLit, *NilLit:
	case *VarExpr:
		if r.visit != nil {
			r.visit(ex)
		}
		if r.bound(ex.Name) {
			return ex
		}
		if nn, ok := r.top[ex.Name]; ok {
			ex.Name = nn
		} else if m, ok := r.aliases[ex.Name]; ok {
			r.fail(ex.GetSpan(), "module '%s' (%s) cannot be used as a value under --opt; use %s.<name>", ex.Name, m.abs, ex.Name)
		}
	case *FieldExpr:
		if ve, ok := ex.Obj.(*VarExpr); ok && !r.bound(ve.Name) {
			if m, ok := r.aliases[ve.Name]; ok {
				if nn, ok := m.rename[ex.Name]; ok {
					out := &VarExpr{Name: nn}
					out.Pos = ex.Pos
					return out
				}
				if m.types[ex.Name] {
					out := &VarExpr{Name: ex.Name}
					out.Pos = ex.Pos
					return out
				}
				r.fail(ex.GetSpan(), "module '%s' has no member '%s'", ve.Name, ex.Name)
				return ex
			}
		}
		ex.Obj = r.expr(ex.Obj)
	case *ListLit:
		r.exprs(ex.Elems)
	case *TupleLit:
		r.exprs(ex.Elems)
	case *TryPropExpr:
		ex.Expr = r.expr(ex.Expr)
	case *DictLit:
		r.exprs(ex.Keys)
		r.exprs(ex.Values)
	case *BinaryExpr:
		ex.Left = r.expr(ex.Left)
		ex.Right = r.expr(ex.Right)
	case *UnaryExpr:
		ex.Expr = r.expr(ex.Expr)
	case *CallExpr:
		ex.Fn = r.expr(ex.Fn)
		r.exprs(ex.Args)
		r.typeExpr(ex.ChanElem)
	case *IndexExpr:
		ex.Obj = r.expr(ex.Obj)
		ex.Index = r.expr(ex.Index)
	case *SliceExpr:
		ex.Obj = r.expr(ex.Obj)
		ex.Lo = r.expr(ex.Lo)
		ex.Hi = r.expr(ex.Hi)
	case *AssignExpr:
		ex.Target = r.expr(ex.Target)
		ex.Value = r.expr(ex.Value)
	case *IfExpr:
		ex.Cond = r.expr(ex.Cond)
		r.block(ex.Then)
		r.block(ex.Else)
	case *BlockExpr:
		r.block(ex.Stmts)
	case *FnExpr:
		r.push()
		if ex.Name != "" {
			r.bind(ex.Name)
		}
		for _, p := range ex.Params {
			r.bind(p.Name)
			r.typeExpr(p.Type)
		}
		r.typeExpr(ex.RetType)
		r.stmts(ex.Body)
		r.pop()
	case *MatchExpr:
		ex.Scr = r.expr(ex.Scr)
		for i := range ex.Arms {
			r.push()
			for _, p := range ex.Arms[i].Patterns {
				r.bindPattern(p)
			}
			ex.Arms[i].Guard = r.expr(ex.Arms[i].Guard)
			ex.Arms[i].Body = r.expr(ex.Arms[i].Body)
			r.pop()
		}
	case *SpawnExpr:
		r.block(ex.Body)
	case *RecvExpr:
		ex.Ch = r.expr(ex.Ch)
	default:
		r.fail(e.GetSpan(), "--opt module flattening: unsupported expression %T", e)
	}
	return e
}
