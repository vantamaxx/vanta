// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// `vanta mcp`: a Model Context Protocol server over stdio so coding
// agents get the Vanta toolchain as tools (check, test, symbols, run,
// format, verify, docs, build, repair) with structured, bounded
// output. Tool schemas are versioned by the `vanta-mcp/1` envelope:
// every result separates program stdout from diagnostics and carries
// typed codes, byte spans, expected/actual types, proof status, and
// backend selection where applicable. newline-delimited JSON-RPC.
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
			"description": "Run a Vanta program with the interpreter (default) or bytecode VM (backend=fast). Restricted by default (sandbox deny-all: no net/proc/write/ffi) unless sandbox=false. Bounded output (64KiB) and timeout (default 10s). stdout and stderr are returned separately.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"source":    strProp,
				"file":      strProp,
				"backend":   map[string]interface{}{"type": "string", "enum": []string{"interp", "fast"}},
				"args":      map[string]interface{}{"type": "array", "items": strProp},
				"timeoutMs": map[string]interface{}{"type": "integer"},
				"sandbox":   map[string]interface{}{"type": "boolean", "description": "default true: deny net/proc/write/ffi"},
			}},
		},
		map[string]interface{}{
			"name":        "vanta_verify",
			"description": "Static verification report: checker diagnostics plus proven/violated/unknown proof obligations with source-linked explanations (vanta-mcp/1 envelope). Unknown obligations keep runtime checks; a clean verify is not a whole-program proof.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"source": strProp, "file": strProp}},
		},
		map[string]interface{}{
			"name":        "vanta_docs",
			"description": "Exact signature/doc lookup for one symbol: a top-level declaration in the given source/file (signature as written plus preceding /// doc lines), or a builtin from the checker registry (inferred signature).",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"name": strProp, "source": strProp, "file": strProp}},
		},
		map[string]interface{}{
			"name":        "vanta_build",
			"description": "Build a standalone binary with the requested backend (opt|native|bytecode, default opt). Output defaults to a temp path (returned). stdout/stderr/exit code reported separately; no silent fallback.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"file":    strProp,
				"backend": map[string]interface{}{"type": "string", "enum": []string{"opt", "native", "bytecode"}},
				"output":  strProp,
			}},
		},
		map[string]interface{}{
			"name":        "vanta_repair",
			"description": "Dry-run automatic repairs (vanta-fix/1): structured patches with spans + source sha256, machine-applicable vs review-required. With file= and apply=true, machine-applicable patches are applied only after recheck passes (rollback otherwise).",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"source": strProp,
				"file":   strProp,
				"apply":  map[string]interface{}{"type": "boolean"},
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
	Code     string `json:"code"`
	Message  string `json:"message"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
	ByteSpan []int  `json:"byteSpan,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

var mcpDiagRe = regexp.MustCompile(`^(.+?):(\d+):(\d+): (.*)$`)

var mcpAssignRe = regexp.MustCompile(`cannot assign (.+) to '[^']*' of type (.+)$`)
var mcpExpectedRe = regexp.MustCompile(`expected (.+), got (.+)$`)

func mcpParseDiags(errs []string, fallbackFile string, src string) []mcpDiag {
	var out []mcpDiag
	starts := fixLineStarts(src)
	for _, e := range errs {
		d := mcpDiag{Severity: "error", Message: e, File: fallbackFile, Code: "VANTA099"}
		if m := mcpDiagRe.FindStringSubmatch(e); m != nil {
			d.File = m[1]
			d.Line, _ = strconv.Atoi(m[2])
			d.Col, _ = strconv.Atoi(m[3])
			d.Message = m[4]
			if off := fixOffset(starts, d.Line, d.Col); off >= 0 && src != "" {
				d.ByteSpan = []int{off, off}
			}
		}
		d.Code = diagCodeForMessage(d.Message)
		if m := mcpAssignRe.FindStringSubmatch(d.Message); m != nil {
			d.Actual, d.Expected = m[1], m[2]
		} else if m := mcpExpectedRe.FindStringSubmatch(d.Message); m != nil {
			d.Expected, d.Actual = m[1], m[2]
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
		sandbox := true
		if rw, ok := p.Arguments["sandbox"]; ok {
			var bv bool
			if json.Unmarshal(rw, &bv) == nil {
				sandbox = bv
			}
		}
		out, errOut, runErr, exitCode, timedOut := mcpRunSource(src, file, backend, progArgs, timeout, sandbox)
		doc := map[string]interface{}{"stdout": out, "stderr": errOut, "backend": backend, "timedOut": timedOut, "sandbox": sandbox, "exitCode": exitCode}
		if runErr != "" {
			doc["error"] = runErr
		}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, runErr != "" || exitCode != 0)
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
	case "vanta_verify":
		src, file, err := loadSource()
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		diags, obs, summary := mcpVerifySource(src, file)
		doc := map[string]interface{}{"schema": "vanta-mcp/1", "diagnostics": diags, "obligations": obs, "proofSummary": summary}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, false)
	case "vanta_docs":
		name := argStr("name")
		if name == "" {
			s.toolResult(req.ID, "pass name", nil, true)
			return
		}
		var src, file string
		if argStr("file") != "" || argStr("source") != "" {
			var err error
			src, file, err = loadSource()
			if err != nil {
				s.toolResult(req.ID, err.Error(), nil, true)
				return
			}
		}
		doc, errmsg := mcpDocLookup(name, src, file)
		if errmsg != "" {
			s.toolResult(req.ID, errmsg, nil, true)
			return
		}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, false)
	case "vanta_build":
		file := argStr("file")
		if file == "" {
			s.toolResult(req.ID, "pass file", nil, true)
			return
		}
		backend := argStr("backend")
		if backend == "" {
			backend = "opt"
		}
		outPath := argStr("output")
		if outPath == "" {
			dir, derr := os.MkdirTemp("", "vanta-mcp-build-*")
			if derr != nil {
				s.toolResult(req.ID, derr.Error(), nil, true)
				return
			}
			outPath = dir + "/prog"
		}
		var bout, berr bytes.Buffer
		code := cmdBuild([]string{"--" + backend, file, "-o", outPath}, &bout, &berr)
		_, statErr := os.Stat(outPath)
		doc := map[string]interface{}{"schema": "vanta-mcp/1", "backendRequested": backend, "output": outPath,
			"exitCode": code, "built": code == 0 && statErr == nil,
			"stdout": mcpTruncate(bout.String()), "stderr": mcpTruncate(berr.String())}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, code != 0)
	case "vanta_repair":
		src, file, err := loadSource()
		if err != nil {
			s.toolResult(req.ID, err.Error(), nil, true)
			return
		}
		apply := false
		if rw, ok := p.Arguments["apply"]; ok {
			_ = json.Unmarshal(rw, &apply)
		}
		doc, errmsg := mcpRepairSource(src, file, apply)
		if errmsg != "" {
			s.toolResult(req.ID, errmsg, doc, true)
			return
		}
		txt, _ := json.Marshal(doc)
		s.toolResult(req.ID, string(txt), doc, false)
	default:
		s.replyErr(req.ID, -32602, "unknown tool "+p.Name)
	}
}

