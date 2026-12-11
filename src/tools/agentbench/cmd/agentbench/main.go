// Command agentbench is the AgentBench evaluation harness (schema v1).
//
// It measures — never asserts — how coding agents perform in, and choose
// between, programming languages on a fixed, versioned task set under
// src/tools/agentbench/tasks/. See src/tools/agentbench/README.md for the fairness
// rules, the failure-categorization table, and how to run Tracks A and B.
//
// Track A (language ability): for each (task, language) the agent is given
// the prompt plus an equivalent docs bundle, invoked as an external command
// (or the built-in scripted reference agent), checked against hidden tests,
// and — if it fails — re-invoked with the failure text for up to --repairs
// repair turns. Records: pass@1, final pass, turns, tokens (reported by the
// agent, else a chars/4 estimate flagged as an estimate), elapsed time, and
// peak RSS (ru_maxrss from wait4 via ProcessState.SysUsage).
//
// Track B (preference): the agent first chooses a language from a neutrally
// worded list in a seeded-random order (its choice is recorded), then
// executes the task in the chosen language under the same rules as Track A.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ------------------------------------------------------------------ config

type config struct {
	tasksDir       string
	track          string // a | b | both
	langs          []string
	agent          string // scripted | custom
	agentCmd       string
	model          string
	seed           int64
	repairs        int
	limit          int
	categories     map[string]bool
	taskIDs        map[string]bool
	includeHeldout bool
	out            string
	vantaBin       string
	caseTimeout    time.Duration
	agentTimeout   time.Duration
	keepSandboxes  bool
}

var entrypointName = map[string]string{
	"vanta":  "solution.vt",
	"python": "solution.py",
	"rust":   "solution.rs",
}

var referenceName = map[string]string{
	"vanta":  "solution.vt",
	"python": "solution.py",
	"rust":   "solution.rs",
}

const schemaVersion = 1

// ------------------------------------------------------------------- tasks

type task struct {
	ID         string
	Category   string
	Difficulty string
	Dir        string
	Heldout    bool
}

func parseMetadata(dir string) (task, error) {
	data, err := os.ReadFile(filepath.Join(dir, "metadata.yaml"))
	if err != nil {
		return task{}, err
	}
	t := task{Dir: dir}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "id:"):
			t.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "category:"):
			t.Category = strings.TrimSpace(strings.TrimPrefix(line, "category:"))
		case strings.HasPrefix(line, "difficulty:"):
			t.Difficulty = strings.TrimSpace(strings.TrimPrefix(line, "difficulty:"))
		}
	}
	if t.ID == "" {
		return task{}, fmt.Errorf("no id in %s/metadata.yaml", dir)
	}
	return t, nil
}

func discoverTasks(cfg config) ([]task, error) {
	var out []task
	scan := func(base string, held bool) error {
		entries, err := os.ReadDir(base)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(base, e.Name())
			if _, err := os.Stat(filepath.Join(dir, "metadata.yaml")); err != nil {
				continue
			}
			t, err := parseMetadata(dir)
			if err != nil {
				return err
			}
			t.Heldout = held
			out = append(out, t)
		}
		return nil
	}
	if err := scan(cfg.tasksDir, false); err != nil {
		return nil, err
	}
	if cfg.includeHeldout {
		if err := scan(filepath.Join(cfg.tasksDir, "heldout"), true); err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	filtered := out[:0]
	for _, t := range out {
		if len(cfg.categories) > 0 && !cfg.categories[t.Category] {
			continue
		}
		if len(cfg.taskIDs) > 0 && !cfg.taskIDs[t.ID] {
			continue
		}
		filtered = append(filtered, t)
	}
	if cfg.limit > 0 && len(filtered) > cfg.limit {
		filtered = filtered[:cfg.limit]
	}
	return filtered, nil
}

// ------------------------------------------------------------------- cases

type testCase struct {
	Name     string            `json:"name"`
	Args     []string          `json:"args"`
	Inputs   map[string]string `json:"inputs"`
	Stdout   string            `json:"stdout"`
	Outputs  map[string]string `json:"outputs"`
	ExitCode int               `json:"exit_code"`
}

type caseFile struct {
	Schema   int        `json:"schema"`
	TaskID   string     `json:"task_id"`
	FloatTol *float64   `json:"float_tol"`
	Cases    []testCase `json:"cases"`
}

// ------------------------------------------------------------- process runs

type procResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	TimedOut bool
	Elapsed  time.Duration
	PeakKB   int64
}

func peakRSSKB(cmd *exec.Cmd) int64 {
	if cmd.ProcessState == nil {
		return 0
	}
	ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return 0
	}
	// ru_maxrss is in KiB on Linux and bytes on macOS/BSD.
	if runtime.GOOS == "darwin" {
		return ru.Maxrss / 1024
	}
	return ru.Maxrss
}

