// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// cmdTest discovers *_test.vt files, runs every top-level test_* function
// in isolation, and reports pass/fail with stack traces.
func cmdTest(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cmdTestMode(args, stdin, stdout, stderr, cliMode{})
}

// cmdTestMode is cmdTest with --json support: PASS lines stay on stdout,
// failures become VANTA071 (runtime) / checker diagnostics on stderr in
// one JSON document, and --opt/--native backend build failures map to
// exit 3 (unsupported) / 4 (toolchain). --backend accepts
// opt|native|vm|interp (bytecode is an alias for vm); --no-fallback is
// accepted for symmetry with build (test modes never fall back).
func cmdTestMode(args []string, stdin io.Reader, stdout, stderr io.Writer, mode cliMode) int {
	testMode := "vm"
	jsonFlag := mode.json
	strict := mode.strict
	var paths []string
	args, sep := dropArgSeparator(args)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if sep >= 0 && i >= sep {
			paths = append(paths, a) // after `--`: always a path
			continue
		}
		if a == "--json" {
			jsonFlag = true
			continue
		}
		if a == "--no-fallback" {
			continue
		}
		if strings.HasPrefix(a, "--backend") {
			v, next, isBackend := backendFlagValue(args, i)
			usage := func(msg string) int {
				if jsonFlag {
					rep := newJSONReport("test", false)
					rep.Diagnostics = []jsonDiagnostic{usageDiag(msg)}
					writeJSONReport(stderr, rep)
					return exitUsage
				}
				fmt.Fprintln(stderr, msg)
				return exitUsage
			}
			if !isBackend {
				return usage("vanta test: --backend requires a value (opt|native|vm|interp)")
			}
			if !validBackend(v, "opt", "native", "vm", "interp", "bytecode") {
				return usage(fmt.Sprintf("vanta test: invalid --backend %q (want opt|native|vm|interp)", v))
			}
			if v == "bytecode" {
				v = "vm"
			}
			testMode = v
			i = next - 1
			continue
		}
		switch a {
		case "--strict", "--strict-contracts":
			strict = true
		case "--interp":
			testMode = "interp"
		case "--native":
			testMode = "native"
		case "--opt":
			testMode = "opt"
		case "--fast":
			testMode = "vm"
		default:
			paths = append(paths, a)
		}
	}
	backendName := testMode
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files, err := discoverTestFiles(paths)
	if err != nil {
		if jsonFlag {
			rep := newJSONReport("test", false)
			rep.Backend = backendName
			rep.ErrorKind = errKindCompile
			rep.Diagnostics = []jsonDiagnostic{ioDiag(err.Error())}
			writeJSONReport(stderr, rep)
			return exitCompile
		}
		fmt.Fprintln(stderr, "vanta test:", err)
		return 1
	}
	if len(files) == 0 {
		if jsonFlag {
			rep := newJSONReport("test", true)
			rep.Backend = backendName
			writeJSONReport(stderr, rep)
			return exitOK
		}
		fmt.Fprintln(stdout, "no test files found")
		return 0
	}
	passed, failed := 0, 0
	var diags []jsonDiagnostic
	backendExit := 0
	var backendKind errorKind
	anyCompile := false
	setBackendExit := func(kind errorKind) {
		if backendExit == 0 {
			backendExit = exitCodeForKind(kind)
			backendKind = kind
		}
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			if jsonFlag {
				d := ioDiag(err.Error())
				d.File = file
				diags = append(diags, d)
			} else {
				fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
			}
			failed++
			continue
		}
		src := string(data)
		prog, err := ParseSource(src, file)
		if err != nil {
			if jsonFlag {
				diags = append(diags, makeJSONDiag(err.Error(), src, file, "VANTA030"))
				anyCompile = true
			} else {
				fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
			}
			failed++
			continue
		}
		if strict {
			// Strict mode needs the verifier's facts, which
			// CheckProgram discards; proven violations fail the
			// file without running any of its tests. Unknown
			// obligations keep their runtime checks.
			errs, _, _, _, chk := CheckAndCollect(prog, file)
			if len(errs) > 0 {
				if jsonFlag {
					diags = append(diags, diagsFromCheckerErrs(errs, src, file)...)
					anyCompile = true
				} else {
					for _, e := range errs {
						fmt.Fprintf(stderr, "FAIL %s: %s\n", file, e)
					}
				}
				failed++
				continue
			}
			if chk != nil && chk.Verify != nil {
				if lines := chk.Verify.StrictViolations(); len(lines) > 0 {
					if jsonFlag {
						diags = append(diags, diagsFromCheckerErrs(lines, src, file)...)
						anyCompile = true
					} else {
						for _, line := range lines {
							fmt.Fprintf(stderr, "FAIL %s: %s\n", file, line)
						}
					}
					failed++
					continue
				}
			}
		} else if errs := CheckProgram(prog, file); len(errs) > 0 {
			if jsonFlag {
				diags = append(diags, diagsFromCheckerErrs(errs, src, file)...)
				anyCompile = true
			} else {
				for _, e := range errs {
					fmt.Fprintf(stderr, "FAIL %s: %s\n", file, e)
				}
			}
			failed++
			continue
		}
		var tests []string
		for _, st := range prog {
			if fd, ok := st.(*FnDecl); ok && strings.HasPrefix(fd.Name, "test_") && len(fd.Params) == 0 {
				tests = append(tests, fd.Name)
			}
		}
		if testMode == "opt" {
			p, f, kind, odiags := runOptTestsMode(src, file, tests, stdout, stderr, jsonFlag)
			passed += p
			failed += f
			if jsonFlag {
				diags = append(diags, odiags...)
				if kind != "" {
					setBackendExit(kind)
				}
			}
			continue
		}
		if testMode == "native" {
			if jsonFlag {
				var errBuf bytes.Buffer
				p, f := runNativeTests(prog, file, tests, stdout, &errBuf)
				passed += p
				failed += f
				for _, ln := range strings.Split(errBuf.String(), "\n") {
					ln = strings.TrimSpace(ln)
					if !strings.HasPrefix(ln, "FAIL ") {
						continue
					}
					msg := strings.TrimSpace(strings.TrimPrefix(ln, "FAIL "))
					code := "VANTA071"
					if strings.Contains(msg, "go toolchain not found") || strings.Contains(msg, "native build:") {
						code = "VANTA091"
						setBackendExit(errKindToolchain)
					}
					diags = append(diags, jsonDiagnostic{Code: code, Severity: "error", Message: msg, File: file})
				}
			} else {
				p, f := runNativeTests(prog, file, tests, stdout, stderr)
				passed += p
				failed += f
			}
			continue
		}
		// VM mode compiles the file once and reuses the immutable Program
		// for every test (each test still gets a fresh VM that re-runs the
		// top-level script, exactly as when compiling per test).
		var compiled *Program
		if testMode == "vm" && len(tests) > 0 {
			c, err := CompileProgram(prog, file, fileDirOf(file))
			if err != nil {
				fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
				failed++
				continue
			}
			compiled = c
		}
		for _, name := range tests {
			okRun, msg := runSingleTest(compiled, prog, file, name, testMode)
			if okRun {
				fmt.Fprintf(stdout, "PASS %s::%s\n", file, name)
				passed++
			} else {
				if jsonFlag {
					firstLine := msg
					if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
						firstLine = firstLine[:idx]
					}
					d := makeJSONDiag(firstLine, src, file, "VANTA071")
					d.Message = msg
					diags = append(diags, d)
				} else {
					fmt.Fprintf(stderr, "FAIL %s::%s: %s\n", file, name, msg)
				}
				failed++
			}
		}
	}
	if jsonFlag {
		rep := newJSONReport("test", failed == 0 && backendExit == 0)
		rep.Backend = backendName
		rep.Diagnostics = diags
		if backendExit != 0 {
			rep.ErrorKind = backendKind
			writeJSONReport(stderr, rep)
			return backendExit
		}
		if failed > 0 {
			if anyCompile {
				rep.ErrorKind = errKindCompile
			} else {
				rep.ErrorKind = errKindRuntime
			}
			writeJSONReport(stderr, rep)
			return exitCompile
		}
		writeJSONReport(stderr, rep)
		return exitOK
	}
	fmt.Fprintf(stdout, "ok: %d passed, %d failed\n", passed, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

func discoverTestFiles(paths []string) ([]string, error) {
	var files []string
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == p {
					return nil // the root itself is always searched, even "." or "./"
				}
				name := d.Name()
				if name == "vendor" || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), "_test.vt") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

