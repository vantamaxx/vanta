// Command tokenbench measures the token/context cost of writing and
// repairing programs, following the P1 "Token efficiency" principle:
// compare equivalent programs, not character counts in isolation, and
// measure documentation + diagnostics + repair turns, not just code.
//
//	tokenbench [flags] [paths...]
//
// With no paths it runs every mode (compare, docs, diag, repair).
// With paths it counts just those files (count mode):
//
//	tokenbench file1 file2 ...
//
// Flags:
//
//	-mode all|compare|docs|diag|repair|count   (default all)
//	-json                                       JSON report instead of text
//	-vanta <binary>                             vanta binary for live diagnostics
//	                                            (default: $VANTA_BIN, ./vanta, PATH;
//	                                            embedded fixtures if none found)
//	-root <dir>                                 repo root (default ".")
//	-examples <dir>                             tokeneff examples dir
//	                                            (default <root>/examples/tokeneff)
//	-docs <a,b,c>                               comma-separated doc paths
//	                                            (default AGENTS.md,VANTA_SPEC.md,llms.txt)
//
// Exact counts (bytes, Unicode code points, whitespace-separated
// words, lines) are always reported. Estimated tokens come from a
// documented BPE-approximation heuristic (see estimateTokens) — they
// are an approximation, never exact tokenizer counts. No real
// tokenizer (e.g. tiktoken) is available to this zero-dependency Go
// tool, and none is claimed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ------------------------------------------------------------------ counts

// Counts is one exact measurement of a text payload, plus the
// heuristic token estimate. EstTokens is an approximation (see
// estimatorName) and must never be presented as an exact count.
type Counts struct {
	Path      string `json:"path,omitempty"`
	Bytes     int    `json:"bytes"`
	Chars     int    `json:"chars"` // Unicode code points (runes)
	Words     int    `json:"words"` // whitespace-separated fields
	Lines     int    `json:"lines"`
	EstTokens int    `json:"est_tokens"`
}

const estimatorName = "bpe-approximation/heuristic-v1 (APPROXIMATION — not exact tokenizer counts; no tiktoken available in this zero-dep tool)"

const methodology = "Exact counts: bytes = UTF-8 length; chars = Unicode code points; " +
	"words = whitespace-separated fields; lines = newline count (a final unterminated line counts). " +
	"Estimated tokens use the heuristic in estimateTokens: word runs ~ceil(runes/4) (digit runs ~ceil(digits/3)), " +
	"each newline = 1, space/tab runs ~ceil(run/4), common operator digraphs = 1, other punctuation = 1 per rune. " +
	"It approximates BPE chunking; it is NOT a real tokenizer and tiktoken is unavailable here. " +
	"Compare mode compares semantically equivalent programs (same spec, same stdout) in " +
	"examples/tokeneff. Diagnostics are the same broken sources rendered as text vs --json. " +
	"Repair turn = one diagnostic payload + one patch payload (see patchDoc); it excludes system prompt, " +
	"docs context, and model reasoning, so it is a lower-bound payload model, not a full agent turn."

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// countText measures a payload. Path is left empty; callers set it.
func countText(s string) Counts {
	return Counts{
		Bytes:     len(s),
		Chars:     utf8.RuneCountInString(s),
		Words:     len(strings.Fields(s)),
		Lines:     countLines(s),
		EstTokens: estimateTokens(s),
	}
}

func countFile(path string) (Counts, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Counts{}, err
	}
	c := countText(string(data))
	c.Path = path
	return c, nil
}

