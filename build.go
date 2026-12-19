// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var trailerMagic = []byte("VANTAVM1")

func init() {
	gob.Register(int64(0))
	gob.Register(float64(0))
	gob.Register("")
	gob.Register([]string{})
	gob.Register(&VMFunction{})
	gob.Register(&StructTypeVal{})
	gob.Register(&EnumTypeVal{})
}

// SerializeProgram encodes a compiled program for standalone binaries.
func SerializeProgram(p *Program) ([]byte, error) {
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func DeserializeProgram(data []byte) (*Program, error) {
	dec := gob.NewDecoder(bytes.NewReader(data))
	var p Program
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	p.RebuildIndexes()
	return &p, nil
}

// readEmbeddedProgram checks whether the current executable carries an
// appended Vanta bytecode payload. Returns nil if not.
func readEmbeddedProgram() *Program {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	f, err := os.Open(exe)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() < 16 {
		return nil
	}
	trailer := make([]byte, 16)
	if _, err := f.ReadAt(trailer, st.Size()-16); err != nil {
		return nil
	}
	if !bytes.Equal(trailer[8:], trailerMagic) {
		return nil
	}
	payloadLen := binary.LittleEndian.Uint64(trailer[:8])
	if payloadLen == 0 || payloadLen > uint64(st.Size()) {
		return nil
	}
	payload := make([]byte, payloadLen)
	if _, err := f.ReadAt(payload, st.Size()-16-int64(payloadLen)); err != nil {
		return nil
	}
	p, err := DeserializeProgram(payload)
	if err != nil {
		return nil
	}
	return p
}

// strictContractFailure is the collecting form of the --strict gate
// for `vanta build` (spelled --strict-contracts before Milestone B;
// both spellings accepted): it parses and checks the build's input
// file and rejects it iff the verifier proves a
// bounds/contract/overflow/shift violation. Unknown obligations
// never reject. It returns ok=false with structured diagnostics and
// the human text (FormatDiagnostic blocks joined by newlines).
func strictContractFailure(args []string) (ok bool, diags []jsonDiagnostic, human string) {
	file := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" || a == "--pgo-generate" || a == "--pgo-use" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		file = a
		break
	}
	if file == "" {
		return true, nil, ""
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return true, nil, ""
	}
	src := string(data)
	prog, err := ParseSource(src, file)
	if err != nil {
		return false, []jsonDiagnostic{makeJSONDiag(err.Error(), src, file, "VANTA030")}, FormatDiagnostic(err.Error(), src)
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		var hs []string
		for _, e := range errs {
			hs = append(hs, FormatDiagnostic(e, src))
		}
		return false, diagsFromCheckerErrs(errs, src, file), strings.Join(hs, "\n")
	}
	if chk != nil && chk.Verify != nil {
		if lines := chk.Verify.StrictViolations(); len(lines) > 0 {
			var hs []string
			for _, sv := range lines {
				hs = append(hs, FormatDiagnostic(sv, src))
			}
			return false, diagsFromCheckerErrs(lines, src, file), strings.Join(hs, "\n")
		}
	}
	return true, nil, ""
}

func checkStrictContracts(args []string, stderr io.Writer) bool {
	ok, _, human := strictContractFailure(args)
	if !ok {
		fmt.Fprintln(stderr, human)
	}
	return ok
}

// checkStrict is the --strict gate under its Milestone B name.
func checkStrict(args []string, stderr io.Writer) bool {
	return checkStrictContracts(args, stderr)
}

// buildOutcome is a build subcommand's result: exit code (already
// mapped through exitCodeForKind), failure classification, and
// structured diagnostics. Human output still goes to the writers the
// subcommand was given.
type buildOutcome struct {
	rc    int
	kind  errorKind
	diags []jsonDiagnostic
}

type failedAttempt struct {
	backend string
	outcome buildOutcome
}

