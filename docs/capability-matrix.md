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
| `https` client | ◐ (Go TLS; refused-path probed, successful handshake not probed offline) | ◐ (same) | ◐ (same) | ◐ (refused-path identical to Go backends; TLS via OpenSSL in C runtime — successful handshake **unverified**) | ❌ |
| `crypto`, `url`, `datetime`, `strings`, `json` data modules | ✅ | ✅ | ✅ | ✅ | ❌ (clean module errors; probed for `json`) |
| `proc` (`run`/`run_shell`) | ✅ | ✅ | ✅ | ✅ (`posix_spawn`) | ? (not probed; process spawning is not zero-libc) |
| `os`/`io`/`time`/`random` | ✅ | ✅ | ✅ | ◐ (`random.choice`/`random.shuffle` ❌ in opt: `not yet supported in --opt (use --native)`; `rand`/`randint`/`seed` ✅) | ? |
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
- **`math.pow` checker bug:** the checker's `math` table declares `pow`
  with one parameter, so checked runs reject `math.pow(x, y)` on **all**
  backends (`expected 1 argument(s), got 2`); the runtime implements two
  arguments (works under `run --no-check` on VM/interpreter). Use `**`.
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
- **`https` under `--opt`:** the C runtime contains an OpenSSL path
  (`VRT_HAVE_OPENSSL`), and connection-refused errors are byte-identical
  to the Go backends. A successful TLS handshake was **not** verified in
  this audit (no suitable local TLS endpoint); treat opt-https as `?`
  until probed with a real certificate. Plain-HTTP client/server **was**
  verified under `--opt`. The README's older “no TLS in the C backend”
  wording predates the OpenSSL runtime; prefer this matrix.
- **Documented but not re-probed (`?`):** struct/`impl` declarations
  inside functions and method-as-value for builtin methods on `--native`
  (README Limitations); `vanta build --opt --lib` C-ABI export shape;
  `packages/sqlite` end-to-end (it **did** run under `--opt` on the audit
  machine — `sqlite 3.54.0`, TODO example inserted/queried rows — but
  needs system `libsqlite3` + header, so portability is `?`).
- **Checker must pass for native/opt builds:** there is no `--no-check`
  equivalent for `build --native`/`--opt` or `run --opt` (verified:
  `run --opt --no-check` still reports the type error).
