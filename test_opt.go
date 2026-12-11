// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// runOptTests runs a test file's test_* functions under the --opt backend:
// one binary per file, each test wrapped in try/catch so a failing test
// does not stop the others.
func runOptTests(src, file string, tests []string, stdout, stderr io.Writer) (passed, failed int) {
	p, f, _, _ := runOptTestsMode(src, file, tests, stdout, stderr, false)
	return p, f
}

// runOptTestsMode is runOptTests with --json collection: on a backend
// build failure it returns the classified kind and structured
// diagnostics instead of printing the FAIL line; individual test
// failures become VANTA071 diagnostics (PASS lines still go to stdout).
func runOptTestsMode(src, file string, tests []string, stdout, stderr io.Writer, jsonMode bool) (passed, failed int, kind errorKind, diags []jsonDiagnostic) {
	if len(tests) == 0 {
		return 0, 0, "", nil
	}
	harness := optTestHarness(src, file, tests)
	tmp, err := os.MkdirTemp("", "vanta-test-opt-*")
	if err != nil {
		if jsonMode {
			return 0, len(tests), errKindToolchain, []jsonDiagnostic{{Code: "VANTA091", Severity: "error", Message: err.Error(), File: file}}
		}
		fmt.Fprintf(stderr, "FAIL %s: %v\n", file, err)
		return 0, len(tests), errKindToolchain, nil
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "prog")
	if err := compileOptBinary(harness, file, bin); err != nil {
		kind = classifyError(err)
		diags = diagsFromError(err, harness, file)
		if !jsonMode {
			fmt.Fprintf(stderr, "FAIL %s: --opt build: %v\n", file, err)
		}
		return 0, len(tests), kind, diags
	}
	cmd := exec.Command(bin)
	cmd.Dir = fileDirOf(file)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	// --opt has no eprint: the harness prints FAIL lines to stdout
	p, f := 0, 0
	for _, ln := range strings.SplitAfter(outBuf.String(), "\n") {
		switch {
		case strings.HasPrefix(ln, "FAIL "):
			f++
			if jsonMode {
				diags = append(diags, jsonDiagnostic{Code: "VANTA071", Severity: "error", Message: strings.TrimSpace(strings.TrimPrefix(ln, "FAIL ")), File: file})
			} else {
				io.WriteString(stderr, ln)
			}
		case strings.HasPrefix(ln, "PASS "):
			p++
			io.WriteString(stdout, ln)
		default:
			io.WriteString(stdout, ln)
		}
	}
	if jsonMode {
		if msg := strings.TrimSpace(errBuf.String()); msg != "" {
			diags = append(diags, jsonDiagnostic{Code: "VANTA070", Severity: "error", Message: msg, File: file})
		}
	} else {
		io.WriteString(stderr, errBuf.String())
	}
	if runErr != nil && p+f == 0 {
		if jsonMode && len(diags) == 0 {
			diags = append(diags, jsonDiagnostic{Code: "VANTA070", Severity: "error", Message: fmt.Sprintf("opt test binary exited with error: %v", runErr), File: file})
		}
		return 0, len(tests), "", diags
	}
	if p+f < len(tests) {
		// the program died mid-run: the remaining tests failed
		if jsonMode {
			diags = append(diags, jsonDiagnostic{Code: "VANTA070", Severity: "error", Message: fmt.Sprintf("opt test binary died before running all tests (%d of %d reported)", p+f, len(tests)), File: file})
		}
		f += len(tests) - (p + f)
	}
	return p, f, "", diags
}

// optTestHarness appends a driver to a test file's source that calls each
// test function inside try/catch and prints PASS / FAIL lines.
func optTestHarness(src, file string, tests []string) string {
	var h strings.Builder
	h.WriteString(src)
	h.WriteString("\n// ---- vanta test --opt harness ----\n")
	for _, name := range tests {
		label := cQuoteVanta(file + "::" + name)
		fmt.Fprintf(&h, "try {\n    %s()\n    print(\"PASS \" + %s)\n} catch __vt_err {\n    print(\"FAIL \" + %s + \":\", __vt_err)\n}\n", name, label, label)
	}
	return h.String()
}

// cQuoteVanta quotes s as a Vanta string literal (no interpolation).
func cQuoteVanta(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}
