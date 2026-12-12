# Changelog

All notable changes to the Vanta programming language are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed
- **Repository layout reorganized Rust-style** (`docs/repo-layout.md`):
  build scripts moved to `src/bootstrap/`, AgentBench/editors/packaging to
  `src/tools/`, bindgen fixtures to `tests/testdata/`, research to
  `docs/research/`, with `compiler/`+`library/` crate maps for the phased
  Go package split. No behavior change.

### Added
- **Measured `--opt` tuning flags.** `vanta build --opt` (and
  `run --opt`) accept `--lto` (ThinLTO where supported, else full
  LTO), `--vec` (LLVM vectorizer width hint; never `-ffast-math`),
  and two-phase instrumentation PGO (`--pgo-generate=<dir>` then
  `--pgo-use=<profdata>`). All are threaded through the artifact
  cache key — including the PGO profile's content hash — and are
  measured with byte-identical-output checks in
  `docs/perf-foundation.md` (harness: `src/bootstrap/bench-opt-flags.py`).
- **`python` package: Vanta calling Python (Roadmap §08).** A long-lived
  `python3` subprocess (`packages/python/python_worker.py`) speaks
  JSON-lines over loopback TCP (stdio for batch use); `python.call`,
  `python.eval` and `python.exec` share session globals, values cross
  as JSON (NumPy via `.tolist()`), and Python exceptions throw
  `python: <Type>: <message>`. Spawn/connect sit behind the proc/net
  sandbox gates; no Vanta callbacks into Python yet. See
  `packages/python/README.md` and `examples/python-bridge.vt`.
- **Machine-readable compiler interaction (`--json`).** `vanta check`,
  `vanta build`, `vanta test`, and `vanta run` accept `--json` and emit one
  versioned `vanta-diagnostics/1` document on stderr (program stdout is
  untouched): stable `VANTA0xx` codes per error class, spans with byte
  offsets, expected/actual types, verifier proof facts for static
  bounds/contract violations, and build fallback objects. `vanta build`
  also accepts `--backend=<opt|native|bytecode>` and `--no-fallback`;
  fallbacks print a stable `vanta: fallback <from>-><to> reason=...` line.
  Compiler exit codes are now 0 ok, 1 compile, 2 usage, 3 unsupported
  backend feature, 4 toolchain failure (previously the opt paths returned
  1 for unsupported-feature and toolchain failures).

### Changed
- **`vanta build` defaults to the `--opt` backend**, falling back to
  `--native` and then the self-contained bytecode binary when a program
  uses features the faster backends do not support (or no C compiler /
  Go toolchain is installed). `--bytecode` selects the bytecode binary
  directly; `--opt` and `--native` keep their explicit meanings.
- **`let` is deeply immutable.** Modifying a list, map, set, array or struct
  held by a non-`mut` binding (element or field assignment, mutating methods,
  `&mut` of a part, self-mutating user methods) is a compile error. Declare
  the binding with `let mut`.
- **`par for` rejects data races.** A loop body can no longer mutate state
  declared outside the loop, directly or through closures and functions the
  checker can resolve. The shared writes allowed are `out[i]` and row-major
  `out[i * w + j]` slots owned by the current iteration.
- **`&mut T` is move-only**, with implicit reborrowing for call arguments and
  method receivers, so two live mutable references to one value can no longer
  be made by copying, indexing, slicing or pushing in a loop.
- **Drop values cannot be moved out of** list or map elements, struct fields,
  tuple elements, dereferences or closures. User methods that modify `self`
  count as mutating methods: rejected through `&T`, on immutable bindings,
  while borrowed, and on shared variables in `par for`.
- **Ownership rules no longer depend on type annotations.** Untyped
  functions are re-checked at each call site with the argument types passed;
  move-only values that flow where the checker cannot follow are rejected
  with a request for an annotation.
- **Lists, maps, sets and structs are values on every backend.** Using a
  variable after a value it shares was modified in place through another
  name, or after it was passed by value to a function that modifies its
  parameter, is a compile error. Share deliberately with `&mut`.