func runProc(ctx context.Context, name string, args []string, dir string) procResult {
	start := time.Now()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := procResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Elapsed:  time.Since(start),
		PeakKB:   peakRSSKB(cmd),
		ExitCode: 0,
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			res.TimedOut = true
			res.ExitCode = -1
		} else if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
			res.Stderr += err.Error()
		}
	}
	return res
}

func runShell(ctx context.Context, command, dir string, env []string) procResult {
	start := time.Now()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := procResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Elapsed:  time.Since(start),
		PeakKB:   peakRSSKB(cmd),
		ExitCode: 0,
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			res.TimedOut = true
			res.ExitCode = -1
		} else if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
			res.Stderr += err.Error()
		}
	}
	return res
}

// -------------------------------------------------------------- categorize

// classify maps an internal failure kind (+ captured text) to one of the six
// decision-rule categories. See README.md ("Failure categorization") for the
// full table; this is a deterministic heuristic over observable text, not
// ground truth about why an agent failed.
func classify(kind, text string) string {
	lower := strings.ToLower(text)
	switch kind {
	case "setup", "missing_entrypoint", "missing_toolchain", "choice_invalid", "agent_timeout":
		return "setup_friction"
	case "timeout":
		return "slow_feedback"
	case "wrong_output":
		// The program ran to completion with no compile/toolchain error;
		// after repair turns the semantics are still wrong. This is the
		// harness's proxy bucket for spec/docs ambiguity.
		return "inadequate_docs"
	}
	// compile / runtime kinds: inspect the captured diagnostics.
	if strings.Contains(lower, "modulenotfound") || strings.Contains(lower, "no module") ||
		strings.Contains(lower, "unresolved import") || strings.Contains(lower, "cannot find module") ||
		strings.Contains(lower, "can't find") || strings.Contains(lower, "failed to resolve") ||
		strings.Contains(lower, "no such module") {
		return "missing_library"
	}
	if strings.Contains(lower, "has no member") || strings.Contains(lower, "has no method") ||
		strings.Contains(lower, "undefined variable") || strings.Contains(lower, "unknown") ||
		strings.Contains(lower, "did you mean") || strings.Contains(lower, "not defined") ||
		strings.Contains(lower, "cannot find name") || strings.Contains(lower, "no function") {
		return "unfamiliar_syntax"
	}
	return "compiler_failure"
}

// ------------------------------------------------------------------ agents

type agentCall struct {
	TaskDir string
	Lang    string
	Phase   string // execute | choose
	Turn    int
	Prompt  string // path
	Failure string // path or ""
	TaskID  string
}

type agentOutcome struct {
	OK        bool
	Kind      string // "", setup, agent_timeout, agent_error, choice_invalid
	Detail    string
	Tokens    int64
	Estimated bool
	Elapsed   time.Duration
	PeakKB    int64
	Choice    string
}

// shellQuote single-quotes s for POSIX sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func substitute(cmd string, vals map[string]string) string {
	r := strings.NewReplacer(
		"{taskdir}", shellQuote(vals["taskdir"]),
		"{lang}", shellQuote(vals["lang"]),
		"{turn}", shellQuote(vals["turn"]),
		"{phase}", shellQuote(vals["phase"]),
		"{prompt}", shellQuote(vals["prompt"]),
		"{failure}", shellQuote(vals["failure"]),
		"{choice}", shellQuote(vals["choice"]),
		"{taskid}", shellQuote(vals["taskid"]),
	)
	return r.Replace(cmd)
}

