// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Code generation for the re, net, http and proc modules in the --opt
// backend. The C runtimes live in opt_rt_re.go and opt_rt_net.go; this file
// maps Vanta values onto them:
//
//	regex          VRegex*        listener  VListener*    conn VConn*
//	http-server    VHttpServer*   http-request VHttpReq*  http-response VHttpResp*
//	proc result    VProcRes*      (a map<string, any> in the interpreter)
//
// re.find / regex.find / regex.groups produce plain values or none in the
// interpreter (never some(...)), so their option type carries Name "raw":
// it prints, converts and compares like the interpreter's bare value.

type optSys struct {
	mods        map[string]bool   // imported system modules
	httpAliases map[string]bool   // names the http module is imported under
	handlerFns  map[string]bool   // fn declarations passed to http.listen
	handlerLams map[*FnExpr]bool  // lambdas passed to http.listen
	handlerBody map[*Stmt]bool    // first statement of each handler fn body
	hdrHelpers  map[string]string // map C type -> header conversion helper suffix
	adaptSeq    int
}

var (
	optTRegex    = &VType{Kind: "regex"}
	optTHTTPReq  = &VType{Kind: "http-request"}
	optTHTTPResp = &VType{Kind: "http-response"}
	optTProcRes  = &VType{Kind: "procres"}
	optTHdrMap   = mapOf(tString, tString)
)

func optRawOpt(elem *VType) *VType { return &VType{Kind: "option", Elem: elem, Name: "raw"} }

func optIsRawOpt(t *VType) bool { return t != nil && t.Kind == "option" && t.Name == "raw" }

func optIsSysKind(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "regex", "listener", "conn", "http-server", "http-request", "http-response", "procres":
		return true
	}
	return false
}

// sysUseModule records an `import "re"` (etc.) and returns false for modules
// this file does not handle.
func (g *optCodegen) sysUseModule(d *ImportStmt) bool {
	switch d.Path {
	case "re", "net", "http", "proc":
	default:
		return false
	}
	if g.opts.Freestanding {
		g.fail(d.GetSpan(), "module %q is not supported in --freestanding mode", d.Path)
	}
	if g.sys == nil {
		g.sys = &optSys{mods: map[string]bool{}, httpAliases: map[string]bool{}, handlerFns: map[string]bool{},
			handlerLams: map[*FnExpr]bool{}, handlerBody: map[*Stmt]bool{}, hdrHelpers: map[string]string{}}
	}
	g.sys.mods[d.Path] = true
	if d.Path == "http" {
		alias := d.Alias
		if alias == "" {
			alias = strings.TrimSuffix(filepath.Base(d.Path), filepath.Ext(d.Path))
		}
		g.sys.httpAliases[alias] = true
		g.sysScanHandlers()
	}
	return true
}

// sysScanHandlers finds the functions passed to http.listen so their
// parameter is typed http-request and their result http-response.
func (g *optCodegen) sysScanHandlers() {
	fnDecls := map[string]*FnDecl{}
	lists := [][]Stmt{g.prog}
	optWalkAllStmts(g.prog, func(st Stmt) {
		switch d := st.(type) {
		case *FnDecl:
			fnDecls[d.Name] = d
			lists = append(lists, d.Body)
		case *ImplDecl:
			for _, m := range d.Methods {
				lists = append(lists, m.Body)
			}
		}
	})
	seen := map[*FnExpr]bool{}
	for i := 0; i < len(lists); i++ {
		optWalkExprs(lists[i], func(e Expr) {
			switch ex := e.(type) {
			case *FnExpr:
				if !seen[ex] {
					seen[ex] = true
					lists = append(lists, ex.Body)
				}
			case *CallExpr:
				if !g.sysIsHTTPListen(ex) {
					return
				}
				switch h := ex.Args[1].(type) {
				case *FnExpr:
					g.sys.handlerLams[h] = true
				case *VarExpr:
					if fd := fnDecls[h.Name]; fd != nil {
						g.sys.handlerFns[h.Name] = true
						if len(fd.Body) > 0 {
							g.sys.handlerBody[&fd.Body[0]] = true
						}
					}
				}
			}
		})
	}
}

func (g *optCodegen) sysIsHTTPListen(ce *CallExpr) bool {
	if len(ce.Args) != 2 {
		return false
	}
	fe, ok := ce.Fn.(*FieldExpr)
	if !ok || fe.Name != "listen" {
		return false
	}
	mv, ok := fe.Obj.(*VarExpr)
	return ok && g.sys.httpAliases[mv.Name]
}

// optWalkAllStmts visits every statement, including nested function bodies.
func optWalkAllStmts(stmts []Stmt, visit func(Stmt)) {
	for _, st := range stmts {
		visit(st)
		switch d := st.(type) {
		case *FnDecl:
			optWalkAllStmts(d.Body, visit)
		case *BlockStmt:
			optWalkAllStmts(d.Stmts, visit)
		case *WhileStmt:
			optWalkAllStmts(d.Body, visit)
		case *ForStmt:
			optWalkAllStmts(d.Body, visit)
		case *ImplDecl:
			for _, m := range d.Methods {
				optWalkAllStmts(m.Body, visit)
			}
		}
	}
}

// sysRuntimeC is spliced after the base runtime header.
func (g *optCodegen) sysRuntimeC() string {
	if g.sys == nil {
		return ""
	}
	var b strings.Builder
	if g.sys.mods["re"] {
		b.WriteString(optRegexRuntime())
	}
	if g.sys.mods["net"] || g.sys.mods["http"] || g.sys.mods["proc"] {
		b.WriteString(optNetRuntime())
		b.WriteString(optTLSRuntimeC())
	}
	return b.String()
}

// optTLSRuntimeC is the OpenSSL client behind https in --opt. It is spliced
// after the net runtime (whose VRtBuf / vrt_wait_fd it uses) and compiles to
// nothing unless the build defined VRT_HAVE_OPENSSL (see optProbeOpenSSL in
// opt_codegen.go); without OpenSSL, https keeps its "TLS unavailable" error.
// Error texts mirror Go's net/http + crypto/tls where feasible.
func optTLSRuntimeC() string { return optRtTLSC }