// estimateTokens is a documented BPE-approximation estimator
// (heuristic-v1). It is deliberately simple and deterministic:
//
//   - a maximal run of letters/digits/underscore costs
//     ceil(runes/4), except an all-digit run costs ceil(digits/3);
//   - each '\n' costs 1; a run of spaces/tabs costs ceil(run/4);
//   - common two-rune operator digraphs (== != <= >= && || -> =>
//     :: // /* */ .. += -=) cost 1 for the pair;
//   - every other rune (punctuation, symbols, other whitespace)
//     costs 1.
//
// Empty input costs 0. This approximates how BPE chunking grows with
// text length; it is not tiktoken and its numbers must be labelled
// estimates wherever they are shown.
func estimateTokens(s string) int {
	runes := []rune(s)
	total := 0
	isWord := func(r rune) bool {
		return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	digraphs := map[[2]rune]bool{
		{'=', '='}: true, {'!', '='}: true, {'<', '='}: true, {'>', '='}: true,
		{'&', '&'}: true, {'|', '|'}: true, {'-', '>'}: true, {'=', '>'}: true,
		{':', ':'}: true, {'/', '/'}: true, {'/', '*'}: true, {'*', '/'}: true,
		{'.', '.'}: true, {'+', '='}: true, {'-', '='}: true,
	}
	for i := 0; i < len(runes); {
		r := runes[i]
		switch {
		case r == '\n':
			total++
			i++
		case r == ' ' || r == '\t':
			j := i
			for j < len(runes) && (runes[j] == ' ' || runes[j] == '\t') {
				j++
			}
			total += ceilDiv(j-i, 4)
			i = j
		case isWord(r):
			j := i
			allDigits := true
			for j < len(runes) && isWord(runes[j]) {
				if !unicode.IsDigit(runes[j]) {
					allDigits = false
				}
				j++
			}
			if allDigits {
				total += ceilDiv(j-i, 3)
			} else {
				total += ceilDiv(j-i, 4)
			}
			i = j
		case i+1 < len(runes) && digraphs[[2]rune{r, runes[i+1]}]:
			total++
			i += 2
		default:
			total++
			i++
		}
	}
	return total
}

func ceilDiv(a, b int) int {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// ------------------------------------------------------------------ fixtures

// diagFixture is one broken Vanta source plus the line-level repair
// that fixes it. The same fixture feeds both the diagnostics
// measurement (text vs --json) and the repair-turn model.
type diagFixture struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Fixed    string `json:"fixed"` // source after the patch is applied
	PatchOld string `json:"patch_old"`
	PatchNew string `json:"patch_new"`
	fallback fallbackPayload
	HasPatch bool
}

type fallbackPayload struct {
	Text string
	JSON string
}

// Embedded fallback diagnostics, captured from `vanta check` /
// `vanta check --json` at HEAD b2e2370 with the file invoked by its
// basename (e.g. "undefined.vanta") from its own directory — the
// same invocation tokenbench uses live. Used only when no vanta
// binary is available; live captures always win.
var diagFixtures = []diagFixture{
	{
		Name:     "undefined",
		Source:   "let total = 41\nprint(totla)\n",
		Fixed:    "let total = 41\nprint(total)\n",
		PatchOld: "print(totla)",
		PatchNew: "print(total)",
		HasPatch: true,
		fallback: fallbackPayload{
			Text: "undefined.vanta:2:7: undefined variable 'totla' (did you mean 'total'?)\n   |\n 2 | print(totla)\n   |       ^^^^^\n",
			JSON: `{"schema":"vanta-diagnostics/1","command":"check","status":"error","diagnostics":[{"code":"VANTA010","severity":"error","message":"undefined variable 'totla' (did you mean 'total'?)","file":"undefined.vanta","span":{"line":2,"col":7,"endLine":2,"endCol":12,"byteOffset":21,"byteEnd":26},"edit":{"file":"undefined.vanta","span":{"line":2,"col":7,"endLine":2,"endCol":12,"byteOffset":21,"byteEnd":26},"replacement":"total"}}],"errorKind":"compile"}` + "\n",
		},
	},
	{
		Name:     "type_mismatch",
		Source:   "let x: int = \"hi\"\nprint(x)\n",
		Fixed:    "let x: int = 42\nprint(x)\n",
		PatchOld: `let x: int = "hi"`,
		PatchNew: "let x: int = 42",
		HasPatch: true,
		fallback: fallbackPayload{
			Text: "type_mismatch.vanta:1:1: type mismatch: cannot assign string to 'x' of type int\n   |\n 1 | let x: int = \"hi\"\n   | ^^^\n",
			JSON: `{"schema":"vanta-diagnostics/1","command":"check","status":"error","diagnostics":[{"code":"VANTA001","severity":"error","message":"type mismatch: cannot assign string to 'x' of type int","file":"type_mismatch.vanta","span":{"line":1,"col":1,"endLine":1,"endCol":4,"byteOffset":0,"byteEnd":3},"expected":"int","actual":"string"}],"errorKind":"compile"}` + "\n",
		},
	},
	{
		Name:     "immutable",
		Source:   "let x = 1\nx = 2\nprint(x)\n",
		Fixed:    "let mut x = 1\nx = 2\nprint(x)\n",
		PatchOld: "let x = 1",
		PatchNew: "let mut x = 1",
		HasPatch: true,
		fallback: fallbackPayload{
			Text: "immutable.vanta:2:3: cannot assign to immutable 'x' (declare it with 'let mut')\n   |\n 2 | x = 2\n   |   ^\n",
			JSON: `{"schema":"vanta-diagnostics/1","command":"check","status":"error","diagnostics":[{"code":"VANTA012","severity":"error","message":"cannot assign to immutable 'x' (declare it with 'let mut')","file":"immutable.vanta","span":{"line":2,"col":3,"endLine":2,"endCol":4,"byteOffset":12,"byteEnd":13}}],"errorKind":"compile"}` + "\n",
		},
	},
	{
		Name:     "syntax",
		Source:   "fn f( {\n    return 1\n}\nprint(f())\n",
		Fixed:    "fn f() {\n    return 1\n}\nprint(f())\n",
		PatchOld: "fn f( {",
		PatchNew: "fn f() {",
		HasPatch: true,
		fallback: fallbackPayload{
			Text: "syntax.vanta:1:7: expected parameter name, found \"{\"\n   |\n 1 | fn f( {\n   |       ^\n",
			JSON: `{"schema":"vanta-diagnostics/1","command":"check","status":"error","diagnostics":[{"code":"VANTA030","severity":"error","message":"expected parameter name, found \"{\"","file":"syntax.vanta","span":{"line":1,"col":7,"endLine":1,"endCol":8,"byteOffset":6,"byteEnd":7}}],"errorKind":"compile"}` + "\n",
		},
	},
	{
		Name:     "operator",
		Source:   "let s = \"n=\" + 1\nprint(s)\n",
		Fixed:    "let s = \"n=1\"\nprint(s)\n",
		PatchOld: `let s = "n=" + 1`,
		PatchNew: `let s = "n=1"`,
		HasPatch: true,
		fallback: fallbackPayload{
			Text: "operator.vanta:1:14: operator + requires two numbers or two strings, got string and int\n   |\n 1 | let s = \"n=\" + 1\n   |              ^\n",
			JSON: `{"schema":"vanta-diagnostics/1","command":"check","status":"error","diagnostics":[{"code":"VANTA099","severity":"error","message":"operator + requires two numbers or two strings, got string and int","file":"operator.vanta","span":{"line":1,"col":14,"endLine":1,"endCol":15,"byteOffset":13,"byteEnd":14}}],"errorKind":"compile"}` + "\n",
		},
	},
}

// patchDoc is the documented patch payload of the repair-turn model:
// a compact JSON edit list the agent would emit for one repair turn.
type patchDoc struct {
	Schema string          `json:"schema"`
	File   string          `json:"file"`
	Edits  []patchEditItem `json:"edits"`
}

type patchEditItem struct {
	Old string `json:"old"`
	New string `json:"new"`
}

func buildPatchJSON(f diagFixture) string {
	doc := patchDoc{
		Schema: "tokenbench-patch/1",
		File:   f.Name + ".vanta",
		Edits:  []patchEditItem{{Old: f.PatchOld, New: f.PatchNew}},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return ""
	}
	return string(data) + "\n"
}

// ------------------------------------------------------------------ report

type compareEntry struct {
	Program string             `json:"program"`
	Files   map[string]*Counts `json:"files"` // vanta|python|rust -> counts
	Error   string             `json:"error,omitempty"`
}

type docEntry struct {
	Path   string `json:"path"`
	Counts Counts `json:"counts"`
	Error  string `json:"error,omitempty"`
}

type diagEntry struct {
	Name  string `json:"name"`
	File  string `json:"file"`
	Live  bool   `json:"live"` // true = captured from -vanta binary; false = embedded fixture
	Text  Counts `json:"text"`
	JSON  Counts `json:"json"`
	Error string `json:"error,omitempty"`
}

type repairEntry struct {
	Name          string `json:"name"`
	Patch         Counts `json:"patch"`
	TurnViaText   Counts `json:"turn_via_text"` // diagnostic text + patch
	TurnViaJSON   Counts `json:"turn_via_json"` // diagnostic --json + patch
	FixedChecksOK *bool  `json:"fixed_checks_ok,omitempty"`
}

type report struct {
	Tool        string         `json:"tool"`
	Estimator   string         `json:"estimator"`
	Methodology string         `json:"methodology"`
	Root        string         `json:"root"`
	VantaBin    string         `json:"vanta_binary,omitempty"`
	VantaLive   bool           `json:"vanta_live"`
	Counts      []*Counts      `json:"counts,omitempty"`
	Compare     []compareEntry `json:"compare,omitempty"`
	Docs        []docEntry     `json:"docs,omitempty"`
	Diagnostics []diagEntry    `json:"diagnostics,omitempty"`
	Repairs     []repairEntry  `json:"repairs,omitempty"`
	Errors      []string       `json:"errors,omitempty"`
}

var compareLangs = []string{"vanta", "python", "rust"}
var compareExt = map[string]string{"vanta": ".vanta", "python": ".py", "rust": ".rs"}

// discoverPrograms returns the sorted program stems present in dir:
// a program is any <stem>.vanta/.py/.rs file set (fib.vanta +
// fib.py + fib.rs is program "fib"). Adding a pair means adding
// files, not editing this list.
func discoverPrograms(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var progs []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		stem := ""
		for _, ext := range compareExt {
			if strings.HasSuffix(name, ext) && len(name) > len(ext) {
				stem = strings.TrimSuffix(name, ext)
				break
			}
		}
		if stem == "" || seen[stem] {
			continue
		}
		seen[stem] = true
		progs = append(progs, stem)
	}
	sort.Strings(progs)
	return progs, nil
}

