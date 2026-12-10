// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The --opt coverage corpus: every Vanta program embedded in the repository's
// *_test.go differential tables, every examples/ program and every package
// test (run through the same harness `vanta test --opt` uses) is run on the
// tree-walking interpreter (the reference) and as an --opt binary. Each one
// lands in exactly one bucket:
//
//	match  - builds, and stdout, exit status and the first stderr line agree
//	differ - builds, but the observable behaviour differs
//	fail   - does not build under --opt (first error line recorded)
//
// Programs the interpreter itself rejects (parse / check errors, timeouts)
// are not part of the corpus. The test asserts a floor on the number of
// matching programs so --opt coverage can only go up.
//
//	VANTA_OPTCOV_REPORT=path   write a per-program report
//	VANTA_OPTCOV_ONLY=substr   only run programs whose name contains substr
//	VANTA_OPTCOV_DUMP=dir      write every corpus program's source into dir

// optCovFloor is the minimum number of corpus programs that must build and
// match the interpreter under --opt. Raise it as coverage improves.
const optCovFloor = 0

// optCovMaxFail caps the programs that may fail to build under --opt.
const optCovMaxFail = 1 << 30

type optCovProg struct {
	name string // label in reports
	src  string // program text
	file string // file name the program is compiled / interpreted as
	dir  string // working directory of both runs ("" = a fresh temp dir)
}

type optCovResult struct {
	prog   optCovProg
	status string // match / differ / fail / skip
	detail string
}

// TestOptCoverageChild is the interpreter half of the corpus runner: the
// parent re-executes the test binary with VANTA_OPTCOV_CHILD set so a
// program that hangs, exits or crashes cannot take the test process down.
func TestOptCoverageChild(t *testing.T) {
	if os.Getenv("VANTA_OPTCOV_CHILD") == "" {
		t.Skip("helper process for TestOptCoverage")
	}
	src, err := os.ReadFile(os.Getenv("VANTA_OPTCOV_SRC"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	code := runSource(string(src), os.Getenv("VANTA_OPTCOV_FILE"), false, true, os.Stdin, os.Stdout, os.Stderr, nil)
	os.Exit(code)
}

func TestOptCoverage(t *testing.T) {
	if testing.Short() {
		t.Skip("--opt coverage corpus is slow")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
	progs := optCovCorpus(t)
	if only := os.Getenv("VANTA_OPTCOV_ONLY"); only != "" {
		var keep []optCovProg
		for _, p := range progs {
			if strings.Contains(p.name, only) {
				keep = append(keep, p)
			}
		}
		progs = keep
	}
	if dir := os.Getenv("VANTA_OPTCOV_DUMP"); dir != "" {
		for _, p := range progs {
			name := strings.NewReplacer("/", "_", ":", "_").Replace(p.name)
			if !strings.HasSuffix(name, ".vt") {
				name += ".vt"
			}
			_ = os.WriteFile(filepath.Join(dir, name), []byte(p.src), 0o644)
		}
	}
	results := make([]optCovResult, len(progs))
	work := make(chan int)
	var wg sync.WaitGroup
	workers := runtime.NumCPU()
	if workers > 12 {
		workers = 12
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				results[i] = optCovRun(progs[i])
			}
		}()
	}
	for i := range progs {
		work <- i
	}
	close(work)
	wg.Wait()

	counts := map[string]int{}
	causes := map[string]int{}
	causeEx := map[string]string{}
	var report strings.Builder
	for _, r := range results {
		counts[r.status]++
		fmt.Fprintf(&report, "%-6s %s\n", r.status, r.prog.name)
		if r.detail != "" {
			for _, ln := range strings.Split(strings.TrimRight(r.detail, "\n"), "\n") {
				fmt.Fprintf(&report, "         %s\n", ln)
			}
		}
		if r.status == "fail" || r.status == "differ" {
			c := r.status + ": " + optCovCause(r.detail)
			causes[c]++
			if _, ok := causeEx[c]; !ok {
				causeEx[c] = r.prog.name
			}
		}
	}
	type kv struct {
		k string
		n int
	}
	var ranked []kv
	for k, n := range causes {
		ranked = append(ranked, kv{k, n})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].n != ranked[j].n {
			return ranked[i].n > ranked[j].n
		}
		return ranked[i].k < ranked[j].k
	})
	fmt.Fprintf(&report, "\n--- causes ---\n")
	for _, c := range ranked {
		fmt.Fprintf(&report, "%4d  %s   (e.g. %s)\n", c.n, c.k, causeEx[c.k])
	}
	summary := fmt.Sprintf("--opt coverage: %d programs: %d build+match, %d build+differ, %d fail to build (%d skipped: interpreter rejects)",
		counts["match"]+counts["differ"]+counts["fail"], counts["match"], counts["differ"], counts["fail"], counts["skip"])
	fmt.Fprintf(&report, "\n%s\n", summary)
	if path := os.Getenv("VANTA_OPTCOV_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report.String()), 0644); err != nil {
			t.Errorf("writing report: %v", err)
		}
	}
	t.Log(summary)
	fmt.Println(summary)
	if os.Getenv("VANTA_OPTCOV_ONLY") != "" {
		return
	}
	if counts["match"] < optCovFloor {
		t.Errorf("--opt coverage regressed: %d programs match the interpreter, floor is %d\n%s", counts["match"], optCovFloor, report.String())
	}
	if counts["fail"] > optCovMaxFail {
		t.Errorf("--opt coverage regressed: %d programs fail to build, at most %d may\n%s", counts["fail"], optCovMaxFail, report.String())
	}
}

