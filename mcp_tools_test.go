// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mcpCallLine(t *testing.T, id int, name string, args map[string]interface{}) string {
	t.Helper()
	b, err := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]interface{}{"name": name, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMCPToolSchemasStable(t *testing.T) {
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	})
	list := mcpCallResult(t, resps[1])["tools"].([]interface{})
	want := map[string]bool{
		"vanta_check": true, "vanta_test": true, "vanta_symbols": true,
		"vanta_run": true, "vanta_format": true, "vanta_verify": true,
		"vanta_docs": true, "vanta_build": true, "vanta_repair": true,
	}
	got := map[string]bool{}
	for _, ti := range list {
		m := ti.(map[string]interface{})
		got[m["name"].(string)] = true
		if d, _ := m["description"].(string); d == "" {
			t.Fatalf("tool %v missing description", m["name"])
		}
		schema, _ := m["inputSchema"].(map[string]interface{})
		if schema["type"] != "object" {
			t.Fatalf("tool %v schema type=%v", m["name"], schema["type"])
		}
	}
	for w := range want {
		if !got[w] {
			t.Fatalf("missing tool %s in %v", w, got)
		}
	}
}

func TestMCPVerifyTool(t *testing.T) {
	src := "let xs = [10, 20, 30]\nprint(xs[99])\n"
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_verify", map[string]interface{}{"source": src}),
	})
	sc := mcpStructured(t, resps[1])
	if sc["schema"] != "vanta-mcp/1" {
		t.Fatalf("schema=%v", sc["schema"])
	}
	summary, _ := sc["proofSummary"].(map[string]interface{})
	if summary == nil || summary["violated"].(float64) < 1 {
		t.Fatalf("proofSummary=%v", sc["proofSummary"])
	}
	obs, _ := sc["obligations"].([]interface{})
	if len(obs) == 0 {
		t.Fatal("no obligations returned")
	}
	first := obs[0].(map[string]interface{})
	if first["explanation"] == nil {
		t.Fatalf("obligation missing explanation: %v", first)
	}
}

func TestMCPDocsTool(t *testing.T) {
	src := "/// Adds two ints.\nfn add(a: int, b: int) -> int { return a + b }\n"
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_docs", map[string]interface{}{"name": "add", "source": src}),
		mcpCallLine(t, 3, "vanta_docs", map[string]interface{}{"name": "len"}),
	})
	sc := mcpStructured(t, resps[1])
	if sc["signature"] == nil || !strings.Contains(sc["signature"].(string), "fn add") {
		t.Fatalf("signature=%v", sc["signature"])
	}
	if !strings.Contains(mcpStructured(t, resps[1])["doc"].(string), "Adds two ints") {
		t.Fatalf("doc=%v", sc["doc"])
	}
	sc2 := mcpStructured(t, resps[2])
	if sc2["kind"] != "builtin" || !strings.Contains(sc2["signature"].(string), "len") {
		t.Fatalf("builtin doc=%v", sc2)
	}
}

func TestMCPRepairToolApply(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "main.vt")
	src := "let counter = 41\nprint(couter + 1)\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_repair", map[string]interface{}{"file": file}),
		mcpCallLine(t, 3, "vanta_repair", map[string]interface{}{"file": file, "apply": true}),
	})
	sc := mcpStructured(t, resps[1])
	if sc["sourceSha256"] != fixSHA256(src) {
		t.Fatalf("hash=%v", sc["sourceSha256"])
	}
	patches, _ := sc["patches"].([]interface{})
	if len(patches) != 1 || patches[0].(map[string]interface{})["kind"] != "machine-applicable" {
		t.Fatalf("patches=%v", sc["patches"])
	}
	if mcpStructured(t, resps[2])["applied"] != true {
		t.Fatalf("apply result=%v", resps[2])
	}
	data, _ := os.ReadFile(file)
	if !strings.Contains(string(data), "print(counter + 1)") {
		t.Fatalf("file not fixed: %q", data)
	}
}

func TestMCPRunSandboxDefault(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "probe.txt")
	src := "import \"io\"\nio.write_file(\"" + probe + "\", \"x\")\nprint(\"wrote\")\n"
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_run", map[string]interface{}{"source": src}),
	})
	denied := mcpStructured(t, resps[1])
	if denied["exitCode"].(float64) == 0 || !strings.Contains(denied["stderr"].(string), "sandbox") {
		t.Fatalf("default run must be sandbox-denied: %v", denied)
	}
	if _, err := os.Stat(probe); err == nil {
		t.Fatal("probe file created under sandbox")
	}
	resps = mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_run", map[string]interface{}{"source": src, "sandbox": false}),
	})
	allowed := mcpStructured(t, resps[1])
	if allowed["exitCode"].(float64) != 0 || !strings.Contains(allowed["stdout"].(string), "wrote") {
		t.Fatalf("sandbox=false run should succeed: %v", allowed)
	}
}

func TestMCPBuildTool(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain required for bytecode build")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "hello.vt")
	if err := os.WriteFile(file, []byte("print(\"built-ok\")\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "prog")
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		mcpCallLine(t, 2, "vanta_build", map[string]interface{}{"file": file, "backend": "bytecode", "output": out}),
	})
	sc := mcpStructured(t, resps[1])
	if sc["built"] != true || sc["exitCode"].(float64) != 0 {
		t.Fatalf("build result=%v", sc)
	}
	// Note: do not execute the artifact here — a bytecode build embeds
	// the current executable, which under `go test` is the test binary
	// itself (executing it would recurse into the suite). Bytecode
	// execution is covered by TestSecBuild* with a real vanta binary.
	if fi, err := os.Stat(out); err != nil || fi.Size() == 0 {
		t.Fatalf("output missing/empty: %v %v", fi, err)
	}
}