const optRtTLSC = `
// ---- HTTPS client (OpenSSL; only when VRT_HAVE_OPENSSL) ----
#ifdef VRT_HAVE_OPENSSL
#include <openssl/x509.h>
#include <openssl/x509v3.h>

static SSL_CTX* vrt_tls_ctx_g = NULL;
static pthread_once_t vrt_tls_once = PTHREAD_ONCE_INIT;
// The leaf cert is captured through the verify callback: after a handshake
// aborted for a verification failure, SSL_get1_peer_certificate returns NULL.
typedef struct { X509* leaf; } VRTlsCapture;
static int vrt_tls_ex_idx = -1;
static void vrt_tls_ex_free(void* parent, void* ptr, CRYPTO_EX_DATA* ad, int idx, long argl, void* argp) {
    (void)parent; (void)ad; (void)idx; (void)argl; (void)argp;
    VRTlsCapture* cap = (VRTlsCapture*)ptr;
    if (cap) {
        if (cap->leaf) X509_free(cap->leaf);
        free(cap);
    }
}
static int vrt_tls_verify_cb(int pre_ok, X509_STORE_CTX* ctx) {
    SSL* ssl = (SSL*)X509_STORE_CTX_get_ex_data(ctx, SSL_get_ex_data_X509_STORE_CTX_idx());
    if (ssl && vrt_tls_ex_idx >= 0 && X509_STORE_CTX_get_error_depth(ctx) == 0) {
        VRTlsCapture* cap = (VRTlsCapture*)SSL_get_ex_data(ssl, vrt_tls_ex_idx);
        X509* c = X509_STORE_CTX_get_current_cert(ctx);
        if (cap && c && !cap->leaf) {
            cap->leaf = c;
            X509_up_ref(c);
        }
    }
    return pre_ok;
}
static X509* vrt_tls_captured_leaf(SSL* ssl) {
    if (vrt_tls_ex_idx < 0) return NULL;
    VRTlsCapture* cap = (VRTlsCapture*)SSL_get_ex_data(ssl, vrt_tls_ex_idx);
    return cap ? cap->leaf : NULL;
}
static void vrt_tls_init_ctx(void) {
    vrt_tls_ex_idx = SSL_get_ex_new_index(0, NULL, NULL, NULL, vrt_tls_ex_free);
    SSL_CTX* ctx = SSL_CTX_new(TLS_client_method());
    if (!ctx) return;
    SSL_CTX_set_verify(ctx, SSL_VERIFY_PEER, vrt_tls_verify_cb);
    SSL_CTX_set_default_verify_paths(ctx);
#ifdef TLS1_2_VERSION
    SSL_CTX_set_min_proto_version(ctx, TLS1_2_VERSION);
#endif
    vrt_tls_ctx_g = ctx;
}
static SSL_CTX* vrt_tls_ctx(void) {
    pthread_once(&vrt_tls_once, vrt_tls_init_ctx);
    return vrt_tls_ctx_g;
}

static bool vrt_tls_is_ip(const char* h) {
    unsigned char b[16];
    return inet_pton(AF_INET, h, b) == 1 || inet_pton(AF_INET6, h, b) == 1;
}

// Pop the oldest OpenSSL error and append Go-style text for it.
static void vrt_tls_format_error(VRtBuf* out) {
    unsigned long er = ERR_get_error();
    const char* r = er ? ERR_reason_error_string(er) : NULL;
    if (!r) r = "";
    if (strstr(r, "http request") || strstr(r, "wrong version") || strstr(r, "record layer failure") ||
        strstr(r, "packet length too long") || strstr(r, "invalid record") || strstr(r, "bad record type") ||
        strstr(r, "unexpected record")) {
        vrt_buf_str(out, "tls: first record does not look like a TLS handshake");
    } else if (strstr(r, "alert")) {
        if (strstr(r, "protocol version")) vrt_buf_str(out, "remote error: tls: protocol version not supported");
        else if (strstr(r, "unknown ca")) vrt_buf_str(out, "remote error: tls: unknown certificate authority");
        else if (strstr(r, "access denied")) vrt_buf_str(out, "remote error: tls: access denied");
        else if (strstr(r, "internal error")) vrt_buf_str(out, "remote error: tls: internal error");
        else if (strstr(r, "decode error")) vrt_buf_str(out, "remote error: tls: decode error");
        else if (strstr(r, "decrypt")) vrt_buf_str(out, "remote error: tls: bad record MAC");
        else vrt_buf_str(out, "remote error: tls: handshake failure");
    } else if (strstr(r, "unsupported protocol") || strstr(r, "no protocols available")) {
        vrt_buf_str(out, "tls: server selected unsupported protocol version");
    } else {
        vrt_buf_str(out, "tls: handshake failure");
    }
    while (ERR_get_error()) { /* drain */ }
}

static void vrt_tls_fmt_time(const ASN1_TIME* t, char* out, size_t n) {
    out[0] = 0;
    if (!t) return;
#if OPENSSL_VERSION_NUMBER >= 0x10101000L
    struct tm tmv;
    if (ASN1_TIME_to_tm(t, &tmv)) {
        strftime(out, n, "%Y-%m-%dT%H:%M:%SZ", &tmv);
        return;
    }
#endif
    BIO* bio = BIO_new(BIO_s_mem());
    if (!bio) return;
    if (ASN1_TIME_print(bio, t) == 1) {
        char* p = NULL;
        long len = BIO_get_mem_data(bio, &p);
        if (len > 0 && (size_t)len < n) { memcpy(out, p, (size_t)len); out[len] = 0; }
    }
    BIO_free(bio);
}
static void vrt_tls_now(char* out, size_t n) {
    time_t now = time(NULL);
    struct tm g;
    gmtime_r(&now, &g);
    strftime(out, n, "%Y-%m-%dT%H:%M:%SZ", &g);
}

// Go's wildcard rule: "*.example.com" matches "foo.example.com" only.
static bool vrt_tls_wild_match(const char* pat, const char* host) {
    if (pat[0] != '*' || pat[1] != '.') return strcmp(pat, host) == 0;
    const char* suffix = pat + 1; // ".example.com"
    size_t hl = strlen(host), sl = strlen(suffix);
    if (hl <= sl) return false;
    if (strcmp(host + hl - sl, suffix) != 0) return false;
    // exactly one label before the suffix
    return memchr(host, '.', hl - sl) == NULL;
}

static X509* vrt_tls_peer_cert(SSL* ssl) {
    X509* c = vrt_tls_captured_leaf(ssl);
    if (c) { X509_up_ref(c); return c; }
#if OPENSSL_VERSION_NUMBER >= 0x30000000L
    return SSL_get1_peer_certificate(ssl);
#else
    return SSL_get_peer_certificate(ssl);
#endif
}

// Append "tls: failed to verify certificate: x509: ..." for verify result vfy.
static void vrt_tls_cert_error(SSL* ssl, const char* hostname, long vfy, VRtBuf* err) {
    vrt_buf_str(err, "tls: failed to verify certificate: ");
    X509* cert = vrt_tls_peer_cert(ssl);
    if (vfy == X509_V_ERR_CERT_HAS_EXPIRED && cert) {
        char now[32], after[64];
        vrt_tls_now(now, sizeof now);
        vrt_tls_fmt_time(X509_getm_notAfter(cert), after, sizeof after);
        vrt_buf_fmt(err, "x509: certificate has expired or is not yet valid: current time %s is after %s", now, after);
    } else if (vfy == X509_V_ERR_CERT_NOT_YET_VALID && cert) {
        char now[32], before[64];
        vrt_tls_now(now, sizeof now);
        vrt_tls_fmt_time(X509_getm_notBefore(cert), before, sizeof before);
        vrt_buf_fmt(err, "x509: certificate has expired or is not yet valid: current time %s is before %s", now, before);
    } else if (cert && (vfy == X509_V_ERR_HOSTNAME_MISMATCH
#ifdef X509_V_ERR_IP_ADDRESS_MISMATCH
                         || vfy == X509_V_ERR_IP_ADDRESS_MISMATCH
#endif
                         )) {
        VRtBuf dns = {0}, ips = {0};
        int ndns = 0, nips = 0;
        GENERAL_NAMES* sans = (GENERAL_NAMES*)X509_get_ext_d2i(cert, NID_subject_alt_name, NULL, NULL);
        if (sans) {
            int cnt = sk_GENERAL_NAME_num(sans);
            for (int i = 0; i < cnt; i++) {
                GENERAL_NAME* gn = sk_GENERAL_NAME_value(sans, i);
                if (gn->type == GEN_DNS) {
                    const unsigned char* d = ASN1_STRING_get0_data(gn->d.dNSName);
                    int ln = ASN1_STRING_length(gn->d.dNSName);
                    if (ln > 0) { if (ndns++) vrt_buf_str(&dns, ", "); vrt_buf_add(&dns, d, ln); }
                } else if (gn->type == GEN_IPADD) {
                    const unsigned char* d = ASN1_STRING_get0_data(gn->d.ip);
                    int ln = ASN1_STRING_length(gn->d.ip);
                    char ipb[INET6_ADDRSTRLEN];
                    const char* s = NULL;
                    if (ln == 4) s = inet_ntop(AF_INET, d, ipb, sizeof ipb);
                    else if (ln == 16) s = inet_ntop(AF_INET6, d, ipb, sizeof ipb);
                    if (s) { if (nips++) vrt_buf_str(&ips, ", "); vrt_buf_str(&ips, s); }
                }
            }
            sk_GENERAL_NAME_pop_free(sans, GENERAL_NAME_free);
        }
        if (vrt_tls_is_ip(hostname)) {
            if (nips == 0) vrt_buf_fmt(err, "x509: cannot validate certificate for %s because it doesn't contain any IP SANs", hostname);
            else vrt_buf_fmt(err, "x509: certificate is valid for %.*s, not %s", (int)ips.n, ips.p ? ips.p : "", hostname);
        } else if (ndns > 0) {
            vrt_buf_fmt(err, "x509: certificate is valid for %.*s, not %s", (int)dns.n, dns.p ? dns.p : "", hostname);
        } else {
            char cn[256];
            int cnlen = X509_NAME_get_text_by_NID(X509_get_subject_name(cert), NID_commonName, cn, sizeof cn);
            if (cnlen <= 0) {
                vrt_buf_fmt(err, "x509: certificate is not valid for any names, but wanted to match %s", hostname);
            } else if (vrt_tls_wild_match(cn, hostname)) {
                vrt_buf_str(err, "x509: certificate relies on legacy Common Name field, use SANs instead");
            } else {
                vrt_buf_fmt(err, "x509: certificate is valid for %s, not %s", cn, hostname);
            }
        }
        vrt_buf_free(&dns);
        vrt_buf_free(&ips);
    } else {
        vrt_buf_str(err, "x509: certificate signed by unknown authority");
    }
    if (cert) X509_free(cert);
}

// TLS handshake on a connected fd. Returns the SSL* (BIO_NOCLOSE: caller still
// owns and closes fd; free with SSL_free) or NULL with err filled (Go-style,
// without the op/url prefix). *timed_out is set when the deadline passed.
static SSL* vrt_tls_handshake(int fd, const char* hostname, const char* addr, int64_t deadline, VRtBuf* err, bool* timed_out) {
    if (timed_out) *timed_out = false;
    SSL_CTX* ctx = vrt_tls_ctx();
    if (!ctx) { vrt_buf_str(err, "tls: handshake failure"); return NULL; }
    SSL* ssl = SSL_new(ctx);
    if (!ssl) { vrt_buf_str(err, "tls: handshake failure"); return NULL; }
    BIO* bio = BIO_new_socket(fd, BIO_NOCLOSE);
    SSL_set_bio(ssl, bio, bio);
    if (vrt_tls_ex_idx >= 0) {
        VRTlsCapture* cap = (VRTlsCapture*)calloc(1, sizeof(VRTlsCapture));
        if (cap) SSL_set_ex_data(ssl, vrt_tls_ex_idx, cap);
    }
    if (!vrt_tls_is_ip(hostname)) SSL_set_tlsext_host_name(ssl, hostname);
    {
        X509_VERIFY_PARAM* param = SSL_get0_param(ssl);
        if (param) {
#ifdef X509_CHECK_FLAG_NO_PARTIAL_WILDCARDS
            X509_VERIFY_PARAM_set_hostflags(param, X509_CHECK_FLAG_NO_PARTIAL_WILDCARDS);
#endif
            if (vrt_tls_is_ip(hostname)) {
                unsigned char ipb[16];
                int iplen = 0;
                if (inet_pton(AF_INET, hostname, ipb) == 1) iplen = 4;
                else if (inet_pton(AF_INET6, hostname, ipb) == 1) iplen = 16;
                if (iplen) X509_VERIFY_PARAM_set1_ip(param, ipb, (size_t)iplen);
            } else {
                X509_VERIFY_PARAM_set1_host(param, hostname, 0);
            }
        }
    }
    {
        static const unsigned char alpn[] = {8, 'h', 't', 't', 'p', '/', '1', '.', '1'};
        SSL_set_alpn_protos(ssl, alpn, (unsigned)sizeof alpn);
    }
    int fl = fcntl(fd, F_GETFL, 0);
    if (fl >= 0) fcntl(fd, F_SETFL, fl | O_NONBLOCK);
    int rr = 0, serr = 0;
    for (;;) {
        ERR_clear_error();
        rr = SSL_connect(ssl);
        if (rr == 1) break;
        serr = SSL_get_error(ssl, rr);
        if (serr == SSL_ERROR_WANT_READ || serr == SSL_ERROR_WANT_WRITE) {
            int w = vrt_wait_fd(fd, serr == SSL_ERROR_WANT_READ ? POLLIN : POLLOUT, deadline);
            if (w == 0) { if (timed_out) *timed_out = true; break; }
            if (w < 0 && errno != EINTR) { serr = SSL_ERROR_SYSCALL; break; }
            continue;
        }
        break;
    }
    if (fl >= 0) fcntl(fd, F_SETFL, fl);
    if (timed_out && *timed_out) { SSL_free(ssl); return NULL; }
    long vfy = SSL_get_verify_result(ssl);
    if (vfy != X509_V_OK) {
        vrt_tls_cert_error(ssl, hostname, vfy, err);
        SSL_free(ssl);
        return NULL;
    }
    if (rr != 1) {
        if (serr == SSL_ERROR_ZERO_RETURN) {
            vrt_buf_str(err, "EOF");
        } else if (serr == SSL_ERROR_SYSCALL) {
            if (ERR_peek_error() == 0 && rr == 0) {
                vrt_buf_str(err, "EOF");
            } else if (errno != 0) {
                vrt_buf_fmt(err, "read tcp ->%s: read: ", addr);
                vrt_buf_errno(err, errno);
                ERR_clear_error();
            } else {
                vrt_buf_str(err, "EOF");
            }
        } else {
            vrt_tls_format_error(err);
        }
        SSL_free(ssl);
        return NULL;
    }
    return ssl;
}

// Write all bytes over TLS. Returns 0, an errno, or -1 on a TLS error.
static int vrt_tls_write_all(SSL* ssl, const char* p, int64_t n) {
    while (n > 0) {
        int chunk = n > (1 << 20) ? (1 << 20) : (int)n;
        ERR_clear_error();
        int w = SSL_write(ssl, p, chunk);
        if (w > 0) { p += w; n -= w; continue; }
        int e = SSL_get_error(ssl, w);
        if (e == SSL_ERROR_WANT_READ || e == SSL_ERROR_WANT_WRITE) continue;
        if (e == SSL_ERROR_SYSCALL && errno == EINTR) continue;
        if (e == SSL_ERROR_SYSCALL) return errno ? errno : EIO;
        ERR_clear_error();
        return -1;
    }
    return 0;
}

// Read some decrypted bytes. Returns 1 data (*out_n), 0 EOF, -1 timeout,
// -2 syscall error (*err_out = errno), -3 TLS error (errbuf filled).
static int vrt_tls_read_some(SSL* ssl, int fd, int64_t deadline, char* buf, int64_t cap, ssize_t* out_n, int* err_out, VRtBuf* errbuf) {
    for (;;) {
        if (!SSL_has_pending(ssl) && deadline > 0) {
            int w = vrt_wait_fd(fd, POLLIN, deadline);
            if (w == 0) return -1;
            if (w < 0) { *err_out = errno; return -2; }
        }
        ERR_clear_error();
        int n = SSL_read(ssl, buf, (int)cap);
        if (n > 0) { *out_n = n; return 1; }
        int e = SSL_get_error(ssl, n);
        if (e == SSL_ERROR_WANT_READ || e == SSL_ERROR_WANT_WRITE) {
            int w = vrt_wait_fd(fd, e == SSL_ERROR_WANT_READ ? POLLIN : POLLOUT, deadline);
            if (w == 0) return -1;
            if (w < 0 && errno != EINTR) { *err_out = errno; return -2; }
            continue;
        }
        if (e == SSL_ERROR_ZERO_RETURN) return 0;
        if (e == SSL_ERROR_SYSCALL) {
            if (n == 0) return 0;
            if (errno == EINTR) continue;
            *err_out = errno;
            return -2;
        }
        vrt_tls_format_error(errbuf);
        return -3;
    }
}
#endif
`

