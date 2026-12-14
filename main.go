// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	vantaVersion   = "1.1.0"
	vantaCommit    = "dev"
	vantaBuildDate = "unknown"
)

func main() {
	// Standalone binary built by `vanta build`: run the embedded program.
	if p := readEmbeddedProgram(); p != nil {
		code, err := RunCompiledProgram(p, os.Stdin, os.Stdout, os.Stderr, os.Args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, formatErr(err))
			os.Exit(1)
		}
		os.Exit(code)
	}
	os.Exit(runMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runMain(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(argv) == 0 {
		return runREPL(stdin, stdout, stderr)
	}
	switch argv[0] {
	case "run":
		return cmdRun(argv[1:], stdin, stdout, stderr)
	case "repl":
		return runREPL(stdin, stdout, stderr)
	case "check":
		return cmdCheck(argv[1:], stdout, stderr)
	case "fix":
		return cmdFix(argv[1:], stdout, stderr)
	case "prefix-check":
		return cmdPrefixCheck(argv[1:], stdin, stdout, stderr)
	case "edit":
		return cmdEdit(argv[1:], stdin, stdout, stderr)
	case "build":
		return cmdBuild(argv[1:], stdout, stderr)
	case "bench":
		return cmdBench(argv[1:], stdin, stdout, stderr)
	case "fmt":
		return cmdFmt(argv[1:], stdout, stderr)
	case "bindgen":
		return cmdBindgen(argv[1:], stdout, stderr)
	case "pyext":
		return cmdPyExt(argv[1:], stdout, stderr)
	case "init":
		return cmdInit(argv[1:], stdout, stderr)
	case "get":
		return cmdGet(argv[1:], stdout, stderr)
	case "test":
		return cmdTest(argv[1:], stdin, stdout, stderr)
	case "doc":
		return cmdDoc(argv[1:], stdout, stderr)
	case "docgen":
		return cmdDocGen(argv[1:], stdout, stderr)
	case "search":
		return cmdSearch(argv[1:], stdout, stderr)
	case "registry":
		return cmdRegistry(argv[1:], stdout, stderr)
	case "publish":
		return cmdPublish(argv[1:], stdout, stderr)
	case "profile":
		return cmdProfile(argv[1:], stdin, stdout, stderr)
	case "debug":
		return cmdDebug(argv[1:], stdin, stdout, stderr)
	case "lsp":
		return cmdLSP(stdin, stdout, stderr)
	case "mcp":
		return cmdMCP(stdin, stdout, stderr)
	case "completion":
		return cmdCompletion(argv[1:], stdout, stderr)
	case "-e", "--eval":
		return cmdRun(argv, stdin, stdout, stderr)
	case "version", "--version", "-v":
		verbose := len(argv) > 1 && (argv[1] == "--verbose" || argv[1] == "-V")
		if verbose {
			cc := "none"
			if p, err := exec.LookPath("clang"); err == nil {
				cc = p
			} else if p, err := exec.LookPath("cc"); err == nil {
				cc = p
			}
			fmt.Fprintf(stdout, "vanta %s\ncommit:  %s\nbuilt:   %s\nruntime: %s (%s/%s)\nopt-cc:  %s\ncreator: %s\nlicense: %s\nhome:    %s\n",
				vantaVersion, vantaCommit, vantaBuildDate, runtime.Version(), runtime.GOOS, runtime.GOARCH, cc,
				vantaCreator, vantaLicense, vantaHomepage)
			return 0
		}
		fmt.Fprintf(stdout, "vanta %s\n", vantaVersion)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usageText)
		return 0
	default:
		// treat bare filename as run
		if strings.HasSuffix(argv[0], ".vt") || strings.HasSuffix(argv[0], ".vanta") {
			return cmdRun(argv, stdin, stdout, stderr)
		}
		fmt.Fprintf(stderr, "vanta: unknown command %q\n\n%s", argv[0], usageText)
		return 2
	}
}

// Attribution shown by `vanta version --verbose`. See NOTICE and TRADEMARKS.md.
const (
	vantaCreator  = "ihateSAS"
	vantaLicense  = "Apache-2.0 (the name \"Vanta\" is a trademark, see TRADEMARKS.md)"
	vantaHomepage = "https://github.com/vantamaxx/vanta"
)

