// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestDocgenGeneratedFilesCurrent is the generate-and-diff guard: the
// committed docs/stdlib.json, docs/diagnostics.json,
// docs/capabilities.json and docs/examples.jsonl must byte-match the
// generator (run `vanta docgen` to refresh).
func TestDocgenGeneratedFilesCurrent(t *testing.T) {
	for name, gen := range map[string]func() ([]byte, error){
		"stdlib.json":       generateStdlibJSON,
		"diagnostics.json":  generateDiagnosticsJSON,
		"capabilities.json": generateCapabilitiesJSON,
		"examples.jsonl":    generateExamplesJSONL,
	} {
		want, err := gen()
		if err != nil {
			t.Fatalf("%s: generate: %v", name, err)
		}
		got, err := os.ReadFile("docs/" + name)
		if err != nil {
			t.Fatalf("%s: read: %v (run: vanta docgen)", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("docs/%s is stale; run `vanta docgen` to regenerate", name)
		}
	}
}

func loadStdlibRecords(t *testing.T) []stdlibRecord {
	t.Helper()
	b, err := os.ReadFile("docs/stdlib.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc stdlibDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Records
}

// TestStdlibRecordsCoverRegistries asserts the generated records cover
// every checker registry entry: builtinCheckSigs globals,
// stdlibModuleType members, and builtinMemberNames methods for every
// receiver kind in checker.go's switch.
func TestStdlibRecordsCoverRegistries(t *testing.T) {
	recs := loadStdlibRecords(t)
	byQualified := map[string]bool{}
	byName := map[string]bool{}
	for _, r := range recs {
		byQualified[r.Qualified] = true
		byName[r.Name] = true
	}
	for name := range builtinCheckSigs {
		if !byQualified[name] {
			t.Errorf("builtinCheckSigs %q missing from docs/stdlib.json", name)
		}
	}
	for mod := range stdlibNames {
		for member := range stdlibModuleType(mod).Members {
			if q := mod + "." + member; !byQualified[q] {
				t.Errorf("stdlibModuleType member %q missing from docs/stdlib.json", q)
			}
		}
	}
	for _, kind := range methodReceiverKinds {
		for _, m := range builtinMemberNames(kind) {
			if q := kind + "." + m; !byQualified[q] {
				t.Errorf("builtinMemberNames(%q) %q missing from docs/stdlib.json", kind, q)
			}
		}
	}
	// The receiver-kind list in docgen.go must match checker.go's switch.
	src, err := os.ReadFile("compiler/checker.go")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(src), "func BuiltinMemberNames")
	if start < 0 {
		t.Fatal("BuiltinMemberNames not found in compiler/checker.go")
	}
	body := string(src)[start:]
	if end := strings.Index(body, "\nfunc "); end > 0 {
		body = body[:end]
	}
	var kinds []string
	for _, cm := range regexp.MustCompile(`case ([^:]+):`).FindAllStringSubmatch(body, -1) {
		for _, m := range regexp.MustCompile(`"([a-z0-9-]+)"`).FindAllStringSubmatch(cm[1], -1) {
			kinds = append(kinds, m[1])
		}
	}
	// bigint/decimal/base kinds share a case in checker.go ("bigint", "decimal").
	want := append([]string{}, methodReceiverKinds...)
	sort.Strings(want)
	sort.Strings(kinds)
	if strings.Join(want, ",") != strings.Join(kinds, ",") {
		t.Errorf("methodReceiverKinds drifted from checker.go builtinMemberNames: docgen=%v checker=%v", want, kinds)
	}
}

// TestStdlibCoversAPIMD asserts every stdlib name documented in
// docs/api.md (Globals table + Methods/Modules call spans, before the
// Official packages section) appears in docs/stdlib.json.
func TestStdlibCoversAPIMD(t *testing.T) {
	recs := loadStdlibRecords(t)
	byQ := map[string]bool{}
	byName := map[string]bool{}
	byModuleMember := map[string]bool{}
	for _, r := range recs {
		byQ[r.Qualified] = true
		byName[r.Name] = true
		if r.Module != "" {
			byModuleMember[r.Name] = true
		}
	}
	raw, err := os.ReadFile("docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	api := string(raw)
	if i := strings.Index(api, "## Official packages"); i >= 0 {
		api = api[:i]
	}
	spanRe := regexp.MustCompile("`([^`]+)`")
	// 1. Globals table first-column names.
	globStart := strings.Index(api, "## Globals")
	globEnd := strings.Index(api, "## Methods")
	if globStart < 0 || globEnd < 0 || globEnd < globStart {
		t.Fatal("api.md Globals/Methods sections not found")
	}
	for _, line := range strings.Split(api[globStart:globEnd], "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		for _, sp := range spanRe.FindAllStringSubmatch(cells[1], -1) {
			// A span may name several globals: `wrapping_add/sub/mul`.
			for _, name := range strings.Split(sp[1], "/") {
				name = strings.TrimSpace(name)
				if name == "" || strings.HasPrefix(name, "-") {
					continue
				}
				if !byName[name] {
					t.Errorf("docs/api.md Globals name %q missing from docs/stdlib.json", name)
				}
			}
		}
	}
	// 2. Call spans in Methods + Modules: `name(...)` or `mod.name(...)`
	// (or `recv.name(...)`, resolved by method name).
	rest := api[strings.Index(api, "## Methods"):]
	chainRe := regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)\(`)
	// `fn` appears only as function-type syntax (fn(int) -> int);
	// `typeof` is a negated mention (checker rejects it); `handler`
	// in `handler(req) -> ...` is http.listen's handler parameter,
	// not a stdlib function. None of the three is API surface.
	allow := map[string]bool{"fn": true, "typeof": true, "handler": true}
	for _, sp := range spanRe.FindAllStringSubmatch(rest, -1) {
		m := chainRe.FindStringSubmatch(strings.TrimSpace(sp[1]))
		if m == nil {
			continue
		}
		chain := m[1]
		parts := strings.Split(chain, ".")
		last := parts[len(parts)-1]
		if allow[last] || allow[chain] {
			continue
		}
		if len(parts) >= 2 && stdlibNames[parts[0]] {
			if !byQ[parts[0]+"."+parts[1]] {
				t.Errorf("docs/api.md module call %q missing from docs/stdlib.json", chain)
			}
			continue
		}
		if byName[last] || byModuleMember[last] {
			continue
		}
		t.Errorf("docs/api.md call %q (last %q) missing from docs/stdlib.json", chain, last)
	}
}

// TestDiagnosticsCatalogMatchesDiagGo asserts docs/diagnostics.json
// codes equal the VANTA codes in diag.go, and the fixable set matches
// fix.go's machine-applicable classes.
func TestDiagnosticsCatalogMatchesDiagGo(t *testing.T) {
	b, err := os.ReadFile("docs/diagnostics.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc diagDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]diagRecord{}
	for _, r := range doc.Records {
		got[r.Code] = r
		if r.Title == "" || r.Category == "" {
			t.Errorf("diagnostic %s missing title/category", r.Code)
		}
	}
	// Codes are emitted from diag.go (classifier) and the run/test
	// paths in main.go/test_runner.go (VANTA070 runtime, VANTA071 test).
	src := ""
	for _, f := range []string{"diag.go", "main.go", "test_runner.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src += string(b)
	}
	want := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bVANTA\d{3}\b`).FindAllString(src, -1) {
		want[m] = true
	}
	for code := range want {
		if _, ok := got[code]; !ok {
			t.Errorf("diag.go code %s missing from docs/diagnostics.json", code)
		}
	}
	for code := range got {
		if !want[code] {
			t.Errorf("docs/diagnostics.json code %s not in diag.go", code)
		}
	}
	// fix.go machine-applicable patches: did-you-mean renames
	// (VANTA010 undefined variable, VANTA006 no-method/member) and
	// immutable -> `let mut` insertion (VANTA012).
	fixSrc, err := os.ReadFile("fix.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"fixRenameRe", "fixEnumMethRe", "fixImmutableRe", "machine-applicable"} {
		if !strings.Contains(string(fixSrc), marker) {
			t.Fatalf("fix.go marker %q gone; re-audit fixable diagnostics", marker)
		}
	}
	wantFixable := map[string]bool{"VANTA006": true, "VANTA010": true, "VANTA012": true}
	for code, r := range got {
		if r.Fixable != wantFixable[code] {
			t.Errorf("%s fixable=%v, want %v (see fix.go)", code, r.Fixable, wantFixable[code])
		}
	}
}

