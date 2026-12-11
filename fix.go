// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// vanta fix: structured, hash-guarded source repairs driven by checker
// diagnostics. Machine-applicable patches are only produced for classes
// the checker itself proves safe (verified substring at the patch span);
// everything else is reported as review-required and never auto-applied.
// Applied patches are rechecked (parse+check) and rolled back — the file
// is not written — unless every machine patch's originating diagnostic is
// gone and no new diagnostic appeared. Default mode is --dry-run.

type fixSpan struct {
	StartByte int    `json:"startByte"`
	EndByte   int    `json:"endByte"`
	Start     fixPos `json:"start"`
	End       fixPos `json:"end"`
}

type fixPos struct {
	Line int `json:"line"`
	Col  int `json:"col"`
}

type fixPatch struct {
	Code        string  `json:"code"`
	Kind        string  `json:"kind"` // machine-applicable | review-required
	Span        fixSpan `json:"span"`
	Replacement string  `json:"replacement,omitempty"`
	Reason      string  `json:"reason"`
	Message     string  `json:"message"`
	srcMessage  string  // originating checker diagnostic (internal)
}

type fixReport struct {
	Schema       string     `json:"schema"`
	File         string     `json:"file"`
	SourceSHA256 string     `json:"sourceSha256"`
	DryRun       bool       `json:"dryRun"`
	Applied      bool       `json:"applied"`
	RolledBack   bool       `json:"rolledBack"`
	Patches      []fixPatch `json:"patches"`
	Remaining    int        `json:"remainingErrors"`
	Error        string     `json:"error,omitempty"`
}

var (
	fixErrRe        = regexp.MustCompile(`^(.*):(\d+):(\d+): (.*)$`)
	fixRenameRe     = regexp.MustCompile(`undefined variable '([^']+)' \(did you mean '([^']+)'\?\)`)
	fixRenameAsnRe  = regexp.MustCompile(`assignment to undefined variable '([^']+)' \(did you mean '([^']+)'\?\)`)
	fixEnumVarRe    = regexp.MustCompile(`has no variant '([^']+)' \(did you mean '([^']+)'\?\)`)
	fixEnumMethRe   = regexp.MustCompile(`has no method '([^']+)' \(did you mean '([^']+)'\?\)`)
	fixImmutableRe  = regexp.MustCompile(`cannot (?:assign to immutable|borrow immutable variable|mutate) '([^']+)'`)
	fixImmutableAsn = regexp.MustCompile(`cannot assign to immutable '([^']+)'`)
)

func fixLineStarts(src string) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func fixOffset(starts []int, line, col int) int {
	if line < 1 || line > len(starts) {
		return -1
	}
	return starts[line-1] + col - 1
}