func runSingleTest(compiled *Program, prog []Stmt, file, name, mode string) (bool, string) {
	dir := fileDirOf(file)
	if mode == "interp" {
		var outBuf, errBuf bytes.Buffer
		it := NewInterpreter(&outBuf, &errBuf, strings.NewReader(""), nil)
		if err := it.Run(prog, dir); err != nil {
			return false, formatErr(err)
		}
		fn, ok := it.Globals.Get(name)
		if !ok {
			return false, fmt.Sprintf("test function %s not found", name)
		}
		_, err := it.CallValue(fn, nil, Span{})
		if err != nil {
			return false, formatErr(err)
		}
		return true, ""
	}
	// VM mode: `compiled` is built once per file by cmdTest and reused
	// across tests; the VM only reads it (per-VM globals/frames), and each
	// test re-runs the top-level script below into a fresh VM.
	if compiled == nil {
		var err error
		compiled, err = CompileProgram(prog, file, dir)
		if err != nil {
			return false, err.Error()
		}
	}
	var outBuf, errBuf bytes.Buffer
	ctx := &CallCtx{Out: &outBuf, ErrOut: &errBuf, In: strings.NewReader(""), LineReader: &lineReader{R: strings.NewReader("")}}
	vm := NewVM(compiled, ctx)
	vm.PushVal(vmObj(&VMClosure{Fn: compiled.Script}))
	vm.CallFrame(&VMClosure{Fn: compiled.Script}, 0, nil, false)
	if _, err := vm.RunUntil(0); err != nil {
		return false, formatErr(err)
	}
	idx, ok := compiled.GlobalIdx[name]
	if !ok || idx >= len(vm.Globals) {
		return false, fmt.Sprintf("test function %s not found", name)
	}
	fn := vm.GetGlobal(idx)
	if _, err := vm.CallValue(fn, nil, Span{}); err != nil {
		return false, formatErr(err)
	}
	return true, ""
}