func makeFallback(failed []failedAttempt, used string) *jsonFallback {
	fb := &jsonFallback{Used: used, Reason: "compile-error"}
	var details []string
	for i, f := range failed {
		fb.Attempted = append(fb.Attempted, f.backend)
		if i == 0 {
			fb.Reason = fallbackReasonForKind(f.outcome.kind)
		}
		if m := firstDiagMessage(f.outcome.diags); m != "" {
			details = append(details, m)
		}
	}
	fb.Detail = strings.Join(details, "; ")
	return fb
}

func warningDiags(failed []failedAttempt) []jsonDiagnostic {
	var out []jsonDiagnostic
	for _, f := range failed {
		for _, d := range f.outcome.diags {
			d.Severity = "warning"
			out = append(out, d)
		}
	}
	return out
}

func cmdBuildOpt(args []string, stdout, stderr io.Writer) int {
	return cmdBuildOptMode(args, stdout, stderr).rc
}

func cmdBuildNative(args []string, stdout, stderr io.Writer) int {
	return cmdBuildNativeMode(args, stdout, stderr).rc
}

func cmdBuildBytecode(args []string, stdout, stderr io.Writer) int {
	return cmdBuildBytecodeMode(args, stdout, stderr).rc
}

// Int-returning sandbox variants (the pre-Mode API, kept for tests/callers
// that do not need structured buildOutcome diagnostics).
func cmdBuildOptSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) int {
	return cmdBuildOptModeSandbox(args, stdout, stderr, sb).rc
}

func cmdBuildNativeSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) int {
	return cmdBuildNativeModeSandbox(args, stdout, stderr, sb).rc
}

func cmdBuildBytecodeSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) int {
	return cmdBuildBytecodeModeSandbox(args, stdout, stderr, sb).rc
}

func buildBackendFunc(name string) func([]string, io.Writer, io.Writer) buildOutcome {
	return buildBackendFuncSandbox(name, nil)
}

func buildBackendFuncSandbox(name string, sb *SandboxConfig) func([]string, io.Writer, io.Writer) buildOutcome {
	switch name {
	case "opt":
		return func(a []string, o, e io.Writer) buildOutcome { return cmdBuildOptModeSandbox(a, o, e, sb) }
	case "wasm":
		return func(a []string, o, e io.Writer) buildOutcome { return cmdBuildWasmModeSandbox(a, o, e, sb) }
	case "native":
		return func(a []string, o, e io.Writer) buildOutcome { return cmdBuildNativeModeSandbox(a, o, e, sb) }
	default:
		return func(a []string, o, e io.Writer) buildOutcome { return cmdBuildBytecodeModeSandbox(a, o, e, sb) }
	}
}

