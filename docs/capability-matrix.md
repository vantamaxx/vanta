# Capability matrix — backend × feature (verified)

How to read this: **✅ supported** (probe ran and produced the claimed
result) · **❌ unsupported-with-error** (probe failed with a clean,
catchable or compile-time error) · **◐ partial** (works with a documented
restriction or divergence — see Notes) · **? unverified** (from docs/code
only; not probed in this audit — do not rely on it) · **—** not applicable.

Method: verified 2026-12-13 (backend-consistency review on `dac5a6a` plus
the fixes it landed; regression coverage in `backendparity_p0_test.go`),
and module rows re-verified at `9010260` for
`TestOptModulesRunBuildTestEntryPoints`. A locally built `vanta` binary ran
~24 small probe programs plus targeted follow-ups under each backend:
`--interp`, default VM (`run`), `build --native` + execute, `run --opt`,
and `build --opt --freestanding` (object production only; freestanding
objects are not runnable programs). Anything not probed is marked `?`.
Re-running the probes is part of `go test -run TestAgentBundleExamples .`
for the checkable subset (see `agent_bundle_test.go`).

**Verified 2026-12-13 by `TestCapabilityMatrixVerified`** (at HEAD
`9010260`, plus the doc fixes in that change): the bounded probe set
below re-probes the load-bearing claims per backend and fails CI on
drift — freestanding rejections, `--opt` free-function gaps, `math.pow`/
`**` parity, `len(set)`, `random.choice`/`shuffle` on `--opt`, HTTP/2
status, `simd.backend()` strings, `sort()`/`sorted()` semantics,
`--no-check` scope, and `check` single-file handling. Cells not listed
under *Probe coverage* keep their earlier-audit status (`?` included);
this stamp does not upgrade them.

| Feature | interp | VM (`--fast`) | native (`--native`) | opt (`--opt`) | freestanding (`--opt --freestanding`) |
|---|---|---|---|---|---|
| Core language (functions, closures incl. mutating captures, enums+exhaustive match, tuples, comprehensions, pipes) | ✅ | ✅ | ✅ | ✅ | ◐ (arith/enum/simd/struct objects build; printing is elided zero-libc) |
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
| Dynamic `any` containers (heterogeneous lists/maps, json values) | ✅ | ✅ | ✅ | ✅ incl. free `keys`/`values`/`split`/`pop`/`bool` (fixed 2026-12-13); ❌ `Some`/`Ok`/`Err` patterns on a dynamic value (clean error, see Notes) | ❌ (`module "json" is not supported in --freestanding mode`; `string.upper` likewise) |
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
| User file imports (`import "./mod.vt"`, bare and vendored packages) | ✅ | ✅ | ✅ | ✅ at `run --opt`, `build --opt` and `test --opt` (verified byte-identical to interp/VM/native-build on a relative + vendored fixture with two-level chains; imports are flattened by `optFlattenImports` and the flattened program is checked) — restrictions in Notes | ◐ (same flattening; freestanding string-function bug below also applies) |
| Inclusive range to `INT64_MAX` (`0..=9223372036854775807`) | ✅ (fixed 2026-12-13; terminates without wrapping) | ✅ | ✅ (fixed) | ✅ | ? |
| Deadlock detection (all fibers blocked → exit 2) | ✅ (+ Go goroutine dump on stderr) | ✅ (+ dump) | ? (not probed; shared runtime expected) | ✅ (clean one-line message) | — |
| Native-only restrictions: `return`/`break` inside `if` expr as call arg | ✅ (allowed) | ✅ | ❌ compile error (`use --fast`) | ✅ | ? |

## WebAssembly (`build --wasm`) — additional rows

`vanta build --wasm` (see [web-targets.md](web-targets.md)) is **not** a
column above: it reuses the `--native` Go transpiler and builds with
`GOOS=js GOARCH=wasm`. Only the hello program (`print` + arithmetic, run
under node) was executed in this audit; everything else below is
inferred from Go's `js/wasm` platform support and is marked `?` until
probed. Treat the whole wasm column as `?` unless a row says otherwise.

