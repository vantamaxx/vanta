// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type parseError struct{ msg string }

type Parser struct {
	toks   []Token
	pos    int
	file   string
	errors []string
	depth  int // current syntactic nesting depth (guards against stack overflow)
	// lastBlockOpen/lastBlockClose are the brace tokens of the most recently
	// finished parseBlock (consumed by parseFnDecl for span splicing).
	lastBlockOpen  Span
	lastBlockClose Span
	// parenMatch[i] is the index of the ')' matching the '(' at token i (lazy)
	parenMatch []int
}

// maxParseDepth bounds expression/statement/type/pattern nesting so that
// pathological inputs produce a diagnostic instead of overflowing the stack.
const maxParseDepth = 2500

// enter records one more level of nesting; pair with `defer p.leave()`.
func (p *Parser) enter() {
	p.depth++
	if p.depth > maxParseDepth {
		p.fail(p.peek(), "nesting too deep (limit is %d levels)", maxParseDepth)
	}
}

func (p *Parser) leave() { p.depth-- }

// expectTypeClose consumes the '>' that closes a generic argument list,
// splitting a `>>`, `>=` or `>>=` token so `map<string, list<int>>` parses.
func (p *Parser) expectTypeClose() {
	if p.pos < len(p.toks) {
		t := &p.toks[p.pos]
		split := func(k TokenKind, lit string) {
			t.Kind, t.Lit = k, lit
			t.Span.Col++
		}
		switch t.Kind {
		case T_SHR:
			split(T_GT, ">")
			return
		case T_GTE:
			split(T_ASSIGN, "=")
			return
		case T_SHREQ:
			split(T_GTE, ">=")
			return
		}
	}
	p.expect(T_GT, "'>'")
}

func ParseSource(src, file string) ([]Stmt, error) {
	toks, err := LexAll(src, file)
	if err != nil {
		return nil, err
	}
	p := &Parser{toks: toks, file: file}
	var prog []Stmt
	func() {
		defer func() {
			if r := recover(); r != nil {
				if pe, ok := r.(parseError); ok {
					p.errors = append(p.errors, pe.msg)
				} else {
					panic(r)
				}
			}
		}()
		prog = p.parseProgram()
	}()
	if len(p.errors) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(p.errors, "\n"))
	}
	return prog, nil
}

func (p *Parser) peek() Token {
	if p.pos >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.pos]
}

func (p *Parser) peekAt(n int) Token {
	if p.pos+n >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.pos+n]
}

func (p *Parser) cur() Token { return p.peek() }

func (p *Parser) next() Token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *Parser) at(k TokenKind) bool { return p.peek().Kind == k }

func (p *Parser) match(k TokenKind) bool {
	if p.at(k) {
		p.next()
		return true
	}
	return false
}

func (p *Parser) expect(k TokenKind, what string) Token {
	if p.at(k) {
		return p.next()
	}
	t := p.peek()
	panic(parseError{fmt.Sprintf("%s:%d:%d: expected %s, found %q", p.file, t.Span.Line, t.Span.Col, what, t.Lit)})
}

// expectFieldName accepts an identifier or a keyword used as a field name
// (e.g. re.match, x.type_name is fine already, obj.match).
func (p *Parser) expectFieldName() Token {
	t := p.peek()
	if t.Kind == T_IDENT {
		return p.next()
	}
	switch t.Kind {
	case T_LET, T_CONST, T_FN, T_RETURN, T_IF, T_ELSE, T_WHILE, T_FOR, T_IN,
		T_BREAK, T_CONTINUE, T_STRUCT, T_ENUM, T_IMPL, T_MATCH, T_SPAWN, T_TRY, T_CATCH,
		T_FINALLY, T_THROW, T_IMPORT, T_AS, T_MUT, T_CHAN_KW:
		return p.next()
	}
	p.fail(t, "expected field name, found %q", t.Lit)
	return t
}

func (p *Parser) fail(tok Token, format string, args ...interface{}) {
	panic(parseError{fmt.Sprintf("%s:%d:%d: %s", p.file, tok.Span.Line, tok.Span.Col, fmt.Sprintf(format, args...))})
}

func (p *Parser) parseProgram() []Stmt {
	var stmts []Stmt
	first := true
	for !p.at(T_EOF) && !p.at(T_RBRACE) {
		if p.match(T_SEMI) {
			continue
		}
		// The permissions{} manifest is only recognized as the very
		// first statement of a file; elsewhere parseStatement rejects it.
		if first && p.at(T_IDENT) && p.peek().Lit == "permissions" && p.peekAt(1).Kind == T_LBRACE {
			stmts = append(stmts, p.parsePermissions())
		} else {
			s := p.parseStatement()
			if s != nil {
				stmts = append(stmts, s)
			}
		}
		first = false
	}
	return stmts
}

// parsePermissions parses a top-of-file capability manifest:
//
//	permissions {
//	    fs.read("./data"); fs.write("./output");
//	    network.none; subprocess.none; ffi.none;
//	}
//
// All validation failures are positioned parse errors prefixed
// "permissions:" (VANTA092 in --json output; see diag.go). Paths must
// be plain string literals, relative, forward-slash, and free of ".."
// elements (ValidatePermissionPath).
func (p *Parser) parsePermissions() Stmt {
	kw := p.next() // permissions
	p.expect(T_LBRACE, "'{' after 'permissions'")
	st := &PermissionsStmt{}
	st.Pos = kw.Span
	seenScalar := map[string]bool{}
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		if p.match(T_SEMI) {
			continue
		}
		nameTok := p.expect(T_IDENT, "permissions directive (fs.read, fs.write, network, subprocess, or ffi)")
		name := nameTok.Lit
		if p.match(T_DOT) {
			if p.at(T_NONE) {
				p.next()
				name += ".none"
			} else {
				second := p.expect(T_IDENT, "directive name after '.' in permissions block")
				name += "." + second.Lit
			}
		}
		switch {
		case name == "fs.read" || name == "fs.write":
			p.expect(T_LPAREN, "'(' after '"+name+"'")
			var paths []string
			if p.at(T_RPAREN) {
				p.fail(nameTok, "permissions: %s requires at least one path string", name)
			}
			for {
				strTok := p.expect(T_STRING, "path string in '"+name+"' directive")
				if strTok.HasInterp {
					p.fail(strTok, "permissions: %s path must be a plain string literal, not an interpolated string", name)
				}
				if msg := ValidatePermissionPath(name, strTok.Lit); msg != "" {
					p.fail(strTok, "%s", msg)
				}
				paths = append(paths, filepath.Clean(strTok.Lit))
				if !p.match(T_COMMA) {
					break
				}
				if p.at(T_RPAREN) {
					break
				}
			}
			p.expect(T_RPAREN, "')'")
			st.Directives = append(st.Directives, PermissionDirective{Capability: name, Mode: "paths", Paths: paths, Pos: nameTok.Span})
		case name == "network.none" || name == "network.all" ||
			name == "subprocess.none" || name == "subprocess.all" ||
			name == "ffi.none" || name == "ffi.all":
			capName, mode := name[:strings.IndexByte(name, '.')], name[strings.IndexByte(name, '.')+1:]
			if seenScalar[capName] {
				p.fail(nameTok, "permissions: duplicate directive %q (declare %s once, as %s.none or %s.all)", name, capName, capName, capName)
			}
			seenScalar[capName] = true
			st.Directives = append(st.Directives, PermissionDirective{Capability: capName, Mode: mode, Pos: nameTok.Span})
		case name == "network" || name == "subprocess" || name == "ffi":
			p.fail(nameTok, "permissions: %s expects '.none' or '.all', found %q", name, name)
		case strings.HasPrefix(name, "network.") || strings.HasPrefix(name, "subprocess.") || strings.HasPrefix(name, "ffi."):
			capName := name[:strings.IndexByte(name, '.')]
			suffix := name[strings.IndexByte(name, '.')+1:]
			p.fail(nameTok, "permissions: %s expects 'none' or 'all', got %q", capName, suffix)
		case strings.HasPrefix(name, "fs."):
			p.fail(nameTok, "permissions: unknown directive %q (expected fs.read or fs.write)", name)
		default:
			p.fail(nameTok, "permissions: unknown directive %q (expected fs.read, fs.write, network, subprocess, or ffi)", name)
		}
		p.match(T_SEMI)
	}
	p.expect(T_RBRACE, "'}' to close permissions block")
	p.match(T_SEMI)
	return st
}

