// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeWasmHelloFixture writes the shared hello program for wasm tests.
func writeWasmHelloFixture(t *testing.T, dir string) string {
	t.Helper()
	src := filepath.Join(dir, "hello.vt")
	if err := os.WriteFile(src, []byte("print(\"hello from wasm\")\nprint(21 * 2)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestBuildWasm(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH; skipping wasm build test")
	}
	if execSrc, _ := findWasmExecJS(goBin); execSrc == "" {
		t.Skip("wasm_exec.js not found under GOROOT (lib/wasm or misc/wasm); skipping wasm build test")
	}
	dir := t.TempDir()
	src := writeWasmHelloFixture(t, dir)
	out := filepath.Join(dir, "hello.wasm")

	var stdout, stderr bytes.Buffer
	if rc := cmdBuild([]string{"--wasm", src, "-o", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("build --wasm: rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read wasm output: %v (stdout=%q stderr=%q)", err, stdout.String(), stderr.String())
	}
	if len(data) < 4 || string(data[:4]) != "\x00asm" {
		t.Fatalf("wasm output lacks \\0asm magic: % x", data[:min(8, len(data))])
	}
	htmlPath := wasmHTMLPathFor(out)
	page, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatalf("read host page %s: %v", htmlPath, err)
	}
	pageStr := string(page)
	for _, want := range []string{"hello.wasm", "wasm_exec.js", "<pre", "console.log"} {
		if !strings.Contains(pageStr, want) {
			t.Fatalf("host page missing %q:\n%s", want, pageStr)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "wasm_exec.js")); err != nil {
		t.Fatalf("wasm_exec.js not copied alongside output: %v", err)
	}

	// Execute the wasm only when node is available; never require it.
	nodeBin, nerr := exec.LookPath("node")
	if nerr != nil {
		t.Log("node not found; skipping wasm execution check")
		return
	}
	runner := filepath.Join(dir, "run.cjs")
	runnerSrc := `globalThis.require = require;
require(process.argv[2]);
const fs = require("fs");
(async () => {
  const go = new Go();
  const result = await WebAssembly.instantiate(fs.readFileSync(process.argv[3]), go.importObject);
  const instance = result.instance || result;
  await go.run(instance);
})().catch((e) => { console.error(e); process.exit(1); });
`
	if err := os.WriteFile(runner, []byte(runnerSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodeBin, runner, filepath.Join(dir, "wasm_exec.js"), out)
	nodeOut, nerr := cmd.CombinedOutput()
	if nerr != nil {
		t.Fatalf("node wasm run: %v\n%s", nerr, nodeOut)
	}
	if !strings.Contains(string(nodeOut), "hello from wasm") || !strings.Contains(string(nodeOut), "42") {
		t.Fatalf("node wasm run output = %q, want hello + 42", nodeOut)
	}
}

func TestBuildWasmConflicts(t *testing.T) {
	dir := t.TempDir()
	src := writeWasmHelloFixture(t, dir)
	cases := [][]string{
		{"--wasm", "--native", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--wasm", "--opt", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--wasm", "--bytecode", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--native", "--wasm", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--wasm", "--backend=native", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--backend=bytecode", "--wasm", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--wasm", "--target=linux/amd64", src, "-o", filepath.Join(dir, "x.wasm")},
		{"--wasm", "--target=aarch64-unknown-linux-gnu", src, "-o", filepath.Join(dir, "x.wasm")},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		if rc := cmdBuild(tc, &stdout, &stderr); rc != exitUsage {
			t.Errorf("build %v: rc=%d, want %d (usage); stdout=%q stderr=%q", tc, rc, exitUsage, stdout.String(), stderr.String())
		}
	}
}

func TestBuildWasmTargetJSWasmAccepted(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH; skipping wasm build test")
	}
	if execSrc, _ := findWasmExecJS(goBin); execSrc == "" {
		t.Skip("wasm_exec.js not found under GOROOT (lib/wasm or misc/wasm); skipping wasm build test")
	}
	dir := t.TempDir()
	src := writeWasmHelloFixture(t, dir)
	out := filepath.Join(dir, "hello.wasm")
	var stdout, stderr bytes.Buffer
	if rc := cmdBuild([]string{"--wasm", "--target=js/wasm", src, "-o", out}, &stdout, &stderr); rc != 0 {
		t.Fatalf("build --wasm --target=js/wasm: rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) < 4 || string(data[:4]) != "\x00asm" {
		t.Fatalf("wasm output: err=%v len=%d", err, len(data))
	}
}

func TestWasmHTMLPathFor(t *testing.T) {
	for in, want := range map[string]string{
		filepath.Join("a", "hello.wasm"): filepath.Join("a", "hello.html"),
		"prog":                           "prog.html",
		"prog.wasm":                      "prog.html",
	} {
		if got := wasmHTMLPathFor(in); got != want {
			t.Errorf("wasmHTMLPathFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWasmHostHTMLMissingExecStub(t *testing.T) {
	page := wasmHostHTML("hello.wasm", false, "", "wasm_exec.js not found under GOROOT /nowhere (looked in lib/wasm and misc/wasm)")
	for _, want := range []string{"hello.wasm", "__vantaWasmExecMissing", "wasm_exec.js not found", "<pre", "console.log"} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing-exec host page missing %q:\n%s", want, page)
		}
	}
}
