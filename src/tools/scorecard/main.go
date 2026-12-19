// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

// Command scorecard measures Vanta against C, C++, Rust, Python, Ruby
// and R, each on a workload from that language's home turf, at sizes
// where process startup is noise. Every implementation must print the
// same answer; the table reports median wall time, peak RSS and the
// source's line count. It measures; it does not assert.
//
//	go run ./src/tools/scorecard -vanta ./vanta            # full sizes
//	go run ./src/tools/scorecard -vanta ./vanta -small     # quick smoke
package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

//go:embed programs
var programs embed.FS

// lang describes how to build and run one language's main.<ext>.
type lang struct {
	key, name, ext string
	tool           string // must be on PATH
	// build returns the command producing bin from src, or nil when the
	// language runs from source.
	build func(src, bin string) []string
	// run returns the command line (program args appended by the caller).
	run func(src, bin string) []string
}

var langs = []lang{
	{key: "vanta", name: "Vanta --opt", ext: "vt", tool: "",
		build: func(src, bin string) []string { return []string{vantaBin, "build", "--opt", src, "-o", bin} },
		run:   func(_, bin string) []string { return []string{bin} }},
	{key: "vanta-vm", name: "Vanta VM", ext: "vt", tool: "",
		run: func(src, _ string) []string { return []string{vantaBin, "run", src, "--"} }},
	{key: "c", name: "C (clang -O3)", ext: "c", tool: "clang",
		build: func(src, bin string) []string { return []string{"clang", "-O3", "-o", bin, src, "-lm"} },
		run:   func(_, bin string) []string { return []string{bin} }},
	{key: "cpp", name: "C++ (clang++ -O3)", ext: "cpp", tool: "clang++",
		build: func(src, bin string) []string { return []string{"clang++", "-std=c++20", "-O3", "-o", bin, src} },
		run:   func(_, bin string) []string { return []string{bin} }},
	{key: "rust", name: "Rust (-O)", ext: "rs", tool: "rustc",
		build: func(src, bin string) []string { return []string{"rustc", "-C", "opt-level=3", "-o", bin, src} },
		run:   func(_, bin string) []string { return []string{bin} }},
	{key: "python", name: "Python", ext: "py", tool: "python3",
		run: func(src, _ string) []string { return []string{"python3", src} }},
	{key: "ruby", name: "Ruby (YJIT)", ext: "rb", tool: "ruby",
		run: func(src, _ string) []string { return []string{"ruby", "--yjit", src} }},
	{key: "r", name: "R", ext: "R", tool: "Rscript",
		run: func(src, _ string) []string { return []string{"Rscript", "--vanilla", src} }},
}

// workload is one row of the scorecard.
type workload struct {
	key, title, turf string
	args             func(data string) []string
}

type sizes struct {
	sieve, sort, words, points, mandelW, mandelH int
}

var (
	vantaBin string
	sz       sizes
)

func workloads() []workload {
	return []workload{
		{"sieve", fmt.Sprintf("Sieve of Eratosthenes, n=%d", sz.sieve), "C",
			func(string) []string { return []string{fmt.Sprint(sz.sieve)} }},
		{"sort", fmt.Sprintf("Generate + sort %d ints", sz.sort), "C++",
			func(string) []string { return []string{fmt.Sprint(sz.sort)} }},
		{"mandel", fmt.Sprintf("Mandelbrot %dx%d, 200 iters", sz.mandelW, sz.mandelH), "Rust",
			func(string) []string { return []string{fmt.Sprint(sz.mandelW), fmt.Sprint(sz.mandelH)} }},
		{"wordfreq", fmt.Sprintf("Word frequencies, %d words", sz.words), "Python / Ruby",
			func(d string) []string { return []string{filepath.Join(d, "words.txt")} }},
		{"stats", fmt.Sprintf("Mean, sd, OLS slope over a %d-row CSV", sz.points), "R",
			func(d string) []string { return []string{filepath.Join(d, "points.csv")} }},
	}
}

