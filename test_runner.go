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
	mode := "vm"
	var paths []string
	args, sep := dropArgSeparator(args)
	for i, a := range args {
		if sep >= 0 && i >= sep {
			paths = append(paths, a) // after `--`: always a path
			continue
		}
		switch a {
		case "--interp":
			mode = "interp"
		case "--native":
			mode = "native"
		case "--opt":
			mode = "opt"
		case "--fast":
			mode = "vm"
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files, err := discoverTestFiles(paths)
	if err != nil {
		fmt.Fprintln(stderr, "vanta test:", err)
		return 1
	}
	if len(files) == 0 {
		fmt.Fprintln(stdout, "no test files found")
		return 0
	}
	passed, failed := 0, 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
			failed++
			continue
		}
		prog, err := ParseSource(string(data), file)
		if err != nil {
			fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
			failed++
			continue
		}
		if errs := CheckProgram(prog, file); len(errs) > 0 {
			for _, e := range errs {
				fmt.Fprintf(stderr, "FAIL %s: %s\n", file, e)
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
		if mode == "opt" {
			p, f := runOptTests(string(data), file, tests, stdout, stderr)
			passed += p
			failed += f
			continue
		}
		if mode == "native" {
			p, f := runNativeTests(prog, file, tests, stdout, stderr)
			passed += p
			failed += f
			continue
		}
		for _, name := range tests {
			okRun, msg := runSingleTest(prog, file, name, mode)
			if okRun {
				fmt.Fprintf(stdout, "PASS %s::%s\n", file, name)
				passed++
			} else {
				fmt.Fprintf(stderr, "FAIL %s::%s: %s\n", file, name, msg)
				failed++
			}
		}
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

func runSingleTest(prog []Stmt, file, name, mode string) (bool, string) {
	dir := fileDirOf(file)
	if mode == "interp" {
		var outBuf, errBuf bytes.Buffer
		it := NewInterpreter(&outBuf, &errBuf, strings.NewReader(""), nil)
		if err := it.Run(prog, dir); err != nil {
			return false, formatErr(err)
		}
		fn, ok := it.Globals.get(name)
		if !ok {
			return false, fmt.Sprintf("test function %s not found", name)
		}
		_, err := it.CallValue(fn, nil, Span{})
		if err != nil {
			return false, formatErr(err)
		}
		return true, ""
	}
	// VM mode: compile once per test file call is wasteful; compile here is
	// acceptable for test-runner scale (files are small).
	compiled, err := CompileProgram(prog, file, dir)
	if err != nil {
		return false, err.Error()
	}
	var outBuf, errBuf bytes.Buffer
	ctx := &CallCtx{Out: &outBuf, ErrOut: &errBuf, In: strings.NewReader(""), LineReader: &lineReader{r: strings.NewReader("")}}
	vm := NewVM(compiled, ctx)
	vm.pushVal(vmObj(&VMClosure{Fn: compiled.Script}))
	vm.callFrame(&VMClosure{Fn: compiled.Script}, 0, nil, false)
	if _, err := vm.runUntil(0); err != nil {
		return false, formatErr(err)
	}
	idx, ok := compiled.globalIdx[name]
	if !ok || idx >= len(vm.globals) {
		return false, fmt.Sprintf("test function %s not found", name)
	}
	fn := vm.getGlobal(idx)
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
	if ffiData, ferr := os.ReadFile(filepath.Join(fileDirOf(file), "ffi.go")); ferr == nil {
		os.WriteFile(filepath.Join(tmp, "ffi.go"), ffiData, 0644)
	}
	bin := filepath.Join(tmp, "prog")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Dir = tmp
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
