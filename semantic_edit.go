// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Constrained generation and semantic editing (P1)
//
// Two agent-facing surfaces:
//
//   - `vanta prefix-check [--json] <file|->` — a parser-backed prefix
//     validator for model runtimes that generate Vanta source incrementally.
//     It classifies partial source as ok / incomplete / invalid. IMPORTANT:
//     a syntax-valid prefix is NOT type-correct and NOT behavior-correct —
//     prefix-check runs the parser only (plus an EOF-truncation analysis),
//     never the checker. "ok" means exactly "this text parses as a complete
//     program"; types, borrow/ownership rules, contracts, and runtime
//     behavior are all unchecked. Model runtimes must still run
//     `vanta check` on completed output.
//
//   - `vanta edit rename|replace-fn|add-import ...` — scope-aware source
//     edits performed by span-splicing the original text (formatting and
//     comments are preserved; the AST is never re-printed). Every edit is
//     described by a hash-guarded patch document (schema "vanta-edit/1"):
//     the patch records the SHA-256 of the base source it was computed
//     from, and applying it (here or via applyEditPatch) refuses to touch
//     a file whose contents no longer match that hash. Rename uses the
//     checker's symbol/scope resolution (Checker.resolved / declPos), so
//     shadowed locals and unrelated same-name bindings are untouched.
//     Every produced patch is re-parsed (and, for rename/replace-fn,
//     re-checked) before anything is written; a patch that would break
//     the program is refused.
//
// Patch document shape:
//
//	{"schema":"vanta-edit/1","op":"rename|replace-fn|add-import","file":...,
//	 "baseHash":"sha256:<hex>","resultHash":"sha256:<hex>",
//	 "occurrences":<edit count>,"edits":[{"span":{...},"replacement":...}],
//	 ...op-specific fields (old/new, fn, importPath, declSpan, alternatives)}
//
// Spans are byte-based line/col plus absolute byte offsets, matching
// jsonSpan in diag.go. Edits are sorted by byteOffset and non-overlapping;
// insertions have byteOffset == byteEnd.
// ---------------------------------------------------------------------------

const editSchemaID = "vanta-edit/1"
const prefixCheckSchemaID = "vanta-prefix-check/1"

// prefixResult is the `vanta prefix-check` verdict.
type prefixResult struct {
	Schema       string    `json:"schema"`
	Status       string    `json:"status"` // ok | incomplete | invalid | error
	File         string    `json:"file,omitempty"`
	ErrorSpan    *jsonSpan `json:"errorSpan,omitempty"`
	ExpectedHint string    `json:"expectedHint,omitempty"`
	Message      string    `json:"message,omitempty"`
}

const (
	prefixOK         = "ok"
	prefixIncomplete = "incomplete"
	prefixInvalid    = "invalid"
)

// ---- source position helpers ----

// srcIndex converts between absolute byte offsets and 1-based byte
// line/col positions (the lexer's convention).
type srcIndex struct {
	src        string
	lineStarts []int // byte offset of the start of each line (index 0 = line 1)
}

func newSrcIndex(src string) *srcIndex {
	ix := &srcIndex{src: src, lineStarts: []int{0}}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			ix.lineStarts = append(ix.lineStarts, i+1)
		}
	}
	return ix
}

