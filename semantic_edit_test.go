// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustParseCheck(t *testing.T, src, file string) {
	t.Helper()
	prog, err := ParseSource(src, file)
	if err != nil {
		t.Fatalf("test source does not parse: %v\n%s", err, src)
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		t.Fatalf("test source does not check: %v\n%s", errs, src)
	}
}

func applyDoc(t *testing.T, doc *editPatchDoc, src string) string {
	t.Helper()
	out, err := applyEditDoc(doc, src)
	if err != nil {
		t.Fatalf("applyEditDoc: %v", err)
	}
	return out
}

func TestRenameTopLevelFnAcrossCalls(t *testing.T) {
	src := `fn double(n: int) -> int { return n * 2 }
fn quad(n: int) -> int { return double(double(n)) }
let answer = quad(21)
`
	mustParseCheck(t, src, "t.vt")
	doc, patched, err := buildRenamePatch(src, "t.vt", "double", "twice", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Occurrences != 3 {
		t.Fatalf("occurrences = %d, want 3 (decl + 2 calls); edits=%v", doc.Occurrences, doc.Edits)
	}
	if got := applyDoc(t, doc, src); got != patched {
		t.Fatalf("applyEditDoc mismatch:\n%s\nvs\n%s", got, patched)
	}
	if !strings.Contains(patched, "fn twice(") || strings.Contains(patched, "double") {
		t.Fatalf("patched source wrong:\n%s", patched)
	}
	mustParseCheck(t, patched, "t.vt")
}

func TestRenameShadowingTopLevelFn(t *testing.T) {
	src := `fn helper(x: int) -> int {
    return x + 1
}
fn demo() -> int {
    let helper = 5
    let a = helper + 1
    return a
}
let total = helper(41)
`
	mustParseCheck(t, src, "t.vt")
	doc, patched, err := buildRenamePatch(src, "t.vt", "helper", "boost", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Occurrences != 2 {
		t.Fatalf("occurrences = %d, want 2 (decl + top-level call)", doc.Occurrences)
	}
	if len(doc.Alternatives) != 1 {
		t.Fatalf("alternatives = %v, want the shadowed local", doc.Alternatives)
	}
	// The shadowed local and its reference are untouched.
	for _, want := range []string{"let helper = 5", "let a = helper + 1", "fn boost(", "boost(41)"} {
		if !strings.Contains(patched, want) {
			t.Errorf("patched missing %q:\n%s", want, patched)
		}
	}
	if strings.Count(patched, "helper") != 2 {
		t.Errorf("patched still mentions helper %d times, want exactly the 2 shadow occurrences:\n%s", strings.Count(patched, "helper"), patched)
	}
	mustParseCheck(t, patched, "t.vt")
}

func TestRenameShadowingLocal(t *testing.T) {
	src := `fn calc(n: int) -> int {
    let x = n * 2
    if true {
        let x = 100
        print(x)
    }
    return x + n
}
let r = calc(3)
`
	mustParseCheck(t, src, "t.vt")
	doc, patched, err := buildRenamePatch(src, "t.vt", "x", "z", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Occurrences != 2 {
		t.Fatalf("occurrences = %d, want 2 (outer decl + return ref)", doc.Occurrences)
	}
	for _, want := range []string{"let z = n * 2", "return z + n", "let x = 100", "print(x)"} {
		if !strings.Contains(patched, want) {
			t.Errorf("patched missing %q:\n%s", want, patched)
		}
	}
	mustParseCheck(t, patched, "t.vt")

	// --at selects the shadow itself.
	alt, patched2, err := buildRenamePatch(src, "t.vt", "x", "w", 4, 13)
	if err != nil {
		t.Fatal(err)
	}
	if alt.Occurrences != 2 || !strings.Contains(patched2, "let w = 100") || !strings.Contains(patched2, "print(w)") || !strings.Contains(patched2, "let x = n * 2") {
		t.Fatalf("--at rename wrong (occ=%d):\n%s", alt.Occurrences, patched2)
	}
	mustParseCheck(t, patched2, "t.vt")
}

func TestRenameParamAndAssignTarget(t *testing.T) {
	src := `fn inc(count: int) -> int {
    let y = count + 1
    return y + count
}
fn bump() -> int {
    let mut total = 0
    total = total + 5
    total += 2
    return total
}
let v = inc(1) + bump()
`
	mustParseCheck(t, src, "t.vt")
	_, patched, err := buildRenamePatch(src, "t.vt", "count", "n", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patched, "fn inc(n: int)") || !strings.Contains(patched, "let y = n + 1") || !strings.Contains(patched, "return y + n") {
		t.Fatalf("param rename wrong:\n%s", patched)
	}
	doc, patched2, err := buildRenamePatch(src, "t.vt", "total", "sum", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Occurrences != 5 {
		t.Fatalf("occurrences = %d, want 5 (decl, assign target+value, += target, return)", doc.Occurrences)
	}
	mustParseCheck(t, patched2, "t.vt")
}

func TestRenameStructType(t *testing.T) {
	src := `struct Vec { x: float, y: float }
impl Vec {
    fn scale(self, k: float) -> Vec { return Vec(x: self.x * k, y: self.y * k) }
}
let v = Vec(x: 3.0, y: 4.0)
let w = v.scale(2.0)
`
	mustParseCheck(t, src, "t.vt")
	doc, patched, err := buildRenamePatch(src, "t.vt", "Vec", "Vector", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// decl + impl header + -> Vec return type + 2 constructions.
	if doc.Occurrences != 5 {
		t.Fatalf("occurrences = %d, want 5:\n%s", doc.Occurrences, patched)
	}
	for _, want := range []string{"struct Vector", "impl Vector", "-> Vector", "Vector(x:"} {
		if !strings.Contains(patched, want) {
			t.Errorf("patched missing %q:\n%s", want, patched)
		}
	}
	mustParseCheck(t, patched, "t.vt")
}

func TestRenameHashGuardAndErrors(t *testing.T) {
	src := "fn f() -> int { return 1 }\nlet v = f()\n"
	mustParseCheck(t, src, "t.vt")
	doc, _, err := buildRenamePatch(src, "t.vt", "f", "g", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// File changed since the patch was computed: refuse.
	if _, err := applyEditDoc(doc, src+"// comment\n"); err == nil {
		t.Fatal("applyEditDoc accepted a changed base file")
	}
	// Tampered patch: result hash catches it.
	tampered := *doc
	tampered.Edits = append([]semEdit(nil), doc.Edits...)
	tampered.Edits[0].Replacement = "h"
	if _, err := applyEditDoc(&tampered, src); err == nil {
		t.Fatal("applyEditDoc accepted a tampered patch")
	}
	// Wrong schema.
	bad := *doc
	bad.Schema = "nope/9"
	if _, err := applyEditDoc(&bad, src); err == nil {
		t.Fatal("applyEditDoc accepted a foreign schema")
	}

	cases := []struct {
		name       string
		old, new   string
		wantSubstr string
	}{
		{"missing decl", "nope", "g", "no declaration"},
		{"builtin", "print", "g", "no declaration"},
		{"keyword new", "f", "return", "not a valid identifier"},
		{"bad ident new", "f", "9x", "not a valid identifier"},
		{"same name", "f", "f", "same"},
	}
	for _, tc := range cases {
		if _, _, err := buildRenamePatch(src, "t.vt", tc.old, tc.new, 0, 0); err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
			t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.wantSubstr)
		}
	}
	// Same-scope collision: renaming a param onto its sibling param.
	src2 := "fn g(a: int, b: int) -> int { return a + b }\nlet v = g(1, 2)\n"
	mustParseCheck(t, src2, "t.vt")
	if _, _, err := buildRenamePatch(src2, "t.vt", "a", "b", 0, 0); err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Fatalf("collision: err = %v", err)
	}
	// Unparseable / unchecked input is refused.
	if _, _, err := buildRenamePatch("fn f( {", "t.vt", "f", "g", 0, 0); err == nil {
		t.Fatal("rename of unparseable source accepted")
	}
	if _, _, err := buildRenamePatch("let v = undefined_name + 1\n", "t.vt", "v", "u", 0, 0); err == nil {
		t.Fatal("rename in unchecked source accepted")
	}
}

func TestReplaceFnKeepsSignature(t *testing.T) {
	src := `fn greet(name: string) -> string {
    return "hi " + name
}
let g = greet("bob")
`
	mustParseCheck(t, src, "t.vt")
	prog, _ := ParseSource(src, "t.vt")
	var orig *FnDecl
	for _, st := range prog {
		if d, ok := st.(*FnDecl); ok {
			orig = d
		}
	}

	// Bare statements body.
	doc, patched, err := buildReplaceFnPatch(src, "t.vt", "greet", "return \"hello \" + name + \"!\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := applyDoc(t, doc, src); got != patched {
		t.Fatal("applyEditDoc mismatch")
	}
	mustParseCheck(t, patched, "t.vt")
	if !strings.HasPrefix(patched, "fn greet(name: string) -> string {") {
		t.Fatalf("signature text not preserved:\n%s", patched)
	}
	prog2, _ := ParseSource(patched, "t.vt")
	for _, st := range prog2 {
		if d, ok := st.(*FnDecl); ok && fnSignatureKey(d) != fnSignatureKey(orig) {
			t.Fatalf("signature changed: %q vs %q", fnSignatureKey(d), fnSignatureKey(orig))
		}
	}

	// Braced block body.
	if _, patched2, err := buildReplaceFnPatch(src, "t.vt", "greet", "{\n    return \"hey \" + name\n}\n"); err != nil {
		t.Fatalf("braced body: %v", err)
	} else {
		mustParseCheck(t, patched2, "t.vt")
		if !strings.Contains(patched2, "\"hey \"") {
			t.Fatalf("braced body not applied:\n%s", patched2)
		}
	}

	// Arrow-bodied function.
	srcArrow := "fn inc(x: int) -> int => x + 1\nlet v = inc(1)\n"
	mustParseCheck(t, srcArrow, "t.vt")
	if _, patched3, err := buildReplaceFnPatch(srcArrow, "t.vt", "inc", "{ return x + 2 }\n"); err != nil {
		t.Fatalf("arrow body: %v", err)
	} else {
		mustParseCheck(t, patched3, "t.vt")
		if !strings.HasPrefix(patched3, "fn inc(x: int) -> int") || !strings.Contains(patched3, "x + 2") {
			t.Fatalf("arrow replacement wrong:\n%s", patched3)
		}
	}

	// Breaking replacement body and unknown function are refused.
	if _, _, err := buildReplaceFnPatch(src, "t.vt", "greet", "return undefined_thing\n"); err == nil {
		t.Fatal("replace-fn accepted a body that does not check")
	}
	if _, _, err := buildReplaceFnPatch(src, "t.vt", "nope", "return 1\n"); err == nil {
		t.Fatal("replace-fn accepted an unknown function")
	}
}

func TestAddImportIdempotent(t *testing.T) {
	src := "import \"json\"\nlet x = 1\n"
	doc, patched, err := buildAddImportPatch(src, "t.vt", "math")
	if err != nil {
		t.Fatal(err)
	}
	if patched != "import \"json\"\nimport \"math\"\nlet x = 1\n" {
		t.Fatalf("patched = %q", patched)
	}
	if got := applyDoc(t, doc, src); got != patched {
		t.Fatal("applyEditDoc mismatch")
	}
	// Second application is a no-op.
	doc2, patched2, err := buildAddImportPatch(patched, "t.vt", "math")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc2.Edits) != 0 || patched2 != patched {
		t.Fatalf("not idempotent: edits=%v patched=%q", doc2.Edits, patched2)
	}
	// Already imported under an alias still counts.
	doc3, patched3, err := buildAddImportPatch("import \"math\" as m\nlet x = 1\n", "t.vt", "math")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc3.Edits) != 0 || strings.Contains(patched3, "import \"math\"\n") {
		t.Fatalf("alias import not detected: %q", patched3)
	}
	// No existing imports: goes to the top.
	_, patched4, err := buildAddImportPatch("let x = 1\n", "t.vt", "net/http")
	if err != nil {
		t.Fatal(err)
	}
	if patched4 != "import \"net/http\"\nlet x = 1\n" {
		t.Fatalf("patched4 = %q", patched4)
	}
	// Existing import block with alias: insert after the alias token.
	_, patched5, err := buildAddImportPatch("import \"json\" as j // data\nlet x = 1\n", "t.vt", "math")
	if err != nil {
		t.Fatal(err)
	}
	if patched5 != "import \"json\" as j\nimport \"math\" // data\nlet x = 1\n" {
		t.Fatalf("patched5 = %q", patched5)
	}
}

func TestPrefixCheckCases(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		status string
	}{
		{"complete", "fn f(x: int) -> int {\n    return x\n}\n", prefixOK},
		{"empty", "", prefixOK},
		{"eof in block", "fn f(x: int) -> int {\n    return x\n", prefixIncomplete},
		{"eof in params", "fn f(x: int", prefixIncomplete},
		{"eof after operator", "let x = 1 +\n", prefixIncomplete},
		{"unterminated string", "let s = \"abc", prefixIncomplete},
		{"unterminated raw string", "let s = `abc", prefixIncomplete},
		{"unterminated block comment", "let x = 1\n/* hello", prefixIncomplete},
		{"unterminated interp", "let s = \"${x", prefixIncomplete},
		{"mid-number cut", "let x = 0x", prefixIncomplete},
		{"mid-float cut", "let x = 1e+", prefixIncomplete},
		{"mid-keyword cut", "fn f() -> int { retu", prefixIncomplete},
		{"double equals", "let x = = 1\nprint(x)\n", prefixInvalid},
		{"bad params", "fn broken( -> int { return 1 }\nprint(1)\n", prefixInvalid},
		{"operator then stmt", "let x = 1 +\nlet y = 2\nprint(y)\n", prefixInvalid},
		{"bad let name", "let 4x = 1\nprint(1)\n", prefixInvalid},
		{"garbage mid-file", "let x = 1\n@@@\nprint(x)\n", prefixInvalid},
		{"permissions partial directive", "permissions {\n    fs.r", prefixIncomplete},
		{"permissions unknown directive mid-file", "permissions {\n    netwrok.none\n}\nprint(1)\n", prefixInvalid},
	}
	for _, tc := range cases {
		res := checkPrefixSource(tc.src, "t.vt")
		if res.Status != tc.status {
			t.Errorf("%s: status = %s, want %s (span=%v hint=%q msg=%q)", tc.name, res.Status, tc.status, res.ErrorSpan, res.ExpectedHint, res.Message)
		}
		if tc.status == prefixInvalid && res.ErrorSpan == nil {
			t.Errorf("%s: invalid without an error span", tc.name)
		}
		if tc.status != prefixOK && res.Message == "" {
			t.Errorf("%s: empty message", tc.name)
		}
	}
	// Incomplete carries a hint naming what is missing.
	res := checkPrefixSource("fn f() -> int {\n    return 1\n", "t.vt")
	if res.Status != prefixIncomplete || !strings.Contains(res.ExpectedHint, "'}'") {
		t.Errorf("missing-brace hint = %q (status %s)", res.ExpectedHint, res.Status)
	}
}

