// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// levenshtein computes the edit distance between two ASCII/UTF-8 strings.
const diagSchemaID = "vanta-diagnostics/1"

// Process exit codes for compiler interaction (see the table above).
const (
	exitOK          = 0
	exitCompile     = 1
	exitUsage       = 2
	exitUnsupported = 3
	exitToolchain   = 4
)

// errorKind classifies a compiler failure for --json errorKind fields and
// exit-code mapping. It is distinct from fallback reasons (see
// fallbackReasonForKind).
type errorKind string

const (
	errKindCompile     errorKind = "compile"
	errKindUnsupported errorKind = "unsupported-backend"
	errKindToolchain   errorKind = "toolchain"
	errKindRuntime     errorKind = "runtime"
)

// exitCodeForKind maps an error kind to a process exit code.
func exitCodeForKind(kind errorKind) int {
	switch kind {
	case errKindUnsupported:
		return exitUnsupported
	case errKindToolchain:
		return exitToolchain
	default: // compile, runtime, unknown
		return exitCompile
	}
}

// fallbackReasonForKind maps an error kind to the stable fallback reason
// vocabulary used in the `vanta: fallback <from>-><to> reason=...` line
// and the JSON fallback object.
func fallbackReasonForKind(kind errorKind) string {
	switch kind {
	case errKindUnsupported:
		return "unsupported-feature"
	case errKindToolchain:
		return "toolchain-missing"
	default:
		return "compile-error"
	}
}

// backendError tags an error with its classification as it threads
// through build/run/test. Error() is exactly the wrapped error's text, so
// existing string-based handling (including tests) is unaffected.
type backendError struct {
	kind errorKind
	err  error
}

func (e *backendError) Error() string { return e.err.Error() }
func (e *backendError) Unwrap() error { return e.err }

func wrapBackendError(kind errorKind, err error) error {
	if err == nil {
		return nil
	}
	return &backendError{kind: kind, err: err}
}

// classifyError returns the error kind for err: the tagged kind when err
// carries one (see wrapBackendError), otherwise a best-effort heuristic
// over the message text. Toolchain markers win first (a missing compiler
// or a failed C link is never a source error); the `--opt backend:` /
// `native backend:` prefixes emitted by the code generators' fail
// helpers mark unsupported-feature errors; everything else is a compile
// error (parse/checker/flattened-import failures).
func classifyError(err error) errorKind {
	if err == nil {
		return ""
	}
	var be *backendError
	if errors.As(err, &be) {
		return be.kind
	}
	return classifyErrorText(err.Error())
}

func classifyErrorText(msg string) errorKind {
	for _, m := range []string{
		"neither `clang` nor `cc` found", "`clang` nor `cc`",
		"not found in PATH", "`go` toolchain not found", "`ar` not found",
		"C compilation failed", "compilation failed:", "archive failed",
		"go build failed", "linker", "undefined symbol",
	} {
		if strings.Contains(msg, m) {
			return errKindToolchain
		}
	}
	if strings.Contains(msg, "internal compiler error") {
		return errKindCompile
	}
	for _, m := range []string{
		": --opt backend:", "not supported in --opt", "not yet supported in --opt",
		"not supported in --freestanding", ": native backend:",
		"(use --native)", "(use --fast)",
	} {
		if strings.Contains(msg, m) {
			return errKindUnsupported
		}
	}
	return errKindCompile
}

// jsonSpan is a source range. Line/Col are 1-based and byte-based (the
// lexer's convention); ByteOffset/ByteEnd are absolute byte offsets into
// the file text (-1 when the source was unavailable).
type jsonSpan struct {
	Line       int `json:"line"`
	Col        int `json:"col"`
	EndLine    int `json:"endLine"`
	EndCol     int `json:"endCol"`
	ByteOffset int `json:"byteOffset"`
	ByteEnd    int `json:"byteEnd"`
}