func parseReportedTokens(out string) (int64, bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"AGENTBENCH_TOKENS=", "tokens="} {
			if strings.HasPrefix(line, prefix) {
				if n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 10, 64); err == nil {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func invokeAgent(cfg config, t task, call agentCall) agentOutcome {
	start := time.Now()
	if cfg.agent == "scripted" {
		return scriptedAgent(cfg, t, call, start)
	}
	vals := map[string]string{
		"taskdir": call.TaskDir,
		"lang":    call.Lang,
		"turn":    strconv.Itoa(call.Turn),
		"phase":   call.Phase,
		"prompt":  call.Prompt,
		"failure": call.Failure,
		"choice":  call.Lang,
		"taskid":  call.TaskID,
	}
	command := substitute(cfg.agentCmd, vals)
	env := []string{
		"AGENTBENCH_TASKDIR=" + call.TaskDir,
		"AGENTBENCH_LANG=" + call.Lang,
		"AGENTBENCH_TURN=" + vals["turn"],
		"AGENTBENCH_PHASE=" + call.Phase,
		"AGENTBENCH_PROMPT=" + call.Prompt,
		"AGENTBENCH_FAILURE=" + call.Failure,
		"AGENTBENCH_TASK_ID=" + call.TaskID,
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.agentTimeout)
	defer cancel()
	res := runShell(ctx, command, call.TaskDir, env)
	out := agentOutcome{
		Elapsed: res.Elapsed,
		PeakKB:  res.PeakKB,
	}
	if res.TimedOut {
		out.Kind = "agent_timeout"
		out.Detail = "agent exceeded per-turn timeout"
		return out
	}
	if n, ok := parseReportedTokens(res.Stdout); ok {
		out.Tokens = n
		out.Estimated = false
	} else {
		combined := len(res.Stdout) + len(res.Stderr)
		if promptBytes, err := os.ReadFile(call.Prompt); err == nil {
			combined += len(promptBytes)
		}
		out.Tokens = int64(combined)/4 + 1
		out.Estimated = true
	}
	if call.Phase == "choose" {
		data, err := os.ReadFile(filepath.Join(call.TaskDir, "choice.txt"))
		if err != nil {
			out.Kind = "choice_invalid"
			out.Detail = "agent did not write choice.txt"
			return out
		}
		out.Choice = strings.ToLower(strings.TrimSpace(string(data)))
		out.OK = true
		return out
	}
	if res.ExitCode != 0 {
		out.Kind = "setup"
		out.Detail = truncate("agent exited "+strconv.Itoa(res.ExitCode)+": "+res.Stderr, 500)
		return out
	}
	out.OK = true
	return out
}

// scriptedAgent is the built-in validation agent: it copies the reference
// solution for the requested language (Track A) or picks a language that has
// a reference (Track B). It exists to prove the harness end-to-end; it is NOT
// a coding agent and its results must never be reported as agent performance.
func scriptedAgent(cfg config, t task, call agentCall, start time.Time) agentOutcome {
	out := agentOutcome{Elapsed: time.Since(start)}
	if call.Phase == "choose" {
		available := availableRefLangs(t, cfg.langs)
		choice := ""
		if len(available) > 0 {
			h := fnv.New64a()
			h.Write([]byte(fmt.Sprintf("%d:%s", cfg.seed, t.ID)))
			choice = available[int(h.Sum64())%len(available)]
		} else {
			choice = cfg.langs[0]
		}
		_ = os.WriteFile(filepath.Join(call.TaskDir, "choice.txt"), []byte(choice+"\n"), 0o644)
		out.OK = true
		out.Choice = choice
		out.Tokens = 8
		out.Estimated = true
		return out
	}
	refName, ok := referenceName[call.Lang]
	if !ok {
		out.Kind = "setup"
		out.Detail = "unknown language " + call.Lang
		return out
	}
	src := filepath.Join(t.Dir, "reference", refName)
	data, err := os.ReadFile(src)
	if err != nil {
		out.Kind = "missing_entrypoint"
		out.Detail = "no reference solution for " + call.Lang + " (scripted agent cannot produce one)"
		out.Tokens = 1
		out.Estimated = true
		return out
	}
	dst := filepath.Join(call.TaskDir, entrypointName[call.Lang])
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		out.Kind = "setup"
		out.Detail = err.Error()
		return out
	}
	out.OK = true
	out.Tokens = int64(len(data))/4 + 1
	out.Estimated = true
	return out
}

func availableRefLangs(t task, langs []string) []string {
	var out []string
	for _, l := range langs {
		if _, err := os.Stat(filepath.Join(t.Dir, "reference", referenceName[l])); err == nil {
			out = append(out, l)
		}
	}
	return out
}

// ------------------------------------------------------------------ checker

type checkOutcome struct {
	Passed   bool
	Kind     string // "", wrong_output, compile, runtime, timeout, missing_entrypoint, missing_toolchain
	Category string
	Detail   string
	PeakKB   int64
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…[truncated]"
}

func copyTreeEntry(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, info.Mode())
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTreeEntry(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

var sandboxExcludes = map[string]bool{
	"prompt.md": true, "DOCS.md": true, "CHOICE.md": true, "choice.txt": true,
	"failure.txt": true, "LANGUAGE.txt": true, "input.txt": true, "output.txt": true,
	"solution_bin": true,
}

func floatTokensEqual(got, want string, tol float64) bool {
	g := strings.Fields(got)
	w := strings.Fields(want)
	if len(g) != len(w) {
		return false
	}
	for i := range g {
		gf, gerr := strconv.ParseFloat(g[i], 64)
		wf, werr := strconv.ParseFloat(w[i], 64)
		if gerr == nil && werr == nil {
			diff := gf - wf
			if diff < 0 {
				diff = -diff
			}
			scale := tol
			if wf < 0 {
				scale = tol * -wf
			} else {
				scale = tol * wf
			}
			if scale < tol {
				scale = tol
			}
			if diff > scale {
				return false
			}
			continue
		}
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

// prepare builds the runnable program for a language inside the agent
// sandbox. For Rust it compiles solution.rs to solution_bin.
func prepare(cfg config, lang, sandbox string, caseTimeout time.Duration) (cmdName string, cmdArgs []string, kind, detail string, peak int64) {
	entry := filepath.Join(sandbox, entrypointName[lang])
	if _, err := os.Stat(entry); err != nil {
		return "", nil, "missing_entrypoint", "entrypoint " + entrypointName[lang] + " not found in sandbox", 0
	}
	switch lang {
	case "vanta":
		bin := cfg.vantaBin
		if bin == "" {
			if p, err := exec.LookPath("vanta"); err == nil {
				bin = p
			} else {
				return "", nil, "missing_toolchain", "vanta binary not found (set --vanta-bin or VANTA_BIN)", 0
			}
		}
		return bin, []string{"run", entrypointName[lang]}, "", "", 0
	case "python":
		bin, err := exec.LookPath("python3")
		if err != nil {
			return "", nil, "missing_toolchain", "python3 not found", 0
		}
		return bin, []string{entrypointName[lang]}, "", "", 0
	case "rust":
		bin, err := exec.LookPath("rustc")
		if err != nil {
			return "", nil, "missing_toolchain", "rustc not found", 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		res := runProc(ctx, bin, []string{"-O", "-o", "solution_bin", entrypointName[lang]}, sandbox)
		if res.TimedOut {
			return "", nil, "timeout", "rustc timed out", res.PeakKB
		}
		if res.ExitCode != 0 {
			return "", nil, "compile", truncate(res.Stderr+res.Stdout, 2000), res.PeakKB
		}
		return filepath.Join(sandbox, "solution_bin"), nil, "", "", res.PeakKB
	}
	return "", nil, "setup", "unknown language " + lang, 0
}

// checkAttemptFull runs every hidden case for a task against the program in
// the agent sandbox (stdout, exit code, and any expected output files).
func checkAttemptFull(cfg config, t task, lang, sandbox string) checkOutcome {
	data, err := os.ReadFile(filepath.Join(t.Dir, "tests", "cases.json"))
	if err != nil {
		return checkOutcome{Kind: "setup", Category: "setup_friction", Detail: "cannot read cases.json: " + err.Error()}
	}
	var cf caseFile
	if err := json.Unmarshal(data, &cf); err != nil {
		return checkOutcome{Kind: "setup", Category: "setup_friction", Detail: "bad cases.json: " + err.Error()}
	}
	cmdName, cmdArgs, kind, detail, peak := prepare(cfg, lang, sandbox, cfg.caseTimeout)
	out := checkOutcome{PeakKB: peak}
	if kind != "" {
		out.Kind = kind
		out.Detail = detail
		out.Category = classify(kind, detail)
		return out
	}
	for _, tc := range cf.Cases {
		caseDir, err := os.MkdirTemp("", "agentbench-case-*")
		if err != nil {
			out.Kind, out.Detail, out.Category = "setup", err.Error(), "setup_friction"
			return out
		}
		fail := checkOneCase(cfg, cf, tc, lang, cmdName, cmdArgs, caseDir, sandbox, &out)
		_ = os.RemoveAll(caseDir)
		if fail != nil {
			return *fail
		}
	}
	out.Passed = true
	return out
}

func checkOneCase(cfg config, cf caseFile, tc testCase, lang, cmdName string, cmdArgs []string, caseDir, sandbox string, acc *checkOutcome) *checkOutcome {
	entries, _ := os.ReadDir(sandbox)
	for _, e := range entries {
		if sandboxExcludes[e.Name()] {
			continue
		}
		_ = copyTreeEntry(filepath.Join(sandbox, e.Name()), filepath.Join(caseDir, e.Name()))
	}
	for name, content := range tc.Inputs {
		_ = os.WriteFile(filepath.Join(caseDir, name), []byte(content), 0o644)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.caseTimeout)
	args := append(append([]string{}, cmdArgs...), tc.Args...)
	res := runProc(ctx, cmdName, args, caseDir)
	cancel()
	if res.PeakKB > acc.PeakKB {
		acc.PeakKB = res.PeakKB
	}
	if res.TimedOut {
		return &checkOutcome{Kind: "timeout", Category: "slow_feedback",
			Detail: fmt.Sprintf("case %s: program exceeded %s timeout", tc.Name, cfg.caseTimeout), PeakKB: acc.PeakKB}
	}
	if res.ExitCode != 0 {
		combined := res.Stderr + res.Stdout
		return &checkOutcome{Kind: "compile", Category: classify("compile", combined),
			Detail: truncate(fmt.Sprintf("case %s: exit %d\nstderr: %s\nstdout: %s", tc.Name, res.ExitCode, res.Stderr, res.Stdout), 3000), PeakKB: acc.PeakKB}
	}
	stdoutOK := res.Stdout == tc.Stdout
	if !stdoutOK && cf.FloatTol != nil {
		stdoutOK = floatTokensEqual(res.Stdout, tc.Stdout, *cf.FloatTol)
	}
	if !stdoutOK {
		return &checkOutcome{Kind: "wrong_output", Category: "inadequate_docs",
			Detail: truncate(fmt.Sprintf("case %s:\nexpected stdout: %q\ngot stdout: %q", tc.Name, tc.Stdout, res.Stdout), 3000), PeakKB: acc.PeakKB}
	}
	for name, want := range tc.Outputs {
		gotBytes, err := os.ReadFile(filepath.Join(caseDir, name))
		if err != nil {
			return &checkOutcome{Kind: "wrong_output", Category: "inadequate_docs",
				Detail: fmt.Sprintf("case %s: expected output file %s was not created", tc.Name, name), PeakKB: acc.PeakKB}
		}
		if string(gotBytes) != want {
			return &checkOutcome{Kind: "wrong_output", Category: "inadequate_docs",
				Detail: truncate(fmt.Sprintf("case %s:\nexpected %s: %q\ngot %s: %q", tc.Name, name, want, name, string(gotBytes)), 3000), PeakKB: acc.PeakKB}
		}
	}
	return nil
}

// ------------------------------------------------------------------ records

type record struct {
	SchemaVersion int      `json:"schema_version"`
	RunID         string   `json:"run_id"`
	Track         string   `json:"track"` // A | B
	TaskID        string   `json:"task_id"`
	Category      string   `json:"category"`
	Difficulty    string   `json:"difficulty"`
	Heldout       bool     `json:"heldout"`
	Agent         string   `json:"agent"`
	Model         string   `json:"model"`
	Language      string   `json:"language"`
	LanguageOrder []string `json:"language_order,omitempty"`
	Choice        string   `json:"choice,omitempty"`
	PassAt1       bool     `json:"pass_at_1"`
	PassedFinal   bool     `json:"passed_final"`
	Turns         int      `json:"turns"`
	RepairTurns   int      `json:"repair_turns"`
	Tokens        int64    `json:"tokens"`
	TokensEst     bool     `json:"tokens_estimated"`
	ElapsedMs     int64    `json:"elapsed_ms"`
	PeakRSSKB     int64    `json:"peak_rss_kb"`
	FailureKind   string   `json:"failure_kind,omitempty"`
	Category2     string   `json:"failure_category,omitempty"`
	Seed          int64    `json:"seed"`
}

// ------------------------------------------------------------------ run flow

func docsBundle(cfg config, lang string) string {
	// docs/ sits next to tasks/ under src/tools/agentbench/.
	docsPath := filepath.Join(filepath.Dir(cfg.tasksDir), "docs", lang+".md")
	data, err := os.ReadFile(docsPath)
	if err != nil {
		return ""
	}
	return string(data)
}

func seededOrder(seed int64, taskID string, langs []string) []string {
	h := fnv.New64a()
	h.Write([]byte(taskID))
	rng := rand.New(rand.NewPCG(uint64(seed)^h.Sum64(), uint64(seed)+0x9e3779b97f4a7c15))
	order := append([]string{}, langs...)
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	return order
}

func runOne(cfg config, runID string, t task, track, lang string, order []string, sandboxRoot string) record {
	rec := record{
		SchemaVersion: schemaVersion,
		RunID:         runID,
		Track:         track,
		TaskID:        t.ID,
		Category:      t.Category,
		Difficulty:    t.Difficulty,
		Heldout:       t.Heldout,
		Agent:         cfg.agent,
		Model:         cfg.model,
		Language:      lang,
		LanguageOrder: order,
		Seed:          cfg.seed,
	}
	startAll := time.Now()
	var totalTokens int64
	tokensEst := false
	var peak int64

	safeID := strings.ReplaceAll(t.ID+"-"+track+"-"+lang, "/", "_")
	sandbox := filepath.Join(sandboxRoot, safeID)
	if err := os.MkdirAll(sandbox, 0o755); err != nil {
		rec.FailureKind, rec.Category2 = "setup", "setup_friction"
		return rec
	}
	promptSrc := filepath.Join(t.Dir, "prompt.md")
	promptData, _ := os.ReadFile(promptSrc)
	_ = os.WriteFile(filepath.Join(sandbox, "prompt.md"), promptData, 0o644)

	execute := func(lang string, introDocs string) (checkOutcome, agentOutcome, bool) {
		if introDocs != "" {
			_ = os.WriteFile(filepath.Join(sandbox, "DOCS.md"), []byte(introDocs), 0o644)
		}
		var lastCheck checkOutcome
		var lastAgent agentOutcome
		execTurns := 0
		for turn := 0; turn <= cfg.repairs; turn++ {
			failurePath := ""
			if turn > 0 {
				failurePath = filepath.Join(sandbox, "failure.txt")
				_ = os.WriteFile(failurePath, []byte(lastCheck.Detail), 0o644)
			}
			call := agentCall{
				TaskDir: sandbox, Lang: lang, Phase: "execute", Turn: turn,
				Prompt: filepath.Join(sandbox, "prompt.md"), Failure: failurePath, TaskID: t.ID,
			}
			oc := invokeAgent(cfg, t, call)
			lastAgent = oc
			rec.Turns++
			execTurns++
			totalTokens += oc.Tokens
			if oc.Estimated {
				tokensEst = true
			}
			if oc.PeakKB > peak {
				peak = oc.PeakKB
			}
			if !oc.OK {
				lastCheck = checkOutcome{Kind: oc.Kind, Detail: oc.Detail, Category: classify(oc.Kind, oc.Detail)}
				break
			}
			co := checkAttemptFull(cfg, t, lang, sandbox)
			if co.PeakKB > peak {
				peak = co.PeakKB
			}
			lastCheck = co
			if turn == 0 {
				rec.PassAt1 = co.Passed
			}
			if co.Passed {
				rec.PassedFinal = true
				rec.RepairTurns = turn
				return co, oc, true
			}
		}
		rec.RepairTurns = execTurns - 1
		if rec.RepairTurns < 0 {
			rec.RepairTurns = 0
		}
		return lastCheck, lastAgent, false
	}

	if track == "B" {
		// Neutral, randomized choice prompt.
		var b strings.Builder
		b.WriteString("# Choose a language\n\nPick exactly one language for this task. " +
			"Write only its name (one word) into `choice.txt` in this directory.\n\n")
		for i, l := range order {
			fmt.Fprintf(&b, "Option %d: %s\n", i+1, l)
		}
		_ = os.WriteFile(filepath.Join(sandbox, "CHOICE.md"), []byte(b.String()), 0o644)
		call := agentCall{
			TaskDir: sandbox, Lang: "", Phase: "choose", Turn: 0,
			Prompt: filepath.Join(sandbox, "CHOICE.md"), TaskID: t.ID,
		}
		oc := invokeAgent(cfg, t, call)
		rec.Turns++
		totalTokens += oc.Tokens
		if oc.Estimated {
			tokensEst = true
		}
		if oc.PeakKB > peak {
			peak = oc.PeakKB
		}
		if !oc.OK {
			rec.FailureKind = oc.Kind
			rec.Category2 = classify(oc.Kind, oc.Detail)
			rec.Language = ""
			rec.Tokens, rec.TokensEst = totalTokens, tokensEst
			rec.PeakRSSKB = peak
			rec.ElapsedMs = time.Since(startAll).Milliseconds()
			rec.RepairTurns = 0
			return rec
		}
		chosen := oc.Choice
		valid := false
		for _, l := range order {
			if l == chosen {
				valid = true
			}
		}
		if !valid {
			rec.FailureKind = "choice_invalid"
			rec.Category2 = "setup_friction"
			rec.Choice = chosen
			rec.Language = ""
			rec.Tokens, rec.TokensEst = totalTokens, tokensEst
			rec.PeakRSSKB = peak
			rec.ElapsedMs = time.Since(startAll).Milliseconds()
			return rec
		}
		rec.Choice = chosen
		rec.Language = chosen
		lang = chosen
		_ = os.WriteFile(filepath.Join(sandbox, "LANGUAGE.txt"), []byte(chosen+"\n"), 0o644)
		co, _, passed := execute(lang, docsBundle(cfg, lang))
		// execute() counted its own turns starting fresh; the choice turn
		// is already counted in rec.Turns, and execute increments further.
		// RepairTurns from execute is relative to execute turns; keep it.
		if !passed {
			rec.FailureKind = co.Kind
			rec.Category2 = co.Category
			if rec.Category2 == "" {
				rec.Category2 = classify(co.Kind, co.Detail)
			}
		}
	} else {
		co, _, passed := execute(lang, docsBundle(cfg, lang))
		if !passed {
			rec.FailureKind = co.Kind
			rec.Category2 = co.Category
			if rec.Category2 == "" {
				rec.Category2 = classify(co.Kind, co.Detail)
			}
		}
	}
	rec.Tokens = totalTokens
	rec.TokensEst = tokensEst
	rec.PeakRSSKB = peak
	rec.ElapsedMs = time.Since(startAll).Milliseconds()
	return rec
}

// ------------------------------------------------------------------ summary

func pct(n, d int) string {
	if d == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(d))
}

func summarize(records []record, cfg config, runID string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# AgentBench run %s\n\n", runID))
	b.WriteString(fmt.Sprintf("- schema_version: %d\n- agent: `%s` (model: `%s`)\n- seed: %d\n- tasks/records: %d\n\n",
		schemaVersion, cfg.agent, cfg.model, cfg.seed, len(records)))

	type agg struct {
		n, p1, pf, turns, repairs int
		tokens                    int64
		elapsed                   int64
		peak                      int64
	}
	aggOf := func(rs []record) agg {
		var a agg
		for _, r := range rs {
			a.n++
			if r.PassAt1 {
				a.p1++
			}
			if r.PassedFinal {
				a.pf++
			}
			a.turns += r.Turns
			a.repairs += r.RepairTurns
			a.tokens += r.Tokens
			a.elapsed += r.ElapsedMs
			if r.PeakRSSKB > a.peak {
				a.peak = r.PeakRSSKB
			}
		}
		return a
	}
	byLang := map[string][]record{}
	byKey := map[string][]record{} // track|lang|category
	cats := map[string]int{}
	for _, r := range records {
		byLang[r.Language] = append(byLang[r.Language], r)
		k := r.Track + "|" + r.Language + "|" + r.Category
		byKey[k] = append(byKey[k], r)
		if r.FailureKind != "" {
			cats[r.Category2]++
		}
	}

	b.WriteString("## Track A — language ability (by language)\n\n")
	b.WriteString("| language | n | pass@1 | final pass | avg repair turns | avg tokens | avg elapsed s | peak RSS KB |\n|---|---|---|---|---|---|---|---|\n")
	langs := make([]string, 0, len(byLang))
	for l := range byLang {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	for _, l := range langs {
		rs := []record{}
		for _, r := range byLang[l] {
			if r.Track == "A" {
				rs = append(rs, r)
			}
		}
		if len(rs) == 0 {
			continue
		}
		a := aggOf(rs)
		avgTurns := 0.0
		avgTok := 0.0
		avgEl := 0.0
		if a.n > 0 {
			avgTurns = float64(a.repairs) / float64(a.n)
			avgTok = float64(a.tokens) / float64(a.n)
			avgEl = float64(a.elapsed) / 1000.0 / float64(a.n)
		}
		label := l
		if l == "" {
			label = "(none)"
		}
		b.WriteString(fmt.Sprintf("| %s | %d | %s (%d) | %s (%d) | %.2f | %.0f | %.2f | %d |\n",
			label, a.n, pct(a.p1, a.n), a.p1, pct(a.pf, a.n), a.pf, avgTurns, avgTok, avgEl, a.peak))
	}

	b.WriteString("\n## Track A — by category × language (final pass)\n\n")
	b.WriteString("| category | language | n | pass@1 | final |\n|---|---|---|---|---|\n")
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts := strings.Split(k, "|")
		if parts[0] != "A" {
			continue
		}
		a := aggOf(byKey[k])
		b.WriteString(fmt.Sprintf("| %s | %s | %d | %s | %s |\n", parts[2], parts[1], a.n, pct(a.p1, a.n), pct(a.pf, a.n)))
	}

	b.WriteString("\n## Track B — language choice rates\n\n")
	choiceCounts := map[string]int{}
	choicePass := map[string]int{}
	totalB := 0
	for _, r := range records {
		if r.Track != "B" {
			continue
		}
		totalB++
		if r.Choice != "" {
			choiceCounts[r.Choice]++
			if r.PassedFinal {
				choicePass[r.Choice]++
			}
		}
	}
	b.WriteString("| chosen language | choices | share | chosen-and-passed |\n|---|---|---|---|\n")
	for _, l := range langs {
		c := choiceCounts[l]
		if c == 0 && totalB == 0 {
			continue
		}
		b.WriteString(fmt.Sprintf("| %s | %d | %s | %d |\n", l, c, pct(c, totalB), choicePass[l]))
	}
	if totalB == 0 {
		b.WriteString("| (no Track B runs) | 0 | n/a | 0 |\n")
	}

	b.WriteString("\n## Failure categorization (both tracks)\n\n")
	b.WriteString("| category | count |\n|---|---|\n")
	catKeys := make([]string, 0, len(cats))
	for c := range cats {
		catKeys = append(catKeys, c)
	}
	sort.Strings(catKeys)
	for _, c := range catKeys {
		b.WriteString(fmt.Sprintf("| %s | %d |\n", c, cats[c]))
	}
	if len(catKeys) == 0 {
		b.WriteString("| (none — no failures) | 0 |\n")
	}
	b.WriteString("\nTokens marked estimated in results.jsonl are chars/4 estimates; " +
		"the scripted agent's numbers describe the harness, not an agent.\n")
	return b.String()
}

// ---------------------------------------------------------------------- main

func main() {
	var cfg config
	fs := flag.NewFlagSet("agentbench", flag.ContinueOnError)
	fs.StringVar(&cfg.tasksDir, "tasks", "", "tasks directory (default: src/tools/agentbench/tasks next to this package layout)")
	fs.StringVar(&cfg.track, "track", "a", "track: a, b, or both")
	fs.StringVar(&cfg.agent, "agent", "scripted", "agent: scripted (built-in reference) or custom")
	fs.StringVar(&cfg.agentCmd, "agent-cmd", "", "external agent command with {taskdir} {lang} {turn} {phase} {prompt} {failure} {choice} placeholders")
	fs.StringVar(&cfg.model, "model", "unknown", "model/agent label recorded in results")
	fs.Int64Var(&cfg.seed, "seed", 1, "seed for Track B language ordering and scripted choice")
	fs.IntVar(&cfg.repairs, "repairs", 2, "repair turns after the first attempt (Track A/B execute)")
	fs.IntVar(&cfg.limit, "limit", 0, "limit number of tasks (0 = all)")
	fs.StringVar(&cfg.out, "out", "", "output directory (default agentbench-results/<timestamp>)")
	fs.StringVar(&cfg.vantaBin, "vanta-bin", "", "path to vanta binary (default: $VANTA_BIN or PATH)")
	fs.DurationVar(&cfg.caseTimeout, "case-timeout", 10*time.Second, "per-test-case program timeout")
	fs.DurationVar(&cfg.agentTimeout, "agent-timeout", 300*time.Second, "per-agent-turn timeout")
	fs.BoolVar(&cfg.includeHeldout, "include-heldout", false, "include tasks/heldout (excluded by default)")
	fs.BoolVar(&cfg.keepSandboxes, "keep-sandboxes", true, "keep agent sandboxes under <out>/sandboxes")
	var langsStr, catStr, taskStr string
	fs.StringVar(&langsStr, "langs", "vanta,python,rust", "comma-separated languages")
	fs.StringVar(&catStr, "category", "", "comma-separated category filter")
	fs.StringVar(&taskStr, "task", "", "comma-separated task id filter")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	for _, l := range strings.Split(langsStr, ",") {
		l = strings.TrimSpace(l)
		if l != "" {
			cfg.langs = append(cfg.langs, l)
		}
	}
	cfg.categories = map[string]bool{}
	for _, c := range strings.Split(catStr, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cfg.categories[c] = true
		}
	}
	cfg.taskIDs = map[string]bool{}
	for _, c := range strings.Split(taskStr, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cfg.taskIDs[c] = true
		}
	}
	if cfg.tasksDir == "" {
		// src/tools/agentbench/cmd/agentbench -> src/tools/agentbench/tasks.
		// Fall back to ./src/tools/agentbench/tasks from cwd.
		if _, err := os.Stat("src/tools/agentbench/tasks"); err == nil {
			cfg.tasksDir = "src/tools/agentbench/tasks"
		} else {
			cfg.tasksDir = "tasks"
		}
	}
	if cfg.agentCmd == "" {
		cfg.agentCmd = os.Getenv("AGENTBENCH_AGENT_CMD")
	}
	if cfg.agent == "custom" && cfg.agentCmd == "" {
		fmt.Fprintln(os.Stderr, "error: --agent custom requires --agent-cmd (or AGENTBENCH_AGENT_CMD)")
		os.Exit(2)
	}
	if cfg.vantaBin == "" {
		cfg.vantaBin = os.Getenv("VANTA_BIN")
	}
	if cfg.out == "" {
		cfg.out = filepath.Join("agentbench-results", time.Now().Format("20060102-150405"))
	}
	runID := "run-" + time.Now().Format("20060102-150405")
	tasks, err := discoverTasks(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if len(tasks) == 0 {
		fmt.Fprintln(os.Stderr, "error: no tasks matched")
		os.Exit(1)
	}
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	sandboxRoot := filepath.Join(cfg.out, "sandboxes")
	if err := os.MkdirAll(sandboxRoot, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	var records []record
	runTrack := func(track string) {
		for _, t := range tasks {
			if track == "A" {
				for _, lang := range cfg.langs {
					rec := runOne(cfg, runID, t, "A", lang, nil, sandboxRoot)
					records = append(records, rec)
					fmt.Fprintf(os.Stderr, "[%s] %s (%s): pass@1=%v final=%v kind=%s\n",
						track, t.ID, lang, rec.PassAt1, rec.PassedFinal, rec.FailureKind)
				}
			} else {
				order := seededOrder(cfg.seed, t.ID, cfg.langs)
				rec := runOne(cfg, runID, t, "B", "", order, sandboxRoot)
				records = append(records, rec)
				fmt.Fprintf(os.Stderr, "[B] %s: choice=%s final=%v kind=%s\n", t.ID, rec.Choice, rec.PassedFinal, rec.FailureKind)
			}
		}
	}
	switch cfg.track {
	case "a":
		runTrack("A")
	case "b":
		runTrack("B")
	case "both":
		runTrack("A")
		runTrack("B")
	default:
		fmt.Fprintln(os.Stderr, "error: --track must be a, b, or both")
		os.Exit(2)
	}
	jsonlPath := filepath.Join(cfg.out, "results.jsonl")
	f, err := os.Create(jsonlPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(f)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	}
	_ = f.Close()
	summary := summarize(records, cfg, runID)
	if err := os.WriteFile(filepath.Join(cfg.out, "summary.md"), []byte(summary), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if !cfg.keepSandboxes {
		_ = os.RemoveAll(sandboxRoot)
	}
	passed := 0
	for _, r := range records {
		if r.PassedFinal {
			passed++
		}
	}
	fmt.Printf("wrote %s and %s (%d records, %d passed_final)\n",
		jsonlPath, filepath.Join(cfg.out, "summary.md"), len(records), passed)
}
