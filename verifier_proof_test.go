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

// Milestone B: machine-readable proof obligations (verifier_proof.go)
// and strict mode. Strict rejects exactly the "violated" obligations;
// unknown obligations keep runtime checks, proven programs pass.

func findObligation(t *testing.T, info *VerifyInfo, kind, status, substr string) ProofObligation {
	t.Helper()
	for _, o := range info.ProofObligations() {
		if o.Kind == kind && o.Status == status && strings.Contains(o.Detail, substr) {
			if o.Span.Line < 1 {
				t.Fatalf("obligation %+v has no span", o)
			}
			return o
		}
	}
	t.Fatalf("no %s/%s obligation containing %q in %v", kind, status, substr, info.ProofObligations())
	return ProofObligation{}
}

func TestVerifierProofObligationsStatuses(t *testing.T) {
	cases := []struct {
		name, src, kind, status, substr string
	}{
		{"bounds_proven", "let xs = [1, 2, 3]\nprint(xs[0])\n", ProofKindBounds, ProofStatusProven, "index proved in range"},
		{"bounds_unknown_param", "fn f(i: int) { let xs = [1, 2, 3]\nprint(xs[i]) }\nf(1)\n", ProofKindBounds, ProofStatusUnknown, "not proved in range"},
		{"bounds_violated_high", "let xs = [1, 2, 3]\nprint(xs[99])\n", ProofKindBounds, ProofStatusViolated, "always >= the length"},
		{"bounds_violated_low", "let xs = [1, 2, 3]\nprint(xs[-4])\n", ProofKindBounds, ProofStatusViolated, "always < -length"},
		// -1 is a valid negative index (last element): never a
		// violation, but not BCE-provable either, so unknown.
		{"bounds_negative_one_valid", "let xs = [1, 2, 3]\nprint(xs[-1])\n", ProofKindBounds, ProofStatusUnknown, "not proved in range"},
		{"requires_proven_and_ensures_proven", "fn inc(x: int) -> int\n  requires x >= 0\n  ensures result > x\n{ return x + 1 }\nprint(inc(1))\n", ProofKindContract, ProofStatusProven, "requires proved calling inc"},
		{"ensures_proven", "fn inc(x: int) -> int\n  requires x >= 0\n  ensures result > x\n{ return x + 1 }\nprint(inc(1))\n", ProofKindContract, ProofStatusProven, "ensures proved in inc"},
		{"requires_unknown", "fn need(a: int) requires a > 0 { print(a) }\nfn g(x: int) { need(x) }\ng(1)\n", ProofKindContract, ProofStatusUnknown, "requires not proved"},
		{"requires_violated", "fn need(a: int) requires a > 0 { print(a) }\nneed(-1)\n", ProofKindContract, ProofStatusViolated, "requires 'a > 0' fails"},
		{"ensures_violated", "fn f() -> int\n  ensures result > 0\n{ return -1 }\nprint(f())\n", ProofKindContract, ProofStatusViolated, "ensures 'result > 0' is false"},
		{"overflow_add_proven", "let a = 2\nprint(a + 3)\n", ProofKindOverflow, ProofStatusProven, "proved free of"},
		{"overflow_add_violated", "let m = 9223372036854775807\nprint(m + 1)\n", ProofKindOverflow, ProofStatusViolated, "always overflows"},
		{"overflow_mul_violated", "let m = 9223372036854775807\nprint(m * 2)\n", ProofKindOverflow, ProofStatusViolated, "always overflows"},
		{"overflow_div_proven", "print(10 / 2)\n", ProofKindOverflow, ProofStatusProven, "proved free of"},
		{"overflow_div_violated", "print(1 / 0)\n", ProofKindOverflow, ProofStatusViolated, "division by zero"},
		{"overflow_mod_violated", "print(1 % 0)\n", ProofKindOverflow, ProofStatusViolated, "modulo by zero"},
		{"overflow_div_unknown", "fn f(n: int) -> int { return 10 / n }\nprint(f(2))\n", ProofKindOverflow, ProofStatusUnknown, "not proved free"},
		{"shift_proven", "print(1 << 4)\n", ProofKindShift, ProofStatusProven, "shift count proved"},
		{"shift_violated", "print(1 << 64)\n", ProofKindShift, ProofStatusViolated, "always >= 64"},
		{"shift_unknown", "fn s(n: int) -> int { return 1 << n }\nprint(s(2))\n", ProofKindShift, ProofStatusUnknown, "not proved"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, info := verifyForTest(t, tc.src)
			findObligation(t, info, tc.kind, tc.status, tc.substr)
			// Cross-checks against the pre-existing VerifyInfo
			// fields: bounds counts must agree, and violated
			// obligations are exactly the strict rejections.
			boundsTotal, boundsProven := 0, 0
			for _, o := range info.ProofObligations() {
				if o.Kind == ProofKindBounds {
					boundsTotal++
					if o.Status == ProofStatusProven {
						boundsProven++
					}
				}
			}
			if boundsTotal != info.BoundsTotal || boundsProven != info.BoundsProved {
				t.Fatalf("bounds obligations %d total/%d proven, VerifyInfo %d/%d",
					boundsTotal, boundsProven, info.BoundsTotal, info.BoundsProved)
			}
			sum := info.ProofSummary()
			if sum.Proven+sum.Unknown+sum.Violated != len(info.ProofObligations()) {
				t.Fatalf("summary %+v does not add up to %d obligations", sum, len(info.ProofObligations()))
			}
			lines := info.StrictViolations()
			if tc.status == ProofStatusViolated {
				if sum.Violated != len(lines) || sum.Violated > len(info.StaticViolations) {
					t.Fatalf("violated=%d strict lines=%d static violations=%q", sum.Violated, len(lines), info.StaticViolations)
				}
				for _, line := range lines {
					found := false
					for _, sv := range info.StaticViolations {
						if sv == line {
							found = true
						}
					}
					if !found {
						t.Errorf("strict line %q not in StaticViolations %q", line, info.StaticViolations)
					}
				}
			} else {
				if len(lines) != 0 {
					t.Fatalf("strict must not reject %s case, lines %q", tc.status, lines)
				}
			}
		})
	}
}