// jsonProof carries verifier facts: status is
// "proven"|"violated"|"unknown", kind "bounds"|"contract".
type jsonProof struct {
	Status string `json:"status"`
	Kind   string `json:"kind,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type jsonRelated struct {
	File    string    `json:"file,omitempty"`
	Span    *jsonSpan `json:"span,omitempty"`
	Message string    `json:"message"`
}

type jsonEdit struct {
	File        string    `json:"file,omitempty"`
	Span        *jsonSpan `json:"span"`
	Replacement string    `json:"replacement"`
}

// jsonDiagnostic is one entry of a report's diagnostics array. Optional
// fields are omitted when not applicable.
type jsonDiagnostic struct {
	Code     string        `json:"code"`
	Severity string        `json:"severity"`
	Message  string        `json:"message"`
	File     string        `json:"file,omitempty"`
	Span     *jsonSpan     `json:"span,omitempty"`
	Expected string        `json:"expected,omitempty"`
	Actual   string        `json:"actual,omitempty"`
	Related  []jsonRelated `json:"related,omitempty"`
	Proof    *jsonProof    `json:"proof,omitempty"`
	Edit     *jsonEdit     `json:"edit,omitempty"`
	// Capability/Path are set on VANTA092 permission-denied diagnostics:
	// the denied capability ("fs.read", "fs.write", "network",
	// "subprocess", "ffi", "time", "memory", "output") and, for the
	// filesystem capabilities, the offending path.
	Capability string `json:"capability,omitempty"`
	Path       string `json:"path,omitempty"`
}

// jsonFallback describes a backend fallback in build's default chain.
type jsonFallback struct {
	Attempted []string `json:"attempted"`
	Used      string   `json:"used"`
	Reason    string   `json:"reason"`
	Detail    string   `json:"detail,omitempty"`
}

// jsonReport is the single --json document emitted on stderr.
type jsonReport struct {
	Schema       string           `json:"schema"`
	Command      string           `json:"command"`
	Status       string           `json:"status"`
	Diagnostics  []jsonDiagnostic `json:"diagnostics"`
	Fallback     *jsonFallback    `json:"fallback,omitempty"`
	ErrorKind    errorKind        `json:"errorKind,omitempty"`
	Backend      string           `json:"backend,omitempty"`
	ProofSummary map[string]any   `json:"proofSummary,omitempty"`
}

func newJSONReport(command string, ok bool) jsonReport {
	st := "ok"
	if !ok {
		st = "error"
	}
	return jsonReport{Schema: diagSchemaID, Command: command, Status: st, Diagnostics: []jsonDiagnostic{}}
}

// writeJSONReport emits r as one compact JSON document followed by a
// newline.
func writeJSONReport(w io.Writer, r jsonReport) {
	if r.Diagnostics == nil {
		r.Diagnostics = []jsonDiagnostic{}
	}
	if b, err := json.Marshal(r); err == nil {
		w.Write(b)
		io.WriteString(w, "\n")
	}
}

// cliMode carries the --json/--backend/--no-fallback flags shared by
// check/build/test/run.
type cliMode struct {
	json       bool
	backend    string // explicit backend, "" = command default
	noFallback bool
	strict     bool
}

// backendFlagValue parses `--backend=<v>` / `--backend <v>` at args[i].
// Returns ok=false when args[i] is not a --backend flag.
func backendFlagValue(args []string, i int) (val string, next int, ok bool) {
	a := args[i]
	if a == "--backend" && i+1 < len(args) {
		return args[i+1], i + 2, true
	}
	if strings.HasPrefix(a, "--backend=") {
		return strings.TrimPrefix(a, "--backend="), i + 1, true
	}
	return "", i + 1, false
}

func validBackend(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// diagCodeForMessage centrally maps a checker/codegen message (location
// prefix already stripped) to its stable VANTA code. Rules are ordered:
// specific classes (proof violations, immutability, arity) win over the
// generic type-mismatch and expected/got rules they also match.
func diagCodeForMessage(msg string) string {
	switch {
	case strings.Contains(msg, "@verified"):
		// Before the static-violation rules: a @verified error may quote a
		// violated obligation's detail.
		return "VANTA022"
	case strings.Contains(msg, "static index out of bounds"),
		strings.Contains(msg, "static negative index out of bounds"):
		return "VANTA020"
	case strings.Contains(msg, "static contract violation"):
		return "VANTA021"
	case strings.Contains(msg, "immutable"), strings.Contains(msg, "cannot mutate"),
		strings.Contains(msg, "not declared `mut`"):
		return "VANTA012"
	case strings.Contains(msg, "outside a loop"), strings.Contains(msg, "outside a function"):
		return "VANTA013"
	case strings.Contains(msg, "argument(s)"), strings.Contains(msg, "takes no arguments"),
		strings.Contains(msg, "takes one argument"):
		return "VANTA003"
	case strings.Contains(msg, "missing return"):
		return "VANTA004"
	case strings.Contains(msg, "non-exhaustive match"):
		return "VANTA005"
	case strings.Contains(msg, "has no field"), strings.Contains(msg, "has no method"),
		strings.Contains(msg, "has no member"):
		return "VANTA006"
	case strings.Contains(msg, "undefined variable"):
		return "VANTA010"
	case strings.Contains(msg, "unknown type"), strings.Contains(msg, "has no type '"):
		return "VANTA011"
	case strings.Contains(msg, "use of moved value"), strings.Contains(msg, "moved value"):
		return "VANTA041"
	case strings.Contains(msg, "arena value after free"), strings.Contains(msg, "use after arena free"),
		strings.Contains(msg, "allocation from freed arena"),
		strings.Contains(msg, "arena value returned"), strings.Contains(msg, "arena value stored"),
		strings.Contains(msg, "arena value captured"), strings.Contains(msg, "arena value assigned"):
		return "VANTA042"
	case strings.Contains(msg, "cannot borrow"), strings.Contains(msg, "already borrowed"),
		strings.Contains(msg, "borrowed as mutable"), strings.Contains(msg, "borrowed as immutable"),
		strings.Contains(msg, "because it is already borrowed"), strings.Contains(msg, "as mutable because"):
		return "VANTA040"
	case strings.Contains(msg, "requires an unsafe block"):
		return "VANTA050"
	case strings.Contains(msg, "unknown module"):
		return "VANTA060"
	case strings.Contains(msg, "invalid assignment target"), strings.Contains(msg, "cannot call"),
		strings.Contains(msg, "cannot dereference"), strings.Contains(msg, "cannot index"),
		strings.Contains(msg, "is not callable"):
		return "VANTA007"
	case strings.Contains(msg, "type mismatch"), strings.Contains(msg, "cannot assign"):
		return "VANTA001"
	case strings.Contains(msg, "expected ") && strings.Contains(msg, ", got "):
		return "VANTA002"
	default:
		return "VANTA099"
	}
}

var (
	reCannotAssignOfType = regexp.MustCompile(`cannot assign (.+?) to '[^']*' of type (.+)$`)
	reCannotAssignParen  = regexp.MustCompile(`cannot assign (.+?) to '[^']*' \((.+)\)$`)
	reCannotAssignValue  = regexp.MustCompile(`cannot assign (.+?) to a value of (.+)$`)
	reCannotAssignThru   = regexp.MustCompile(`cannot assign (.+?) through `)
	reExpectedGot        = regexp.MustCompile(`expected (.+?)(?: value)?, got (.+)$`)
	reTypeUsedAs         = regexp.MustCompile(`type (.+?) cannot be used as (.+?) in --opt`)
	reUseAs              = regexp.MustCompile(`cannot use (.+?) as (.+?) in --opt`)
	reDidYouMean         = regexp.MustCompile(`did you mean '([^']+)'`)
	reUndefinedVar       = regexp.MustCompile(`undefined variable '([^']+)'`)
	reRelatedCall        = regexp.MustCompile(`in '[^']*' at ([^,\s\)]+), checked with the types of these arguments`)
)