// cmdBuildMode is cmdBuild with --json/--backend/--no-fallback support.
//
// --backend=<opt|native|bytecode|wasm> (or --opt/--native/--bytecode/
// --wasm) selects exactly one backend. --wasm is never part of the
// fallback chain: it either builds (GOOS=js GOARCH=wasm) or fails.
// With no selection the chain is opt -> native ->
// bytecode (native -> bytecode with --target=), unless --no-fallback is
// given, in which case only the first chain backend is tried. A fallback
// emits the existing human notice plus the stable line
// `vanta: fallback <from>-><to> reason=<unsupported-feature|toolchain-missing|compile-error>`,
// or the JSON fallback object under --json.
func cmdBuildMode(args []string, stdout, stderr io.Writer, mode cliMode) int {
	strictContracts := false
	reproducible := false
	selected := mode.backend
	noFallback := mode.noFallback
	jsonFlag := mode.json
	var rest []string
	sb, sbRest, serr := extractSandboxFlags(args)
	if serr != nil {
		fmt.Fprintln(stderr, serr)
		return 2
	}
	args = sbRest
	args, sep := dropArgSeparator(args)
	// Pre-scan for --json (before `--`) so usage errors emitted while
	// still parsing flags can use the JSON form.
	scanEnd := len(args)
	if sep >= 0 {
		scanEnd = sep
	}
	for _, a := range args[:scanEnd] {
		if a == "--json" {
			jsonFlag = true
		}
	}
	usageErr := func(msg string) int {
		if jsonFlag {
			rep := newJSONReport("build", false)
			rep.Diagnostics = []jsonDiagnostic{usageDiag(msg)}
			writeJSONReport(stderr, rep)
			return exitUsage
		}
		fmt.Fprintf(stderr, "%s\n\nUsage: vanta build [--opt|--native|--bytecode|--wasm] [--backend=<opt|native|bytecode|wasm>] [--no-fallback] [--json] [--target=<triple|goos/goarch>] [--reproducible] [--lto|--vec|--pgo-generate=<dir>|--pgo-use=<profdata>] <file.vt> [-o <prog>]\n", msg)
		return exitUsage
	}
	setSelected := func(v string) bool {
		if selected != "" && selected != v {
			return false
		}
		selected = v
		return true
	}
	// Measured --opt tuning flags (--lto/--vec/--pgo-generate/--pgo-use):
	// kept in rest for the opt subcommand to parse, but validated and
	// recorded here so they imply the opt backend and never leak to the
	// native/bytecode subcommands (or get mistaken for the input file).
	var tuningProbe optBuildOpts
	tuningSeen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if sep >= 0 && i >= sep {
			rest = append(rest, a) // after `--`: positional
			continue
		}
		if handled, consumed, msg := consumeOptTuningFlag(args, i, &tuningProbe); handled {
			if msg != "" {
				return usageErr(msg)
			}
			tuningSeen = true
			rest = append(rest, args[i:i+consumed]...)
			i += consumed - 1
			continue
		}
		switch a {
		case "--native", "--opt", "--bytecode", "--wasm":
			v := strings.TrimPrefix(a, "--")
			if !setSelected(v) {
				return usageErr(fmt.Sprintf("vanta build: conflicting backend flags (%s and --%s)", selected, v))
			}
			continue
		case "--json":
			jsonFlag = true
			continue
		case "--no-fallback":
			noFallback = true
			continue
		case "--strict-contracts", "--strict":
			strictContracts = true
			continue
		case "--reproducible":
			// An --opt convenience flag (see opt_target.go). Consumed
			// here and re-added only for the opt backend below, so the
			// native/bytecode fallbacks never see a flag they would
			// mistake for the input file.
			reproducible = true
			continue
		}
		if a == "--backend" && i+1 >= len(args) {
			return usageErr("vanta build: --backend requires a value (opt|native|bytecode|wasm)")
		}
		if _, next, isBackend := backendFlagValue(args, i); isBackend {
			v := args[i]
			if strings.HasPrefix(v, "--backend=") {
				v = strings.TrimPrefix(v, "--backend=")
			} else {
				v = args[i+1]
			}
			if !validBackend(v, "opt", "native", "bytecode", "wasm") {
				return usageErr(fmt.Sprintf("vanta build: invalid --backend %q (want opt|native|bytecode|wasm)", v))
			}
			if !setSelected(v) {
				return usageErr(fmt.Sprintf("vanta build: conflicting backend flags (%s and --backend=%s)", selected, v))
			}
			i = next - 1
			continue
		}
		rest = append(rest, a)
	}
	if tuningSeen {
		if msg := validateOptTuningFlags(tuningProbe); msg != "" {
			return usageErr(msg)
		}
		if selected != "" && selected != "opt" {
			return usageErr("vanta build: --lto/--vec/--pgo-* are --opt flags (cannot be combined with --native/--bytecode/--wasm)")
		}
		if selected == "" {
			// Tuning flags imply --opt, exactly like --python below:
			// the native/bytecode backends cannot honor them.
			selected = "opt"
		}
	}
	if strictContracts {
		if ok, diags, human := strictContractFailure(rest); !ok {
			if jsonFlag {
				rep := newJSONReport("build", false)
				rep.Diagnostics = diags
				rep.ErrorKind = errKindCompile
				writeJSONReport(stderr, rep)
			} else {
				fmt.Fprintln(stderr, human)
			}
			return exitCompile
		}
	}
	python := false
	for _, a := range rest {
		if a == "--python" {
			python = true
		}
	}
	if python && selected != "" && selected != "opt" {
		return usageErr("vanta build: --python is an --opt mode (cannot be combined with --native/--bytecode/--wasm)")
	}
	if python && selected == "" {
		// --python implies --opt --lib; its failures are final (no
		// fallback to the native/bytecode backends).
		selected = "opt"
	}
	// --reproducible is forwarded only to the opt backend (native and
	// bytecode builds ignore it; see docs/reproducible-builds.md).
	backendArgs := func(name string) []string {
		if name == "opt" && reproducible {
			return append(append([]string{}, rest...), "--reproducible")
		}
		return rest
	}
	// Explicit backend: exactly one attempt, no fallback chain.
	if selected != "" {
		sub := buildBackendFuncSandbox(selected, sb)
		if jsonFlag {
			var ob, oe bytes.Buffer
			out := sub(backendArgs(selected), &ob, &oe)
			rep := newJSONReport("build", out.rc == 0)
			rep.Backend = selected
			if out.rc == 0 {
				writeJSONReport(stderr, rep)
				return exitOK
			}
			rep.Diagnostics = out.diags
			if out.kind != "" {
				rep.ErrorKind = out.kind
			}
			writeJSONReport(stderr, rep)
			return out.rc
		}
		return sub(backendArgs(selected), stdout, stderr).rc
	}
	// Default: the --opt backend, falling back to --native and finally
	// to the self-contained bytecode binary when neither compiled
	// backend can build the program (unsupported feature, or no C
	// compiler / Go toolchain installed).
	hasFile := false
	for i := 0; i < len(rest); i++ {
		if rest[i] == "-o" {
			i++
			continue
		}
		hasFile = true
		break
	}
	if !hasFile {
		if jsonFlag {
			rep := newJSONReport("build", false)
			rep.Diagnostics = []jsonDiagnostic{usageDiag("vanta build: missing file")}
			writeJSONReport(stderr, rep)
			return exitUsage
		}
		fmt.Fprint(stderr, "vanta build: missing file\n\nUsage: vanta build <file.vt> [-o <prog>]\n")
		return exitUsage
	}
	// --target routing: a Go-style <goos>/<goarch> target is a native
	// (Go toolchain) cross build; a clang triple (<arch>-...-<os>-...)
	// is an --opt cross build with no meaningful fallback (the other
	// backends cannot produce that target), so --opt is the whole chain.
	buildTarget := ""
	for i, a := range rest {
		if strings.HasPrefix(a, "--target=") {
			buildTarget = strings.TrimPrefix(a, "--target=")
		} else if a == "--target" && i+1 < len(rest) {
			buildTarget = rest[i+1]
		}
	}
	chain := []string{"opt", "native", "bytecode"}
	if buildTarget != "" {
		if strings.Contains(buildTarget, "/") {
			chain = []string{"native", "bytecode"}
		} else {
			chain = []string{"opt"}
		}
	}
	if noFallback {
		chain = chain[:1]
	}
	var failed []failedAttempt
	for idx, name := range chain {
		sub := buildBackendFuncSandbox(name, sb)
		last := idx == len(chain)-1
		if last {
			if jsonFlag {
				var ob, oe bytes.Buffer
				out := sub(backendArgs(name), &ob, &oe)
				rep := newJSONReport("build", out.rc == 0)
				rep.Backend = name
				if out.rc == 0 {
					if len(failed) > 0 {
						rep.Fallback = makeFallback(failed, name)
						if wd := warningDiags(failed); len(wd) > 0 {
							rep.Diagnostics = wd
						}
					}
					writeJSONReport(stderr, rep)
					return exitOK
				}
				rep.Diagnostics = out.diags
				if out.kind != "" {
					rep.ErrorKind = out.kind
				}
				writeJSONReport(stderr, rep)
				return out.rc
			}
			return sub(backendArgs(name), stdout, stderr).rc
		}
		var ob, oe bytes.Buffer
		out := sub(backendArgs(name), &ob, &oe)
		if out.rc == 0 {
			if jsonFlag {
				rep := newJSONReport("build", true)
				rep.Backend = name
				if len(failed) > 0 {
					rep.Fallback = makeFallback(failed, name)
					if wd := warningDiags(failed); len(wd) > 0 {
						rep.Diagnostics = wd
					}
				}
				writeJSONReport(stderr, rep)
				return exitOK
			}
			stdout.Write(ob.Bytes())
			stderr.Write(oe.Bytes())
			return exitOK
		}
		failed = append(failed, failedAttempt{backend: name, outcome: out})
		if !jsonFlag {
			next := chain[idx+1]
			if name == "opt" {
				fmt.Fprintln(stderr, "vanta build: --opt backend unavailable; falling back to --native")
			} else {
				fmt.Fprintln(stderr, "vanta build: --native backend unavailable; falling back to bytecode")
			}
			fmt.Fprintf(stderr, "vanta: fallback %s->%s reason=%s\n", name, next, fallbackReasonForKind(out.kind))
		}
	}
	return exitOK // unreachable: the last chain element always returns
}