// TestCapabilitiesMatchMatrixMD cross-checks docs/capabilities.json
// against every cell of docs/capability-matrix.md.
func TestCapabilitiesMatchMatrixMD(t *testing.T) {
	b, err := os.ReadFile("docs/capabilities.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc capabilitiesDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	norm := func(s string) string {
		s = strings.ReplaceAll(s, "`", "")
		s = strings.ReplaceAll(s, "*", "")
		return strings.Join(strings.Fields(s), " ")
	}
	got := map[string]capabilityRecord{}
	for _, r := range doc.Records {
		got[norm(r.Feature)] = r
	}
	raw, err := os.ReadFile("docs/capability-matrix.md")
	if err != nil {
		t.Fatal(err)
	}
	statusOf := func(cell string) string {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			return "?"
		}
		switch []rune(cell)[0] {
		case '✅':
			return capSupported
		case '❌':
			return capUnsupported
		case '◐':
			return capPartial
		case '—':
			return capNA
		default:
			return capUnverified
		}
	}
	cols := []string{"interp", "vm", "native", "opt", "freestanding"}
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		tline := strings.TrimSpace(line)
		if !strings.HasPrefix(tline, "|") || strings.Contains(tline, "Feature") || strings.Contains(tline, "---") {
			continue
		}
		cells := strings.Split(tline, "|")
		// ["", feature, interp, vm, native, opt, freestanding, ""]
		if len(cells) < 8 {
			continue
		}
		feat := norm(cells[1])
		rec, ok := got[feat]
		if !ok {
			t.Errorf("capability-matrix feature %q missing from docs/capabilities.json", feat)
			continue
		}
		seen++
		for i, col := range cols {
			want := statusOf(cells[2+i])
			if rec.Support[col] != want {
				t.Errorf("%s [%s]: capabilities.json=%q matrix=%q", feat, col, rec.Support[col], want)
			}
		}
	}
	if seen != len(doc.Records) {
		t.Errorf("matrix rows parsed=%d capabilities records=%d", seen, len(doc.Records))
	}
}