const usageText = `Vanta — Python-simple. Rust-safe. Go-fast.

Usage:
  vanta run [--fast|--interp|--opt] [--no-check] [--strict] [--json] (<file.vanta> | -e <code>) [args...]
  vanta -e <code>             evaluate inline Vanta code
  vanta repl                  interactive interpreter (default with no args)
  vanta check [--strict|--verify] [--json] <file.vanta>
                              parse + type/borrow/ownership/arena check
  vanta fix [--dry-run|--apply] [--json] [--expect-sha256 <hash>] <file.vt>
                              structured automatic repairs (dry-run default;
                              --apply writes hash-guarded, rechecked patches)
  vanta build [--strict] [--opt|--native|--bytecode|--wasm|--backend=<opt|native|bytecode|wasm>] [--no-fallback] [--json] [--debug|--lib|--freestanding] [--target=<triple|goos/goarch>] [--reproducible] [--lto|--vec|--pgo-generate=<dir>|--pgo-use=<profdata>] <file.vanta> -o <out>
                              (default: tries --opt, then --native, then bytecode;
                               --opt results are cached under $VANTA_CACHE_DIR or
                               <cache>/vanta/optcache — VANTA_NO_CACHE=1 disables;
                               --opt --target=<clang-triple> cross-compiles (clang
                               required), --native --target=<goos/goarch> crosses
                               via Go; --opt --reproducible / SOURCE_DATE_EPOCH
                               gives byte-identical artifacts — see
                               docs/reproducible-builds.md)
  vanta build --wasm <file.vt> -o <out.wasm>
                              WebAssembly via the --native transpiler built
                              with GOOS=js GOARCH=wasm; writes a sibling
                              <out>.html host page (and copies wasm_exec.js
                              next to it when found under GOROOT) — see
                              docs/web-targets.md. Never falls back and is
                              mutually exclusive with --opt/--native/
                              --bytecode (usage error, exit 2).
  vanta build --opt --lib --python <file.vt> -o <module>
                              build a CPython extension module (see docs/python-interop.md)
  vanta profile [--trace out.json] <file.vanta>   profile function hotspots (+ Chrome Trace)
  vanta debug <file.vanta>    interactive source-level step debugger
  vanta lsp                   start Language Server Protocol (JSON-RPC stdio)
  vanta mcp                   start MCP server (stdio) for coding agents: check/test/symbols/run/format/verify/docs/build/repair tools
  vanta bench                 run the benchmark suite vs Rust / Python 3 / Node
  vanta fmt [-w] <file.vanta> format source (stdout, or -w to rewrite)
  vanta prefix-check [--json] <file.vanta|->  classify partial source as
                              ok|incomplete|invalid (syntax only — a valid
                              prefix is not type- or behavior-correct);
                              exit 0 ok, 3 incomplete, 1 invalid
  vanta edit rename <file> <old> <new> [--dry-run] [--json] [--at line:col]
                              scope-aware rename (span splice; shadowed
                              bindings untouched); prints a hash-guarded
                              vanta-edit/1 patch with --json/--dry-run
  vanta edit replace-fn <file> <name> <bodyfile|-> [--dry-run] [--json]
                              replace a top-level function body, keeping
                              its signature
  vanta edit add-import <file> <path> [--dry-run] [--json]
                              insert an import after the import block
                              (idempotent)
  vanta bindgen <header.h> [-o out.vt] [--prefix p] [-I dir]...  generate extern
                              declarations for a C library
  vanta pyext <file.vt> [-o <module>] [--debug]
                              build a CPython extension (alias for build --opt --lib --python)
  vanta init [dir]            scaffold a new project (vanta.toml + main.vt)
  vanta get <pkg>...          fetch a package (git URL, local path, or bare
                              name via $VANTA_REGISTRY index) into vendor/
  vanta search [query]        search the package registry index
  vanta publish [--registry]  publish current package (vanta.toml) to registry
  vanta registry serve        run a self-hosted HTTP package registry server
  vanta doc [-o out.md] [files...]  generate Markdown docs from /// comments
  vanta docgen [dir]          regenerate docs/stdlib.json, diagnostics.json,
                              capabilities.json, examples.jsonl (default dir: docs)
  vanta test [--strict] [--interp|--native|--opt] [--json] [path...]  run *_test.vt test_* functions
  vanta completion <bash|zsh|fish>  generate shell completion scripts
  vanta version [--verbose]

Flags for run:
  --fast       bytecode VM (default)
  --interp     tree-walking interpreter (supports fibers/channels)
  --opt        zero-GC LLVM/Clang -O3 native execution (fastest)
  --no-check   skip static type checking

Measured --opt tuning flags (build and run --opt; imply --opt; see
docs/perf-foundation.md):
  --lto        link-time optimization (ThinLTO when the compiler accepts
               it, else full LTO; probed per compiler)
  --vec        LLVM loop-vectorizer width hint (prefer-vector-width,
               else force-vector-width; never -ffast-math)
  --pgo-generate=<dir>
               phase 1 of two-phase PGO: build an instrumented binary
               that writes vanta-PID.profraw profiles into <dir> at exit
  --pgo-use=<profdata>
               phase 2: optimize with an llvm-profdata-merged profile
               (its content hash is part of the artifact cache key)

Strict mode (--strict on run/check/build/test; --verify on check and
--strict-contracts on build are the older spellings of the same gate):
  Reject the program at compile time iff the static verifier proves a
  violation: a bounds access always out of range, a requires/ensures
  clause provably false, or an int arithmetic/shift operation that
  always traps (overflow, division by zero, shift count outside
  0..63 -- see verifier_proof.go). Obligations the verifier cannot
  prove or disprove ("unknown") are never rejected: they keep their
  runtime checks and fail at run time exactly as without --strict.
  Programs whose obligations are all proven pass unchanged. On run,
  --strict implies checking even when combined with --no-check.

Sandbox flags (run and build; any one enables the sandbox):
  --sandbox            deny network, process execution, FS writes, FFI
  --allow-net          permit network access (net/http)
  --allow-proc         permit process execution (proc.run)
  --allow-write        permit filesystem writes (io.write_file, os.mkdir_all/remove)
  --allow-ffi          permit extern FFI in compiled builds
  --mem-limit <MB>     memory limit (MiB)
  --time-limit <sec>   time limit in seconds (--cpu-limit alias)

Examples:
  vanta run hello.vt
  vanta repl
`

