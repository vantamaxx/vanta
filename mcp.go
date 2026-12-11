// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// `vanta mcp`: a Model Context Protocol server over stdio so coding
// agents get the Vanta toolchain as tools (check, test, symbols, run,
// format) with structured, bounded output. newline-delimited JSON-RPC.
import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const mcpProtocolVersion = "2025-03-26"
const mcpMaxOutput = 64 * 1024

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpServer struct {
	in  *bufio.Reader
	out io.Writer
	enc *json.Encoder
}

func cmdMCP(stdin io.Reader, stdout, stderr io.Writer) int {
	s := &mcpServer{in: bufio.NewReader(stdin), out: stdout, enc: json.NewEncoder(stdout)}
	return s.serve()
}

func (s *mcpServer) send(v interface{}) {
	_ = s.enc.Encode(v)
}

func (s *mcpServer) reply(id json.RawMessage, result interface{}) {
	s.send(map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *mcpServer) replyErr(id json.RawMessage, code int, msg string) {
	s.send(map[string]interface{}{"jsonrpc": "2.0", "id": id,
		"error": map[string]interface{}{"code": code, "message": msg}})
}

func (s *mcpServer) serve() int {
	for {
		line, err := s.in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line != "" {
			var req mcpRequest
			if jerr := json.Unmarshal([]byte(line), &req); jerr == nil {
				if s.handle(&req) {
					return 0
				}
			}
		}
		if err != nil {
			return 0
		}
	}
}

// handle returns true when the server should exit.
func (s *mcpServer) handle(req *mcpRequest) bool {
	isNotif := len(req.ID) == 0
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver := p.ProtocolVersion
		if ver == "" {
			ver = mcpProtocolVersion
		}
		s.reply(req.ID, map[string]interface{}{
			"protocolVersion": ver,
			"capabilities": map[string]interface{}{
				"tools":     map[string]interface{}{},
				"resources": map[string]interface{}{},
			},
			"serverInfo": map[string]interface{}{"name": "vanta", "version": mcpVersion()},
		})
	case "notifications/initialized", "notifications/cancelled":
		// no response
	case "ping":
		if !isNotif {
			s.reply(req.ID, map[string]interface{}{})
		}
	case "tools/list":
		s.reply(req.ID, map[string]interface{}{"tools": mcpTools()})
	case "tools/call":
		s.handleToolCall(req)
	case "resources/list":
		s.reply(req.ID, map[string]interface{}{"resources": []interface{}{
			map[string]interface{}{"uri": "vanta://spec", "name": "Vanta language spec (summary)", "mimeType": "text/markdown"},
		}})
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.URI == "vanta://spec" {
			s.reply(req.ID, map[string]interface{}{"contents": []interface{}{
				map[string]interface{}{"uri": p.URI, "mimeType": "text/markdown", "text": mcpSpecSummary()},
			}})
		} else if !isNotif {
			s.replyErr(req.ID, -32602, "unknown resource "+p.URI)
		}
	case "prompts/list":
		s.reply(req.ID, map[string]interface{}{"prompts": []interface{}{}})
	default:
		if !isNotif {
			s.replyErr(req.ID, -32601, "method not found: "+req.Method)
		}
	}
	return false
}

func mcpVersion() string {
	if v := os.Getenv("VANTA_VERSION"); v != "" {
		return v
	}
	return "dev"
}