func measureCompare(examplesDir string, rep *report) {
	progs, err := discoverPrograms(examplesDir)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Sprintf("compare dir %s: %v", examplesDir, err))
		return
	}
	for _, prog := range progs {
		entry := compareEntry{Program: prog, Files: map[string]*Counts{}}
		for _, lang := range compareLangs {
			path := filepath.Join(examplesDir, prog+compareExt[lang])
			c, err := countFile(path)
			if err != nil {
				msg := fmt.Sprintf("%s: %v", path, err)
				if entry.Error != "" {
					entry.Error += "; "
				}
				entry.Error += msg
				continue
			}
			cc := c
			entry.Files[lang] = &cc
		}
		rep.Compare = append(rep.Compare, entry)
	}
}

func measureDocs(root string, docPaths []string, rep *report) {
	for _, rel := range docPaths {
		path := rel
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, rel)
		}
		entry := docEntry{Path: rel}
		c, err := countFile(path)
		if err != nil {
			entry.Error = err.Error()
		} else {
			c.Path = rel
			entry.Counts = c
		}
		rep.Docs = append(rep.Docs, entry)
	}
}

// resolveVanta finds a binary: explicit flag, $VANTA_BIN, <root>/vanta,
// then PATH. Returns "" when none is available.
func resolveVanta(explicit, root string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("VANTA_BIN"); v != "" {
		return v
	}
	local := filepath.Join(root, "vanta")
	if st, err := os.Stat(local); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
		return local
	}
	if p, err := exec.LookPath("vanta"); err == nil {
		return p
	}
	return ""
}

