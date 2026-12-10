// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestNativeCorpusCoverage measures how much of the existing Vanta corpus
// the --native backend (Vanta -> Go) runs with the same output as the
// tree-walking interpreter. The corpus is:
//
//   - every Vanta program embedded as a string literal in the repository's
//     *_test.go files that parses, type-checks and prints something,
//   - every examples/*.vt and packages/*/examples/*.vt program,
//   - every *_test.vt file under packages/ and examples/, run through a
//     generated driver that calls each test_* function inside try/catch.
//
// Each program runs on the interpreter (`vanta run --interp`) and as a
// native build (`vanta build --native` + run), using a vanta binary built
// from this checkout. The outcome is one of
// "match", "differs" (stdout, exit status or uncaught-error message) or
// "build" (the native build fails). Programs the interpreter itself cannot
// finish (timeout) are skipped. The test prints the numbers and fails when
// they regress below the recorded floor.
//
// VANTA_CORPUS_REPORT=<file> writes a per-program report (with the first
// error or difference line) for triage.

// Floors: raise these when the native backend improves.
const (
	nativeCorpusMinMatch    = 0
	nativeCorpusMaxBuildErr = 1 << 30
)

type corpusProg struct {
	id   string // stable display name
	src  string // program text (written to file unless path is set)
	path string // existing file to run in place (examples)
	dir  string // directory to copy alongside (package tests), relative to the repo
	rel  string // path of the program inside the copied dir
}

type corpusResult struct {
	id, outcome, detail string
}

type corpusRun struct {
	stdout, stderr string
	code           int
	timeout        bool
}

func corpusExec(dir string, timeout time.Duration, env []string, name string, args ...string) corpusRun {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 2 * time.Second
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	r := corpusRun{stdout: so.String(), stderr: se.String()}
	if ctx.Err() != nil {
		r.timeout = true
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			r.code = ee.ExitCode()
		} else {
			r.code = -1
		}
	}
	return r
}

// corpusVantaBin is a vanta binary built from this checkout (without the
// race detector, so the interpreter runs at full speed under go test -race).
var corpusVantaBin string

func corpusVanta(dir string, timeout time.Duration, args ...string) corpusRun {
	return corpusExec(dir, timeout, nil, corpusVantaBin, args...)
}

var (
	corpusLocRe = regexp.MustCompile(`^\S*?:\d+:\d+: `)
)

// corpusErrMsg extracts the uncaught-error message from a backend's stderr.
func corpusErrMsg(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = corpusLocRe.ReplaceAllString(line, "")
		line = strings.TrimPrefix(line, "error: ")
		line = strings.TrimPrefix(line, "runtime error: ")
		return line
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// firstGoError picks the first compiler diagnostic out of `go build` output.
func firstGoError(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, ".go:") {
			return firstLine(line)
		}
	}
	return firstLine(s)
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return fmt.Sprintf("line %d: interp %q native %q", i+1, firstLine(x), firstLine(y))
		}
	}
	return ""
}

// corpusFromGoTests collects Vanta programs embedded in *_test.go files.
func corpusFromGoTests(t *testing.T) []corpusProg {
	files, _ := filepath.Glob("*_test.go")
	sort.Strings(files)
	seen := map[string]bool{}
	var progs []corpusProg
	for _, f := range files {
		if f == "native_coverage_test.go" {
			continue
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !strings.Contains(s, "print(") || seen[s] {
				return true
			}
			prog, err := ParseSource(s, "main.vt")
			if err != nil || len(prog) == 0 {
				return true
			}
			if errs := CheckProgram(prog, "main.vt"); len(errs) > 0 {
				return true
			}
			// Programs that need files next to them, the network, the
			// environment or the C backend's FFI are not self-contained.
			for _, skip := range []string{`import "./`, `import "../`, "#[link", "#[header", "extern fn"} {
				if strings.Contains(s, skip) {
					return true
				}
			}
			seen[s] = true
			progs = append(progs, corpusProg{id: fmt.Sprintf("%s:%d", f, fset.Position(lit.Pos()).Line), src: s})
			return true
		})
	}
	return progs
}

