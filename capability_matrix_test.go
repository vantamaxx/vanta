// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vanta/compiler"
)

// TestCapabilityMatrixVerified probes the load-bearing claims of
// docs/capability-matrix.md (and the related docs/http2.md status) against
// the current compiler, per backend, so doc/code drift fails CI instead of
// silently rotting. Each subtest maps to matrix rows/notes:
//
//   - AllBackendParity: math.pow/** parity, simd.backend() strings,
//     len(set) (free vs method), sort()/sorted() semantics (in-place sort
//     returning the receiver vs copy-returning sorted()), the --opt
//     method forms (m.keys(), s.split(), xs.pop()), random seed/randint.
//   - FreestandingRejections: generators/fibers/defer/bigint(+decimal)
//     clean errors, arith positive control, the enum-print C-compile bug.
//   - OptFreeFunctionGaps: free keys/values/split/pop/bool fail in --opt
//     with `undefined variable` while the checker and interp/VM accept
//     them; default `vanta build` falls back opt->native; explicit
//     --opt unsupported-feature failures exit 3 (not 1).
//   - RandomChoiceShuffleOpt: choice/shuffle rejected in --opt, working
//     on interp/VM/native.
//   - HTTP2Status: Go backends negotiate HTTP/2.0 over TLS (server-side
//     r.Proto + ALPN h2), --opt stays HTTP/1.1; resp.proto agrees.
//   - NoCheckScope: --no-check skips the checker on VM/interp only;
//     --opt still type-checks.
//   - CheckSingleFile: `vanta check` examines exactly one file; extra
//     arguments are silently ignored.
//
// Successful claims are batched into one tiny program per backend to keep
// the whole test well under two minutes. Native/opt legs skip when the
// Go/C toolchain (or OpenSSL for the opt https leg) is unavailable;
// freestanding rejections are transpile-level (no clang needed).

const cmxParitySrc = `
import "math"
import "simd"
import "random"
print(math.pow(2.0, 10.0), 2.0 ** 10.0, 2 ** 10, math.pow(9.0, 0.5))
print(simd.backend())
let s = set(1, 2, 2)
print(s.len())
try { print(len(s)) } catch e { print("threw") }
let mut xs = [3, 1, 2]
let ys = sorted(xs)
print(xs, ys)
let r = xs.sort()
print(xs, r)
print(xs.sorted(), [3, 1, 2].sort())
let m = {"a": 1, "b": 2}
print(m.keys(), m.values(), "a,b".split(","))
let mut ys2 = [1, 2, 3]
print(ys2.pop(), ys2)
random.seed(42)
print(random.randint(5, 5), random.rand() >= 0.0)
`

// cmxParityWant is cmxParitySrc's expected output; simdBackend and
// lenSetFree are the two documented per-backend divergences.
func cmxParityWant(simdBackend, lenSetFree string) string {
	return "1024 1024 1024 3\n" +
		simdBackend + "\n" +
		"2\n" +
		lenSetFree + "\n" +
		"[3, 1, 2] [1, 2, 3]\n" +
		"[1, 2, 3] [1, 2, 3]\n" +
		"[1, 2, 3] [1, 2, 3]\n" +
		"[\"a\", \"b\"] [1, 2] [\"a\", \"b\"]\n" +
		"3 [1, 2]\n" +
		"5 true\n"
}

const cmxRandSrc = `
import "random"
random.seed(42)
let mut xs = [4, 3, 2, 1]
print(random.choice([10, 20, 30]))
random.shuffle(xs)
print(sorted(xs), len(xs))
`

func cmxRunOptSrc(t *testing.T, src string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "cmx_opt_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("compileOptBinary failed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("opt binary failed: %v (stderr=%q)", err, stderr.String())
	}
	return stdout.String()
}

func cmxOptCompileErr(t *testing.T, src string) error {
	t.Helper()
	return compileOptBinary(src, "test.vt", filepath.Join(t.TempDir(), "cmx_opt_prog"))
}

func cmxRunMain(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	rc := runMain(args, strings.NewReader(""), &stdout, &stderr)
	return rc, stdout.String(), stderr.String()
}