// extractExpectedActual pulls expected/actual type names out of checker
// message text, best-effort. Returns "" for whichever side a pattern
// does not carry.
func extractExpectedActual(msg string) (expected, actual string) {
	trim := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), ".") }
	if m := reCannotAssignOfType.FindStringSubmatch(msg); m != nil {
		return trim(m[2]), trim(m[1])
	}
	if m := reCannotAssignParen.FindStringSubmatch(msg); m != nil {
		return trim(m[2]), trim(m[1])
	}
	if m := reCannotAssignValue.FindStringSubmatch(msg); m != nil {
		return trim(m[2]), trim(m[1])
	}
	if m := reTypeUsedAs.FindStringSubmatch(msg); m != nil {
		return trim(m[2]), trim(m[1])
	}
	if m := reUseAs.FindStringSubmatch(msg); m != nil {
		return trim(m[2]), trim(m[1])
	}
	if m := reExpectedGot.FindStringSubmatch(msg); m != nil {
		return trim(m[1]), trim(m[2])
	}
	if m := reCannotAssignThru.FindStringSubmatch(msg); m != nil {
		return "", trim(m[1])
	}
	return "", ""
}

// proofForMessage fills the proof field from verifier static-violation
// messages (bounds/contract). Other diagnostics omit proof.
func proofForMessage(msg string) *jsonProof {
	switch {
	case strings.Contains(msg, "static index out of bounds"),
		strings.Contains(msg, "static negative index out of bounds"):
		return &jsonProof{Status: "violated", Kind: "bounds", Detail: msg}
	case strings.Contains(msg, "static contract violation"):
		return &jsonProof{Status: "violated", Kind: "contract", Detail: msg}
	}
	return nil
}

