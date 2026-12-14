// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// cmdBuildWasm is the int-returning form of the --wasm build mode.
func cmdBuildWasm(args []string, stdout, stderr io.Writer) int {
	return cmdBuildWasmMode(args, stdout, stderr).rc
}

func cmdBuildWasmMode(args []string, stdout, stderr io.Writer) buildOutcome {
	return cmdBuildWasmModeSandbox(args, stdout, stderr, nil)
}

// cmdBuildWasmModeSandbox transpiles Vanta to Go (exactly like --native)
// and builds the generated module with GOOS=js GOARCH=wasm. Alongside the
// .wasm output it writes a sibling .html host page and, when the Go
// toolchain ships it, copies wasm_exec.js next to the output. See
// docs/web-targets.md for the known limits (main() return exits the wasm
// instance; no DOM bindings; Go js/wasm stdlib surface only).
func cmdBuildWasmModeSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) buildOutcome {
	var file, out, target string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" && i+1 < len(args) {
			out = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--target=") {
			target = strings.TrimPrefix(a, "--target=")
			continue
		}
		if a == "--target" && i+1 < len(args) {
			target = args[i+1]
			i++
			continue
		}
		if a == "--reproducible" {
			continue // --opt-only flag; ignored by the Go toolchain build
		}
		if a == "--wasm" {
			continue // normally consumed by cmdBuildMode before dispatch
		}
		if v, next, isBackend := backendFlagValue(args, i); isBackend {
			if v != "wasm" {
				msg := fmt.Sprintf("vanta build --wasm: conflicting backend flags (wasm and --backend=%s)", v)
				fmt.Fprintln(stderr, msg)
				return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
			}
			i = next - 1
			continue
		}
		if a == "--native" || a == "--opt" || a == "--bytecode" {
			msg := fmt.Sprintf("vanta build --wasm: conflicting backend flags (wasm and %s)", a)
			fmt.Fprintln(stderr, msg)
			return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
		}
		if file == "" {
			file = a
		}
	}
	// --wasm pins the Go target; an explicit --target is only accepted
	// when it restates that pin.
	if target != "" && target != "js/wasm" {
		msg := fmt.Sprintf("vanta build --wasm: unsupported --target %q: --wasm always builds GOOS=js GOARCH=wasm (pass --target=js/wasm or omit --target)", target)
		fmt.Fprintln(stderr, msg)
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta build --wasm: missing file\n\nUsage: vanta build --wasm <file.vt> [-o <out.wasm>]\n")
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --wasm: missing file")}}
	}
	ioFail := func(err error) buildOutcome {
		fmt.Fprintln(stderr, "vanta build --wasm:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{ioDiag(err.Error())}}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		msg := "`go` toolchain not found in PATH (required for wasm builds)"
		fmt.Fprintln(stderr, "vanta build --wasm:", msg)
		return buildOutcome{rc: exitToolchain, kind: errKindToolchain, diags: []jsonDiagnostic{{Code: "VANTA091", Severity: "error", Message: msg}}}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ioFail(err)
	}
	srcText := string(data)
	prog, err := ParseSource(srcText, file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), srcText))
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{makeJSONDiag(err.Error(), srcText, file, "VANTA030")}}
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, srcText))
		}
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: diagsFromCheckerErrs(errs, srcText, file)}
	}
	if sb.Active() && !sb.AllowFFI {
		if name := sandboxExternName(prog); name != "" {
			msg := fmt.Sprintf("%s: extern fn %q (rebuild with --allow-ffi to permit)", sandboxErrFFI, name)
			fmt.Fprintf(stderr, "vanta build --wasm: %s\n", msg)
			return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA092", Severity: "error", Message: msg, Capability: "ffi"}}}
		}
	}
	// Reuse the --native transpilation pipeline. The sandbox variant is
	// deliberately not used: its generated limits helper calls OS
	// syscalls that do not exist under js/wasm (the browser sandbox
	// replaces it). A project-local ffi.go is likewise not copied:
	// cgo/FFI does not exist in the wasm target.
	src, err := TranspileProgram(prog, file)
	if err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		kind := classifyError(err)
		return buildOutcome{rc: exitCodeForKind(kind), kind: kind, diags: diagsFromError(err, srcText, file)}
	}
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)) + ".wasm"
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build --wasm:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: err.Error()}}}
	}
	dir, err := os.MkdirTemp("", "vanta-wasm-*")
	if err != nil {
		return ioFail(err)
	}
	goFile := filepath.Join(dir, "main.go")
	keepNative := os.Getenv("VANTA_KEEP_NATIVE") != ""
	if err := os.WriteFile(goFile, []byte(src), 0644); err != nil {
		os.RemoveAll(dir)
		return ioFail(err)
	}
	if keepNative {
		fmt.Fprintf(stdout, "wasm source: %s\n", goFile)
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module vanta_native\n\ngo 1.23\n"), 0644)
	cmd := exec.Command(goBin, "build", "-o", absOut(out), ".")
	cmd.Dir = dir
	{
		env := make([]string, 0, len(os.Environ())+3)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "GOOS=") || strings.HasPrefix(kv, "GOARCH=") || strings.HasPrefix(kv, "CGO_ENABLED=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env, "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
		cmd.Env = env
	}
	goOut, runErr := cmd.CombinedOutput()
	if runErr != nil {
		io.WriteString(stderr, string(goOut))
		fmt.Fprintln(stderr, "vanta build --wasm: go build failed")
		keepBase := strings.TrimSuffix(filepath.Base(out), ".wasm")
		keep := filepath.Join(filepath.Dir(absOut(out)), keepBase+".wasm.go")
		os.WriteFile(keep, []byte(src), 0644)
		fmt.Fprintf(stderr, "generated Go source kept at %s\n", keep)
		if !keepNative {
			os.RemoveAll(dir)
		}
		msg := strings.TrimSpace(string(goOut))
		if msg == "" {
			msg = "go build failed"
		}
		return buildOutcome{rc: exitToolchain, kind: errKindToolchain, diags: []jsonDiagnostic{{Code: "VANTA091", Severity: "error", Message: msg}}}
	}
	if !keepNative {
		os.RemoveAll(dir)
	}
	// Host page (+ wasm_exec.js copy when the toolchain ships it).
	htmlPath, execSrc, execNote, herr := writeWasmHostPage(out, goBin)
	if herr != nil {
		fmt.Fprintln(stderr, "vanta build --wasm:", herr)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: herr.Error()}}}
	}
	fmt.Fprintf(stdout, "built %s (%s, wasm/js)\n", out, file)
	fmt.Fprintf(stdout, "wrote %s (host page)\n", htmlPath)
	if execSrc != "" {
		fmt.Fprintf(stdout, "copied wasm_exec.js (from %s)\n", execSrc)
	} else if execNote != "" {
		fmt.Fprintln(stderr, "vanta build --wasm: warning:", execNote)
	}
	return buildOutcome{rc: exitOK}
}