func runSource(src, file string, fast bool, check bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) int {
	return runSourceMode(src, file, fast, check, stdin, stdout, stderr, progArgs, cliMode{}, "")
}

// runSourceMode is runSource with --json support. In JSON mode compile
// failures emit one diagnostics document on stderr; execution keeps the
// program's stdout untouched, captures its stderr, and reports a
// runtime failure as a VANTA070 diagnostic (a program-requested exit
// code still passes through as the process code).
func runSourceMode(src, file string, fast bool, check bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, mode cliMode, backend string) int {
	return runSourceModeSandbox(src, file, fast, check, stdin, stdout, stderr, progArgs, mode, backend, nil)
}

func runSourceSandbox(src, file string, fast bool, check bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, sb *SandboxConfig) int {
	return runSourceModeSandbox(src, file, fast, check, stdin, stdout, stderr, progArgs, cliMode{}, "", sb)
}

// runSourceModeSandbox is runSourceMode with an explicit sandbox config
// (intersected with any in-language permissions manifest in the program).
func runSourceModeSandbox(src, file string, fast bool, check bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, mode cliMode, backend string, sb *SandboxConfig) int {
	if backend == "" {
		if fast {
			backend = "vm"
		} else {
			backend = "interp"
		}
	}
	prog, err := ParseSource(src, file)
	if err != nil {
		if mode.json {
			rep := newJSONReport("run", false)
			rep.Backend = backend
			rep.ErrorKind = errKindCompile
			rep.Diagnostics = []jsonDiagnostic{makeJSONDiag(err.Error(), src, file, "VANTA030")}
			writeJSONReport(stderr, rep)
			return exitCompile
		}
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		return 1
	}
	if check {
		if errs := CheckProgram(prog, file); len(errs) > 0 {
			if mode.json {
				rep := newJSONReport("run", false)
				rep.Backend = backend
				rep.ErrorKind = errKindCompile
				rep.Diagnostics = diagsFromCheckerErrs(errs, src, file)
				writeJSONReport(stderr, rep)
				return exitCompile
			}
			for _, e := range errs {
				fmt.Fprintln(stderr, FormatDiagnostic(e, src))
			}
			return 1
		}
	}
	if !mode.json {
		return execProgramSandbox(prog, file, fast, stdin, stdout, stderr, progArgs, sb)
	}
	var capBuf bytes.Buffer
	rc := execProgramSandbox(prog, file, fast, stdin, stdout, &capBuf, progArgs, sb)
	captured := capBuf.String()
	if rc == 0 {
		io.WriteString(stderr, captured)
		rep := newJSONReport("run", true)
		rep.Backend = backend
		writeJSONReport(stderr, rep)
		return exitOK
	}
	msg := strings.TrimSpace(captured)
	if msg == "" {
		msg = fmt.Sprintf("program exited with code %d", rc)
	}
	firstLine := msg
	if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	d := makeJSONDiag(firstLine, src, file, "VANTA070")
	d.Message = msg
	rep := newJSONReport("run", false)
	rep.Backend = backend
	rep.ErrorKind = errKindRuntime
	rep.Diagnostics = []jsonDiagnostic{d}
	writeJSONReport(stderr, rep)
	return rc
}