func cmxWriteFile(t *testing.T, name, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCapabilityMatrixVerified(t *testing.T) {
	if errs := checkSrc(cmxParitySrc); len(errs) > 0 {
		t.Fatalf("parity probe must check cleanly: %v", errs)
	}

	t.Run("AllBackendParity", func(t *testing.T) {
		wantGo := cmxParityWant("go-runtime", "2")
		t.Run("interp", func(t *testing.T) {
			out, err := runInterpSrc(cmxParitySrc, "")
			if err != nil {
				t.Fatalf("interp: %v", err)
			}
			if out != wantGo {
				t.Errorf("interp parity probe:\n got %q\nwant %q", out, wantGo)
			}
		})
		t.Run("vm", func(t *testing.T) {
			out, err := runVMSrc(cmxParitySrc, "")
			if err != nil {
				t.Fatalf("vm: %v", err)
			}
			if out != wantGo {
				t.Errorf("vm parity probe:\n got %q\nwant %q", out, wantGo)
			}
		})
		t.Run("native", func(t *testing.T) {
			if _, err := exec.LookPath("go"); err != nil {
				t.Skip("go toolchain not available")
			}
			out, err := runNativeSrc(cmxParitySrc, "")
			if err == errNativeSkip {
				t.Skip("go toolchain not available")
			}
			if err != nil {
				t.Fatalf("native: %v", err)
			}
			want := cmxParityWant("native-go", "2")
			if out != want {
				t.Errorf("native parity probe:\n got %q\nwant %q", out, want)
			}
		})
		t.Run("opt", func(t *testing.T) {
			if !sysHaveCC() {
				t.Skip("no C compiler in PATH")
			}
			out := cmxRunOptSrc(t, cmxParitySrc)
			want := cmxParityWant("llvm-simd", "2")
			if out != want {
				t.Errorf("opt parity probe:\n got %q\nwant %q", out, want)
			}
		})
	})

	t.Run("FreestandingRejections", func(t *testing.T) {
		cases := []struct{ name, src, wantErr string }{
			{"generator", "fn gen() { yield 1 }\nfor x in gen() { print(x) }\n",
				"generators are not supported in --freestanding mode"},
			{"fiber", "let ch = chan[int](1)\nlet f = spawn { ch <- 21 return 7 }\nprint(<-ch, f.join())\n",
				"fibers and channels are not supported in --freestanding mode"},
			{"defer", "fn f() { defer print(\"d\")\nprint(\"body\") }\nf()\n",
				"defer is not supported in --freestanding mode"},
			{"bigint", "print(bigint(\"99\") + 1)\n",
				"bigint and decimal are not supported in --freestanding mode"},
			{"decimal", "print(decimal(\"1.5\") * 2)\n",
				"bigint and decimal are not supported in --freestanding mode"},
		}
		for _, tc := range cases {
			if errs := checkSrc(tc.src); len(errs) > 0 {
				t.Fatalf("%s: probe must check cleanly (rejection is freestanding-only): %v", tc.name, errs)
			}
			prog, err := ParseSource(tc.src, "test.vt")
			if err != nil {
				t.Fatalf("%s: parse: %v", tc.name, err)
			}
			if _, _, err := TranspileOptCEx(prog, "test.vt", optBuildOpts{Freestanding: true}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: freestanding transpile error = %v, want substring %q", tc.name, err, tc.wantErr)
			}
			if _, _, err := TranspileOptCEx(prog, "test.vt", optBuildOpts{}); err != nil {
				t.Errorf("%s: non-freestanding opt transpile must succeed, got %v", tc.name, err)
			}
		}
		// Positive control: plain arithmetic must transpile freestanding.
		pos := "fn add(a: int, b: int) -> int { return a + b }\nprint(add(2, 3))\n"
		prog, err := ParseSource(pos, "test.vt")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := TranspileOptCEx(prog, "test.vt", optBuildOpts{Freestanding: true}); err != nil {
			t.Errorf("freestanding arithmetic positive control must transpile: %v", err)
		}
	})
	t.Run("FreestandingEnumPrintBug", func(t *testing.T) {
		if !sysHaveCC() {
			t.Skip("no C compiler in PATH")
		}
		// Matrix documents this as a bug (not a clean error): printing an
		// enum value under --opt --freestanding used to fail C compilation
		// on undeclared `fputs`; print helpers are now no-op stubs in
		// freestanding mode and the object builds (printing is elided).
		src := "enum C { Red, Green }\nprint(C.Red)\n"
		out := filepath.Join(t.TempDir(), "cmx_fs_enum.o")
		if err := compileOptArtifact(src, "test.vt", out, optBuildOpts{Freestanding: true}); err != nil {
			t.Fatalf("freestanding enum-print now builds, got err=%v", err)
		}
		if fi, err := os.Stat(out); err != nil || fi.Size() == 0 {
			t.Fatalf("freestanding object missing/empty: %v", err)
		}
	})

	t.Run("OptFreeFunctionGaps", func(t *testing.T) {
		cases := []struct{ name, src, interpVMOut string }{
			{"keys", "let m = {\"a\": 1}\nprint(keys(m))\n", "[\"a\"]\n"},
			{"values", "let m = {\"a\": 1}\nprint(values(m))\n", "[1]\n"},
			{"split", "print(split(\"a,b\", \",\"))\n", "[\"a\", \"b\"]\n"},
			{"pop", "let mut xs = [1, 2]\nprint(pop(xs))\n", "2\n"},
			{"bool", "print(bool(1), bool(0))\n", "true false\n"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if errs := checkSrc(tc.src); len(errs) > 0 {
					t.Fatalf("checker must accept free %s: %v", tc.name, errs)
				}
				for _, run := range []struct {
					name string
					fn   func(string, string) (string, error)
				}{{"interp", runInterpSrc}, {"vm", runVMSrc}} {
					out, err := run.fn(tc.src, "")
					if err != nil {
						t.Fatalf("%s: %v", run.name, err)
					}
					if out != tc.interpVMOut {
						t.Errorf("%s free %s: got %q, want %q", run.name, tc.name, out, tc.interpVMOut)
					}
				}
				// --opt now desugars free keys/values/split/pop/bool to
				// their method forms (backend-consistency fix); the
				// binary must run and match interp/VM output.
				if !sysHaveCC() {
					t.Skip("no C compiler in PATH")
				}
				f := cmxWriteFile(t, tc.name+".vt", tc.src)
				bin := filepath.Join(t.TempDir(), "cmx_free_"+tc.name)
				rc, _, stderr := cmxRunMain("build", "--opt", f, "-o", bin)
				if rc != 0 {
					t.Fatalf("opt free %s build rc=%d stderr=%q", tc.name, rc, stderr)
				}
				out, err := exec.Command(bin).Output()
				if err != nil || string(out) != tc.interpVMOut {
					t.Errorf("opt free %s: got %q err=%v, want %q", tc.name, out, err, tc.interpVMOut)
				}
			})
		}
		t.Run("ExitCodesAndFallback", func(t *testing.T) {
			if !sysHaveCC() {
				t.Skip("no C compiler in PATH")
			}
			keysFile := cmxWriteFile(t, "keys.vt", "let m = {\"a\": 1}\nprint(keys(m))\n")
			outBin := filepath.Join(t.TempDir(), "keys_opt_bin")
			rc, _, stderr := cmxRunMain("build", "--opt", keysFile, "-o", outBin)
			if rc != 0 {
				t.Errorf("explicit build --opt on free keys (now supported): rc=%d, want 0; stderr=%q", rc, stderr)
			}
			badFile := cmxWriteFile(t, "bad.vt", "let x: int = \"hi\"\nprint(x)\n")
			rc, _, stderr = cmxRunMain("build", "--opt", badFile, "-o", outBin)
			if rc != exitCompile {
				t.Errorf("explicit build --opt on checker error: rc=%d, want %d (exitCompile); stderr=%q", rc, exitCompile, stderr)
			}
			if _, err := exec.LookPath("go"); err != nil {
				t.Skip("go toolchain not available for fallback leg")
			}
			fbBin := filepath.Join(t.TempDir(), "keys_fb_bin")
			rc, _, stderr = cmxRunMain("build", keysFile, "-o", fbBin)
			if rc != 0 {
				t.Fatalf("default build (opt->native fallback) rc=%d, stderr=%q", rc, stderr)
			}
			if strings.Contains(stderr, "falling back to --native") {
				t.Errorf("default build fell back to native (%q); --opt now accepts free keys directly", stderr)
			}
			out, err := exec.Command(fbBin).Output()
			if err != nil || string(out) != "[\"a\"]\n" {
				t.Errorf("fallback binary output = %q, err=%v; want %q", out, err, "[\"a\"]\n")
			}
		})
	})

	t.Run("RandomChoiceShuffleOpt", func(t *testing.T) {
		if errs := checkSrc(cmxRandSrc); len(errs) > 0 {
			t.Fatalf("random probe must check cleanly: %v", errs)
		}
		const want = "10\n[1, 2, 3, 4] 4\n"
		for _, run := range []struct {
			name string
			fn   func(string, string) (string, error)
		}{{"interp", runInterpSrc}, {"vm", runVMSrc}} {
			out, err := run.fn(cmxRandSrc, "")
			if err != nil {
				t.Fatalf("%s: %v", run.name, err)
			}
			if out != want {
				t.Errorf("%s random choice/shuffle: got %q, want %q", run.name, out, want)
			}
		}
		t.Run("native", func(t *testing.T) {
			if _, err := exec.LookPath("go"); err != nil {
				t.Skip("go toolchain not available")
			}
			out, err := runNativeSrc(cmxRandSrc, "")
			if err == errNativeSkip {
				t.Skip("go toolchain not available")
			}
			if err != nil {
				t.Fatalf("native: %v", err)
			}
			if out != want {
				t.Errorf("native random choice/shuffle: got %q, want %q", out, want)
			}
		})
		for name, src := range map[string]string{
			"choice":  "import \"random\"\nprint(random.choice([1, 2]))\n",
			"shuffle": "import \"random\"\nlet mut xs = [1, 2]\nrandom.shuffle(xs)\n",
		} {
			err := cmxOptCompileErr(t, src)
			wantSub := fmt.Sprintf("random.%s not yet supported in --opt (use --native)", name)
			if err == nil || !strings.Contains(err.Error(), wantSub) {
				t.Errorf("opt random.%s: compile error = %v, want substring %q", name, err, wantSub)
			}
		}
	})

	t.Run("NoCheckScope", func(t *testing.T) {
		bad := cmxWriteFile(t, "badtype.vt", "let x: int = \"hi\"\nprint(x + 1)\n")
		rc, _, stderr := cmxRunMain("run", bad)
		if rc != 1 || !strings.Contains(stderr, "type mismatch") {
			t.Errorf("vm checked run: rc=%d stderr=%q, want checker type mismatch", rc, stderr)
		}
		rc, _, stderr = cmxRunMain("run", "--no-check", bad)
		if rc != 1 || !strings.Contains(stderr, "cannot add string and int") || strings.Contains(stderr, "type mismatch") {
			t.Errorf("vm --no-check run: rc=%d stderr=%q, want runtime error only (checker skipped)", rc, stderr)
		}
		rc, _, stderr = cmxRunMain("run", "--interp", "--no-check", bad)
		if rc != 1 || !strings.Contains(stderr, "cannot add string and int") || strings.Contains(stderr, "type mismatch") {
			t.Errorf("interp --no-check run: rc=%d stderr=%q, want runtime error only (checker skipped)", rc, stderr)
		}
		if !sysHaveCC() {
			t.Skip("no C compiler in PATH for opt leg")
		}
		rc, _, stderr = cmxRunMain("run", "--opt", "--no-check", bad)
		if rc != 1 || !strings.Contains(stderr, "type mismatch") {
			t.Errorf("opt --no-check run: rc=%d stderr=%q, want checker type mismatch (--opt still checks)", rc, stderr)
		}
	})

	t.Run("CheckSingleFile", func(t *testing.T) {
		good := cmxWriteFile(t, "good.vt", "print(\"ok\")\n")
		bad := cmxWriteFile(t, "bad.vt", "let x: int = \"hi\"\nprint(x)\n")
		rc, stdout, _ := cmxRunMain("check", good)
		if rc != 0 || !strings.Contains(stdout, ": ok") {
			t.Errorf("check good: rc=%d stdout=%q, want 0/ok", rc, stdout)
		}
		rc, _, stderr := cmxRunMain("check", good, bad)
		if rc != 0 {
			t.Errorf("check good bad: rc=%d, want 0 (extra args silently ignored); stderr=%q", rc, stderr)
		}
		rc, _, _ = cmxRunMain("check", good, filepath.Join(t.TempDir(), "missing.vt"))
		if rc != 0 {
			t.Errorf("check good <missing-extra>: rc=%d, want 0 (extra args silently ignored)", rc)
		}
		rc, _, stderr = cmxRunMain("check", bad, good)
		if rc != 1 || !strings.Contains(stderr, "type mismatch") {
			t.Errorf("check bad good: rc=%d stderr=%q, want 1/type mismatch (first file only)", rc, stderr)
		}
	})

	t.Run("HTTP2Status", func(t *testing.T) {
		// Cross-check docs/http2.md still states the probed status.
		doc, err := os.ReadFile(filepath.Join("docs", "http2.md"))
		if err != nil {
			t.Fatalf("read docs/http2.md: %v", err)
		}
		for _, want := range []string{"HTTP/2.0", "HTTP/1.1 only", "nghttp2"} {
			if !strings.Contains(string(doc), want) {
				t.Errorf("docs/http2.md missing %q (drift vs probed HTTP/2 status)", want)
			}
		}
		rec := &h2recorder{}
		ts := httptest.NewUnstartedServer(http.HandlerFunc(rec.handler))
		ts.EnableHTTP2 = true
		ts.StartTLS()
		defer ts.Close()

		pool := x509.NewCertPool()
		pool.AddCert(ts.Certificate())
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
		tr.ForceAttemptHTTP2 = true

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			t.Skipf("h2 server setup unavailable (direct Go request: %v)", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.Proto != "HTTP/2.0" {
			t.Skipf("h2 server setup unavailable (direct Go proto %q)", resp.Proto)
		}
		src := fmt.Sprintf("import \"http\"\nlet r = http.get(%q)\nprint(r.status, r.body, r.proto)\n", ts.URL+"/")
		if errs := checkSrc(src); len(errs) > 0 {
			t.Fatalf("checker rejects resp.proto program: %v", errs)
		}

		oldClient := compiler.SecHTTPClient
		compiler.SecHTTPClient = &http.Client{Transport: tr, Timeout: 30 * time.Second}
		defer func() { compiler.SecHTTPClient = oldClient }()
		t.Run("interp", func(t *testing.T) {
			before := rec.count()
			out, err := runInterpSrc(src, "")
			if err != nil {
				t.Fatalf("interp: %v (server records: %v)", err, rec.tail(before))
			}
			h2AssertLeg(t, rec, before, out, "200 h2-ok HTTP/2.0\n", "HTTP/2.0", "h2")
		})
		t.Run("vm", func(t *testing.T) {
			before := rec.count()
			out, err := runVMSrc(src, "")
			if err != nil {
				t.Fatalf("vm: %v (server records: %v)", err, rec.tail(before))
			}
			h2AssertLeg(t, rec, before, out, "200 h2-ok HTTP/2.0\n", "HTTP/2.0", "h2")
		})
		compiler.SecHTTPClient = oldClient

		t.Run("native", func(t *testing.T) {
			goBin, err := exec.LookPath("go")
			if err != nil {
				t.Skip("go toolchain not available")
			}
			prog, err := ParseSource(src, "test.vt")
			if err != nil {
				t.Fatal(err)
			}
			if errs := CheckProgram(prog, "test.vt"); len(errs) > 0 {
				t.Fatalf("checker: %v", errs)
			}
			goSrc, err := TranspileProgram(prog, "test.vt")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			pemText := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}))
			trustSrc := fmt.Sprintf(`package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
)

func init() {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(%q))
	tr := http.DefaultTransport.(*http.Transport)
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.RootCAs = pool
	tr.ForceAttemptHTTP2 = true
}
`, pemText)
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testprog\n\ngo 1.24\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(goSrc), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "trust_harness.go"), []byte(trustSrc), 0644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "prog")
			build := exec.Command(goBin, "build", "-o", bin, ".")
			build.Dir = dir
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("native build: %v\n%s", err, out)
			}
			before := rec.count()
			rctx, rcancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer rcancel()
			outB, err := exec.CommandContext(rctx, bin).CombinedOutput()
			if err != nil {
				t.Fatalf("native run: %v\n%s (server records: %v)", err, outB, rec.tail(before))
			}
			h2AssertLeg(t, rec, before, string(outB), "200 h2-ok HTTP/2.0\n", "HTTP/2.0", "h2")
		})

		t.Run("opt", func(t *testing.T) {
			if !sysHaveCC() {
				t.Skip("no C compiler in PATH")
			}
			if !sysOptOpenSSL() {
				t.Skip("OpenSSL probe found no usable OpenSSL (opt https unavailable; see docs/http2.md)")
			}
			certFile := filepath.Join(t.TempDir(), "cert.pem")
			pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
			if err := os.WriteFile(certFile, pemBytes, 0644); err != nil {
				t.Fatal(err)
			}
			before := rec.count()
			got, stderr, code := sysRunOpt(t, src, []string{"SSL_CERT_FILE=" + certFile})
			if code != 0 {
				t.Fatalf("opt run exit %d: %q %q (server records: %v)", code, got, stderr, rec.tail(before))
			}
			h2AssertLeg(t, rec, before, got, "200 h2-ok HTTP/1.1\n", "HTTP/1.1", "")
		})
	})
}