func (ix *srcIndex) pos(off int) (line, col int) {
	// binary search: greatest line start <= off
	lo, hi := 0, len(ix.lineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if ix.lineStarts[mid] <= off {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo + 1, off - ix.lineStarts[lo] + 1
}

func (ix *srcIndex) offset(line, col int) (int, bool) {
	if line < 1 || line > len(ix.lineStarts) || col < 1 {
		return 0, false
	}
	off := ix.lineStarts[line-1] + col - 1
	if off > len(ix.src) {
		return 0, false
	}
	return off, true
}

// spanForOff builds a jsonSpan for the byte range [off, off+length).
func (ix *srcIndex) spanForOff(off, length int) *jsonSpan {
	line, col := ix.pos(off)
	endLine, endCol := ix.pos(off + length)
	return &jsonSpan{
		Line: line, Col: col, EndLine: endLine, EndCol: endCol,
		ByteOffset: off, ByteEnd: off + length,
	}
}

func srcHash(src string) string {
	sum := sha256.Sum256([]byte(src))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func validVantaIdent(name string) bool {
	if name == "" || isKeywordName(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if i == 0 {
			if !isAlpha(name[i]) {
				return false
			}
		} else if !isAlnum(name[i]) {
			return false
		}
	}
	return true
}

func isKeywordName(name string) bool {
	_, ok := keywords[name]
	return ok
}

// ---- patch documents ----

type semEdit struct {
	Span        *jsonSpan `json:"span"`
	Replacement string    `json:"replacement"`
}

type editPatchDoc struct {
	Schema       string      `json:"schema"`
	Op           string      `json:"op"`
	File         string      `json:"file"`
	BaseHash     string      `json:"baseHash"`
	ResultHash   string      `json:"resultHash"`
	Old          string      `json:"old,omitempty"`
	New          string      `json:"new,omitempty"`
	Fn           string      `json:"fn,omitempty"`
	ImportPath   string      `json:"importPath,omitempty"`
	DeclSpan     *jsonSpan   `json:"declSpan,omitempty"`
	Alternatives []*jsonSpan `json:"alternatives,omitempty"`
	Occurrences  int         `json:"occurrences"`
	Edits        []semEdit   `json:"edits"`
}

// makeSemEdit builds an edit replacing the `length` bytes at (line,col)
// (1-based, byte-based) with replacement. When expect is non-empty the
// source slice there must equal expect (span-mismatch guard).
func makeSemEdit(src string, ix *srcIndex, line, col, length int, replacement, expect string) (semEdit, error) {
	off, ok := ix.offset(line, col)
	if !ok {
		return semEdit{}, fmt.Errorf("position %d:%d is outside the source", line, col)
	}
	if off+length > len(src) {
		return semEdit{}, fmt.Errorf("span at %d:%d extends past end of source", line, col)
	}
	if expect != "" && src[off:off+length] != expect {
		return semEdit{}, fmt.Errorf("span mismatch at %d:%d: source has %q, expected %q", line, col, src[off:off+length], expect)
	}
	return semEdit{Span: ix.spanForOff(off, length), Replacement: replacement}, nil
}

func makeInsertEdit(ix *srcIndex, off int, text string) semEdit {
	return semEdit{Span: ix.spanForOff(off, 0), Replacement: text}
}

// applyEdits splices edits into src. Edits must be sorted by byteOffset
// and non-overlapping (insertions at a point are allowed).
func applyEdits(src string, edits []semEdit) (string, error) {
	for i, e := range edits {
		if e.Span == nil {
			return "", fmt.Errorf("edit %d has no span", i)
		}
		if e.Span.ByteOffset < 0 || e.Span.ByteEnd < e.Span.ByteOffset || e.Span.ByteEnd > len(src) {
			return "", fmt.Errorf("edit %d span [%d,%d) is out of range for a %d-byte source", i, e.Span.ByteOffset, e.Span.ByteEnd, len(src))
		}
		if i > 0 {
			prev := edits[i-1].Span
			if e.Span.ByteOffset < prev.ByteOffset {
				return "", fmt.Errorf("edits are not sorted by byte offset")
			}
			if e.Span.ByteOffset < prev.ByteEnd {
				return "", fmt.Errorf("edits %d and %d overlap", i-1, i)
			}
		}
	}
	var b strings.Builder
	last := 0
	for _, e := range edits {
		b.WriteString(src[last:e.Span.ByteOffset])
		b.WriteString(e.Replacement)
		last = e.Span.ByteEnd
	}
	b.WriteString(src[last:])
	return b.String(), nil
}

// applyEditDoc applies a vanta-edit/1 patch to cur, refusing when cur does
// not hash to the patch's baseHash (the hash guard: the file changed since
// the patch was computed).
func applyEditDoc(doc *editPatchDoc, cur string) (string, error) {
	if doc.Schema != editSchemaID {
		return "", fmt.Errorf("unsupported patch schema %q (want %q)", doc.Schema, editSchemaID)
	}
	if got := srcHash(cur); got != doc.BaseHash {
		return "", fmt.Errorf("patch base hash mismatch: file hashes to %s, patch expects %s (file changed since the patch was made)", got, doc.BaseHash)
	}
	out, err := applyEdits(cur, doc.Edits)
	if err != nil {
		return "", err
	}
	if doc.ResultHash != "" && srcHash(out) != doc.ResultHash {
		return "", fmt.Errorf("patch result hash mismatch after applying edits")
	}
	return out, nil
}

func finishPatch(doc *editPatchDoc, src, result string) (*editPatchDoc, string, error) {
	if doc.Edits == nil {
		doc.Edits = []semEdit{}
	}
	doc.BaseHash = srcHash(src)
	doc.ResultHash = srcHash(result)
	doc.Occurrences = len(doc.Edits)
	return doc, result, nil
}

func writePatchedFile(path, content string) error {
	mode := os.FileMode(0644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode()
	}
	return os.WriteFile(path, []byte(content), mode)
}

// ---------------------------------------------------------------------------
// prefix-check
// ---------------------------------------------------------------------------

type unterminatedConstruct struct {
	kind  string // "string literal" | "raw string" | "block comment" | "string interpolation"
	start int    // byte offset where the construct began
}

// prefixScanner mirrors the lexer's string/comment scanning closely enough
// to decide whether EOF cut a construct short (the lexer itself accepts
// unterminated strings/comments silently, so the parser alone cannot tell
// `"abc` (truncated) from `"abc"`).
type prefixScanner struct {
	src string
	pos int
}

func scanUnterminated(src string) *unterminatedConstruct {
	s := &prefixScanner{src: src}
	for s.pos < len(src) {
		c := src[s.pos]
		switch {
		case c == '/' && s.pos+1 < len(src) && src[s.pos+1] == '/':
			for s.pos < len(src) && src[s.pos] != '\n' {
				s.pos++
			}
		case c == '/' && s.pos+1 < len(src) && src[s.pos+1] == '*':
			if u := s.scanBlockComment(); u != nil {
				return u
			}
		case c == '"':
			if u := s.scanString(); u != nil {
				return u
			}
		case c == '`':
			if u := s.scanRawString(); u != nil {
				return u
			}
		default:
			s.pos++
		}
	}
	return nil
}

func (s *prefixScanner) scanBlockComment() *unterminatedConstruct {
	start := s.pos
	s.pos += 2
	depth := 1
	for s.pos < len(s.src) && depth > 0 {
		if s.pos+1 < len(s.src) && s.src[s.pos] == '*' && s.src[s.pos+1] == '/' {
			s.pos += 2
			depth--
		} else if s.pos+1 < len(s.src) && s.src[s.pos] == '/' && s.src[s.pos+1] == '*' {
			s.pos += 2
			depth++
		} else {
			s.pos++
		}
	}
	if depth > 0 {
		return &unterminatedConstruct{kind: "block comment", start: start}
	}
	return nil
}

func (s *prefixScanner) scanRawString() *unterminatedConstruct {
	start := s.pos
	s.pos++ // `
	for s.pos < len(s.src) && s.src[s.pos] != '`' {
		s.pos++
	}
	if s.pos >= len(s.src) {
		return &unterminatedConstruct{kind: "raw string", start: start}
	}
	s.pos++
	return nil
}

// scanString scans a "..." string starting at s.pos. A newline ends the
// string (mirroring the lexer); EOF inside the string or inside a ${...}
// interpolation is reported unterminated. Returns the offset just past the
// closing quote in s.pos on success.
func (s *prefixScanner) scanString() *unterminatedConstruct {
	start := s.pos
	s.pos++ // "
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		switch c {
		case '"':
			s.pos++
			return nil
		case '\n':
			return nil // lexer terminates the string at end of line
		case '\\':
			s.pos += 2 // past the escaped char (may pass EOF; loop then exits)
		case '$':
			if s.pos+1 < len(s.src) && s.src[s.pos+1] == '{' {
				if u := s.scanInterp(start); u != nil {
					return u
				}
				continue
			}
			s.pos++
		default:
			s.pos++
		}
	}
	return &unterminatedConstruct{kind: "string literal", start: start}
}

func (s *prefixScanner) scanInterp(strStart int) *unterminatedConstruct {
	s.pos += 2 // ${
	depth := 1
	for s.pos < len(s.src) && depth > 0 {
		c := s.src[s.pos]
		switch {
		case c == '{':
			depth++
			s.pos++
		case c == '}':
			depth--
			s.pos++
		case c == '"':
			if u := s.scanString(); u != nil {
				return u
			}
		case c == '`':
			if u := s.scanRawString(); u != nil {
				return u
			}
		case c == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '*':
			if u := s.scanBlockComment(); u != nil {
				return u
			}
		case c == '/' && s.pos+1 < len(s.src) && s.src[s.pos+1] == '/':
			for s.pos < len(s.src) && s.src[s.pos] != '\n' {
				s.pos++
			}
		default:
			s.pos++
		}
	}
	if depth > 0 {
		return &unterminatedConstruct{kind: "string interpolation", start: strStart}
	}
	return nil
}

// rawTokenEnd mirrors scanUnterminated's string/raw scanning but returns
// the offset just past the token starting at off (used to find where an
// import statement's path/alias tokens end). Returns len(src) when the
// token is unterminated.
func rawTokenEnd(src string, off int) int {
	if off < 0 || off >= len(src) {
		return off
	}
	s := &prefixScanner{src: src, pos: off}
	switch src[off] {
	case '"':
		s.scanString()
	case '`':
		s.scanRawString()
	default:
		return off + 1
	}
	if s.pos > len(src) {
		return len(src)
	}
	return s.pos
}

var reExpectedHint = regexp.MustCompile(`expected ([^,]+), found`)

func expectedHintFromMsg(msg string) string {
	if m := reExpectedHint.FindStringSubmatch(msg); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func eofLineCol(src string) (int, int) {
	line := 1 + strings.Count(src, "\n")
	lastNL := strings.LastIndexByte(src, '\n')
	return line, len(src) - lastNL
}

// finalTokenAtEOF reports whether the error token is the last non-EOF
// token of src and runs right up to EOF. A truncation of valid source
// routinely produces exactly this shape: a number cut mid-literal
// (`0x`, `1e+`), an operator cut from a longer one (`/` from `//`, `-`
// from `->`), an identifier cut inside a keyword (`i` from `in`,
// `req` from `requires`), or an identifier cut right after a keyword
// prefix so it lexes as that keyword (`in` from `int`, `true` from
// `trueValue`). Delimiters and strings are excluded (a truncated
// string is caught by the unterminated-construct scan instead). The
// unavoidable cost: a genuinely broken file whose error happens to sit
// on its final token is also reported incomplete — for a prefix
// validator that ambiguity is inherent, since more input could follow.
func finalTokenAtEOF(src, file string, line, col int) bool {
	toks, err := LexAll(src, file)
	if err != nil {
		return false
	}
	last := -1
	for i := len(toks) - 1; i >= 0; i-- {
		if toks[i].Kind != T_EOF {
			last = i
			break
		}
	}
	if last < 0 {
		return false
	}
	t := toks[last]
	if t.Span.Line != line || t.Span.Col != col {
		return false
	}
	off, ok := byteOffsetForLineCol(src, line, col)
	if !ok || off+len(t.Lit) < len(src) {
		return false
	}
	switch t.Kind {
	case T_EOF, T_LPAREN, T_RPAREN, T_LBRACK, T_RBRACK, T_LBRACE, T_RBRACE,
		T_STRING, T_SEMI, T_AT, T_ILLEGAL:
		return false
	case T_IDENT:
		// An identifier at EOF is truncation-shaped only when it could be
		// the severed head of a keyword (contextual keywords lex as
		// identifiers, so equality counts for them too).
		for kw := range keywords {
			if strings.HasPrefix(kw, t.Lit) {
				return true
			}
		}
		for _, kw := range []string{"requires", "ensures", "memo", "par"} {
			if strings.HasPrefix(kw, t.Lit) {
				return true
			}
		}
		return false
	}
	return true
}

func prefixSpanFor(src string, line, col int) *jsonSpan {
	sp := jsonSpanFor(line, col, 0, 0, src)
	if sp == nil {
		return nil
	}
	if sp.ByteOffset > len(src) {
		sp.ByteOffset = len(src)
	}
	if sp.ByteEnd > len(src) {
		sp.ByteEnd = len(src)
	}
	return sp
}

// checkPrefixSource classifies src (partial or complete Vanta source):
//
//	ok         — parses as a complete program (syntax only; see header note)
//	incomplete — fails only because the source ends here: the parse/lex
//	             error is positioned at or after EOF, the offending token
//	             is a final number token cut at EOF, or a string/raw/
//	             block-comment/interpolation construct is unterminated at
//	             EOF
//	invalid    — a genuine syntax error with a span inside the source
func checkPrefixSource(src, file string) prefixResult {
	res := prefixResult{Schema: prefixCheckSchemaID, File: file}
	unterm := scanUnterminated(src)
	_, err := ParseSource(src, file)
	if err == nil {
		if unterm != nil {
			ix := newSrcIndex(src)
			res.Status = prefixIncomplete
			res.ErrorSpan = ix.spanForOff(unterm.start, 1)
			res.ExpectedHint = "unterminated " + unterm.kind
			res.Message = "unterminated " + unterm.kind + " at end of input"
			return res
		}
		res.Status = prefixOK
		return res
	}

	firstLine := err.Error()
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	_, line, col, msg, located := parseErrorLoc(firstLine)
	if !located {
		res.Status = prefixInvalid
		res.Message = firstLine
		return res
	}
	res.ErrorSpan = prefixSpanFor(src, line, col)
	res.Message = msg
	res.ExpectedHint = expectedHintFromMsg(msg)

	errOff, offOK := byteOffsetForLineCol(src, line, col)
	if !offOK {
		errOff = len(src)
	}
	isLexErr := strings.Contains(msg, "illegal character")
	if isLexErr {
		// An illegal byte truncations of valid source can only produce at
		// the very end (a cut multi-byte sequence); anywhere else, or
		// before an unterminated construct, it is a genuine error.
		if unterm != nil && errOff < unterm.start {
			res.Status = prefixInvalid
			return res
		}
		if errOff >= len(src)-1 {
			res.Status = prefixIncomplete
			if res.ExpectedHint == "" {
				res.ExpectedHint = "end of input"
			}
			return res
		}
		res.Status = prefixInvalid
		return res
	}
	if unterm != nil && errOff >= unterm.start {
		res.Status = prefixIncomplete
		if res.ExpectedHint == "" {
			res.ExpectedHint = "unterminated " + unterm.kind
		}
		return res
	}
	eofLine, eofCol := eofLineCol(src)
	if line > eofLine || (line == eofLine && col >= eofCol) {
		res.Status = prefixIncomplete
		return res
	}
	if finalTokenAtEOF(src, file, line, col) {
		res.Status = prefixIncomplete
		return res
	}
	// Error on the final line with no newline between the error start
	// and EOF (e.g. a permissions directive cut mid-name: "fs.r"):
	// later input could complete the construct, so it is
	// truncation-shaped. Same inherent ambiguity as finalTokenAtEOF.
	if offOK && errOff >= 0 && errOff <= len(src) && !strings.Contains(src[errOff:], "\n") {
		res.Status = prefixIncomplete
		return res
	}
	res.Status = prefixInvalid
	return res
}

// ---------------------------------------------------------------------------
// rename
// ---------------------------------------------------------------------------

// renameCandidateGroups splits checker symbols named oldName (in file)
// into declaration groups keyed by declaration position. The checker may
// create several symbol generations for one declaration (pre-registration,
// loop re-passes, speculative body checks); they share declPos.
type declGroup struct {
	pos     Span
	syms    []*sym
	fnDepth int
}

func findDeclGroups(chk *Checker, file, oldName string) []*declGroup {
	byPos := map[[2]int]*declGroup{}
	var order []*declGroup
	for _, sy := range chk.AllSyms {
		if sy.Name != oldName || sy.Builtin {
			continue
		}
		if sy.DeclPos.Line <= 0 || sy.DeclPos.File != file {
			continue
		}
		key := [2]int{sy.DeclPos.Line, sy.DeclPos.Col}
		g := byPos[key]
		if g == nil {
			g = &declGroup{pos: sy.DeclPos, fnDepth: sy.FnDepth}
			byPos[key] = g
			order = append(order, g)
		}
		g.syms = append(g.syms, sy)
		if sy.FnDepth < g.fnDepth {
			g.fnDepth = sy.FnDepth
		}
	}
	return order
}

// typeRefWalker collects type-name occurrences for rename (only invoked
// when the rename target is a type or an import alias).
type typeRefWalker struct {
	oldName string
	isType  bool
	isMod   bool
	ix      *srcIndex
	src     string
	edits   []semEdit
	seenOff map[int]bool
}

func (w *typeRefWalker) add(line, col int) {
	off, ok := w.ix.offset(line, col)
	if !ok || w.seenOff[off] {
		return
	}
	length := len(w.oldName)
	if off+length > len(w.src) || w.src[off:off+length] != w.oldName {
		return
	}
	w.seenOff[off] = true
	w.edits = append(w.edits, semEdit{Span: w.ix.spanForOff(off, length), Replacement: ""}) // replacement set by caller
}

func (w *typeRefWalker) walkType(te *TypeExpr) {
	if te == nil {
		return
	}
	if te.Kind == TypNamed {
		if w.isType && te.Qual == "" && te.Name == w.oldName {
			w.add(te.Pos.Line, te.Pos.Col)
		}
		if w.isMod && te.Qual == w.oldName {
			w.add(te.Pos.Line, te.Pos.Col)
		}
	}
	for _, a := range te.Args {
		w.walkType(a)
	}
	if te.LenExpr != nil {
		w.walkExpr(te.LenExpr)
	}
}

func (w *typeRefWalker) walkPattern(p Pattern) {
	switch pp := p.(type) {
	case *PatSome:
		w.walkPattern(pp.Inner)
	case *PatOk:
		w.walkPattern(pp.Inner)
	case *PatErr:
		w.walkPattern(pp.Inner)
	case *PatList:
		for _, e := range pp.Elems {
			w.walkPattern(e)
		}
	case *PatTuple:
		for _, e := range pp.Elems {
			w.walkPattern(e)
		}
	case *PatStruct:
		if w.isType && pp.Name == w.oldName {
			w.add(pp.Pos.Line, pp.Pos.Col)
		}
		for _, f := range pp.Fields {
			if f.Pat != nil {
				w.walkPattern(f.Pat)
			}
		}
	case *PatEnum:
		if w.isType && pp.EnumName == w.oldName {
			w.add(pp.Pos.Line, pp.Pos.Col)
		}
		for _, a := range pp.Args {
			w.walkPattern(a)
		}
	case *PatLiteral:
		w.walkExpr(pp.Value)
	}
}

func (w *typeRefWalker) walkExpr(e Expr) {
	switch ex := e.(type) {
	case *ListLit:
		for _, el := range ex.Elems {
			w.walkExpr(el)
		}
	case *TupleLit:
		for _, el := range ex.Elems {
			w.walkExpr(el)
		}
	case *TryPropExpr:
		w.walkExpr(ex.Expr)
	case *DictLit:
		for i := range ex.Keys {
			w.walkExpr(ex.Keys[i])
			w.walkExpr(ex.Values[i])
		}
	case *BinaryExpr:
		w.walkExpr(ex.Left)
		w.walkExpr(ex.Right)
	case *UnaryExpr:
		w.walkExpr(ex.Expr)
	case *CallExpr:
		w.walkExpr(ex.Fn)
		for _, a := range ex.Args {
			w.walkExpr(a)
		}
		w.walkType(ex.ChanElem)
	case *IndexExpr:
		w.walkExpr(ex.Obj)
		w.walkExpr(ex.Index)
	case *SliceExpr:
		w.walkExpr(ex.Obj)
		w.walkExpr(ex.Lo)
		w.walkExpr(ex.Hi)
	case *FieldExpr:
		w.walkExpr(ex.Obj)
	case *AssignExpr:
		w.walkExpr(ex.Target)
		w.walkExpr(ex.Value)
	case *IfExpr:
		w.walkExpr(ex.Cond)
		w.walkStmts(ex.Then)
		w.walkStmts(ex.Else)
	case *BlockExpr:
		w.walkStmts(ex.Stmts)
	case *FnExpr:
		w.walkType(ex.RetType)
		for _, prm := range ex.Params {
			w.walkType(prm.Type)
		}
		w.walkStmts(ex.Body)
	case *MatchExpr:
		w.walkExpr(ex.Scr)
		for _, arm := range ex.Arms {
			for _, p := range arm.Patterns {
				w.walkPattern(p)
			}
			w.walkExpr(arm.Guard)
			w.walkExpr(arm.Body)
		}
	case *SpawnExpr:
		w.walkStmts(ex.Body)
	case *RecvExpr:
		w.walkExpr(ex.Ch)
	}
}

func (w *typeRefWalker) walkStmt(st Stmt) {
	switch d := st.(type) {
	case *ExprStmt:
		w.walkExpr(d.Expr)
	case *LetStmt:
		w.walkType(d.Type)
		w.walkExpr(d.Value)
	case *LetTupleStmt:
		w.walkExpr(d.Value)
	case *FnDecl:
		w.walkType(d.RetType)
		for _, prm := range d.Params {
			w.walkType(prm.Type)
		}
		for _, c := range d.Requires {
			w.walkExpr(c)
		}
		for _, c := range d.Ensures {
			w.walkExpr(c)
		}
		w.walkStmts(d.Body)
	case *StructDecl:
		for _, f := range d.Fields {
			w.walkType(f.Type)
		}
	case *EnumDecl:
		for _, v := range d.Variants {
			for _, ft := range v.Fields {
				w.walkType(ft)
			}
		}
	case *InterfaceDecl:
		for _, m := range d.Methods {
			w.walkStmt(m)
		}
	case *ImplDecl:
		if w.isType && d.TypeName == w.oldName && d.TypePos.Line > 0 {
			w.add(d.TypePos.Line, d.TypePos.Col)
		}
		for _, m := range d.Methods {
			w.walkStmt(m)
		}
	case *ReturnStmt:
		w.walkExpr(d.Value)
	case *WhileStmt:
		w.walkExpr(d.Cond)
		w.walkStmts(d.Body)
	case *ForStmt:
		w.walkExpr(d.Iter)
		w.walkStmts(d.Body)
	case *YieldStmt:
		w.walkExpr(d.Value)
	case *DeferStmt:
		w.walkExpr(d.Expr)
	case *ThrowStmt:
		w.walkExpr(d.Value)
	case *TryStmt:
		w.walkStmts(d.Body)
		w.walkStmts(d.CatchBody)
		w.walkStmts(d.Finally)
	case *BlockStmt:
		w.walkStmts(d.Stmts)
	case *UnsafeStmt:
		w.walkStmts(d.Body)
	}
}

func (w *typeRefWalker) walkStmts(stmts []Stmt) {
	for _, st := range stmts {
		w.walkStmt(st)
	}
}

// buildRenamePatch computes a scope-aware rename of the declaration named
// oldName to newName. Selection rule when several distinct declarations
// share the name (shadowing): prefer the shallowest (smallest fnDepth,
// i.e. top-level over locals), then the earliest in the file; the other
// candidates are reported in the patch's alternatives and can be chosen
// explicitly with atLine/atCol (the declaration's line:col). Shadowed
// bindings and their references are never touched.
func buildRenamePatch(src, file, oldName, newName string, atLine, atCol int) (*editPatchDoc, string, error) {
	if !validVantaIdent(oldName) {
		return nil, "", fmt.Errorf("%q is not a valid identifier", oldName)
	}
	if !validVantaIdent(newName) {
		return nil, "", fmt.Errorf("%q is not a valid identifier (or is a keyword)", newName)
	}
	if oldName == newName {
		return nil, "", fmt.Errorf("old and new names are the same (%q)", oldName)
	}
	prog, err := ParseSource(src, file)
	if err != nil {
		return nil, "", fmt.Errorf("parse error: %s", FormatDiagnostic(err.Error(), src))
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		return nil, "", fmt.Errorf("file does not check cleanly, refusing to rename: %s", FormatDiagnostic(errs[0], src))
	}
	groups := findDeclGroups(chk, file, oldName)
	if len(groups) == 0 {
		return nil, "", fmt.Errorf("no declaration of %q in %s (renaming builtins and implicit import aliases is not supported)", oldName, file)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].fnDepth != groups[j].fnDepth {
			return groups[i].fnDepth < groups[j].fnDepth
		}
		if groups[i].pos.Line != groups[j].pos.Line {
			return groups[i].pos.Line < groups[j].pos.Line
		}
		return groups[i].pos.Col < groups[j].pos.Col
	})
	sel := groups[0]
	if atLine > 0 {
		sel = nil
		for _, g := range groups {
			if g.pos.Line == atLine && g.pos.Col == atCol {
				sel = g
				break
			}
		}
		if sel == nil {
			var cands []string
			for _, g := range groups {
				cands = append(cands, fmt.Sprintf("%d:%d", g.pos.Line, g.pos.Col))
			}
			return nil, "", fmt.Errorf("no declaration of %q at %d:%d in %s (declarations are at %s)", oldName, atLine, atCol, file, strings.Join(cands, ", "))
		}
	}
	selSet := map[*sym]bool{}
	for _, sy := range sel.syms {
		selSet[sy] = true
	}
	// Speculative re-check passes (summaries, alias repasses) may resolve
	// references through symbol generations that were defined in scopes
	// not registered in allSyms. They share this declaration's declPos,
	// so fold them into the selected group by position.
	for _, sy := range chk.Resolved {
		if sy.Name == oldName && sy.DeclPos.File == file &&
			sy.DeclPos.Line == sel.pos.Line && sy.DeclPos.Col == sel.pos.Col {
			selSet[sy] = true
		}
	}
	// Same-scope collision: renaming onto a name already declared in the
	// target's scope would silently rebind references.
	for _, sy := range chk.AllSyms {
		if sy.Name != newName || sy.Builtin || sy.DeclPos.Line <= 0 || sy.DeclPos.File != file {
			continue
		}
		for _, tgt := range sel.syms {
			if sy.Scope != nil && tgt.Scope != nil && sy.Scope == tgt.Scope {
				return nil, "", fmt.Errorf("cannot rename %q to %q: %q is already declared in the same scope (at %d:%d)", oldName, newName, newName, sy.DeclPos.Line, sy.DeclPos.Col)
			}
		}
	}

	ix := newSrcIndex(src)
	editsByOff := map[int]semEdit{}
	addEdit := func(e semEdit) {
		editsByOff[e.Span.ByteOffset] = e
	}
	declEdit, err := makeSemEdit(src, ix, sel.pos.Line, sel.pos.Col, len(oldName), newName, oldName)
	if err != nil {
		return nil, "", fmt.Errorf("declaration of %q: %w", oldName, err)
	}
	addEdit(declEdit)
	for e, sy := range chk.Resolved {
		if !selSet[sy] {
			continue
		}
		ve, ok := e.(*VarExpr)
		if !ok || ve.Name != oldName {
			continue
		}
		re, err := makeSemEdit(src, ix, ve.Pos.Line, ve.Pos.Col, len(oldName), newName, oldName)
		if err != nil {
			return nil, "", fmt.Errorf("reference to %q: %w", oldName, err)
		}
		addEdit(re)
	}

	isType, isMod := false, false
	for sy := range selSet {
		if sy.Typ == nil {
			continue
		}
		switch sy.Typ.Kind {
		case "structtype", "enumtype", "iface":
			isType = true
		case "module":
			isMod = true
		}
	}
	if isType || isMod {
		w := &typeRefWalker{oldName: oldName, isType: isType, isMod: isMod, ix: ix, src: src, seenOff: map[int]bool{}}
		w.walkStmts(prog)
		for _, e := range w.edits {
			if _, dup := editsByOff[e.Span.ByteOffset]; dup {
				continue
			}
			e.Replacement = newName
			addEdit(e)
		}
	}

	edits := make([]semEdit, 0, len(editsByOff))
	for _, e := range editsByOff {
		edits = append(edits, e)
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Span.ByteOffset < edits[j].Span.ByteOffset })

	patched, err := applyEdits(src, edits)
	if err != nil {
		return nil, "", err
	}
	// Verify: the renamed program must still parse and check cleanly.
	prog2, err := ParseSource(patched, file)
	if err != nil {
		return nil, "", fmt.Errorf("rename would break the program (re-parse failed): %s", FormatDiagnostic(err.Error(), patched))
	}
	if errs2 := CheckProgram(prog2, file); len(errs2) > 0 {
		return nil, "", fmt.Errorf("rename would break the program (re-check failed): %s", FormatDiagnostic(errs2[0], patched))
	}

	doc := &editPatchDoc{
		Schema:   editSchemaID,
		Op:       "rename",
		File:     file,
		Old:      oldName,
		New:      newName,
		DeclSpan: ix.spanForOff(mustOffset(ix, sel.pos.Line, sel.pos.Col), len(oldName)),
		Edits:    edits,
	}
	for _, g := range groups {
		if g == sel {
			continue
		}
		doc.Alternatives = append(doc.Alternatives, ix.spanForOff(mustOffset(ix, g.pos.Line, g.pos.Col), len(oldName)))
	}
	return finishPatch(doc, src, patched)
}