func (g *optCodegen) sysModOf(e Expr) string {
	if g.sys == nil {
		return ""
	}
	if ve, ok := e.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil {
			switch v.isMod {
			case "re", "net", "http", "proc":
				return v.isMod
			}
		}
	}
	return ""
}

// sysTypeOf overrides the static type of system-module expressions (nil: no opinion).
func (g *optCodegen) sysTypeOf(e Expr) *VType {
	if g.sys == nil {
		return nil
	}
	switch ex := e.(type) {
	case *VarExpr:
		// variables keep the backend type (the checker only knows option / map)
		if v := g.lookupVar(ex.Name); v != nil && (optIsRawOpt(v.typ) || optIsSysKind(v.typ)) {
			if optIsRawOpt(v.typ) && g.chk != nil && g.chk.narrowUses[ex] != nil {
				return v.typ.Elem // narrowed by the checker (`if m != none`)
			}
			return v.typ
		}
	case *CallExpr:
		if ve, ok := ex.Fn.(*VarExpr); ok {
			if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "fn" && (optIsRawOpt(v.typ.Ret) || optIsSysKind(v.typ.Ret)) {
				return v.typ.Ret
			}
			return nil
		}
		fe, ok := ex.Fn.(*FieldExpr)
		if !ok {
			return nil
		}
		if mod := g.sysModOf(fe.Obj); mod != "" {
			switch mod + "." + fe.Name {
			case "re.find":
				return optRawOpt(tString)
			case "re.compile":
				return optTRegex
			case "proc.run", "proc.run_shell":
				return optTProcRes
			}
			return nil
		}
		ot := g.typeOf(fe.Obj)
		if ot.Kind == "regex" {
			switch fe.Name {
			case "find":
				return optRawOpt(tString)
			case "groups":
				return optRawOpt(listOf(tString))
			}
		}
		if g.sysUntyped(e) {
			if ot.Kind == "ref" && ot.Elem != nil {
				ot = ot.Elem
			}
			// HTTP handlers take an untyped request in the checker: type
			// methods on values derived from it from their backend type.
			switch ot.Kind {
			case "string", "list", "map":
				if mt := g.chk.methodTypeOn(ot, fe.Name); mt != nil && mt.Kind == "fn" && mt.Ret != nil && mt.Ret.Kind != "any" && !optHasAny(mt.Ret) {
					return mt.Ret
				}
			}
		}
	case *ListLit:
		for _, el := range ex.Elems {
			if et := g.typeOf(el); optIsRawOpt(et) || optIsSysKind(et) {
				return listOf(et)
			}
		}
	case *BinaryExpr:
		if ex.Op == "??" {
			if lt := g.typeOf(ex.Left); optIsRawOpt(lt) {
				return lt.Elem
			}
		}
	case *FnExpr:
		if g.sys.handlerLams[ex] {
			return fnType([]*VType{optTHTTPReq}, optTHTTPResp)
		}
	case *IndexExpr:
		ot := g.typeOf(ex.Obj)
		if g.sysUntyped(e) {
			if ot.Kind == "ref" && ot.Elem != nil {
				ot = ot.Elem
			}
			switch {
			case ot.Kind == "map" && ot.Val != nil && !optHasAny(ot.Val):
				return ot.Val
			case ot.Kind == "list" && ot.Elem != nil && !optHasAny(ot.Elem):
				return ot.Elem
			case ot.Kind == "string":
				return tString
			}
		}
		if ot.Kind == "procres" {
			if sl, ok := ex.Index.(*StringLit); ok {
				switch sl.Val {
				case "status":
					return tInt
				case "stdout", "stderr":
					return tString
				}
			}
		}
	case *FieldExpr:
		ot := g.typeOf(ex.Obj)
		switch ot.Kind {
		case "http-request":
			switch ex.Name {
			case "method", "path", "body":
				return tString
			case "headers":
				return optTHdrMap
			}
		case "http-response":
			switch ex.Name {
			case "status":
				return tInt
			case "body":
				return tString
			case "headers":
				return optTHdrMap
			}
		}
	}
	return nil
}