// Cell is one language × workload measurement.
type Cell struct {
	Lang     string    `json:"lang"`
	Status   string    `json:"status"` // ok | mismatch | failed | timeout | absent
	Note     string    `json:"note,omitempty"`
	Output   string    `json:"output,omitempty"`
	MedianMs float64   `json:"median_ms,omitempty"`
	RunsMs   []float64 `json:"runs_ms,omitempty"`
	PeakRSS  int64     `json:"peak_rss_bytes,omitempty"`
	Lines    int       `json:"lines"`
}

// Row is one workload's results.
type Row struct {
	Workload string `json:"workload"`
	Title    string `json:"title"`
	Turf     string `json:"home_turf"`
	Answer   string `json:"answer"`
	Cells    []Cell `json:"cells"`
}

func main() {
	small := flag.Bool("small", false, "small sizes (smoke test, timings meaningless)")
	reps := flag.Int("reps", 3, "timed runs per cell (median reported)")
	outDir := flag.String("out", "", "write scorecard-<stamp>.json and .md here")
	only := flag.String("only", "", "comma-separated workloads to run")
	timeout := flag.Duration("timeout", 120*time.Second, "per-run timeout")
	flag.StringVar(&vantaBin, "vanta", "vanta", "vanta binary")
	flag.Parse()
	if abs, err := filepath.Abs(vantaBin); err == nil && strings.ContainsRune(vantaBin, os.PathSeparator) {
		vantaBin = abs
	}
	sz = sizes{sieve: 50_000_000, sort: 5_000_000, words: 5_000_000, points: 1_000_000, mandelW: 1024, mandelH: 640}
	if *small {
		sz = sizes{sieve: 100_000, sort: 10_000, words: 20_000, points: 2_000, mandelW: 64, mandelH: 40}
	}
	work, err := os.MkdirTemp("", "vanta-scorecard-")
	check(err)
	defer os.RemoveAll(work)
	check(genWords(filepath.Join(work, "words.txt"), sz.words))
	check(genPoints(filepath.Join(work, "points.csv"), sz.points))

	var rows []Row
	for _, w := range workloads() {
		if *only != "" && !strings.Contains(","+*only+",", ","+w.key+",") {
			continue
		}
		row := Row{Workload: w.key, Title: w.title, Turf: w.turf}
		for _, l := range langs {
			c := measure(work, w, l, *reps, *timeout)
			fmt.Fprintf(os.Stderr, "%-9s %-18s %-8s %9.1f ms  %s\n", w.key, l.name, c.Status, c.MedianMs, c.Note)
			row.Cells = append(row.Cells, c)
		}
		settle(&row)
		rows = append(rows, row)
	}
	md := markdown(rows, *small, *reps)
	fmt.Print(md)
	if *outDir != "" {
		stamp := time.Now().UTC().Format("20060102T150405Z")
		check(os.MkdirAll(*outDir, 0o755))
		js, _ := json.MarshalIndent(map[string]any{
			"generated": time.Now().UTC().Format(time.RFC3339), "small": *small, "reps": *reps,
			"goos": runtime.GOOS, "goarch": runtime.GOARCH, "cpus": runtime.NumCPU(),
			"versions": versions(), "rows": rows,
		}, "", "  ")
		check(os.WriteFile(filepath.Join(*outDir, "scorecard-"+stamp+".json"), js, 0o644))
		check(os.WriteFile(filepath.Join(*outDir, "scorecard-"+stamp+".md"), []byte(md), 0o644))
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "scorecard:", err)
		os.Exit(1)
	}
}