// TestExamplesJSONLValid validates every docs/examples.jsonl snippet:
// each must parse + check cleanly; runnable ones must execute on the
// VM and the interpreter.
func TestExamplesJSONLValid(t *testing.T) {
	b, err := os.ReadFile("docs/examples.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		n++
		var rec exampleRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("examples.jsonl line %d: %v", n, err)
		}
		if ids[rec.ID] {
			t.Errorf("duplicate example id %q", rec.ID)
		}
		ids[rec.ID] = true
		if errs := checkSrc(rec.Code); len(errs) > 0 {
			t.Errorf("example %s (%s): checker errors: %v", rec.ID, rec.Source, errs)
			continue
		}
		if rec.Runnable {
			if out, rerr := runVMSrc(rec.Code, "."); rerr != nil {
				t.Errorf("example %s: VM run: %v (out=%.200q)", rec.ID, rerr, out)
			}
			if out, rerr := runInterpSrc(rec.Code, "."); rerr != nil {
				t.Errorf("example %s: interp run: %v (out=%.200q)", rec.ID, rerr, out)
			}
		}
	}
	if n == 0 {
		t.Fatal("examples.jsonl is empty")
	}
	// Every stdlib exampleRef (when set) must resolve to a snippet id.
	for _, r := range generateStdlibRecords() {
		if r.ExampleRef != "" && !ids[r.ExampleRef] {
			t.Errorf("stdlib record %s exampleRef %q has no examples.jsonl entry", r.Qualified, r.ExampleRef)
		}
	}
}

