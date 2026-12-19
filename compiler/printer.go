// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"math"
	"strconv"
	"strings"
)

// AST pretty-printer backing `vanta fmt`. Desugared forms (ranges,
// interpolation, comprehensions) are reconstructed where recognizable;
// everything else prints in canonical form. Formatted output must re-parse
// to an equivalent program (verified by tests).

type sourceComment struct {
	Text     string
	Line     int
	Col      int
	EndLine  int
	EndCol   int
	InInterp bool
	IsLine   bool
}

type braceSpan struct {
	openLine  int
	openCol   int
	closeLine int
	closeCol  int
}

type Printer struct {
	Sb         strings.Builder
	depth      int
	comments   []sourceComment
	cidx       int
	braces     []braceSpan
	usedBrace  []bool
	maxBoundL  int
	maxBoundC  int
	lastCloseL int
	lastCloseC int
	hasClosed  bool
}

func FormatProgram(prog []Stmt) string {
	p := &Printer{}
	p.stmtSeq(prog, 0, 0)
	return p.Sb.String()
}

// FormatSource formats Vanta source code while preserving all comments.
func FormatSource(src, file string) (string, error) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return "", err
	}
	comments, braces := scanCommentsAndBraces(src)
	if len(comments) == 0 {
		return FormatProgram(prog), nil
	}
	p := &Printer{
		comments:  comments,
		braces:    braces,
		usedBrace: make([]bool, len(braces)),
	}
	p.stmtSeq(prog, math.MaxInt, math.MaxInt)
	out := p.Sb.String()
	outComments := ExtractComments(out)
	if CommentsPreserved(comments, outComments) {
		if _, err := ParseSource(out, file); err == nil {
			return out, nil
		}
	}
	// Fallback: normalize line indentation while keeping all lines and comments intact.
	fb := formatPreservingLines(src)
	if _, err := ParseSource(fb, file); err == nil && CommentsPreserved(comments, ExtractComments(fb)) {
		return fb, nil
	}
	if !strings.HasSuffix(src, "\n") && src != "" {
		return src + "\n", nil
	}
	return src, nil
}

func ExtractComments(src string) []sourceComment {
	c, _ := scanCommentsAndBraces(src)
	return c
}

func scanBlockCloses(src string) []braceSpan {
	_, b := scanCommentsAndBraces(src)
	return b
}

func CommentsPreserved(orig, out []sourceComment) bool {
	if len(orig) != len(out) {
		return false
	}
	for i := range orig {
		if orig[i].Text != out[i].Text {
			return false
		}
	}
	return true
}