func mustOffset(ix *srcIndex, line, col int) int {
	off, _ := ix.offset(line, col)
	return off
}

// ---------------------------------------------------------------------------
// replace-fn
// ---------------------------------------------------------------------------

func fnSignatureKey(fd *FnDecl) string {
	p := &printer{}
	var b strings.Builder
	fmt.Fprintf(&b, "const=%v extern=%v memo=%v limit=%d policy=%q cname=%q|%s|",
		fd.Const, fd.Extern, fd.Memo, fd.MemoLimit, fd.MemoPolicy, fd.CName,
		p.FnHeader(fd.Name, fd.Generics, fd.Params, fd.RetType))
	for _, r := range fd.Requires {
		b.WriteString("requires " + p.Expr(r, 0) + ";")
	}
	for _, r := range fd.Ensures {
		b.WriteString("ensures " + p.Expr(r, 0) + ";")
	}
	return b.String()
}

// buildReplaceFnPatch replaces the body of the top-level function fnName
// with bodyText, keeping its signature byte-for-byte outside the replaced
// span. bodyText is either a `{ ... }` block or bare statements (wrapped
// in braces). The patched program must parse, keep the exact signature,
// and check cleanly.
func buildReplaceFnPatch(src, file, fnName, bodyText string) (*editPatchDoc, string, error) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return nil, "", fmt.Errorf("parse error: %s", FormatDiagnostic(err.Error(), src))
	}
	var fd *FnDecl
	fdIdx := -1
	for i, st := range prog {
		if d, ok := st.(*FnDecl); ok && d.Name == fnName {
			fd, fdIdx = d, i
			break
		}
	}
	if fd == nil {
		return nil, "", fmt.Errorf("no top-level function %q in %s", fnName, file)
	}
	trimmed := strings.TrimSpace(bodyText)
	if trimmed == "" {
		return nil, "", fmt.Errorf("replacement body is empty")
	}
	block := trimmed
	if !strings.HasPrefix(block, "{") {
		block = "{\n" + trimmed + "\n}"
	}
	// Validate the replacement is exactly one block.
	snippet, err := ParseSource("fn __vanta_repl() "+block+"\n", "<edit-body>")
	if err != nil {
		return nil, "", fmt.Errorf("replacement body does not parse as a block: %v", err)
	}
	if len(snippet) != 1 {
		return nil, "", fmt.Errorf("replacement body must be a single { ... } block (or bare statements)")
	}

	ix := newSrcIndex(src)
	var startOff, endOff int
	var replacement string
	if fd.BodyOpen.Line > 0 {
		o, ok1 := ix.offset(fd.BodyOpen.Line, fd.BodyOpen.Col)
		c, ok2 := ix.offset(fd.BodyClose.Line, fd.BodyClose.Col)
		if !ok1 || !ok2 {
			return nil, "", fmt.Errorf("internal error: body span of %q is outside the source", fnName)
		}
		startOff, endOff = o, c+1
		replacement = block
	} else if fd.ArrowPos.Line > 0 {
		o, ok := ix.offset(fd.ArrowPos.Line, fd.ArrowPos.Col)
		if !ok {
			return nil, "", fmt.Errorf("internal error: arrow span of %q is outside the source", fnName)
		}
		startOff = o
		endOff = len(src)
		if fdIdx+1 < len(prog) {
			np := prog[fdIdx+1].GetSpan()
			if noff, ok := ix.offset(np.Line, np.Col); ok {
				endOff = noff
			}
		}
		// Trim trailing whitespace and one optional ';' from the segment.
		for endOff > startOff && isSpaceByte(src[endOff-1]) {
			endOff--
		}
		if endOff > startOff && src[endOff-1] == ';' {
			endOff--
			for endOff > startOff && isSpaceByte(src[endOff-1]) {
				endOff--
			}
		}
		replacement = " " + block
	} else {
		return nil, "", fmt.Errorf("function %q has no body to replace (bodiless extern?)", fnName)
	}

	patched := src[:startOff] + replacement + src[endOff:]
	prog2, err := ParseSource(patched, file)
	if err != nil {
		return nil, "", fmt.Errorf("replaced program does not parse: %s", FormatDiagnostic(err.Error(), patched))
	}
	var fd2 *FnDecl
	for _, st := range prog2 {
		if d, ok := st.(*FnDecl); ok && d.Name == fnName {
			fd2 = d
			break
		}
	}
	if fd2 == nil {
		return nil, "", fmt.Errorf("internal error: function %q vanished after replacement", fnName)
	}
	if fnSignatureKey(fd) != fnSignatureKey(fd2) {
		return nil, "", fmt.Errorf("internal error: replacement changed the signature of %q", fnName)
	}
	if errs := CheckProgram(prog2, file); len(errs) > 0 {
		return nil, "", fmt.Errorf("replaced program does not check cleanly, refusing: %s", FormatDiagnostic(errs[0], patched))
	}
	doc := &editPatchDoc{
		Schema: editSchemaID,
		Op:     "replace-fn",
		File:   file,
		Fn:     fnName,
		Edits:  []semEdit{{Span: ix.spanForOff(startOff, endOff-startOff), Replacement: replacement}},
	}
	return finishPatch(doc, src, patched)
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// ---------------------------------------------------------------------------
// add-import
// ---------------------------------------------------------------------------