// runCheck captures combined stdout+stderr of `vanta check` (optionally
// --json) on file, run from dir so diagnostics carry the short basename.
func runCheck(binary, dir, file string, jsonMode bool) (string, int, error) {
	args := []string{"check"}
	if jsonMode {
		args = append(args, "--json")
	}
	args = append(args, file)
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return "", -1, err
		}
	}
	return string(out), code, nil
}

func measureDiagnostics(binary string, rep *report) []diagEntry {
	var entries []diagEntry
	if binary == "" {
		for _, f := range diagFixtures {
			entries = append(entries, diagEntry{
				Name: f.Name,
				File: f.Name + ".vanta",
				Live: false,
				Text: withPath(countText(f.fallback.Text), f.Name+" (text)"),
				JSON: withPath(countText(f.fallback.JSON), f.Name+" (--json)"),
			})
		}
		return entries
	}
	dir, err := os.MkdirTemp("", "tokenbench-diag-*")
	if err != nil {
		rep.Errors = append(rep.Errors, "diag tempdir: "+err.Error())
		return entries
	}
	defer os.RemoveAll(dir)
	for _, f := range diagFixtures {
		name := f.Name + ".vanta"
		entry := diagEntry{Name: f.Name, File: name, Live: true}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(f.Source), 0o644); err != nil {
			entry.Error = err.Error()
			entries = append(entries, entry)
			continue
		}
		textOut, _, err1 := runCheck(binary, dir, name, false)
		jsonOut, _, err2 := runCheck(binary, dir, name, true)
		entry.Text = withPath(countText(textOut), f.Name+" (text)")
		entry.JSON = withPath(countText(jsonOut), f.Name+" (--json)")
		if err1 != nil || err2 != nil {
			entry.Error = fmt.Sprintf("text err=%v json err=%v", err1, err2)
		}
		entries = append(entries, entry)
	}
	return entries
}