func scanCommentsAndBraces(src string) ([]sourceComment, []braceSpan) {
	var comments []sourceComment
	var braces []braceSpan
	var braceStack []int
	n := len(src)
	i := 0
	line := 1
	lineStart := 0

	colAt := func(pos int) int { return pos - lineStart + 1 }
	adv := func(count int) {
		for k := 0; k < count && i < n; k++ {
			if src[i] == '\n' {
				line++
				i++
				lineStart = i
			} else {
				i++
			}
		}
	}
	scanLineComment := func(inInterp bool) {
		start := i
		sL, sC := line, colAt(i)
		adv(2)
		for i < n && src[i] != '\n' {
			adv(1)
		}
		comments = append(comments, sourceComment{
			Text:     src[start:i],
			Line:     sL,
			Col:      sC,
			EndLine:  line,
			EndCol:   colAt(i),
			InInterp: inInterp,
			IsLine:   true,
		})
	}
	scanBlockComment := func(inInterp bool) {
		start := i
		sL, sC := line, colAt(i)
		adv(2)
		depth := 1
		for i < n && depth > 0 {
			if i+1 < n && src[i] == '*' && src[i+1] == '/' {
				adv(2)
				depth--
			} else if i+1 < n && src[i] == '/' && src[i+1] == '*' {
				adv(2)
				depth++
			} else {
				adv(1)
			}
		}
		comments = append(comments, sourceComment{
			Text:     src[start:i],
			Line:     sL,
			Col:      sC,
			EndLine:  line,
			EndCol:   colAt(i),
			InInterp: inInterp,
			IsLine:   false,
		})
	}
	scanRawString := func() {
		adv(1)
		for i < n && src[i] != '`' {
			adv(1)
		}
		if i < n {
			adv(1)
		}
	}
	var scanString func()
	scanString = func() {
		adv(1) // "
		for i < n {
			c := src[i]
			if c == '"' {
				adv(1)
				return
			}
			if c == '\n' {
				return
			}
			if c == '\\' {
				adv(1)
				if i < n {
					adv(1)
				}
				continue
			}
			if c == '$' && i+1 < n && src[i+1] == '{' {
				adv(2)
				depth := 1
				for i < n && depth > 0 {
					ic := src[i]
					if ic == '{' {
						depth++
						adv(1)
					} else if ic == '}' {
						depth--
						adv(1)
					} else if ic == '"' {
						scanString()
					} else if ic == '`' {
						scanRawString()
					} else if ic == '/' && i+1 < n && src[i+1] == '*' {
						scanBlockComment(true)
					} else if ic == '/' && i+1 < n && src[i+1] == '/' {
						scanLineComment(true)
					} else {
						adv(1)
					}
				}
				continue
			}
			adv(1)
		}
	}

	for i < n {
		c := src[i]
		if c == '/' && i+1 < n && src[i+1] == '/' {
			scanLineComment(false)
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			scanBlockComment(false)
			continue
		}
		if c == '"' {
			scanString()
			continue
		}
		if c == '`' {
			scanRawString()
			continue
		}
		if c == '{' {
			slot := len(braces)
			braces = append(braces, braceSpan{openLine: line, openCol: colAt(i)})
			braceStack = append(braceStack, slot)
			adv(1)
			continue
		}
		if c == '}' {
			if len(braceStack) > 0 {
				slot := braceStack[len(braceStack)-1]
				braceStack = braceStack[:len(braceStack)-1]
				braces[slot].closeLine = line
				braces[slot].closeCol = colAt(i)
			}
			adv(1)
			continue
		}
		adv(1)
	}
	return comments, braces
}