// buildAddImportPatch inserts `import "<path>"` after the last top-level
// import statement, or at the top of the file when there are none. It is
// idempotent: when path is already imported (at top level, with or without
// an alias) the patch has no edits and the source is returned unchanged.
func buildAddImportPatch(src, file, path string) (*editPatchDoc, string, error) {
	if path == "" {
		return nil, "", fmt.Errorf("import path is empty")
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return nil, "", fmt.Errorf("import path %q contains control characters", path)
		}
	}
	prog, err := ParseSource(src, file)
	if err != nil {
		return nil, "", fmt.Errorf("parse error: %s", FormatDiagnostic(err.Error(), src))
	}
	var lastImport *ImportStmt
	for _, st := range prog {
		if im, ok := st.(*ImportStmt); ok {
			if im.Path == path {
				doc := &editPatchDoc{Schema: editSchemaID, Op: "add-import", File: file, ImportPath: path, Edits: []semEdit{}}
				return finishPatch(doc, src, src)
			}
			lastImport = im
		}
	}
	ix := newSrcIndex(src)
	quoted := strconv.Quote(path)
	var doc *editPatchDoc
	var edits []semEdit
	if lastImport == nil {
		edits = []semEdit{makeInsertEdit(ix, 0, "import "+quoted+"\n")}
	} else {
		end, err := importStmtEnd(src, file, lastImport)
		if err != nil {
			return nil, "", err
		}
		edits = []semEdit{makeInsertEdit(ix, end, "\nimport "+quoted)}
	}
	patched, err := applyEdits(src, edits)
	if err != nil {
		return nil, "", err
	}
	if _, err := ParseSource(patched, file); err != nil {
		return nil, "", fmt.Errorf("patched program does not parse: %s", FormatDiagnostic(err.Error(), patched))
	}
	doc = &editPatchDoc{Schema: editSchemaID, Op: "add-import", File: file, ImportPath: path, Edits: edits}
	return finishPatch(doc, src, patched)
}

