// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// levenshtein computes the edit distance between two ASCII/UTF-8 strings.
func levenshtein(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// didYouMean returns the closest candidate to name if within an intuitive edit
// distance threshold, or "" if none is close enough.
func didYouMean(name string, candidates []string) string {
	if len(name) == 0 || len(candidates) == 0 {
		return ""
	}
	maxDist := 2
	if len(name) <= 2 {
		maxDist = 1
	} else if len(name) >= 8 {
		maxDist = 3
	}
	best := ""
	bestDist := maxDist + 1
	lowerName := strings.ToLower(name)
	for _, cand := range candidates {
		if cand == "" || cand == name || strings.HasPrefix(cand, "__") {
			continue
		}
		d := levenshtein(lowerName, strings.ToLower(cand))
		if d < bestDist || (d == bestDist && cand < best) {
			bestDist = d
			best = cand
		}
	}
	if bestDist <= maxDist {
		return best
	}
	return ""
}

// didYouMeanScope suggests the closest symbol in scope, preferring user-defined
// locals/globals over builtins when a user symbol is a plausible match.
func didYouMeanScope(name string, s *scope) string {
	var userCands, builtinCands []string
	seen := map[string]bool{}
	for sc := s; sc != nil; sc = sc.parent {
		for k, sy := range sc.vars {
			if seen[k] || strings.HasPrefix(k, "__") {
				continue
			}
			seen[k] = true
			if sy != nil && sy.builtin {
				builtinCands = append(builtinCands, k)
			} else {
				userCands = append(userCands, k)
			}
		}
	}
	if h := didYouMean(name, userCands); h != "" {
		return h
	}
	return didYouMean(name, builtinCands)
}

// parseErrorLoc extracts (file, line, col, msg) from a standard Vanta error
// string "<file>:<line>:<col>: <msg>". Returns ok=false if not in that form.
func parseErrorLoc(errLine string) (file string, line, col int, msg string, ok bool) {
	idx := strings.Index(errLine, ": ")
	if idx < 0 {
		return "", 0, 0, errLine, false
	}
	loc := errLine[:idx]
	msg = errLine[idx+2:]
	// loc may be "file:line:col" or "line:col" (file may contain drive/colons)
	lastColon := strings.LastIndex(loc, ":")
	if lastColon < 0 {
		return "", 0, 0, errLine, false
	}
	c, err := strconv.Atoi(loc[lastColon+1:])
	if err != nil || c <= 0 {
		return "", 0, 0, errLine, false
	}
	rest := loc[:lastColon]
	prevColon := strings.LastIndex(rest, ":")
	if prevColon < 0 {
		l, err := strconv.Atoi(rest)
		if err != nil || l <= 0 {
			return "", 0, 0, errLine, false
		}
		return "", l, c, msg, true
	}
	l, err := strconv.Atoi(rest[prevColon+1:])
	if err != nil || l <= 0 {
		return "", 0, 0, errLine, false
	}
	file = rest[:prevColon]
	return file, l, c, msg, true
}

// FormatDiagnostic enhances a standard Vanta error line with a Rust/Elm-style
// source snippet and caret underline when source text is available.
// If source cannot be located, it returns errLine unchanged.
func FormatDiagnostic(errLine, src string) string {
	file, line, col, msg, ok := parseErrorLoc(errLine)
	if !ok {
		return errLine
	}
	if file != "" && file != "<stdin>" && file != "<repl>" && file != "<eval>" {
		// src is the program being run or checked; an error located in
		// another file (an imported module) shows that file's line.
		if b, err := os.ReadFile(file); err == nil && (src == "" || string(b) != src) {
			src = string(b)
		}
	}
	if src == "" {
		return errLine
	}
	lines := strings.Split(src, "\n")
	if line < 1 || line > len(lines) {
		return errLine
	}
	srcLine := strings.TrimRight(lines[line-1], "\r")
	numStr := strconv.Itoa(line)
	pad := strings.Repeat(" ", len(numStr))

	// Determine caret width: span the identifier/token starting at col-1
	caretPos := col - 1
	if caretPos < 0 {
		caretPos = 0
	}
	if caretPos > len(srcLine) {
		caretPos = len(srcLine)
	}
	caretLen := 1
	if caretPos < len(srcLine) {
		end := caretPos
		c0 := srcLine[end]
		if isIdentByte(c0) {
			for end < len(srcLine) && isIdentByte(srcLine[end]) {
				end++
			}
			caretLen = end - caretPos
		}
	}
	if caretLen < 1 {
		caretLen = 1
	}

	// Preserve leading tabs in pointer alignment
	var lead strings.Builder
	for i := 0; i < caretPos && i < len(srcLine); i++ {
		if srcLine[i] == '\t' {
			lead.WriteByte('\t')
		} else {
			lead.WriteByte(' ')
		}
	}
	for i := len(srcLine); i < caretPos; i++ {
		lead.WriteByte(' ')
	}

	locStr := fmt.Sprintf("%d:%d", line, col)
	if file != "" {
		locStr = fmt.Sprintf("%s:%d:%d", file, line, col)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", locStr, msg)
	fmt.Fprintf(&b, " %s |\n", pad)
	fmt.Fprintf(&b, " %s | %s\n", numStr, srcLine)
	fmt.Fprintf(&b, " %s | %s%s", pad, lead.String(), strings.Repeat("^", caretLen))
	return b.String()
}

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}
