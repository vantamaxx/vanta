# Vanta AI-Ready Language Specification (v0.1)

A compact, self-contained specification enabling any LLM or developer to write
idiomatic, type-safe, LLVM-optimized Vanta (`.vt` or `.vanta`) in one pass.

## 1. CLI & Execution Modes
- `vanta run [--fast|--interp|--opt] [--backend=<opt|vm|interp>] [--no-check] [--json] file.vanta [args...]` — run on VM (default), interpreter, or zero-GC Clang/LLVM `-O3` (`--opt`). `--no-check` skips the checker on the VM/interpreter only; `--opt` ignores it and always checks (native/`--opt` builds likewise require a clean check). Program arguments after the file (with or without a `--` separator, which is stripped) are available as the global `args` list and `os.args`. `vanta -e 'code'`, `vanta run -` (stdin) also work. A bare `file.vt`/`file.vanta` path is shorthand for `vanta run`.
- `vanta build [--opt|--native|--bytecode|--backend=<opt|native|bytecode>] [--no-fallback] [--json] [--debug] file.vanta -o out` — zero-GC LLVM binary by default (falling back to Go native, then standalone bytecode); `--debug` emits `#line` + DWARF for LLDB/GDB; `--no-fallback` tries only the primary backend. Explicit `--opt`/`--native`/`--bytecode` never fall back: they fail with a backend error (exit 3 unsupported feature, 4 toolchain). `--opt` also accepts the measured tuning flags `--lto`, `--vec`, `--pgo-generate=<dir>` and `--pgo-use=<profdata>` (two-phase PGO; they imply `--opt`, are part of the artifact cache key including the profile content hash, and never enable fast-math) — see `docs/perf-foundation.md`.
- `vanta check [--verify] [--json] file.vanta` — static type, exhaustiveness, borrow-checker (`&T`/`&mut T`), move-ownership, and arena lifetime check. Exactly one file is checked: extra file arguments are silently ignored. `--verify` additionally prints the static-verifier summary.
- `--json` (check/build/test/run): one `vanta-diagnostics/1` JSON document on stderr (program stdout untouched) with stable `VANTA0xx` codes, spans with byte offsets, expected/actual types, verifier `proof` facts, and build `fallback` objects; exit codes 0 ok, 1 compile, 2 usage, 3 unsupported backend feature, 4 toolchain failure (a compiled program's own exit code still passes through `run`)
- `vanta profile [--trace out.json] file.vanta` — built-in function hotspot profiler + Chrome Trace / Perfetto JSON export
- `vanta debug file.vanta` — interactive source-level step debugger (`b`, `c`, `s`, `n`, `l`, `locals`, `p`, `bt`, `q`)
- `vanta test [--interp|--native|--opt] [path]` — runs `test_*` functions in `*_test.vt` (VM by default)
- `vanta fmt [-w] file.vanta` / `vanta doc file.vanta` / `vanta lsp` / `vanta bench`
- `vanta docgen [dir]` — regenerate `docs/stdlib.json`, `docs/diagnostics.json`, `docs/capabilities.json`, `docs/examples.jsonl` from the checker registries (grammar: `docs/grammar.ebnf`)
- `vanta registry serve [--dir ./reg --port 8787]` / `vanta publish` / `vanta search` / `vanta get pkg@ver`
- Exit codes: `0` success (and `vanta test` all-pass); `1` parse errors, checker errors, uncaught runtime errors/`throw`, missing input files, failed `vanta test` cases; `2` usage errors (unknown command, missing required argument) and deadlock (below); `3` unsupported backend feature and `4` toolchain failure on check/build/test/run opt paths; a program's `exit(n)`/`os.exit(n)` propagates `n`. `vanta repl` (and bare `vanta`) always exits `0` on EOF/`:quit`, showing checker errors but still running.

## 2. Syntax & Core Types
- Bindings: `let x = 1` (immutable), `let mut y = 2` (mutable), `const N = 10`. Immutability is deep for the binding's own value: a `let` list, map, set, array or struct cannot be reassigned *or* modified in place (`xs[0] = 9`, `xs.push(4)`, `p.x = 2`, `p.inner.y = 3`, `&mut p.x`, and methods that modify `self` all need `let mut`). A `let r = &mut x` binding may still be written through (the reference is the capability), and by-value function parameters are mutable.
- Value semantics: lists, maps, sets and structs (and tuples, options, results and enum values that contain them) are **values**. `let b = a`, passing `a` to a function, returning it, storing it in a container or field, reading an element into a variable and binding a loop/pattern variable all behave as if the value were copied. The backends do not copy (they share storage in different ways), so the checker makes sharing unobservable instead: once two places share a value and it is modified in place through one of them, any later use of the other is a compile error (`use of 'a' after the value it shares with 'b' was modified`) until that variable is assigned again. Consequences: a function that modifies a by-value parameter cannot change what the caller sees (the caller's variable cannot be used after such a call: `use of 'xs' after it was passed by value to 'f'`); to modify the caller's value take `&mut T` and pass `&mut x`; to keep both, make one independent with `copy(x)` (a deep copy, available on all four backends). Sharing that is never followed by a modification, or whose other side is never used again (a move), is free. The exceptions are reference types, which are one shared storage on every backend: typed arrays (`array<T>`: element writes through any handle are seen by all, and a function may write into an array argument only if the caller's binding is `let mut`), raw buffers, channels, arenas and function values. A method that modifies `self` modifies the receiver in place on every backend. A function value that modifies a by-value parameter in place cannot be stored, returned or handed to a built-in higher-order method (declare the parameter `&mut T`).
- Primitives: `int` (checked signed i64 with catchable errors on overflow, `MinInt64 / -1`, shifts outside `0..63`, and out-of-range float/string `int(...)`; explicit wrapping via `wrapping_add`/`wrapping_sub`/`wrapping_mul` and fixed-width constructors `int8`..`uint64`), `float` (f64), `bool`, `string`, `none`, `void`. Two `int`s always compare exactly, also inside `==` on lists, `in`, `sort`/`sorted` and `min`/`max` (`9007199254740993 != 9007199254740992`); an `int` against a `float` compares as floats
- Exact numerics: `bigint("12345...")`, `decimal("19.99")`
- Interpolation: `"x=${x}, sum=${a + b}"`
- Collections: `list<T>` (`[1, 2]`, unannotated `let mut xs = []` infers `T` from `.push(v)`), `map<K, V>` (`{"a": 1}`), `set<T>`, `array<i64|f64|u8>` (`array.f64([])`), `[T; N]` fixed value arrays, `(T1, T2)` tuples (`(1, "a")`, access `.0`, `.1`)
- Indexing & slicing: string indexes are **runes**, not bytes (`"héllo"[1]` is `"é"`, `len("héllo")` is `5`); negative indexes count from the end on strings and lists (`xs[-1]` is the last element); indexing past either end throws (`list index out of range (len N)` / `string index out of range`). Slices use colon syntax and are end-exclusive, clamping out-of-range bounds: `xs[1:3]`, `s[1:3]`, `xs[-2:]`. There is no `xs[1..3]` slice syntax (`..` as an index is a type error) and no string `slice`/`index` method; lists also have `.slice(lo, hi)` (end-exclusive). Indexing a map with a missing key yields `none` (any key type), never throws: `m["missing"]` and `m.get("missing")` are both `none`.
- Option & Result: `T?`, `some(v)`, `none`, `x ?? default`, `obj?.field`, `ok(v)`, `err(e)`, `expr?` (early-return propagation on `Result` AND `Option`); options are specified below
- Comprehensions & pipes: `[x * x for x in 0..10 if x % 2 == 0] |> map(x => x + 1) |> sum()`

### Options (`T?`) — identical on all four backends
- `T?` (also written `option<T>`) is `T` plus the single extra value `none`. There is no wrapper: a present option *is* its value. `some(v)` is `v` typed as `T?`; every `T` (and `list<T>`, `map<K, T>`) is accepted where `T?` (`list<T?>`, `map<K, T?>`) is expected.
- Options do not nest: `T??` is `T?`, `some(none)` is `none`, `some(some(v))` is `some(v)`. So `xs.first()` on a `list<int?>` is `none` both for an empty list and for a leading `none` (check `xs.len()` to tell them apart), and `m.get(k)` on a `map<K, V?>` cannot distinguish a missing key from a stored `none`.
- A present option prints, interpolates, `str()`s, `type()`s and `json.stringify`s exactly as its value (`print(some(5))` prints `5`); `none` prints `none` (json `null`). `some(1) == 1`, `none == none`, and `none` equals no present value.
- Patterns: `some(p)` / `Some(p)` matches every value except `none` and matches `p` against it — whether the value came from `some(...)`, a `T?` return, a map lookup, a stdlib call, a channel or json. `none` matches only `none`. A `some(...)` pattern on a scrutinee whose static type is not an option (nor `any`/json) is a compile error.
- Operations: `o.is_some()`, `o.is_none()`, `o.unwrap()` (catchable `called unwrap on none`), `o.unwrap_or(d)`, `o.map(f)`, `o ?? d`, `o?.field` / `o?.method()` (none when `o` is none; a field of type `F` reads as `F?`), `expr?` (returns `none` from the enclosing function). They are chosen by the static type, so `o.map(f)` on a `list<int>?` is the option's `map`, never the list's.
- Flow narrowing: a local variable or parameter `x: T?` has type `T` (no unwrap needed) inside `if x != none { ... }` (also `none != x`, `x.is_some()`, the right operand of `x != none && ...`, and conditions combined with `&&`), in the `else` of `if x == none { ... } else { ... }` (and of `||`-combined `== none` tests), in the body of `while x != none { ... }`, and in the rest of the block after `if x == none { return }` (any branch that always `return`s, `throw`s, `break`s or `continue`s). Narrowing is dropped for a variable that is assigned or `&mut`-borrowed inside the region, or that any function or closure assigns from outside its own body. There is no `if let` / `while let`.
- Dynamic boundaries: a value whose static type is `any` (json values, `any` parameters) flowing into an annotated `let`, a typed parameter or a typed return is checked at run time against `int`, `float` (an int is widened), `bool`, `string`, `T?` (json `null` is `none`), `list<T>` and `map<string, T>` (element-wise), failing with the catchable error `expected int value, got string` on every backend. Statically typed code is never checked.

## 3. Functions, Contracts, Memoization, Generics
```vanta
fn clamp<T>(x: T, lo: T, hi: T) -> T {           // monomorphized in --opt & --native
    if x < lo { return lo }
    if x > hi { return hi }
    return x
}

fn withdraw(bal: int, amt: int) -> int            // Design-by-Contract (all 4 backends)
    requires amt > 0
    requires amt <= bal
    ensures result >= 0
{ return bal - amt }

@verified                                          // every check inside must be PROVEN at compile time
fn at(xs: list<int>, i: int) -> int                // (bounds, overflow, shift, contracts; VANTA022 if
    requires i >= 0 && i < len(xs)                 // not), and every direct caller must prove `requires`.
{ return xs[i] }                                   // --opt then drops this bounds check. `@verified(bounds,
                                                   // contract)` limits the kinds. Not covered: termination,
                                                   // pop/unwrap/throw failures, calls via fn values/modules,
                                                   // method-call sites (entry check stays). Struct-field
                                                   // lengths work: `requires i < len(self.items)`.

memo fn fib(n: int) -> int {                      // automatic memoization (all 4 backends)
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}

const fn pow2(n: int) -> int { ... }              // compile-time const evaluation
```

## 4. Structs, Algebraic Enums, Exhaustive Match, Ownership
```vanta
struct Vec2 { x: float, y: float }
impl Vec2 { fn len2(self) -> float { return self.x * self.x + self.y * self.y } }

enum Mode { Fast, Safe(int), Custom(float, float) }   // uniform `.` syntax (no `::`)
let v = match m {                                     // compile-time exhaustiveness check
    Mode.Fast => 1.0,
    Mode.Safe(k) => float(k),
    Mode.Custom(a, b) => a + b,
}

// First-class Borrow Checker (&T / &mut T) across all 4 backends (`const T*`/`T*` in --opt):
fn inc(p: &mut int) { *p += 1 }
fn fill(xs: &mut list<int>) { xs.push(42) }   // zero-copy pointer mutation in --opt
// Statically rejects: double &mut, & + &mut conflicts, mutating while borrowed,
// mutating through &T, conflicting call args f(&mut x, &mut x), and dangling returns.

// First-class function types & lambdas (works in --opt too):
fn apply(f: fn(int) -> int, x: int) -> int { return f(x) }
let ys = [1, 2, 3].filter(fn(x: int) -> bool => x > 1).map(fn(x: int) -> int => x * 10)

// Deterministic RAII destruction: structs with `fn drop(self)` enforce move semantics
// Ownership rules do not depend on annotations: a call to a function with unannotated
// parameters is re-checked with the types of its arguments, and what the body would do
// to a `&mut`, a destructor-owning value, an immutable binding or shared `par for` state
// is reported at the call (`in this call to 'dup': use of moved value 'p'`). A move-only
// or destructor-owning value cannot flow where the checker cannot follow it (an `any`
// container, a function value with unannotated parameters, an unannotated return type).
// Arenas: `import "arena"` -> `let a = arena.new(); let b = a.alloc(raw.alloc(64)); a.free()` (static lifetime check + runtime use-after-free checks across structs, containers, and raw buffers in all backends including `--native`)
```

## 5. Control Flow, Parallelism, Concurrency, Debugging
- Loops: `for i in 0..n` (exclusive), `for i in 0..=n` (inclusive), `for (i, x) in enumerate(xs)`, `for (k, v) in m.entries()`, `while cond { ... }`
- Multi-core data parallelism: `par for i in 0..n { out[i] = work(i) }` (POSIX `pthread` workers under `--opt`, goroutines under `--native`/VM/`--interp`)
  - Sharing rule: the body may not modify state declared outside it, except by writing the slot that belongs to its own iteration (`out[i]`, or the row-major `out[i * w + j]`). A container the body writes this way may only be *read* at the slot expression(s) it writes (plus `len(out)`): reading another index, iterating it or passing it whole is rejected, because another iteration may be writing that slot. A function value called in the body must have a known identity (a named function, a `let`-bound closure, or a parameter whose argument is one of those at every call site).
- Fibers & channels: `let ch = chan[int](4); spawn { ch <- 42 }; let v = <-ch`
  - `chan<T>(cap)` is a typed channel (`cap` 0 = unbuffered rendezvous; a negative capacity throws `chan capacity must be >= 0`). `ch.close()` closes it; `for v in ch { ... }` receives until the channel is closed and drained. Sending on a closed channel, receiving from a closed and empty one and closing twice throw catchable errors (`send on closed channel`, `receive from closed channel`, `close of closed channel`). Receivers blocked on a channel wake when it closes.
  - Sending moves the value: a struct with `drop` is dropped by whoever ends up holding it (the receiver), never by the sender.
  - `spawn { ... }` returns `fiber<T>`, where `T` is the type of the body's `return`s / trailing expression (with neither, `join()` returns `none`). `f.join()` (aliases `await`, `wait`) waits and returns the result; an error thrown and not caught inside the fiber is rethrown at `join`. `f.done()` tests completion without waiting. A `spawn` used as a statement is detached.
  - When every fiber (main included) is blocked, the program prints `fatal error: all goroutines are asleep - deadlock!` to stderr and exits with status 2 on every backend. On the interpreter and VM a Go goroutine/stack dump follows that line on stderr; under `--opt` it does not.
  - Under `--opt`, fibers are stackful coroutines (8 MB guarded stacks, own recursion budget) run M:N on one worker thread per core (`VANTA_FIBER_WORKERS=n` overrides); a fiber blocked on a channel parks without blocking its thread. Scheduling is cooperative: a fiber yields only when it blocks on a channel or join. `VANTA_OPT_TSAN=1` builds with ThreadSanitizer (testing only).
- Debugging: `dbg(expr)` prints `[dbg] <val>` to stderr and returns `expr` with its exact type
- Cleanup & errors: `defer close()`, `try { throw "e" } catch e { ... } finally { ... }`; `.unwrap()` on `none` or `err` and runaway recursion (`"stack overflow"`) fail with catchable errors across all four backends including `--opt`

## 6. Standard Library Modules
`math`, `strings`, `json`, `os`, `io`, `time`, `random`, `re`, `datetime`, `net`, `http`, `crypto`, `url`, `proc`, `array`, `raw`, `arena`, `simd` (`f64x4`, `i64x4`, `dot`, `sum`, `add`, `sub`, `mul`, `scale`, `fma`, `dot_i64`, `add_i64`). Full signatures: `docs/api.md`. Backend × feature support (verified): `docs/capability-matrix.md`. Machine-readable mirrors (generated by `vanta docgen`, drift-tested): `docs/stdlib.json` (signatures/params/effects/backends), `docs/diagnostics.json` (VANTA codes), `docs/capabilities.json` (backend × feature), `docs/examples.jsonl` (validated snippets); syntax: `docs/grammar.ebnf`.

## 7. Backend differences agents hit first (verified)
- `--opt` has no free-function forms for `keys`, `values`, `split`, `pop`, or `bool` (`--opt backend: undefined variable "keys"`); use the methods `m.keys()`, `m.values()`, `s.split(sep)`, `xs.pop()`. `random.choice` and `random.shuffle` are unsupported in `--opt` (`stdlib call random.choice not yet supported in --opt (use --native)`); plain `vanta build` falls back to `--native` for such programs, explicit `--opt` fails.
- `math.pow(x, y)` is rejected by the checker on every backend (`expected 1 argument(s), got 2`): the checker's `math` table declares `pow` with one parameter while the runtime takes two. Use the `**` operator instead (`2.0 ** 10.0`); `vanta run --no-check` on the VM/interpreter also reaches the working two-argument runtime.
- Free `len(set)` works under `--opt`/`--native` but throws `len expects string, list, map, or array, got set` on the interpreter/VM; use `s.len()` everywhere.
- `simd.backend()` returns `"go-runtime"` (interpreter/VM), `"native-go"` (`--native`), or `"llvm-simd"` (`--opt`); never compare it for equality across backends.
- Freestanding objects (`vanta build --opt --freestanding`) reject cleanly, at compile time: generators, fibers/channels, `defer`, `net`/`http`/`json` modules, `string.upper`/`lower`-style case conversion, and `bigint`/`decimal`. Plain arithmetic, `simd`, and `raw`/`arena` build (used as objects/libraries, not runnable programs); printing an enum value currently fails C compilation (`fputs` undeclared) — a codegen bug, not a clean rejection.
- An inclusive range ending at the largest `int` (`for i in lo..=9223372036854775807`) completes on the VM and `--opt` but does not terminate on the interpreter and `--native` (verified hang); avoid `..=` with the `int64` maximum as the bound on those backends.

## 8. C Interop (`--opt`)
```vanta
@header("sqlite3.h")                  // #include; @include("dir") adds -I
@link("sqlite3")                      // -lsqlite3 (or a .a/.o path, or raw flags)
extern type sqlite3                   // opaque handle: none = NULL, h.is_null(), h.addr()
extern fn sqlite3_open(path: cstr, out: &mut sqlite3) -> i32
@cname("sqlite3_errmsg") extern fn errmsg(db: sqlite3) -> cstr
extern fn strdup(s: cstr) -> owned_cstr   // copied, then free()d
```
- Bodiless `extern fn` calls C directly under `--opt`. The VM and `--interp` raise `extern function 'f' is implemented in C and needs a compiled backend`. `--native` links only `Ext_<name>` Go functions from a project `ffi.go`; without one, a `--native` binary builds but calling the bodiless `extern fn` fails at run time with the same "needs a compiled backend" error.
- Boundary types:
  - `i8`..`i64`, `u8`..`u64`, `isize`, `usize`: range-checked `int`. An out-of-range value is a catchable runtime error.
  - `f32`/`f64` are `float`.
  - `cstr` is a borrowed `const char*`; `cstr?` lets you pass `none` as `NULL`.
  - `owned_cstr` is a `char*` result that Vanta frees.
  - `cptr` is a `void*`; `cptr(n)` makes one from an integer.
  - `&mut i32` / `&mut Handle` are out-parameters.
- Outside `extern` signatures, `i32` and the other C integer names mean `int`. `cstr` is an error there.
- `vanta bindgen header.h [-o out.vt] [--prefix p] [--link lib] [-I dir]` writes these declarations from a header. It skips variadics, `va_list`, by-value structs/unions and macros, with a comment for each. See `docs/bindgen.md` and `packages/sqlite`.