func mcpCheckSource(src, file string) []mcpDiag {
	prog, err := ParseSource(src, file)
	if err != nil {
		return mcpParseDiags([]string{err.Error()}, file, src)
	}
	return mcpParseDiags(CheckProgram(prog, file), file, src)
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

func mcpRunSource(src, file, backend string, args []string, timeout time.Duration, sandbox bool) (string, string, string, int, bool) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return "", "", err.Error(), 1, false
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		return "", strings.Join(errs, "\n"), "check failed", 1, false
	}
	var sb *SandboxConfig
	if sandbox {
		sb = &SandboxConfig{Enabled: true, TimeLimitSec: timeout.Seconds(), OutputLimitBytes: mcpMaxOutput}
	}
	type res struct {
		out, serr string
		code      int
	}
	ch := make(chan res, 1)
	go func() {
		var outBuf, errBuf bytes.Buffer
		code := execProgramSandbox(prog, file, backend == "fast", strings.NewReader(""), &outBuf, &errBuf, args, sb)
		ch <- res{mcpTruncate(outBuf.String()), mcpTruncate(errBuf.String()), code}
	}()
	select {
	case r := <-ch:
		es := ""
		if r.code != 0 {
			es = "program exited " + strconv.Itoa(r.code)
		}
		return r.out, r.serr, es, r.code, false
	case <-time.After(timeout):
		return "", "", "timeout", -1, true
	}
}