// sysUntyped reports whether the checker gave e no useful static type.
func (g *optCodegen) sysUntyped(e Expr) bool {
	t := g.types[e]
	return t == nil || optHasAny(t)
}

func optHasAny(t *VType) bool {
	if t == nil || t.Kind == "any" {
		return true
	}
	switch t.Kind {
	case "list", "option":
		return optHasAny(t.Elem)
	case "map":
		return optHasAny(t.Key) || optHasAny(t.Val)
	}
	return false
}

func (g *optCodegen) sysParamType(fnName string, idx int) *VType {
	if g.sys != nil && idx == 0 && g.sys.handlerFns[fnName] {
		return optTHTTPReq
	}
	return nil
}

func (g *optCodegen) sysRetType(body []Stmt) *VType {
	if g.sys != nil && len(body) > 0 && g.sys.handlerBody[&body[0]] {
		return optTHTTPResp
	}
	return nil
}

func (g *optCodegen) sysCType(t *VType) string {
	switch t.Kind {
	case "regex":
		return "VRegex*"
	case "listener":
		return "VListener*"
	case "conn":
		return "VConn*"
	case "http-server":
		return "VHttpServer*"
	case "http-request":
		return "VHttpReq*"
	case "http-response":
		return "VHttpResp*"
	case "procres":
		return "VProcRes*"
	}
	return ""
}

