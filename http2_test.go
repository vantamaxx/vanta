// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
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
	"sync"
	"testing"
	"time"

	"vanta/compiler"
)

// Empirical HTTP/2 capability checks (docs/http2.md). The ground truth is
// server-side: the httptest handler records r.Proto (and the TLS-negotiated
// ALPN protocol) for every request, and each backend's Vanta-level
// resp.proto is asserted against it. Legs whose toolchain is unavailable
// (no go, no C compiler, no OpenSSL for --opt) skip individually; if even a
// direct Go client cannot negotiate h2 with the test server, the whole
// test skips.

type h2ServerRec struct {
	proto string
	alpn  string
}

type h2recorder struct {
	mu   sync.Mutex
	recs []h2ServerRec
}

func (r *h2recorder) handler(w http.ResponseWriter, req *http.Request) {
	alpn := ""
	if req.TLS != nil {
		alpn = req.TLS.NegotiatedProtocol
	}
	r.mu.Lock()
	r.recs = append(r.recs, h2ServerRec{proto: req.Proto, alpn: alpn})
	r.mu.Unlock()
	io.WriteString(w, "h2-ok")
}

// since returns the records added after n, and the new total.
func (r *h2recorder) since(n int) ([]h2ServerRec, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]h2ServerRec{}, r.recs[n:]...), len(r.recs)
}

func (r *h2recorder) tail(n int) []h2ServerRec {
	got, _ := r.since(n)
	return got
}

func (r *h2recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.recs)
}

func h2AssertLeg(t *testing.T, rec *h2recorder, before int, out string, wantOut, wantProto, wantALPN string) {
	t.Helper()
	// wantALPN == "" means "don't assert the ALPN token" (the opt client
	// offers only http/1.1 and Go servers may leave NegotiatedProtocol
	// empty for it; r.Proto is the ground truth there).
	if out != wantOut {
		t.Fatalf("Vanta output = %q, want %q", out, wantOut)
	}
	got, _ := rec.since(before)
	if len(got) != 1 {
		t.Fatalf("server saw %d requests for this leg, want 1 (%v)", len(got), got)
	}
	if got[0].proto != wantProto {
		t.Fatalf("server-side r.Proto = %q, want %q", got[0].proto, wantProto)
	}
	if wantALPN != "" && got[0].alpn != wantALPN {
		t.Fatalf("server-side ALPN = %q, want %q", got[0].alpn, wantALPN)
	}
}

func TestHTTP2Backends(t *testing.T) {
	rec := &h2recorder{}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(rec.handler))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()

	// Trust + h2-attempting transport for the httptest cert. This is the
	// same shape as the production default (a clone of DefaultTransport,
	// which attempts HTTP/2 over TLS) with only the root pool narrowed to
	// the test certificate; subprocess legs get the trust via a harness
	// init() (--native) or SSL_CERT_FILE (--opt/OpenSSL).
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	tr.ForceAttemptHTTP2 = true

	// Sanity gate: if a plain Go client with this transport cannot speak
	// h2 to the test server, the environment cannot support this test.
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

	// --- interp + VM (in-process): swap in the trusting transport. ---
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

	// --- native (built binary): trust injected by a harness init() in an
	// extra file next to the transpiled program (same pattern as the
	// ffi.go harness in TestFFINativeLinking). Go itself ignores
	// SSL_CERT_FILE on darwin/windows (empty certFiles in
	// crypto/x509/root_{darwin,windows}.go), so env-based trust cannot
	// work there; the production code path under test (prelude
	// http.DefaultClient) is unchanged. ---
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
		cmd := exec.CommandContext(rctx, bin)
		cmd.Stdin = nil
		outB, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("native run: %v\n%s (server records: %v)", err, outB, rec.tail(before))
		}
		h2AssertLeg(t, rec, before, string(outB), "200 h2-ok HTTP/2.0\n", "HTTP/2.0", "h2")
	})

	// --- opt (C/OpenSSL runtime): ALPN offers only http/1.1, so the
	// server must record HTTP/1.1 even though it speaks h2. Trust via
	// SSL_CERT_FILE, which OpenSSL honors on every platform. ---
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
}

// Plain-HTTP control: proto must report (and be observed as) HTTP/1.1, so
// the field is not hard-coded to the h2 result above.
func TestHTTPProtoPlainControl(t *testing.T) {
	rec := &h2recorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer srv.Close()

	src := fmt.Sprintf("import \"http\"\nlet r = http.get(%q)\nprint(r.status, r.body, r.proto)\n", srv.URL+"/")
	if errs := checkSrc(src); len(errs) > 0 {
		t.Fatalf("checker: %v", errs)
	}
	for name, run := range map[string]func(string, string) (string, error){"interp": runInterpSrc, "vm": runVMSrc} {
		before := rec.count()
		out, err := run(src, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		h2AssertLeg(t, rec, before, out, "200 h2-ok HTTP/1.1\n", "HTTP/1.1", "")
	}
}
