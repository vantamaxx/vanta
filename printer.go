// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strconv"
	"strings"
)

// AST pretty-printer backing `vanta fmt`. Desugared forms (ranges,
// interpolation, comprehensions) are reconstructed where recognizable;
// everything else prints in canonical form. Formatted output must re-parse
// to an equivalent program (verified by tests).

type printer struct {
	sb    strings.Builder
	depth int
}

func FormatProgram(prog []Stmt) string {
	p := &printer{}
	for _, st := range prog {
		p.stmt(st)
	}
	return p.sb.String()
}

func (p *printer) indent() string { return strings.Repeat("    ", p.depth) }
func (p *printer) line(s string) {
	p.sb.WriteString(p.indent() + s + "\n")
}

func (p *printer) block(stmts []Stmt) {
	p.sb.WriteString("{\n")
	p.depth++
	for _, st := range stmts {
		p.stmt(st)
	}
	p.depth--
	p.sb.WriteString(p.indent() + "}")
}

func (p *printer) stmt(st Stmt) {
	switch d := st.(type) {
	case *ExprStmt:
		p.line(p.expr(d.Expr, 0))
	case *LetStmt:
		kw := "let "
		if d.Const {
			kw = "const "
		} else if d.Mutable {
			kw = "let mut "
		}
		s := kw + d.Name
		if d.Type != nil {
			s += ": " + p.typeStr(d.Type)
		}
		if d.Value != nil {
			s += " = " + p.expr(d.Value, 0)
		}
		p.line(s)
	case *LetTupleStmt:
		kw := "let "
		if d.Mutable {
			kw = "let mut "
		}
		p.line(kw + "(" + strings.Join(d.Names, ", ") + ") = " + p.expr(d.Value, 0))
	case *FnDecl:
		pfx := ""
		if d.Const {
			pfx = "const "
		} else if d.Memo {
			pfx = "memo "
		} else if d.Extern {
			pfx = "extern "
		}
		p.line(pfx + p.fnHeader(d.Name, d.Generics, d.Params, d.RetType))
		p.removeLastNewline()
		for _, req := range d.Requires {
			p.sb.WriteString("\n" + p.indent() + "    requires " + p.expr(req, 0))
		}
		for _, ens := range d.Ensures {
			p.sb.WriteString("\n" + p.indent() + "    ensures " + p.expr(ens, 0))
		}
		if len(d.Requires) > 0 || len(d.Ensures) > 0 {
			p.sb.WriteString("\n" + p.indent())
		} else {
			p.sb.WriteString(" ")
		}
		p.block(d.Body)
		p.sb.WriteString("\n")
	case *StructDecl:
		gen := genericStr(d.Generics)
		if len(d.Fields) <= 2 {
			parts := []string{}
			for _, f := range d.Fields {
				parts = append(parts, f.Name+": "+p.typeStr(f.Type))
			}
			p.line("struct " + d.Name + gen + " { " + strings.Join(parts, ", ") + " }")
		} else {
			p.sb.WriteString(p.indent() + "struct " + d.Name + gen + " {\n")
			p.depth++
			for _, f := range d.Fields {
				p.line(f.Name + ": " + p.typeStr(f.Type) + ",")
			}
			p.depth--
			p.line("}")
		}
	case *EnumDecl:
		gen := genericStr(d.Generics)
		p.sb.WriteString(p.indent() + "enum " + d.Name + gen + " {\n")
		p.depth++
		for _, v := range d.Variants {
			if len(v.Fields) == 0 {
				p.line(v.Name + ",")
			} else {
				fts := make([]string, len(v.Fields))
				for i, ft := range v.Fields {
					fts[i] = p.typeStr(ft)
				}
				p.line(v.Name + "(" + strings.Join(fts, ", ") + "),")
			}
		}
		p.depth--
		p.line("}")
	case *InterfaceDecl:
		p.sb.WriteString(p.indent() + "interface " + d.Name + " {\n")
		p.depth++
		for _, m := range d.Methods {
			p.line(p.fnSignature(m))
		}
		p.depth--
		p.line("}")
	case *ImplDecl:
		p.sb.WriteString(p.indent() + "impl " + d.TypeName + " {\n")
		p.depth++
		for _, m := range d.Methods {
			p.line(p.fnHeader(m.Name, m.Generics, m.Params, m.RetType))
			p.removeLastNewline()
			// body block indented inside impl
			p.sb.WriteString(" {\n")
			p.depth++
			for _, bs := range m.Body {
				p.stmt(bs)
			}
			p.depth--
			p.line("}")
		}
		p.depth--
		p.line("}")
	case *ImportStmt:
		s := "import " + strconv.Quote(d.Path)
		if d.Alias != "" {
			s += " as " + d.Alias
		}
		p.line(s)
	case *ReturnStmt:
		if d.Value != nil {
			p.line("return " + p.expr(d.Value, 0))
		} else {
			p.line("return")
		}
	case *WhileStmt:
		p.sb.WriteString(p.indent() + "while " + p.expr(d.Cond, 0) + " ")
		p.block(d.Body)
		p.sb.WriteString("\n")
	case *ForStmt:
		pfx := ""
		if d.Parallel {
			pfx = "par "
		}
		p.sb.WriteString(p.indent() + pfx + "for " + d.Var + " in " + p.expr(d.Iter, 0) + " ")
		p.block(d.Body)
		p.sb.WriteString("\n")
	case *BreakStmt:
		p.line("break")
	case *ContinueStmt:
		p.line("continue")
	case *UnsafeStmt:
		p.line("unsafe " + p.blockStr(d.Body))
	case *YieldStmt:
		p.line("yield " + p.expr(d.Value, 0))
	case *DeferStmt:
		p.line("defer " + p.expr(d.Expr, 0))
	case *ThrowStmt:
		p.line("throw " + p.expr(d.Value, 0))
	case *TryStmt:
		p.sb.WriteString(p.indent() + "try ")
		p.block(d.Body)
		p.sb.WriteString("\n")
		if d.CatchBody != nil {
			p.sb.WriteString(p.indent() + "catch " + d.CatchVar + " ")
			p.block(d.CatchBody)
			p.sb.WriteString("\n")
		}
		if d.Finally != nil {
			p.sb.WriteString(p.indent() + "finally ")
			p.block(d.Finally)
			p.sb.WriteString("\n")
		}
	case *BlockStmt:
		p.sb.WriteString(p.indent())
		p.block(d.Stmts)
		p.sb.WriteString("\n")
	}
	_ = st
}