func mcpVerifySource(src, file string) ([]mcpDiag, []map[string]any, ProofSummary) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return mcpParseDiags([]string{err.Error()}, file, src), []map[string]any{}, ProofSummary{}
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	diags := mcpParseDiags(errs, file, src)
	if chk == nil || chk.Verify == nil {
		return diags, []map[string]any{}, ProofSummary{}
	}
	obs := ProofObligationsJSON(chk.Verify)
	if obs == nil {
		obs = []map[string]any{}
	}
	return diags, obs, chk.Verify.ProofSummary()
}

func mcpDocLookup(name, src, file string) (map[string]interface{}, string) {
	if src != "" {
		if prog, err := ParseSource(src, file); err == nil {
			lines := strings.Split(src, "\n")
			for _, st := range prog {
				var dname string
				var line int
				switch d := st.(type) {
				case *FnDecl:
					dname, line = d.Name, d.GetSpan().Line
				case *StructDecl:
					dname, line = d.Name, d.GetSpan().Line
				case *EnumDecl:
					dname, line = d.Name, d.GetSpan().Line
				case *InterfaceDecl:
					dname, line = d.Name, d.GetSpan().Line
				default:
					continue
				}
				if dname != name {
					continue
				}
				sig := ""
				for i := line - 1; i < len(lines) && i < line+3; i++ {
					sig += lines[i]
					if strings.Contains(lines[i], "{") {
						break
					}
					sig += " "
				}
				var docLines []string
				for i := line - 2; i >= 0 && strings.HasPrefix(strings.TrimSpace(lines[i]), "///"); i-- {
					docLines = append([]string{strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "///"))}, docLines...)
				}
				return map[string]interface{}{"schema": "vanta-mcp/1", "name": name, "kind": "declaration",
					"source": "file", "file": file, "line": line,
					"signature": strings.TrimSpace(sig), "doc": strings.Join(docLines, "\n")}, ""
			}
		}
	}
	if ft, ok := builtinCheckSigs[name]; ok && ft != nil {
		return map[string]interface{}{"schema": "vanta-mcp/1", "name": name, "kind": "builtin",
			"source": "builtin registry", "signature": name + " : " + ft.String()}, ""
	}
	return nil, fmt.Sprintf("symbol %q not found in given source or builtin registry (pass source/file containing its declaration, or a builtin name)", name)
}

func mcpRepairSource(src, file string, apply bool) (map[string]interface{}, string) {
	patches := collectFixPatches(src, file)
	plist := make([]map[string]interface{}, 0, len(patches))
	for _, p := range patches {
		pm := map[string]interface{}{"code": p.Code, "kind": p.Kind, "reason": p.Reason, "message": p.Message,
			"span": map[string]interface{}{"startByte": p.Span.StartByte, "endByte": p.Span.EndByte,
				"start": map[string]interface{}{"line": p.Span.Start.Line, "col": p.Span.Start.Col},
				"end":   map[string]interface{}{"line": p.Span.End.Line, "col": p.Span.End.Col}}}
		if p.Replacement != "" {
			pm["replacement"] = p.Replacement
		}
		plist = append(plist, pm)
	}
	doc := map[string]interface{}{"schema": "vanta-fix/1", "file": file, "sourceSha256": fixSHA256(src),
		"patches": plist, "applied": false}
	if !apply {
		return doc, ""
	}
	if argFileIsSource(file) || file == "<mcp>" {
		return doc, "apply requires file= (inline source cannot be written back)"
	}
	out, ok := applyFixRechecked(src, file, patches)
	if !ok {
		doc["rolledBack"] = true
		return doc, "recheck failed; original file retained"
	}
	if err := os.WriteFile(file, []byte(out), 0o644); err != nil {
		return doc, err.Error()
	}
	doc["applied"] = true
	return doc, ""
}

func argFileIsSource(file string) bool { return file == "<mcp>" || file == "" }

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