// importStmtEnd returns the byte offset just past the import statement's
// path string (and alias, when present).
func importStmtEnd(src, file string, im *ImportStmt) (int, error) {
	toks, err := LexAll(src, file)
	if err != nil {
		return 0, fmt.Errorf("lex error: %v", err)
	}
	imOff, ok := byteOffsetForLineCol(src, im.Pos.Line, im.Pos.Col)
	if !ok {
		return 0, fmt.Errorf("import statement span is outside the source")
	}
	idx := -1
	for i, t := range toks {
		if t.Kind == T_IMPORT {
			if off, ok := byteOffsetForLineCol(src, t.Span.Line, t.Span.Col); ok && off == imOff {
				idx = i
				break
			}
		}
	}
	if idx < 0 || idx+1 >= len(toks) || toks[idx+1].Kind != T_STRING {
		return 0, fmt.Errorf("cannot locate import path token")
	}
	off, _ := byteOffsetForLineCol(src, toks[idx+1].Span.Line, toks[idx+1].Span.Col)
	end := rawTokenEnd(src, off)
	j := idx + 2
	if j+1 < len(toks) && toks[j].Kind == T_AS && toks[j+1].Kind == T_IDENT {
		aoff, _ := byteOffsetForLineCol(src, toks[j+1].Span.Line, toks[j+1].Span.Col)
		end = aoff + len(toks[j+1].Lit)
	}
	return end, nil
}

