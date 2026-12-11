// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"strings"
)

type TokenKind int

const (
	T_EOF TokenKind = iota
	T_ILLEGAL
	T_IDENT
	T_INT
	T_FLOAT
	T_STRING
	// Keywords
	T_LET
	T_CONST
	T_FN
	T_RETURN
	T_IF
	T_ELSE
	T_WHILE
	T_FOR
	T_IN
	T_BREAK
	T_CONTINUE
	T_STRUCT
	T_ENUM
	T_INTERFACE
	T_DEFER
	T_YIELD
	T_EXTERN
	T_UNSAFE
	T_IMPL
	T_MATCH
	T_SPAWN
	T_TRY
	T_CATCH
	T_FINALLY
	T_THROW
	T_IMPORT
	T_AS
	T_TRUE
	T_FALSE
	T_NONE
	T_MUT
	T_CHAN_KW
	// symbols
	T_PLUS
	T_MINUS
	T_STAR
	T_SLASH
	T_PERCENT
	T_STARSTAR
	T_EQEQ
	T_NOTEQ
	T_LT
	T_GT
	T_LTE
	T_GTE
	T_ANDAND
	T_OROR
	T_BANG
	T_ASSIGN
	T_PLUSEQ
	T_MINUSEQ
	T_STAREQ
	T_SLASHEQ
	T_PERCENTEQ
	T_POWEQ
	T_DOT
	T_DOTDOT
	T_DOTDOTEQ
	T_COMMA
	T_SEMI
	T_COLON
	T_LPAREN
	T_RPAREN
	T_LBRACK
	T_RBRACK
	T_LBRACE
	T_RBRACE
	T_ARROW    // ->
	T_FATARROW // =>
	T_PIPE     // |>
	T_QUESTION
	T_BAR
	T_BITAND
	T_BITXOR
	T_SHL
	T_SHR
	T_TILDE
	T_ANDEQ
	T_OREQ
	T_XOREQ
	T_SHLEQ
	T_SHREQ
	T_COALESCE // ??
	T_OPTCHAIN // ?.
	T_RECEIVE  // <-
	T_AT       // @
	T_SINGLEQ_STRING_UNUSED
)

var Keywords = map[string]TokenKind{
	"let": T_LET, "const": T_CONST, "fn": T_FN, "return": T_RETURN,
	"if": T_IF, "else": T_ELSE, "while": T_WHILE, "for": T_FOR, "in": T_IN,
	"break": T_BREAK, "continue": T_CONTINUE, "struct": T_STRUCT, "enum": T_ENUM, "impl": T_IMPL, "interface": T_INTERFACE,
	"match": T_MATCH, "spawn": T_SPAWN, "try": T_TRY, "catch": T_CATCH,
	"finally": T_FINALLY, "defer": T_DEFER, "yield": T_YIELD, "extern": T_EXTERN, "unsafe": T_UNSAFE, "throw": T_THROW, "import": T_IMPORT, "as": T_AS,
	"true": T_TRUE, "false": T_FALSE, "none": T_NONE, "mut": T_MUT,
	"chan": T_CHAN_KW,
}

// StringInterpPart is one segment of an interpolated string.
type StringInterpPart struct {
	Text   string // literal text (when IsExpr=false)
	Expr   string // source of interpolation expr
	IsExpr bool
	Pos    Span
}

type Token struct {
	Kind      TokenKind
	Lit       string
	Span      Span
	Parts     []StringInterpPart // for T_STRING when interpolation present
	HasInterp bool
}

func (t Token) String() string {
	return fmt.Sprintf("%d(%q)", t.Kind, t.Lit)
}

type Lexer struct {
	src     string
	file    string
	pos     int // byte offset
	line    int
	linePos int // byte offset of line start
	// previous-token state, used to lex tuple indices (`t.0.1`) as integers
	prevKind     TokenKind
	prevTupleIdx bool // previous token was an integer tuple index (`.0`)
}

func NewLexer(src, file string) *Lexer {
	return &Lexer{src: src, file: file, line: 1}
}

func (l *Lexer) span() Span {
	col := l.pos - l.linePos + 1
	return Span{File: l.file, Line: l.line, Col: col, EndLine: l.line, EndCol: col + 1}
}

func (l *Lexer) eof() bool { return l.pos >= len(l.src) }