func mcpTools() []interface{} {
	strProp := map[string]interface{}{"type": "string"}
	return []interface{}{
		map[string]interface{}{
			"name":        "vanta_check",
			"description": "Type/borrow/ownership-check a Vanta program. Pass exactly one of source (inline code) or file (path). Returns structured diagnostics with line/col spans; an empty diagnostics list means the program checks clean.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"source": strProp, "file": strProp}},
		},
		map[string]interface{}{
			"name":        "vanta_test",
			"description": "Run vanta test on a file or directory path (default current directory). Returns bounded test output and the exit code.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"path": strProp}},
		},
		map[string]interface{}{
			"name":        "vanta_symbols",
			"description": "List top-level declarations (functions, structs, enums, interfaces) of a Vanta source file or inline source, with line numbers.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"source": strProp, "file": strProp}},
		},
		map[string]interface{}{
			"name":        "vanta_run",
			"description": "Run a Vanta program with the interpreter (default) or bytecode VM (backend=fast). Bounded output (64KiB) and timeout (default 10s).",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"source":    strProp,
				"file":      strProp,
				"backend":   map[string]interface{}{"type": "string", "enum": []string{"interp", "fast"}},
				"args":      map[string]interface{}{"type": "array", "items": strProp},
				"timeoutMs": map[string]interface{}{"type": "integer"},
			}},
		},
		map[string]interface{}{
			"name":        "vanta_format",
			"description": "Format Vanta source (vanta fmt semantics) and return the formatted text.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"source": strProp}},
		},
	}
}

type mcpDiag struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
}

var mcpDiagRe = regexp.MustCompile(`^(.+?):(\d+):(\d+): (.*)$`)

func mcpParseDiags(errs []string, fallbackFile string) []mcpDiag {
	var out []mcpDiag
	for _, e := range errs {
		d := mcpDiag{Severity: "error", Message: e, File: fallbackFile}
		if m := mcpDiagRe.FindStringSubmatch(e); m != nil {
			d.File = m[1]
			d.Line, _ = strconv.Atoi(m[2])
			d.Col, _ = strconv.Atoi(m[3])
			d.Message = m[4]
		}
		out = append(out, d)
	}
	if out == nil {
		out = []mcpDiag{}
	}
	return out
}

func mcpTruncate(s string) string {
	if len(s) > mcpMaxOutput {
		return s[:mcpMaxOutput] + "\n...[truncated]"
	}
	return s
}

func (s *mcpServer) toolResult(id json.RawMessage, text string, structured interface{}, isErr bool) {
	res := map[string]interface{}{
		"content": []interface{}{map[string]interface{}{"type": "text", "text": text}},
		"isError": isErr,
	}
	if structured != nil {
		res["structuredContent"] = structured
	}
	s.reply(id, res)
}

