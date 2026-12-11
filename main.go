// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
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
  vanta run [--fast|--interp|--opt] [--no-check] (<file.vanta> | -e <code>) [args...]
  vanta -e <code>             evaluate inline Vanta code
  vanta repl                  interactive interpreter (default with no args)
  vanta check <file.vanta>    parse + type/borrow/ownership/arena check
  vanta build [--opt|--native|--bytecode] [--debug|--lib|--freestanding] <file.vanta> -o <out>
                              (default: tries --opt, then --native, then bytecode)
  vanta build --opt --lib --python <file.vt> -o <module>
                              build a CPython extension module (see docs/python-interop.md)
  vanta profile [--trace out.json] <file.vanta>   profile function hotspots (+ Chrome Trace)
  vanta debug <file.vanta>    interactive source-level step debugger
  vanta lsp                   start Language Server Protocol (JSON-RPC stdio)
  vanta bench                 run the benchmark suite vs Rust / Python 3 / Node
  vanta fmt [-w] <file.vanta> format source (stdout, or -w to rewrite)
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
  vanta test [--interp|--native|--opt] [path...]  run *_test.vt test_* functions
  vanta completion <bash|zsh|fish>  generate shell completion scripts
  vanta version [--verbose]

Flags for run:
  --fast       bytecode VM (default)
  --interp     tree-walking interpreter (supports fibers/channels)
  --opt        zero-GC LLVM/Clang -O3 native execution (fastest)
  --no-check   skip static type checking

Examples:
  vanta run hello.vt
  vanta repl
`

func ParseFile(path string) ([]Stmt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseSource(string(data), path)
}

func formatErr(err error) string {
	if ve, ok := err.(*VantaError); ok {
		base := formatErrInner(ve)
		if len(ve.Trace) > 0 {
			return base + "\nstack:\n  " + strings.Join(ve.Trace, "\n  ")
		}
		return base
	}
	return err.Error()
}

func formatErrInner(ve *VantaError) string {
	if ve.Msg != "" {
		if ve.Span.File != "" || ve.Span.Line > 0 {
			return fmt.Sprintf("%s: %s", ve.Span.String(), ve.Msg)
		}
		return ve.Msg
	}
	if ve.Span.File != "" || ve.Span.Line > 0 {
		return fmt.Sprintf("%s: thrown: %s", ve.Span.String(), vantaStr(ve.Val))
	}
	return fmt.Sprintf("thrown: %s", vantaStr(ve.Val))
}

func fileDirOf(path string) string {
	if path == "" || path == "<stdin>" || path == "<repl>" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Dir(path)
	}
	return filepath.Dir(abs)
}

// runSource parses, (optionally checks), and executes source. Returns exit code.
func runSource(src, file string, fast bool, check bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) int {
	prog, err := ParseSource(src, file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		return 1
	}
	if check {
		if errs := CheckProgram(prog, file); len(errs) > 0 {
			for _, e := range errs {
				fmt.Fprintln(stderr, FormatDiagnostic(e, src))
			}
			return 1
		}
	}
	return execProgram(prog, file, fast, stdin, stdout, stderr, progArgs)
}

func execProgram(prog []Stmt, file string, fast bool, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) int {
	dir := fileDirOf(file)
	if fast {
		code, err := RunVMProgram(prog, file, dir, stdin, stdout, stderr, progArgs)
		if err != nil {
			fmt.Fprintln(stderr, formatErr(err))
			return 1
		}
		return code
	}
	it := NewInterpreter(stdout, stderr, stdin, progArgs)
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

func cmdRun(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fast := true
	opt := false
	check := true
	var file, evalCode string
	hasEval := false
	var progArgs []string
	optsDone := false // a `--` before the file ends option parsing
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
		if file == "" && !hasEval && a == "--fast" {
			fast = true
			continue
		}
		if file == "" && !hasEval && a == "--interp" {
			fast = false
			continue
		}
		if file == "" && !hasEval && a == "--opt" {
			opt = true
			continue
		}
		if file == "" && !hasEval && a == "--no-check" {
			check = false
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
	progArgs = stripLeadingSeparator(progArgs)
	if file == "" && !hasEval {
		fmt.Fprint(stderr, "vanta run: missing file\n\n"+usageText)
		return 2
	}
	if opt {
		var src string
		srcName := file
		if hasEval {
			src = evalCode
			srcName = "<eval>"
		} else if file == "-" {
			b, _ := io.ReadAll(stdin)
			src = string(b)
		} else {
			b, err := os.ReadFile(file)
			if err != nil {
				fmt.Fprintln(stderr, "vanta run --opt:", err)
				return 1
			}
			src = string(b)
		}
		dir, err := os.MkdirTemp("", "vanta-run-opt-*")
		if err != nil {
			fmt.Fprintln(stderr, "vanta run --opt:", err)
			return 1
		}
		defer os.RemoveAll(dir)
		bin := filepath.Join(dir, "prog")
		if err := compileOptBinary(src, srcName, bin); err != nil {
			fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
			return 1
		}
		cmd := exec.Command(bin, progArgs...)
		cmd.Stdin = stdin
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			fmt.Fprintln(stderr, "vanta run --opt:", err)
			return 1
		}
		return 0
	}
	if hasEval {
		return runSource(evalCode, "<eval>", fast, check, stdin, stdout, stderr, progArgs)
	}
	if file == "-" {
		data, _ := io.ReadAll(stdin)
		return runSource(string(data), "<stdin>", fast, check, stdin, stdout, stderr, progArgs)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta run:", err)
		return 1
	}
	return runSource(string(data), file, fast, check, stdin, stdout, stderr, progArgs)
}

func cmdCheck(args []string, stdout, stderr io.Writer) int {
	verify := false
	file := ""
	for _, a := range args {
		if a == "--verify" {
			verify = true
			continue
		}
		if file == "" {
			file = a
		}
	}
	if file == "" {
		fmt.Fprintln(stderr, "vanta check: missing file")
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta check:", err)
		return 1
	}
	prog, err := ParseSource(string(data), file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return 1
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, string(data)))
		}
		return 1
	}
	if verify && chk != nil && chk.Verify != nil {
		if len(chk.Verify.StaticViolations) > 0 {
			for _, v := range chk.Verify.StaticViolations {
				fmt.Fprintln(stderr, FormatDiagnostic(v, string(data)))
			}
			return 1
		}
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
	collect(it.Globals.snapshot())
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
					runErr = &exitError{code: e.Code}
				case ctlReturn:
					runErr = rtErr(Span{}, "'return' outside a function")
				default:
					runErr = fmt.Errorf("%v", r)
				}
			}
		}()
		result = it.execStmts(prog, it.Globals)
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
