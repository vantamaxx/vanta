// Command evidence is Vanta's reproducible evidence harness (Roadmap §10).
//
// It measures — never asserts — compute, memory, compile-time, science,
// plotting, web, daily-task, safety and agent-harness behaviour, and
// writes one JSON report pinning toolchain versions and host hardware so
// every number in docs/evidence.md can be traced to a dated run.
//
// Suites: ComputeBench, MemoryBench, CompileBench, ScienceBench,
// PlotBench, WebBench, DailyBench, SafetyBench, AgentBench.
//
// Honesty rules enforced here:
//   - Missing toolchains/packages produce status "skipped"/"unsupported"
//     with the probe error attached — never fabricated numbers.
//   - Every timed cell reports median/min/max over N samples (+N).
//   - Cross-language outputs are compared; disagreements are recorded in
//     the case note instead of silently passed.
//   - Memory is best-effort ru_maxrss from wait4; the unit convention per
//     OS is recorded (bytes on darwin/BSD, KiB on Linux).
//   - PlotBench skips with a note when packages/plot is absent.
//
// Usage:
//
//	evidence [-root DIR] [-vanta PATH] [-reps N] [-reduced]
//	         [-suites a,b,c] [-out FILE.json]
//
// Defaults: root ".", vanta $VANTA_BIN or ./vanta or PATH, reps 5
// (3 in -reduced mode), all suites, report to stdout as JSON (plus a
// compact human summary on stderr). See src/bootstrap/evidence.sh for
// the canonical invocation that writes docs/evidence-data/*.json.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const schemaVersion = 1

// ------------------------------------------------------------------ config

type config struct {
	root     string
	vantaBin string
	reps     int
	reduced  bool
	suites   []string
	out      string
	work     string // temp dir for generated programs/binaries
	versions map[string]any
	hardware map[string]any
}

var allSuites = []string{
	"compute", "memory", "compile", "science", "plot",
	"web", "daily", "safety", "agent",
}

// ------------------------------------------------------------------ report types

// ImplResult is one implementation's measurement within a case.
type ImplResult struct {
	Label        string    `json:"label"`
	Status       string    `json:"status"` // ok | failed | timeout | skipped | unsupported
	MedianMs     float64   `json:"median_ms,omitempty"`
	MinMs        float64   `json:"min_ms,omitempty"`
	MaxMs        float64   `json:"max_ms,omitempty"`
	SamplesMs    []float64 `json:"samples_ms,omitempty"`
	Output       string    `json:"output,omitempty"`
	PeakRSSBytes int64     `json:"peak_rss_bytes,omitempty"`
	Note         string    `json:"note,omitempty"`
}

// Case is one benchmark task measured across implementations.
type Case struct {
	Name  string       `json:"name"`
	Impls []ImplResult `json:"impls"`
	Note  string       `json:"note,omitempty"`
}

// SuiteResult is one suite's outcome.
type SuiteResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | partial | skipped | failed
	Note   string `json:"note,omitempty"`
	Cases  []Case `json:"cases"`
}

type report struct {
	Schema      int            `json:"schema"`
	GeneratedAt string         `json:"generated_at"`
	Mode        string         `json:"mode"` // reduced | full
	Reps        int            `json:"reps"`
	Versions    map[string]any `json:"versions"`
	Hardware    map[string]any `json:"hardware"`
	Suites      []SuiteResult  `json:"suites"`
}

// ------------------------------------------------------------------ process runner

type runOutcome struct {
	Stdout  string
	Stderr  string
	Ms      float64
	RSS     int64 // bytes when available, 0 when not
	RSSOK   bool
	Timeout bool
	Err     error
}

// runTimed executes argv once with a timeout, capturing stdout/stderr,
// wall time, and best-effort peak RSS (ru_maxrss via ProcessState).
// RSS units: bytes on darwin (and other BSDs), KiB on Linux — converted
// to bytes here so reports are unit-uniform; RawMaxrss kept in Note via
// rssNote when the convention matters.
func runTimed(timeout time.Duration, env []string, name string, args ...string) runOutcome {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	ms := float64(time.Since(start).Microseconds()) / 1000.0
	o := runOutcome{Stdout: stdout.String(), Stderr: stderr.String(), Ms: ms, Err: err}
	if ctx.Err() == context.DeadlineExceeded {
		o.Timeout = true
		return o
	}
	o.RSS, o.RSSOK = peakRSSBytes(cmd.ProcessState)
	return o
}