func (p *printer) removeLastNewline() {
	s := p.sb.String()
	if strings.HasSuffix(s, "\n") {
		p.sb.Reset()
		p.sb.WriteString(s[:len(s)-1])
	}
}

func genericStr(gs []string) string {
	if len(gs) == 0 {
		return ""
	}
	return "<" + strings.Join(gs, ", ") + ">"
}

func (p *printer) fnHeader(name string, generics []string, params []Param, ret *TypeExpr) string {
	s := "fn " + name + genericStr(generics) + "(" + p.paramsStr(params) + ")"
	if ret != nil {
		s += " -> " + p.typeStr(ret)
	}
	return s
}

func (p *printer) fnSignature(d *FnDecl) string {
	return p.fnHeader(d.Name, d.Generics, d.Params, d.RetType)
}

func (p *printer) paramsStr(params []Param) string {
	parts := make([]string, len(params))
	for i, prm := range params {
		s := prm.Name
		if prm.Type != nil {
			s += ": " + p.typeStr(prm.Type)
		}
		parts[i] = s
	}
	return strings.Join(parts, ", ")
}

func (p *printer) typeStr(te *TypeExpr) string {
	if te == nil {
		return ""
	}
	switch te.Kind {
	case TypList:
		return "list<" + p.typeStr(te.Args[0]) + ">"
	case TypMap:
		return "map<" + p.typeStr(te.Args[0]) + ", " + p.typeStr(te.Args[1]) + ">"
	case TypOption:
		return p.typeStr(te.Args[0]) + "?"
	case TypChan:
		return "chan<" + p.typeStr(te.Args[0]) + ">"
	case TypTuple:
		ps := make([]string, len(te.Args))
		for i, a := range te.Args {
			ps[i] = p.typeStr(a)
		}
		return "(" + strings.Join(ps, ", ") + ")"
	case TypRef:
		if te.Mutable {
			return "&mut " + p.typeStr(te.Args[0])
		}
		return "&" + p.typeStr(te.Args[0])
	case TypFn:
		var ps []string
		for i := 1; i < len(te.Args); i++ {
			ps = append(ps, p.typeStr(te.Args[i]))
		}
		res := "fn(" + strings.Join(ps, ", ") + ")"
		if len(te.Args) > 0 && te.Args[0] != nil {
			res += " -> " + p.typeStr(te.Args[0])
		}
		return res
	case TypNamed:
		if len(te.Args) > 0 {
			args := []string{}
			for _, a := range te.Args {
				args = append(args, p.typeStr(a))
			}
			return te.Name + "<" + strings.Join(args, ", ") + ">"
		}
		return te.Name
	}
	return "any"
}