// Truncating a valid program at any byte offset must never be reported
// invalid: a pure truncation is either already ok (it happens to parse)
// or incomplete (cut mid-construct / mid-token).
func TestPrefixCheckTruncations(t *testing.T) {
	entries, err := os.ReadDir("examples")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".vt") {
			continue
		}
		data, err := os.ReadFile(filepath.Join("examples", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		if res := checkPrefixSource(src, e.Name()); res.Status != prefixOK {
			t.Logf("skip %s: full file is %s (%s)", e.Name(), res.Status, res.Message)
			continue
		}
		step := 1
		if len(src) > 2500 {
			step = 3
		}
		failures := 0
		for off := 0; off <= len(src); off += step {
			checked++
			res := checkPrefixSource(src[:off], e.Name())
			if res.Status == prefixInvalid {
				failures++
				if failures <= 3 {
					t.Errorf("%s truncated at byte %d (stepped %d): invalid: %s at %v\ncontext: %q", e.Name(), off, step, res.Message, res.ErrorSpan, src[max(0, off-30):off])
				}
			}
		}
		if failures > 0 {
			t.Errorf("%s: %d truncation(s) reported invalid", e.Name(), failures)
		}
	}
	if checked == 0 {
		t.Fatal("no example files were sweep-checked")
	}
	t.Logf("sweep-checked %d truncations", checked)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func TestPrefixCheckCLI(t *testing.T) {
	run := func(src string) (int, prefixResult) {
		var outB, errB bytes.Buffer
		rc := runMain([]string{"prefix-check", "--json", "-"}, strings.NewReader(src), &outB, &errB)
		var res prefixResult
		if err := json.Unmarshal(outB.Bytes(), &res); err != nil {
			t.Fatalf("stdout is not one JSON doc: %q (%v)", outB.String(), err)
		}
		return rc, res
	}
	if rc, res := run("let x = 1\nprint(x)\n"); rc != 0 || res.Status != prefixOK || res.Schema != prefixCheckSchemaID {
		t.Errorf("complete: rc=%d res=%+v", rc, res)
	}
	if rc, res := run("fn f() -> int {\n    return 1\n"); rc != 3 || res.Status != prefixIncomplete {
		t.Errorf("incomplete: rc=%d res=%+v", rc, res)
	}
	if rc, res := run("let x = = 1\nprint(x)\n"); rc != 1 || res.Status != prefixInvalid || res.ErrorSpan == nil {
		t.Errorf("invalid: rc=%d res=%+v", rc, res)
	}
	// Human mode.
	var outB, errB bytes.Buffer
	if rc := runMain([]string{"prefix-check", "-"}, strings.NewReader("let x = 1\n"), &outB, &errB); rc != 0 || !strings.Contains(outB.String(), "ok") {
		t.Errorf("human ok: rc=%d out=%q err=%q", rc, outB.String(), errB.String())
	}
	// Usage errors exit 2.
	outB.Reset()
	errB.Reset()
	if rc := runMain([]string{"prefix-check"}, strings.NewReader(""), &outB, &errB); rc != 2 {
		t.Errorf("missing file: rc=%d, want 2", rc)
	}
}

func TestEditCLI(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "main.vt")
	src := "fn helper(x: int) -> int { return x + 1 }\nlet total = helper(41)\n"
	if err := os.WriteFile(file, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	// --dry-run prints the patch and leaves the file alone.
	var outB, errB bytes.Buffer
	rc := runMain([]string{"edit", "rename", file, "helper", "boost", "--dry-run"}, strings.NewReader(""), &outB, &errB)
	if rc != 0 {
		t.Fatalf("dry-run rc=%d err=%q", rc, errB.String())
	}
	var doc editPatchDoc
	if err := json.Unmarshal(outB.Bytes(), &doc); err != nil {
		t.Fatalf("dry-run stdout not JSON: %v (%q)", err, outB.String())
	}
	if doc.Schema != editSchemaID || doc.Op != "rename" || doc.Occurrences != 2 {
		t.Fatalf("dry-run doc = %+v", doc)
	}
	if b, _ := os.ReadFile(file); string(b) != src {
		t.Fatal("dry-run modified the file")
	}
	// The printed patch applies cleanly to the base it was computed from.
	patched, err := applyEditDoc(&doc, src)
	if err != nil {
		t.Fatal(err)
	}
	// --json without --dry-run applies and prints the same patch.
	outB.Reset()
	errB.Reset()
	rc = runMain([]string{"edit", "rename", file, "helper", "boost", "--json"}, strings.NewReader(""), &outB, &errB)
	if rc != 0 {
		t.Fatalf("rename rc=%d err=%q", rc, errB.String())
	}
	if b, _ := os.ReadFile(file); string(b) != patched {
		t.Fatalf("file after rename = %q, want %q", b, patched)
	}
	var doc2 editPatchDoc
	if err := json.Unmarshal(outB.Bytes(), &doc2); err != nil || doc2.ResultHash != doc.ResultHash {
		t.Fatalf("rename --json doc mismatch: %v", err)
	}
	// replace-fn through the CLI keeps a signature that still checks.
	bodyFile := filepath.Join(dir, "body.vt")
	os.WriteFile(bodyFile, []byte("return x + 100\n"), 0644)
	outB.Reset()
	errB.Reset()
	rc = runMain([]string{"edit", "replace-fn", file, "boost", bodyFile}, strings.NewReader(""), &outB, &errB)
	if rc != 0 {
		t.Fatalf("replace-fn rc=%d err=%q out=%q", rc, errB.String(), outB.String())
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), "x + 100") || checkPrefixSource(string(b), file).Status != prefixOK {
		t.Fatalf("after replace-fn:\n%s", b)
	}
	mustParseCheck(t, string(b), file)
	// add-import through the CLI, twice (idempotent).
	for i := 0; i < 2; i++ {
		outB.Reset()
		errB.Reset()
		rc = runMain([]string{"edit", "add-import", file, "math"}, strings.NewReader(""), &outB, &errB)
		if rc != 0 {
			t.Fatalf("add-import #%d rc=%d err=%q", i, rc, errB.String())
		}
	}
	b, _ = os.ReadFile(file)
	if strings.Count(string(b), "import \"math\"") != 1 || !strings.HasPrefix(string(b), "import \"math\"\n") {
		t.Fatalf("after add-import x2:\n%s", b)
	}
	// Unknown subcommand exits 2.
	outB.Reset()
	errB.Reset()
	if rc := runMain([]string{"edit", "frobnicate"}, strings.NewReader(""), &outB, &errB); rc != 2 {
		t.Errorf("unknown subcommand rc=%d, want 2", rc)
	}
}