func formatPreservingLines(src string) string {
	lines := strings.Split(src, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var out strings.Builder
	depth := 0
	inRaw := false
	blockCommentDepth := 0
	for _, raw := range lines {
		if inRaw || blockCommentDepth > 0 {
			out.WriteString(raw + "\n")
		} else {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				out.WriteString("\n")
				continue
			}
			leadingClose := 0
			for k := 0; k < len(trimmed) && trimmed[k] == '}'; k++ {
				leadingClose++
			}
			curDepth := depth - leadingClose
			if curDepth < 0 {
				curDepth = 0
			}
			out.WriteString(strings.Repeat("    ", curDepth) + trimmed + "\n")
		}
		// Update multi-line state & brace depth outside strings/comments for this line.
		inStr := false
		for i := 0; i < len(raw); i++ {
			c := raw[i]
			if inRaw {
				if c == '`' {
					inRaw = false
				}
				continue
			}
			if blockCommentDepth > 0 {
				if i+1 < len(raw) && c == '*' && raw[i+1] == '/' {
					blockCommentDepth--
					i++
				} else if i+1 < len(raw) && c == '/' && raw[i+1] == '*' {
					blockCommentDepth++
					i++
				}
				continue
			}
			if inStr {
				if c == '\\' {
					i++
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			if i+1 < len(raw) && c == '/' && raw[i+1] == '/' {
				break
			}
			if i+1 < len(raw) && c == '/' && raw[i+1] == '*' {
				blockCommentDepth = 1
				i++
				continue
			}
			switch c {
			case '"':
				inStr = true
			case '`':
				inRaw = true
			case '{':
				depth++
			case '}':
				if depth > 0 {
					depth--
				}
			}
		}
	}
	return out.String()
}

func posBefore(l1, c1, l2, c2 int) bool {
	if l1 != l2 {
		return l1 < l2
	}
	return c1 < c2
}

func posAtOrAfter(l1, c1, l2, c2 int) bool {
	if l1 != l2 {
		return l1 > l2
	}
	return c1 >= c2
}

func (p *Printer) hasComments() bool {
	return len(p.comments) > 0
}

func (p *Printer) emitCommentsBefore(line, col int) {
	if line <= 0 || p.cidx >= len(p.comments) {
		return
	}
	for p.cidx < len(p.comments) {
		c := p.comments[p.cidx]
		if c.EndLine > line || (c.EndLine == line && (c.EndCol > col || c.InInterp)) {
			break
		}
		p.line(c.Text)
		p.cidx++
	}
}

func (p *Printer) flushInlineComments(line, minCol int) {
	if line <= 0 || p.cidx >= len(p.comments) {
		return
	}
	var inline []sourceComment
	for p.cidx < len(p.comments) {
		c := p.comments[p.cidx]
		if c.Line != line {
			break
		}
		if minCol > 0 && c.Col <= minCol {
			break
		}
		inline = append(inline, c)
		p.cidx++
	}
	if len(inline) == 0 {
		return
	}
	p.removeLastNewline()
	for _, c := range inline {
		p.Sb.WriteString(" " + c.Text)
	}
	p.Sb.WriteString("\n")
}

func (p *Printer) claimBrace(minL, minC, maxL, maxC int) (braceSpan, bool) {
	if len(p.braces) == 0 || minL <= 0 {
		return braceSpan{}, false
	}
	for i := range p.braces {
		if p.usedBrace[i] {
			continue
		}
		b := p.braces[i]
		if !posAtOrAfter(b.openLine, b.openCol, minL, minC) {
			continue
		}
		if maxL > 0 && !posBefore(b.openLine, b.openCol, maxL, maxC) {
			return braceSpan{}, false
		}
		if b.closeLine == 0 {
			return braceSpan{}, false
		}
		p.usedBrace[i] = true
		return b, true
	}
	return braceSpan{}, false
}

func (p *Printer) hasCommentBetween(minL, minC, maxL, maxC int) bool {
	if p.cidx >= len(p.comments) || minL <= 0 || maxL <= 0 {
		return false
	}
	for i := p.cidx; i < len(p.comments); i++ {
		c := p.comments[i]
		if !posAtOrAfter(c.Line, c.Col, minL, minC) {
			continue
		}
		return posBefore(c.Line, c.Col, maxL, maxC)
	}
	return false
}

func (p *Printer) stmtSeq(stmts []Stmt, endL, endC int) {
	savedMaxL, savedMaxC := p.maxBoundL, p.maxBoundC
	defer func() {
		p.maxBoundL, p.maxBoundC = savedMaxL, savedMaxC
	}()
	for i, st := range stmts {
		nextL, nextC := endL, endC
		if i+1 < len(stmts) {
			np := stmts[i+1].GetSpan()
			if np.Line > 0 {
				nextL, nextC = np.Line, np.Col
			}
		}
		p.maxBoundL, p.maxBoundC = nextL, nextC
		pos := st.GetSpan()
		p.emitCommentsBefore(pos.Line, pos.Col)
		p.hasClosed = false
		p.Stmt(st)
		endStmtLine := pos.Line
		minInlineCol := 0
		if p.hasClosed && p.lastCloseL >= endStmtLine {
			endStmtLine = p.lastCloseL
			minInlineCol = p.lastCloseC
		}
		p.flushInlineComments(endStmtLine, minInlineCol)
		if nextL > 0 {
			p.emitCommentsBefore(nextL, nextC)
		}
	}
	if endL > 0 {
		p.emitCommentsBefore(endL, endC)
	}
}

func (p *Printer) indent() string { return strings.Repeat("    ", p.depth) }
func (p *Printer) line(s string) {
	p.Sb.WriteString(p.indent() + s + "\n")
}

func (p *Printer) block(stmts []Stmt) {
	p.blockWithClose(stmts, 0, 0)
}

func (p *Printer) blockWithClose(stmts []Stmt, closeL, closeC int) {
	p.Sb.WriteString("{\n")
	p.depth++
	p.stmtSeq(stmts, closeL, closeC)
	p.depth--
	p.Sb.WriteString(p.indent() + "}")
	if closeL > 0 {
		p.lastCloseL = closeL
		p.lastCloseC = closeC
		p.hasClosed = true
	}
}

func (p *Printer) blockAt(stmts []Stmt, minL, minC int) {
	maxL, maxC := p.maxBoundL, p.maxBoundC
	if len(stmts) > 0 {
		if fp := stmts[0].GetSpan(); fp.Line > 0 {
			maxL, maxC = fp.Line, fp.Col
		}
	}
	b, ok := p.claimBrace(minL, minC, maxL, maxC)
	if ok {
		p.blockWithClose(stmts, b.closeLine, b.closeCol)
	} else {
		p.blockWithClose(stmts, 0, 0)
	}
}

func (p *Printer) Stmt(st Stmt) {
	switch d := st.(type) {
	case *ExprStmt:
		p.line(p.Expr(d.Expr, 0))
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
			s += " = " + p.Expr(d.Value, 0)
		}
		p.line(s)
	case *LetTupleStmt:
		kw := "let "
		if d.Mutable {
			kw = "let mut "
		}
		p.line(kw + "(" + strings.Join(d.Names, ", ") + ") = " + p.Expr(d.Value, 0))
	case *FnDecl:
		p.writeFnDecl(d)
	case *StructDecl:
		gen := genericStr(d.Generics)
		b, hasB := p.claimBrace(d.Pos.Line, d.Pos.Col, p.maxBoundL, p.maxBoundC)
		multiline := len(d.Fields) > 2 || (hasB && p.hasCommentBetween(b.openLine, b.openCol, b.closeLine, b.closeCol))
		if !multiline {
			parts := []string{}
			for _, f := range d.Fields {
				parts = append(parts, f.Name+": "+p.typeStr(f.Type))
			}
			p.line("struct " + d.Name + gen + " { " + strings.Join(parts, ", ") + " }")
		} else {
			p.Sb.WriteString(p.indent() + "struct " + d.Name + gen + " {\n")
			p.depth++
			for _, f := range d.Fields {
				p.emitCommentsBefore(f.Pos.Line, f.Pos.Col)
				p.line(f.Name + ": " + p.typeStr(f.Type) + ",")
				p.flushInlineComments(f.Pos.Line, 0)
			}
			if hasB {
				p.emitCommentsBefore(b.closeLine, b.closeCol)
			}
			p.depth--
			p.line("}")
		}
		if hasB {
			p.lastCloseL, p.lastCloseC, p.hasClosed = b.closeLine, b.closeCol, true
		}
	case *EnumDecl:
		gen := genericStr(d.Generics)
		b, hasB := p.claimBrace(d.Pos.Line, d.Pos.Col, p.maxBoundL, p.maxBoundC)
		p.Sb.WriteString(p.indent() + "enum " + d.Name + gen + " {\n")
		p.depth++
		for _, v := range d.Variants {
			p.emitCommentsBefore(v.Pos.Line, v.Pos.Col)
			if len(v.Fields) == 0 {
				p.line(v.Name + ",")
			} else {
				fts := make([]string, len(v.Fields))
				for i, ft := range v.Fields {
					fts[i] = p.typeStr(ft)
				}
				p.line(v.Name + "(" + strings.Join(fts, ", ") + "),")
			}
			p.flushInlineComments(v.Pos.Line, 0)
		}
		if hasB {
			p.emitCommentsBefore(b.closeLine, b.closeCol)
		}
		p.depth--
		p.line("}")
		if hasB {
			p.lastCloseL, p.lastCloseC, p.hasClosed = b.closeLine, b.closeCol, true
		}
	case *InterfaceDecl:
		b, hasB := p.claimBrace(d.Pos.Line, d.Pos.Col, p.maxBoundL, p.maxBoundC)
		p.Sb.WriteString(p.indent() + "interface " + d.Name + " {\n")
		p.depth++
		for _, m := range d.Methods {
			p.emitCommentsBefore(m.Pos.Line, m.Pos.Col)
			p.line(p.fnSignature(m))
			p.flushInlineComments(m.Pos.Line, 0)
		}
		if hasB {
			p.emitCommentsBefore(b.closeLine, b.closeCol)
		}
		p.depth--
		p.line("}")
		if hasB {
			p.lastCloseL, p.lastCloseC, p.hasClosed = b.closeLine, b.closeCol, true
		}
	case *ImplDecl:
		b, hasB := p.claimBrace(d.Pos.Line, d.Pos.Col, p.maxBoundL, p.maxBoundC)
		savedMaxL, savedMaxC := p.maxBoundL, p.maxBoundC
		if hasB {
			p.maxBoundL, p.maxBoundC = b.closeLine, b.closeCol
		}
		p.Sb.WriteString(p.indent() + "impl " + d.TypeName + genericStr(d.Generics) + " {\n")
		p.depth++
		for i, m := range d.Methods {
			nextL, nextC := p.maxBoundL, p.maxBoundC
			if i+1 < len(d.Methods) && d.Methods[i+1].Pos.Line > 0 {
				nextL, nextC = d.Methods[i+1].Pos.Line, d.Methods[i+1].Pos.Col
			}
			outerMaxL, outerMaxC := p.maxBoundL, p.maxBoundC
			p.maxBoundL, p.maxBoundC = nextL, nextC
			p.emitCommentsBefore(m.Pos.Line, m.Pos.Col)
			p.hasClosed = false
			p.writeFnDecl(m)
			endML, minMC := m.Pos.Line, 0
			if p.hasClosed && p.lastCloseL >= endML {
				endML, minMC = p.lastCloseL, p.lastCloseC
			}
			p.flushInlineComments(endML, minMC)
			if nextL > 0 {
				p.emitCommentsBefore(nextL, nextC)
			}
			p.maxBoundL, p.maxBoundC = outerMaxL, outerMaxC
		}
		if hasB {
			p.emitCommentsBefore(b.closeLine, b.closeCol)
		}
		p.depth--
		p.line("}")
		p.maxBoundL, p.maxBoundC = savedMaxL, savedMaxC
		if hasB {
			p.lastCloseL, p.lastCloseC, p.hasClosed = b.closeLine, b.closeCol, true
		}
	case *ImportStmt:
		s := "import " + strconv.Quote(d.Path)
		if d.Alias != "" {
			s += " as " + d.Alias
		}
		p.line(s)
	case *LinkDirectiveStmt:
		if d.Kind == "type" {
			p.line("extern type " + d.Value)
			break
		}
		p.line("@" + d.Kind + "(" + strconv.Quote(d.Value) + ")")
	case *ReturnStmt:
		if d.Value != nil {
			p.line("return " + p.Expr(d.Value, 0))
		} else {
			p.line("return")
		}
	case *WhileStmt:
		p.Sb.WriteString(p.indent() + "while " + p.Expr(d.Cond, 0) + " ")
		p.blockAt(d.Body, d.Pos.Line, d.Pos.Col)
		p.Sb.WriteString("\n")
	case *ForStmt:
		pfx := ""
		if d.Parallel {
			pfx = "par "
		}
		if d.Gpu {
			pfx = "@gpu " + pfx
		}
		loopVar, body := d.Var, d.Body
		// `for (a, b) in xs` parses as `for __for_tup_L_C in xs { let (a, b) = __for_tup_L_C ... }`;
		// print the source form back.
		if strings.HasPrefix(d.Var, "__for_tup_") && len(d.Body) > 0 {
			if lt, ok := d.Body[0].(*LetTupleStmt); ok {
				if ve, ok := lt.Value.(*VarExpr); ok && ve.Name == d.Var {
					loopVar, body = "("+strings.Join(lt.Names, ", ")+")", d.Body[1:]
				}
			}
		}
		p.Sb.WriteString(p.indent() + pfx + "for " + loopVar + " in " + p.Expr(d.Iter, 0) + " ")
		p.blockAt(body, d.Pos.Line, d.Pos.Col)
		p.Sb.WriteString("\n")
	case *BreakStmt:
		p.line("break")
	case *ContinueStmt:
		p.line("continue")
	case *UnsafeStmt:
		p.line("unsafe " + p.blockStrAt(d.Body, d.Pos.Line, d.Pos.Col))
	case *YieldStmt:
		p.line("yield " + p.Expr(d.Value, 0))
	case *DeferStmt:
		p.line("defer " + p.Expr(d.Expr, 0))
	case *ThrowStmt:
		p.line("throw " + p.Expr(d.Value, 0))
	case *TryStmt:
		p.Sb.WriteString(p.indent() + "try ")
		p.hasClosed = false
		p.blockAt(d.Body, d.Pos.Line, d.Pos.Col)
		p.Sb.WriteString("\n")
		nextL, nextC := d.Pos.Line, d.Pos.Col
		if p.hasClosed {
			p.flushInlineComments(p.lastCloseL, p.lastCloseC)
			nextL, nextC = p.lastCloseL, p.lastCloseC+1
		}
		if d.HasCatchClause() {
			p.Sb.WriteString(p.indent() + "catch " + d.CatchVar + " ")
			p.hasClosed = false
			p.blockAt(d.CatchBody, nextL, nextC)
			p.Sb.WriteString("\n")
			if p.hasClosed {
				if d.HasFinallyClause() {
					p.flushInlineComments(p.lastCloseL, p.lastCloseC)
				}
				nextL, nextC = p.lastCloseL, p.lastCloseC+1
			}
		}
		if d.HasFinallyClause() {
			p.Sb.WriteString(p.indent() + "finally ")
			p.hasClosed = false
			p.blockAt(d.Finally, nextL, nextC)
			p.Sb.WriteString("\n")
		}
	case *BlockStmt:
		p.Sb.WriteString(p.indent())
		p.blockAt(d.Stmts, d.Pos.Line, d.Pos.Col)
		p.Sb.WriteString("\n")
	}
	_ = st
}

func (p *Printer) writeFnDecl(d *FnDecl) {
	if d.Verified {
		if len(d.VerifiedKinds) > 0 {
			p.line("@verified(" + strings.Join(d.VerifiedKinds, ", ") + ")")
		} else {
			p.line("@verified")
		}
	}
	if d.CName != "" {
		p.line("@cname(" + strconv.Quote(d.CName) + ")")
	}
	pfx := ""
	if d.Const {
		pfx = "const "
	} else if d.Memo {
		if d.MemoLimit > 0 {
			p.line("@memo(lru=" + strconv.Itoa(d.MemoLimit) + ")")
		} else if d.MemoPolicy != "" {
			p.line("@memo(" + d.MemoPolicy + ")")
		} else {
			pfx = "memo "
		}
	} else if d.Extern {
		pfx = "extern "
	}
	p.line(pfx + p.FnHeader(d.Name, d.Generics, d.Params, d.RetType))
	if d.Extern && d.Body == nil {
		return
	}
	p.removeLastNewline()
	for _, req := range d.Requires {
		p.Sb.WriteString("\n" + p.indent() + "    requires " + p.Expr(req, 0))
	}
	for _, ens := range d.Ensures {
		p.Sb.WriteString("\n" + p.indent() + "    ensures " + p.Expr(ens, 0))
	}
	if len(d.Requires) > 0 || len(d.Ensures) > 0 {
		p.Sb.WriteString("\n" + p.indent())
	} else {
		p.Sb.WriteString(" ")
	}
	p.blockAt(d.Body, d.Pos.Line, d.Pos.Col)
	p.Sb.WriteString("\n")
}

func (p *Printer) removeLastNewline() {
	s := p.Sb.String()
	if strings.HasSuffix(s, "\n") {
		p.Sb.Reset()
		p.Sb.WriteString(s[:len(s)-1])
	}
}

func genericStr(gs []string) string {
	if len(gs) == 0 {
		return ""
	}
	return "<" + strings.Join(gs, ", ") + ">"
}

func (p *Printer) FnHeader(name string, generics []string, params []Param, ret *TypeExpr) string {
	s := "fn " + name + genericStr(generics) + "(" + p.paramsStr(params) + ")"
	if ret != nil {
		s += " -> " + p.typeStr(ret)
	}
	return s
}

func (p *Printer) fnSignature(d *FnDecl) string {
	return p.FnHeader(d.Name, d.Generics, d.Params, d.RetType)
}

func (p *Printer) paramsStr(params []Param) string {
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

func (p *Printer) typeStr(te *TypeExpr) string {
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
		name := te.Name
		if te.Qual != "" {
			name = te.Qual + "." + te.Name
		}
		if len(te.Args) > 0 {
			args := []string{}
			for _, a := range te.Args {
				args = append(args, p.typeStr(a))
			}
			return name + "<" + strings.Join(args, ", ") + ">"
		}
		return name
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
		case "||":
			return 3
		case "&&":
			return 4
		case "==", "!=":
			return 5
		case "<", "<=", ">", ">=", "in":
			return 6
		case "??":
			return 7 // tighter than comparison, looser than bitwise/arithmetic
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

func (p *Printer) Expr(e Expr, ctx int) string {
	s := p.exprInner(e)
	if exprPrec(e) < ctx {
		return "(" + s + ")"
	}
	return s
}

func (p *Printer) exprInner(e Expr) string {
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
			parts = append(parts, p.Expr(el, 0))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *TupleLit:
		parts := []string{}
		for _, el := range ex.Elems {
			parts = append(parts, p.Expr(el, 0))
		}
		if len(parts) == 1 {
			return "(" + parts[0] + ",)"
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case *TryPropExpr:
		return p.Expr(ex.Expr, 100) + "?"
	case *DictLit:
		p.claimBrace(ex.Pos.Line, ex.Pos.Col, p.maxBoundL, p.maxBoundC)
		parts := []string{}
		for i, k := range ex.Keys {
			parts = append(parts, p.Expr(k, 0)+": "+p.Expr(ex.Values[i], 0))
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
			return p.Expr(ex.Left, prec+1) + " " + ex.Op + " " + p.Expr(ex.Right, prec)
		}
		return p.Expr(ex.Left, prec) + " " + ex.Op + " " + p.Expr(ex.Right, prec+1)
	case *UnaryExpr:
		if ex.Op == "&mut" {
			return "&mut " + p.Expr(ex.Expr, 15)
		}
		return ex.Op + p.Expr(ex.Expr, 15)
	case *CallExpr:
		if ve, ok := ex.Fn.(*VarExpr); ok && len(ex.Args) == 2 {
			if ve.Name == "__range" {
				return p.Expr(ex.Args[0], 13) + ".." + p.Expr(ex.Args[1], 13)
			}
			if ve.Name == "__range_incl" {
				return p.Expr(ex.Args[0], 13) + "..=" + p.Expr(ex.Args[1], 13)
			}
		}
		if s, ok := p.comprehension(ex); ok {
			return s
		}
		if ve, ok := ex.Fn.(*VarExpr); ok && ve.Name == "__make_chan" {
			parts := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				parts[i] = p.Expr(a, 0)
			}
			if ex.ChanElem != nil {
				return "chan<" + p.typeStr(ex.ChanElem) + ">(" + strings.Join(parts, ", ") + ")"
			}
			return "chan(" + strings.Join(parts, ", ") + ")"
		}
		fn := p.Expr(ex.Fn, 15)
		parts := []string{}
		for i, a := range ex.Args {
			name := ""
			if i < len(ex.ArgNames) {
				name = ex.ArgNames[i]
			}
			if name != "" {
				parts = append(parts, name+": "+p.Expr(a, 0))
			} else {
				parts = append(parts, p.Expr(a, 0))
			}
		}
		return fn + "(" + strings.Join(parts, ", ") + ")"
	case *IndexExpr:
		return p.Expr(ex.Obj, 15) + "[" + p.Expr(ex.Index, 0) + "]"
	case *SliceExpr:
		lo, hi := "", ""
		if ex.Lo != nil {
			lo = p.Expr(ex.Lo, 0)
		}
		if ex.Hi != nil {
			hi = p.Expr(ex.Hi, 0)
		}
		return p.Expr(ex.Obj, 15) + "[" + lo + ":" + hi + "]"
	case *FieldExpr:
		if ex.Optional {
			return p.Expr(ex.Obj, 15) + "?." + ex.Name
		}
		return p.Expr(ex.Obj, 15) + "." + ex.Name
	case *AssignExpr:
		return p.Expr(ex.Target, 15) + " " + ex.Op + " " + p.Expr(ex.Value, 1)
	case *IfExpr:
		return p.ifExprStr(ex)
	case *BlockExpr:
		return p.blockStrAt(ex.Stmts, ex.Pos.Line, ex.Pos.Col)
	case *FnExpr:
		return p.fnExprStr(ex)
	case *MatchExpr:
		// Desugared match IIFEs (from parser? no—parser keeps MatchExpr;
		// VM desugar is compiler-only) print naturally.
		return p.matchStr(ex)
	case *SpawnExpr:
		return "spawn " + p.blockStrAt(ex.Body, ex.Pos.Line, ex.Pos.Col)
	case *RecvExpr:
		return "<-" + p.Expr(ex.Ch, 14)
	}
	return "nil"
}

func (p *Printer) ifExprStr(ex *IfExpr) string {
	s := "if " + p.Expr(ex.Cond, 0) + " " + p.blockStrAt(ex.Then, ex.Pos.Line, ex.Pos.Col)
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
		elseL, elseC := ex.Pos.Line, ex.Pos.Col
		if p.hasClosed {
			elseL, elseC = p.lastCloseL, p.lastCloseC+1
		}
		s += p.blockStrAt(ex.Else, elseL, elseC)
	}
	return s
}

func (p *Printer) blockStr(stmts []Stmt) string {
	return p.blockStrAt(stmts, 0, 0)
}

func (p *Printer) blockStrAt(stmts []Stmt, minL, minC int) string {
	saved := p.Sb
	p.Sb = strings.Builder{}
	p.blockAt(stmts, minL, minC)
	out := p.Sb.String()
	p.Sb = saved
	return out
}

func (p *Printer) fnExprStr(ex *FnExpr) string {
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
			return head + " => " + p.Expr(rs.Value, 0)
		}
	}
	return head + " " + p.blockStrAt(ex.Body, ex.Pos.Line, ex.Pos.Col)
}