- **`par for` checks reads as well as writes:** a container written by slot
  may only be read at the same slot (or via `len`) inside the loop body.
- **Benchmarks scaled & median-of-5:** `vanta bench` now measures larger compute-bound workloads (`fib(35)`, sieve to 5M, 50M numeric loop, 1.5M strings, SIMD dot `2M x 40`, Mandelbrot `1200x720`), runs 1 warmup + 5 timed runs per runtime (`-runs N`), and reports medians instead of best-of-10 small runs. README table and SVG charts updated accordingly.
- **Checked `int64` arithmetic by default:** `+`, `-`, `*`, `-x`, `abs`, `MinInt64 / -1`, `MinInt64 % -1`, `**`, bit shifts outside `0..63`, `int(float)`/`int(string)` out-of-range, `math.floor`/`ceil`/`round`, and inclusive `..=INT64_MAX` loops now check overflow consistently across all four backends (catching cleanly via `try/catch`).

### Added
- **Machine-readable proof status and strict mode (Roadmap Milestone B):**
  the static verifier now records one proof obligation per evaluated
  bounds index, `requires`/`ensures` clause, integer arithmetic
  operation and shift in `VerifyInfo.ProofObligations()` (kinds
  `bounds`/`contract`/`overflow`/`shift`, statuses
  `proven`/`violated`/`unknown`, with `ProofSummary()` counts and
  `ProofSummaryJSON`/`ProofObligationJSON` helpers rendering
  `{"proven":N,"unknown":M,"violated":K}` and
  `{"status":...,"kind":...,"detail":...}`). `vanta check|run|build|test
  --strict` (with `check --verify` and `build --strict-contracts` kept
  as spellings of the same gate) rejects proven violations at compile
  time: always-out-of-range indices, provably false contract clauses,
  and integer operations that always trap (overflow, division by zero,
  shift counts outside `0..63`). Unknown obligations are never
  rejected: they keep their runtime checks, and proven-safe programs
  pass unchanged.
- **Content-addressed `--opt` artifact cache:** `vanta build --opt` (and
  `run --opt` / `test --opt`) skip the clang invocation on repeat builds.
  Keyed on generated C, compiler version, and effective flags; stored in
  `$VANTA_CACHE_DIR` or `<cache>/vanta/optcache`, capped at 2 GiB
  oldest-first, disabled by `VANTA_NO_CACHE=1`. See `docs/perf-latency.md`.
- `copy(x)`: deep copy of any value, on all four backends.
- `wrapping_add`, `wrapping_sub`, `wrapping_mul` builtins across all four backends (plus fixed-width constructors `int8`..`uint64` in `--opt`) for explicit two's-complement wrapping arithmetic.
- **Accelerated & parallel bytecode VM (`--fast`):** unboxed `vmVal` scalar stack (zero GC write barriers on scalar pushes/locals), range & local/global-call super-instructions, lock-free reads for immutable globals under concurrency, and multi-core `par for` workers across CPU cores.
- **Non-lexical lifetimes (NLL) & disjoint struct field borrows:** borrows release after their last use so subsequent mutations succeed, and disjoint field borrows (`&mut p.x`, `&mut p.y`) are allowed concurrently while overlapping field borrows remain rejected.
- **`vanta.lock` SHA256 verification & HTTP registry bundles:** `vanta.lock` records and enforces deterministic SHA256 content digests (`vanta get --update` refreshes them), `vanta registry serve` serves content-hashed HTTP package bundles (`GET /packages/<name>/<version>`), and remote HTTP registries reject local/`file://` VCS paths.
- **Python extension builds (`vanta build --opt --lib --python`, alias `vanta pyext`):** a Vanta library compiles to a multi-phase CPython module wrapping the C-ABI exports, with keyword arguments, top-level initialization at import (`vanta_init`), big-stack calls with the GIL released, and Python callbacks as `fn` arguments. Scalars, strings, `bigint`/`decimal`, lists/fixed arrays/maps/nested lists of supported types, `array<i64|f64|u8>` (contiguous NumPy/`array.array` buffers viewed zero-copy, with copy fallbacks and grow-risk analysis so borrowed buffers are never grown), options, tuples, results (Err raises), enums, structs (including recursion through containers), and callbacks map to Python values; inputs are otherwise copied across the boundary and Vanta throws raise `RuntimeError`. The `--opt --lib` header declares the matching `VStr`/`VVec_*`/`VOpt_*`/`VTup_*`/`VRes_*`/`VMap_*`/`VFn_*` value types and `vanta_init` (freestanding exports stay scalar-only). See `docs/python-interop.md` and `examples/pyext/`.
- **`packages/blas`:** bindgen-generated CBLAS bindings (146 functions, macOS Accelerate) plus a small `array<f64>` wrapper (`dot`/`norm`/`sum_abs`) using `rawbuf` buffer parameters; regenerate against a local `cblas.h`/`-lblas` on Linux.