func (p *Parser) parseBlock() []Stmt {
	openTok := p.expect(T_LBRACE, "'{'")
	var stmts []Stmt
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		if p.match(T_SEMI) {
			continue
		}
		s := p.parseStatement()
		if s != nil {
			stmts = append(stmts, s)
		}
	}
	closeTok := p.expect(T_RBRACE, "'}'")
	p.lastBlockOpen, p.lastBlockClose = openTok.Span, closeTok.Span
	return stmts
}

func (p *Parser) parseStatement() Stmt {
	p.enter()
	defer p.leave()
	t := p.peek()
	switch t.Kind {
	case T_LET, T_CONST:
		if t.Kind == T_CONST && p.peekAt(1).Kind == T_FN {
			p.next() // const
			d := p.parseFnDecl()
			if fd, ok := d.(*FnDecl); ok {
				fd.Const = true
			}
			return d
		}
		return p.parseLet()
	case T_UNSAFE:
		p.next()
		s := &UnsafeStmt{}
		s.Pos = t.Span
		s.Body = p.parseBlock()
		return s
	case T_EXTERN:
		return p.parseExternDecl()
	case T_FN:
		// fn decl if followed by IDENT; else expression statement
		if p.peekAt(1).Kind == T_IDENT {
			return p.parseFnDecl()
		}
		return p.parseExprStmt()
	case T_AT:
		return p.parseAttribute()
	case T_IDENT:
		// `permissions { ... }` is only valid as the first statement of
		// a file (see parseProgram); anywhere else it is rejected here
		// rather than parsed as a variable reference.
		if t.Lit == "permissions" && p.peekAt(1).Kind == T_LBRACE {
			p.fail(t, "permissions block must be the first statement in the file")
		}
		// contextual `memo fn ...` or `memo(lru=N) fn ...`
		if t.Lit == "memo" {
			if p.peekAt(1).Kind == T_FN && p.peekAt(2).Kind == T_IDENT {
				p.next() // memo
				d := p.parseFnDecl()
				if fd, ok := d.(*FnDecl); ok {
					fd.Memo = true
				}
				return d
			}
			if p.peekAt(1).Kind == T_LPAREN && p.memoHasFnAfterArgs() {
				p.next() // memo
				limit, policy := p.parseMemoArgs()
				d := p.parseFnDecl()
				if fd, ok := d.(*FnDecl); ok {
					fd.Memo = true
					fd.MemoLimit = limit
					fd.MemoPolicy = policy
				}
				return d
			}
		}
		// contextual `par for ...`
		if t.Lit == "par" && p.peekAt(1).Kind == T_FOR {
			p.next() // par
			st := p.parseStatement()
			if fs, ok := st.(*ForStmt); ok {
				fs.Parallel = true
			}
			return st
		}
		return p.parseExprStmt()
	case T_INTERFACE:
		return p.parseInterfaceDecl()
	case T_STRUCT:
		return p.parseStructDecl()
	case T_ENUM:
		return p.parseEnumDecl()
	case T_IMPL:
		return p.parseImplDecl()
	case T_IMPORT:
		return p.parseImport()
	case T_RETURN:
		p.next()
		st := &ReturnStmt{}
		st.Pos = t.Span
		// value present if next token can start an expression and is not } ; EOF
		nt := p.peek()
		if nt.Kind != T_RBRACE && nt.Kind != T_SEMI && nt.Kind != T_EOF {
			st.Value = p.parseExpression()
		}
		return st
	case T_BREAK:
		p.next()
		s := &BreakStmt{}
		s.Pos = t.Span
		return s
	case T_CONTINUE:
		p.next()
		s := &ContinueStmt{}
		s.Pos = t.Span
		return s
	case T_YIELD:
		p.next()
		s := &YieldStmt{}
		s.Pos = t.Span
		s.Value = p.parseExpression()
		return s
	case T_DEFER:
		p.next()
		s := &DeferStmt{}
		s.Pos = t.Span
		s.Expr = p.parseExpression()
		return s
	case T_THROW:
		p.next()
		s := &ThrowStmt{}
		s.Pos = t.Span
		s.Value = p.parseExpression()
		return s
	case T_WHILE:
		p.next()
		s := &WhileStmt{}
		s.Pos = t.Span
		s.Cond = p.parseExpression()
		s.Body = p.parseBlock()
		return s
	case T_FOR:
		p.next()
		s := &ForStmt{}
		s.Pos = t.Span
		if p.match(T_LPAREN) {
			var names []string
			var namePos []Span
			for {
				nt := p.expect(T_IDENT, "loop destructuring variable")
				names = append(names, nt.Lit)
				namePos = append(namePos, nt.Span)
				if !p.match(T_COMMA) {
					break
				}
				if p.at(T_RPAREN) {
					break
				}
			}
			p.expect(T_RPAREN, "')'")
			p.expect(T_IN, "'in'")
			s.Var = "__for_tup_" + strconv.Itoa(t.Span.Line) + "_" + strconv.Itoa(t.Span.Col)
			s.Iter = p.parseExpression()
			body := p.parseBlock()
			ve := &VarExpr{Name: s.Var}
			ve.Pos = t.Span
			lt := &LetTupleStmt{Names: names, NamePos: namePos, Value: ve}
			lt.Pos = t.Span
			s.Body = append([]Stmt{lt}, body...)
			return s
		}
		nameTok := p.expect(T_IDENT, "loop variable name")
		s.Var = nameTok.Lit
		s.VarPos = nameTok.Span
		p.expect(T_IN, "'in'")
		s.Iter = p.parseExpression()
		s.Body = p.parseBlock()
		return s
	case T_TRY:
		p.next()
		s := &TryStmt{}
		s.Pos = t.Span
		s.Body = p.parseBlock()
		if p.match(T_CATCH) {
			s.HasCatch = true
			if p.at(T_IDENT) {
				ct := p.next()
				s.CatchVar = ct.Lit
				s.CatchPos = ct.Span
			} else {
				s.CatchVar = "e"
			}
			s.CatchBody = p.parseBlock()
		}
		if p.match(T_FINALLY) {
			s.HasFinally = true
			s.Finally = p.parseBlock()
		}
		return s
	case T_LBRACE:
		// block statement... but could be dict literal expr stmt; parse as block
		s := &BlockStmt{}
		s.Pos = t.Span
		s.Stmts = p.parseBlock()
		return s
	}
	return p.parseExprStmt()
}

func (p *Parser) parseExprStmt() Stmt {
	e := p.parseExpression()
	s := &ExprStmt{Expr: e}
	s.Pos = e.GetSpan()
	p.match(T_SEMI)
	return s
}

func (p *Parser) parseLet() Stmt {
	tok := p.next() // let or const
	isConst := tok.Kind == T_CONST
	mut := false
	if p.match(T_MUT) {
		mut = true
	}
	if !isConst && p.match(T_LPAREN) {
		var names []string
		var namePos []Span
		for {
			nt := p.expect(T_IDENT, "tuple destructuring variable")
			names = append(names, nt.Lit)
			namePos = append(namePos, nt.Span)
			if !p.match(T_COMMA) {
				break
			}
			if p.at(T_RPAREN) {
				break
			}
		}
		p.expect(T_RPAREN, "')'")
		p.expect(T_ASSIGN, "'=' in tuple destructuring")
		val := p.parseExpression()
		p.match(T_SEMI)
		lt := &LetTupleStmt{Names: names, NamePos: namePos, Mutable: mut, Value: val}
		lt.Pos = tok.Span
		return lt
	}
	s := &LetStmt{Const: isConst, Mutable: mut}
	s.Pos = tok.Span
	nameTok := p.expect(T_IDENT, "variable name")
	s.Name = nameTok.Lit
	s.NamePos = nameTok.Span
	if p.match(T_COLON) {
		s.Type = p.parseType()
	}
	if p.match(T_ASSIGN) {
		s.Value = p.parseExpression()
	}
	p.match(T_SEMI)
	return s
}

