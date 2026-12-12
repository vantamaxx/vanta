// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import "strings"

func DidYouMeanScope(name string, s *scope) string {
	var userCands, builtinCands []string
	seen := map[string]bool{}
	for sc := s; sc != nil; sc = sc.parent {
		for k, sy := range sc.vars {
			if seen[k] || strings.HasPrefix(k, "__") {
				continue
			}
			seen[k] = true
			if sy != nil && sy.Builtin {
				builtinCands = append(builtinCands, k)
			} else {
				userCands = append(userCands, k)
			}
		}
	}
	if h := DidYouMean(name, userCands); h != "" {
		return h
	}
	return DidYouMean(name, builtinCands)
}

// parseErrorLoc extracts (file, line, col, msg) from a standard Vanta error
// string "<file>:<line>:<col>: <msg>". Returns ok=false if not in that form.

func DidYouMean(name string, candidates []string) string {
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
		d := Levenshtein(lowerName, strings.ToLower(cand))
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

func Levenshtein(a, b string) int {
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