// peakRSSBytes converts ProcessState.SysUsage() rusage Maxrss to bytes.
// darwin/BSD report bytes; Linux reports KiB. Unknown shapes -> (0,false).
func peakRSSBytes(ps *os.ProcessState) (int64, bool) {
	if ps == nil {
		return 0, false
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return 0, false
	}
	switch runtime.GOOS {
	case "linux":
		return ru.Maxrss * 1024, true
	default: // darwin and BSDs: bytes
		return ru.Maxrss, true
	}
}

func rssUnitNote() string {
	if runtime.GOOS == "linux" {
		return "peak RSS via ru_maxrss (KiB on Linux, converted to bytes)"
	}
	return "peak RSS via ru_maxrss (bytes on this OS)"
}

// runMedian runs argv reps times (+1 warm-up unless warmup=false),
// verifying stdout stability across reps. First failure wins and is
// reported as the impl status (failed/timeout) with the tail attached.
func (c *config) runMedian(label string, timeout time.Duration, env []string, warmup bool, name string, args ...string) ImplResult {
	if warmup {
		w := runTimed(timeout, env, name, args...)
		if w.Timeout {
			return ImplResult{Label: label, Status: "timeout", Note: ">timeout on warm-up"}
		}
		if w.Err != nil {
			return ImplResult{Label: label, Status: "failed", Note: "warm-up: " + firstLineOf(w.Stderr+w.Stdout)}
		}
	}
	var samples []float64
	var lastOut string
	var lastRSS int64
	var lastRSSOK bool
	for i := 0; i < c.reps; i++ {
		o := runTimed(timeout, env, name, args...)
		if o.Timeout {
			return ImplResult{Label: label, Status: "timeout", Note: fmt.Sprintf("timeout after %s on rep %d", timeout, i+1)}
		}
		if o.Err != nil {
			return ImplResult{Label: label, Status: "failed", Note: firstLineOf(o.Stderr + o.Stdout)}
		}
		trimmed := strings.TrimSpace(o.Stdout)
		if i == 0 {
			lastOut = trimmed
		} else if trimmed != lastOut {
			return ImplResult{Label: label, Status: "failed", Note: fmt.Sprintf("inconsistent output across reps: %q vs %q", lastOut, trimmed)}
		}
		samples = append(samples, o.Ms)
		lastRSS, lastRSSOK = o.RSS, o.RSSOK
	}
	s := summarizeMs(samples)
	r := ImplResult{
		Label: label, Status: "ok", MedianMs: s.MedianMs, MinMs: s.MinMs,
		MaxMs: s.MaxMs, SamplesMs: samples, Output: lastOut,
	}
	if lastRSSOK {
		r.PeakRSSBytes = lastRSS
	}
	return r
}

// noteDisagreements appends a case note when ok impls printed different
// outputs — the numbers stand, but the disagreement is on the record.
func noteDisagreements(cs *Case) {
	outs := map[string]string{}
	var labels []string
	for _, im := range cs.Impls {
		if im.Status != "ok" {
			continue
		}
		if _, seen := outs[im.Output]; !seen {
			outs[im.Output] = im.Label
			labels = append(labels, fmt.Sprintf("%s=%q", im.Label, im.Output))
		}
	}
	if len(outs) > 1 {
		parts := append([]string{"OUTPUTS DIFFER:"}, labels...)
		cs.Note = strings.TrimSpace(cs.Note + " " + strings.Join(parts, " "))
	}
}

// ------------------------------------------------------------------ environment pins

func versionOf(name string, args ...string) (string, bool) {
	out := runTimed(15*time.Second, nil, name, args...)
	if out.Err != nil {
		return "", false
	}
	return firstLineOf(out.Stdout), true
}

