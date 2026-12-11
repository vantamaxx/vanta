// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func mcpSession(t *testing.T, lines []string) []map[string]interface{} {
	t.Helper()
	var in, out bytes.Buffer
	for _, l := range lines {
		in.WriteString(l + "\n")
	}
	if rc := cmdMCP(&in, &out, &bytes.Buffer{}); rc != 0 {
		t.Fatalf("cmdMCP rc=%d", rc)
	}
	var resps []map[string]interface{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad response line %q: %v", l, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func mcpCallResult(t *testing.T, resp map[string]interface{}) map[string]interface{} {
	t.Helper()
	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("no result in %v", resp)
	}
	return result
}

func mcpStructured(t *testing.T, resp map[string]interface{}) map[string]interface{} {
	t.Helper()
	sc, ok := mcpCallResult(t, resp)["structuredContent"].(map[string]interface{})
	if !ok {
		t.Fatalf("no structuredContent in %v", resp)
	}
	return sc
}

func TestMCPCheckRepairLoop(t *testing.T) {
	bad := map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]interface{}{
		"name": "vanta_check", "arguments": map[string]interface{}{"source": "let x: int = \"s\"\nprint(x)\n"},
	}}
	badJSON, _ := json.Marshal(bad)
	good := map[string]interface{}{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]interface{}{
		"name": "vanta_check", "arguments": map[string]interface{}{"source": "let x: int = 3\nprint(x)\n"},
	}}
	goodJSON, _ := json.Marshal(good)
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		string(badJSON),
		string(goodJSON),
	})
	if len(resps) != 3 {
		t.Fatalf("want 3 responses (init + 2 calls), got %d: %v", len(resps), resps)
	}
	diags, _ := mcpStructured(t, resps[1])["diagnostics"].([]interface{})
	if len(diags) == 0 {
		t.Fatalf("bad program produced no diagnostics: %v", resps[1])
	}
	d0 := diags[0].(map[string]interface{})
	if d0["line"] != float64(1) {
		t.Fatalf("diagnostic line = %v, want 1 (%v)", d0["line"], d0)
	}
	diags2, _ := mcpStructured(t, resps[2])["diagnostics"].([]interface{})
	if len(diags2) != 0 {
		t.Fatalf("fixed program still has diagnostics: %v", diags2)
	}
}

func TestMCPToolsListAndRun(t *testing.T) {
	run := map[string]interface{}{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]interface{}{
		"name": "vanta_run", "arguments": map[string]interface{}{"source": "print(\"hi\", 1 + 2)\n"},
	}}
	runJSON, _ := json.Marshal(run)
	resps := mcpSession(t, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		string(runJSON),
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"vanta_symbols","arguments":{"source":"fn f() { return 1 }\nstruct P { x: int }\n"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"vanta_format","arguments":{"source":"let   x=1\n"}}}`,
	})
	tools, _ := mcpCallResult(t, resps[0])["tools"].([]interface{})
	names := map[string]bool{}
	for _, tw := range tools {
		names[tw.(map[string]interface{})["name"].(string)] = true
	}
	for _, want := range []string{"vanta_check", "vanta_test", "vanta_symbols", "vanta_run", "vanta_format"} {
		if !names[want] {
			t.Fatalf("tools/list missing %s (have %v)", want, names)
		}
	}
	sc := mcpStructured(t, resps[1])
	if sc["stdout"] != "hi 3\n" {
		t.Fatalf("run stdout = %q", sc["stdout"])
	}
	syms, _ := mcpStructured(t, resps[2])["symbols"].([]interface{})
	if len(syms) != 2 {
		t.Fatalf("symbols = %v", syms)
	}
	fv := mcpCallResult(t, resps[3])
	if fv["isError"] == true {
		t.Fatalf("format failed: %v", fv)
	}
}