func (p *Parser) parseParams() []Param {
	p.expect(T_LPAREN, "'('")
	var params []Param
	if p.at(T_RPAREN) {
		p.next()
		return params
	}
	for {
		nameTok := p.expect(T_IDENT, "parameter name")
		prm := Param{Name: nameTok.Lit, Pos: nameTok.Span}
		if p.match(T_COLON) {
			prm.Type = p.parseType()
		}
		params = append(params, prm)
		if !p.match(T_COMMA) {
			break
		}
		if p.at(T_RPAREN) {
			break
		}
	}
	p.expect(T_RPAREN, "')'")
	return params
}

func (p *Parser) parseGenerics() []string {
	if !p.match(T_LT) {
		return nil
	}
	var gs []string
	for {
		t := p.expect(T_IDENT, "generic parameter")
		gs = append(gs, t.Lit)
		if !p.match(T_COMMA) {
			break
		}
	}
	p.expect(T_GT, "'>'")
	return gs
}

func (p *Parser) parseFnDecl() Stmt {
	fnTok := p.next() // fn
	nameTok := p.expect(T_IDENT, "function name")
	d := &FnDecl{Name: nameTok.Lit, NamePos: nameTok.Span}
	d.Pos = fnTok.Span
	d.Generics = p.parseGenerics()
	d.Params = p.parseParams()
	if p.match(T_ARROW) {
		d.RetType = p.parseType()
	}
	// Optional Design-by-Contract clauses: `requires <cond>` / `ensures <cond>`
	for p.at(T_IDENT) && (p.peek().Lit == "requires" || p.peek().Lit == "ensures") {
		kw := p.next().Lit
		cond := p.parseExpression()
		if kw == "requires" {
			d.Requires = append(d.Requires, cond)
		} else {
			d.Ensures = append(d.Ensures, cond)
		}
	}
	if p.at(T_FATARROW) {
		d.ArrowPos = p.next().Span
		e := p.parseExpression()
		rs := &ReturnStmt{Value: e}
		rs.Pos = e.GetSpan()
		d.Body = []Stmt{rs}
	} else {
		d.Body = p.parseBlock()
		d.BodyOpen, d.BodyClose = p.lastBlockOpen, p.lastBlockClose
	}
	return d
}

// parseExternDecl parses `extern fn name(params) -> ret { default }` or a
// body-less `extern fn name(params) -> ret` (native ffi.go provides it).
func (p *Parser) parseExternDecl() Stmt {
	tok := p.next() // extern
	if p.at(T_IDENT) && p.peek().Lit == "type" {
		// `extern type Name`: an opaque C handle type (a pointer to an
		// incomplete C struct), recorded like the other linking directives.
		p.next()
		nameTok := p.expect(T_IDENT, "type name after 'extern type'")
		s := &LinkDirectiveStmt{Kind: "type", Value: nameTok.Lit}
		s.Pos = tok.Span
		return s
	}
	p.expect(T_FN, "'fn' or 'type' after 'extern'")
	nameTok := p.expect(T_IDENT, "function name")
	d := &FnDecl{Name: nameTok.Lit, NamePos: nameTok.Span, Extern: true}
	d.Pos = tok.Span
	d.Generics = p.parseGenerics()
	d.Params = p.parseParams()
	if p.match(T_ARROW) {
		d.RetType = p.parseType()
	}
	// Optional Design-by-Contract clauses: `requires <cond>` / `ensures <cond>`
	for p.at(T_IDENT) && (p.peek().Lit == "requires" || p.peek().Lit == "ensures") {
		kw := p.next().Lit
		cond := p.parseExpression()
		if kw == "requires" {
			d.Requires = append(d.Requires, cond)
		} else {
			d.Ensures = append(d.Ensures, cond)
		}
	}
	if p.at(T_FATARROW) {
		d.ArrowPos = p.next().Span
		e := p.parseExpression()
		rs := &ReturnStmt{Value: e}
		rs.Pos = e.GetSpan()
		d.Body = []Stmt{rs}
	} else if p.at(T_LBRACE) {
		d.Body = p.parseBlock()
		d.BodyOpen, d.BodyClose = p.lastBlockOpen, p.lastBlockClose
	}
	// else: no default body (Body == nil)
	return d
}

func (p *Parser) parseFnExpr() Expr {
	fnTok := p.next() // fn
	fe := &FnExpr{}
	fe.Pos = fnTok.Span
	if p.at(T_IDENT) {
		nt := p.next()
		fe.Name = nt.Lit
		fe.NamePos = nt.Span
	}
	fe.Generics = p.parseGenerics()
	fe.Params = p.parseParams()
	if p.match(T_ARROW) {
		fe.RetType = p.parseType()
	}
	if p.match(T_FATARROW) {
		fe.IsArrow = true
		e := p.parseExpression()
		rs := &ReturnStmt{Value: e}
		rs.Pos = e.GetSpan()
		fe.Body = []Stmt{rs}
	} else {
		fe.Body = p.parseBlock()
	}
	return fe
}

func (p *Parser) parseStructDecl() Stmt {
	tok := p.next()
	nameTok := p.expect(T_IDENT, "struct name")
	d := &StructDecl{Name: nameTok.Lit, NamePos: nameTok.Span}
	d.Pos = tok.Span
	d.Generics = p.parseGenerics()
	p.expect(T_LBRACE, "'{'")
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		fTok := p.expect(T_IDENT, "field name")
		p.expect(T_COLON, "':'")
		ft := p.parseType()
		d.Fields = append(d.Fields, StructField{Name: fTok.Lit, Type: ft, Pos: fTok.Span})
		if !p.match(T_COMMA) {
			break
		}
	}
	p.expect(T_RBRACE, "'}'")
	return d
}

func (p *Parser) parseEnumDecl() Stmt {
	tok := p.next() // enum
	nameTok := p.expect(T_IDENT, "enum name")
	d := &EnumDecl{Name: nameTok.Lit, NamePos: nameTok.Span}
	d.Pos = tok.Span
	d.Generics = p.parseGenerics()
	p.expect(T_LBRACE, "'{'")
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		vTok := p.expect(T_IDENT, "enum variant name")
		v := EnumVariant{Name: vTok.Lit, Pos: vTok.Span}
		if p.match(T_LPAREN) {
			if !p.at(T_RPAREN) {
				for {
					v.Fields = append(v.Fields, p.parseType())
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
		}
		d.Variants = append(d.Variants, v)
		if !p.match(T_COMMA) {
			break
		}
	}
	p.expect(T_RBRACE, "'}'")
	return d
}

func (p *Parser) parseInterfaceDecl() Stmt {
	tok := p.next() // interface
	nameTok := p.expect(T_IDENT, "interface name")
	d := &InterfaceDecl{Name: nameTok.Lit, NamePos: nameTok.Span}
	d.Pos = tok.Span
	p.expect(T_LBRACE, "'{'")
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		if p.match(T_SEMI) {
			continue
		}
		fnTok := p.expect(T_FN, "'fn' in interface method")
		mName := p.expect(T_IDENT, "method name")
		m := &FnDecl{Name: mName.Lit}
		m.Pos = fnTok.Span
		m.Generics = p.parseGenerics()
		m.Params = p.parseParams()
		if p.match(T_ARROW) {
			m.RetType = p.parseType()
		}
		if p.at(T_LBRACE) {
			p.fail(p.peek(), "interface method '%s' must not have a body", mName.Lit)
		}
		p.match(T_SEMI)
		d.Methods = append(d.Methods, m)
	}
	p.expect(T_RBRACE, "'}'")
	return d
}