func collectVersions(c *config) {
	v := map[string]any{}
	if line, ok := versionOf(c.vantaBin, "version"); ok {
		v["vanta_raw"] = line
		v["vanta"] = parseVersionLine("vanta", line)
	}
	if out := runTimed(15*time.Second, nil, c.vantaBin, "version", "--verbose"); out.Err == nil {
		v["vanta_verbose"] = strings.TrimSpace(out.Stdout)
	}
	if line, ok := versionOf("go", "version"); ok {
		v["go_raw"] = line
		v["go"] = parseVersionLine("go", line)
	} else {
		v["go"] = "absent"
	}
	if line, ok := versionOf("rustc", "--version"); ok {
		v["rustc_raw"] = line
		v["rustc"] = parseVersionLine("rustc", line)
	} else {
		v["rustc"] = "absent"
	}
	if line, ok := versionOf("python3", "--version"); ok {
		v["python3_raw"] = line
		v["python3"] = parseVersionLine("python3", line)
	} else {
		v["python3"] = "absent"
	}
	// numpy is a ScienceBench dependency; probe honestly.
	if py, ok := lookPath("python3"); ok {
		out := runTimed(20*time.Second, nil, py, "-c", "import numpy; print(numpy.__version__)")
		if out.Err == nil && strings.TrimSpace(out.Stdout) != "" {
			v["numpy"] = parseVersionLine("numpy", strings.TrimSpace(out.Stdout))
		} else {
			v["numpy"] = "absent (" + firstLineOf(out.Stderr) + ")"
		}
	}
	if line, ok := versionOf("clang", "--version"); ok {
		v["clang"] = line
	} else if line, ok := versionOf("cc", "--version"); ok {
		v["cc"] = line
	} else {
		v["clang"] = "absent"
	}
	v["go_runtime"] = runtime.Version()
	c.versions = v
}

func collectHardware() map[string]any {
	m := map[string]any{"goos": runtime.GOOS, "goarch": runtime.GOARCH}
	if out := runTimed(5*time.Second, nil, "uname", "-a"); out.Err == nil {
		m["uname"] = strings.TrimSpace(firstLineOf(out.Stdout))
	}
	m["ncpu_logical"] = runtime.NumCPU()
	cpu := ""
	if runtime.GOOS == "darwin" {
		if out := runTimed(5*time.Second, nil, "sysctl", "-n", "machdep.cpu.brand_string"); out.Err == nil {
			cpu = strings.TrimSpace(firstLineOf(out.Stdout))
		}
		if out := runTimed(5*time.Second, nil, "sysctl", "-n", "hw.memsize"); out.Err == nil {
			if n, err := parseIntOf(firstLineOf(out.Stdout)); err == nil {
				m["mem_bytes"] = n
			}
		}
		if out := runTimed(5*time.Second, nil, "sysctl", "-n", "hw.ncpu"); out.Err == nil {
			if n, err := parseIntOf(firstLineOf(out.Stdout)); err == nil {
				m["ncpu_sysctl"] = n
			}
		}
	} else if runtime.GOOS == "linux" {
		if out := runTimed(5*time.Second, nil, "lscpu"); out.Err == nil {
			for _, ln := range strings.Split(out.Stdout, "\n") {
				t := strings.TrimSpace(ln)
				if strings.HasPrefix(t, "Model name") {
					cpu = t
					break
				}
			}
		}
	}
	m["cpu"] = cpu
	return m
}

func parseIntOf(s string) (int64, error) {
	var n int64
	_, err := fmt.Sscan(strings.TrimSpace(s), &n)
	return n, err
}

// ------------------------------------------------------------------ main

func (c *config) want(suite string) bool {
	for _, s := range c.suites {
		if s == suite {
			return true
		}
	}
	return false
}