func execProgram(prog []Stmt, file string, fast bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) int {
	return execProgramSandbox(prog, file, fast, stdin, stdout, stderr, progArgs, nil)
}

func execProgramSandbox(prog []Stmt, file string, fast bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, sb *SandboxConfig) int {
	dir := fileDirOf(file)
	if fast {
		code, err := RunVMProgramSandbox(prog, file, dir, stdin, stdout, stderr, progArgs, sb)
		if err != nil {
			fmt.Fprintln(stderr, formatErr(err))
			return 1
		}
		return code
	}
	it := NewInterpreter(stdout, stderr, stdin, progArgs)
	it.SetSandbox(sb)
	if err := it.Run(prog, dir); err != nil {
		if ee, ok := err.(*exitError); ok {
			return ee.ExitCode()
		}
		if ve, ok := err.(*VantaError); ok && isVMUnsupported(ve) {
			fmt.Fprintln(stderr, formatErr(err))
			return 1
		}
		fmt.Fprintln(stderr, formatErr(err))
		return 1
	}
	return 0
}

func isVMUnsupported(ve *VantaError) bool { return strings.HasPrefix(ve.Msg, "spawn") }

// strictCheckSource parses and checks src and, for strict mode,
// rejects proven violations. It reports checker errors as well as
// strict violations (one FormatDiagnostic per line) and returns
// false when the program must not be built or run. Unknown proof
// obligations never reject (see verifier_proof.go).
func strictCheckSource(src, file string, stderr io.Writer) bool {
	prog, err := ParseSource(src, file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		return false
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, src))
		}
		return false
	}
	if chk != nil && chk.Verify != nil {
		lines := chk.Verify.StrictViolations()
		for _, line := range lines {
			fmt.Fprintln(stderr, FormatDiagnostic(line, src))
		}
		if len(lines) > 0 {
			return false
		}
	}
	return true
}

func cmdRun(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cmdRunMode(args, stdin, stdout, stderr, cliMode{})
}