func (l *Lexer) peek() byte {
	if l.eof() {
		return 0
	}
	return l.src[l.pos]
}

func (l *Lexer) peekAt(n int) byte {
	if l.pos+n >= len(l.src) {
		return 0
	}
	return l.src[l.pos+n]
}

func (l *Lexer) advance() byte {
	c := l.peek()
	if c == '\n' {
		l.line++
		l.pos++
		l.linePos = l.pos
		return c
	}
	l.pos++
	return c
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return 0
}

func IsAlpha(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func IsAlnum(c byte) bool { return IsAlpha(c) || isDigit(c) }

func (l *Lexer) skipWhitespaceAndComments() {
	for !l.eof() {
		c := l.peek()
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			l.advance()
			continue
		}
		if c == '/' && l.peekAt(1) == '/' {
			for !l.eof() && l.peek() != '\n' {
				l.advance()
			}
			continue
		}
		if c == '/' && l.peekAt(1) == '*' {
			l.advance()
			l.advance()
			depth := 1
			for !l.eof() && depth > 0 {
				if l.peek() == '*' && l.peekAt(1) == '/' {
					l.advance()
					l.advance()
					depth--
				} else if l.peek() == '/' && l.peekAt(1) == '*' {
					l.advance()
					l.advance()
					depth++
				} else {
					l.advance()
				}
			}
			continue
		}
		break
	}
}

// NextToken returns the next token, tracking the previous token kind so that
// digits following a member-access dot lex as an integer tuple index.
func (l *Lexer) NextToken() Token {
	t := l.nextToken()
	l.prevTupleIdx = t.Kind == T_INT && (l.prevKind == T_DOT || l.prevKind == T_OPTCHAIN)
	l.prevKind = t.Kind
	return t
}

// endsValue reports whether the previous token can end an expression that a
// following `.N` would index as a tuple (so `.N` is not a leading-dot float).
func (l *Lexer) endsValue() bool {
	switch l.prevKind {
	case T_IDENT, T_RPAREN, T_RBRACK:
		return true
	case T_INT:
		return l.prevTupleIdx
	}
	return false
}

