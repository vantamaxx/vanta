// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Built-in zero-dependency Language Server Protocol (LSP) server (`vanta lsp`).
// Communicates via JSON-RPC 2.0 over stdin/stdout with Content-Length framing.
// Supports: real-time diagnostics, hover types, completions (including dot-member
// completions for structs/enums/stdlib), go-to-definition, and formatting.

type lspMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *lspError       `json:"error,omitempty"`
}

type lspError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type lspPos struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPos `json:"start"`
	End   lspPos `json:"end"`
}

type lspLocation struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"`
	Source   string   `json:"source"`
	Message  string   `json:"message"`
}

type lspCompletionItem struct {
	Label  string `json:"label"`
	Kind   int    `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

type lspTextEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type lspDocState struct {
	uri   string
	path  string
	text  string
	prog  []Stmt
	types map[Expr]*VType
	chk   *Checker
	defs  map[string]Span
}

type lspServer struct {
	in       *bufio.Reader
	out      io.Writer
	docs     map[string]*lspDocState
	shutdown bool
}

func cmdLSP(stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stderr
	s := &lspServer{
		in:   bufio.NewReader(stdin),
		out:  stdout,
		docs: map[string]*lspDocState{},
	}
	return s.serve()
}

func (s *lspServer) serve() int {
	for {
		body, err := s.readMsg()
		if err != nil {
			if err == io.EOF {
				return 0
			}
			return 1
		}
		var msg lspMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			continue
		}
		if s.secHandleMessageSafe(&msg) {
			return 0
		}
	}
}

// secHandleMessageSafe runs handleMessage and converts a panic in any handler
// into a JSON-RPC InternalError (-32603) reply, so one bad request from the
// editor cannot take the whole language server down.
func (s *lspServer) secHandleMessageSafe(msg *lspMessage) (exitNow bool) {
	defer func() {
		if r := recover(); r != nil {
			exitNow = false
			if len(msg.ID) > 0 {
				s.sendMsg(lspMessage{ID: msg.ID, Error: &lspError{Code: -32603, Message: fmt.Sprintf("internal error handling %s: %v", msg.Method, r)}})
			}
		}
	}()
	return s.handleMessage(msg)
}

// secLSPMaxContentLength caps a single LSP message body (64 MiB).
const secLSPMaxContentLength = 64 << 20

func (s *lspServer) readMsg() ([]byte, error) {
	contentLen := -1
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid Content-Length %q", strings.TrimSpace(value))
			}
			if n > secLSPMaxContentLength {
				return nil, fmt.Errorf("Content-Length %d exceeds the %d MiB limit", n, secLSPMaxContentLength>>20)
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, fmt.Errorf("missing Content-Length")
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(s.in, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func (s *lspServer) sendMsg(msg lspMessage) {
	msg.JSONRPC = "2.0"
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n", len(data))
	_, _ = s.out.Write(data)
}

func (s *lspServer) sendResponse(id json.RawMessage, result interface{}) {
	s.sendMsg(lspMessage{ID: id, Result: result})
}

func (s *lspServer) sendNotification(method string, params interface{}) {
	b, _ := json.Marshal(params)
	s.sendMsg(lspMessage{Method: method, Params: b})
}

func (s *lspServer) handleMessage(msg *lspMessage) (exitNow bool) {
	switch msg.Method {
	case "initialize":
		s.sendResponse(msg.ID, map[string]interface{}{
			"capabilities": map[string]interface{}{
				"textDocumentSync":           1, // Full sync
				"hoverProvider":              true,
				"definitionProvider":         true,
				"documentFormattingProvider": true,
				"completionProvider": map[string]interface{}{
					"triggerCharacters": []string{"."},
				},
			},
			"serverInfo": map[string]string{
				"name":    "vanta-lsp",
				"version": vantaVersion,
			},
		})
	case "initialized":
		// no-op
	case "shutdown":
		s.shutdown = true
		s.sendResponse(msg.ID, nil)
	case "exit":
		return true
	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.analyzeDoc(p.TextDocument.URI, p.TextDocument.Text)
		}
	case "textDocument/didChange":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && len(p.ContentChanges) > 0 {
			s.analyzeDoc(p.TextDocument.URI, p.ContentChanges[len(p.ContentChanges)-1].Text)
		}
	case "textDocument/didClose":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			delete(s.docs, p.TextDocument.URI)
			s.publishDiagnostics(p.TextDocument.URI, []lspDiagnostic{})
		}
	case "textDocument/hover":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position lspPos `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.handleHover(p.TextDocument.URI, p.Position))
		} else {
			s.sendResponse(msg.ID, nil)
		}
	case "textDocument/completion":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position lspPos `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.handleCompletion(p.TextDocument.URI, p.Position))
		} else {
			s.sendResponse(msg.ID, []lspCompletionItem{})
		}
	case "textDocument/definition":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Position lspPos `json:"position"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.handleDefinition(p.TextDocument.URI, p.Position))
		} else {
			s.sendResponse(msg.ID, nil)
		}
	case "textDocument/formatting":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			s.sendResponse(msg.ID, s.handleFormatting(p.TextDocument.URI))
		} else {
			s.sendResponse(msg.ID, []lspTextEdit{})
		}
	default:
		if len(msg.ID) > 0 {
			s.sendResponse(msg.ID, nil)
		}
	}
	return false
}

