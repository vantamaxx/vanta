# HTTP/2 (and HTTP/3) — per-backend capability (verified)

Vanta's `http` module has three independent implementations: Go stdlib
`net/http` for the interpreter/VM (`compiler/nethttp.go`) and for
`--native` (the prelude template in `prelude.go`), and a hand-written
C/OpenSSL runtime for `--opt` (`opt_rt_net.go` +
`opt_sys_codegen.go`). Their HTTP/2 behaviour differs, so this file states
what is actually negotiated on the wire, per backend. "Verified" below
means `go test -run TestHTTP2Backends .` (see *Method*) observed the stated
protocol **server-side** — the test handler records Go's `r.Proto` for
every request; nothing here is inferred from client behaviour alone.

## Matrix

| Capability | interp | VM (`--fast`) | native (`--native`) | opt (`--opt`) | freestanding |
|---|---|---|---|---|---|
| HTTP/2 client over TLS (`https` URLs) | ✅ negotiates `HTTP/2.0` | ✅ `HTTP/2.0` | ✅ `HTTP/2.0` | ❌ **HTTP/1.1 only** (see below) | ❌ (`http` module rejected) |
| HTTP/1.1 client (plain `http`, TLS fallback) | ✅ | ✅ | ✅ | ✅ | ❌ |
| HTTP/2 server (`http.listen`) | ❌ plain HTTP/1.1 only | ❌ | ❌ | ❌ | ❌ |
| HTTP/2 server push | ❌ no API | ❌ | ❌ | ❌ | ❌ |
| WebSocket API | ❌ none (separate feature; not HTTP/2) | ❌ | ❌ | ❌ | ❌ |
| HTTP/3 / QUIC client or server | ❌ | ❌ | ❌ | ❌ | ❌ |

`resp.proto` (new) reports the protocol a response actually arrived over
on every backend that serves `http`: `"HTTP/2.0"`, `"HTTP/1.1"`,
`"HTTP/1.0"`, or `""` for a locally built `http.response(...)`. On
interp/VM/native it is Go's `http.Response.Proto`; on `--opt` it is the
status-line token from the C parser. Response `==` on interp/VM compares
status/body/headers only (`compiler/value.go` `valuesEqual`) — treat
`proto` as observational metadata, not identity.

## Why the Go backends speak HTTP/2

The interpreter/VM client is `&http.Client{Timeout: 30s}` with the default
transport (`compiler/nethttp.go` `SecHTTPClient`); `--native` uses
`http.DefaultClient` (`prelude.go` `pHTTPDo`). Neither sets a custom
`Transport` or `TLSClientConfig`, so Go's stdlib applies its default:
over TLS it offers ALPN `h2` first, then `http/1.1`, and speaks HTTP/2
when the server selects `h2` (falling back to HTTP/1.1 otherwise).
Cleartext `http://` never upgrades — Go does not do h2c here — so plain
URLs are HTTP/1.1. Vanta exposes no transport/TLS knobs: there is no way
to force or disable HTTP/2, pin ALPN, or supply custom roots from Vanta
code (the test harness does so from Go only to trust its own test
certificate; production builds use the platform trust store exactly as a
Go program would — note Go ignores `SSL_CERT_FILE` on darwin/windows,
where `crypto/x509` uses the OS trust store).

## Why `--opt` is HTTP/1.1-only (precisely)

The C runtime is a manual HTTP/1.1 implementation: it writes an
`HTTP/1.1` request line and parses status line, headers and chunked
framing itself (`opt_rt_net.go`), and its TLS handshake offers exactly
one ALPN protocol, `http/1.1` (`opt_sys_codegen.go`,
`SSL_set_alpn_protos`) — there is no `nghttp2` usage anywhere in the tree.
Consequences, all verified against Go's h2-capable TLS test server:

- An h2-capable server that also accepts `http/1.1` (the overwhelming
  common case, including Go's own server) works fine — the request just
  arrives as HTTP/1.1 (`r.Proto == "HTTP/1.1"` server-side, `alpn` empty).
- An **h2-only** server (ALPN offering only `h2`) cannot complete the
  handshake with an `--opt` client at all.
- Its server side likewise parses only HTTP/1.0/HTTP/1.1 request lines
  and answers `HTTP/1.1 …`.

When an OpenSSL is found at build time (the `optProbeOpenSSL` probe:
pkg-config, then `/opt/homebrew`, `/usr/local`, `/usr`), `--opt` HTTPS
works over OpenSSL with ALPN `http/1.1` and Go-style error texts; without
one, `https` fails cleanly with
`https is not supported by the --opt backend (TLS unavailable)`.
`SSL_CERT_FILE`/`SSL_CERT_DIR` are honoured via OpenSSL's default verify
paths on every platform.

### Would nghttp2 fix `--opt`? (assessed, not wired)

On the audit host, `pkg-config --exists nghttp2` fails and there is no
Homebrew nghttp2 keg or headers under the prefixes the OpenSSL probe
searches — so today the probe pattern would find nothing to link. Even
where nghttp2 is installed, wiring it is not a small patch: offer `h2`
in ALPN (keeping `http/1.1` as fallback), and when the server selects
`h2`, drive an nghttp2 client session over the existing OpenSSL socket
(submit headers/body, pump `SSL_read`/`SSL_write` under the current
deadline machinery, collect `:status`/headers/data via callbacks, map
failures to the Go-style error texts the runtime otherwise mirrors,
re-negotiate per redirect hop) — a substantial new optional system
dependency in the C runtime. Until that is done deliberately, this page
documents the limitation instead of implying h2 support: `--opt` HTTPS
is verified-working HTTP/1.1, not HTTP/2.

## Servers, push, WebSockets

`http.listen(addr, handler)` binds a **cleartext** listener on every
backend: there is no TLS-serving API (`ListenAndServeTLS` equivalent
does not exist), so a Vanta server cannot accept HTTP/2 connections at
all — Go backends serve it as ordinary HTTP/1.1, `--opt` with its own
1.1 parser. Server push (real or deprecated) has no API surface.
WebSockets are unrelated to HTTP/2 (they run over an HTTP/1.1 Upgrade,
or RFC 8441 over h2) and Vanta has no WebSocket client or server API on
any backend today; anything WebSocket-shaped must be hand-rolled over
raw `net` TCP.

## HTTP/3 assessment (documentation only)

No backend speaks HTTP/3 or QUIC. The Go backends use only the standard
library (`go.mod` has zero dependencies; the stdlib has no HTTP/3
client), and the `--opt` runtime is TCP+TLS only. What integration would
require:

- **Go backends:** an external QUIC stack (e.g. quic-go's `http3`
  transport) — a new module dependency (ending the zero-dependency,
  single-static-binary property), wired into *both* client copies
  (`compiler/nethttp.go` and the `prelude.go` template, which must stay
  in parity), plus UDP reachability, ALPN `h3` and Alt-Svc discovery.
- **`--opt`:** a complete QUIC + TLS 1.3 implementation linked into the
  C runtime (e.g. quiche-class), i.e. a much larger step than the nghttp2
  work above; nothing in the current OpenSSL configuration used here
  provides a QUIC client.

Not planned against current demand; revisit only if h2 coverage alone
stops being the bottleneck.

## Method

`TestHTTP2Backends` in `http2_test.go` starts an `httptest` TLS server
with `EnableHTTP2 = true` whose handler records `r.Proto` and
`r.TLS.NegotiatedProtocol`, then runs the same Vanta program
(`http.get` + print `status`, `body`, `resp.proto`) on each backend and
asserts both the Vanta-visible proto and the server-side record
(`HTTP/2.0`/`h2` for interp/VM/native, `HTTP/1.1` for `--opt`). A direct
Go client sanity leg gates the test (`t.Skip` if h2 setup is unavailable
in the environment), native/opt legs skip individually without a Go/C
toolchain or OpenSSL, and `TestHTTPProtoPlainControl` checks the plain
HTTP control (`HTTP/1.1` both sides). Certificate trust in the test is
harness-only (transport swap in-process, a harness `init()` file for the
native binary, `SSL_CERT_FILE` for OpenSSL) and does not change the
production code paths under test.