// cmdRunMode is cmdRun with --json/--backend/--no-fallback support.
// --backend accepts opt|vm|interp (bytecode is an alias for vm);
// --no-fallback is accepted for symmetry with build (run never falls
// back: --opt compiles or fails). Opt compile failures map to exit
// codes 1/3/4 by error kind; a compiled program's own exit code passes
// through unchanged.
func cmdRunMode(args []string, stdin io.Reader, stdout, stderr io.Writer, mode cliMode) int {
	fast := true
	opt := false
	check := true
	jsonFlag := mode.json
	noFallback := mode.noFallback
	strict := mode.strict
	var sb *SandboxConfig
	var tuningOpts optBuildOpts
	var file, evalCode string
	hasEval := false
	var progArgs []string
	optsDone := false // a `--` before the file ends option parsing
	runUsage := func(msg string) int {
		if jsonFlag {
			rep := newJSONReport("run", false)
			rep.Diagnostics = []jsonDiagnostic{usageDiag(msg)}
			writeJSONReport(stderr, rep)
			return exitUsage
		}
		fmt.Fprintf(stderr, "%s\n\n%s", msg, usageText)
		return exitUsage
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if file == "" && !hasEval && !optsDone && a == "--" {
			optsDone = true
			continue
		}
		if file == "" && !hasEval && optsDone {
			file = a
			continue
		}
		if file == "" && !hasEval && a == "--json" {
			jsonFlag = true
			continue
		}
		if file == "" && !hasEval && a == "--no-fallback" {
			noFallback = true
			continue
		}
		if file == "" && !hasEval && (a == "--strict" || a == "--strict-contracts") {
			strict = true
			continue
		}
		if file == "" && !hasEval && strings.HasPrefix(a, "--backend") {
			v, next, isBackend := backendFlagValue(args, i)
			if !isBackend {
				return runUsage("vanta run: --backend requires a value (opt|vm|interp)")
			}
			if !validBackend(v, "opt", "vm", "interp", "bytecode") {
				return runUsage(fmt.Sprintf("vanta run: invalid --backend %q (want opt|vm|interp)", v))
			}
			switch v {
			case "opt":
				opt = true
			case "bytecode", "vm":
				opt = false
				fast = true
			case "interp":
				opt = false
				fast = false
			}
			i = next - 1
			continue
		}
		if file == "" && !hasEval && !optsDone {
			if n, serr := parseSandboxArg(&sb, args, i); serr != nil {
				fmt.Fprintln(stderr, serr)
				return 2
			} else if n > 0 {
				i += n - 1
				continue
			}
		}
		if file == "" && !hasEval && a == "--fast" {
			fast = true
			continue
		}
		if file == "" && !hasEval && a == "--interp" {
			fast = false
			continue
		}
		if file == "" && !hasEval && !optsDone {
			if handled, consumed, msg := consumeOptTuningFlag(args, i, &tuningOpts); handled {
				if msg != "" {
					return runUsage(msg)
				}
				if msg := validateOptTuningFlags(tuningOpts); msg != "" {
					return runUsage(msg)
				}
				opt = true // tuning flags imply --opt
				i += consumed - 1
				continue
			}
		}
		if file == "" && !hasEval && a == "--opt" {
			opt = true
			continue
		}
		if file == "" && !hasEval && a == "--no-check" {
			check = false
			continue
		}
		if file == "" && !hasEval && (a == "--strict" || a == "--strict-contracts") {
			strict = true
			continue
		}
		if file == "" && !hasEval && (a == "-e" || a == "--eval") && i+1 < len(args) {
			evalCode = args[i+1]
			hasEval = true
			i++
			continue
		}
		if file == "" && !hasEval {
			file = a
			continue
		}
		progArgs = append(progArgs, a)
	}
	_ = noFallback // run has no fallback chain to disable (see doc comment)
	progArgs = stripLeadingSeparator(progArgs)
	if file == "" && !hasEval {
		return runUsage("vanta run: missing file")
	}
	runMode := cliMode{json: jsonFlag, noFallback: noFallback}
	if opt {
		var src string
		srcName := file
		optIOFail := func(err error) int {
			if jsonFlag {
				rep := newJSONReport("run", false)
				rep.Backend = "opt"
				rep.ErrorKind = errKindCompile
				rep.Diagnostics = []jsonDiagnostic{ioDiag(err.Error())}
				writeJSONReport(stderr, rep)
				return exitCompile
			}
			fmt.Fprintln(stderr, "vanta run --opt:", err)
			return 1
		}
		if hasEval {
			src = evalCode
			srcName = "<eval>"
		} else if file == "-" {
			b, _ := io.ReadAll(stdin)
			src = string(b)
		} else {
			b, err := os.ReadFile(file)
			if err != nil {
				return optIOFail(err)
			}
			src = string(b)
		}
		if strict && !strictCheckSource(src, srcName, stderr) {
			return 1
		}
		dir, err := os.MkdirTemp("", "vanta-run-opt-*")
		if err != nil {
			return optIOFail(err)
		}
		defer os.RemoveAll(dir)
		bin := filepath.Join(dir, "prog")
		if err := compileOptBinarySandboxTuning(src, srcName, bin, sb, tuningOpts); err != nil {
			kind := classifyError(err)
			if jsonFlag {
				rep := newJSONReport("run", false)
				rep.Backend = "opt"
				rep.ErrorKind = kind
				rep.Diagnostics = diagsFromError(err, src, srcName)
				writeJSONReport(stderr, rep)
			} else {
				fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
			}
			return exitCodeForKind(kind)
		}
		cmd := exec.Command(bin, progArgs...)
		cmd.Stdin = stdin
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code := ee.ExitCode()
				if jsonFlag {
					rep := newJSONReport("run", false)
					rep.Backend = "opt"
					rep.ErrorKind = errKindRuntime
					rep.Diagnostics = []jsonDiagnostic{{Code: "VANTA070", Severity: "error", Message: fmt.Sprintf("program exited with code %d", code)}}
					writeJSONReport(stderr, rep)
				}
				return code
			}
			if jsonFlag {
				rep := newJSONReport("run", false)
				rep.Backend = "opt"
				rep.ErrorKind = errKindRuntime
				rep.Diagnostics = []jsonDiagnostic{{Code: "VANTA070", Severity: "error", Message: err.Error()}}
				writeJSONReport(stderr, rep)
				return exitCompile
			}
			fmt.Fprintln(stderr, "vanta run --opt:", err)
			return 1
		}
		if jsonFlag {
			rep := newJSONReport("run", true)
			rep.Backend = "opt"
			writeJSONReport(stderr, rep)
		}
		return 0
	}
	backend := "vm"
	if !fast {
		backend = "interp"
	}
	if hasEval {
		if strict && !strictCheckSource(evalCode, "<eval>", stderr) {
			return 1
		}
		return runSourceModeSandbox(evalCode, "<eval>", fast, check, stdin, stdout, stderr, progArgs, runMode, backend, sb)
	}
	if file == "-" {
		data, _ := io.ReadAll(stdin)
		if strict && !strictCheckSource(string(data), "<stdin>", stderr) {
			return 1
		}
		return runSourceModeSandbox(string(data), "<stdin>", fast, check, stdin, stdout, stderr, progArgs, runMode, backend, sb)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		if jsonFlag {
			rep := newJSONReport("run", false)
			rep.Backend = backend
			rep.ErrorKind = errKindCompile
			rep.Diagnostics = []jsonDiagnostic{ioDiag(err.Error())}
			writeJSONReport(stderr, rep)
			return exitCompile
		}
		fmt.Fprintln(stderr, "vanta run:", err)
		return 1
	}
	if strict && !strictCheckSource(string(data), file, stderr) {
		return 1
	}
	return runSourceModeSandbox(string(data), file, fast, check, stdin, stdout, stderr, progArgs, runMode, backend, sb)
}

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	return cmdCheckMode(args, stdout, stderr, cliMode{})
}