func runNativeTests(prog []Stmt, file string, tests []string, stdout, stderr io.Writer) (passed, failed int) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		fmt.Fprintf(stderr, "FAIL %s: go toolchain not found for --native\n", file)
		return 0, len(tests)
	}
	src, err := TranspileTestProgram(prog, file, tests)
	if err != nil {
		fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
		return 0, len(tests)
	}
	tmp, err := os.MkdirTemp("", "vanta-test-*")
	if err != nil {
		fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
		return 0, len(tests)
	}
	defer os.RemoveAll(tmp)
	os.WriteFile(filepath.Join(tmp, "main.go"), []byte(src), 0644)
	os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module vanta_native\n\ngo 1.24\n"), 0644)
	ffiData, ffiErr := os.ReadFile(filepath.Join(fileDirOf(file), "ffi.go"))
	if ffiErr == nil {
		os.WriteFile(filepath.Join(tmp, "ffi.go"), ffiData, 0644)
	}
	bin := filepath.Join(tmp, "prog")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Dir = tmp
	build.Env = nativeBuildEnv(ffiData)
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(stderr, "FAIL %s: native build: %v\n%s\n", file, err, string(out))
		return 0, len(tests)
	}
	cmd := exec.Command(bin)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	io.WriteString(stdout, outBuf.String())
	io.WriteString(stderr, errBuf.String())
	p := bytes.Count(outBuf.Bytes(), []byte("PASS "))
	f := bytes.Count(errBuf.Bytes(), []byte("FAIL "))
	if runErr != nil && p+f == 0 {
		return 0, len(tests)
	}
	if p+f < len(tests) {
		// driver died mid-run (init failure): remaining tests failed
		f += len(tests) - (p + f)
	}
	return p, f
}
