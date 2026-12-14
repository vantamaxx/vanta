# Capability matrix — backend × feature (verified)

How to read this: **✅ supported** (probe ran and produced the claimed
result) · **❌ unsupported-with-error** (probe failed with a clean,
catchable or compile-time error) · **◐ partial** (works with a documented
restriction or divergence — see Notes) · **? unverified** (from docs/code
only; not probed in this audit — do not rely on it) · **—** not applicable.

Method: at this commit (HEAD `4819e32`) a locally built `vanta` binary ran
~24 small probe programs plus targeted follow-ups under each backend:
`--interp`, default VM (`run`), `build --native` + execute, `run --opt`,
and `build --opt --freestanding` (object production only; freestanding
objects are not runnable programs). Anything not probed is marked `?`.
Re-running the probes is part of `go test -run TestAgentBundleExamples .`
for the checkable subset (see `agent_bundle_test.go`).

| Feature | interp | VM (`--fast`) | native (`--native`) | opt (`--opt`) | freestanding (`--opt --freestanding`) |
|---|---|---|---|---|---|
| Core language (functions, closures incl. mutating captures, enums+exhaustive match, tuples, comprehensions, pipes) | ✅ | ✅ | ✅ | ✅ | ◐ (arith/enum/simd build; printing an enum value fails C compile — bug, see Notes) |
| Checked `int` arithmetic (overflow, div/mod by zero, shift range, `MinInt64/-1`, `int(float)` range) | ✅ | ✅ | ✅ | ✅ | ✅ (object builds; arithmetic probes compiled) |
| `wrapping_add/sub/mul`, width constructors (`int8`…) | ✅ | ✅ | ✅ | ✅ | ? |
| `bigint` / `decimal` (exact numerics) | ✅ | ✅ | ✅ | ✅ | ❌ (`bigint and decimal are not supported in --freestanding mode`) |
| Fixed arrays `[T; N]` (incl. `const N` lengths) | ✅ | ✅ | ✅ | ✅ | ? (value arrays compile under opt; freestanding object not probed) |
| Typed arrays `array<i64/f64/u8>` + `simd` kernels | ✅ | ✅ | ✅ | ✅ (`simd.backend()` = `"llvm-simd"`) | ✅ for `simd` arithmetic (object builds) |
| Generics (`fn f<T>`, generic structs) | ✅ (erased) | ✅ (erased) | ✅ (Go type params) | ✅ (monomorphized) | ? |
| Interfaces (static dispatch) | ✅ | ✅ | ✅ | ✅ | ? |
| Fibers + channels (`spawn`, `chan[T]`, `join`/`await`/`wait`, close semantics) | ✅ | ✅ | ✅ | ✅ (stackful coroutines; `VANTA_FIBER_WORKERS`) | ❌ (`fibers and channels are not supported in --freestanding mode`) |
| `par for` (slot-write rule) | ✅ | ✅ | ✅ | ✅ (pthreads) | ? (pthread pool unavailable freestanding; not probed) |
| Generators (`yield`, `.next()`, iteration) | ✅ (lazy) | ✅ | ✅ | ✅ (pthread generators) | ❌ (`generators are not supported in --freestanding mode`) |
| `defer`, `try/catch/finally` | ✅ | ✅ | ✅ | ✅ | ❌ for `defer` (`defer is not supported in --freestanding mode`); `try` ? |
| Contracts (`requires`/`ensures`), `memo fn`, `const fn` | ✅ | ✅ | ✅ | ✅ | ? |
| Ownership: `drop`, moves, `&T`/`&mut T` borrows, arenas (`raw` buffers) | ✅ | ✅ | ✅ | ✅ | ◐ (`raw`/`arena` object builds; static rules shared via checker) |
| Dynamic `any` containers (heterogeneous lists/maps, json values) | ✅ | ✅ | ✅ | ✅ except free `keys`/`values`/`split`/`pop`/`bool` (❌ `undefined variable`, see Notes) | ❌ (`module "json" is not supported in --freestanding mode`; `string.upper` likewise) |
| `re` (regex module + regex methods) | ✅ | ✅ | ✅ | ✅ | ❌ (module rejected freestanding — by analogy with `net`/`json`; `re` itself ?) |
| `net` (TCP listen/dial/accept/read/write) | ✅ | ✅ | ✅ | ✅ (POSIX sockets) | ❌ (`module "net" is not supported in --freestanding mode`) |
| `http` client/server (plain HTTP) | ✅ | ✅ | ✅ | ✅ (serialized handlers; 64 MiB body cap) | ❌ (via `net` rejection) |
| `https` client | ✅ (successful handshake verified; negotiates HTTP/2 — see [http2.md](http2.md)) | ✅ (same) | ✅ (same) | ◐ (successful handshake verified vs local TLS server via OpenSSL, but **HTTP/1.1-only ALPN**; refused-path errors match Go backends) | ❌ |
| HTTP/2 client (over TLS) | ✅ (`HTTP/2.0` observed server-side) | ✅ | ✅ | ❌ (negotiates HTTP/1.1 only — works with h2-capable servers that accept 1.1, fails h2-only servers; no nghttp2) | ❌ |
| `crypto`, `url`, `datetime`, `strings`, `json`, `encoding` data modules | ✅ | ✅ | ✅ | ✅ | ❌ (clean module errors; probed for `json`/`encoding`) |
| `proc` (`run`/`run_shell`) | ✅ | ✅ | ✅ | ✅ (`posix_spawn`) | ? (not probed; process spawning is not zero-libc) |
| `os`/`io`/`time`/`random` | ✅ | ✅ | ✅ | ◐ (`random.choice`/`random.shuffle` ❌ in opt: `not yet supported in --opt (use --native)`; `rand`/`randint`/`seed`, `os.stat`/`rename`/`walk` ✅) | ◐ (`os.stat`/`rename`/`walk` ❌ clean freestanding errors; rest ?) |
| FFI: `extern fn` **with** Vanta body | ✅ | ✅ | ✅ (or `Ext_<name>` from `ffi.go`) | ✅ (body, unless `@cname`) | ? |
| FFI: bodiless `extern fn` (calls C) | ❌ runtime (`needs a compiled backend`) | ❌ runtime (same) | ◐ builds; runtime ❌ without `Ext_<name>` in `ffi.go` | ✅ (verified `hypot` → libm) | ? |
| `vanta bindgen` (header → `.vt`) | — (CLI tool, backend-independent; verified on a small C header) | — | — | — | — |
| User file imports (`import "./mod.vt"`, packages) | ✅ | ✅ | ✅ | ✅ (verified; flattened — contrary to older package notes saying “not yet”) | ? |
| Inclusive range to `INT64_MAX` (`0..=9223372036854775807`) | ❌ hangs (verified timeout; **bug**) | ✅ | ❌ hangs (verified timeout; **bug**) | ✅ | ? |
| Deadlock detection (all fibers blocked → exit 2) | ✅ (+ Go goroutine dump on stderr) | ✅ (+ dump) | ? (not probed; shared runtime expected) | ✅ (clean one-line message) | — |
| Native-only restrictions: `return`/`break` inside `if` expr as call arg | ✅ (allowed) | ✅ | ❌ compile error (`use --fast`) | ✅ | ? |