### Fixed
- **Checked `.unwrap()` in `--opt`:** calling `.unwrap()` on `none` or `err(...)` now fails with a catchable runtime error across all four backends instead of returning a bogus integer under `--opt`.
- **`--opt` recursion stack overflow guard:** recursive C11 functions track call depth (`VRT_MAX_CALL_DEPTH`, 4MB pthread stacks for generators/workers) and fail cleanly with a catchable `"stack overflow"` error (including `--opt --freestanding`) instead of segfaulting.
- **`--native` runtime arena checks:** `arena.alloc` attaches the owning arena to all heap values (`*VStruct`, `*VList`, `*VDict`, `*VArray`, `*VSet`, `*VRawBuf`), enforcing `"use after arena free"` checks across field reads/writes, method calls, iteration, formatting, and copies; `copy(x)` detaches the arena tag.
- **x86 host CPU tuning flag (`--opt`):** emit `-mcpu=native` on ARM/ARM64 and `-march=native` on x86 (`amd64`/`386`) instead of `-mcpu=native` everywhere.
- **Ownership & concurrency safety:** `spawn` blocks now reject outer-variable mutations (direct or via helpers), `&T`/`&mut T` captures, and post-spawn aggregate mutations; cross-function channel sends track moved/shared values; runtime-selected function values (`if c { f } else { g }`) propagate possible argument mutations conservatively.
- **Static type checker holes closed:** incompatible `if` branch types are rejected (`T` + `none` widens to `T?`); direct field access on `T?` without `?.` is rejected; unknown builtin methods emit diagnostics with typo hints; generic struct fields resolve instantiated field types; non-exhaustive `int`/`float`/`string` `match` without `_` is rejected at check time; callback parameter types infer from receiver element types.
- **Backend parity & deterministic iteration:**
  - `for k in m` iterates maps in deterministic sorted key order on all four backends.
  - `--native` now supports dynamic struct field lookups on `any`/filtered closures (`vFieldGetter`, `vReflectArg` in `vCall1`/`vCall2`) and executes drops cleanly across `throw` unwinds and function returns without premature drops.
  - VM (`--fast`) now executes local and unwinding `drop()` calls properly before `catch`, preserves LIFO order, and keeps captured open upvalues thread-safe across child VMs (`VMUpvalue`).
  - `--opt` (C11/Clang) now supports slices, `defer` (outside freestanding), UTF-8 rune loops, capturing/mutating closures, nested recursive functions, lambdas stored in lists, untyped `[]`, Unicode `.upper()`/`.lower()`, pthread generators (`yield`/`.next()`/`.close()`), and `none`/runtime-checked missing map key semantics.
- **Comment-preserving formatter:** `vanta fmt` and `vanta lsp` formatting now preserve line, block, doc, inline, and interpolation comments idempotently instead of rejecting commented files.
- **Thread-safe containers & synchronized `http.listen`:** `VList`, `VDict`, and `VSet` synchronize access in the VM/interpreter, and `http.listen` serializes handlers per server with `srv.close()` draining in-flight requests cleanly on interpreter, VM, and `--native`.
- `--opt`: methods that modify `self` now modify the receiver; a struct
  whose field's container type first appears in that struct now compiles.
