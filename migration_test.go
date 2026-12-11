// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMigrationExamples runs the Vanta halves of the migration
// examples (examples/migration/{python-vs-vanta,rust-vs-vanta}) on
// every backend: VM and interpreter always, native (go build) and
// opt (clang/cc) when the toolchain is present. Expected stdout is
// backend-independent by construction (no network, no randomness).
func TestMigrationExamples(t *testing.T) {
	cases := map[string]string{
		"python-vs-vanta/fib.vt":         "[0, 1, 1, 2, 3, 5, 8]\n55\n",
		"python-vs-vanta/csv.vt":         "alice 3\nbob 4\ntotal 7 count 2\n",
		"python-vs-vanta/http_client.vt": "GET /items\nbody: ok\nretry\nfatal\n",
		"rust-vs-vanta/fib.vt":           "overflow: integer overflow\n610\n",
		"rust-vs-vanta/csv.vt":           "alice 3\nbob 4\ntotal 7 count 2\n",
		"rust-vs-vanta/http_client.vt":   "GET /items\nbody: ok\nretry\nfatal\n",
	}
	_, goErr := exec.LookPath("go")
	_, clangErr := exec.LookPath("clang")
	_, ccErr := exec.LookPath("cc")
	hasOptCC := clangErr == nil || ccErr == nil

	for rel, want := range cases {
		path := filepath.Join("examples", "migration", rel)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(data)
		prog, err := ParseSource(src, path)
		if err != nil {
			t.Errorf("%s: parse: %v", rel, err)
			continue
		}
		if errs := CheckProgram(prog, path); len(errs) > 0 {
			t.Errorf("%s: check: %v", rel, errs)
		}
		dir := filepath.Dir(path)
		if out, rerr := runVMSrc(src, dir); rerr != nil || out != want {
			t.Errorf("%s: VM got %q err %v, want %q", rel, out, rerr, want)
		}
		if out, rerr := runInterpSrc(src, dir); rerr != nil || out != want {
			t.Errorf("%s: interp got %q err %v, want %q", rel, out, rerr, want)
		}
		if goErr == nil {
			bin := filepath.Join(t.TempDir(), "prog")
			var bout, berr strings.Builder
			if rc := cmdBuild([]string{"--native", path, "-o", bin}, &bout, &berr); rc != 0 {
				t.Errorf("%s: native build rc=%d stderr=%s", rel, rc, berr.String())
			} else if out, rerr := exec.Command(bin).Output(); rerr != nil || string(out) != want {
				t.Errorf("%s: native got %q err %v, want %q", rel, out, rerr, want)
			}
		}
		if hasOptCC {
			bin := filepath.Join(t.TempDir(), "prog")
			if err := compileOptBinary(src, path, bin); err != nil {
				t.Errorf("%s: opt build: %v", rel, err)
			} else if out, rerr := exec.Command(bin).Output(); rerr != nil || string(out) != want {
				t.Errorf("%s: opt got %q err %v, want %q", rel, out, rerr, want)
			}
		}
	}
}