// sysStr renders a system value (or raw option) the way vantaStr does.
func (g *optCodegen) sysStr(code string, t *VType, quoted bool, span Span) string {
	switch t.Kind {
	case "regex":
		return "v_re_str(" + code + ")"
	case "listener":
		return `v_str_lit("<listener>", 10)`
	case "conn":
		return `v_str_lit("<conn>", 6)`
	case "http-server":
		return `v_str_lit("<http-server>", 13)`
	case "http-request":
		return "v_http_req_str(" + code + ")"
	case "http-response":
		return "v_http_resp_str(" + code + ")"
	case "procres":
		return "v_proc_res_str(" + code + ")"
	case "option":
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(t, span), tmp, code))
		switch {
		case t.Elem.Kind == "string" && quoted:
			return fmt.Sprintf("(%s.some ? v_re_quote(%s.val) : v_str_lit(\"none\", 4))", tmp, tmp)
		case t.Elem.Kind == "string":
			return fmt.Sprintf("(%s.some ? %s.val : v_str_lit(\"none\", 4))", tmp, tmp)
		case t.Elem.Kind == "list":
			return fmt.Sprintf("(%s.some ? v_re_list_str(%s.val) : v_str_lit(\"none\", 4))", tmp, tmp)
		}
	}
	g.fail(span, "cannot convert a value of type %s to a string in --opt", t)
	return ""
}