- `--native`: self-modifying methods through a `&mut` receiver now build,
  and `w.p.bump()` modifies `w.p` in place.
- Checker: no longer rejects results of functions without a declared return
  type, two distinct `&mut` fields passed together, or a callee that only
  aliases its parameter locally.

## [1.1.0] - 2026-12-09

### Added
- README benchmark chart, drawn by `examples/bench_chart.vt`, with
  re-measured numbers.

### Changed
- **License:** Vanta is now licensed under the Apache License 2.0 (1.0.0 was
  MIT and stays MIT). Added `NOTICE`, `TRADEMARKS.md` (forks must use a
  different name), `LICENSE-docs.md` (documentation under CC BY 4.0),
  `AUTHORS`, `CITATION.cff` and `CONTRIBUTING.md`. `vanta version --verbose`
  prints the creator, license and home page.
- **Generators are lazy** on the interpreter, VM and `--native`: the body
  runs only when the consumer asks for the next value. A generator abandoned
  mid-`yield` no longer runs its pending `finally`.
- **Bare imports** search from the importing file up to the project root
  (nearest directory with `vanta.toml` or `.git`) and no further.
- **Package names** must match `[a-z0-9][a-z0-9_-]{0,63}`; git sources are
  limited to `https://`, `ssh://`, `git@host:path` and existing `file://`
  paths.
- **`vanta registry serve`** binds `127.0.0.1` by default (`--host` to
  change), refuses a non-loopback host unless `VANTA_REGISTRY_TOKEN` is set,
  requires that token for publishing when set, and treats published versions
  as immutable (409 on re-publish).
- **`vanta fmt -w`** refuses files that contain comments, because the
  formatter cannot preserve them yet.
- The checker is stricter (see Fixed). Programs that relied on the holes
  below are now compile errors.

### Security
- Registry server: fixed an unauthenticated arbitrary file write through
  `name`/`version` path traversal, added a 16 MiB request limit and timeouts,
  and made index writes atomic.
- `vanta get`: a registry entry could make the client recursively delete a
  directory outside `vendor/`; `vanta get ..` could wipe the current project.
  Packages are now assembled in a temporary directory and renamed into place,
  symlinks are skipped, and git is invoked with `--` and a protocol allowlist.
- `vanta build` refuses to overwrite its own source file.
- `vanta lsp` no longer crashes on negative positions or oversized
  `Content-Length`; handler panics become JSON-RPC errors.
- Pathologically nested source reports "nesting too deep" instead of
  overflowing the Go stack.
- `http` module: client timeout, body size caps, server header timeout.
- CI runs with read-only permissions; the release workflow only grants write
  access to the publishing job; `scripts/release.sh` archives the tag rather
  than the working directory.

### Fixed
- **VM:** `return`/`break`/`continue` out of a `try` without `finally` left a
  dead `catch` handler installed, so a later throw ran the wrong handler or
  crashed the VM.
- **Interpreter and VM:** `return f(x)` inside `try`, or in a function with
  `defer`, was tail-call-optimized, so `catch` never ran and `finally`/`defer`
  ran before the callee. `ensures` contracts were skipped on tail calls.
  Option methods now work on `none`. Interpreter recursion limit raised to
  40000.
- **All backends:** `int(float)`, `math.floor`, `math.ceil` and `math.round`
  saturate at the int64 range identically on every platform (previously the
  result for out-of-range values differed between Intel and ARM).
- **`--opt`:** every list, array, string and raw-buffer access is
  bounds-checked (previously out-of-range reads returned garbage and writes
  corrupted memory). Integer division by zero, overflow, shifts and
  float-to-int conversion are defined and match the other backends.
  `try`/`catch`/`finally` is correct on early exits. Contract violations are
  catchable. Maps, nested containers and floats print like the interpreter.
  Struct-constructor mistakes, `map.get` and `m[k] ?? d` no longer crash the
  code generator or emit invalid C.
