package main

// Statistics and parsing helpers for the evidence harness. Everything in
// this file is pure (no process execution) so it can be unit-tested
// quickly and exactly; see stats_test.go.

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// medianOf returns the median of xs (sorted copy; input not mutated).
// Empty input returns 0.
func medianOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return 0.5 * (s[n/2-1] + s[n/2])
}

func minOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

func maxOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x > m {
			m = x
		}
	}
	return m
}

// meanOf returns the arithmetic mean; empty input returns 0.
func meanOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// summarize bundles the common statistics reported per benchmark cell.
type summarize struct {
	MedianMs float64
	MinMs    float64
	MaxMs    float64
	MeanMs   float64
	N        int
}

func summarizeMs(samples []float64) summarize {
	return summarize{
		MedianMs: medianOf(samples),
		MinMs:    minOf(samples),
		MaxMs:    maxOf(samples),
		MeanMs:   meanOf(samples),
		N:        len(samples),
	}
}

// firstLineOf returns the first non-empty, trimmed line of s.
func firstLineOf(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}

// parseIntOutput extracts the integer a benchmark program printed
// (its stdout trimmed, as a base-10 int). ok=false when the output is
// not a plain integer — outputs are compared through this so float
// formatting differences never masquerade as disagreements.
func parseIntOutput(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil
}

// outputsAgree reports whether two benchmark outputs are equal after
// trimming trailing whitespace/newlines.
func outputsAgree(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// relErr returns |a-b| / max(|a|,|b|,tiny). Returns 0 when both are 0.
func relErr(a, b float64) float64 {
	if a == 0 && b == 0 {
		return 0
	}
	denom := math.Max(math.Abs(a), math.Abs(b))
	if denom == 0 {
		return 0
	}
	return math.Abs(a-b) / denom
}

// parseVersionLine reduces a `--version` first line to a short pin, e.g.
// "go version go1.27.4 darwin/arm64" -> "go1.27.4",
// "rustc 1.82.0 (hash 2024-…)" -> "1.82.0", "Python 3.13.1" -> "3.13.1".
// Unknown shapes return the trimmed line unchanged.
func parseVersionLine(tool, line string) string {
	fields := strings.Fields(line)
	switch tool {
	case "go":
		// fields: go version go1.x os/arch
		if len(fields) >= 3 && fields[0] == "go" && fields[1] == "version" {
			return fields[2]
		}
	case "python3":
		// fields: Python 3.x.y
		if len(fields) >= 2 && fields[0] == "Python" {
			return fields[1]
		}
	case "rustc":
		// fields: rustc 1.x.y (hash date)
		if len(fields) >= 2 && fields[0] == "rustc" {
			return fields[1]
		}
	case "vanta":
		// fields: vanta 1.x.y
		if len(fields) >= 2 && fields[0] == "vanta" {
			return fields[1]
		}
	case "numpy":
		// bare version string like "2.5.2"
		if len(fields) == 1 {
			return fields[0]
		}
	}
	return strings.TrimSpace(line)
}

// lastLines returns the last n lines of s (for embedding short failure
// tails in the report without dumping whole logs).
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

// countResultLines counts "ok"/"FAIL" style summary lines is unnecessary;
// instead we count non-empty lines, used only for AgentBench output-dir
// inventories where a raw count is the honest signal available.
func countNonEmptyLines(s string) int {
	n := 0
	for _, ln := range strings.Split(s, "\n") {
		if strings.TrimSpace(ln) != "" {
			n++
		}
	}
	return n
}