func (p *Printer) matchStr(ex *MatchExpr) string {
	scr := p.Expr(ex.Scr, 0)
	mb, hasMB := p.claimBrace(ex.Pos.Line, ex.Pos.Col, p.maxBoundL, p.maxBoundC)
	var b strings.Builder
	b.WriteString("match " + scr + " {\n")
	saved := p.Sb
	p.Sb = strings.Builder{}
	p.depth++
	for _, arm := range ex.Arms {
		if len(arm.Patterns) > 0 {
			pp := arm.Patterns[0].GetSpan()
			p.emitCommentsBefore(pp.Line, pp.Col)
		}
		pats := []string{}
		for _, pat := range arm.Patterns {
			pats = append(pats, p.patternStr(pat))
		}
		line := p.indent() + strings.Join(pats, " | ")
		if arm.Guard != nil {
			line += " if " + p.Expr(arm.Guard, 0)
		}
		line += " => "
		p.Sb.WriteString(line)
		if be, ok := arm.Body.(*BlockExpr); ok {
			p.Sb.WriteString(p.blockStrAt(be.Stmts, be.Pos.Line, be.Pos.Col))
		} else {
			p.Sb.WriteString(p.Expr(arm.Body, 0))
		}
		p.Sb.WriteString(",\n")
	}
	if hasMB {
		p.emitCommentsBefore(mb.closeLine, mb.closeCol)
	}
	p.depth--
	body := p.Sb.String()
	p.Sb = saved
	b.WriteString(body)
	b.WriteString(p.indent() + "}")
	if hasMB {
		p.lastCloseL, p.lastCloseC, p.hasClosed = mb.closeLine, mb.closeCol, true
	}
	return b.String()
}