// TestGrammarMatchesLexer is the grammar drift guard: keyword and
// operator productions in docs/grammar.ebnf must match lexer.go's
// keyword table and operator literals, and every token-kind name in
// lexer.go must appear in the grammar.
func TestGrammarMatchesLexer(t *testing.T) {
	gram, err := os.ReadFile("docs/grammar.ebnf")
	if err != nil {
		t.Fatal(err)
	}
	g := string(gram)
	lexSrc, err := os.ReadFile("compiler/lexer.go")
	if err != nil {
		t.Fatal(err)
	}
	lex := string(lexSrc)

	quotedIn := func(prod string) map[string]bool {
		loc := regexp.MustCompile(`(?m)^` + prod + `\s*=`).FindStringIndex(g)
		if loc == nil {
			t.Fatalf("grammar production %q not found", prod)
		}
		body := g[loc[0]:]
		// End the production at the first ';' outside a quoted literal
		// (the operator production itself contains ";").
		inQ := false
		for i := 0; i < len(body); i++ {
			switch body[i] {
			case '"':
				inQ = !inQ
			case ';':
				if !inQ {
					body = body[:i]
					i = len(body)
				}
			}
		}
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(body, -1) {
			out[m[1]] = true
		}
		return out
	}

	kw := quotedIn("keyword")
	if len(kw) != len(keywords) {
		t.Errorf("grammar keyword count %d != lexer keywords %d", len(kw), len(keywords))
	}
	for k := range keywords {
		if !kw[k] {
			t.Errorf("lexer keyword %q missing from grammar keyword production", k)
		}
	}
	for k := range kw {
		if _, ok := keywords[k]; !ok {
			t.Errorf("grammar keyword %q not in lexer keywords table", k)
		}
	}

	ops := quotedIn("operator")
	wantOps := map[string]bool{}
	for _, m := range regexp.MustCompile(`mk\(T_[A-Z_0-9]+,\s*"((?:[^"\\]|\\.)*)"\)`).FindAllStringSubmatch(lex, -1) {
		wantOps[m[1]] = true
	}
	for op := range wantOps {
		if !ops[op] {
			t.Errorf("lexer operator %q missing from grammar operator production", op)
		}
	}
	for op := range ops {
		if !wantOps[op] {
			t.Errorf("grammar operator %q not produced by lexer.go", op)
		}
	}

	// Every TokenKind constant name must appear in the grammar.
	ci := strings.Index(lex, "const (")
	if ci < 0 {
		t.Fatal("token const block not found in lexer.go")
	}
	block := lex[ci:]
	if j := strings.Index(block, "\n)"); j >= 0 {
		block = block[:j]
	}
	for _, m := range regexp.MustCompile(`\b(T_[A-Z_0-9]+)\b`).FindAllStringSubmatch(block, -1) {
		if !strings.Contains(g, m[1]) {
			t.Errorf("token kind %s missing from grammar", m[1])
		}
	}

	// Major parser.go productions must be present by name.
	for _, prod := range []string{
		"program", "statement", "letStmt", "fnDecl", "externDecl",
		"structDecl", "enumDecl", "interfaceDecl", "implDecl", "importDecl",
		"typeExpr", "expression", "assignmentExpr", "pipeExpr", "unaryExpr",
		"powExpr", "postfixExpr", "primaryExpr", "pattern", "matchArm",
		"listOrComprehension", "dictLiteral", "fnExpr", "ifExpr", "matchExpr",
	} {
		if !regexp.MustCompile(`(?m)^` + prod + `\s*=`).MatchString(g) {
			t.Errorf("grammar production %q missing", prod)
		}
	}
}