func (l *Lexer) nextToken() Token {
	l.skipWhitespaceAndComments()
	st := l.span()
	if l.eof() {
		return Token{Kind: T_EOF, Span: st}
	}
	c := l.peek()

	// Tuple index after a member-access dot: `t.0`, `t.0.1` (never a float)
	if isDigit(c) && (l.prevKind == T_DOT || l.prevKind == T_OPTCHAIN) {
		start := l.pos
		for !l.eof() && isDigit(l.peek()) {
			l.advance()
		}
		return Token{Kind: T_INT, Lit: l.src[start:l.pos], Span: st}
	}
	// Numbers (a `.N` directly after a value is a tuple index, lexed as '.' + int)
	if isDigit(c) || (c == '.' && isDigit(l.peekAt(1)) && !l.endsValue()) {
		return l.scanNumber(st)
	}
	// Identifiers / Keywords
	if IsAlpha(c) {
		start := l.pos
		for !l.eof() && IsAlnum(l.peek()) {
			l.advance()
		}
		lit := l.src[start:l.pos]
		if kw, ok := Keywords[lit]; ok {
			return Token{Kind: kw, Lit: lit, Span: st}
		}
		return Token{Kind: T_IDENT, Lit: lit, Span: st}
	}
	// Strings
	if c == '"' {
		return l.scanString(st)
	}
	if c == '`' {
		return l.scanRawString(st)
	}

	// Operators / punctuation
	l.advance()
	mk := func(k TokenKind, lit string) Token { return Token{Kind: k, Lit: lit, Span: st} }
	switch c {
	case '+':
		if l.peek() == '=' {
			l.advance()
			return mk(T_PLUSEQ, "+=")
		}
		return mk(T_PLUS, "+")
	case '-':
		if l.peek() == '>' {
			l.advance()
			return mk(T_ARROW, "->")
		}
		if l.peek() == '=' {
			l.advance()
			return mk(T_MINUSEQ, "-=")
		}
		return mk(T_MINUS, "-")
	case '*':
		if l.peek() == '*' {
			l.advance()
			if l.peek() == '=' {
				l.advance()
				return mk(T_POWEQ, "**=")
			}
			return mk(T_STARSTAR, "**")
		}
		if l.peek() == '=' {
			l.advance()
			return mk(T_STAREQ, "*=")
		}
		return mk(T_STAR, "*")
	case '/':
		if l.peek() == '=' {
			l.advance()
			return mk(T_SLASHEQ, "/=")
		}
		return mk(T_SLASH, "/")
	case '%':
		if l.peek() == '=' {
			l.advance()
			return mk(T_PERCENTEQ, "%=")
		}
		return mk(T_PERCENT, "%")
	case '=':
		if l.peek() == '=' {
			l.advance()
			return mk(T_EQEQ, "==")
		}
		if l.peek() == '>' {
			l.advance()
			return mk(T_FATARROW, "=>")
		}
		return mk(T_ASSIGN, "=")
	case '!':
		if l.peek() == '=' {
			l.advance()
			return mk(T_NOTEQ, "!=")
		}
		return mk(T_BANG, "!")
	case '<':
		if l.peek() == '=' {
			l.advance()
			return mk(T_LTE, "<=")
		}
		if l.peek() == '-' {
			l.advance()
			return mk(T_RECEIVE, "<-")
		}
		if l.peek() == '<' {
			l.advance()
			if l.peek() == '=' {
				l.advance()
				return mk(T_SHLEQ, "<<=")
			}
			return mk(T_SHL, "<<")
		}
		return mk(T_LT, "<")
	case '>':
		if l.peek() == '=' {
			l.advance()
			return mk(T_GTE, ">=")
		}
		if l.peek() == '>' {
			l.advance()
			if l.peek() == '=' {
				l.advance()
				return mk(T_SHREQ, ">>=")
			}
			return mk(T_SHR, ">>")
		}
		return mk(T_GT, ">")
	case '&':
		if l.peek() == '&' {
			l.advance()
			return mk(T_ANDAND, "&&")
		}
		if l.peek() == '=' {
			l.advance()
			return mk(T_ANDEQ, "&=")
		}
		return mk(T_BITAND, "&")
	case '|':
		if l.peek() == '|' {
			l.advance()
			return mk(T_OROR, "||")
		}
		if l.peek() == '>' {
			l.advance()
			return mk(T_PIPE, "|>")
		}
		if l.peek() == '=' {
			l.advance()
			return mk(T_OREQ, "|=")
		}
		return mk(T_BAR, "|")
	case '^':
		if l.peek() == '=' {
			l.advance()
			return mk(T_XOREQ, "^=")
		}
		return mk(T_BITXOR, "^")
	case '~':
		return mk(T_TILDE, "~")
	case '?':
		if l.peek() == '?' {
			l.advance()
			return mk(T_COALESCE, "??")
		}
		if l.peek() == '.' {
			l.advance()
			return mk(T_OPTCHAIN, "?.")
		}
		return mk(T_QUESTION, "?")
	case '.':
		if l.peek() == '.' {
			l.advance()
			if l.peek() == '=' {
				l.advance()
				return mk(T_DOTDOTEQ, "..=")
			}
			return mk(T_DOTDOT, "..")
		}
		return mk(T_DOT, ".")
	case ',':
		return mk(T_COMMA, ",")
	case '@':
		return mk(T_AT, "@")
	case ';':
		return mk(T_SEMI, ";")
	case ':':
		return mk(T_COLON, ":")
	case '(':
		return mk(T_LPAREN, "(")
	case ')':
		return mk(T_RPAREN, ")")
	case '[':
		return mk(T_LBRACK, "[")
	case ']':
		return mk(T_RBRACK, "]")
	case '{':
		return mk(T_LBRACE, "{")
	case '}':
		return mk(T_RBRACE, "}")
	}
	return Token{Kind: T_ILLEGAL, Lit: string(c), Span: st}
}