func withPath(c Counts, path string) Counts {
	c.Path = path
	return c
}

// measureRepairs builds the repair-turn model from a fixture's
// diagnostic payload plus its patch payload. When a live binary is
// available it also verifies each fixture's fixed source passes
// `vanta check`.
func measureRepairs(binary string, diags []diagEntry, rep *report) []repairEntry {
	diagByName := map[string]diagEntry{}
	for _, d := range diags {
		diagByName[d.Name] = d
	}
	var entries []repairEntry
	// Verify fixed sources live when we have a binary.
	fixedOK := map[string]bool{}
	if binary != "" {
		dir, err := os.MkdirTemp("", "tokenbench-repair-*")
		if err == nil {
			defer os.RemoveAll(dir)
			for _, f := range diagFixtures {
				name := f.Name + "-fixed.vanta"
				if werr := os.WriteFile(filepath.Join(dir, name), []byte(f.Fixed), 0o644); werr != nil {
					continue
				}
				_, code, rerr := runCheck(binary, dir, name, false)
				fixedOK[f.Name] = rerr == nil && code == 0
			}
		}
	}
	for _, f := range diagFixtures {
		d, ok := diagByName[f.Name]
		if !ok {
			continue
		}
		patch := countText(buildPatchJSON(f))
		patch.Path = f.Name + " (patch)"
		entry := repairEntry{
			Name:  f.Name,
			Patch: patch,
			TurnViaText: addCounts(
				withPath(d.Text, d.Name+" turn (text+patch)"), patch),
			TurnViaJSON: addCounts(
				withPath(d.JSON, d.Name+" turn (json+patch)"), patch),
		}
		if binary != "" {
			okFixed := fixedOK[f.Name]
			entry.FixedChecksOK = &okFixed
		}
		entries = append(entries, entry)
	}
	return entries
}

// addCounts sums two payload counts (the repair payload is the
// concatenation of diagnostic + patch, so the sums are exact for the
// additive fields; EstTokens sums the two estimates).
func addCounts(a, b Counts) Counts {
	return Counts{
		Path:      a.Path,
		Bytes:     a.Bytes + b.Bytes,
		Chars:     a.Chars + b.Chars,
		Words:     a.Words + b.Words,
		Lines:     a.Lines + b.Lines,
		EstTokens: a.EstTokens + b.EstTokens,
	}
}

func measureCounts(paths []string, rep *report) {
	for _, p := range paths {
		c, err := countFile(p)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		cc := c
		rep.Counts = append(rep.Counts, &cc)
	}
}

// ------------------------------------------------------------------ render

func ratio(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b)
}