func cmdBuild(args []string, stdout, stderr io.Writer) int {
	return cmdBuildMode(args, stdout, stderr, cliMode{})
}

func cmdBuildBytecodeMode(rest []string, stdout, stderr io.Writer) buildOutcome {
	return cmdBuildBytecodeModeSandbox(rest, stdout, stderr, nil)
}

func cmdBuildBytecodeModeSandbox(rest []string, stdout, stderr io.Writer, sb *SandboxConfig) buildOutcome {
	var file, out string
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "-o" && i+1 < len(rest) {
			out = rest[i+1]
			i++
			continue
		}
		if file == "" {
			file = a
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta build: missing file\n\nUsage: vanta build <file.vt> [-o <prog>]\n")
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build: missing file")}}
	}
	ioFail := func(err error) buildOutcome {
		fmt.Fprintln(stderr, "vanta build:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{ioDiag(err.Error())}}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ioFail(err)
	}
	src := string(data)
	prog, err := ParseSource(src, file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{makeJSONDiag(err.Error(), src, file, "VANTA030")}}
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, src))
		}
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: diagsFromCheckerErrs(errs, src, file)}
	}
	p, err := CompileProgram(prog, file, fileDirOf(file))
	if err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		firstLine := formatErr(err)
		if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
			firstLine = firstLine[:idx]
		}
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{makeJSONDiag(firstLine, src, file, "")}}
	}
	// Embed the effective config: CLI flags intersected with the
	// source's permissions manifest (CompileProgram recorded the
	// manifest in p.Sandbox; nil when the source declares none).
	p.Sandbox = intersectSandbox(sb, p.Sandbox)
	payload, err := SerializeProgram(p)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build: serialize:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{ioDiag(err.Error())}}
	}
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: err.Error()}}}
	}
	exe, err := os.Executable()
	if err != nil {
		return ioFail(err)
	}
	binBytes, err := os.ReadFile(exe)
	if err != nil {
		return ioFail(err)
	}
	var trailer [16]byte
	binary.LittleEndian.PutUint64(trailer[:8], uint64(len(payload)))
	copy(trailer[8:], trailerMagic)
	// Write to a temp file beside the output and rename it into place, so a
	// failed build never leaves a truncated executable (or clobbers a file).
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		return ioFail(err)
	}
	tmpOut := f.Name()
	for _, chunk := range [][]byte{binBytes, payload, trailer[:]} {
		if _, err := f.Write(chunk); err != nil {
			f.Close()
			os.Remove(tmpOut)
			return ioFail(err)
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpOut)
		return ioFail(err)
	}
	if err := os.Chmod(tmpOut, 0755); err != nil {
		os.Remove(tmpOut)
		return ioFail(err)
	}
	if err := os.Rename(tmpOut, out); err != nil {
		os.Remove(tmpOut)
		return ioFail(err)
	}
	fmt.Fprintf(stdout, "built %s (%s, %d bytes bytecode)\n", out, file, len(payload))
	return buildOutcome{rc: exitOK}
}

