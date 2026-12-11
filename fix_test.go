// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixPatchesByKind(t *testing.T, src string) []fixPatch {
	t.Helper()
	return collectFixPatches(src, "fixme.vt")
}

func TestFixCloseMatchRename(t *testing.T) {
	src := "let counter = 41\nprint(couter + 1)\n"
	patches := fixPatchesByKind(t, src)
	found := false
	for _, p := range patches {
		if p.Code == "VANTA010" && p.Kind == "machine-applicable" && p.Replacement == "counter" {
			found = true
			if src[p.Span.StartByte:p.Span.EndByte] != "couter" {
				t.Fatalf("span text = %q, want couter", src[p.Span.StartByte:p.Span.EndByte])
			}
		}
	}
	if !found {
		t.Fatalf("no machine-applicable rename patch in %+v", patches)
	}
	out, ok := applyFixRechecked(src, "fixme.vt", patches)
	if !ok || !strings.Contains(out, "counter + 1") {
		t.Fatalf("applyFixRechecked ok=%v out=%q", ok, out)
	}
}

func TestFixLetMut(t *testing.T) {
	src := "let xs = [1, 2]\nxs.push(3)\nprint(xs)\n"
	patches := fixPatchesByKind(t, src)
	found := false
	for _, p := range patches {
		if p.Code == "VANTA012" && p.Kind == "machine-applicable" && p.Replacement == " mut" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no machine-applicable let-mut patch in %+v", patches)
	}
	out, ok := applyFixRechecked(src, "fixme.vt", patches)
	if !ok || !strings.HasPrefix(out, "let mut xs") {
		t.Fatalf("applyFixRechecked ok=%v out=%q", ok, out)
	}
}

func TestFixRollbackOnBadPatch(t *testing.T) {
	src := "let counter = 41\nprint(couter + 1)\n"
	patches := fixPatchesByKind(t, src)
	for i := range patches {
		if patches[i].Kind == "machine-applicable" {
			patches[i].Replacement = "nonexistent_name"
		}
	}
	out, ok := applyFixRechecked(src, "fixme.vt", patches)
	if ok || out != src {
		t.Fatalf("bad patch must roll back: ok=%v out=%q", ok, out)
	}
}

func TestFixReviewRequiredUntouched(t *testing.T) {
	src := "let x: string = 1\nprint(x)\n"
	patches := fixPatchesByKind(t, src)
	for _, p := range patches {
		if p.Kind == "machine-applicable" {
			t.Fatalf("type mismatch must not be machine-applicable: %+v", p)
		}
	}
	if len(patches) == 0 {
		t.Fatal("expected at least one review-required patch")
	}
	out := applyFixPatches(src, patches)
	if out != src {
		t.Fatalf("review-required patches must not apply: %q", out)
	}
}

func TestFixDryRunJSONAndHash(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "main.vt")
	src := "let counter = 41\nprint(couter + 1)\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	rc := cmdFix([]string{"--dry-run", "--json", file}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("dry-run rc=%d stderr=%s", rc, stderr.String())
	}
	var rep fixReport
	if err := json.Unmarshal([]byte(stderr.String()), &rep); err != nil {
		t.Fatalf("stderr not one JSON report: %v\n%s", err, stderr.String())
	}
	if rep.Schema != "vanta-fix/1" || rep.SourceSHA256 != fixSHA256(src) || !rep.DryRun || rep.Applied {
		t.Fatalf("bad report: %+v", rep)
	}
	if countKind(rep.Patches, "machine-applicable") != 1 {
		t.Fatalf("want 1 machine patch: %+v", rep.Patches)
	}
	// Stale hash rejected.
	stderr.Reset()
	rc = cmdFix([]string{"--apply", "--json", "--expect-sha256", strings.Repeat("0", 64), file}, &stdout, &stderr)
	if rc == 0 {
		t.Fatal("stale hash must be rejected")
	}
	if data, _ := os.ReadFile(file); string(data) != src {
		t.Fatal("file modified despite stale hash")
	}
	// Apply with correct flow fixes the file.
	stderr.Reset()
	rc = cmdFix([]string{"--apply", "--json", file}, &stdout, &stderr)
	if rc != 0 {
		t.Fatalf("apply rc=%d stderr=%s", rc, stderr.String())
	}
	data, _ := os.ReadFile(file)
	if !strings.Contains(string(data), "print(counter + 1)") {
		t.Fatalf("file not fixed: %q", data)
	}
}