// measure builds (if needed) and runs one cell.
func measure(work string, w workload, l lang, reps int, timeout time.Duration) Cell {
	c := Cell{Lang: l.key}
	srcBytes, err := programs.ReadFile("programs/" + w.key + "/main." + l.ext)
	if err != nil {
		c.Status, c.Note = "absent", "no implementation"
		return c
	}
	c.Lines = countLines(string(srcBytes), l.ext)
	if l.tool != "" {
		if _, err := exec.LookPath(l.tool); err != nil {
			c.Status, c.Note = "absent", l.tool+" not installed"
			return c
		}
	}
	dir := filepath.Join(work, w.key, l.key)
	check(os.MkdirAll(dir, 0o755))
	src := filepath.Join(dir, "main."+l.ext)
	check(os.WriteFile(src, srcBytes, 0o644))
	bin := filepath.Join(dir, "prog")
	if l.build != nil {
		cmd := l.build(src, bin)
		if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
			c.Status, c.Note = "failed", "build: "+firstLine(string(out))
			return c
		}
	}
	argv := append(l.run(src, bin), w.args(work)...)
	for i := 0; i <= reps; i++ { // run 0 is a warm-up
		ms, rss, out, err := runOnce(argv, timeout)
		if err != nil {
			c.Status, c.Note = "failed", err.Error()
			if err == errTimeout {
				c.Status = "timeout"
			}
			return c
		}
		c.Output = strings.Join(strings.Fields(out), " ")
		if rss > c.PeakRSS {
			c.PeakRSS = rss
		}
		if i > 0 {
			c.RunsMs = append(c.RunsMs, ms)
		}
	}
	sorted := append([]float64(nil), c.RunsMs...)
	sort.Float64s(sorted)
	c.MedianMs = sorted[len(sorted)/2]
	c.Status = "ok"
	return c
}

var errTimeout = fmt.Errorf("timed out")

func runOnce(argv []string, timeout time.Duration) (float64, int64, string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	var out strings.Builder
	var errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return 0, 0, "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		ms := float64(time.Since(start).Microseconds()) / 1000
		if err != nil {
			return 0, 0, "", fmt.Errorf("%v: %s", err, firstLine(errb.String()))
		}
		return ms, peakRSS(cmd.ProcessState), out.String(), nil
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return 0, 0, "", errTimeout
	}
}

func peakRSS(ps *os.ProcessState) int64 {
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss) // bytes
	}
	return int64(ru.Maxrss) * 1024 // KiB elsewhere
}

// settle picks the agreed answer (the C output, else the most common one)
// and marks cells that disagree.
func settle(row *Row) {
	votes := map[string]int{}
	for _, c := range row.Cells {
		if c.Status == "ok" {
			votes[c.Output]++
		}
	}
	for _, c := range row.Cells {
		if c.Lang == "c" && c.Status == "ok" {
			row.Answer = c.Output
		}
	}
	if row.Answer == "" {
		best := 0
		for o, n := range votes {
			if n > best || (n == best && o < row.Answer) {
				row.Answer, best = o, n
			}
		}
	}
	for i := range row.Cells {
		c := &row.Cells[i]
		if c.Status == "ok" && c.Output != row.Answer {
			c.Status, c.Note = "mismatch", "printed "+c.Output
		}
	}
}

// countLines counts non-blank lines that are not only a comment.
func countLines(src, ext string) int {
	prefix := "//"
	switch ext {
	case "py", "rb", "R":
		prefix = "#"
	}
	n := 0
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, prefix) || (ext == "c" && strings.HasPrefix(t, "/*")) {
			continue
		}
		n++
	}
	return n
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// ---- input data (deterministic) ----

type lcg struct{ s uint64 }

func (g *lcg) next() uint64 {
	g.s = g.s*6364136223846793005 + 1442695040888963407
	return g.s >> 33
}
func (g *lcg) float() float64 { return float64(g.next()) / float64(uint64(1)<<31) }