- **`--native`:** programs that failed `go build` now compile: unused `catch`
  variables and locals, constant expressions such as `1 << 63` and
  `1.0 / 0.0`, float `%`, fields and methods on indexed struct elements,
  `for k in map`, `??` in typed arithmetic, lambdas stored in lists, nested
  recursive functions, `**` in float context, `yield` inside `try`.
  `for c in "..."` yields characters. Negative shifts and division by zero
  are catchable. Float multiply-add is no longer fused, so results match the
  interpreter bit for bit. Go panics print as a Vanta error.
- **Parser/lexer:** `map<string, list<int>>` parses (`>>` closes two type
  argument lists); `t.0.1` indexes a nested tuple.
- **Checker:** struct construction checks argument count and missing, unknown
  and duplicate fields; functions with a return type must return on every
  path; borrows of fields and elements (`&xs[0]`, `&mut p.x`) borrow the root
  variable; mutation through index, field or mutating method is rejected
  while borrowed; dangling references through helpers, structs, lists, tuples
  and closures are rejected; `&mut` aliasing is checked across call
  arguments and literals; borrows are tracked per symbol rather than per
  name; move analysis is flow-sensitive and covers tuples and loops; function
  signatures, call arity, compound assignment, operator operand types, map
  key/value types and generic bindings are checked; `match` exhaustiveness
  inspects sub-patterns and covers options and bools.

### Known issues
See "Known open issues" in `README.md`.

## [1.0.0] - 2026-12-09

### Added
- **Four execution backends** with bit-exact semantic parity:
  - Bytecode compiler & VM (`--fast`, default)
  - Tree-walking interpreter (`--interp`, supports fibers/channels & debugger)
  - Native Go AOT transpiler (`--native`, cross-compiles via `--target=goos/goarch`)
  - Zero-GC Clang/LLVM `-O3` AOT backend (`--opt`) with persistent POSIX `pthread` worker pool for `par for`
- **Memory & aliasing safety:**
  - First-class lexical borrow checker (`&T`, `&mut T`, `*r`, auto-deref) enforcing XOR aliasing and preventing dangling references across all 4 backends (compiles to raw `const T*`/`T*` in `--opt`)
  - Deterministic `Drop` destructors with compile-time move checking
  - Static arena lifetime tracking (`arena.new()` / `a.alloc(...)` / `a.free()`)
  - `unsafe` raw byte buffers (`raw`) and fixed-size value arrays `[T; N]`
- **Modern language core:**
  - Algebraic `enum` ADTs with payloads + compile-time exhaustive `match`
  - Tuples `(a, b)`, destructuring (`let (a, b) = ...`, `for (k, v) in ...`), `?` error/option propagation
  - Design-by-Contract (`requires` / `ensures` with `result`)
  - Auto-memoized pure functions (`memo fn`)
  - Compile-time `const fn` evaluation and monomorphized generic functions (`fn f<T>`)
  - Portable `simd` vector kernels (`f64x4`, `i64x4`, `dot`, `sum`, `add`, `sub`, `mul`, `scale`, `fma`)
  - Zero-GC hash maps (`map<K, V>`), `try`/`catch`/`throw`, and typed function values (`fn(T) -> U`) in `--opt`
  - C-ABI library export (`vanta build --opt --lib`) with auto-generated `.h` header and freestanding zero-libc object mode (`vanta build --opt --freestanding`)
- **Complete mainstream toolchain (zero third-party dependencies):**
  - Inline evaluation (`vanta -e '...'`), interactive REPL, `vanta check`, `vanta test`, `vanta fmt`, `vanta doc`, `vanta bench`, `vanta lsp`
  - Built-in profiler (`vanta profile --trace out.json`), interactive source-level step debugger (`vanta debug`), and DWARF symbols (`vanta build --opt --debug`)
  - Self-hosted HTTP package registry (`vanta registry serve`), `vanta publish`, `vanta search`, `vanta get` with `vanta.lock`
  - Shell completions (`vanta completion bash|zsh|fish`), Unix man page (`docs/vanta.1`), VS Code TextMate grammar, GitHub Linguist metadata, and Homebrew formula (`packaging/homebrew/vanta.rb`)