// cmdCheckMode is cmdCheck with --json support. In JSON mode the human
// "ok" line moves to a diagnostics document on stderr (stdout stays
// empty); verifier static violations (--verify) carry proof fields.
func cmdCheckMode(args []string, stdout, stderr io.Writer, mode cliMode) int {
	verify := false
	jsonFlag := mode.json
	strict := mode.strict
	file := ""
	for _, a := range args {
		if a == "--verify" {
			verify = true
			continue
		}
		if a == "--json" {
			jsonFlag = true
			continue
		}
		if a == "--strict" || a == "--strict-contracts" {
			strict = true
			continue
		}
		if file == "" {
			file = a
		}
	}
	var chk *Checker
	fail := func(diags []jsonDiagnostic, kind errorKind, rc int, human func()) int {
		if jsonFlag {
			rep := newJSONReport("check", false)
			rep.Diagnostics = diags
			if chk != nil && chk.Verify != nil {
				rep.ProofSummary = ProofSummaryJSON(chk.Verify)
			}
			if kind != "" {
				rep.ErrorKind = kind
			}
			writeJSONReport(stderr, rep)
			return rc
		}
		human()
		return rc
	}
	if file == "" {
		return fail([]jsonDiagnostic{usageDiag("vanta check: missing file")}, "", exitUsage, func() {
			fmt.Fprintln(stderr, "vanta check: missing file")
		})
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return fail([]jsonDiagnostic{ioDiag(err.Error())}, errKindCompile, exitCompile, func() {
			fmt.Fprintln(stderr, "vanta check:", err)
		})
	}
	src := string(data)
	prog, err := ParseSource(src, file)
	if err != nil {
		return fail([]jsonDiagnostic{makeJSONDiag(err.Error(), src, file, "VANTA030")}, errKindCompile, exitCompile, func() {
			fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		})
	}
	errs, _, _, _, chk2 := CheckAndCollect(prog, file)
	chk = chk2
	if len(errs) > 0 {
		return fail(diagsFromCheckerErrs(errs, src, file), errKindCompile, exitCompile, func() {
			for _, e := range errs {
				fmt.Fprintln(stderr, FormatDiagnostic(e, src))
			}
		})
	}
	if strict && chk != nil && chk.Verify != nil {
		if lines := chk.Verify.StrictViolations(); len(lines) > 0 {
			return fail(diagsFromCheckerErrs(lines, src, file), errKindCompile, exitCompile, func() {
				for _, v := range lines {
					fmt.Fprintln(stderr, FormatDiagnostic(v, src))
				}
			})
		}
	}
	if verify && chk != nil && chk.Verify != nil && len(chk.Verify.StaticViolations) > 0 {
		return fail(diagsFromCheckerErrs(chk.Verify.StaticViolations, src, file), errKindCompile, exitCompile, func() {
			for _, v := range chk.Verify.StaticViolations {
				fmt.Fprintln(stderr, FormatDiagnostic(v, src))
			}
		})
	}
	if jsonFlag {
		rep := newJSONReport("check", true)
		if chk != nil && chk.Verify != nil {
			rep.ProofSummary = ProofSummaryJSON(chk.Verify)
		}
		writeJSONReport(stderr, rep)
		return exitOK
	}
	if verify && chk != nil && chk.Verify != nil {
		fmt.Fprintf(stdout, "%s: ok (%s)\n", file, chk.Verify.Summary())
		return 0
	}
	fmt.Fprintf(stdout, "%s: ok\n", file)
	return 0
}

