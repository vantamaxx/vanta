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
	p.rebuildIndexes()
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

func checkStrictContracts(args []string, stderr io.Writer) bool {
	file := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" {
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
		return true
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return true
	}
	prog, err := ParseSource(string(data), file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return false
	}
	errs, _, _, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, string(data)))
		}
		return false
	}
	if chk != nil && chk.Verify != nil && len(chk.Verify.StaticViolations) > 0 {
		for _, sv := range chk.Verify.StaticViolations {
			fmt.Fprintln(stderr, FormatDiagnostic(sv, string(data)))
		}
		return false
	}
	return true
}

func cmdBuild(args []string, stdout, stderr io.Writer) int {
	native := false
	opt := false
	bytecode := false
	strictContracts := false
	var rest []string
	args, sep := dropArgSeparator(args)
	for i, a := range args {
		if sep >= 0 && i >= sep {
			rest = append(rest, a) // after `--`: positional
			continue
		}
		if a == "--native" {
			native = true
			continue
		}
		if a == "--opt" {
			opt = true
			continue
		}
		if a == "--bytecode" {
			bytecode = true
			continue
		}
		if a == "--strict-contracts" {
			strictContracts = true
			continue
		}
		rest = append(rest, a)
	}
	if strictContracts && !checkStrictContracts(rest, stderr) {
		return 1
	}
	python := false
	for _, a := range rest {
		if a == "--python" {
			python = true
		}
		if a == "--python" && (native || bytecode) {
			fmt.Fprint(stderr, "vanta build: --python is an --opt mode (cannot be combined with --native/--bytecode)\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n")
			return 2
		}
	}
	if opt || python {
		// --python implies --opt --lib; its failures are final (no
		// fallback to the native/bytecode backends).
		return cmdBuildOpt(rest, stdout, stderr)
	}
	// --target=<goos/goarch> is handled inside cmdBuildNative via args scan
	if native {
		return cmdBuildNative(rest, stdout, stderr)
	}
	if bytecode {
		return cmdBuildBytecode(rest, stdout, stderr)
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
		fmt.Fprint(stderr, "vanta build: missing file\n\nUsage: vanta build <file.vt> [-o <prog>]\n")
		return 2
	}
	hasTarget := false
	for _, a := range rest {
		if strings.HasPrefix(a, "--target=") {
			hasTarget = true
		}
	}
	if !hasTarget {
		var ob, oe bytes.Buffer
		if cmdBuildOpt(rest, &ob, &oe) == 0 {
			stdout.Write(ob.Bytes())
			stderr.Write(oe.Bytes())
			return 0
		}
		fmt.Fprintln(stderr, "vanta build: --opt backend unavailable; falling back to --native")
	}
	var nb, ne bytes.Buffer
	if cmdBuildNative(rest, &nb, &ne) == 0 {
		stdout.Write(nb.Bytes())
		stderr.Write(ne.Bytes())
		return 0
	}
	fmt.Fprintln(stderr, "vanta build: --native backend unavailable; falling back to bytecode")
	return cmdBuildBytecode(rest, stdout, stderr)
}