// byteOffsetForLineCol converts a 1-based byte line/col to an absolute
// byte offset in src. ok=false when the position is outside src.
func byteOffsetForLineCol(src string, line, col int) (int, bool) {
	if line < 1 || col < 1 {
		return 0, false
	}
	start := 0
	for l := 1; l < line; l++ {
		idx := strings.IndexByte(src[start:], '\n')
		if idx < 0 {
			return 0, false
		}
		start += idx + 1
	}
	end := strings.IndexByte(src[start:], '\n')
	lineEnd := len(src)
	if end >= 0 {
		lineEnd = start + end
	}
	off := start + col - 1
	if off > lineEnd {
		return 0, false
	}
	return off, true
}

// jsonSpanFor builds a span for (line,col), computing byte offsets from
// src and defaulting the end to the token at that position (identifier
// run, else one rune) unless an explicit end is given.
func jsonSpanFor(line, col, endLine, endCol int, src string) *jsonSpan {
	if line <= 0 {
		return nil
	}
	sp := &jsonSpan{Line: line, Col: col, EndLine: line, EndCol: col + 1, ByteOffset: -1, ByteEnd: -1}
	if src == "" || col <= 0 {
		if endLine > 0 && endCol > col && endLine == line {
			sp.EndCol = endCol
		}
		return sp
	}
	off, ok := byteOffsetForLineCol(src, line, col)
	if !ok {
		return sp
	}
	sp.ByteOffset = off
	if endLine == line && endCol > col {
		sp.EndCol = endCol
		sp.ByteEnd = off + (endCol - col)
		return sp
	}
	length := 1
	if off < len(src) {
		if isIdentByte(src[off]) {
			end := off
			for end < len(src) && isIdentByte(src[end]) {
				end++
			}
			length = end - off
		} else if _, size := utf8.DecodeRuneInString(src[off:]); size > 0 {
			length = size
		}
	}
	sp.EndCol = col + length
	sp.ByteEnd = off + length
	return sp
}

// resolveDiagSrc picks the source text a diagnostic in file should be
// spanned against: the primary source when file matches it (or is a
// pseudo-file), else the file on disk when readable (imported modules).
func resolveDiagSrc(file, src, srcFile string) string {
	if file == "" || file == srcFile || file == "<eval>" || file == "<stdin>" || file == "<repl>" {
		return src
	}
	if b, err := os.ReadFile(file); err == nil {
		return string(b)
	}
	return src
}

