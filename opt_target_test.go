// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestOptCrossFreestandingAarch64(t *testing.T) {
	optCacheRealCC(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "hello.vt")
	if err := os.WriteFile(src, []byte("print(\"hi\")\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "hello_aarch64.o")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := compileOptArtifact(string(data), src, out, optBuildOpts{Freestanding: true, Target: "aarch64-unknown-linux-gnu"}); err != nil {
		t.Fatalf("compileOptArtifact cross: %v", err)
	}
	obj, err := os.ReadFile(out)
	if err != nil || len(obj) < 20 {
		t.Fatalf("object: %v len=%d", err, len(obj))
	}
	if string(obj[:4]) != "\x7fELF" {
		t.Fatalf("not ELF: %x", obj[:4])
	}
	if m := binary.LittleEndian.Uint16(obj[18:20]); m != 183 {
		t.Fatalf("e_machine=%d, want 183 (AArch64)", m)
	}
}

func TestOptReproducibleBuilds(t *testing.T) {
	optCacheRealCC(t)
	t.Setenv("VANTA_NO_CACHE", "1")
	src := "print(\"hi\")\n"
	hashOf := func(dir string) string {
		t.Helper()
		file := filepath.Join(dir, "hello.vt")
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "prog")
		if err := compileOptArtifact(src, file, out, optBuildOpts{Reproducible: true}); err != nil {
			t.Fatalf("compileOptArtifact: %v", err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	h1 := hashOf(t.TempDir())
	h2 := hashOf(t.TempDir())
	if h1 != h2 {
		t.Fatalf("reproducible builds differ:\n  %s\n  %s", h1, h2)
	}
}

func TestOptTargetValidation(t *testing.T) {
	for in, want := range map[string]string{
		"arm64-unknown-linux-gnu":        "aarch64-unknown-linux-gnu",
		"amd64-pc-linux-gnu":             "x86_64-unknown-linux-gnu",
		"aarch64-apple-darwin24":         "aarch64-apple-darwin",
		"x86_64-pc-windows-gnu":          "x86_64-pc-windows-gnu",
		"arm-none-eabi":                  "arm-none-eabi",
		"aarch64-unknown-linux-musleabi": "aarch64-unknown-linux-musleabi",
	} {
		got, err := validateOptTarget(in)
		if err != nil || got != want {
			t.Errorf("validateOptTarget(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"riscv64-unknown-linux-gnu", "x86_64-sunos-solaris", "not a triple!!"} {
		if _, err := validateOptTarget(bad); err == nil {
			t.Errorf("validateOptTarget(%q) unexpectedly accepted", bad)
		}
	}
}