func (p *Printer) patternStr(pat Pattern) string {
	switch pp := pat.(type) {
	case *PatWildcard:
		return "_"
	case *PatVar:
		return pp.Name
	case *PatLiteral:
		return p.Expr(pp.Value, 0)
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
func (p *Printer) tryRange(ex *BinaryExpr) (string, bool) {
	// BinaryExpr with range ops appear only pre-desugar in some paths;
	// the parser desugars to calls, handled in CallExpr via comprehension
	// fallback below. Here: nothing (ranges are calls at AST level).
	return "", false
}

// tryInterp reconstructs "${...}" interpolation from desugared concat.
func (p *Printer) tryInterp(ex *BinaryExpr) (string, bool) {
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
				b.WriteString("${" + p.Expr(pp.Args[0], 0) + "}")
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
func (p *Printer) comprehension(ex *CallExpr) (string, bool) {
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
	return "[" + p.Expr(elem, 0) + clauses + "]", true
}

func (p *Printer) reconstructComp(stmts []Stmt) (string, Expr, bool) {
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
			clauses.WriteString(" for " + st.Var + " in " + p.Expr(st.Iter, 0))
			return walk(st.Body)
		case *ExprStmt:
			if ife, ok := st.Expr.(*IfExpr); ok && ife.Else == nil {
				clauses.WriteString(" if " + p.Expr(ife.Cond, 0))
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