func TestVerifierProofSummaryAndJSONShape(t *testing.T) {
	src := `
let xs = [1, 2, 3]
print(xs[0])
print(10 / 2)
print(1 << 4)
fn f(n: int) -> int { return 10 / n }
print(xs[99])
`
	_, info := verifyForTest(t, src)
	sum := info.ProofSummary()
	if sum.Violated != 1 || sum.Proven < 3 || sum.Unknown < 1 {
		t.Fatalf("summary %+v, obligations %v", sum, info.ProofObligations())
	}
	if sum.Proven+sum.Unknown+sum.Violated != len(info.ProofObligations()) {
		t.Fatalf("summary %+v vs %d obligations", sum, len(info.ProofObligations()))
	}

	// Summary JSON: exactly {"proven":N,"unknown":M,"violated":K}.
	raw, err := json.Marshal(ProofSummaryJSON(info))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 3 || m["proven"] == nil || m["unknown"] == nil || m["violated"] == nil {
		t.Fatalf("summary JSON %s keys %v", raw, m)
	}
	if int(m["proven"].(float64)) != sum.Proven || int(m["unknown"].(float64)) != sum.Unknown || int(m["violated"].(float64)) != sum.Violated {
		t.Fatalf("summary JSON %s vs %+v", raw, sum)
	}
	// Typed summary marshals to the same shape.
	rawSum, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawSum) != string(raw) {
		t.Logf("typed summary %s (map key order may differ from %s)", rawSum, raw)
	}

	// Per-obligation JSON: {"status","kind","detail","explanation","span"}.
	viol := findObligation(t, info, ProofKindBounds, ProofStatusViolated, "always >= the length")
	rawO, err := json.Marshal(ProofObligationJSON(viol))
	if err != nil {
		t.Fatal(err)
	}
	var om map[string]any
	if err := json.Unmarshal(rawO, &om); err != nil {
		t.Fatal(err)
	}
	if len(om) != 5 || om["status"] != ProofStatusViolated || om["kind"] != ProofKindBounds || om["detail"] == "" {
		t.Fatalf("obligation JSON %s", rawO)
	}
	if exp, ok := om["explanation"].(map[string]any); !ok || exp["kind"] != "interval" {
		t.Fatalf("obligation JSON missing interval explanation: %s", rawO)
	}
	// The struct's own JSON form is the same object (span omitted).
	rawS, err := json.Marshal(viol)
	if err != nil {
		t.Fatal(err)
	}
	var sm map[string]any
	if err := json.Unmarshal(rawS, &sm); err != nil {
		t.Fatal(err)
	}
	if len(sm) != 4 || sm["status"] != ProofStatusViolated || sm["kind"] != ProofKindBounds {
		t.Fatalf("struct JSON %s", rawS)
	}
	if _, ok := sm["span"]; ok {
		t.Fatalf("struct JSON must omit span by design: %s", rawS)
	}
	// But the span is available in Go.
	if viol.Span.Line < 1 {
		t.Fatalf("violated obligation span %+v", viol.Span)
	}
	// List form.
	list := ProofObligationsJSON(info)
	if len(list) != len(info.ProofObligations()) {
		t.Fatalf("JSON list %d vs obligations %d", len(list), len(info.ProofObligations()))
	}

	// Nil info is safe and zero.
	var nilInfo *VerifyInfo
	if nilInfo.ProofObligations() != nil || nilInfo.ProofSummary() != (ProofSummary{}) {
		t.Fatalf("nil obligations %v summary %+v", nilInfo.ProofObligations(), nilInfo.ProofSummary())
	}
	zero := ProofSummaryJSON(nil)
	if zero["proven"] != 0 || zero["unknown"] != 0 || zero["violated"] != 0 {
		t.Fatalf("nil summary JSON %v", zero)
	}
}

