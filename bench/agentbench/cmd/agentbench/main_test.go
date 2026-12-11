package main

import (
	"reflect"
	"testing"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		kind, text, want string
	}{
		{"setup", "sandbox create failed", "setup_friction"},
		{"missing_entrypoint", "solution.vt not found", "setup_friction"},
		{"missing_toolchain", "rustc not found", "setup_friction"},
		{"choice_invalid", "bad choice", "setup_friction"},
		{"agent_timeout", "", "setup_friction"},
		{"timeout", "exceeded timeout", "slow_feedback"},
		{"compile", "module strings has no member 'nope' (did you mean 'split'?)", "unfamiliar_syntax"},
		{"compile", "undefined variable 'ord'", "unfamiliar_syntax"},
		{"compile", "string has no method 'split_whitespace'", "unfamiliar_syntax"},
		{"compile", "ModuleNotFoundError: No module named 'numpy'", "missing_library"},
		{"compile", "error[E0308]: mismatched types", "compiler_failure"},
		{"wrong_output", "case x: expected stdout", "inadequate_docs"},
	}
	for _, c := range cases {
		if got := classify(c.kind, c.text); got != c.want {
			t.Errorf("classify(%q,%q) = %q, want %q", c.kind, c.text, got, c.want)
		}
	}
	// "has no member" for a stdlib module is treated as missing_library by
	// the substring rule order above only when it also looks like a module
	// lookup; the pure-member case maps to unfamiliar_syntax via the second
	// rule when we pass vanta-style text without module-load words.
	if got := classify("compile", "list<int> has no method 'frobnicate'"); got != "unfamiliar_syntax" {
		t.Errorf("method case: got %q", got)
	}
}

func TestFloatTokensEqual(t *testing.T) {
	if !floatTokensEqual("3.14159265\n", "3.141592653589793\n", 1e-6) {
		t.Error("pi within tol should pass")
	}
	if floatTokensEqual("3.15\n", "3.14159\n", 1e-6) {
		t.Error("3.15 vs pi should fail")
	}
	if !floatTokensEqual("a 1.0 b\n", "a 1.0000001 b\n", 1e-6) {
		t.Error("mixed tokens within tol should pass")
	}
	if floatTokensEqual("a 1.0\n", "a 1.0 b\n", 1e-6) {
		t.Error("token count mismatch should fail")
	}
}

func TestSeededOrderDeterministic(t *testing.T) {
	langs := []string{"vanta", "python", "rust"}
	a := seededOrder(42, "cli-01-greet", langs)
	b := seededOrder(42, "cli-01-greet", langs)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("same seed must give same order: %v vs %v", a, b)
	}
	sorted := append([]string{}, a...)
	// order must be a permutation
	seen := map[string]int{}
	for _, l := range a {
		seen[l]++
	}
	for _, l := range langs {
		if seen[l] != 1 {
			t.Errorf("order %v is not a permutation", a)
		}
	}
	_ = sorted
}

func TestSubstitute(t *testing.T) {
	got := substitute("run {lang} {turn} in {taskdir}", map[string]string{
		"lang": "vanta", "turn": "2", "taskdir": "/tmp/a b",
	})
	want := "run 'vanta' '2' in '/tmp/a b'"
	if got != want {
		t.Errorf("substitute = %q, want %q", got, want)
	}
}

func TestParseReportedTokens(t *testing.T) {
	if n, ok := parseReportedTokens("working...\nAGENTBENCH_TOKENS=1234\n"); !ok || n != 1234 {
		t.Errorf("expected 1234,true got %d,%v", n, ok)
	}
	if _, ok := parseReportedTokens("no tokens here"); ok {
		t.Error("should not find tokens")
	}
}