func fixPosOf(starts []int, off int) fixPos {
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= off {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return fixPos{Line: lo + 1, Col: off - starts[lo] + 1}
}

// collectFixPatches derives patches from checker diagnostics for src.
// Spans are byte offsets into src; every machine-applicable patch is
// verified against the source text before it is offered.
func collectFixPatches(src, file string) []fixPatch {
	prog, perr := ParseSource(src, file)
	if perr != nil {
		return []fixPatch{{
			Code: "VANTA030", Kind: "review-required",
			Span:    fixSpan{Start: fixPos{Line: 1, Col: 1}, End: fixPos{Line: 1, Col: 1}},
			Reason:  "parse error: fix cannot repair unparseable source",
			Message: perr.Error(),
		}}
	}
	errs := CheckProgram(prog, file)
	starts := fixLineStarts(src)
	var patches []fixPatch
	for _, e := range errs {
		m := fixErrRe.FindStringSubmatch(e)
		if m == nil {
			patches = append(makeReviewPatch(e, starts), patches...)
			continue
		}
		line, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		msg := m[4]
		off := fixOffset(starts, line, col)
		code := diagCodeForMessage(msg)
		p := fixPatch{Code: code, Kind: "review-required", Message: msg, srcMessage: e,
			Reason: "no safe automatic repair for this diagnostic"}
		if off >= 0 {
			p.Span = fixSpan{StartByte: off, EndByte: off, Start: fixPos{Line: line, Col: col}, End: fixPos{Line: line, Col: col}}
		}
		switch {
		case fixRenameRe.MatchString(msg) || fixRenameAsnRe.MatchString(msg):
			var mm []string
			if mm = fixRenameRe.FindStringSubmatch(msg); mm == nil {
				mm = fixRenameAsnRe.FindStringSubmatch(msg)
			}
			oldName, newName := mm[1], mm[2]
			if off >= 0 && off+len(oldName) <= len(src) && src[off:off+len(oldName)] == oldName {
				p.Kind = "machine-applicable"
				p.Span.EndByte = off + len(oldName)
				p.Span.End = fixPos{Line: line, Col: col + len(oldName)}
				p.Replacement = newName
				p.Reason = fmt.Sprintf("checker suggests '%s' for undefined '%s'", newName, oldName)
			}
		case fixEnumVarRe.MatchString(msg) || fixEnumMethRe.MatchString(msg):
			kind := fixEnumVarRe
			if !kind.MatchString(msg) {
				kind = fixEnumMethRe
			}
			mm := kind.FindStringSubmatch(msg)
			oldName, newName := mm[1], mm[2]
			if off >= 0 && off+len(oldName) <= len(src) && src[off:off+len(oldName)] == oldName {
				p.Kind = "machine-applicable"
				p.Span.EndByte = off + len(oldName)
				p.Span.End = fixPos{Line: line, Col: col + len(oldName)}
				p.Replacement = newName
				p.Reason = fmt.Sprintf("checker suggests '%s' for unknown '%s'", newName, oldName)
			}
		case fixImmutableRe.MatchString(msg) || fixImmutableAsn.MatchString(msg):
			name := fixImmutableRe.FindStringSubmatch(msg)
			if name == nil {
				name = fixImmutableAsn.FindStringSubmatch(msg)
			}
			if off >= 0 {
				if letEnd, ok := findLetKeyword(src, name[1], off); ok {
					p.Kind = "machine-applicable"
					p.Span = fixSpan{StartByte: letEnd, EndByte: letEnd,
						Start: fixPosOf(starts, letEnd), End: fixPosOf(starts, letEnd)}
					p.Replacement = " mut"
					p.Reason = fmt.Sprintf("variable '%s' must be mutable for this use; declare with 'let mut'", name[1])
				}
			}
		}
		patches = append(patches, p)
	}
	// Overlapping machine patches: keep the first, demote the rest.
	sort.SliceStable(patches, func(i, j int) bool { return patches[i].Span.StartByte < patches[j].Span.StartByte })
	var kept []fixPatch
	for _, p := range patches {
		overlap := false
		if p.Kind == "machine-applicable" {
			for _, k := range kept {
				if k.Kind == "machine-applicable" && p.Span.StartByte < k.Span.EndByte && k.Span.StartByte < p.Span.EndByte {
					overlap = true
					break
				}
			}
		}
		if overlap {
			p.Kind = "review-required"
			p.Reason += " (overlaps another patch; manual review)"
			p.Replacement = ""
		}
		kept = append(kept, p)
	}
	return kept
}

func makeReviewPatch(e string, starts []int) []fixPatch {
	return []fixPatch{{Code: "VANTA099", Kind: "review-required",
		Span:    fixSpan{Start: fixPos{Line: 1, Col: 1}, End: fixPos{Line: 1, Col: 1}},
		Reason:  "diagnostic without a source span",
		Message: e, srcMessage: e}}
}

// findLetKeyword returns the byte offset just after `let` in the nearest
// preceding `let <name>` (without `mut`) before limit.
func findLetKeyword(src, name string, limit int) (int, bool) {
	re := regexp.MustCompile(`(^|[\n;{}])(\s*)let(\s+)(mut\s+)?` + regexp.QuoteMeta(name) + `\b`)
	best := -1
	for _, m := range re.FindAllStringSubmatchIndex(src, -1) {
		if m[0] >= limit {
			break
		}
		if m[8] >= 0 { // already `let mut <name>`
			continue
		}
		best = m[6] // end of `let` keyword (start of following whitespace)
	}
	return best, best >= 0
}

func applyFixPatches(src string, patches []fixPatch) string {
	var machine []fixPatch
	for _, p := range patches {
		if p.Kind == "machine-applicable" {
			machine = append(machine, p)
		}
	}
	sort.Slice(machine, func(i, j int) bool { return machine[i].Span.StartByte > machine[j].Span.StartByte })
	out := src
	for _, p := range machine {
		s, e := p.Span.StartByte, p.Span.EndByte
		if s < 0 || e < s || e > len(out) {
			continue
		}
		out = out[:s] + p.Replacement + out[e:]
	}
	return out
}

// applyFixRechecked applies machine patches and verifies: no new
// diagnostics, and every patch's originating diagnostic is gone.
func applyFixRechecked(src, file string, patches []fixPatch) (string, bool) {
	prog, err := ParseSource(src, file)
	if err != nil {
		return src, false
	}
	before := map[string]bool{}
	for _, e := range CheckProgram(prog, file) {
		before[e] = true
	}
	out := applyFixPatches(src, patches)
	prog2, err := ParseSource(out, file)
	if err != nil {
		return src, false
	}
	after := CheckProgram(prog2, file)
	for _, e := range after {
		if !before[e] {
			return src, false
		}
	}
	afterSet := map[string]bool{}
	for _, e := range after {
		afterSet[e] = true
	}
	for _, p := range patches {
		if p.Kind == "machine-applicable" && afterSet[p.srcMessage] {
			return src, false
		}
	}
	return out, true
}

func fixSHA256(src string) string {
	h := sha256.Sum256([]byte(src))
	return hex.EncodeToString(h[:])
}

func cmdFix(args []string, stdout, stderr io.Writer) int {
	dryRun := true
	jsonOut := false
	var expectSHA, file string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			dryRun = true
		case "--apply":
			dryRun = false
		case "--json":
			jsonOut = true
		case "--expect-sha256":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "vanta fix: --expect-sha256 needs a value")
				return exitUsage
			}
			i++
			expectSHA = args[i]
		default:
			if strings.HasPrefix(args[i], "-") || file != "" {
				fmt.Fprintln(stderr, "usage: vanta fix [--dry-run|--apply] [--json] [--expect-sha256 <hash>] <file.vt>")
				return exitUsage
			}
			file = args[i]
		}
	}
	if file == "" {
		fmt.Fprintln(stderr, "usage: vanta fix [--dry-run|--apply] [--json] [--expect-sha256 <hash>] <file.vt>")
		return exitUsage
	}
	report := func(rc int, rep fixReport) int {
		if jsonOut {
			b, _ := json.Marshal(rep)
			fmt.Fprintln(stderr, string(b))
		} else {
			for _, p := range rep.Patches {
				fmt.Fprintf(stdout, "%s %s %d:%d-%d:%d %s\n", p.Kind, p.Code,
					p.Span.Start.Line, p.Span.Start.Col, p.Span.End.Line, p.Span.End.Col, p.Reason)
			}
			switch {
			case rep.Error != "":
				fmt.Fprintln(stderr, "vanta fix:", rep.Error)
			case rep.RolledBack:
				fmt.Fprintln(stdout, "vanta fix: patches failed recheck; original retained")
			case rep.Applied:
				fmt.Fprintf(stdout, "vanta fix: applied %d patch(es); %d error(s) remain\n", countKind(rep.Patches, "machine-applicable"), rep.Remaining)
			case dryRun:
				fmt.Fprintf(stdout, "vanta fix: dry-run, %d patch(es) proposed (re-run with --apply to write)\n", countKind(rep.Patches, "machine-applicable"))
			}
		}
		return rc
	}
	rep := fixReport{Schema: "vanta-fix/1", File: file, DryRun: dryRun}
	data, err := os.ReadFile(file)
	if err != nil {
		rep.Error = err.Error()
		return report(exitCompile, rep)
	}
	src := string(data)
	rep.SourceSHA256 = fixSHA256(src)
	if expectSHA != "" && !strings.EqualFold(expectSHA, rep.SourceSHA256) {
		rep.Error = fmt.Sprintf("source hash mismatch: expected %s, got %s (stale patches rejected)", expectSHA, rep.SourceSHA256)
		return report(exitCompile, rep)
	}
	rep.Patches = collectFixPatches(src, file)
	prog, perr := ParseSource(src, file)
	if perr != nil {
		rep.Remaining = 1
		return report(exitCompile, rep)
	}
	rep.Remaining = len(CheckProgram(prog, file))
	if countKind(rep.Patches, "machine-applicable") == 0 {
		if rep.Remaining > 0 {
			rep.Error = "no machine-applicable repairs available"
			return report(exitCompile, rep)
		}
		return report(exitOK, rep)
	}
	if dryRun {
		return report(exitOK, rep)
	}
	out, ok := applyFixRechecked(src, file, rep.Patches)
	if !ok {
		rep.RolledBack = true
		rep.Error = "recheck failed; original file retained"
		return report(exitCompile, rep)
	}
	if err := os.WriteFile(file, []byte(out), 0o644); err != nil {
		rep.Error = err.Error()
		return report(exitCompile, rep)
	}
	rep.Applied = true
	if prog2, err := ParseSource(out, file); err == nil {
		rep.Remaining = len(CheckProgram(prog2, file))
	}
	return report(exitOK, rep)
}

func countKind(patches []fixPatch, kind string) int {
	n := 0
	for _, p := range patches {
		if p.Kind == kind {
			n++
		}
	}
	return n
}