func (g *optCodegen) sysPrint(w *strings.Builder, code string, t *VType, span Span, quoted bool) bool {
	if !optIsSysKind(t) && !optIsRawOpt(t) {
		return false
	}
	cur := g.cur
	g.cur = w
	s := g.sysStr(code, t, quoted, span)
	g.cur = cur
	fmt.Fprintf(w, "    v_print_str(%s);\n", s)
	return true
}

// sysConvert handles conversions into the handler result type.
func (g *optCodegen) sysConvert(code string, from, to *VType, span Span) (string, bool) {
	if to.Kind != "http-response" || from.Kind == "http-response" {
		return "", false
	}
	switch from.Kind {
	case "string":
		return "v_http_resp_text(" + code + ")", true
	case "int":
		return "v_http_resp_text(v_i64_str(" + code + "))", true
	case "float":
		return "v_http_resp_text(v_f64_str(" + code + "))", true
	case "bool":
		return "v_http_resp_text(v_bool_str(" + code + "))", true
	case "none", "void":
		return "v_http_resp_none()", true
	}
	if optIsSysKind(from) || optIsRawOpt(from) {
		return "v_http_resp_text(" + g.sysStr(code, from, false, span) + ")", true
	}
	g.fail(span, "an HTTP handler returning %s is not supported in --opt", from)
	return "", false
}

// sysHdrHelpers emits map<string,string> <-> header array conversions for a map C type.
func (g *optCodegen) sysHdrHelpers(span Span) string {
	mc := g.cType(optTHdrMap, span)
	if _, ok := g.sys.hdrHelpers[mc]; ok {
		return mc
	}
	g.sys.hdrHelpers[mc] = mc
	fmt.Fprintf(&g.fnDecls, "static %s vsys_hdr_map_%s(int64_t n, const VStr* k, const VStr* v);\n", mc, mc)
	fmt.Fprintf(&g.fnDefs, `static %[1]s vsys_hdr_map_%[1]s(int64_t n, const VStr* k, const VStr* v) {
    %[1]s m = %[1]s_new();
    for (int64_t i = 0; i < n; i++) %[1]s_set(&m, k[i], v[i]);
    return m;
}
`, mc)
	fmt.Fprintf(&g.fnDecls, "static int64_t vsys_hdr_pairs_%s(%s m, VStr** k, VStr** v);\n", mc, mc)
	fmt.Fprintf(&g.fnDefs, `static int64_t vsys_hdr_pairs_%[1]s(%[1]s m, VStr** k, VStr** v) {
    int64_t* ord = %[1]s_order(m);
    *k = vrt_arena_strs(m.len);
    *v = vrt_arena_strs(m.len);
    for (int64_t i = 0; i < m.len; i++) { (*k)[i] = m.keys[ord[i]]; (*v)[i] = m.vals[ord[i]]; }
    free(ord);
    return m.len;
}
`, mc)
	return mc
}

// sysHeaderArg evaluates an optional headers argument into (n, keys, vals) C expressions.
func (g *optCodegen) sysHeaderArg(a Expr, span Span) (string, string, string) {
	if a == nil {
		return "0", "NULL", "NULL"
	}
	if _, ok := a.(*NilLit); ok {
		return "0", "NULL", "NULL"
	}
	if dl, ok := a.(*DictLit); ok && len(dl.Keys) == 0 {
		return "0", "NULL", "NULL"
	}
	at := g.typeOf(a)
	if at.Kind != "map" || at.Key == nil || at.Key.Kind != "string" || at.Val == nil || at.Val.Kind != "string" {
		g.fail(span, "HTTP headers must be a map<string, string> in --opt (got %s)", at)
	}
	mc := g.sysHdrHelpers(span)
	n, k, v := g.temp(), g.temp(), g.temp()
	g.emit(fmt.Sprintf("    VStr* %s; VStr* %s; int64_t %s = vsys_hdr_pairs_%s(%s, &%s, &%s);", k, v, n, mc, g.genExpr(a), k, v))
	return n, k, v
}

// sysArgs evaluates call arguments into temporaries, left to right.
func (g *optCodegen) sysArgs(ex *CallExpr, want []*VType, span Span) []string {
	out := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		if i >= len(want) || want[i] == nil {
			continue
		}
		if at := g.typeOf(a); at.Kind != "any" && !(at.Kind == want[i].Kind && (at.Kind != "list" || at.Elem == nil || at.Elem.Kind == "any" || at.Elem.Kind == want[i].Elem.Kind)) {
			g.fail(a.GetSpan(), "%s: argument %d must be %s, got %s", optCallName(ex), i+1, want[i], at)
		}
		code := g.genExprAs(a, want[i], span)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(want[i], span), tmp, code))
		out[i] = tmp
	}
	return out
}

func optCallName(ex *CallExpr) string {
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		if ve, ok := fe.Obj.(*VarExpr); ok {
			return ve.Name + "." + fe.Name
		}
		return fe.Name
	}
	return "call"
}

func (g *optCodegen) sysNeedArgs(ex *CallExpr, what string, lo, hi int, span Span) {
	if len(ex.Args) < lo || len(ex.Args) > hi {
		if lo == hi {
			g.fail(span, "%s expects %d argument(s), got %d", what, lo, len(ex.Args))
		}
		g.fail(span, "%s expects %d-%d arguments, got %d", what, lo, hi, len(ex.Args))
	}
}

func (g *optCodegen) sysOptOf(found, val string, elem *VType, span Span) string {
	return fmt.Sprintf("(%s){.some = %s, .val = %s}", g.cType(optionOf(elem), span), found, val)
}