// ---------------------------------------------------------------------------
// CLI: prefix-check
// ---------------------------------------------------------------------------

func cmdPrefixCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	jsonFlag := false
	var files []string
	for _, a := range args {
		switch {
		case a == "--json":
			jsonFlag = true
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "vanta prefix-check: unknown flag %q\n", a)
			return 2
		default:
			files = append(files, a)
		}
	}
	usage := func(msg string) int {
		if jsonFlag {
			res := prefixResult{Schema: prefixCheckSchemaID, Status: "error", Message: msg}
			if b, err := json.Marshal(res); err == nil {
				fmt.Fprintf(stderr, "%s\n", b)
			}
			return 2
		}
		fmt.Fprintf(stderr, "%s\n\nUsage: vanta prefix-check [--json] <file|->\n", msg)
		return 2
	}
	if len(files) != 1 {
		return usage("vanta prefix-check: expected exactly one file (or - for stdin)")
	}
	name := files[0]
	var src string
	if name == "-" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return usage(fmt.Sprintf("vanta prefix-check: reading stdin: %v", err))
		}
		src = string(b)
		name = "<stdin>"
	} else {
		b, err := os.ReadFile(files[0])
		if err != nil {
			if jsonFlag {
				res := prefixResult{Schema: prefixCheckSchemaID, Status: "error", File: files[0], Message: err.Error()}
				if jb, jerr := json.Marshal(res); jerr == nil {
					fmt.Fprintf(stderr, "%s\n", jb)
				}
				return 1
			}
			fmt.Fprintf(stderr, "vanta prefix-check: %v\n", err)
			return 1
		}
		src = string(b)
	}
	res := checkPrefixSource(src, name)
	if jsonFlag {
		b, _ := json.Marshal(res)
		fmt.Fprintf(stdout, "%s\n", b)
	} else {
		switch res.Status {
		case prefixOK:
			fmt.Fprintf(stdout, "%s: ok\n", name)
		case prefixIncomplete:
			fmt.Fprintf(stdout, "%s: incomplete: %s (at %s)\n", name, res.Message, spanLoc(res.ErrorSpan))
			if res.ExpectedHint != "" {
				fmt.Fprintf(stdout, "%s: expected %s\n", name, res.ExpectedHint)
			}
		default:
			fmt.Fprintf(stdout, "%s: invalid: %s\n", name, FormatDiagnostic(locMsg(name, res), src))
		}
	}
	switch res.Status {
	case prefixOK:
		return 0 // exit 0 iff the source parses (syntax only — see header note)
	case prefixIncomplete:
		return 3 // truncated-but-so-far-valid: keep generating
	default:
		return 1 // invalid
	}
}