func uriToPath(uri string) string {
	if strings.HasPrefix(uri, "file://") {
		if u, err := url.Parse(uri); err == nil {
			return filepath.FromSlash(u.Path)
		}
	}
	return uri
}

func (s *lspServer) analyzeDoc(uri, text string) {
	path := uriToPath(uri)
	doc := &lspDocState{
		uri:  uri,
		path: path,
		text: text,
		defs: map[string]Span{},
	}
	var diags []lspDiagnostic
	prog, err := ParseSource(text, path)
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			diags = append(diags, errLineToDiagnostic(line))
		}
		s.docs[uri] = doc
		s.publishDiagnostics(uri, diags)
		return
	}
	doc.prog = prog
	collectDocDefs(prog, doc.defs)
	errs, types, _, _, chk := CheckAndCollect(prog, path)
	doc.types = types
	doc.chk = chk
	for _, e := range errs {
		diags = append(diags, errLineToDiagnostic(e))
	}
	s.docs[uri] = doc
	if diags == nil {
		diags = []lspDiagnostic{}
	}
	s.publishDiagnostics(uri, diags)
}

func collectDocDefs(stmts []Stmt, defs map[string]Span) {
	for _, st := range stmts {
		switch d := st.(type) {
		case *FnDecl:
			defs[d.Name] = d.GetSpan()
			collectDocDefs(d.Body, defs)
		case *StructDecl:
			defs[d.Name] = d.GetSpan()
		case *EnumDecl:
			defs[d.Name] = d.GetSpan()
		case *InterfaceDecl:
			defs[d.Name] = d.GetSpan()
		case *LetStmt:
			if _, ok := defs[d.Name]; !ok {
				defs[d.Name] = d.GetSpan()
			}
		case *LetTupleStmt:
			for _, n := range d.Names {
				if n != "_" {
					if _, ok := defs[n]; !ok {
						defs[n] = d.GetSpan()
					}
				}
			}
		}
	}
}

func errLineToDiagnostic(line string) lspDiagnostic {
	_, l, c, msg, ok := parseErrorLoc(line)
	if !ok {
		return lspDiagnostic{
			Range:    lspRange{Start: lspPos{0, 0}, End: lspPos{0, 1}},
			Severity: 1,
			Source:   "vanta",
			Message:  line,
		}
	}
	l0 := l - 1
	if l0 < 0 {
		l0 = 0
	}
	c0 := c - 1
	if c0 < 0 {
		c0 = 0
	}
	return lspDiagnostic{
		Range:    lspRange{Start: lspPos{l0, c0}, End: lspPos{l0, c0 + 1}},
		Severity: 1,
		Source:   "vanta",
		Message:  msg,
	}
}