// sysGenCall generates module calls, methods on system values and the
// str/int builtins applied to them. ok=false leaves the call to genCall.
func (g *optCodegen) sysGenCall(ex *CallExpr, span Span) (string, bool) {
	if g.sys == nil {
		return "", false
	}
	if ve, ok := ex.Fn.(*VarExpr); ok && len(ex.Args) == 1 {
		if g.lookupVar(ve.Name) != nil {
			return "", false // a user definition shadows the builtin
		}
		at := g.typeOf(ex.Args[0])
		if !optIsSysKind(at) && !optIsRawOpt(at) {
			return "", false
		}
		switch ve.Name {
		case "str", "__vanta_str":
			return g.sysStr(g.genExpr(ex.Args[0]), at, false, span), true
		case "len":
			if at.Kind == "procres" {
				g.emit("    (void)(" + g.genExpr(ex.Args[0]) + ");")
				return "3LL", true
			}
		case "int":
			if optIsRawOpt(at) && at.Elem.Kind == "string" {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(at, span), tmp, g.genExpr(ex.Args[0])))
				g.emit(fmt.Sprintf("    if (!%s.some) vrt_rt_error(\"cannot convert none to int\");", tmp))
				return fmt.Sprintf("vrt_s2i(%s.val)", tmp), true
			}
		}
		return "", false
	}
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return "", false
	}
	if mod := g.sysModOf(fe.Obj); mod != "" {
		return g.sysModCall(mod, fe.Name, ex, span), true
	}
	rt := g.typeOf(fe.Obj)
	if optIsRawOpt(rt) {
		g.fail(span, "%s has no method '%s' (re.find / groups return a plain value or none)", rt.Elem, fe.Name)
	}
	if !optIsSysKind(rt) {
		return "", false
	}
	recv := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.sysCType(rt), recv, g.genExpr(fe.Obj)))
	method := func(params ...*VType) []string {
		g.sysNeedArgs(ex, rt.Kind+"."+fe.Name, len(params), len(params), span)
		return g.sysArgs(ex, params, span)
	}
	switch rt.Kind {
	case "regex":
		switch fe.Name {
		case "match":
			a := method(tString)
			return fmt.Sprintf("v_re_is_match(%s, %s)", recv, a[0]), true
		case "find":
			a := method(tString)
			val, found := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    VStr %s; bool %s = v_re_find(%s, %s, &%s);", val, found, recv, a[0], val))
			return g.sysOptOf(found, val, tString, span), true
		case "find_all":
			a := method(tString)
			return fmt.Sprintf("v_re_find_all(%s, %s)", recv, a[0]), true
		case "groups":
			a := method(tString)
			val, found := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    VVec_str %s; bool %s = v_re_groups(%s, %s, &%s);", val, found, recv, a[0], val))
			return g.sysOptOf(found, val, listOf(tString), span), true
		case "replace":
			a := method(tString, tString)
			return fmt.Sprintf("v_re_replace(%s, %s, %s)", recv, a[0], a[1]), true
		case "split":
			a := method(tString)
			return fmt.Sprintf("v_re_split(%s, %s)", recv, a[0]), true
		}
	case "listener":
		switch fe.Name {
		case "accept":
			method()
			return fmt.Sprintf("v_listener_accept(%s)", recv), true
		case "addr":
			method()
			return fmt.Sprintf("v_listener_addr(%s)", recv), true
		case "close":
			method()
			return fmt.Sprintf("v_listener_close(%s)", recv), true
		}
	case "conn":
		switch fe.Name {
		case "read":
			a := method(tInt)
			return fmt.Sprintf("v_conn_read(%s, %s)", recv, a[0]), true
		case "read_line":
			method()
			return fmt.Sprintf("v_conn_read_line(%s)", recv), true
		case "write":
			a := method(tString)
			return fmt.Sprintf("v_conn_write(%s, %s)", recv, a[0]), true
		case "close":
			method()
			return fmt.Sprintf("v_conn_close(%s)", recv), true
		}
	case "http-server":
		switch fe.Name {
		case "addr":
			method()
			return fmt.Sprintf("v_http_server_addr(%s)", recv), true
		case "close":
			method()
			return fmt.Sprintf("v_http_server_close(%s)", recv), true
		}
	}
	g.fail(span, "%s has no method '%s'", rt.Kind, fe.Name)
	return "", false
}

