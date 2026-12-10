# Changelog

All notable changes to the Vanta programming language are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
