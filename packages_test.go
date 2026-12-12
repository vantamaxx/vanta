// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The official packages under packages/ are ordinary Vanta code: these tests
// run each package's own *_test.vt files through `vanta test` on every
// backend that supports them, so a compiler change that breaks a package is
// caught here.

// officialPackages lists every package in packages/ and packages/index.json.
// All of them pass on interp, VM and native; linalg also runs under --opt.
// (packages/inference is documentation-only and intentionally unlisted;
// packages/blas and packages/sqlite are not registered.)
<<<<<<< HEAD
var officialPackages = []string{"agent", "autodiff", "cli", "csv", "eval", "fft", "linalg", "llm", "log", "mcp", "mltrain", "ndarray", "ode", "onnx", "optimize", "python", "router", "sandbox", "schema", "science", "symbolic", "tensor", "testkit", "vector"}
=======
var officialPackages = []string{"agent", "cli", "csv", "eval", "fft", "linalg", "llm", "log", "mcp", "mltrain", "ode", "onnx", "optimize", "plot", "router", "sandbox", "schema", "science", "tensor", "testkit", "vector"}
>>>>>>> 79fa489 (plot package: multipanel SVG/PNG/HTML figures in pure Vanta (registered))

var vantaTestSummary = regexp.MustCompile(`ok: (\d+) passed, (\d+) failed`)

// runPackageTests runs `vanta test [mode] packages/<name>` in-process and
// fails t unless every test passed (and at least one ran).
func runPackageTests(t *testing.T, name string, mode ...string) {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("packages", name))
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"test"}, mode...)
	args = append(args, dir)
	var out, errBuf bytes.Buffer
	rc := runMain(args, strings.NewReader(""), &out, &errBuf)
	m := vantaTestSummary.FindStringSubmatch(out.String())
	if rc != 0 || m == nil || m[2] != "0" || m[1] == "0" {
		t.Fatalf("vanta %s: rc=%d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), rc, out.String(), errBuf.String())
	}
}

func TestPackagesInterp(t *testing.T) {
	for _, name := range officialPackages {
		if name == "log" {
			continue // TestPackageLog: needs environment variables
		}
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runPackageTests(t, name, "--interp")
		})
	}
}

func TestPackagesVM(t *testing.T) {
	for _, name := range officialPackages {
		if name == "log" {
			continue
		}
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runPackageTests(t, name)
		})
	}
}

func TestPackagesNative(t *testing.T) {
	if testing.Short() {
		t.Skip("native package tests build Go binaries; skipped with -short")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}
	for _, name := range officialPackages {
		if name == "log" {
			continue
		}
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runPackageTests(t, name, "--native")
		})
	}
}

// TestPackageLog runs the log package on every backend with the variables
// its from_env test reads. Not parallel: t.Setenv changes the process env.
func TestPackageLog(t *testing.T) {
	t.Setenv("VANTA_LOG_TEST_LEVEL", "debug")
	t.Setenv("VANTA_LOG_TEST_FORMAT", "json")
	t.Run("interp", func(t *testing.T) { runPackageTests(t, "log", "--interp") })
	t.Run("vm", func(t *testing.T) { runPackageTests(t, "log") })
	t.Run("native", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipped with -short")
		}
		if _, err := exec.LookPath("go"); err != nil {
			t.Skip("go toolchain not available")
		}
		runPackageTests(t, "log", "--native")
	})
}

