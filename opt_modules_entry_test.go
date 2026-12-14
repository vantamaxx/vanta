// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// optModuleFixture writes a small multi-module project into dir:
//
//	main.vt ──import "./helper.vt"──▶ helper.vt ──import "./base.vt"──▶ base.vt
//	        ──import "greeter" (vendored)──▶ vendor/greeter/greeter.vt
//	                                          ──import "signpkg" (vendored)──▶ vendor/signpkg/signpkg.vt
//
// i.e. a relative-path import, a bare vendored import, a two-level chain on
// each side, and stdlib imports ("math") inside a vendored package. The
// vendored packages carry their own vanta.toml, like `vanta get` installs.
func optModuleFixture(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"vanta.toml": "name = \"optmod\"\nversion = \"0.1.0\"\n",
		"base.vt":    "fn triple(x: int) -> int { return x * 3 }\n",
		"helper.vt": `import "./base.vt"
fn double(x: int) -> int { return base.triple(x) * 2 }
fn greet(name: string) -> string { return "hello " + name }
`,
		"vendor/greeter/vanta.toml": "name = \"greeter\"\nversion = \"0.1.0\"\n",
		"vendor/greeter/greeter.vt": `import "math"
import "signpkg"
fn add(a: int, b: int) -> int { return a + b + signpkg.bonus() }
fn area(r: float) -> float { return math.pi * r * r }
`,
		"vendor/signpkg/vanta.toml": "name = \"signpkg\"\nversion = \"0.1.0\"\n",
		"vendor/signpkg/signpkg.vt": "fn bonus() -> int { return 100 }\n",
		"main.vt": `import "./helper.vt"
import "greeter"
fn main() {
    print(helper.double(4))
    print(helper.greet("world"))
    print(greeter.add(2, 3))
    print(greeter.area(1.0))
}
main()
`,
		"main_test.vt": `import "./helper.vt"
import "greeter"
fn test_double() {
    if helper.double(4) != 24 { throw "expected 24" }
}
fn test_greeter() {
    if greeter.add(2, 3) != 105 { throw "expected 105" }
}
`,
	}
	for name, src := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

const optModuleWant = "24\nhello world\n105\n3.141592653589793\n"

// TestOptModulesRunBuildTestEntryPoints locks in that the --opt backend
// loads user modules (relative, bare/vendor, and two-level chains) at every
// entry point — run --opt, build --opt, test --opt — with byte-identical
// output to --interp, the VM, and a --native build. No source amalgamation
// is involved.
func TestOptModulesRunBuildTestEntryPoints(t *testing.T) {
	ffiNeedCC(t)
	dir := t.TempDir()
	optModuleFixture(t, dir)
	main := filepath.Join(dir, "main.vt")

	runVia := func(args ...string) (string, string, int) {
		var out, errb bytes.Buffer
		rc := runMain(args, strings.NewReader(""), &out, &errb)
		return out.String(), errb.String(), rc
	}

	// run: interp, VM, --opt must be byte-identical.
	outs := map[string]string{}
	for name, args := range map[string][]string{
		"interp": {"run", "--interp", main},
		"vm":     {"run", main},
		"opt":    {"run", "--opt", main},
	} {
		out, errb, rc := runVia(args...)
		if rc != 0 || out != optModuleWant {
			t.Fatalf("%s: rc=%d out=%q want %q stderr=%s", name, rc, out, optModuleWant, errb)
		}
		outs[name] = out
	}
	if outs["interp"] != outs["vm"] || outs["vm"] != outs["opt"] {
		t.Fatalf("run outputs diverge: %q", outs)
	}

	// build: --opt and --native binaries run with identical output.
	buildAndRun := func(backend string) string {
		t.Helper()
		bin := filepath.Join(dir, "prog_"+backend)
		out, errb, rc := runVia("build", backend, main, "-o", bin)
		if rc != 0 {
			t.Fatalf("build %s: rc=%d out=%s stderr=%s", backend, rc, out, errb)
		}
		var bout, berr bytes.Buffer
		cmd := exec.Command(bin)
		cmd.Stdout, cmd.Stderr = &bout, &berr
		if err := cmd.Run(); err != nil {
			t.Fatalf("built %s binary: %v (%s)", backend, err, berr.String())
		}
		return bout.String()
	}
	if got := buildAndRun("--opt"); got != optModuleWant {
		t.Fatalf("build --opt binary: got %q want %q", got, optModuleWant)
	}
	if _, err := exec.LookPath("go"); err == nil {
		if got := buildAndRun("--native"); got != optModuleWant {
			t.Fatalf("build --native binary: got %q want %q", got, optModuleWant)
		}
	} else {
		t.Log("go toolchain not available: skipping --native leg")
	}

	// test: VM (default), --interp, --opt (and --native when go exists).
	testArgs := [][]string{
		{"test", dir},
		{"test", "--interp", dir},
		{"test", "--opt", dir},
	}
	if _, err := exec.LookPath("go"); err == nil {
		testArgs = append(testArgs, []string{"test", "--native", dir})
	}
	for _, args := range testArgs {
		out, errb, rc := runVia(args...)
		if rc != 0 || !strings.Contains(out, "ok: 2 passed, 0 failed") {
			t.Fatalf("%v: rc=%d out=%q stderr=%s", args, rc, out, errb)
		}
	}
}

// TestOptModulesCheckerErrorInModule checks that --opt keeps checker
// semantics for imported modules: a type error inside a module fails the
// --opt run (the flattened program is checked) naming the module file,
// exactly as the reference backend reports it.
func TestOptModulesCheckerErrorInModule(t *testing.T) {
	ffiNeedCC(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.vt"), []byte("fn bad() -> int { return \"x\" }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(dir, "main.vt")
	if err := os.WriteFile(main, []byte("import \"./bad.vt\"\nprint(bad.bad())\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range [][]string{{"run", "--interp"}, {"run", "--opt"}} {
		var out, errb bytes.Buffer
		rc := runMain(append(mode, main), strings.NewReader(""), &out, &errb)
		if rc == 0 {
			t.Fatalf("%v: expected checker failure, rc=0 out=%q", mode, out.String())
		}
		if !strings.Contains(errb.String(), "bad.vt") || !strings.Contains(errb.String(), "return type mismatch") {
			t.Fatalf("%v: diagnostic does not name the module error: %s", mode, errb.String())
		}
		if out.Len() != 0 {
			t.Fatalf("%v: program ran despite checker error: %q", mode, out.String())
		}
	}
}