func renderText(rep *report) string {
	var b strings.Builder
	b.WriteString("Vanta documentation/diagnostic token-efficiency (P1)\n")
	fmt.Fprintf(&b, "estimator: %s\n", rep.Estimator)
	fmt.Fprintf(&b, "methodology: %s\n", rep.Methodology)
	if rep.VantaBin != "" {
		fmt.Fprintf(&b, "vanta binary: %s (diagnostics captured live)\n", rep.VantaBin)
	} else {
		b.WriteString("vanta binary: none found — diagnostics use embedded fixtures captured at HEAD b2e2370\n")
	}
	for _, e := range rep.Errors {
		fmt.Fprintf(&b, "error: %s\n", e)
	}

	if len(rep.Counts) > 0 {
		b.WriteString("\n## counts\n\n")
		b.WriteString("| path | bytes | chars | words | lines | est_tokens* |\n|---|---:|---:|---:|---:|---:|\n")
		for _, c := range rep.Counts {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n", c.Path, c.Bytes, c.Chars, c.Words, c.Lines, c.EstTokens)
		}
	}

	if len(rep.Compare) > 0 {
		b.WriteString("\n## equivalent programs (examples/tokeneff)\n\n")
		b.WriteString("* est_tokens is the BPE-approximation heuristic, not an exact tokenizer count.\n")
		b.WriteString("Ratios are vs the Vanta version of the same program (1.00 = equal).\n\n")
		b.WriteString("| program | lang | bytes | chars | words | lines | est_tokens* | bytes/vanta | est/vanta |\n|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, e := range rep.Compare {
			vanta := e.Files["vanta"]
			for _, lang := range compareLangs {
				c := e.Files[lang]
				if c == nil {
					fmt.Fprintf(&b, "| %s | %s | (missing) |  |  |  |  |  |  |\n", e.Program, lang)
					continue
				}
				br, er := 0.0, 0.0
				if vanta != nil {
					br = ratio(c.Bytes, vanta.Bytes)
					er = ratio(c.EstTokens, vanta.EstTokens)
				}
				fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %d | %.2f | %.2f |\n",
					e.Program, lang, c.Bytes, c.Chars, c.Words, c.Lines, c.EstTokens, br, er)
			}
			if e.Error != "" {
				fmt.Fprintf(&b, "| %s | error | %s |  |  |  |  |  |  |\n", e.Program, e.Error)
			}
		}
	}

	if len(rep.Docs) > 0 {
		b.WriteString("\n## documentation payloads\n\n")
		b.WriteString("| path | bytes | chars | words | lines | est_tokens* |\n|---|---:|---:|---:|---:|---:|\n")
		for _, d := range rep.Docs {
			if d.Error != "" {
				fmt.Fprintf(&b, "| %s | error: %s |  |  |  |  |\n", d.Path, d.Error)
				continue
			}
			c := d.Counts
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n", d.Path, c.Bytes, c.Chars, c.Words, c.Lines, c.EstTokens)
		}
	}

	if len(rep.Diagnostics) > 0 {
		b.WriteString("\n## diagnostics payloads (same errors, text vs --json)\n\n")
		b.WriteString("| error | live | text bytes | json bytes | json/text | text est* | json est* |\n|---|---|---:|---:|---:|---:|---:|\n")
		for _, d := range rep.Diagnostics {
			live := "no (embedded fixture)"
			if d.Live {
				live = "yes"
			}
			fmt.Fprintf(&b, "| %s | %s | %d | %d | %.2f | %d | %d |\n",
				d.Name, live, d.Text.Bytes, d.JSON.Bytes, ratio(d.JSON.Bytes, d.Text.Bytes), d.Text.EstTokens, d.JSON.EstTokens)
		}
	}

	if len(rep.Repairs) > 0 {
		b.WriteString("\n## repair-turn model (one diagnostic + one patch)\n\n")
		b.WriteString("A turn is modelled as feedback payload + patch payload only; system prompt, docs context and reasoning are excluded (lower bound).\n\n")
		b.WriteString("| repair | patch bytes | turn via text bytes | turn via json bytes | json-turn/text-turn | via text est* | via json est* | fixed checks |\n|---|---:|---:|---:|---:|---:|---:|---|\n")
		for _, r := range rep.Repairs {
			fixed := "n/a"
			if r.FixedChecksOK != nil {
				if *r.FixedChecksOK {
					fixed = "ok"
				} else {
					fixed = "FAIL"
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %.2f | %d | %d | %s |\n",
				r.Name, r.Patch.Bytes, r.TurnViaText.Bytes, r.TurnViaJSON.Bytes,
				ratio(r.TurnViaJSON.Bytes, r.TurnViaText.Bytes), r.TurnViaText.EstTokens, r.TurnViaJSON.EstTokens, fixed)
		}
	}
	b.WriteString("\n* est_tokens: BPE-approximation heuristic (see methodology) — approximation only, never exact.\n")
	return b.String()
}