func cmdBuildBytecode(rest []string, stdout, stderr io.Writer) int {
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
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	prog, err := ParseSource(string(data), file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return 1
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, string(data)))
		}
		return 1
	}
	p, err := CompileProgram(prog, file, fileDirOf(file))
	if err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		return 1
	}
	payload, err := SerializeProgram(p)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build: serialize:", err)
		return 1
	}
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	binBytes, err := os.ReadFile(exe)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	var trailer [16]byte
	binary.LittleEndian.PutUint64(trailer[:8], uint64(len(payload)))
	copy(trailer[8:], trailerMagic)
	// Write to a temp file beside the output and rename it into place, so a
	// failed build never leaves a truncated executable (or clobbers a file).
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	tmpOut := f.Name()
	for _, chunk := range [][]byte{binBytes, payload, trailer[:]} {
		if _, err := f.Write(chunk); err != nil {
			f.Close()
			os.Remove(tmpOut)
			fmt.Fprintln(stderr, "vanta build:", err)
			return 1
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpOut)
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	if err := os.Chmod(tmpOut, 0755); err != nil {
		os.Remove(tmpOut)
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	if err := os.Rename(tmpOut, out); err != nil {
		os.Remove(tmpOut)
		fmt.Fprintln(stderr, "vanta build:", err)
		return 1
	}
	fmt.Fprintf(stdout, "built %s (%s, %d bytes bytecode)\n", out, file, len(payload))
	return 0
}

// cmdBuildNative transpiles Vanta to Go and compiles a native binary.
func cmdBuildNative(args []string, stdout, stderr io.Writer) int {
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
		if file == "" {
			file = a
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta build --native: missing file\n\nUsage: vanta build --native <file.vt> [-o <prog>]\n")
		return 2
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --native: `go` toolchain not found in PATH (required for native builds)")
		return 1
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		return 1
	}
	prog, err := ParseSource(string(data), file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return 1
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, string(data)))
		}
		return 1
	}
	src, err := TranspileProgram(prog, file)
	if err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		return 1
	}
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	if err := secCheckOutputNotSource(file, out); err != nil {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "vanta-native-*")
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		return 1
	}
	goFile := filepath.Join(dir, "main.go")
	if ffiData, ferr := os.ReadFile(filepath.Join(fileDirOf(file), "ffi.go")); ferr == nil {
		os.WriteFile(filepath.Join(dir, "ffi.go"), ffiData, 0644)
	}
	keepNative := os.Getenv("VANTA_KEEP_NATIVE") != ""
	if err := os.WriteFile(goFile, []byte(src), 0644); err != nil {
		fmt.Fprintln(stderr, "vanta build --native:", err)
		os.RemoveAll(dir)
		return 1
	}
	if keepNative {
		fmt.Fprintf(stdout, "native source: %s\n", goFile)
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module vanta_native\n\ngo 1.23\n"), 0644)
	cmd := exec.Command(goBin, "build", "-o", absOut(out), ".")
	cmd.Dir = dir
	if target != "" {
		parts := strings.SplitN(target, "/", 2)
		env := os.Environ()
		if len(parts) == 2 {
			env = append(env, "GOOS="+parts[0], "GOARCH="+parts[1])
		}
		cmd.Env = env
	}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(stderr, "vanta build --native: go build failed")
		keep := filepath.Join(filepath.Dir(absOut(out)), filepath.Base(out)+".native.go")
		os.WriteFile(keep, []byte(src), 0644)
		fmt.Fprintf(stderr, "generated Go source kept at %s\n", keep)
		if !keepNative {
			os.RemoveAll(dir)
		}
		return 1
	}
	if !keepNative {
		os.RemoveAll(dir)
	}
	fmt.Fprintf(stdout, "built %s (%s, native)\n", out, file)
	return 0
}

// cmdBuildOpt compiles Vanta directly to zero-GC C11 and optimizes via Clang/LLVM -O3.
func cmdBuildOpt(args []string, stdout, stderr io.Writer) int {
	var file, out string
	var opts optBuildOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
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
		fmt.Fprint(stderr, "vanta build --opt: missing file\n\nUsage: vanta build --opt [--debug|--lib|--python|--freestanding] <file.vanta> [-o <out>]\n")
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta build --opt:", err)
		return 1
	}
	if opts.Python {
		if opts.Freestanding {
			fmt.Fprint(stderr, "vanta build --python: --freestanding is not supported: Python extension builds are dynamic (hosted libc + libpython ABI)\n\nUsage: vanta build --opt --lib --python <file.vt> [-o <module>]\n")
			return 2
		}
		outPath, perr := compilePyExt(string(data), file, out, opts.Debug)
		if perr != nil {
			fmt.Fprintln(stderr, "vanta build --python:", perr)
			return 1
		}
		fmt.Fprintf(stdout, "built %s (%s, CPython extension)\n", outPath, file)
		return 0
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
		return 1
	}
	if err := compileOptArtifact(string(data), file, absOut(out), opts); err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return 1
	}
	mode := "opt/LLVM"
	if opts.Freestanding {
		mode = "opt/LLVM freestanding (zero-libc) + .h"
	} else if opts.Lib {
		mode = "opt/LLVM C-ABI library + .h"
	} else if opts.Debug {
		mode = "opt/LLVM + DWARF debug"
	}
	fmt.Fprintf(stdout, "built %s (%s, %s)\n", out, file, mode)
	return 0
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