| Feature | wasm (`--wasm`) | Notes |
|---|---|---|
| Core language (functions, arithmetic, `print`) | ✅ for the probed hello (`examples/wasm/hello.vt` prints and exits under node); rest ? | Same transpiler/prelude as `--native`; comprehensions, enums, ownership etc. not probed under wasm. |
| Checked `int` arithmetic, `bigint`/`decimal`, `re`, `crypto`/`url`/`datetime`/`strings`/`json`/`encoding` | ? | Mostly pure Go stdlib (available in principle on js/wasm); not probed in wasm. |
| Fibers/channels, generators, `par for`, `defer`/`try`, contracts | ? | Go goroutines/channels exist on js/wasm, but the generated `main()` returning exits the instance (see below); nothing was probed. |
| `net` (TCP listen/dial/accept/read/write) | ❌ at run time | Go's js/wasm `net` is stubbed (no dial/listen). Programs may compile (the prelude imports `net`) and fail when run. |
| `http` client/server, `https` client | ❌ server; ❌/◐ client (unverified) | No listening sockets on js/wasm; a client would need a `net` stack or a future `fetch` bridge. No TLS endpoint was probed. |
| `proc` (`run`/`run_shell`), `os`/`io` filesystem writes, process spawning | ❌ | `os/exec` and real filesystem mutation do not exist on js/wasm; the browser FS is virtual/limited. |
| `os`/`time`/`random` (non-FS parts) | ? | Expected to degrade to Go's js/wasm stubs; not probed. |
| FFI: `extern fn` with Vanta body | ? | Transpiles like a normal function (as on `--native`); not probed under wasm. |
| FFI: bodiless `extern fn` (calls C) | ❌ | No cgo on js/wasm and a project `ffi.go` is not copied into wasm builds. |
| DOM / browser APIs (`document`, canvas, events, `fetch`) | ❌ | No bindings today. Only stdout/stderr reach the page (host page captures `console.log` into a `<pre>`). A future `syscall/js` bridge in the generated prelude is a design note in web-targets.md, not implemented. |
| Long-running / event-driven programs (timers, handlers after top level) | ❌ | The generated `main()` returning exits the wasm instance. A blocking keep-alive (`select {}` in generated Go) is **not** injected today. |
| Build caching | — (uncached) | Like `--native`: fresh transpile + `go build` per invocation (Go's own package cache may still help). |

## Notes (divergences an agent must not trip over)

- **`should use --native` set (opt only):** `random.choice`,
  `random.shuffle`; `Some`/`Ok`/`Err` patterns on a dynamically typed
  (`any`/json) scrutinee. Default `vanta build` falls back opt→native for
  these; explicit `--opt` fails cleanly (exit 3). Free
  `keys`/`values`/`split`/`pop`/`bool` work under `--opt` since
  2026-12-13 (previously `undefined variable`).
- **`math.pow`:** fixed — the checker now declares both parameters, so
  `math.pow(x, y)` works on all backends (the `**` operator is equivalent).
- **Stdlib completeness additions** (`os.stat`/`rename`/`walk`,
  `crypto.sha512*`/`pbkdf2`, `string.find`/`rfind`/`count` and the
  `strings` module forms, `datetime` add/sub minutes/hours, `diff_seconds`,
  RFC 3339 parse/format, and the `encoding` module): ✅ on interp/VM/
  native/opt, verified by `TestStdlib*` in `stdlib_completeness_test.go`;
  see [stdlib-completeness.md](stdlib-completeness.md) for per-API notes
  (incl. the few places where behavior is knowingly partial).
- **`len(set)`:** works on every backend (fixed 2026-12-13; previously
  threw on interpreter/VM).
- **`simd.backend()`** returns `"go-runtime"` (interp/VM), `"native-go"`
  (native), `"llvm-simd"` (opt) — informational only.
- **Freestanding enum/struct printing (fixed 2026-12-13):** previously
  `build --opt --freestanding` on a program printing a struct/enum value
  failed C compilation (`call to undeclared function 'fputs'`). The
  `unknown type name 'VStr'` — that part is still open (single-file repro).
  print helpers are now no-op stubs in freestanding mode (consistent
  with all freestanding printing being elided), and the object builds.
- **`..=INT64_MAX` (fixed 2026-12-13):** interp/native previously wrapped
  past `INT64_MAX` and never terminated. All backends now terminate
  exactly at the inclusive bound.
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
  `run --opt --no-check` still reports the type error; the flag only
  skips checking on VM/interp). Exit codes on these paths: checker
  errors exit 1, unsupported-backend-feature errors exit 3, toolchain
  failures exit 4 (see VANTA_SPEC.md).
- **`sort()` vs `sorted()`:** `xs.sort()` sorts the receiver in place
  and returns it (all backends); `sorted(xs)` / `xs.sorted()` return a
  new sorted list and leave the receiver unchanged. (Fixed in
  `c0b5355`; previously `sort()` shared the copy implementation.)
- **Probe coverage (`TestCapabilityMatrixVerified`, verified
  2026-12-13):** `math.pow`/`**` parity, `simd.backend()` strings,
  `len(set)` per backend, `sort()`/`sorted()` semantics, `random`
  seed/`randint` → `AllBackendParity`; freestanding generator/fiber/
  `defer`/`bigint`/`decimal` rejections + arithmetic control →
  `FreestandingRejections`; freestanding enum-print C-compile bug →
  `FreestandingEnumPrintBug`; free `keys`/`values`/`split`/`pop`/`bool`
  `--opt` gaps (methods work), explicit-`--opt` exit 3 vs checker
  exit 1, default-build opt→native fallback → `OptFreeFunctionGaps`;
  `random.choice`/`shuffle` (✓ interp/VM/native, ❌ `--opt`) →
  `RandomChoiceShuffleOpt`; HTTP/1.1-only `--opt` vs `HTTP/2.0` Go
  backends (server-side `r.Proto`/ALPN, `resp.proto`) →
  `HTTP2Status`; `--no-check` scope → `NoCheckScope`; `check`
  single-file handling → `CheckSingleFile`.
- **User modules under `--opt`:** relative (`./mod.vt`), bare
  (`import "pkg"`) and vendored (`vendor/<pkg>/<pkg>.vt`, resolved by
  `ResolveImportPath`) imports all load at `run --opt`, `build --opt` and
  `test --opt`, including multi-level chains and vendored packages that
  import sibling vendored packages; output is byte-identical to
  interp/VM/`--native` builds (`TestOptModulesRunBuildTestEntryPoints`,
  `TestOptModulesCheckerErrorInModule`). Two shapes diverge with clean
  errors: (1) two imported modules defining the same struct/enum type
  name — the flattened program has one global type namespace, so the
  checker rejects it under `--opt` (and `--native` rejects it too; only
  interp/VM accept it); (2) import cycles — rejected by the flattener
  (`import cycle through ...`), tolerated by the VM.
- **WebAssembly (`build --wasm`):** transpiles like `--native` and then
  builds with `GOOS=js GOARCH=wasm`; `--wasm` is mutually exclusive with
  `--opt`/`--native`/`--bytecode` (usage error, exit 2) and never falls
  back. See the wasm rows above and [web-targets.md](web-targets.md) —
  in particular, the generated `main()` returning exits the instance,
  so event-driven programs do not stay alive today.