// ------------------------------------------------------------------ main

type config struct {
	root        string
	examplesDir string
	docPaths    []string
	mode        string
	jsonOut     bool
	vantaBin    string
	paths       []string
}

func main() {
	var cfg config
	fs := flag.NewFlagSet("tokenbench", flag.ContinueOnError)
	fs.StringVar(&cfg.mode, "mode", "all", "mode: all|compare|docs|diag|repair|count")
	fs.BoolVar(&cfg.jsonOut, "json", false, "emit JSON report")
	fs.StringVar(&cfg.vantaBin, "vanta", "", "path to vanta binary for live diagnostics (default: $VANTA_BIN, ./vanta, PATH)")
	fs.StringVar(&cfg.root, "root", ".", "repo root directory")
	var docsStr string
	fs.StringVar(&docsStr, "docs", "AGENTS.md,VANTA_SPEC.md,llms.txt", "comma-separated documentation paths (relative to -root)")
	var examplesStr string
	fs.StringVar(&examplesStr, "examples", "", "tokeneff examples directory (default <root>/examples/tokeneff)")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: tokenbench [flags] [paths...]\n\n")
		fs.PrintDefaults()
		fmt.Fprintf(fs.Output(), "\nWith paths, counts just those files. Without, runs all modes.\n")
		fmt.Fprintf(fs.Output(), "Estimator: %s\n", estimatorName)
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	cfg.paths = fs.Args()
	if cfg.paths != nil && len(cfg.paths) > 0 {
		cfg.mode = "count"
	}
	for _, d := range strings.Split(docsStr, ",") {
		if d = strings.TrimSpace(d); d != "" {
			cfg.docPaths = append(cfg.docPaths, d)
		}
	}
	if examplesStr != "" {
		cfg.examplesDir = examplesStr
	} else {
		cfg.examplesDir = filepath.Join(cfg.root, "examples", "tokeneff")
	}

	rep := &report{
		Tool:        "tokenbench/1",
		Estimator:   estimatorName,
		Methodology: methodology,
		Root:        cfg.root,
	}

	runDiag := func() []diagEntry {
		binary := resolveVanta(cfg.vantaBin, cfg.root)
		rep.VantaBin = binary
		rep.VantaLive = binary != ""
		return measureDiagnostics(binary, rep)
	}

	switch cfg.mode {
	case "count":
		measureCounts(cfg.paths, rep)
	case "compare":
		measureCompare(cfg.examplesDir, rep)
	case "docs":
		measureDocs(cfg.root, cfg.docPaths, rep)
	case "diag":
		rep.Diagnostics = runDiag()
	case "repair":
		diags := runDiag()
		rep.Diagnostics = diags
		binary := resolveVanta(cfg.vantaBin, cfg.root)
		rep.Repairs = measureRepairs(binary, diags, rep)
	case "all":
		measureCompare(cfg.examplesDir, rep)
		measureDocs(cfg.root, cfg.docPaths, rep)
		diags := runDiag()
		rep.Diagnostics = diags
		rep.Repairs = measureRepairs(rep.VantaBin, diags, rep)
	default:
		fmt.Fprintf(os.Stderr, "error: -mode must be all|compare|docs|diag|repair|count, got %q\n", cfg.mode)
		os.Exit(2)
	}

	if cfg.jsonOut {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
	} else {
		fmt.Print(renderText(rep))
	}
	if len(rep.Errors) > 0 {
		os.Exit(1)
	}
}