func corpusFromFiles() []corpusProg {
	var progs []corpusProg
	ex, _ := filepath.Glob("examples/*.vt")
	pex, _ := filepath.Glob("packages/*/examples/*.vt")
	for _, p := range append(ex, pex...) {
		if strings.HasSuffix(p, "_test.vt") {
			continue
		}
		progs = append(progs, corpusProg{id: p, path: p})
	}
	ex2, _ := filepath.Glob("examples/*/main.vt")
	for _, p := range ex2 {
		progs = append(progs, corpusProg{id: p, path: p})
	}
	// test files: package tests and example tests, via a generated driver
	var tests []string
	filepath.WalkDir("packages", func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "_test.vt") {
			tests = append(tests, p)
		}
		return nil
	})
	filepath.WalkDir("examples", func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "_test.vt") {
			tests = append(tests, p)
		}
		return nil
	})
	sort.Strings(tests)
	for _, p := range tests {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		prog, err := ParseSource(string(data), p)
		if err != nil {
			continue
		}
		var sb strings.Builder
		sb.Write(data)
		sb.WriteString("\n// corpus driver\n")
		for _, st := range prog {
			if fd, ok := st.(*FnDecl); ok && strings.HasPrefix(fd.Name, "test_") && len(fd.Params) == 0 {
				fmt.Fprintf(&sb, "try { %s(); print(\"PASS %s\") } catch e { print(\"FAIL %s:\", e) }\n", fd.Name, fd.Name, fd.Name)
			}
		}
		parts := strings.SplitN(filepath.ToSlash(p), "/", 3)
		root := parts[0] + "/" + parts[1]
		rel, _ := filepath.Rel(root, p)
		rel = filepath.Join(filepath.Dir(rel), "corpus_driver_"+filepath.Base(p))
		progs = append(progs, corpusProg{id: p, src: sb.String(), dir: root, rel: rel})
	}
	return progs
}

func corpusCopyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0644)
	})
}

func runCorpusProg(t *testing.T, root string, p corpusProg, work string) corpusResult {
	res := corpusResult{id: p.id}
	var file string
	switch {
	case p.path != "":
		file = filepath.Join(root, p.path)
	case p.dir != "":
		if err := corpusCopyTree(filepath.Join(root, p.dir), work); err != nil {
			res.outcome, res.detail = "skip", err.Error()
			return res
		}
		file = filepath.Join(work, p.rel)
		os.WriteFile(file, []byte(p.src), 0644)
	default:
		file = filepath.Join(work, "main.vt")
		os.WriteFile(file, []byte(p.src), 0644)
	}
	dir := filepath.Dir(file)
	ir := corpusVanta(dir, 60*time.Second, "run", "--interp", file)
	if ir.timeout {
		res.outcome, res.detail = "skip", "interpreter timed out"
		return res
	}
	if ir.code != 0 && strings.Contains(ir.stderr, "import \"") && strings.Contains(ir.stderr, "no such file") {
		res.outcome, res.detail = "skip", "needs module files the snippet's test writes"
		return res
	}
	bin := filepath.Join(work, "native_prog")
	br := corpusVanta(dir, 180*time.Second, "build", "--native", file, "-o", bin)
	if br.code != 0 {
		res.outcome = "build"
		msg := br.stderr
		if i := strings.Index(msg, "\n# "); i >= 0 {
			msg = msg[i+1:]
		}
		if strings.Contains(br.stderr, ".go:") {
			res.detail = firstGoError(msg)
		} else {
			res.detail = firstLine(br.stderr + br.stdout)
		}
		return res
	}
	nr := corpusExec(dir, 20*time.Second, nil, bin)
	res.outcome, res.detail = corpusCompare(ir, nr)
	if res.outcome == "differs" && !nr.timeout {
		// A program whose output changes from run to run (clock, timing,
		// fiber scheduling) cannot be compared.
		ir2 := corpusVanta(dir, 20*time.Second, "run", "--interp", file)
		nr2 := corpusExec(dir, 20*time.Second, nil, bin)
		if o, _ := corpusCompare(ir, ir2); o != "match" {
			res.outcome, res.detail = "skip", "nondeterministic output (interpreter)"
		} else if o, _ := corpusCompare(nr, nr2); o != "match" {
			res.outcome, res.detail = "skip", "nondeterministic output (native)"
		}
	}
	return res
}