func (s *mcpServer) handleToolCall(req *mcpRequest) {
	var p struct {
		Name      string                     `json:"name"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.replyErr(req.ID, -32602, "bad tools/call params: "+err.Error())
		return
	}
	argStr := func(k string) string {
		if rw, ok := p.Arguments[k]; ok {
			var v string
			_ = json.Unmarshal(rw, &v)
			return v
		}
		return ""
	}
	loadSource := func() (string, string, error) {
		if f := argStr("file"); f != "" {
			data, err := os.ReadFile(f)
			if err != nil {
				return "", f, err
			}
			return string(data), f, nil
		}
		if src := argStr("source"); src != "" {
			return src, "<mcp>", nil
		}
		return "", "", fmt.Errorf("pass either source or file")
	}
	switch p.Name {
	case "vanta_check":
		src, file, err := loadSource()
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		diags := mcpCheckSource(src, file)
		doc := map[string]interface{}{"diagnostics": diags}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, false)
	case "vanta_test":
		path := argStr("path")
		if path == "" {
			path = "."
		}
		var out, errBuf bytes.Buffer
		code := cmdTest([]string{path}, strings.NewReader(""), &out, &errBuf)
		text := "exit=" + strconv.Itoa(code) + "\n" + mcpTruncate(out.String()) + mcpTruncate(errBuf.String())
		s.toolResult(req.ID, text, map[string]interface{}{"exitCode": code}, code != 0)
	case "vanta_symbols":
		src, file, err := loadSource()
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		syms, perr := mcpSymbols(src, file)
		if perr != nil {
			s.toolResult(req.ID, perr.Error(), nil, true)
			return
		}
		doc := map[string]interface{}{"symbols": syms}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, false)
	case "vanta_run":
		src, file, err := loadSource()
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		backend := argStr("backend")
		if backend == "" {
			backend = "interp"
		}
		timeout := 10 * time.Second
		if rw, ok := p.Arguments["timeoutMs"]; ok {
			var ms int
			if json.Unmarshal(rw, &ms) == nil && ms > 0 {
				timeout = time.Duration(ms) * time.Millisecond
			}
		}
		var progArgs []string
		if rw, ok := p.Arguments["args"]; ok {
			_ = json.Unmarshal(rw, &progArgs)
		}
		out, runErr, timedOut := mcpRunSource(src, file, backend, progArgs, timeout)
		doc := map[string]interface{}{"stdout": out, "backend": backend, "timedOut": timedOut}
		if runErr != "" {
			doc["error"] = runErr
		}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, runErr != "")
	case "vanta_format":
		src := argStr("source")
		if src == "" {
			s.toolResult(req.ID, "pass source", nil, true)
			return
		}
		formatted, err := FormatSource(src, "<mcp>")
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		s.toolResult(req.ID, formatted, map[string]interface{}{"formatted": formatted}, false)
	default:
		s.replyErr(req.ID, -32602, "unknown tool "+p.Name)
	}
}

func mcpCheckSource(src, file string) []mcpDiag {
	prog, err := ParseSource(src, file)
	if err != nil {
		return mcpParseDiags([]string{err.Error()}, file)
	}
	return mcpParseDiags(CheckProgram(prog, file), file)
}

func mcpSymbols(src, file string) ([]map[string]interface{}, error) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return nil, err
	}
	var out []map[string]interface{}
	add := func(kind, name string, line int) {
		out = append(out, map[string]interface{}{"name": name, "kind": kind, "line": line})
	}
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			add("fn", d.Name, d.GetSpan().Line)
		case *StructDecl:
			add("struct", d.Name, d.GetSpan().Line)
		case *EnumDecl:
			add("enum", d.Name, d.GetSpan().Line)
		case *InterfaceDecl:
			add("interface", d.Name, d.GetSpan().Line)
		}
	}
	if out == nil {
		out = []map[string]interface{}{}
	}
	return out, nil
}

func mcpRunSource(src, file, backend string, args []string, timeout time.Duration) (string, string, bool) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return "", err.Error(), false
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		return "", strings.Join(errs, "\n"), false
	}
	type res struct {
		out string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		var outBuf, errBuf bytes.Buffer
		var rerr error
		if backend == "fast" {
			_, rerr = RunVMProgram(prog, file, "", strings.NewReader(""), &outBuf, &errBuf, args)
		} else {
			it := NewInterpreter(&outBuf, &errBuf, strings.NewReader(""), args)
			rerr = it.Run(prog, "")
		}
		s := outBuf.String()
		if rerr != nil {
			s += errBuf.String()
		}
		ch <- res{mcpTruncate(s), rerr}
	}()
	select {
	case r := <-ch:
		es := ""
		if r.err != nil {
			es = r.err.Error()
		}
		return r.out, es, false
	case <-time.After(timeout):
		return "", "timeout", true
	}
}

func mcpSpecSummary() string {
	if data, err := os.ReadFile("VANTA_SPEC.md"); err == nil && len(data) > 0 {
		return string(data)
	}
	return `# Vanta summary

Statically-checked systems language with four backends (interpreter,
bytecode VM, native Go, optimizing C11 --opt). Types are inferred;
annotations optional. Ownership/borrow/deep-immutability checked.
Checked int64 arithmetic (overflow is a catchable error), arbitrary
precision bigint and exact decimal. Fibers/channels, generics,
pattern matching, options/results, structs/interfaces/enums,
drop types, arenas/raw buffers under unsafe.
Build: vanta build [--opt|--native|--bytecode] file.vt -o prog (default tries opt, then native, then bytecode).
Check: vanta check file.vt. Test: vanta test [path]. Run: vanta run [--fast|--interp|--opt] file.vt.`
}
