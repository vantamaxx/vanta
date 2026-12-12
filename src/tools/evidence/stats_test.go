package main

import (
	"math"
	"testing"
)

func TestMedianOf(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{}, 0},
		{[]float64{7}, 7},
		{[]float64{1, 2, 3}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
		{[]float64{10, 1}, 5.5},
		{[]float64{5, 5, 5, 5}, 5},
	}
	for _, c := range cases {
		if got := medianOf(c.in); got != c.want {
			t.Errorf("medianOf(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	in := []float64{3, 1, 2}
	_ = medianOf(in)
	if in[0] != 3 || in[1] != 1 || in[2] != 2 {
		t.Errorf("medianOf mutated input: %v", in)
	}
}

func TestSummarizeMs(t *testing.T) {
	s := summarizeMs([]float64{10, 20, 30, 40})
	if s.N != 4 || s.MedianMs != 25 || s.MinMs != 10 || s.MaxMs != 40 || s.MeanMs != 25 {
		t.Errorf("summarizeMs = %+v", s)
	}
	if s := summarizeMs(nil); s.N != 0 || s.MedianMs != 0 {
		t.Errorf("summarizeMs(nil) = %+v, want zeros", s)
	}
}

func TestParseIntOutput(t *testing.T) {
	if n, ok := parseIntOutput("  348513\n"); !ok || n != 348513 {
		t.Errorf("parseIntOutput plain = %d,%v", n, ok)
	}
	if n, ok := parseIntOutput("-42"); !ok || n != -42 {
		t.Errorf("parseIntOutput negative = %d,%v", n, ok)
	}
	for _, bad := range []string{"", "abc", "12.5", "1 2", "12ms"} {
		if _, ok := parseIntOutput(bad); ok {
			t.Errorf("parseIntOutput(%q) should fail", bad)
		}
	}
}

func TestOutputsAgree(t *testing.T) {
	if !outputsAgree("123\n", "123") {
		t.Error("trailing newline should agree")
	}
	if outputsAgree("123", "124") {
		t.Error("different outputs must disagree")
	}
}

func TestRelErr(t *testing.T) {
	if relErr(0, 0) != 0 {
		t.Error("relErr(0,0) != 0")
	}
	if got := relErr(100, 101); math.Abs(got-(1.0/101.0)) > 1e-12 {
		t.Errorf("relErr(100,101) = %v, want %v", got, 1.0/101.0)
	}
	if relErr(-100, 100) != 2.0 {
		t.Errorf("relErr sign = %v, want 2", relErr(-100, 100))
	}
}

func TestParseVersionLine(t *testing.T) {
	cases := []struct{ tool, line, want string }{
		{"go", "go version go1.27.4 darwin/arm64", "go1.27.4"},
		{"python3", "Python 3.13.1", "3.13.1"},
		{"rustc", "rustc 1.82.0 (abc123 2024-01-01)", "1.82.0"},
		{"vanta", "vanta 1.1.0", "1.1.0"},
		{"numpy", "2.5.2", "2.5.2"},
		{"go", "something else entirely", "something else entirely"},
	}
	for _, c := range cases {
		if got := parseVersionLine(c.tool, c.line); got != c.want {
			t.Errorf("parseVersionLine(%q,%q) = %q, want %q", c.tool, c.line, got, c.want)
		}
	}
}

func TestLastLines(t *testing.T) {
	s := "l1\nl2\nl3\nl4\n"
	if got := lastLines(s, 2); got != "l3\nl4" {
		t.Errorf("lastLines = %q", got)
	}
	if got := lastLines(s, 99); got != "l1\nl2\nl3\nl4" {
		t.Errorf("lastLines all = %q", got)
	}
}

func TestFirstLineOf(t *testing.T) {
	if got := firstLineOf("\n\n  hi there \nx"); got != "hi there" {
		t.Errorf("firstLineOf = %q", got)
	}
}

func TestCountNonEmptyLines(t *testing.T) {
	if got := countNonEmptyLines("a\n\nb\n  \nc\n"); got != 3 {
		t.Errorf("countNonEmptyLines = %d, want 3", got)
	}
}