var corpusStampRe = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d`)

func corpusCompare(ir, nr corpusRun) (outcome, detail string) {
	iout := corpusStampRe.ReplaceAllString(ir.stdout, "<time>")
	nout := corpusStampRe.ReplaceAllString(nr.stdout, "<time>")
	switch {
	case nr.timeout:
		return "differs", "native timed out"
	case iout != nout:
		return "differs", "stdout " + firstDiff(iout, nout)
	case (ir.code == 0) != (nr.code == 0):
		return "differs", fmt.Sprintf("exit interp=%d native=%d: interp %q native %q", ir.code, nr.code, corpusErrMsg(ir.stderr), corpusErrMsg(nr.stderr))
	case ir.code != 0 && corpusErrMsg(ir.stderr) != corpusErrMsg(nr.stderr):
		return "differs", fmt.Sprintf("error interp %q native %q", corpusErrMsg(ir.stderr), corpusErrMsg(nr.stderr))
	}
	return "match", ""
}

func TestNativeCorpusCoverage(t *testing.T) {
	if testing.Short() {
		t.Skip("native corpus builds hundreds of Go binaries; skipped with -short")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	progs := append(corpusFromGoTests(t), corpusFromFiles()...)
	if only := os.Getenv("VANTA_CORPUS_ONLY"); only != "" {
		var keep []corpusProg
		for _, p := range progs {
			if strings.Contains(p.id, only) {
				keep = append(keep, p)
			}
		}
		progs = keep
	}
	tmp := t.TempDir()
	corpusVantaBin = filepath.Join(tmp, "vanta")
	if out, err := exec.Command("go", "build", "-o", corpusVantaBin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building vanta: %v\n%s", err, out)
	}
	results := make([]corpusResult, len(progs))
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	var wg sync.WaitGroup
	jobs := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				work := filepath.Join(tmp, strconv.Itoa(i))
				os.MkdirAll(work, 0755)
				results[i] = runCorpusProg(t, root, progs[i], work)
				os.RemoveAll(work)
			}
		}()
	}
	for i := range progs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	counts := map[string]int{}
	for _, r := range results {
		counts[r.outcome]++
	}
	summary := fmt.Sprintf("native corpus: %d programs: %d match, %d differ, %d fail to build, %d skipped",
		len(results), counts["match"], counts["differs"], counts["build"], counts["skip"])
	t.Log(summary)
	fmt.Println(summary)
	if path := os.Getenv("VANTA_CORPUS_REPORT"); path != "" {
		var sb strings.Builder
		sb.WriteString(summary + "\n")
		for _, oc := range []string{"build", "differs", "skip", "match"} {
			for i, r := range results {
				if r.outcome == oc {
					fmt.Fprintf(&sb, "%-8s %s\t%s\n", oc, r.id, r.detail)
					if oc != "match" && os.Getenv("VANTA_CORPUS_SRC") != "" && progs[i].src != "" {
						sb.WriteString(indentSrc(progs[i].src))
					}
				}
			}
		}
		os.WriteFile(path, []byte(sb.String()), 0644)
	}
	if counts["match"] < nativeCorpusMinMatch {
		t.Errorf("native corpus regressed: %d programs match the interpreter, floor is %d", counts["match"], nativeCorpusMinMatch)
	}
	if counts["build"] > nativeCorpusMaxBuildErr {
		t.Errorf("native corpus regressed: %d programs fail to build, ceiling is %d", counts["build"], nativeCorpusMaxBuildErr)
	}
	if t.Failed() || testing.Verbose() {
		for _, r := range results {
			if r.outcome == "build" || r.outcome == "differs" {
				t.Logf("%s %s: %s", r.outcome, r.id, r.detail)
			}
		}
	}
}

func indentSrc(s string) string {
	var sb strings.Builder
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		sb.WriteString("    | " + l + "\n")
	}
	return sb.String()
}