func (l *Lexer) scanNumber(st Span) Token {
	start := l.pos
	// radix-prefixed integers: 0x.. 0b.. 0o..
	if l.peek() == '0' && (l.peekAt(1) == 'x' || l.peekAt(1) == 'X' || l.peekAt(1) == 'b' || l.peekAt(1) == 'B' || l.peekAt(1) == 'o' || l.peekAt(1) == 'O') {
		l.advance()
		l.advance()
		for !l.eof() {
			c := l.peek()
			if isDigit(c) || c == '_' || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
				l.advance()
				continue
			}
			break
		}
		return Token{Kind: T_INT, Lit: l.src[start:l.pos], Span: st}
	}
	isFloat := false
	for !l.eof() {
		c := l.peek()
		if isDigit(c) || c == '_' {
			l.advance()
			continue
		}
		if c == '.' && l.peekAt(1) != '.' {
			// could be float; check next is digit or we're at start with leading '.'
			if isDigit(l.peekAt(1)) {
				isFloat = true
				l.advance()
				continue
			}
			break
		}
		if c == 'e' || c == 'E' {
			isFloat = true
			l.advance()
			if l.peek() == '+' || l.peek() == '-' {
				l.advance()
			}
			continue
		}
		break
	}
	lit := l.src[start:l.pos]
	if isFloat {
		return Token{Kind: T_FLOAT, Lit: lit, Span: st}
	}
	return Token{Kind: T_INT, Lit: lit, Span: st}
}

func (l *Lexer) scanString(st Span) Token {
	// assume peek == '"'
	l.advance() // opening quote
	var parts []StringInterpPart
	var sb strings.Builder
	hasInterp := false
	for !l.eof() {
		c := l.peek()
		if c == '"' {
			l.advance()
			break
		}
		if c == '\n' {
			// unterminated on line; treat as end
			break
		}
		if c == '\\' {
			l.advance()
			if l.eof() {
				break
			}
			e := l.advance()
			switch e {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			case '\\':
				sb.WriteByte('\\')
			case '"':
				sb.WriteByte('"')
			case '\'':
				sb.WriteByte('\'')
			case '$':
				sb.WriteByte('$')
			case 'x':
				// hex byte escape \xNN
				hi, lo := 0, 0
				if l.peek() != 0 {
					hi = hexVal(l.advance())
				}
				if l.peek() != 0 {
					lo = hexVal(l.advance())
				}
				sb.WriteByte(byte(hi<<4 | lo))
			case '0':
				sb.WriteByte(0)
			default:
				sb.WriteByte(e)
			}
			continue
		}
		if c == '$' && l.peekAt(1) == '{' {
			hasInterp = true
			if sb.Len() > 0 {
				parts = append(parts, StringInterpPart{Text: sb.String(), Pos: st})
				sb.Reset()
			}
			exprStart := l.span()
			l.advance() // $
			l.advance() // {
			depth := 1
			exprStartPos := l.pos
			for !l.eof() && depth > 0 {
				ch := l.peek()
				if ch == '{' {
					depth++
					l.advance()
				} else if ch == '}' {
					depth--
					if depth == 0 {
						exprSrc := l.src[exprStartPos:l.pos]
						parts = append(parts, StringInterpPart{Expr: exprSrc, IsExpr: true, Pos: exprStart})
						l.advance() // }
						break
					}
					l.advance()
				} else if ch == '"' {
					// skip nested string
					l.advance()
					for !l.eof() && l.peek() != '"' {
						if l.peek() == '\\' {
							l.advance()
						}
						l.advance()
					}
					if !l.eof() {
						l.advance()
					}
				} else {
					l.advance()
				}
			}
			continue
		}
		sb.WriteByte(l.advance())
	}
	if sb.Len() > 0 || !hasInterp {
		parts = append(parts, StringInterpPart{Text: sb.String(), Pos: st})
	}
	tok := Token{Kind: T_STRING, Span: st, Parts: parts, HasInterp: hasInterp}
	if !hasInterp {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		tok.Lit = b.String()
	}
	return tok
}

func (l *Lexer) scanRawString(st Span) Token {
	l.advance() // `
	var sb strings.Builder
	for !l.eof() && l.peek() != '`' {
		sb.WriteByte(l.advance())
	}
	if !l.eof() {
		l.advance()
	}
	return Token{Kind: T_STRING, Lit: sb.String(), Span: st, Parts: []StringInterpPart{{Text: sb.String(), Pos: st}}}
}

// LexAll tokenizes whole source (used by tests / REPL).
func LexAll(src, file string) ([]Token, error) {
	lx := NewLexer(src, file)
	var toks []Token
	for {
		t := lx.NextToken()
		if t.Kind == T_ILLEGAL {
			return nil, fmt.Errorf("%s: illegal character %q", t.Span.String(), t.Lit)
		}
		toks = append(toks, t)
		if t.Kind == T_EOF {
			break
		}
	}
	return toks, nil
}