func (s *lspServer) publishDiagnostics(uri string, diags []lspDiagnostic) {
	s.sendNotification("textDocument/publishDiagnostics", map[string]interface{}{
		"uri":         uri,
		"diagnostics": diags,
	})
}

func wordAt(text string, pos lspPos) (word string, prefixBeforeDot string) {
	lines := strings.Split(text, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return "", ""
	}
	line := lines[pos.Line]
	col := pos.Character
	if col > len(line) {
		col = len(line)
	}
	if col < 0 {
		col = 0
	}
	start := col
	for start > 0 && isIdentByte(line[start-1]) {
		start--
	}
	end := col
	for end < len(line) && isIdentByte(line[end]) {
		end++
	}
	word = line[start:end]
	if start > 0 && line[start-1] == '.' {
		pEnd := start - 1
		pStart := pEnd
		for pStart > 0 && isIdentByte(line[pStart-1]) {
			pStart--
		}
		prefixBeforeDot = line[pStart:pEnd]
	}
	return word, prefixBeforeDot
}

func (s *lspServer) handleHover(uri string, pos lspPos) interface{} {
	doc := s.docs[uri]
	if doc == nil {
		return nil
	}
	word, _ := wordAt(doc.text, pos)
	if word == "" {
		return nil
	}
	// Check exact expression at line/col
	line1 := pos.Line + 1
	for expr, typ := range doc.types {
		sp := expr.GetSpan()
		if sp.Line == line1 && typ != nil {
			if ve, ok := expr.(*VarExpr); ok && ve.Name == word {
				return map[string]interface{}{
					"contents": map[string]string{
						"kind":  "markdown",
						"value": fmt.Sprintf("```vanta\n%s: %s\n```", word, typ.String()),
					},
				}
			}
		}
	}
	if doc.chk != nil {
		if info, ok := doc.chk.structs[word]; ok {
			var fs []string
			for _, f := range info.fieldOrder {
				fs = append(fs, fmt.Sprintf("%s: %s", f, info.fields[f].String()))
			}
			return map[string]interface{}{
				"contents": map[string]string{
					"kind":  "markdown",
					"value": fmt.Sprintf("```vanta\nstruct %s { %s }\n```", word, strings.Join(fs, ", ")),
				},
			}
		}
		if info, ok := doc.chk.enums[word]; ok {
			return map[string]interface{}{
				"contents": map[string]string{
					"kind":  "markdown",
					"value": fmt.Sprintf("```vanta\nenum %s { %s }\n```", word, strings.Join(info.variantOrder, ", ")),
				},
			}
		}
	}
	if sig, ok := builtinCheckSigs[word]; ok {
		return map[string]interface{}{
			"contents": map[string]string{
				"kind":  "markdown",
				"value": fmt.Sprintf("```vanta\n%s: %s\n```", word, sig.String()),
			},
		}
	}
	return nil
}