func cmdBuildNativeMode(args []string, stdout, stderr io.Writer) buildOutcome {
	return cmdBuildNativeModeSandbox(args, stdout, stderr, nil)
}

// cmdBuildNative transpiles Vanta to Go and compiles a native binary.
func cmdBuildNativeModeSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) buildOutcome {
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
		if file == "" {
			file = a
		}
	}
	if target != "" {
		parts := strings.SplitN(target, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsAny(target, " \t") || strings.Contains(parts[1], "/") {
			msg := fmt.Sprintf("vanta build --native: unsupported --target %q: want <goos>/<goarch> (e.g. windows/amd64, linux/arm64); use --opt --target=<clang-triple> for clang triples", target)
			fmt.Fprintln(stderr, msg)
			return buildOutcome{rc: exitUnsupported, kind: errKindUnsupported, diags: []jsonDiagnostic{{Code: "VANTA090", Severity: "error", Message: msg}}}
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta build --native: missing file\n\nUsage: vanta build --native <file.vt> [-o <prog>]\n")
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --native: missing file")}}
	}
	ioFail := func(err error) buildOutcome {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{ioDiag(err.Error())}}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --native: `go` toolchain not found in PATH (required for native builds)")
		return buildOutcome{rc: exitToolchain, kind: errKindToolchain, diags: []jsonDiagnostic{{Code: "VANTA091", Severity: "error", Message: "`go` toolchain not found in PATH (required for native builds)"}}}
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
			fmt.Fprintf(stderr, "vanta build --native: %s\n", msg)
			return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA092", Severity: "error", Message: msg, Capability: "ffi"}}}
		}
	}
	src, err := TranspileProgramSandbox(prog, file, sb)
	if err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		kind := classifyError(err)
		return buildOutcome{rc: exitCodeForKind(kind), kind: kind, diags: diagsFromError(err, srcText, file)}
	}
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: err.Error()}}}
	}
	dir, err := os.MkdirTemp("", "vanta-native-*")
	if err != nil {
		return ioFail(err)
	}
	goFile := filepath.Join(dir, "main.go")
	ffiData, ffiErr := os.ReadFile(filepath.Join(fileDirOf(file), "ffi.go"))
	if ffiErr == nil {
		os.WriteFile(filepath.Join(dir, "ffi.go"), ffiData, 0644)
	}
	keepNative := os.Getenv("VANTA_KEEP_NATIVE") != ""
	if err := os.WriteFile(goFile, []byte(src), 0644); err != nil {
		os.RemoveAll(dir)
		return ioFail(err)
	}
	if keepNative {
		fmt.Fprintf(stdout, "native source: %s\n", goFile)
	}
	if sb.Active() {
		os.WriteFile(filepath.Join(dir, "vanta_sandbox_limits_unix.go"), []byte(nativeSandboxLimitsUnix), 0644)
		os.WriteFile(filepath.Join(dir, "vanta_sandbox_limits_windows.go"), []byte(nativeSandboxLimitsWindows), 0644)
		os.WriteFile(filepath.Join(dir, "vanta_sandbox_watchdog.go"), []byte(nativeSandboxWatchdog), 0644)
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module vanta_native\n\ngo 1.23\n"), 0644)
	cmd := exec.Command(goBin, "build", "-o", absOut(out), ".")
	cmd.Dir = dir
	env := nativeBuildEnv(ffiData)
	if target != "" {
		parts := strings.SplitN(target, "/", 2)
		if len(parts) == 2 {
			env = append(env, "GOOS="+parts[0], "GOARCH="+parts[1])
		}
	}
	cmd.Env = env
	goOut, runErr := cmd.CombinedOutput()
	if runErr != nil {
		io.WriteString(stderr, string(goOut))
		fmt.Fprintln(stderr, "vanta build --native: go build failed")
		keep := filepath.Join(filepath.Dir(absOut(out)), filepath.Base(out)+".native.go")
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
	fmt.Fprintf(stdout, "built %s (%s, native)\n", out, file)
	return buildOutcome{rc: exitOK}
}

func cmdBuildOptMode(args []string, stdout, stderr io.Writer) buildOutcome {
	return cmdBuildOptModeSandbox(args, stdout, stderr, nil)
}

// cmdBuildOpt compiles Vanta directly to zero-GC C11 and optimizes via Clang/LLVM -O3.
func cmdBuildOptModeSandbox(args []string, stdout, stderr io.Writer, sb *SandboxConfig) buildOutcome {
	var file, out string
	var opts optBuildOpts
	opts.Sandbox = sb
	for i := 0; i < len(args); i++ {
		a := args[i]
		if handled, consumed, msg := consumeOptTuningFlag(args, i, &opts); handled {
			if msg != "" {
				fmt.Fprintln(stderr, msg)
				return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
			}
			i += consumed - 1
			continue
		}
		if a == "--debug" || a == "-g" {
			opts.Debug = true
			continue
		}
		if a == "--lib" {
			opts.Lib = true
			continue
		}
		if a == "--python" {
			opts.Python = true
			opts.Lib = true
			continue
		}
		if a == "--freestanding" || a == "--no-libc" {
			opts.Freestanding = true
			continue
		}
		if a == "--reproducible" {
			opts.Reproducible = true
			continue
		}
		if strings.HasPrefix(a, "--target=") {
			opts.Target = strings.TrimPrefix(a, "--target=")
			if opts.Target == "" {
				fmt.Fprint(stderr, "vanta build --opt: --target requires a value (e.g. --target=x86_64-unknown-linux-gnu)\n\nUsage: vanta build --opt [--target=<triple>] [--reproducible] <file.vanta> [-o <out>]\n")
				return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --opt: --target requires a value")}}
			}
			continue
		}
		if a == "--target" {
			if i+1 >= len(args) || args[i+1] == "" {
				fmt.Fprint(stderr, "vanta build --opt: --target requires a value (e.g. --target=x86_64-unknown-linux-gnu)\n\nUsage: vanta build --opt [--target=<triple>] [--reproducible] <file.vanta> [-o <out>]\n")
				return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --opt: --target requires a value")}}
			}
			opts.Target = args[i+1]
			i++
			continue
		}
		if a == "-o" && i+1 < len(args) {
			out = args[i+1]
			i++
			continue
		}
		if file == "" {
			file = a
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta build --opt: missing file\n\nUsage: vanta build --opt [--debug|--lib|--python|--freestanding] [--target=<triple>] [--reproducible] [--lto|--vec|--pgo-generate=<dir>|--pgo-use=<profdata>] <file.vanta> [-o <out>]\n")
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --opt: missing file")}}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --opt:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{ioDiag(err.Error())}}
	}
	if msg := validateOptTuningFlags(opts); msg != "" {
		fmt.Fprintln(stderr, msg)
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
	}
	if opts.Python && optTuningFlagsRequested(opts) {
		msg := "vanta build --python: --lto/--vec/--pgo-* are not supported for Python extension builds"
		fmt.Fprintf(stderr, "%s\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n", msg)
		return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag(msg)}}
	}
	if opts.Python {
		if opts.Target != "" {
			fmt.Fprint(stderr, "vanta build --python: --target is not supported: Python extension builds are dynamic (hosted libc + libpython ABI of the host interpreter)\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n")
			return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --python: --target is not supported")}}
		}
		if opts.Reproducible {
			fmt.Fprint(stderr, "vanta build --python: --reproducible is not supported for Python extension builds\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n")
			return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --python: --reproducible is not supported")}}
		}
		if opts.Freestanding {
			fmt.Fprint(stderr, "vanta build --python: --freestanding is not supported: Python extension builds are dynamic (hosted libc + libpython ABI)\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n")
			return buildOutcome{rc: exitUsage, diags: []jsonDiagnostic{usageDiag("vanta build --python: --freestanding is not supported")}}
		}
		outPath, perr := compilePyExt(string(data), file, out, opts.Debug)
		if perr != nil {
			fmt.Fprintln(stderr, "vanta build --python:", perr)
			return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: perr.Error()}}}
		}
		fmt.Fprintf(stdout, "built %s (%s, CPython extension)\n", outPath, file)
		return buildOutcome{rc: exitOK}
	}
	if out == "" {
		base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
		if opts.Freestanding {
			out = base + ".o"
		} else if opts.Lib {
			out = "lib" + base + ".a"
		} else {
			out = base
		}
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build --opt:", err)
		return buildOutcome{rc: exitCompile, kind: errKindCompile, diags: []jsonDiagnostic{{Code: "VANTA099", Severity: "error", Message: err.Error()}}}
	}
	if err := compileOptArtifact(string(data), file, absOut(out), opts); err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		kind := classifyError(err)
		return buildOutcome{rc: exitCodeForKind(kind), kind: kind, diags: diagsFromError(err, string(data), file)}
	}
	mode := "opt/LLVM"
	if opts.Freestanding {
		mode = "opt/LLVM freestanding (zero-libc) + .h"
	} else if opts.Lib {
		mode = "opt/LLVM C-ABI library + .h"
	} else if opts.Debug {
		mode = "opt/LLVM + DWARF debug"
	}
	if opts.Target != "" {
		mode += ", target=" + opts.Target
	}
	if opts.Reproducible {
		mode += ", reproducible"
	}
	if opts.LTO {
		mode += " +LTO"
	}
	if opts.Vec {
		mode += " +vec"
	}
	if opts.PGOGenerate != "" {
		mode += " +PGO-generate"
	}
	if opts.PGOUse != "" {
		mode += " +PGO-use"
	}
	fmt.Fprintf(stdout, "built %s (%s, %s)\n", out, file, mode)
	return buildOutcome{rc: exitOK}
}