// ---------- REPL ----------

func runREPL(stdin io.Reader, stdout, stderr io.Writer) int {
	it := NewInterpreter(stdout, stderr, stdin, nil)
	reader := bufio.NewReader(stdin)
	fmt.Fprintln(stdout, "Vanta "+vantaVersion+" — type :quit to exit, :help for help")
	var buf strings.Builder
	isInteractive := false
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			isInteractive = true
		}
	}
	for {
		if isInteractive {
			if buf.Len() == 0 {
				fmt.Fprint(stdout, "vanta> ")
			} else {
				fmt.Fprint(stdout, "   ... ")
			}
		}
		line, err := reader.ReadString('\n')
		if line == "" && err != nil {
			if buf.Len() > 0 {
				buf.WriteString("\n")
				evalREPLChunk(it, buf.String(), stdout, stderr)
			}
			break
		}
		trimmed := strings.TrimSpace(line)
		if buf.Len() == 0 {
			if trimmed == ":quit" || trimmed == ":exit" {
				break
			}
			if trimmed == ":help" {
				fmt.Fprint(stdout, replHelp)
				continue
			}
			if trimmed == "" {
				continue
			}
		}
		buf.WriteString(line)
		if !replBalanced(buf.String()) {
			continue
		}
		evalREPLChunk(it, buf.String(), stdout, stderr)
		buf.Reset()
		if err != nil {
			break
		}
	}
	return 0
}

const replHelp = `Vanta REPL commands:
  :quit   exit
  :help   this text
Tips: expressions echo their value; errors from the type checker are
shown but the interpreter still runs (use 'vanta check' for strictness).
`