func writeProofTestFile(t *testing.T, dir, name, src string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVerifierStrictCheckAndRun(t *testing.T) {
	dir := t.TempDir()
	violated := writeProofTestFile(t, dir, "div0.vt", "print(1 / 0)\n")
	unknown := writeProofTestFile(t, dir, "unknown.vt", "fn f(n: int) -> int { return 10 / n }\nprint(f(0))\n")
	proven := writeProofTestFile(t, dir, "inc.vt", "fn inc(x: int) -> int\n  requires x >= 0\n  ensures result > x\n{ return x + 1 }\nprint(inc(1))\n")
	reqBad := writeProofTestFile(t, dir, "req.vt", "fn need(a: int) requires a > 0 { print(a) }\nneed(-1)\n")
	idxBad := writeProofTestFile(t, dir, "idx.vt", "let xs = [1, 2, 3]\nprint(xs[-4])\n")

	run := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := cmdRun(args, strings.NewReader(""), &out, &errBuf)
		return code, out.String(), errBuf.String()
	}
	check := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := cmdCheck(args, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// check --strict rejects proven violations, accepts unknown and
	// proven programs. Without --strict the same violated program
	// still checks ok (non-strict behaviour unchanged).
	if code, _, errStr := check("--strict", violated); code != 1 || !strings.Contains(errStr, "division by zero") {
		t.Errorf("check --strict div0: code %d stderr %q", code, errStr)
	}
	if code, out, _ := check(violated); code != 0 || !strings.Contains(out, ": ok") {
		t.Errorf("check (non-strict) div0: code %d stdout %q", code, out)
	}
	if code, out, errStr := check("--strict", unknown); code != 0 || !strings.Contains(out, ": ok") {
		t.Errorf("check --strict unknown: code %d stdout %q stderr %q", code, out, errStr)
	}
	if code, _, errStr := check("--strict", proven); code != 0 {
		t.Errorf("check --strict proven: code %d stderr %q", code, errStr)
	}
	if code, _, errStr := check("--strict", reqBad); code != 1 || !strings.Contains(errStr, "requires 'a > 0' fails") {
		t.Errorf("check --strict requires: code %d stderr %q", code, errStr)
	}
	if code, _, errStr := check("--strict", idxBad); code != 1 || !strings.Contains(errStr, "always < -length") {
		t.Errorf("check --strict index: code %d stderr %q", code, errStr)
	}

	// run --strict: violated programs are rejected before execution
	// (no stdout); unknown obligations compile and fail at runtime
	// with the ordinary runtime error, strict or not.
	if code, out, errStr := run("--strict", violated); code != 1 || out != "" || !strings.Contains(errStr, "static arithmetic violation") {
		t.Errorf("run --strict div0: code %d stdout %q stderr %q", code, out, errStr)
	}
	if code, out, errStr := run(violated); code != 1 || !strings.Contains(errStr, "division by zero") || strings.Contains(errStr, "static arithmetic") {
		t.Errorf("run (non-strict) div0: code %d stdout %q stderr %q", code, out, errStr)
	}
	if code, _, errStr := run("--strict", unknown); code != 1 || !strings.Contains(errStr, "division by zero") || strings.Contains(errStr, "static arithmetic") {
		t.Errorf("run --strict unknown: code %d stderr %q (want runtime failure, not compile rejection)", code, errStr)
	}
	if code, out, errStr := run("--strict", proven); code != 0 || out != "2\n" {
		t.Errorf("run --strict proven: code %d stdout %q stderr %q", code, out, errStr)
	}
	if code, out, errStr := run("--strict", "-e", "print(1 / 0)"); code != 1 || out != "" || !strings.Contains(errStr, "static arithmetic violation") {
		t.Errorf("run --strict -e div0: code %d stdout %q stderr %q", code, out, errStr)
	}
}

func TestVerifierStrictBuildAndTest(t *testing.T) {
	dir := t.TempDir()
	violated := writeProofTestFile(t, dir, "div0.vt", "print(1 / 0)\n")
	unknown := writeProofTestFile(t, dir, "unknown.vt", "fn f(n: int) -> int { return 10 / n }\nprint(f(0))\n")

	// The build gate itself (no binary is produced on either path
	// exercised through cmdBuild below).
	var errBuf bytes.Buffer
	if checkStrict([]string{violated}, &errBuf) || !strings.Contains(errBuf.String(), "division by zero") {
		t.Errorf("checkStrict violated: %q", errBuf.String())
	}
	errBuf.Reset()
	if !checkStrict([]string{unknown}, &errBuf) {
		t.Errorf("checkStrict unknown must pass, stderr %q", errBuf.String())
	}

	// build --strict (and the --strict-contracts spelling) reject
	// before any backend runs: no output binary appears.
	for _, flag := range []string{"--strict", "--strict-contracts"} {
		outBin := filepath.Join(dir, "prog-"+flag)
		var outB, errB bytes.Buffer
		code := cmdBuild([]string{flag, "--bytecode", violated, "-o", outBin}, &outB, &errB)
		if code != 1 || !strings.Contains(errB.String(), "division by zero") {
			t.Errorf("build %s div0: code %d stderr %q", flag, code, errB.String())
		}
		if _, err := os.Stat(outBin); !os.IsNotExist(err) {
			t.Errorf("build %s div0 produced %s", flag, outBin)
		}
	}

	// test --strict: a file with a proven violation fails without
	// running its tests; a file whose trap is only unknown
	// (guarded by try) runs and passes.
	badTest := writeProofTestFile(t, dir, "bad_test.vt", "fn test_bad() { print(1 / 0) }\n")
	okTest := writeProofTestFile(t, dir, "ok_test.vt", "fn div(n: int) -> int { return 10 / n }\nfn test_ok() { try { print(div(0)) } catch e { print(\"caught\") } }\n")
	runTest := func(args ...string) (int, string, string) {
		var out, errB bytes.Buffer
		code := cmdTest(args, strings.NewReader(""), &out, &errB)
		return code, out.String(), errB.String()
	}
	if code, _, errStr := runTest("--strict", badTest); code != 1 || !strings.Contains(errStr, "static arithmetic violation") {
		t.Errorf("test --strict bad: code %d stderr %q", code, errStr)
	}
	if code, out, errStr := runTest("--strict", okTest); code != 0 || !strings.Contains(out, "PASS") {
		t.Errorf("test --strict unknown: code %d stdout %q stderr %q", code, out, errStr)
	}
	if code, _, errStr := runTest(badTest); code != 1 || !strings.Contains(errStr, "division by zero") || strings.Contains(errStr, "static arithmetic") {
		t.Errorf("test (non-strict) bad: code %d stderr %q (want runtime failure)", code, errStr)
	}
}

func TestVerifierStrictUnknownFailsAtRuntime(t *testing.T) {
	// API-level statement of the strict contract: unknown never
	// rejects, and the program still fails at run time.
	src := "fn f(n: int) -> int { return 10 / n }\nprint(f(0))\n"
	_, info := verifyForTest(t, src)
	if len(info.StrictViolations()) != 0 {
		t.Fatalf("unknown obligation must not be a strict violation: %q", info.StrictViolations())
	}
	findObligation(t, info, ProofKindOverflow, ProofStatusUnknown, "not proved free")
	if _, err := runInterpSrc(src, "."); err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("unknown program at run time: err=%v (want division by zero)", err)
	}
	// And the proven counterpart runs cleanly.
	srcOK := "print(10 / 2)\n"
	_, infoOK := verifyForTest(t, srcOK)
	if len(infoOK.StrictViolations()) != 0 {
		t.Fatalf("proven program strict violations %q", infoOK.StrictViolations())
	}
	if out, err := runInterpSrc(srcOK, "."); err != nil || out != "5\n" {
		t.Fatalf("proven program run: out %q err %v", out, err)
	}
}
