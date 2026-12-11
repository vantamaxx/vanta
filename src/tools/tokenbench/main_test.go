package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCountTextExact(t *testing.T) {
	cases := []struct {
		in                         string
		bytes, chars, words, lines int
	}{
		{"", 0, 0, 0, 0},
		{"a", 1, 1, 1, 1},
		{"a\n", 2, 2, 1, 1},
		{"a\nb", 3, 3, 2, 2},
		{"a\nb\n", 4, 4, 2, 2},
		{"\n", 1, 1, 0, 1},
		{"a b  c\n", 7, 7, 3, 1},
		{"héllo", 6, 5, 1, 1}, // é is 2 bytes, 1 rune
	}
	for _, tc := range cases {
		c := countText(tc.in)
		if c.Bytes != tc.bytes || c.Chars != tc.chars || c.Words != tc.words || c.Lines != tc.lines {
			t.Errorf("countText(%q) = %+v, want bytes=%d chars=%d words=%d lines=%d",
				tc.in, c, tc.bytes, tc.chars, tc.words, tc.lines)
		}
	}
}

// TestEstimateTokens pins the documented heuristic-v1 by hand so any
// change to the estimator is a deliberate, visible methodology change.
func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"fib", 1},         // word run ceil(3/4)
		{"fib(20)", 4},     // fib=1, "("=1, digits ceil(2/3)=1, ")"=1
		{"hello world", 5}, // 2 + space 1 + 2
		{"a\nb", 3},        // 1 + newline 1 + 1
		{"x == y", 5},      // x, space, == digraph, space, y
		{"1234567", 3},     // digit run ceil(7/3)
		{"    ", 1},        // space run ceil(4/4)
		{"        ", 2},    // space run ceil(8/4)
		{"abcdefgh", 2},    // word run ceil(8/4)
		{"éé", 1},          // 2 runes, one word run
		{"a->b", 3},        // a, -> digraph, b
		{"println!", 3},    // ceil(7/4)=2 + "!"=1
	}
	for _, tc := range cases {
		if got := estimateTokens(tc.in); got != tc.want {
			t.Errorf("estimateTokens(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestCeilDiv(t *testing.T) {
	for _, tc := range []struct{ a, b, want int }{{0, 4, 0}, {1, 4, 1}, {4, 4, 1}, {5, 4, 2}, {7, 3, 3}} {
		if got := ceilDiv(tc.a, tc.b); got != tc.want {
			t.Errorf("ceilDiv(%d,%d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCountFileAndMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.txt")
	if err := os.WriteFile(p, []byte("one two\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := countFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Path != p || c.Words != 3 || c.Lines != 2 {
		t.Errorf("countFile = %+v", c)
	}
	if _, err := countFile(filepath.Join(dir, "missing.txt")); err == nil {
		t.Error("countFile on missing file: want error, got nil")
	}
}

// TestFixturePatchesFixSources guards the repair fixtures: applying
// each patch (first occurrence) must reproduce the fixed source.
func TestFixturePatchesFixSources(t *testing.T) {
	if len(diagFixtures) == 0 {
		t.Fatal("no diag fixtures")
	}
	seen := map[string]bool{}
	for _, f := range diagFixtures {
		if seen[f.Name] {
			t.Errorf("duplicate fixture %q", f.Name)
		}
		seen[f.Name] = true
		if !strings.Contains(f.Source, f.PatchOld) {
			t.Errorf("%s: patch_old %q not in source %q", f.Name, f.PatchOld, f.Source)
		}
		got := strings.Replace(f.Source, f.PatchOld, f.PatchNew, 1)
		if got != f.Fixed {
			t.Errorf("%s: patched = %q, want fixed %q", f.Name, got, f.Fixed)
		}
	}
}

func TestFallbackPayloadsAreValidJSON(t *testing.T) {
	for _, f := range diagFixtures {
		if f.fallback.Text == "" || f.fallback.JSON == "" {
			t.Errorf("%s: empty fallback payload", f.Name)
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(f.fallback.JSON), &doc); err != nil {
			t.Errorf("%s: fallback JSON does not parse: %v", f.Name, err)
		}
		if doc["schema"] != "vanta-diagnostics/1" {
			t.Errorf("%s: fallback schema = %v", f.Name, doc["schema"])
		}
	}
}

func TestBuildPatchJSON(t *testing.T) {
	f := diagFixtures[0]
	out := buildPatchJSON(f)
	var doc patchDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("patch JSON does not parse: %v", err)
	}
	if doc.Schema != "tokenbench-patch/1" || doc.File != f.Name+".vanta" {
		t.Errorf("patch doc = %+v", doc)
	}
	if len(doc.Edits) != 1 || doc.Edits[0].Old != f.PatchOld || doc.Edits[0].New != f.PatchNew {
		t.Errorf("patch edits = %+v", doc.Edits)
	}
}

func TestDiagnosticsWithoutBinaryUsesFallbacks(t *testing.T) {
	rep := &report{}
	entries := measureDiagnostics("", rep)
	if len(entries) != len(diagFixtures) {
		t.Fatalf("got %d entries, want %d", len(entries), len(diagFixtures))
	}
	for i, e := range entries {
		if e.Live {
			t.Errorf("entry %d (%s): Live=true with no binary", i, e.Name)
		}
		if e.Text.Bytes == 0 || e.JSON.Bytes == 0 {
			t.Errorf("entry %s: zero payload %+v", e.Name, e)
		}
		if e.JSON.Bytes <= e.Text.Bytes {
			t.Errorf("entry %s: json %d bytes not larger than text %d (expected for these fixtures)", e.Name, e.JSON.Bytes, e.Text.Bytes)
		}
	}
}

func TestRepairModelSums(t *testing.T) {
	rep := &report{}
	diags := measureDiagnostics("", rep)
	repairs := measureRepairs("", diags, rep)
	if len(repairs) != len(diagFixtures) {
		t.Fatalf("got %d repairs, want %d", len(repairs), len(diagFixtures))
	}
	diagByName := map[string]diagEntry{}
	for _, d := range diags {
		diagByName[d.Name] = d
	}
	for _, r := range repairs {
		d := diagByName[r.Name]
		if r.TurnViaText.Bytes != d.Text.Bytes+r.Patch.Bytes {
			t.Errorf("%s: turn via text = %d, want %d+%d", r.Name, r.TurnViaText.Bytes, d.Text.Bytes, r.Patch.Bytes)
		}
		if r.TurnViaJSON.Bytes != d.JSON.Bytes+r.Patch.Bytes {
			t.Errorf("%s: turn via json = %d, want %d+%d", r.Name, r.TurnViaJSON.Bytes, d.JSON.Bytes, r.Patch.Bytes)
		}
		if r.FixedChecksOK != nil {
			t.Errorf("%s: FixedChecksOK set without binary", r.Name)
		}
	}
}

func TestMeasureCompareDiscoversAndReportsMissing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fib.vanta"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fib.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := &report{}
	measureCompare(dir, rep)
	if len(rep.Compare) != 1 {
		t.Fatalf("got %d compare entries, want 1 (only fib files exist)", len(rep.Compare))
	}
	fib := rep.Compare[0]
	if fib.Program != "fib" || fib.Files["vanta"] == nil || fib.Files["python"] == nil {
		t.Errorf("fib entry = %+v", fib)
	}
	if fib.Files["rust"] != nil || fib.Error == "" {
		t.Errorf("fib missing-rust should be nil file + error, got %+v", fib)
	}
	if _, err := discoverPrograms(filepath.Join(dir, "nope")); err == nil {
		t.Error("discoverPrograms on missing dir: want error")
	}
}

func TestResolveVantaPrecedence(t *testing.T) {
	t.Setenv("VANTA_BIN", "")
	root := t.TempDir()
	local := filepath.Join(root, "vanta")
	if err := os.WriteFile(local, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveVanta("/explicit/vanta", root); got != "/explicit/vanta" {
		t.Errorf("explicit: got %q", got)
	}
	t.Setenv("VANTA_BIN", "/env/vanta")
	if got := resolveVanta("", root); got != "/env/vanta" {
		t.Errorf("env: got %q, want /env/vanta", got)
	}
	t.Setenv("VANTA_BIN", "")
	if got := resolveVanta("", root); got != local {
		t.Errorf("local: got %q, want %q", got, local)
	}
}

func TestRenderTextLabelsEstimateAsApproximation(t *testing.T) {
	rep := &report{Tool: "tokenbench/1", Estimator: estimatorName, Methodology: methodology}
	rep.Counts = append(rep.Counts, &Counts{Path: "x.txt", Bytes: 3, Chars: 3, Words: 1, Lines: 1, EstTokens: 1})
	out := renderText(rep)
	if !strings.Contains(out, "APPROXIMATION") {
		t.Error("rendered report must label est_tokens as an approximation")
	}
	if !strings.Contains(out, "x.txt") {
		t.Error("rendered report missing counts row")
	}
}