// findWasmExecJS locates wasm_exec.js under `go env GOROOT`, checking
// lib/wasm (current Go layout) then misc/wasm (pre-1.24 layout). It
// returns "" when the toolchain ships neither (or GOROOT cannot be
// determined).
func findWasmExecJS(goBin string) (path, goroot string) {
	out, err := exec.Command(goBin, "env", "GOROOT").Output()
	if err != nil {
		return "", ""
	}
	goroot = strings.TrimSpace(string(out))
	if goroot == "" {
		return "", ""
	}
	for _, sub := range []string{filepath.Join("lib", "wasm", "wasm_exec.js"), filepath.Join("misc", "wasm", "wasm_exec.js")} {
		cand := filepath.Join(goroot, sub)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, goroot
		}
	}
	return "", goroot
}

// wasmHTMLPathFor maps an output path to its host-page path: the .wasm
// suffix is replaced by .html (hello.wasm -> hello.html); any other
// output name gains a .html suffix (prog -> prog.html). An output
// literally named *.html would collide with the wasm itself, so it
// gains a .html suffix instead (x.html -> x.html.html).
func wasmHTMLPathFor(out string) string {
	if strings.HasSuffix(out, ".wasm") {
		return strings.TrimSuffix(out, ".wasm") + ".html"
	}
	return out + ".html"
}

// writeWasmHostPage writes the sibling HTML host page for out and copies
// wasm_exec.js next to out when one is found under GOROOT. It returns
// the html path, the wasm_exec.js source path actually copied ("" when
// none was copied), and a human note explaining a missing/copy-failed
// wasm_exec.js. The page always pulls in wasm_exec.js by that relative
// name; when no copy could be made it also carries a stub + note so the
// page explains itself instead of failing obscurely.
func writeWasmHostPage(out, goBin string) (htmlPath, copiedFrom, note string, err error) {
	htmlPath = wasmHTMLPathFor(out)
	wasmBase := filepath.Base(out)
	execSrc, goroot := findWasmExecJS(goBin)
	execFound := false
	if execSrc != "" {
		dest := filepath.Join(filepath.Dir(absOut(out)), "wasm_exec.js")
		if absOut(execSrc) != dest {
			data, rerr := os.ReadFile(execSrc)
			if rerr != nil {
				note = fmt.Sprintf("could not read %s (%v); copy wasm_exec.js next to %s manually", execSrc, rerr, htmlPath)
			} else if werr := os.WriteFile(dest, data, 0644); werr != nil {
				note = fmt.Sprintf("could not copy wasm_exec.js to %s (%v); copy %s there manually", dest, werr, execSrc)
			} else {
				execFound = true
				copiedFrom = execSrc
			}
		} else {
			execFound = true
			copiedFrom = execSrc
		}
	}
	if !execFound && note == "" {
		if goroot != "" {
			note = fmt.Sprintf("wasm_exec.js not found under GOROOT %s (looked in lib/wasm and misc/wasm); the host page includes a stub — copy wasm_exec.js from a Go distribution next to %s to run it", goroot, htmlPath)
		} else {
			note = fmt.Sprintf("could not determine GOROOT (`go env GOROOT` failed); the host page includes a stub — copy wasm_exec.js from a Go distribution next to %s to run it", htmlPath)
		}
	}
	page := wasmHostHTML(wasmBase, execFound, copiedFrom, note)
	if werr := os.WriteFile(htmlPath, []byte(page), 0644); werr != nil {
		return htmlPath, copiedFrom, note, werr
	}
	return htmlPath, copiedFrom, note, nil
}

