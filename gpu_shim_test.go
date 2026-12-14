// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestGPUShimOpt builds the Metal shim (when clang + Metal headers are
// present) and runs the gpu example under --opt, asserting the GPU
// path actually executes (available: true) rather than skipping.
func TestGPUShimOpt(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Metal shim is macOS-only")
	}
	cc, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("no clang in PATH")
	}
	srcDir := filepath.Join("packages", "gpu")
	if _, err := os.Stat(filepath.Join(srcDir, "gpu_shim.m")); err != nil {
		t.Skip("gpu shim sources not present")
	}
	// Probe: Metal headers must be usable.
	probe := filepath.Join(t.TempDir(), "probe.m")
	os.WriteFile(probe, []byte("#import <Metal/Metal.h>\nint main(void){return MTLCreateSystemDefaultDevice()==nil;}\n"), 0o644)
	if out, err := exec.Command(cc, "-fsyntax-only", "-framework", "Metal", probe).CombinedOutput(); err != nil {
		t.Skipf("Metal headers unavailable: %v\n%s", err, out)
	}
	libDir := t.TempDir()
	lib := filepath.Join(libDir, "libvantagpu.dylib")
	build := exec.Command(cc, "-O2", "-shared", "-fPIC", "-framework", "Metal", "-framework", "Foundation",
		"-Wl,-install_name,"+lib, filepath.Join(srcDir, "gpu_shim.m"), "-I", srcDir, "-o", lib)
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("shim build unavailable (Metal Toolchain component?): %v\n%s", err, out)
	}
	t.Setenv("LIBRARY_PATH", libDir)
	// The artifact cache key does not cover the shim dylib identity
	// (its install name/content), so a cached binary could carry a
	// stale bare install name. Always link fresh in this test.
	t.Setenv("VANTA_NO_CACHE", "1")
	var out, errb bytes.Buffer
	rc := runMain([]string{"run", "--opt", filepath.Join(srcDir, "examples", "matmul.vt")}, strings.NewReader(""), &out, &errb)
	if rc != 0 {
		t.Fatalf("gpu demo rc=%d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "gpu available: true") {
		t.Fatalf("gpu demo did not take the GPU path:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "c[0]=") {
		t.Fatalf("gpu demo produced no result:\n%s", out.String())
	}
}