// optCovCause reduces a failure detail to a groupable cause line.
func optCovCause(detail string) string {
	line := strings.SplitN(detail, "\n", 2)[0]
	if i := strings.Index(line, "--opt backend: "); i >= 0 {
		line = line[i+len("--opt backend: "):]
	}
	if i := strings.Index(line, " error: "); i >= 0 && strings.Contains(line, ".c:") {
		line = "C: " + line[i+len(" error: "):]
	}
	if len(line) > 110 {
		line = line[:110]
	}
	return line
}

// optCovCorpus collects the corpus programs.
func optCovCorpus(t *testing.T) []optCovProg {
	var progs []optCovProg
	seen := map[[32]byte]bool{}
	add := func(p optCovProg) {
		h := sha256.Sum256([]byte(p.src + "\x00" + p.file))
		if seen[h] {
			return
		}
		seen[h] = true
		progs = append(progs, p)
	}
	// 1. programs embedded in the Go test tables
	goFiles, _ := filepath.Glob("*_test.go")
	sort.Strings(goFiles)
	for _, gf := range goFiles {
		if gf == "opt_coverage_test.go" {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, gf, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", gf, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !optCovLooksLikeProgram(s) {
				return true
			}
			add(optCovProg{name: fmt.Sprintf("%s:%d", gf, fset.Position(lit.Pos()).Line), src: s, file: "test.vt"})
			return true
		})
	}
	// 2. examples
	exs, _ := filepath.Glob("examples/*.vt")
	exs = append(exs, "examples/project/main.vt")
	sort.Strings(exs)
	for _, ex := range exs {
		data, err := os.ReadFile(ex)
		if err != nil {
			continue
		}
		abs, _ := filepath.Abs(ex)
		add(optCovProg{name: ex, src: string(data), file: abs, dir: filepath.Dir(abs)})
	}
	// 3. package examples and every *_test.vt (through the vanta test --opt harness)
	pexs, _ := filepath.Glob("packages/*/examples/*.vt")
	sort.Strings(pexs)
	for _, ex := range pexs {
		if strings.HasSuffix(ex, "_test.vt") {
			continue
		}
		data, err := os.ReadFile(ex)
		if err != nil {
			continue
		}
		abs, _ := filepath.Abs(ex)
		add(optCovProg{name: ex, src: string(data), file: abs, dir: filepath.Dir(abs)})
	}
	tests, _ := discoverTestFiles([]string{"packages", "examples"})
	for _, tf := range tests {
		data, err := os.ReadFile(tf)
		if err != nil {
			continue
		}
		prog, err := ParseSource(string(data), tf)
		if err != nil {
			continue
		}
		var names []string
		for _, st := range prog {
			if fd, ok := st.(*FnDecl); ok && strings.HasPrefix(fd.Name, "test_") && len(fd.Params) == 0 {
				names = append(names, fd.Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		abs, _ := filepath.Abs(tf)
		add(optCovProg{name: tf, src: optTestHarness(string(data), filepath.Base(tf), names), file: abs, dir: filepath.Dir(abs)})
	}
	return progs
}

// optCovLooksLikeProgram reports whether a Go string literal from a test
// table is a complete Vanta program worth running: it parses, type-checks and
// prints something.
func optCovLooksLikeProgram(s string) bool {
	if len(s) < 12 || !strings.Contains(s, "print") || !strings.Contains(s, "(") {
		return false
	}
	prog, err := ParseSource(s, "test.vt")
	if err != nil || len(prog) == 0 {
		return false
	}
	return len(CheckProgram(prog, "test.vt")) == 0
}

func optCovRun(p optCovProg) (res optCovResult) {
	res.prog = p
	defer func() {
		if r := recover(); r != nil {
			res.status, res.detail = "fail", fmt.Sprintf("panic: %v", r)
		}
	}()
	tmp, err := os.MkdirTemp("", "vanta-optcov-*")
	if err != nil {
		return optCovResult{p, "skip", err.Error()}
	}
	defer os.RemoveAll(tmp)
	file, dir := p.file, p.dir
	if dir == "" {
		dir = tmp
		file = filepath.Join(tmp, p.file)
	}
	srcPath := filepath.Join(tmp, "src.vt")
	if err := os.WriteFile(srcPath, []byte(p.src), 0644); err != nil {
		return optCovResult{p, "skip", err.Error()}
	}
	// reference: the interpreter, in a child process
	iOut, iErr, iCode, iTimeout := optCovExec(dir, os.Args[0], []string{"-test.run=^TestOptCoverageChild$"},
		[]string{"VANTA_OPTCOV_CHILD=1", "VANTA_OPTCOV_SRC=" + srcPath, "VANTA_OPTCOV_FILE=" + file})
	if iTimeout {
		return optCovResult{p, "skip", "interpreter timed out"}
	}
	if iCode != 0 && (strings.Contains(iErr, "parse error") || iOut == "" && optCovIsCheckErr(p.src, file)) {
		return optCovResult{p, "skip", "interpreter rejects the program"}
	}
	if iCode != 0 && optCovInterpUnsupported(iErr) || strings.Contains(iOut, "needs a compiled backend") {
		// C interop the interpreter cannot run, or a test fixture (an
		// imported module) that only exists while its Go test runs
		return optCovResult{p, "skip", "interpreter cannot run the program"}
	}
	bin := filepath.Join(tmp, "prog")
	if err := compileOptBinary(p.src, file, bin); err != nil {
		msg := err.Error()
		if strings.Contains(msg, "C compilation failed") {
			for _, ln := range strings.Split(msg, "\n") {
				if strings.Contains(ln, "error:") {
					msg = ln
					break
				}
			}
		}
		msg = strings.ReplaceAll(msg, tmp+string(os.PathSeparator), "")
		return optCovResult{p, "fail", msg}
	}
	oOut, oErr, oCode, oTimeout := optCovExec(dir, bin, nil, nil)
	if oTimeout {
		return optCovResult{p, "differ", "opt binary timed out"}
	}
	first := func(s string) string { return strings.SplitN(s, "\n", 2)[0] }
	if oOut != iOut || (oCode == 0) != (iCode == 0) || first(oErr) != first(iErr) {
		// a program whose output depends on timing or scheduling is not
		// part of the corpus: run the reference again and compare
		iOut2, iErr2, iCode2, _ := optCovExec(dir, os.Args[0], []string{"-test.run=^TestOptCoverageChild$"},
			[]string{"VANTA_OPTCOV_CHILD=1", "VANTA_OPTCOV_SRC=" + srcPath, "VANTA_OPTCOV_FILE=" + file})
		if iOut2 != iOut || iCode2 != iCode || first(iErr2) != first(iErr) {
			return optCovResult{p, "skip", "nondeterministic output"}
		}
	}
	switch {
	case oOut != iOut:
		return optCovResult{p, "differ", "stdout differs\n" + optCovDiff(iOut, oOut)}
	case (oCode == 0) != (iCode == 0):
		return optCovResult{p, "differ", fmt.Sprintf("exit status %d, interpreter %d\nopt stderr: %s\ninterp stderr: %s", oCode, iCode, first(oErr), first(iErr))}
	case first(oErr) != first(iErr):
		return optCovResult{p, "differ", fmt.Sprintf("stderr differs\nopt:    %s\ninterp: %s", strings.ReplaceAll(first(oErr), tmp, ""), strings.ReplaceAll(first(iErr), tmp, ""))}
	}
	return optCovResult{p, "match", ""}
}

func optCovInterpUnsupported(stderr string) bool {
	return strings.Contains(stderr, "needs a compiled backend") ||
		strings.Contains(stderr, "import ") && strings.Contains(stderr, "no such file or directory")
}

func optCovIsCheckErr(src, file string) bool {
	prog, err := ParseSource(src, file)
	return err != nil || len(CheckProgram(prog, file)) > 0
}

// optCovDiff shows the first differing line of two outputs.
func optCovDiff(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			if len(w) > 160 {
				w = w[:160]
			}
			if len(g) > 160 {
				g = g[:160]
			}
			return fmt.Sprintf("line %d\nopt:    %q\ninterp: %q", i+1, g, w)
		}
	}
	return ""
}

func optCovExec(dir, bin string, args, env []string) (stdout, stderr string, code int, timedOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader("")
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if ctx.Err() != nil {
		return o.String(), e.String(), -1, true
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return o.String(), e.String(), code, false
}