// precedences: higher binds tighter. ctx = minimum prec required (parens if below).
func exprPrec(e Expr) int {
	switch ex := e.(type) {
	case *AssignExpr:
		return 1
	case *BinaryExpr:
		switch ex.Op {
		case "<-":
			return 1
		case "|>":
			return 2
		case "??":
			return 3
		case "||":
			return 4
		case "&&":
			return 5
		case "==", "!=":
			return 6
		case "<", "<=", ">", ">=", "in":
			return 7
		case "|":
			return 8
		case "^":
			return 9
		case "&":
			return 10
		case "<<", ">>":
			return 11
		case "..", "..=":
			return 12
		case "+", "-":
			return 13
		case "*", "/", "%":
			return 14
		case "**":
			return 16
		}
	case *UnaryExpr:
		return 15
	case *CallExpr, *IndexExpr, *SliceExpr, *FieldExpr:
		return 17
	case *VarExpr, *IntLit, *FloatLit, *StringLit, *BoolLit, *NilLit, *ListLit, *DictLit:
		return 18
	}
	return 0
}

func (p *printer) expr(e Expr, ctx int) string {
	s := p.exprInner(e)
	if exprPrec(e) < ctx {
		return "(" + s + ")"
	}
	return s
}

func (p *printer) exprInner(e Expr) string {
	switch ex := e.(type) {
	case *IntLit:
		return strconv.FormatInt(ex.Val, 10)
	case *FloatLit:
		s := strconv.FormatFloat(ex.Val, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") && s != "inf" && s != "-inf" && s != "nan" {
			s += ".0"
		}
		return s
	case *StringLit:
		return vantaQuote(ex.Val)
	case *BoolLit:
		if ex.Val {
			return "true"
		}
		return "false"
	case *NilLit:
		return "none"
	case *ListLit:
		parts := []string{}
		for _, el := range ex.Elems {
			parts = append(parts, p.expr(el, 0))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *TupleLit:
		parts := []string{}
		for _, el := range ex.Elems {
			parts = append(parts, p.expr(el, 0))
		}
		if len(parts) == 1 {
			return "(" + parts[0] + ",)"
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *TryPropExpr:
		return p.expr(ex.Expr, 100) + "?"
	case *DictLit:
		parts := []string{}
		for i, k := range ex.Keys {
			parts = append(parts, p.expr(k, 0)+": "+p.expr(ex.Values[i], 0))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case *VarExpr:
		return ex.Name
	case *BinaryExpr:
		if s, ok := p.tryRange(ex); ok {
			return s
		}
		if s, ok := p.tryInterp(ex); ok {
			return s
		}
		prec := exprPrec(ex)
		if ex.Op == "**" {
			// right associative
			return p.expr(ex.Left, prec+1) + " " + ex.Op + " " + p.expr(ex.Right, prec)
		}
		return p.expr(ex.Left, prec) + " " + ex.Op + " " + p.expr(ex.Right, prec+1)
	case *UnaryExpr:
		if ex.Op == "&mut" {
			return "&mut " + p.expr(ex.Expr, 15)
		}
		return ex.Op + p.expr(ex.Expr, 15)
	case *CallExpr:
		if ve, ok := ex.Fn.(*VarExpr); ok && len(ex.Args) == 2 {
			if ve.Name == "__range" {
				return p.expr(ex.Args[0], 13) + ".." + p.expr(ex.Args[1], 13)
			}
			if ve.Name == "__range_incl" {
				return p.expr(ex.Args[0], 13) + "..=" + p.expr(ex.Args[1], 13)
			}
		}
		if s, ok := p.comprehension(ex); ok {
			return s
		}
		fn := p.expr(ex.Fn, 15)
		parts := []string{}
		for i, a := range ex.Args {
			name := ""
			if i < len(ex.ArgNames) {
				name = ex.ArgNames[i]
			}
			if name != "" {
				parts = append(parts, name+": "+p.expr(a, 0))
			} else {
				parts = append(parts, p.expr(a, 0))
			}
		}
		return fn + "(" + strings.Join(parts, ", ") + ")"
	case *IndexExpr:
		return p.expr(ex.Obj, 15) + "[" + p.expr(ex.Index, 0) + "]"
	case *SliceExpr:
		lo, hi := "", ""
		if ex.Lo != nil {
			lo = p.expr(ex.Lo, 0)
		}
		if ex.Hi != nil {
			hi = p.expr(ex.Hi, 0)
		}
		return p.expr(ex.Obj, 15) + "[" + lo + ":" + hi + "]"
	case *FieldExpr:
		if ex.Optional {
			return p.expr(ex.Obj, 15) + "?." + ex.Name
		}
		return p.expr(ex.Obj, 15) + "." + ex.Name
	case *AssignExpr:
		return p.expr(ex.Target, 15) + " " + ex.Op + " " + p.expr(ex.Value, 1)
	case *IfExpr:
		return p.ifExprStr(ex)
	case *BlockExpr:
		var b strings.Builder
		b.WriteString("{\n")
		saved := p.sb
		p.sb = strings.Builder{}
		p.depth++
		for _, st := range ex.Stmts {
			p.stmt(st)
		}
		p.depth--
		body := p.sb.String()
		p.sb = saved
		b.WriteString(body)
		b.WriteString(p.indent() + "}")
		return b.String()
	case *FnExpr:
		return p.fnExprStr(ex)
	case *MatchExpr:
		// Desugared match IIFEs (from parser? no—parser keeps MatchExpr;
		// VM desugar is compiler-only) print naturally.
		return p.matchStr(ex)
	case *SpawnExpr:
		var b strings.Builder
		b.WriteString("spawn {\n")
		saved := p.sb
		p.sb = strings.Builder{}
		p.depth++
		for _, st := range ex.Body {
			p.stmt(st)
		}
		p.depth--
		body := p.sb.String()
		p.sb = saved
		b.WriteString(body)
		b.WriteString(p.indent() + "}")
		return b.String()
	case *RecvExpr:
		return "<-" + p.expr(ex.Ch, 14)
	}
	return "nil"
}

func (p *printer) ifExprStr(ex *IfExpr) string {
	s := "if " + p.expr(ex.Cond, 0) + " " + p.blockStr(ex.Then)
	if ex.Else != nil {
		s += " else "
		if len(ex.Else) == 1 {
			if es, ok := ex.Else[0].(*ExprStmt); ok {
				if nested, ok2 := es.Expr.(*IfExpr); ok2 {
					s += p.ifExprStr(nested)
					return s
				}
			}
		}
		s += p.blockStr(ex.Else)
	}
	return s
}

func (p *printer) blockStr(stmts []Stmt) string {
	var b strings.Builder
	b.WriteString("{\n")
	saved := p.sb
	p.sb = strings.Builder{}
	p.depth++
	for _, st := range stmts {
		p.stmt(st)
	}
	p.depth--
	body := p.sb.String()
	p.sb = saved
	b.WriteString(body)
	b.WriteString(p.indent() + "}")
	return b.String()
}

func (p *printer) fnExprStr(ex *FnExpr) string {
	head := "fn"
	if ex.Name != "" {
		head += " " + ex.Name
	}
	head += genericStr(ex.Generics) + "(" + p.paramsStr(ex.Params) + ")"
	if ex.RetType != nil {
		head += " -> " + p.typeStr(ex.RetType)
	}
	if ex.IsArrow && len(ex.Body) == 1 {
		if rs, ok := ex.Body[0].(*ReturnStmt); ok && rs.Value != nil {
			return head + " => " + p.expr(rs.Value, 0)
		}
	}
	return head + " " + p.blockStr(ex.Body)
}

func (p *printer) matchStr(ex *MatchExpr) string {
	var b strings.Builder
	b.WriteString("match " + p.expr(ex.Scr, 0) + " {\n")
	saved := p.sb
	p.sb = strings.Builder{}
	p.depth++
	for _, arm := range ex.Arms {
		pats := []string{}
		for _, pat := range arm.Patterns {
			pats = append(pats, p.patternStr(pat))
		}
		line := p.indent() + strings.Join(pats, " | ")
		if arm.Guard != nil {
			line += " if " + p.expr(arm.Guard, 0)
		}
		line += " => "
		p.sb.WriteString(line)
		if be, ok := arm.Body.(*BlockExpr); ok {
			p.sb.WriteString(p.blockStr(be.Stmts))
		} else {
			p.sb.WriteString(p.expr(arm.Body, 0))
		}
		p.sb.WriteString(",\n")
	}
	p.depth--
	body := p.sb.String()
	p.sb = saved
	b.WriteString(body)
	b.WriteString(p.indent() + "}")
	return b.String()
}

func (p *printer) patternStr(pat Pattern) string {
	switch pp := pat.(type) {
	case *PatWildcard:
		return "_"
	case *PatVar:
		return pp.Name
	case *PatLiteral:
		return p.expr(pp.Value, 0)
	case *PatSome:
		return "Some(" + p.patternStr(pp.Inner) + ")"
	case *PatOk:
		return "Ok(" + p.patternStr(pp.Inner) + ")"
	case *PatErr:
		return "Err(" + p.patternStr(pp.Inner) + ")"
	case *PatList:
		parts := []string{}
		for _, e := range pp.Elems {
			parts = append(parts, p.patternStr(e))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *PatTuple:
		parts := []string{}
		for _, e := range pp.Elems {
			parts = append(parts, p.patternStr(e))
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *PatEnum:
		if len(pp.Args) == 0 {
			return pp.EnumName + "." + pp.Variant
		}
		parts := make([]string, len(pp.Args))
		for i, a := range pp.Args {
			parts[i] = p.patternStr(a)
		}
		return pp.EnumName + "." + pp.Variant + "(" + strings.Join(parts, ", ") + ")"
	case *PatStruct:
		parts := []string{}
		positional := true
		for _, f := range pp.Fields {
			if len(f.Name) > 2 && f.Name[:2] == "__" {
				parts = append(parts, p.patternStr(f.Pat))
			} else {
				positional = false
				if f.Pat != nil {
					if pv, ok := f.Pat.(*PatVar); ok && pv.Name == f.Name {
						parts = append(parts, f.Name)
					} else {
						parts = append(parts, f.Name+": "+p.patternStr(f.Pat))
					}
				} else {
					parts = append(parts, f.Name)
				}
			}
		}
		if positional {
			return pp.Name + "(" + strings.Join(parts, ", ") + ")"
		}
		return pp.Name + "{" + strings.Join(parts, ", ") + "}"
	}
	return "_"
}

// tryRange reconstructs lo..hi from the desugared __range call.
func (p *printer) tryRange(ex *BinaryExpr) (string, bool) {
	// BinaryExpr with range ops appear only pre-desugar in some paths;
	// the parser desugars to calls, handled in CallExpr via comprehension
	// fallback below. Here: nothing (ranges are calls at AST level).
	return "", false
}

// tryInterp reconstructs "${...}" interpolation from desugared concat.
func (p *printer) tryInterp(ex *BinaryExpr) (string, bool) {
	if ex.Op != "+" {
		return "", false
	}
	var parts []Expr
	var flatten func(e Expr)
	flatten = func(e Expr) {
		if be, ok := e.(*BinaryExpr); ok && be.Op == "+" {
			flatten(be.Left)
			flatten(be.Right)
			return
		}
		parts = append(parts, e)
	}
	flatten(ex)
	hasPart := false
	var b strings.Builder
	b.WriteString("\"")
	for _, part := range parts {
		switch pp := part.(type) {
		case *StringLit:
			hasPart = true
			b.WriteString(escapeStringContent(pp.Val))
		case *CallExpr:
			if ve, ok := pp.Fn.(*VarExpr); ok && ve.Name == "__vanta_str" && len(pp.Args) == 1 {
				hasPart = true
				b.WriteString("${" + p.expr(pp.Args[0], 0) + "}")
			} else {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasPart {
		return "", false
	}
	b.WriteString("\"")
	return b.String(), true
}

func escapeStringContent(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString("\\\\")
		case '"':
			b.WriteString("\\\"")
		case '\n':
			b.WriteString("\\n")
		case '\t':
			b.WriteString("\\t")
		case '\r':
			b.WriteString("\\r")
		case '$':
			b.WriteString("\\$")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func vantaQuote(s string) string {
	return "\"" + escapeStringContent(s) + "\""
}

// comprehension reconstructs [body for x in xs if cond ...] from the
// desugared IIFE produced by the parser. Returns false on any mismatch.
func (p *printer) comprehension(ex *CallExpr) (string, bool) {
	fe, ok := ex.Fn.(*FnExpr)
	if !ok || fe.Name != "" || len(fe.Params) != 0 || len(ex.Args) != 0 {
		return "", false
	}
	body := fe.Body
	if len(body) < 3 {
		return "", false
	}
	letStmt, ok := body[0].(*LetStmt)
	if !ok || letStmt.Name != "__acc" {
		return "", false
	}
	retStmt, ok := body[len(body)-1].(*ReturnStmt)
	if !ok {
		return "", false
	}
	if rv, ok := retStmt.Value.(*VarExpr); !ok || rv.Name != "__acc" {
		return "", false
	}
	clauses, elem, ok := p.reconstructComp(body[1 : len(body)-1])
	if !ok {
		return "", false
	}
	return "[" + p.expr(elem, 0) + clauses + "]", true
}

func (p *printer) reconstructComp(stmts []Stmt) (string, Expr, bool) {
	if len(stmts) != 1 {
		return "", nil, false
	}
	var clauses strings.Builder
	var elem Expr
	var walk func(stmts []Stmt) bool
	walk = func(stmts []Stmt) bool {
		if len(stmts) != 1 {
			return false
		}
		switch st := stmts[0].(type) {
		case *ForStmt:
			clauses.WriteString(" for " + st.Var + " in " + p.expr(st.Iter, 0))
			return walk(st.Body)
		case *ExprStmt:
			if ife, ok := st.Expr.(*IfExpr); ok && ife.Else == nil {
				clauses.WriteString(" if " + p.expr(ife.Cond, 0))
				return walk(ife.Then)
			}
			// innermost: __acc.push(elem)
			if ce, ok := st.Expr.(*CallExpr); ok {
				if fld, ok := ce.Fn.(*FieldExpr); ok && fld.Name == "push" && len(ce.Args) == 1 {
					if ve, ok := fld.Obj.(*VarExpr); ok && ve.Name == "__acc" {
						elem = ce.Args[0]
						return true
					}
				}
			}
			return false
		}
		return false
	}
	if !walk(stmts) || elem == nil {
		return "", nil, false
	}
	return clauses.String(), elem, true
}