func spanLoc(sp *jsonSpan) string {
	if sp == nil {
		return "?"
	}
	return fmt.Sprintf("%d:%d", sp.Line, sp.Col)
}

func locMsg(file string, res prefixResult) string {
	if res.ErrorSpan != nil {
		return fmt.Sprintf("%s:%d:%d: %s", file, res.ErrorSpan.Line, res.ErrorSpan.Col, res.Message)
	}
	return res.Message
}

// ---------------------------------------------------------------------------
// CLI: edit
// ---------------------------------------------------------------------------

const editUsageText = `Usage:
  vanta edit rename <file> <old> <new> [--dry-run] [--json] [--at line:col]
  vanta edit replace-fn <file> <fn-name> <bodyfile|-> [--dry-run] [--json]
  vanta edit add-import <file> <path> [--dry-run] [--json]

Edits span-splice the original source and are described by a hash-guarded
vanta-edit/1 patch (printed with --json, or always with --dry-run).
Without --dry-run the file is rewritten in place after the patched
program re-parses and re-checks cleanly (rename/replace-fn).
`

type editCLIResult struct {
	doc    *editPatchDoc
	result string
}

func cmdEdit(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "vanta edit: missing subcommand\n\n%s", editUsageText)
		return 2
	}
	op := args[0]
	if op != "rename" && op != "replace-fn" && op != "add-import" {
		fmt.Fprintf(stderr, "vanta edit: unknown subcommand %q\n\n%s", op, editUsageText)
		return 2
	}
	jsonFlag, dryRun := false, false
	atLine, atCol := 0, 0
	var pos []string
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--json":
			jsonFlag = true
		case a == "--dry-run":
			dryRun = true
		case a == "--at" && op == "rename":
			if i+1 >= len(rest) {
				fmt.Fprintln(stderr, "vanta edit rename: --at requires line:col")
				return 2
			}
			i++
			l, c, err := parseSpot(rest[i])
			if err != nil {
				fmt.Fprintf(stderr, "vanta edit rename: --at %s: %v\n", rest[i], err)
				return 2
			}
			atLine, atCol = l, c
		case strings.HasPrefix(a, "--at=") && op == "rename":
			l, c, err := parseSpot(strings.TrimPrefix(a, "--at="))
			if err != nil {
				fmt.Fprintf(stderr, "vanta edit rename: %v\n", err)
				return 2
			}
			atLine, atCol = l, c
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "vanta edit %s: unknown flag %q\n", op, a)
			return 2
		default:
			pos = append(pos, a)
		}
	}
	fail := func(rc int, format string, a ...interface{}) int {
		msg := fmt.Sprintf(format, a...)
		if jsonFlag {
			res := map[string]string{"schema": editSchemaID, "status": "error", "op": op, "message": msg}
			if b, err := json.Marshal(res); err == nil {
				fmt.Fprintf(stderr, "%s\n", b)
			}
			return rc
		}
		fmt.Fprintf(stderr, "vanta edit %s: %s\n", op, msg)
		return rc
	}
	want := map[string]int{"rename": 3, "replace-fn": 3, "add-import": 2}[op]
	if len(pos) != want {
		return fail(2, "expected %d argument(s), got %d\n\n%s", want, len(pos), editUsageText)
	}
	file := pos[0]
	data, err := os.ReadFile(file)
	if err != nil {
		return fail(1, "%v", err)
	}
	src := string(data)
	var doc *editPatchDoc
	var result string
	switch op {
	case "rename":
		doc, result, err = buildRenamePatch(src, file, pos[1], pos[2], atLine, atCol)
	case "replace-fn":
		var body []byte
		if pos[2] == "-" {
			body, err = io.ReadAll(stdin)
		} else {
			body, err = os.ReadFile(pos[2])
		}
		if err == nil {
			doc, result, err = buildReplaceFnPatch(src, file, pos[1], string(body))
		}
	case "add-import":
		doc, result, err = buildAddImportPatch(src, file, pos[1])
	}
	if err != nil {
		return fail(1, "%v", err)
	}

	if !dryRun && len(doc.Edits) > 0 {
		if err := writePatchedFile(file, result); err != nil {
			return fail(1, "%v", err)
		}
	}
	if dryRun || jsonFlag {
		b, _ := json.Marshal(doc)
		fmt.Fprintf(stdout, "%s\n", b)
	} else {
		switch op {
		case "rename":
			fmt.Fprintf(stdout, "renamed %s -> %s in %s (%d occurrence(s))\n", doc.Old, doc.New, file, doc.Occurrences)
			if len(doc.Alternatives) > 0 {
				fmt.Fprintf(stderr, "vanta edit rename: note: %d other declaration(s) named %q exist (at %s); left untouched — pass --at line:col to rename one of those instead\n", len(doc.Alternatives), doc.Old, altList(doc.Alternatives))
			}
		case "replace-fn":
			fmt.Fprintf(stdout, "replaced body of %s in %s\n", doc.Fn, file)
		case "add-import":
			if len(doc.Edits) == 0 {
				fmt.Fprintf(stdout, "%s: already imports %q\n", file, doc.ImportPath)
			} else {
				fmt.Fprintf(stdout, "added import %q to %s\n", doc.ImportPath, file)
			}
		}
	}
	return 0
}

func altList(alts []*jsonSpan) string {
	var parts []string
	for _, sp := range alts {
		parts = append(parts, fmt.Sprintf("%d:%d", sp.Line, sp.Col))
	}
	return strings.Join(parts, ", ")
}

func parseSpot(s string) (int, int, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("--at expects line:col, got %q", s)
	}
	l, err1 := strconv.Atoi(parts[0])
	c, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || l <= 0 || c <= 0 {
		return 0, 0, fmt.Errorf("--at expects positive line:col, got %q", s)
	}
	return l, c, nil
}