func replBalanced(src string) bool {
	depth := 0
	inStr := false
	inLine := false
	prev := byte(0)
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inLine {
			if c == '\n' {
				inLine = false
			}
			prev = c
			continue
		}
		if inStr {
			if prev == '\\' {
				// escaped char consumed
			} else if c == '"' {
				inStr = false
			} else if c == '\n' {
				inStr = false
			}
			prev = c
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '/':
			if i+1 < len(src) && src[i+1] == '/' {
				inLine = true
			}
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		}
		prev = c
	}
	return depth <= 0
}

// replSeeds approximates checker types for names already in the REPL env.
func replSeeds(it *Interpreter) map[string]*VType {
	seeds := map[string]*VType{}
	collect := func(m map[string]Value) {
		for name, v := range m {
			switch t := v.(type) {
			case int64:
				seeds[name] = tInt
			case float64:
				seeds[name] = tFloat
			case bool:
				seeds[name] = tBool
			case string:
				seeds[name] = tString
			case *VList:
				seeds[name] = listOf(tAny)
			case *VDict:
				seeds[name] = mapOf(tAny, tAny)
			case *VStruct:
				seeds[name] = &VType{Kind: "struct", Name: t.Type.Name, StructAny: true}
			case *StructTypeVal:
				seeds[name] = &VType{Kind: "structtype", Name: t.Name}
			case *IFunc, *VBuiltin, *VBoundMethod:
				seeds[name] = &VType{Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tAny}
			case *VModule:
				seeds[name] = &VType{Kind: "module", Name: t.Name}
			case *VChan:
				seeds[name] = chanOf(tAny)
			case *VFiber:
				seeds[name] = &VType{Kind: "fiber"}
			case nil:
				seeds[name] = tAny
			default:
				seeds[name] = tAny
			}
		}
	}
	collect(it.Globals.Snapshot())
	return seeds
}

func evalREPLChunk(it *Interpreter, src string, stdout, stderr io.Writer) {
	prog, err := ParseSource(src, "<repl>")
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return
	}
	if errs := CheckProgramSeeded(prog, "<repl>", replSeeds(it)); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(stderr, "type: %s\n", e)
		}
	}
	// execute; echo trailing expression value
	var result Value
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				switch e := r.(type) {
				case *VantaError:
					runErr = e
				case ctlExit:
					runErr = &exitError{Code: e.Code}
				case ctlReturn:
					runErr = rtErr(Span{}, "'return' outside a function")
				default:
					runErr = fmt.Errorf("%v", r)
				}
			}
		}()
		result = it.ExecStmts(prog, it.Globals)
	}()
	if runErr != nil {
		if ee, ok := runErr.(*exitError); ok {
			_ = ee
			fmt.Fprintln(stderr, formatErr(runErr))
			return
		}
		fmt.Fprintln(stderr, formatErr(runErr))
		return
	}
	if len(prog) > 0 {
		if _, isExpr := prog[len(prog)-1].(*ExprStmt); isExpr && result != nil {
			fmt.Fprintln(stdout, vantaStr(result))
		}
	}
}

// cmdFmt formats Vanta source files.
func cmdFmt(args []string, stdout, stderr io.Writer) int {
	write := false
	var files []string
	for _, a := range args {
		if a == "-w" {
			write = true
			continue
		}
		files = append(files, a)
	}
	if len(files) == 0 {
		fmt.Fprint(stderr, "vanta fmt: missing file\n\nUsage: vanta fmt [-w] <file.vt>...\n")
		return 2
	}
	rc := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(stderr, "vanta fmt:", err)
			rc = 1
			continue
		}
		formatted, err := FormatSource(string(data), file)
		if err != nil {
			fmt.Fprintln(stderr, err.Error())
			rc = 1
			continue
		}
		if write {
			if err := os.WriteFile(file, []byte(formatted), 0644); err != nil {
				fmt.Fprintln(stderr, "vanta fmt:", err)
				rc = 1
			}
		} else {
			fmt.Fprint(stdout, formatted)
		}
	}
	return rc
}