// secCheckOutputNotSource refuses a build whose output file is the source
// file itself (e.g. `vanta build hello` for an extensionless source, or
// `-o` pointing back at the input), which would destroy the source.
func secCheckOutputNotSource(src, out string) error {
	same := absOut(src) == absOut(out)
	if !same {
		si, err1 := os.Stat(src)
		oi, err2 := os.Stat(out)
		same = err1 == nil && err2 == nil && os.SameFile(si, oi)
	}
	if same {
		return fmt.Errorf("output %s would overwrite the source file %s; choose a different name with -o <prog>", out, src)
	}
	return nil
}

func absOut(out string) string {
	if filepath.IsAbs(out) {
		return out
	}
	if abs, err := filepath.Abs(out); err == nil {
		return abs
	}
	return out
}

// nativeBuildEnv is the environment for `go build` of a --native program:
// CGO_ENABLED=0 unless the project's ffi.go imports "C" or the user set
// CGO_ENABLED. A cgo-linked binary on Linux keeps an extra M that Go's
// deadlock detector counts as running, so a channel deadlock would hang
// instead of exiting 2 like the other backends; it is also not static.
func nativeBuildEnv(ffiData []byte) []string {
	env := os.Environ()
	if os.Getenv("CGO_ENABLED") != "" || bytes.Contains(ffiData, []byte(`import "C"`)) {
		return env
	}
	return append(env, "CGO_ENABLED=0")
}