func (s *lspServer) handleCompletion(uri string, pos lspPos) []lspCompletionItem {
	doc := s.docs[uri]
	var items []lspCompletionItem
	if doc == nil {
		return items
	}
	_, dotPrefix := wordAt(doc.text, pos)
	if dotPrefix != "" && doc.chk != nil {
		// Enum variants?
		if ei, ok := doc.chk.enums[dotPrefix]; ok {
			for _, vn := range ei.variantOrder {
				detail := dotPrefix + "." + vn
				if fts := ei.variants[vn]; len(fts) > 0 {
					ps := make([]string, len(fts))
					for i, ft := range fts {
						ps[i] = ft.String()
					}
					detail += "(" + strings.Join(ps, ", ") + ")"
				}
				items = append(items, lspCompletionItem{Label: vn, Kind: 20, Detail: detail})
			}
			return items
		}
		// Stdlib module?
		if stdlibNames[dotPrefix] {
			mt := stdlibModuleType(dotPrefix)
			var names []string
			for k := range mt.Members {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				items = append(items, lspCompletionItem{Label: k, Kind: 3, Detail: mt.Members[k].String()})
			}
			return items
		}
		// Variable whose type is a struct/enum?
		for expr, typ := range doc.types {
			if ve, ok := expr.(*VarExpr); ok && ve.Name == dotPrefix && typ != nil {
				if typ.Kind == "struct" {
					if si := doc.chk.structs[typ.Name]; si != nil {
						for _, fn := range si.fieldOrder {
							items = append(items, lspCompletionItem{Label: fn, Kind: 5, Detail: si.fields[fn].String()})
						}
						for mn, mt := range si.methods {
							items = append(items, lspCompletionItem{Label: mn, Kind: 2, Detail: mt.String()})
						}
						return items
					}
				}
				if typ.Kind == "enum" {
					if ei := doc.chk.enums[typ.Name]; ei != nil {
						for mn, mt := range ei.methods {
							items = append(items, lspCompletionItem{Label: mn, Kind: 2, Detail: mt.String()})
						}
						return items
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	add := func(label string, kind int, detail string) {
		if !seen[label] {
			seen[label] = true
			items = append(items, lspCompletionItem{Label: label, Kind: kind, Detail: detail})
		}
	}
	// Document definitions
	for name := range doc.defs {
		add(name, 6, "defined in file")
	}
	// Keywords
	for kw := range keywords {
		add(kw, 14, "keyword")
	}
	// Builtins
	for bn, sig := range builtinCheckSigs {
		add(bn, 3, sig.String())
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}

func (s *lspServer) handleDefinition(uri string, pos lspPos) interface{} {
	doc := s.docs[uri]
	if doc == nil {
		return nil
	}
	word, _ := wordAt(doc.text, pos)
	if sp, ok := doc.defs[word]; ok {
		l0 := sp.Line - 1
		if l0 < 0 {
			l0 = 0
		}
		c0 := sp.Col - 1
		if c0 < 0 {
			c0 = 0
		}
		return lspLocation{
			URI:   uri,
			Range: lspRange{Start: lspPos{l0, c0}, End: lspPos{l0, c0 + len(word)}},
		}
	}
	return nil
}

func (s *lspServer) handleFormatting(uri string) []lspTextEdit {
	doc := s.docs[uri]
	if doc == nil || doc.prog == nil {
		return []lspTextEdit{}
	}
	// The formatter prints from the AST, which carries no comments. Until it
	// can preserve them, formatting a commented file would delete every
	// comment, so offer no edits instead.
	if secSourceHasComments(doc.text) {
		return []lspTextEdit{}
	}
	formatted := FormatProgram(doc.prog)
	lines := strings.Split(doc.text, "\n")
	endLine := len(lines)
	return []lspTextEdit{
		{
			Range: lspRange{
				Start: lspPos{0, 0},
				End:   lspPos{endLine, 0},
			},
			NewText: formatted,
		},
	}
}

// secSourceHasComments reports whether src contains a // line comment or a
// /* block comment */. It mirrors the lexer's handling of string literals, so
// comment markers inside "..." strings, ${...} interpolations' nested strings
// and `raw` strings are not mistaken for comments.
func secSourceHasComments(src string) bool {
	i, n := 0, len(src)
	for i < n {
		c := src[i]
		switch {
		case c == '/' && i+1 < n && (src[i+1] == '/' || src[i+1] == '*'):
			return true
		case c == '`':
			i++
			for i < n && src[i] != '`' {
				i++
			}
			i++
		case c == '"':
			i++
			for i < n && src[i] != '"' && src[i] != '\n' {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '$' && i+1 < n && src[i+1] == '{' {
					// interpolation: skip to the matching brace, stepping
					// over nested string literals exactly as the lexer does
					i += 2
					depth := 1
					for i < n && depth > 0 {
						switch src[i] {
						case '{':
							depth++
							i++
						case '}':
							depth--
							i++
						case '"':
							i++
							for i < n && src[i] != '"' {
								if src[i] == '\\' {
									i++
								}
								i++
							}
							i++
						case '/':
							if i+1 < n && (src[i+1] == '/' || src[i+1] == '*') {
								return true // comment inside an interpolated expression
							}
							i++
						default:
							i++
						}
					}
					continue
				}
				i++
			}
			if i < n && src[i] == '"' {
				i++
			}
		default:
			i++
		}
	}
	return false
}