// wasmHostHTML renders the host page. execFound reports whether a real
// wasm_exec.js is available next to the page; copiedFrom/note feed the
// explanatory comment and the visible missing-file message.
func wasmHostHTML(wasmBase string, execFound bool, copiedFrom, note string) string {
	wasmJSON, _ := json.Marshal(wasmBase)
	title := strings.TrimSuffix(wasmBase, ".wasm")
	if title == "" {
		title = wasmBase
	}
	var execScript, execComment, execNoteHTML string
	if execFound {
		execScript = `<script src="wasm_exec.js"></script>`
		if copiedFrom != "" {
			execComment = "<!-- wasm_exec.js copied from " + html.EscapeString(copiedFrom) + " -->\n"
		}
	} else {
		execScript = `<script>
// Stub: no wasm_exec.js was copied next to this page (see note below).
// This placeholder only flags the problem; the runner script reports it.
window.__vantaWasmExecMissing = true;
</script>`
		execComment = "<!-- wasm_exec.js NOT FOUND next to this page; see the note rendered in the page. -->\n"
		if note != "" {
			execNoteHTML = "\n<p><strong>wasm_exec.js missing:</strong> " + html.EscapeString(note) + "</p>"
		}
	}
	const tmpl = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>__TITLE__</title>
</head>
<body>
<h1>__TITLE__</h1>
__EXECNOTE__
<pre id="output"></pre>
__EXECCOMMENT____EXECSCRIPT__
<script>
"use strict";
// Capture console output into the <pre> above (Go's js/wasm runtime
// writes the program's stdout/stderr through console.log/console.error).
const outputEl = document.getElementById("output");
function appendArgs(args) {
  const parts = [];
  for (const a of args) {
    parts.push(typeof a === "string" ? a : String(a));
  }
  outputEl.textContent += parts.join(" ") + "\n";
}
const originalLog = console.log.bind(console);
console.log = function (...args) { originalLog(...args); appendArgs(args); };
const originalError = console.error.bind(console);
console.error = function (...args) { originalError(...args); appendArgs(args); };

async function runVanta() {
  if (typeof Go === "undefined") {
    outputEl.textContent += "wasm_exec.js was not found next to this page.\n" +
      "Copy it from your Go distribution (GOROOT/lib/wasm/wasm_exec.js, " +
      "or GOROOT/misc/wasm/wasm_exec.js on older Go) into this directory " +
      "and reload.\n";
    return;
  }
  const go = new Go();
  go.argv = ["vanta-wasm"];
  const wasmFile = __WASMFILE__;
  let result;
  try {
    result = await WebAssembly.instantiateStreaming(fetch(wasmFile), go.importObject);
  } catch (e) {
    // instantiateStreaming needs the application/wasm MIME type; fall
    // back to instantiating the raw bytes (e.g. plain static servers).
    const response = await fetch(wasmFile);
    const bytes = await response.arrayBuffer();
    result = await WebAssembly.instantiate(bytes, go.importObject);
  }
  outputEl.textContent += "[running " + wasmFile + "]\n";
  await go.run(result.instance);
  outputEl.textContent += "[program exited]\n";
}
runVanta().catch(function (err) {
  originalError(err);
  outputEl.textContent += "[failed to start: " + String(err) + "]\n";
});
</script>
</body>
</html>
`
	page := tmpl
	page = strings.ReplaceAll(page, "__TITLE__", html.EscapeString(title))
	page = strings.ReplaceAll(page, "__EXECNOTE__", execNoteHTML)
	page = strings.ReplaceAll(page, "__EXECCOMMENT__", execComment)
	page = strings.ReplaceAll(page, "__EXECSCRIPT__", execScript)
	page = strings.ReplaceAll(page, "__WASMFILE__", string(wasmJSON))
	return page
}