func (p *Parser) parseImplDecl() Stmt {
	tok := p.next()
	typeTok := p.expect(T_IDENT, "type name")
	d := &ImplDecl{TypeName: typeTok.Lit, TypePos: typeTok.Span}
	d.Pos = tok.Span
	// optional generics on impl: impl Box<T> { ... }
	if p.at(T_LT) {
		d.Generics = p.parseGenerics()
	}
	p.expect(T_LBRACE, "'{'")
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		if p.match(T_SEMI) {
			continue
		}
		var m Stmt
		if p.at(T_AT) {
			// Function attributes (@verified, @memo, @cname) on a method.
			m = p.parseAttribute()
			if _, ok := m.(*FnDecl); !ok {
				p.fail(p.peek(), "only function attributes may appear inside an impl block")
			}
		} else {
			m = p.parseFnDecl()
		}
		if fd, ok := m.(*FnDecl); ok {
			d.Methods = append(d.Methods, fd)
		}
	}
	p.expect(T_RBRACE, "'}'")
	return d
}

func (p *Parser) parseImport() Stmt {
	tok := p.next()
	s := &ImportStmt{}
	s.Pos = tok.Span
	strTok := p.expect(T_STRING, "module path string")
	s.Path = strTok.Lit
	if p.match(T_AS) {
		at := p.expect(T_IDENT, "import alias")
		s.Alias = at.Lit
		s.AliasPos = at.Span
	}
	p.match(T_SEMI)
	return s
}

// ---- Types ----