func main() {
	root := flag.String("root", ".", "repo root")
	vantaFlag := flag.String("vanta", "", "vanta binary (default: $VANTA_BIN, ./vanta, PATH)")
	repsFlag := flag.Int("reps", 0, "timed repetitions per cell (default 5, reduced 3)")
	reduced := flag.Bool("reduced", false, "smaller workloads, labelled mode=reduced")
	suitesFlag := flag.String("suites", "", "comma list: "+strings.Join(allSuites, ","))
	outFlag := flag.String("out", "", "write JSON report to file (default stdout)")
	flag.Parse()

	c := &config{root: *root, reduced: *reduced}
	c.reps = *repsFlag
	if c.reps <= 0 {
		if *reduced {
			c.reps = 3
		} else {
			c.reps = 5
		}
	}
	if *suitesFlag != "" {
		for _, s := range strings.Split(*suitesFlag, ",") {
			s2 := strings.TrimSpace(s)
			if s2 != "" {
				c.suites = append(c.suites, s2)
			}
		}
	} else {
		c.suites = allSuites
	}

	c.vantaBin = *vantaFlag
	if c.vantaBin == "" {
		c.vantaBin = os.Getenv("VANTA_BIN")
	}
	if c.vantaBin == "" {
		if _, err := os.Stat(filepath.Join(c.root, "vanta")); err == nil {
			c.vantaBin = filepath.Join(c.root, "vanta")
		} else if p, ok := lookPath("vanta"); ok {
			c.vantaBin = p
		} else {
			fmt.Fprintln(os.Stderr, "evidence: no vanta binary (use -vanta, $VANTA_BIN, ./vanta, or PATH)")
			os.Exit(1)
		}
	}
	// Resolve to absolute so generated programs in temp dirs find it.
	if abs, err := filepath.Abs(c.vantaBin); err == nil {
		c.vantaBin = abs
	}

	work, err := os.MkdirTemp("", "evidence-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "evidence:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(work)
	c.work = work
	if abs, err := filepath.Abs(c.root); err == nil {
		c.root = abs
	}

	collectVersions(c)
	c.hardware = collectHardware()

	rep := report{
		Schema:      schemaVersion,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Reps:        c.reps,
		Versions:    c.versions,
		Hardware:    c.hardware,
	}
	if *reduced {
		rep.Mode = "reduced"
	} else {
		rep.Mode = "full"
	}

	suiteFns := []struct {
		name string
		fn   func(*config) SuiteResult
	}{
		{"compute", suiteCompute},
		{"memory", suiteMemory},
		{"compile", suiteCompile},
		{"science", suiteScience},
		{"plot", suitePlot},
		{"web", suiteWeb},
		{"daily", suiteDaily},
		{"safety", suiteSafety},
		{"agent", suiteAgent},
	}
	for _, sf := range suiteFns {
		if !c.want(sf.name) {
			continue
		}
		fmt.Fprintf(os.Stderr, "evidence: running suite %s (mode=%s reps=%d)\n", sf.name, rep.Mode, c.reps)
		sr := sf.fn(c)
		rep.Suites = append(rep.Suites, sr)
		fmt.Fprintf(os.Stderr, "evidence: suite %s -> %s\n", sf.name, sr.Status)
	}

	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "evidence:", err)
		os.Exit(1)
	}
	if *outFlag != "" {
		if dir := filepath.Dir(*outFlag); dir != "." {
			_ = os.MkdirAll(dir, 0o755)
		}
		if err := os.WriteFile(*outFlag, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "evidence:", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "evidence: wrote %s\n", *outFlag)
	} else {
		fmt.Println(string(data))
	}
	printSummary(os.Stderr, rep)
}

func lookPath(name string) (string, bool) {
	p, err := exec.LookPath(name)
	return p, err == nil
}

// printSummary writes a compact human table to w (stderr by default so
// stdout JSON stays clean).
func printSummary(w io.Writer, rep report) {
	fmt.Fprintf(w, "\n== evidence summary (mode=%s reps=%d, %s) ==\n", rep.Mode, rep.Reps, rep.GeneratedAt)
	for _, s := range rep.Suites {
		fmt.Fprintf(w, "[%s] %s %s\n", s.Name, s.Status, s.Note)
		for _, cs := range s.Cases {
			fmt.Fprintf(w, "  %s\n", cs.Name)
			for _, im := range cs.Impls {
				if im.Status == "ok" {
					fmt.Fprintf(w, "    %-12s median %9.1f ms  (min %.1f, n=%d)  out=%q\n",
						im.Label, im.MedianMs, im.MinMs, len(im.SamplesMs), im.Output)
				} else {
					fmt.Fprintf(w, "    %-12s %s: %s\n", im.Label, im.Status, im.Note)
				}
			}
			if cs.Note != "" {
				fmt.Fprintf(w, "    note: %s\n", cs.Note)
			}
		}
	}
}