## Notes (divergences an agent must not trip over)

- **`should use --native` set (opt only):** free `keys`/`values`/`split`/
  `pop`/`bool`; `random.choice`, `random.shuffle`. Default `vanta build`
  falls back opt→native for these (verified with `keys(m)`); explicit
  `--opt` fails. Methods (`m.keys()`, `xs.pop()`, …) work everywhere.
- **`math.pow`:** fixed — the checker now declares both parameters, so
  `math.pow(x, y)` works on all backends (the `**` operator is equivalent).
- **Stdlib completeness additions** (`os.stat`/`rename`/`walk`,
  `crypto.sha512*`/`pbkdf2`, `string.find`/`rfind`/`count` and the
  `strings` module forms, `datetime` add/sub minutes/hours, `diff_seconds`,
  RFC 3339 parse/format, and the `encoding` module): ✅ on interp/VM/
  native/opt, verified by `TestStdlib*` in `stdlib_completeness_test.go`;
  see [stdlib-completeness.md](stdlib-completeness.md) for per-API notes
  (incl. the few places where behavior is knowingly partial).
- **`len(set)`:** works on `--native`/`--opt`, throws on interpreter/VM.
  Use `s.len()`.
- **`simd.backend()`** returns `"go-runtime"` (interp/VM), `"native-go"`
  (native), `"llvm-simd"` (opt) — informational only.
- **Freestanding enum printing bug:** `build --opt --freestanding` on a
  program that prints an enum value fails C compilation
  (`call to undeclared function 'fputs'`). Arithmetic/`simd`/`raw` objects
  build fine. This is a bug, not a clean unsupported-feature error.
- **`..=INT64_MAX` hang** on interp/native is a bug: the loop never
  terminates (verified >8s on 2 iterations). VM/opt complete correctly.
- **`https`/`http2` (re-verified by `TestHTTP2Backends` in `http2_test.go`,
  server-side `r.Proto` capture against a local h2 TLS server):** the Go
  backends (interp/VM/native, stdlib `net/http` with default transport)
  negotiate **HTTP/2.0** over TLS automatically; `--opt` completes TLS
  via OpenSSL (`VRT_HAVE_OPENSSL`, probe in `optProbeOpenSSL`) but offers
  ALPN `http/1.1` only — no nghttp2 in the tree — so it works with any
  server that accepts HTTP/1.1 and fails h2-only servers at the
  handshake. Responses expose the negotiated protocol as `resp.proto`
  on all `http` backends. `http.listen` is cleartext HTTP/1.1 on every
  backend (no TLS serving API, no server push); there is no WebSocket
  API and no HTTP/3/QUIC anywhere. Full matrix and method:
  [http2.md](http2.md).
- **Documented but not re-probed (`?`):** struct/`impl` declarations
  inside functions and method-as-value for builtin methods on `--native`
  (README Limitations); `vanta build --opt --lib` C-ABI export shape;
  `packages/sqlite` end-to-end (it **did** run under `--opt` on the audit
  machine — `sqlite 3.54.0`, TODO example inserted/queried rows — but
  needs system `libsqlite3` + header, so portability is `?`).
- **Checker must pass for native/opt builds:** there is no `--no-check`
  equivalent for `build --native`/`--opt` or `run --opt` (verified:
  `run --opt --no-check` still reports the type error).