func (p *Parser) parseType() *TypeExpr {
	p.enter()
	defer p.leave()
	var t *TypeExpr
	tok := p.peek()
	switch tok.Kind {
	case T_FN:
		p.next()
		p.expect(T_LPAREN, "'('")
		var params []*TypeExpr
		if !p.at(T_RPAREN) {
			params = append(params, p.parseType())
			for p.match(T_COMMA) {
				if p.at(T_RPAREN) {
					break
				}
				params = append(params, p.parseType())
			}
		}
		p.expect(T_RPAREN, "')'")
		var ret *TypeExpr
		if p.match(T_ARROW) {
			ret = p.parseType()
		}
		args := make([]*TypeExpr, 0, 1+len(params))
		args = append(args, ret)
		args = append(args, params...)
		t = &TypeExpr{Kind: TypFn, Args: args, Pos: tok.Span}
	case T_BITAND:
		p.next()
		mut := p.match(T_MUT)
		inner := p.parseType()
		t = &TypeExpr{Kind: TypRef, Mutable: mut, Args: []*TypeExpr{inner}, Pos: tok.Span}
	case T_CHAN_KW:
		p.next()
		if p.match(T_LBRACK) {
			inner := p.parseType()
			p.expect(T_RBRACK, "']'")
			t = &TypeExpr{Kind: TypChan, Args: []*TypeExpr{inner}, Pos: tok.Span}
			break
		}
		p.expect(T_LT, "'<'")
		inner := p.parseType()
		p.expectTypeClose()
		t = &TypeExpr{Kind: TypChan, Args: []*TypeExpr{inner}, Pos: tok.Span}
	case T_LBRACK:
		p.next()
		inner := p.parseType()
		if p.match(T_SEMI) {
			fa := &TypeExpr{Kind: TypFixedArray, Args: []*TypeExpr{inner}, Pos: tok.Span}
			if p.at(T_INT) {
				lt := p.next()
				n, err := strconv.ParseInt(strings.ReplaceAll(lt.Lit, "_", ""), 0, 64)
				if err != nil {
					p.fail(lt, "invalid fixed array length %q", lt.Lit)
				}
				fa.Len = int(n)
			} else if p.at(T_IDENT) && p.peekAt(1).Kind != T_LPAREN {
				idTok := p.next()
				fa.LenName = idTok.Lit
			} else {
				fa.LenExpr = p.parseExpression()
			}
			p.expect(T_RBRACK, "']'")
			t = fa
			break
		}
		p.expect(T_RBRACK, "']'")
		t = &TypeExpr{Kind: TypList, Args: []*TypeExpr{inner}, Pos: tok.Span}
	case T_LPAREN:
		p.next()
		first := p.parseType()
		if p.match(T_COMMA) {
			args := []*TypeExpr{first}
			if !p.at(T_RPAREN) {
				for {
					args = append(args, p.parseType())
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
			t = &TypeExpr{Kind: TypTuple, Args: args, Pos: tok.Span}
		} else {
			p.expect(T_RPAREN, "')'")
			t = first
		}
	case T_IDENT:
		p.next()
		te := &TypeExpr{Kind: TypNamed, Name: tok.Lit, Pos: tok.Span}
		if p.at(T_DOT) && p.peekAt(1).Kind == T_IDENT {
			// module-qualified type name: geo.Point
			p.next()
			nameTok := p.next()
			te.Qual, te.Name = tok.Lit, nameTok.Lit
		}
		if p.match(T_LT) {
			for {
				te.Args = append(te.Args, p.parseType())
				if !p.match(T_COMMA) {
					break
				}
			}
			p.expectTypeClose()
		}
		// normalize list<T> / map<K,V>
		if te.Name == "list" && len(te.Args) == 1 {
			te.Kind = TypList
		} else if te.Name == "map" && len(te.Args) == 2 {
			te.Kind = TypMap
		} else if te.Name == "option" && len(te.Args) == 1 {
			te.Kind = TypOption
		} else if te.Name == "chan" && len(te.Args) == 1 {
			te.Kind = TypChan
		}
		t = te
	default:
		p.fail(tok, "expected type, found %q", tok.Lit)
	}
	// suffix ?
	for p.match(T_QUESTION) {
		t = &TypeExpr{Kind: TypOption, Args: []*TypeExpr{t}, Pos: tok.Span}
	}
	return t
}

// ---- Expressions ----

func (p *Parser) parseExpression() Expr {
	return p.parseAssign()
}

func (p *Parser) parseAssign() Expr {
	p.enter()
	defer p.leave()
	left := p.parsePipe()
	// send: ch <- value
	if p.at(T_RECEIVE) {
		opTok := p.next()
		right := p.parseAssign()
		be := &BinaryExpr{Op: "<-", Left: left, Right: right}
		be.Pos = opTok.Span
		return be
	}
	t := p.peek()
	switch t.Kind {
	case T_ASSIGN, T_PLUSEQ, T_MINUSEQ, T_STAREQ, T_SLASHEQ, T_PERCENTEQ, T_POWEQ, T_ANDEQ, T_OREQ, T_XOREQ, T_SHLEQ, T_SHREQ:
		p.next()
		right := p.parseAssign()
		ae := &AssignExpr{Target: left, Value: right, Op: t.Lit}
		ae.Pos = t.Span
		return ae
	}
	return left
}

func isPipeTarget(e Expr) bool {
	switch e.(type) {
	case *CallExpr, *FnExpr, *VarExpr, *FieldExpr:
		return true
	}
	return false
}

func (p *Parser) parsePipe() Expr {
	left := p.parseOr()
	for p.at(T_PIPE) {
		opTok := p.next()
		right := p.parseOr()
		if !isPipeTarget(right) {
			p.fail(opTok, "pipe target must be a call or function")
		}
		var call *CallExpr
		if ce, ok := right.(*CallExpr); ok {
			call = ce
			call.Args = append([]Expr{left}, call.Args...)
			if len(call.ArgNames) > 0 {
				call.ArgNames = append([]string{""}, call.ArgNames...)
			}
		} else {
			call = &CallExpr{Fn: right, Args: []Expr{left}}
			call.Pos = opTok.Span
		}
		left = call
	}
	return left
}

// parseCoalesce parses `a ?? b`. It binds tighter than comparison and
// equality (`m[k] ?? "" == "x"` is `(m[k] ?? "") == "x"`, as in Swift and
// Kotlin) and looser than bitwise, range and arithmetic operators
// (`a ?? b + 1` is `a ?? (b + 1)`). See the precedence table in VANTA_SPEC.md.
func (p *Parser) parseCoalesce() Expr {
	left := p.parseBitOr()
	for p.at(T_COALESCE) {
		opTok := p.next()
		right := p.parseBitOr()
		be := &BinaryExpr{Op: "??", Left: left, Right: right}
		be.Pos = opTok.Span
		left = be
	}
	return left
}

func (p *Parser) parseOr() Expr { return p.parseBinaryLevel(p.parseAnd, T_OROR) }
func (p *Parser) parseAnd() Expr {
	return p.parseBinaryLevel(p.parseEquality, T_ANDAND)
}
func (p *Parser) parseEquality() Expr {
	return p.parseBinaryLevelMany(p.parseComparison, []TokenKind{T_EQEQ, T_NOTEQ})
}
func (p *Parser) parseComparison() Expr {
	return p.parseBinaryLevelMany(p.parseCoalesce, []TokenKind{T_LT, T_LTE, T_GT, T_GTE, T_IN})
}

func (p *Parser) parseBitOr() Expr  { return p.parseBinaryLevel(p.parseBitXor, T_BAR) }
func (p *Parser) parseBitXor() Expr { return p.parseBinaryLevel(p.parseBitAnd, T_BITXOR) }
func (p *Parser) parseBitAnd() Expr { return p.parseBinaryLevel(p.parseShift, T_BITAND) }
func (p *Parser) parseShift() Expr {
	return p.parseBinaryLevelMany(p.parseRange, []TokenKind{T_SHL, T_SHR})
}

// parseRange handles a .. b  and  a ..= b  (desugared to __range calls)
func (p *Parser) parseRange() Expr {
	left := p.parseAdd()
	for p.at(T_DOTDOT) || p.at(T_DOTDOTEQ) {
		opTok := p.next()
		incl := opTok.Kind == T_DOTDOTEQ
		right := p.parseAdd()
		fnName := "__range"
		if incl {
			fnName = "__range_incl"
		}
		fe := &VarExpr{Name: fnName}
		fe.Pos = opTok.Span
		call := &CallExpr{Fn: fe, Args: []Expr{left, right}}
		call.Pos = opTok.Span
		left = call
	}
	return left
}

func (p *Parser) parseAdd() Expr {
	return p.parseBinaryLevelMany(p.parseMul, []TokenKind{T_PLUS, T_MINUS})
}
func (p *Parser) parseMul() Expr {
	return p.parseBinaryLevelMany(p.parseUnary, []TokenKind{T_STAR, T_SLASH, T_PERCENT})
}

func (p *Parser) parseBinaryLevel(next func() Expr, ops ...TokenKind) Expr {
	return p.parseBinaryLevelMany(next, ops)
}

func (p *Parser) parseBinaryLevelMany(next func() Expr, ops []TokenKind) Expr {
	left := next()
	for {
		matched := false
		for _, op := range ops {
			if p.at(op) {
				if (op == T_STAR || op == T_BITAND) && p.pos > 0 && p.peek().Span.Line > p.toks[p.pos-1].Span.Line {
					continue
				}
				opTok := p.next()
				right := next()
				be := &BinaryExpr{Op: opTok.Lit, Left: left, Right: right}
				be.Pos = opTok.Span
				left = be
				matched = true
				break
			}
		}
		if !matched {
			break
		}
	}
	return left
}

func (p *Parser) parseUnary() Expr {
	t := p.peek()
	switch t.Kind {
	case T_MINUS, T_BANG, T_TILDE, T_STAR:
		p.enter()
		defer p.leave()
		p.next()
		e := p.parseUnary()
		ue := &UnaryExpr{Op: t.Lit, Expr: e}
		ue.Pos = t.Span
		return ue
	case T_BITAND:
		p.enter()
		defer p.leave()
		p.next()
		op := "&"
		if p.match(T_MUT) {
			op = "&mut"
		}
		e := p.parseUnary()
		ue := &UnaryExpr{Op: op, Expr: e}
		ue.Pos = t.Span
		return ue
	case T_RECEIVE:
		p.enter()
		defer p.leave()
		p.next()
		e := p.parseUnary()
		re := &RecvExpr{Ch: e}
		re.Pos = t.Span
		return re
	}
	return p.parsePow()
}

func (p *Parser) parsePow() Expr {
	left := p.parsePostfix()
	if p.at(T_STARSTAR) {
		opTok := p.next()
		right := p.parseUnary() // right-assoc, allow negative exponent
		be := &BinaryExpr{Op: "**", Left: left, Right: right}
		be.Pos = opTok.Span
		return be
	}
	return left
}

func (p *Parser) parsePostfix() Expr {
	e := p.parsePrimary()
	for {
		t := p.peek()
		switch t.Kind {
		case T_LPAREN:
			p.next()
			call := &CallExpr{Fn: e}
			call.Pos = t.Span
			if !p.at(T_RPAREN) {
				for {
					// named arg? IDENT ':' expr
					if p.at(T_IDENT) && p.peekAt(1).Kind == T_COLON {
						nameTok := p.next()
						p.next() // colon
						arg := p.parseExpression()
						call.Args = append(call.Args, arg)
						call.ArgNames = append(call.ArgNames, nameTok.Lit)
					} else {
						arg := p.parseExpression()
						call.Args = append(call.Args, arg)
						call.ArgNames = append(call.ArgNames, "")
					}
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
			e = call
		case T_LBRACK:
			p.next()
			// slice or index
			if p.at(T_COLON) {
				p.next()
				var hi Expr
				if !p.at(T_RBRACK) {
					hi = p.parseExpression()
				}
				p.expect(T_RBRACK, "']'")
				se := &SliceExpr{Obj: e, Lo: nil, Hi: hi}
				se.Pos = t.Span
				e = se
			} else {
				first := p.parseExpression()
				if p.match(T_COLON) {
					var hi Expr
					if !p.at(T_RBRACK) {
						hi = p.parseExpression()
					}
					p.expect(T_RBRACK, "']'")
					se := &SliceExpr{Obj: e, Lo: first, Hi: hi}
					se.Pos = t.Span
					e = se
				} else {
					p.expect(T_RBRACK, "']'")
					ie := &IndexExpr{Obj: e, Index: first}
					ie.Pos = t.Span
					e = ie
				}
			}
		case T_DOT:
			p.next()
			if p.at(T_INT) {
				idxTok := p.next()
				fe := &FieldExpr{Obj: e, Name: idxTok.Lit}
				fe.Pos = idxTok.Span
				e = fe
			} else if p.at(T_FLOAT) && strings.Contains(p.peek().Lit, ".") {
				// nested tuple index like t.0.1 lexed as float "0.1"
				ft := p.next()
				parts := strings.Split(ft.Lit, ".")
				for _, part := range parts {
					fe := &FieldExpr{Obj: e, Name: part}
					fe.Pos = ft.Span
					e = fe
				}
			} else {
				nameTok := p.expectFieldName()
				fe := &FieldExpr{Obj: e, Name: nameTok.Lit}
				fe.Pos = nameTok.Span
				e = fe
			}
		case T_OPTCHAIN:
			p.next()
			nameTok := p.expectFieldName()
			fe := &FieldExpr{Obj: e, Name: nameTok.Lit, Optional: true}
			fe.Pos = nameTok.Span
			e = fe
		case T_QUESTION:
			qTok := p.next()
			tp := &TryPropExpr{Expr: e}
			tp.Pos = qTok.Span
			e = tp
		case T_FLOAT:
			// tuple index like pair.0 lexed as float ".0"
			if strings.HasPrefix(p.peek().Lit, ".") {
				ft := p.next()
				fe := &FieldExpr{Obj: e, Name: strings.TrimPrefix(ft.Lit, ".")}
				fe.Pos = ft.Span
				e = fe
			} else {
				return e
			}
		default:
			return e
		}
	}
}

func (p *Parser) parsePrimary() Expr {
	t := p.peek()
	switch t.Kind {
	case T_INT:
		p.next()
		v, err := strconv.ParseInt(strings.ReplaceAll(t.Lit, "_", ""), 10, 64)
		if err != nil {
			// radix-prefixed literals: 0x.. 0b.. 0o..
			if strings.HasPrefix(t.Lit, "0x") || strings.HasPrefix(t.Lit, "0X") || strings.HasPrefix(t.Lit, "0b") || strings.HasPrefix(t.Lit, "0B") || strings.HasPrefix(t.Lit, "0o") || strings.HasPrefix(t.Lit, "0O") {
				v, err = strconv.ParseInt(strings.ReplaceAll(t.Lit, "_", ""), 0, 64)
			}
			if err != nil {
				p.fail(t, "invalid integer %q", t.Lit)
			}
		}
		il := &IntLit{Val: v}
		il.Pos = t.Span
		return il
	case T_FLOAT:
		p.next()
		v, err := strconv.ParseFloat(strings.ReplaceAll(t.Lit, "_", ""), 64)
		if err != nil {
			p.fail(t, "invalid float %q", t.Lit)
		}
		fl := &FloatLit{Val: v}
		fl.Pos = t.Span
		return fl
	case T_STRING:
		p.next()
		return p.buildStringExpr(t)
	case T_TRUE, T_FALSE:
		p.next()
		bl := &BoolLit{Val: t.Kind == T_TRUE}
		bl.Pos = t.Span
		return bl
	case T_NONE:
		p.next()
		nl := &NilLit{}
		nl.Pos = t.Span
		return nl
	case T_IDENT:
		// arrow lambda: x => expr
		if p.peekAt(1).Kind == T_FATARROW {
			nameTok := p.next()
			p.next() // =>
			bodyExpr := p.parseExpression()
			fe := &FnExpr{IsArrow: true, Params: []Param{{Name: nameTok.Lit, Pos: nameTok.Span}}}
			fe.Pos = nameTok.Span
			rs := &ReturnStmt{Value: bodyExpr}
			rs.Pos = bodyExpr.GetSpan()
			fe.Body = []Stmt{rs}
			return fe
		}
		p.next()
		ve := &VarExpr{Name: t.Lit}
		ve.Pos = t.Span
		return ve
	case T_LPAREN:
		// could be arrow lambda: (a, b) => expr — lookahead
		if fe, ok := p.tryArrowLambda(); ok {
			return fe
		}
		p.next()
		e := p.parseExpression()
		if p.match(T_COMMA) {
			elems := []Expr{e}
			if !p.at(T_RPAREN) {
				for {
					elems = append(elems, p.parseExpression())
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
			tl := &TupleLit{Elems: elems}
			tl.Pos = t.Span
			return tl
		}
		p.expect(T_RPAREN, "')'")
		return e
	case T_LBRACK:
		return p.parseListOrComprehension()
	case T_LBRACE:
		return p.parseDictLit()
	case T_FN:
		return p.parseFnExpr()
	case T_IF:
		return p.parseIfExpr()
	case T_MATCH:
		return p.parseMatchExpr()
	case T_SPAWN:
		p.next()
		se := &SpawnExpr{}
		se.Pos = t.Span
		se.Body = p.parseBlock()
		return se
	case T_CHAN_KW:
		// chan<T>(buffer?) / chan[T](buffer?) constructor -> __make_chan(buffer?)
		p.next()
		var chanElem *TypeExpr
		if p.match(T_LT) {
			chanElem = p.parseType()
			p.expectTypeClose()
		} else if p.match(T_LBRACK) {
			chanElem = p.parseType()
			p.expect(T_RBRACK, "']'")
		}
		p.expect(T_LPAREN, "'(' after chan")
		var args []Expr
		if !p.at(T_RPAREN) {
			for {
				args = append(args, p.parseExpression())
				if !p.match(T_COMMA) {
					break
				}
			}
		}
		p.expect(T_RPAREN, "')'")
		ve := &VarExpr{Name: "__make_chan"}
		ve.Pos = t.Span
		ce := &CallExpr{Fn: ve, Args: args, ChanElem: chanElem}
		ce.Pos = t.Span
		return ce
	case T_MINUS:
		// handled by unary, but just in case (pattern literals use own path)
		return p.parseUnary()
	}
	p.fail(t, "unexpected token %q", t.Lit)
	return nil
}

// tryArrowLambda checks for '(' params ')' '=>' starting at current '('.
// On success consumes and returns FnExpr; on failure leaves parser untouched.
func (p *Parser) tryArrowLambda() (Expr, bool) {
	// '(' ... matching ')' then '=>'
	if p.parenMatch == nil {
		// one linear pass: matching ')' index for every '(' (or -1)
		p.parenMatch = make([]int, len(p.toks))
		var stack []int
		for i, tk := range p.toks {
			p.parenMatch[i] = -1
			if tk.Kind == T_LPAREN {
				stack = append(stack, i)
			} else if tk.Kind == T_RPAREN && len(stack) > 0 {
				p.parenMatch[stack[len(stack)-1]] = i
				stack = stack[:len(stack)-1]
			}
		}
	}
	if p.pos >= len(p.toks) {
		return nil, false
	}
	i := p.parenMatch[p.pos]
	if i < 0 || i+1 >= len(p.toks) || p.toks[i+1].Kind != T_FATARROW {
		return nil, false
	}
	// parse as lambda
	startTok := p.peek()
	params := p.parseParams()
	if p.at(T_ARROW) {
		// (x) -> T => ...: parse and discard the return type
		p.next()
		_ = p.parseType()
	}
	p.expect(T_FATARROW, "'=>'")
	bodyExpr := p.parseExpression()
	fe := &FnExpr{IsArrow: true, Params: params}
	fe.Pos = startTok.Span
	rs := &ReturnStmt{Value: bodyExpr}
	rs.Pos = bodyExpr.GetSpan()
	fe.Body = []Stmt{rs}
	return fe, true
}

func (p *Parser) buildStringExpr(t Token) Expr {
	if !t.HasInterp {
		sl := &StringLit{Val: t.Lit}
		sl.Pos = t.Span
		return sl
	}
	// join parts with +
	var result Expr
	for _, part := range t.Parts {
		var piece Expr
		if part.IsExpr {
			// parse single expression from snippet
			expr := p.parseInterpSnippet(part)
			// wrap with __vanta_str(...)
			ve := &VarExpr{Name: "__vanta_str"}
			ve.Pos = part.Pos
			call := &CallExpr{Fn: ve, Args: []Expr{expr}}
			call.Pos = part.Pos
			piece = call
		} else {
			sl := &StringLit{Val: part.Text}
			sl.Pos = part.Pos
			piece = sl
		}
		if result == nil {
			result = piece
		} else {
			be := &BinaryExpr{Op: "+", Left: result, Right: piece}
			be.Pos = t.Span
			result = be
		}
	}
	if result == nil {
		sl := &StringLit{Val: ""}
		sl.Pos = t.Span
		return sl
	}
	return result
}

func (p *Parser) parseInterpSnippet(part StringInterpPart) Expr {
	toks, err := LexAll(part.Expr, p.file)
	if err != nil {
		p.fail(p.peek(), "bad interpolation: %v", err)
	}
	sub := &Parser{toks: toks, file: p.file}
	var e Expr
	func() {
		defer func() {
			if r := recover(); r != nil {
				if pe, ok := r.(parseError); ok {
					p.fail(p.peek(), "in string interpolation: %s", pe.msg)
				} else {
					panic(r)
				}
			}
		}()
		e = sub.parseExpression()
	}()
	// fix spans to outer line (approx: keep snippet line/col)
	return e
}

type compClause struct {
	Var    string
	VarPos Span
	Iter   Expr
	Guards []Expr
	Pos    Span
}

func (p *Parser) parseListOrComprehension() Expr {
	lb := p.next() // [
	// empty list
	if p.match(T_RBRACK) {
		ll := &ListLit{}
		ll.Pos = lb.Span
		return ll
	}
	first := p.parseExpression()
	if p.at(T_FOR) {
		// comprehension: [first for x in xs if ... for y in ... if ...]
		var clauses []compClause
		for p.at(T_FOR) {
			forTok := p.next()
			varTok := p.expect(T_IDENT, "comprehension variable")
			p.expect(T_IN, "'in'")
			iter := p.parseExpression()
			cl := compClause{Var: varTok.Lit, VarPos: varTok.Span, Iter: iter, Pos: forTok.Span}
			for p.at(T_IF) {
				p.next()
				g := p.parseExpression()
				cl.Guards = append(cl.Guards, g)
			}
			clauses = append(clauses, cl)
		}
		p.expect(T_RBRACK, "']' after comprehension")
		return desugarComprehension(first, clauses, lb.Span)
	}
	elems := []Expr{first}
	for p.match(T_COMMA) {
		if p.at(T_RBRACK) {
			break
		}
		elems = append(elems, p.parseExpression())
	}
	p.expect(T_RBRACK, "']'")
	ll := &ListLit{Elems: elems}
	ll.Pos = lb.Span
	return ll
}

func desugarComprehension(body Expr, clauses []compClause, span Span) Expr {
	// Build nested fors. Result var __acc_<line> unique-ish via span.
	accName := "__acc"
	// build innermost push statement
	pushCall := &CallExpr{
		Fn:   &FieldExpr{Obj: &VarExpr{Name: accName}, Name: "push"},
		Args: []Expr{body},
	}
	pushStmt := &ExprStmt{Expr: pushCall}

	var build func(idx int) []Stmt
	build = func(idx int) []Stmt {
		if idx >= len(clauses) {
			return []Stmt{pushStmt}
		}
		cl := clauses[idx]
		inner := build(idx + 1)
		bodyStmts := inner
		// guards wrap inner in ifs (reverse order irrelevant, all must hold)
		for gi := len(cl.Guards) - 1; gi >= 0; gi-- {
			ife := &IfExpr{Cond: cl.Guards[gi], Then: bodyStmts}
			es := &ExprStmt{Expr: ife}
			bodyStmts = []Stmt{es}
		}
		return []Stmt{&ForStmt{Var: cl.Var, VarPos: cl.VarPos, Iter: cl.Iter, Body: bodyStmts}}
	}
	LetStmtInst := &LetStmt{Name: accName, Mutable: true}
	letVal := &ListLit{}
	letVal.Pos = span
	LetStmtInst.Value = letVal
	LetStmtInst.Pos = span
	full := []Stmt{LetStmtInst}
	full = append(full, build(0)...)
	ret := &ReturnStmt{Value: &VarExpr{Name: accName}}
	ret.Pos = span
	full = append(full, ret)
	fe := &FnExpr{Body: full, IsArrow: false}
	fe.Pos = span
	call := &CallExpr{Fn: fe}
	call.Pos = span
	return call
}

func (p *Parser) parseDictLit() Expr {
	lb := p.next() // {
	dl := &DictLit{}
	dl.Pos = lb.Span
	if p.match(T_RBRACE) {
		return dl
	}
	for {
		k := p.parseExpression()
		p.expect(T_COLON, "':' in dict literal")
		v := p.parseExpression()
		dl.Keys = append(dl.Keys, k)
		dl.Values = append(dl.Values, v)
		if !p.match(T_COMMA) {
			break
		}
		if p.at(T_RBRACE) {
			break
		}
	}
	p.expect(T_RBRACE, "'}'")
	return dl
}

func (p *Parser) parseIfExpr() Expr {
	ifTok := p.next() // if
	ie := &IfExpr{}
	ie.Pos = ifTok.Span
	ie.Cond = p.parseExpression()
	ie.Then = p.parseBlock()
	if p.match(T_ELSE) {
		if p.at(T_IF) {
			nested := p.parseIfExpr()
			ie.Else = []Stmt{&ExprStmt{Expr: nested}}
		} else {
			ie.Else = p.parseBlock()
		}
	}
	return ie
}

func (p *Parser) parseMatchExpr() Expr {
	mt := p.next() // match
	me := &MatchExpr{}
	me.Pos = mt.Span
	me.Scr = p.parseExpression()
	p.expect(T_LBRACE, "'{'")
	for !p.at(T_RBRACE) && !p.at(T_EOF) {
		arm := p.parseMatchArm()
		me.Arms = append(me.Arms, arm)
		p.match(T_COMMA)
	}
	p.expect(T_RBRACE, "'}'")
	return me
}

func (p *Parser) parseMatchArm() MatchArm {
	arm := MatchArm{Pos: p.peek().Span}
	// patterns separated by |
	for {
		arm.Patterns = append(arm.Patterns, p.parsePattern())
		if !p.match(T_BAR) {
			break
		}
	}
	if p.match(T_IF) {
		arm.Guard = p.parseExpression()
	}
	p.expect(T_FATARROW, "'=>' in match arm")
	if p.at(T_LBRACE) {
		blk := p.parseBlock()
		be := &BlockExpr{Stmts: blk}
		be.Pos = arm.Pos
		arm.Body = be
	} else {
		arm.Body = p.parseExpression()
	}
	return arm
}

func (p *Parser) parsePattern() Pattern {
	p.enter()
	defer p.leave()
	t := p.peek()
	switch t.Kind {
	case T_INT:
		p.next()
		v, err := strconv.ParseInt(strings.ReplaceAll(t.Lit, "_", ""), 10, 64)
		if err != nil {
			p.fail(t, "invalid int pattern %q", t.Lit)
		}
		il := &IntLit{Val: v}
		il.Pos = t.Span
		pp := &PatLiteral{Value: il}
		pp.Pos = t.Span
		return pp
	case T_FLOAT:
		p.next()
		v, err := strconv.ParseFloat(strings.ReplaceAll(t.Lit, "_", ""), 64)
		if err != nil {
			p.fail(t, "invalid float pattern %q", t.Lit)
		}
		fl := &FloatLit{Val: v}
		fl.Pos = t.Span
		pp := &PatLiteral{Value: fl}
		pp.Pos = t.Span
		return pp
	case T_STRING:
		p.next()
		if t.HasInterp {
			p.fail(t, "interpolated strings not allowed in patterns")
		}
		sl := &StringLit{Val: t.Lit}
		sl.Pos = t.Span
		pp := &PatLiteral{Value: sl}
		pp.Pos = t.Span
		return pp
	case T_TRUE, T_FALSE:
		p.next()
		bl := &BoolLit{Val: t.Kind == T_TRUE}
		bl.Pos = t.Span
		pp := &PatLiteral{Value: bl}
		pp.Pos = t.Span
		return pp
	case T_NONE:
		p.next()
		nl := &NilLit{}
		nl.Pos = t.Span
		pp := &PatLiteral{Value: nl}
		pp.Pos = t.Span
		return pp
	case T_MINUS:
		p.next()
		inner := p.parsePatternLitNumber(t)
		return inner
	case T_LBRACK:
		p.next()
		pl := &PatList{}
		pl.Pos = t.Span
		if !p.at(T_RBRACK) {
			for {
				pl.Elems = append(pl.Elems, p.parsePattern())
				if !p.match(T_COMMA) {
					break
				}
				if p.at(T_RBRACK) {
					break
				}
			}
		}
		p.expect(T_RBRACK, "']'")
		return pl
	case T_LPAREN:
		p.next()
		inner := p.parsePattern()
		if p.match(T_COMMA) {
			elems := []Pattern{inner}
			if !p.at(T_RPAREN) {
				for {
					elems = append(elems, p.parsePattern())
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
			pt := &PatTuple{Elems: elems}
			pt.Pos = t.Span
			return pt
		}
		p.expect(T_RPAREN, "')'")
		return inner
	case T_IDENT:
		name := t.Lit
		p.next()
		if name == "_" {
			pw := &PatWildcard{}
			pw.Pos = t.Span
			return pw
		}
		// Some(x), Ok(x), Err(x), some(x)...
		if (name == "Some" || name == "Ok" || name == "Err" || name == "some" || name == "ok" || name == "err") && p.at(T_LPAREN) {
			p.next()
			inner := p.parsePattern()
			p.expect(T_RPAREN, "')'")
			switch strings.ToLower(name) {
			case "some":
				ps := &PatSome{Inner: inner}
				ps.Pos = t.Span
				return ps
			case "ok":
				po := &PatOk{Inner: inner}
				po.Pos = t.Span
				return po
			case "err":
				pe := &PatErr{Inner: inner}
				pe.Pos = t.Span
				return pe
			}
		}
		// Enum variant pattern: Enum.Variant or Enum.Variant(p1, p2)
		if p.at(T_DOT) {
			p.next() // '.'
			vTok := p.expect(T_IDENT, "enum variant name in pattern")
			pe := &PatEnum{EnumName: name, Variant: vTok.Lit}
			pe.Pos = t.Span
			if p.match(T_LPAREN) {
				if !p.at(T_RPAREN) {
					for {
						pe.Args = append(pe.Args, p.parsePattern())
						if !p.match(T_COMMA) {
							break
						}
						if p.at(T_RPAREN) {
							break
						}
					}
				}
				p.expect(T_RPAREN, "')'")
			}
			return pe
		}
		// Struct pattern: Name { f: pat, g } or Name(a, b) positional, or bare capitalized variant?
		if p.at(T_LBRACE) {
			p.next()
			ps := &PatStruct{Name: name}
			ps.Pos = t.Span
			if !p.at(T_RBRACE) {
				for {
					fTok := p.expect(T_IDENT, "field name in pattern")
					pf := PatField{Name: fTok.Lit}
					if p.match(T_COLON) {
						pf.Pat = p.parsePattern()
					} else {
						pf.Pat = &PatVar{Name: fTok.Lit}
						pf.Pat.(*PatVar).Pos = fTok.Span
					}
					ps.Fields = append(ps.Fields, pf)
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RBRACE) {
						break
					}
				}
			}
			p.expect(T_RBRACE, "'}'")
			return ps
		}
		if p.at(T_LPAREN) {
			// struct pattern Point(1, 2) positional or Point(x: 1, y: 2) named
			p.next()
			ps := &PatStruct{Name: name}
			ps.Pos = t.Span
			idx := 0
			if !p.at(T_RPAREN) {
				for {
					if p.at(T_IDENT) && p.peekAt(1).Kind == T_COLON {
						fTok := p.next()
						p.next() // colon
						pf := PatField{Name: fTok.Lit, Pat: p.parsePattern()}
						ps.Fields = append(ps.Fields, pf)
					} else {
						pf := PatField{Name: "__" + strconv.Itoa(idx), Pat: p.parsePattern()}
						ps.Fields = append(ps.Fields, pf)
					}
					idx++
					if !p.match(T_COMMA) {
						break
					}
					if p.at(T_RPAREN) {
						break
					}
				}
			}
			p.expect(T_RPAREN, "')'")
			return ps
		}
		// capitalized bare name could be enum-like variant? Treat as var binding if lowercase, else struct-less pattern matching by string name of value? Keep as PatVar.
		pv := &PatVar{Name: name}
		pv.Pos = t.Span
		return pv
	}
	p.fail(t, "expected pattern, found %q", t.Lit)
	return nil
}

func (p *Parser) memoHasFnAfterArgs() bool {
	i := p.pos + 1 // points at '('
	if i >= len(p.toks) || p.toks[i].Kind != T_LPAREN {
		return false
	}
	depth := 0
	for i < len(p.toks) {
		switch p.toks[i].Kind {
		case T_LPAREN:
			depth++
		case T_RPAREN:
			depth--
			if depth == 0 {
				return i+1 < len(p.toks) && p.toks[i+1].Kind == T_FN
			}
		case T_EOF:
			return false
		}
		i++
	}
	return false
}

func (p *Parser) parseMemoArgs() (int, string) {
	limit := 0
	policy := ""
	p.expect(T_LPAREN, "'('")
	for !p.at(T_RPAREN) && !p.at(T_EOF) {
		keyTok := p.expect(T_IDENT, "memo option (lru, max, or arena)")
		switch keyTok.Lit {
		case "lru", "max":
			policy = "lru"
			if p.match(T_ASSIGN) || p.match(T_COLON) {
				numTok := p.expect(T_INT, "integer cache capacity")
				v, err := strconv.ParseInt(strings.ReplaceAll(numTok.Lit, "_", ""), 10, 64)
				if err != nil || v <= 0 {
					p.fail(numTok, "memo cache capacity must be a positive integer")
				}
				limit = int(v)
			}
		case "arena":
			policy = "arena"
			if p.match(T_ASSIGN) || p.match(T_COLON) {
				numTok := p.expect(T_INT, "integer cache capacity")
				v, err := strconv.ParseInt(strings.ReplaceAll(numTok.Lit, "_", ""), 10, 64)
				if err != nil || v <= 0 {
					p.fail(numTok, "memo arena capacity must be a positive integer")
				}
				limit = int(v)
			}
		default:
			p.fail(keyTok, "unknown memo policy %q (expected lru, max, or arena)", keyTok.Lit)
		}
		if !p.match(T_COMMA) {
			break
		}
	}
	p.expect(T_RPAREN, "')'")
	return limit, policy
}

func (p *Parser) parseAttribute() Stmt {
	atTok := p.next() // '@'
	nameTok := p.expect(T_IDENT, "attribute name after '@'")
	switch nameTok.Lit {
	case "memo":
		limit := 0
		policy := ""
		if p.at(T_LPAREN) {
			limit, policy = p.parseMemoArgs()
		}
		if p.at(T_CONST) {
			p.fail(p.peek(), "@memo cannot be combined with const")
		}
		if !p.at(T_FN) {
			p.fail(p.peek(), "@memo must precede a function declaration")
		}
		d := p.parseFnDecl()
		if fd, ok := d.(*FnDecl); ok {
			fd.Memo = true
			fd.MemoLimit = limit
			fd.MemoPolicy = policy
		}
		return d
	case "gpu":
		isPar := false
		if p.at(T_IDENT) && p.peek().Lit == "par" && p.peekAt(1).Kind == T_FOR {
			p.next()
			isPar = true
		}
		if !p.at(T_FOR) {
			p.fail(p.peek(), "@gpu must precede `par for` or `for`")
		}
		st := p.parseStatement()
		if fs, ok := st.(*ForStmt); ok {
			_ = isPar
			fs.Parallel = true
			fs.Gpu = true
		}
		return st
	case "link", "header", "include":
		p.expect(T_LPAREN, "'('")
		strTok := p.expect(T_STRING, "string literal argument")
		p.expect(T_RPAREN, "')'")
		s := &LinkDirectiveStmt{Kind: nameTok.Lit, Value: strTok.Lit}
		s.Pos = atTok.Span
		return s
	case "verified":
		var kinds []string
		if p.match(T_LPAREN) {
			for !p.at(T_RPAREN) {
				kt := p.expect(T_IDENT, "obligation kind (bounds, contract, overflow, shift)")
				switch kt.Lit {
				case "bounds", "contract", "overflow", "shift":
					kinds = append(kinds, kt.Lit)
				default:
					p.fail(kt, "unknown @verified kind %q (expected bounds, contract, overflow, or shift)", kt.Lit)
				}
				if !p.match(T_COMMA) {
					break
				}
			}
			p.expect(T_RPAREN, "')'")
			if len(kinds) == 0 {
				p.fail(nameTok, "@verified() needs at least one obligation kind; omit the parentheses for all kinds")
			}
		}
		st := p.parseStatement()
		fd, ok := st.(*FnDecl)
		if !ok {
			p.fail(nameTok, "@verified must precede a function declaration")
		}
		fd.Verified = true
		fd.VerifiedKinds = kinds
		return fd
	case "cname":
		p.expect(T_LPAREN, "'('")
		strTok := p.expect(T_STRING, "C symbol name string")
		p.expect(T_RPAREN, "')'")
		st := p.parseStatement()
		fd, ok := st.(*FnDecl)
		if !ok {
			p.fail(nameTok, "@cname must precede a function declaration")
		}
		fd.CName = strTok.Lit
		return fd
	default:
		p.fail(nameTok, "unknown attribute @%s", nameTok.Lit)
		return nil
	}
}

func (p *Parser) parsePatternLitNumber(minusTok Token) Pattern {
	t := p.peek()
	if t.Kind == T_INT {
		p.next()
		v, _ := strconv.ParseInt(strings.ReplaceAll(t.Lit, "_", ""), 10, 64)
		il := &IntLit{Val: -v}
		il.Pos = minusTok.Span
		pp := &PatLiteral{Value: il}
		pp.Pos = minusTok.Span
		return pp
	}
	if t.Kind == T_FLOAT {
		p.next()
		v, _ := strconv.ParseFloat(strings.ReplaceAll(t.Lit, "_", ""), 64)
		fl := &FloatLit{Val: -v}
		fl.Pos = minusTok.Span
		pp := &PatLiteral{Value: fl}
		pp.Pos = minusTok.Span
		return pp
	}
	p.fail(t, "expected number after '-' in pattern")
	return nil
}