// TestPackageLinalgOpt runs linalg's tests under --opt. --opt does not load
// user modules yet, so the package's own amalgamation tool first inlines
// linalg.vt into the test file and appends a runner for the test_ functions.
func TestPackageLinalgOpt(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not available")
	}
	dir, err := filepath.Abs(filepath.Join("packages", "linalg"))
	if err != nil {
		t.Fatal(err)
	}
	var src, errBuf bytes.Buffer
	args := []string{"run", filepath.Join(dir, "tools", "amalgamate.vt"),
		filepath.Join(dir, "linalg.vt"), filepath.Join(dir, "linalg_test.vt"), "--tests"}
	if rc := runMain(args, strings.NewReader(""), &src, &errBuf); rc != 0 {
		t.Fatalf("amalgamate: rc=%d\n%s", rc, errBuf.String())
	}
	prog := filepath.Join(t.TempDir(), "linalg_opt_test.vt")
	if err := os.WriteFile(prog, src.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	errBuf.Reset()
	rc := runMain([]string{"run", "--opt", prog}, strings.NewReader(""), &out, &errBuf)
	m := vantaTestSummary.FindStringSubmatch(out.String())
	if rc != 0 || m == nil || m[2] != "0" || m[1] == "0" {
		t.Fatalf("linalg under --opt: rc=%d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errBuf.String())
	}
}

// TestPackagesIndex checks that packages/index.json lists every package
// with the layout `vanta get` expects, and that installing through it from
// a monorepo-shaped source vendors only the package directory.
func TestPackagesIndex(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("packages", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx registryIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("packages/index.json: %v", err)
	}
	if len(idx.Packages) != len(officialPackages) {
		t.Fatalf("index lists %d packages, want %d", len(idx.Packages), len(officialPackages))
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := copyTree("packages", filepath.Join(repo, "packages")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0644)
	local := registryIndex{Packages: map[string]registryPackage{}}
	for _, name := range officialPackages {
		p, ok := idx.Packages[name]
		if !ok {
			t.Fatalf("index is missing %q", name)
		}
		v, ok := p.Versions[p.Latest]
		if !ok || v.Dir != "packages/"+name || !strings.HasPrefix(v.VCS, "https://") {
			t.Fatalf("index entry for %q: latest %q -> %+v", name, p.Latest, v)
		}
		manifest, err := os.ReadFile(filepath.Join("packages", name, "vanta.toml"))
		if err != nil || !strings.Contains(string(manifest), `version = "`+p.Latest+`"`) {
			t.Fatalf("packages/%s/vanta.toml does not declare version %s", name, p.Latest)
		}
		v.VCS = repo
		local.Packages[name] = registryPackage{Latest: p.Latest, Versions: map[string]registryVersion{p.Latest: v}}
	}
	localData, _ := json.Marshal(local)
	indexPath := filepath.Join(root, "index.json")
	os.WriteFile(indexPath, localData, 0644)
	t.Setenv("VANTA_REGISTRY", indexPath)
	app := filepath.Join(root, "app")
	os.MkdirAll(app, 0755)
	os.WriteFile(filepath.Join(app, "vanta.toml"), []byte("name = \"app\"\nversion = \"0.0.1\"\n"), 0644)
	t.Chdir(app)
	for _, name := range officialPackages {
		var out, errBuf bytes.Buffer
		if rc := cmdGet([]string{name}, &out, &errBuf); rc != 0 {
			t.Fatalf("vanta get %s: rc=%d %s", name, rc, errBuf.String())
		}
		if _, err := os.Stat(filepath.Join(app, "vendor", name, name+".vt")); err != nil {
			t.Fatalf("vendor/%s/%s.vt missing: %v", name, name, err)
		}
		for _, stray := range []string{"packages", "main.go"} {
			if _, err := os.Stat(filepath.Join(app, "vendor", name, stray)); err == nil {
				t.Fatalf("vendor/%s contains %s from outside the package directory", name, stray)
			}
		}
	}
	src := `import "cli"
import "csv"
import "linalg"
import "router"
let p = cli.parse(cli.command("x", "").flag_int("n", "n", 1, ""), ["-n", "3"]).unwrap()
let rows = csv.parse("a,b\n1,2\n").unwrap()
let r = router.new().get("/u/:id", fn(req: Request) -> Response { return router.text(200, req.params["id"] ?? "") })
print(p.get_int("n"), len(rows), linalg.trace(linalg.identity(4)), router.dispatch(r, router.request("GET", "/u/7", "")).body)
`
	out, err := runVMSrc(src, app)
	if err != nil {
		t.Fatalf("using vendored packages: %v", err)
	}
	if out != "3 2 4 7\n" {
		t.Fatalf("vendored packages: got %q", out)
	}
}

// packageFixHelper and packageFixMain reproduce, in miniature, the compiler
// and runtime bugs found while writing the packages (each line of output
// below used to fail on at least one backend).
const packageFixHelper = `import "math"

fn describe(xs: list<int>) -> string {
    print("helper sees", len(xs))
    return str(math.sqrt(16.0))
}

fn noop() {}

fn quit() {
    exit(3)
}
`

const packageFixMain = `import "helper"
import "array"

struct Grid { n: int, data: array<f64> }
struct Box { name: string, items: list<int> }

fn bump(g: &mut Grid) -> void {
    g.data[1] = g.data[1] + 1.5
}

fn say(s: string) -> void {
    print(s)
}

fn shout() {
    say("void tail")
}

fn parity(x: int) -> Result<int, string> {
    if x % 2 == 0 {
        return Ok(x)
    }
    return Err("odd")
}

print(helper.describe([1, 2, 3]))
helper.noop()
let mut g = Grid(n: 2, data: array.f64([1.0, 2.0]))
bump(&mut g)
print(g.data[1])
let a = array.f64([1.0, 2.0])
let mut b = copy(a)
b[0] = 9.0
print(a[0], b[0])
let x: any = Box(name: "b", items: [1, 2])
let y: any = Box(name: "b", items: [1, 2])
print(x == y)
let xs = [1, 2]
if !xs.contains(3) {
    print("no 3")
}
shout()
match parity(4) {
    Ok(v) => print("even", v),
    Err(e) => print(e),
}
`

func TestPackageCompilerFixes(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "helper.vt"), []byte(packageFixHelper), 0644)
	want := "helper sees 3\n4\n3.5\n1 9\ntrue\nno 3\nvoid tail\neven 4\n"
	// a module that imports a module (interp deadlock), builtins inside
	// module functions (VM "cannot call none"), an empty fn body (interp
	// "extern function"), array<f64> struct fields and copy() (native),
	// struct == through any, !list.contains, a void tail call and a
	// top-level match statement (native compile errors)
	for name, run := range map[string]func(string, string) (string, error){
		"interp": runInterpSrc, "vm": runVMSrc, "native": runNativeSrc,
	} {
		out, err := run(packageFixMain, dir)
		if err == errNativeSkip {
			continue
		}
		if err != nil || out != want {
			t.Errorf("%s: err=%v\n got: %q\nwant: %q", name, err, out, want)
		}
	}
	// exit() inside a module function on the VM
	main := filepath.Join(dir, "quit.vt")
	os.WriteFile(main, []byte("import \"helper\"\nhelper.quit()\n"), 0644)
	var out, errBuf bytes.Buffer
	if rc := runMain([]string{"run", main}, strings.NewReader(""), &out, &errBuf); rc != 3 {
		t.Errorf("exit(3) in a module: rc=%d stderr=%s", rc, errBuf.String())
	}
	// `vanta test` and `vanta test .` search the current directory
	os.WriteFile(filepath.Join(dir, "x_test.vt"), []byte("fn test_x() { assert(true) }\n"), 0644)
	t.Chdir(dir)
	for _, p := range []string{".", "./"} {
		files, err := discoverTestFiles([]string{p})
		if err != nil || len(files) != 1 {
			t.Errorf("discoverTestFiles(%q) = %v, %v", p, files, err)
		}
	}
}