// makeJSONDiag converts one standard error line ("file:line:col: msg"
// or a bare message) into a structured diagnostic. forcedCode, when
// non-empty, overrides the message-based code (parse errors use
// VANTA030).
func makeJSONDiag(errLine, src, srcFile, forcedCode string) jsonDiagnostic {
	file, line, col, msg, ok := parseErrorLoc(errLine)
	if !ok {
		file, line, col, msg = "", 0, 0, errLine
	}
	d := jsonDiagnostic{Severity: "error", Message: msg}
	if file != "" {
		d.File = file
	}
	effSrc := resolveDiagSrc(file, src, srcFile)
	if line > 0 {
		d.Span = jsonSpanFor(line, col, 0, 0, effSrc)
	}
	d.Code = forcedCode
	if d.Code == "" {
		d.Code = diagCodeForMessage(msg)
	}
	d.Expected, d.Actual = extractExpectedActual(msg)
	d.Proof = proofForMessage(msg)
	// Related: "(in 'f' at file:line:col, checked with the types of
	// these arguments)" nested call-site references.
	if m := reRelatedCall.FindStringSubmatch(msg); m != nil {
		if rf, rl, rc, rok := parseLocOnly(m[1]); rok {
			rel := jsonRelated{File: rf, Message: "definition checked with the types of these arguments"}
			rel.Span = jsonSpanFor(rl, rc, 0, 0, resolveDiagSrc(rf, src, srcFile))
			d.Related = append(d.Related, rel)
		}
	}
	// Edit: a did-you-mean undefined variable whose span token is
	// exactly the misspelled name can be replaced mechanically.
	if d.Span != nil && effSrc != "" {
		if um := reUndefinedVar.FindStringSubmatch(msg); um != nil {
			if dm := reDidYouMean.FindStringSubmatch(msg); dm != nil {
				off := d.Span.ByteOffset
				if off >= 0 && off+len(um[1]) <= len(effSrc) && effSrc[off:off+len(um[1])] == um[1] {
					d.Edit = &jsonEdit{File: file, Span: d.Span, Replacement: dm[1]}
				}
			}
		}
	}
	return d
}

// parseLocOnly parses "file:line:col" (or "line:col").
func parseLocOnly(loc string) (file string, line, col int, ok bool) {
	last := strings.LastIndex(loc, ":")
	if last < 0 {
		return "", 0, 0, false
	}
	c, err := strconv.Atoi(loc[last+1:])
	if err != nil || c <= 0 {
		return "", 0, 0, false
	}
	rest := loc[:last]
	prev := strings.LastIndex(rest, ":")
	if prev < 0 {
		l, err := strconv.Atoi(rest)
		if err != nil || l <= 0 {
			return "", 0, 0, false
		}
		return "", l, c, true
	}
	l, err := strconv.Atoi(rest[prev+1:])
	if err != nil || l <= 0 {
		return "", 0, 0, false
	}
	return rest[:prev], l, c, true
}

// diagsFromCheckerErrs converts checker error strings to diagnostics.
func diagsFromCheckerErrs(errs []string, src, file string) []jsonDiagnostic {
	out := make([]jsonDiagnostic, 0, len(errs))
	for _, e := range errs {
		out = append(out, makeJSONDiag(e, src, file, ""))
	}
	return out
}

// diagsFromError converts an error from a compiler stage to diagnostics:
// one per line for compile/unsupported errors, a single VANTA091 entry
// carrying the full output for toolchain failures (compiler/linker
// spew is multi-line and span-less).
func diagsFromError(err error, src, file string) []jsonDiagnostic {
	if err == nil {
		return nil
	}
	kind := classifyError(err)
	msg := strings.TrimSpace(err.Error())
	if kind == errKindToolchain {
		return []jsonDiagnostic{{Code: "VANTA091", Severity: "error", Message: msg}}
	}
	var out []jsonDiagnostic
	for _, ln := range strings.Split(msg, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		d := makeJSONDiag(ln, src, file, "")
		if kind == errKindUnsupported && d.Code == "VANTA099" {
			d.Code = "VANTA090"
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		out = append(out, jsonDiagnostic{Code: "VANTA099", Severity: "error", Message: msg})
	}
	return out
}

// usageDiag / ioDiag build the fixed-shape diagnostics for argument and
// I/O failures.
func usageDiag(msg string) jsonDiagnostic {
	return jsonDiagnostic{Code: "VANTA080", Severity: "error", Message: msg}
}

func ioDiag(msg string) jsonDiagnostic {
	return jsonDiagnostic{Code: "VANTA081", Severity: "error", Message: msg}
}

// firstDiagMessage returns the message of the first diagnostic, or "".
func firstDiagMessage(diags []jsonDiagnostic) string {
	if len(diags) > 0 {
		return diags[0].Message
	}
	return ""
}