// genWords writes n words, 12 per line, drawn from a 20000-word
// vocabulary with a skewed (Zipf-like) distribution.
func genWords(path string, n int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	g := &lcg{s: 7}
	vocab := make([]string, 20000)
	for i := range vocab {
		k := 3 + int(g.next()%7)
		b := make([]byte, k)
		for j := range b {
			b[j] = byte('a' + g.next()%26)
		}
		vocab[i] = string(b)
	}
	for i := 0; i < n; i++ {
		u := g.float()
		idx := int(math.Floor(float64(len(vocab)) * u * u * u))
		w.WriteString(vocab[idx])
		if i%12 == 11 {
			w.WriteByte('\n')
		} else {
			w.WriteByte(' ')
		}
	}
	w.WriteByte('\n')
	return w.Flush()
}

// genPoints writes an x,y CSV with y = 3x + 7 + noise.
func genPoints(path string, n int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	g := &lcg{s: 11}
	io.WriteString(w, "x,y\n")
	for i := 0; i < n; i++ {
		x := g.float() * 100
		y := 3*x + 7 + (g.float()-0.5)*20
		fmt.Fprintf(w, "%.3f,%.3f\n", x, y)
	}
	return w.Flush()
}

// ---- report ----

func versions() map[string]string {
	v := map[string]string{}
	for k, argv := range map[string][]string{
		"vanta": {vantaBin, "version"}, "clang": {"clang", "--version"}, "rustc": {"rustc", "--version"},
		"python3": {"python3", "--version"}, "ruby": {"ruby", "--version"}, "R": {"Rscript", "--version"},
	} {
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err == nil {
			v[k] = firstLine(string(out))
		}
	}
	return v
}

func markdown(rows []Row, small bool, reps int) string {
	var b strings.Builder
	if small {
		b.WriteString("> SMALL sizes: a smoke test of the harness; timings are startup noise.\n\n")
	}
	fmt.Fprintf(&b, "Median of %d runs after a warm-up. Each cell: wall time, peak RSS. Bold = fastest.\n\n", reps)
	b.WriteString("| workload (home turf) |")
	for _, l := range langs {
		b.WriteString(" " + l.name + " |")
	}
	b.WriteString("\n|---|")
	for range langs {
		b.WriteString("---:|")
	}
	b.WriteString("\n")
	for _, r := range rows {
		best := math.Inf(1)
		for _, c := range r.Cells {
			if c.Status == "ok" && c.MedianMs < best {
				best = c.MedianMs
			}
		}
		fmt.Fprintf(&b, "| %s (%s) |", r.Title, r.Turf)
		for _, c := range r.Cells {
			if c.Status != "ok" {
				fmt.Fprintf(&b, " %s |", c.Status)
				continue
			}
			cell := fmtMs(c.MedianMs) + " · " + fmtMB(c.PeakRSS)
			if c.MedianMs == best {
				cell = "**" + fmtMs(c.MedianMs) + "** · " + fmtMB(c.PeakRSS)
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteString("\n")
	}
	b.WriteString("\nSource lines (non-blank, non-comment):\n\n| workload |")
	for _, l := range langs {
		if l.key == "vanta-vm" {
			continue
		}
		b.WriteString(" " + strings.Fields(l.name)[0] + " |")
	}
	b.WriteString("\n|---|")
	for _, l := range langs {
		if l.key != "vanta-vm" {
			b.WriteString("---:|")
		}
	}
	b.WriteString("\n")
	for _, r := range rows {
		b.WriteString("| " + r.Workload + " |")
		for _, c := range r.Cells {
			if c.Lang != "vanta-vm" {
				fmt.Fprintf(&b, " %d |", c.Lines)
			}
		}
		b.WriteString("\n")
	}
	var notes []string
	for _, r := range rows {
		for _, c := range r.Cells {
			if c.Status != "ok" && c.Note != "" {
				notes = append(notes, fmt.Sprintf("- %s / %s: %s %s", r.Workload, c.Lang, c.Status, c.Note))
			}
		}
	}
	if len(notes) > 0 {
		b.WriteString("\nNotes:\n\n" + strings.Join(notes, "\n") + "\n")
	}
	return b.String()
}

func fmtMs(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.2f s", ms/1000)
	}
	return fmt.Sprintf("%.0f ms", ms)
}

func fmtMB(b int64) string {
	return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
}
