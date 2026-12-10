# Changelog

All notable changes to the Vanta programming language are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
