// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func FormatDiagnostic(errLine, src string) string {
	file, line, col, msg, ok := ParseErrorLoc(errLine)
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
		if IsIdentByte(c0) {
			for end < len(srcLine) && IsIdentByte(srcLine[end]) {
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

func ParseErrorLoc(errLine string) (file string, line, col int, msg string, ok bool) {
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

func IsIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// ---------------------------------------------------------------------------
// Machine-readable diagnostics (`--json`): schema "vanta-diagnostics/1"
//
// `vanta check|build|test|run --json` emits exactly ONE JSON document to
// stderr (success summaries included); program stdout is never touched.
// Without --json the human FormatDiagnostic output is unchanged.
//
// Report shape (fields marked optional are omitted when empty):
//
//	{"schema":"vanta-diagnostics/1","command":"check|build|test|run",
//	 "status":"ok|error","diagnostics":[...],
//	 "fallback":{"attempted":["opt"],"used":"native","reason":"unsupported-feature","detail":"..."},
//	 "errorKind":"compile|unsupported-backend|toolchain|runtime",
//	 "backend":"opt|native|bytecode|vm|interp"}
//
// Each diagnostic: code, severity ("error"|"warning"), message (location
// prefix stripped), file, span, expected/actual types when the checker
// message carries them, related spans, proof (verifier bounds/contract
// facts), and edit (a safe machine-appliable replacement, presently only
// for did-you-mean undefined variables). Span byteOffset/byteEnd are byte
// offsets into the source file (columns are byte-based, as in the lexer);
// they are -1 when the source text is unavailable. endLine/endCol default
// to the token starting at line/col (identifier run, else one rune).
//
// Exit codes with --json (and for the opt paths generally):
//
//	0 ok, 1 compile/diagnostic error, 2 usage,
//	3 unsupported backend feature, 4 toolchain failure
//
// A compiled program's own exit code still passes through `run`.
// errorKind is omitted for usage failures (exit 2: the field's enum has
// no usage value). On a successful build after a backend fallback, the
// failed attempts appear as warning-severity diagnostics alongside the
// fallback object.
//
// Stable diagnostic codes (never renumbered; append only):
//
//	VANTA001 type mismatch        VANTA002 expected/got mismatch
//	VANTA003 arity mismatch       VANTA004 missing return
//	VANTA005 non-exhaustive match VANTA006 no field/method/member
//	VANTA007 invalid target/op    VANTA010 undefined variable
//	VANTA011 unknown type         VANTA012 immutable assignment
//	VANTA013 break/continue/return outside loop/function
//	VANTA020 static bounds violation (proof.kind=bounds)
//	VANTA021 static contract violation (proof.kind=contract)
//	VANTA030 parse error          VANTA040 borrow conflict
//	VANTA041 move/ownership       VANTA042 arena lifetime
//	VANTA050 unsafe-block gating  VANTA060 import/module error
//	VANTA070 runtime error        VANTA071 test failure
//	VANTA080 usage error          VANTA081 I/O error
//	VANTA090 unsupported backend feature
//	VANTA091 toolchain failure    VANTA092 permission denied (sandbox/manifest;
//	                              carries capability + path fields)
//	VANTA099 generic compile error
// ---------------------------------------------------------------------------

// diagSchemaID is the versioned schema identifier emitted with --json.