func (g *optCodegen) sysModCall(mod, name string, ex *CallExpr, span Span) string {
	call := func(params ...*VType) []string {
		g.sysNeedArgs(ex, mod+"."+name, len(params), len(params), span)
		return g.sysArgs(ex, params, span)
	}
	switch mod {
	case "re":
		switch name {
		case "compile":
			a := call(tString)
			return fmt.Sprintf("v_re_compile(%s)", a[0])
		case "match":
			a := call(tString, tString)
			return fmt.Sprintf("v_re_is_match(v_re_compile(%s), %s)", a[0], a[1])
		case "find":
			a := call(tString, tString)
			val, found := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    VStr %s; bool %s = v_re_find(v_re_compile(%s), %s, &%s);", val, found, a[0], a[1], val))
			return g.sysOptOf(found, val, tString, span)
		case "find_all":
			a := call(tString, tString)
			return fmt.Sprintf("v_re_find_all(v_re_compile(%s), %s)", a[0], a[1])
		case "replace":
			a := call(tString, tString, tString)
			return fmt.Sprintf("v_re_replace(v_re_compile(%s), %s, %s)", a[0], a[1], a[2])
		}
	case "net":
		switch name {
		case "listen":
			a := call(tString)
			return fmt.Sprintf("v_net_listen(%s)", a[0])
		case "dial":
			a := call(tString)
			return fmt.Sprintf("v_net_dial(%s)", a[0])
		}
	case "proc":
		switch name {
		case "run":
			a := call(listOf(tString))
			return fmt.Sprintf("v_proc_run(%s)", a[0])
		case "run_shell":
			a := call(tString)
			return fmt.Sprintf("v_proc_run_shell(%s)", a[0])
		}
	case "http":
		switch name {
		case "get":
			a := call(tString)
			return fmt.Sprintf("v_http_get(%s)", a[0])
		case "post":
			g.sysNeedArgs(ex, "http.post", 2, 3, span)
			a := g.sysArgs(ex, []*VType{tString, tString}, span)
			var hdr Expr
			if len(ex.Args) == 3 {
				hdr = ex.Args[2]
			}
			n, k, v := g.sysHeaderArg(hdr, span)
			return fmt.Sprintf("v_http_post(%s, %s, %s, %s, %s)", a[0], a[1], n, k, v)
		case "response":
			g.sysNeedArgs(ex, "http.response", 2, 3, span)
			if st := g.typeOf(ex.Args[0]); st.Kind != "int" {
				g.fail(span, "http.response status must be an int in --opt (got %s)", st)
			}
			a := g.sysArgs(ex, []*VType{tInt, tString}, span)
			var hdr Expr
			if len(ex.Args) == 3 {
				hdr = ex.Args[2]
			}
			n, k, v := g.sysHeaderArg(hdr, span)
			return fmt.Sprintf("v_http_response(%s, %s, %s, %s, %s)", a[0], a[1], n, k, v)
		case "listen":
			g.sysNeedArgs(ex, "http.listen", 2, 2, span)
			if fx, ok := ex.Args[1].(*FnExpr); ok {
				g.sys.handlerLams[fx] = true
			}
			a := g.sysArgs(ex, []*VType{tString}, span)
			return fmt.Sprintf("v_http_listen(%s, %s)", a[0], g.sysHandler(ex.Args[1], span))
		}
	}
	g.fail(span, "stdlib call %s.%s is not supported in --opt", mod, name)
	return "0"
}

// sysHandler turns a Vanta function value into a VHttpHandler, adapting its
// result to an http-response when it returns something else.
func (g *optCodegen) sysHandler(h Expr, span Span) string {
	ft := g.typeOf(h)
	if ve, ok := h.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "fn" {
			ft = v.typ
		}
	}
	if ft == nil || ft.Kind != "fn" || len(ft.Params) != 1 || ft.Params[0].Kind != "http-request" {
		g.fail(span, "http.listen handler must be a function taking the request (got %s)", ft)
	}
	fnC := g.cType(ft, span)
	val := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", fnC, val, g.genExpr(h)))
	ret := ft.Ret
	if ret != nil && ret.Kind == "http-response" {
		return fmt.Sprintf("(VHttpHandler){%s.fn, %s.env}", val, val)
	}
	g.sys.adaptSeq++
	name := fmt.Sprintf("vsys_handler_%d", g.sys.adaptSeq)
	var body string
	if ret == nil || ret.Kind == "void" || ret.Kind == "any" {
		body = "    f->fn(f->env, r);\n    return v_http_resp_none();\n"
	} else {
		conv, _ := g.sysConvert("f->fn(f->env, r)", ret, optTHTTPResp, span)
		body = "    return " + conv + ";\n"
	}
	fmt.Fprintf(&g.fnDecls, "static VHttpResp* %s(void* e, VHttpReq* r);\n", name)
	fmt.Fprintf(&g.fnDefs, "static VHttpResp* %s(void* e, VHttpReq* r) {\n    %s* f = (%s*)e;\n%s}\n", name, fnC, fnC, body)
	env := g.temp()
	g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s;", fnC, env, fnC, fnC, env, val))
	return fmt.Sprintf("(VHttpHandler){%s, %s}", name, env)
}

// sysGenExpr covers field access on requests/responses, proc results and
// match over raw options. ok=false leaves the expression to genExpr.
func (g *optCodegen) sysGenExpr(e Expr) (string, bool) {
	if g.sys == nil {
		return "", false
	}
	span := e.GetSpan()
	switch ex := e.(type) {
	case *FieldExpr:
		ot := g.typeOf(ex.Obj)
		if ot.Kind != "http-request" && ot.Kind != "http-response" {
			if optIsRawOpt(ot) || optIsSysKind(ot) {
				g.fail(span, "%s has no field '%s'", ot.Kind, ex.Name)
			}
			return "", false
		}
		oc := g.genExpr(ex.Obj)
		switch ex.Name {
		case "body":
			return fmt.Sprintf("(%s)->body", oc), true
		case "method", "path":
			if ot.Kind == "http-request" {
				return fmt.Sprintf("(%s)->%s", oc, ex.Name), true
			}
		case "status":
			if ot.Kind == "http-response" {
				return fmt.Sprintf("(%s)->status", oc), true
			}
		case "headers":
			mc := g.sysHdrHelpers(span)
			tmp := g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s;", g.sysCType(ot), tmp, oc))
			return fmt.Sprintf("vsys_hdr_map_%s(%s->nh, %s->hk, %s->hv)", mc, tmp, tmp, tmp), true
		}
		g.fail(span, "%s has no field '%s'", ot.Kind, ex.Name)
	case *IndexExpr:
		ot := g.typeOf(ex.Obj)
		if ot.Kind != "procres" {
			return "", false
		}
		if sl, ok := ex.Index.(*StringLit); ok {
			switch sl.Val {
			case "status":
				return fmt.Sprintf("(%s)->status", g.genExpr(ex.Obj)), true
			case "stdout":
				return fmt.Sprintf("(%s)->out", g.genExpr(ex.Obj)), true
			case "stderr":
				return fmt.Sprintf("(%s)->err", g.genExpr(ex.Obj)), true
			}
		}
		g.fail(span, "a proc result can only be indexed with \"status\", \"stdout\" or \"stderr\" in --opt")
	case *MatchExpr:
		if st := g.typeOf(ex.Scr); optIsRawOpt(st) {
			g.fail(span, "match on the result of re.find / groups is not supported (it is a plain value or none, not an option); compare with none instead")
		}
	}
	return "", false
}
