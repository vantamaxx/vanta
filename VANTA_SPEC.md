# Vanta AI-Ready Language Specification (v0.1)

A compact, self-contained specification enabling any LLM or developer to write
idiomatic, type-safe, LLVM-optimized Vanta (`.vt` or `.vanta`) in one pass.

## 1. CLI & Execution Modes
- `vanta run [--fast|--interp|--opt] file.vanta` — run on VM (default), interpreter, or zero-GC Clang/LLVM `-O3` (`--opt`)
- `vanta build [--opt|--native|--bytecode] [--debug] file.vanta -o out` — zero-GC LLVM binary by default (falling back to Go native, then standalone bytecode); `--debug` emits `#line` + DWARF for LLDB/GDB
- `vanta check file.vanta` — static type, exhaustiveness, borrow-checker (`&T`/`&mut T`), move-ownership, and arena lifetime check
- `vanta profile [--trace out.json] file.vanta` — built-in function hotspot profiler + Chrome Trace / Perfetto JSON export
- `vanta debug file.vanta` — interactive source-level step debugger (`b`, `c`, `s`, `n`, `l`, `locals`, `p`, `bt`, `q`)
- `vanta test [path]` — runs `test_*` functions in `*_test.vt`
- `vanta fmt -w file.vanta` / `vanta doc file.vanta` / `vanta lsp` / `vanta bench`
- `vanta registry serve [--dir ./reg --port 8787]` / `vanta publish` / `vanta search` / `vanta get pkg@ver`

## 2. Syntax & Core Types
- Bindings: `let x = 1` (immutable), `let mut y = 2` (mutable), `const N = 10`. Immutability is deep for the binding's own value: a `let` list, map, set, array or struct cannot be reassigned *or* modified in place (`xs[0] = 9`, `xs.push(4)`, `p.x = 2`, `p.inner.y = 3`, `&mut p.x`, and methods that modify `self` all need `let mut`). A `let r = &mut x` binding may still be written through (the reference is the capability), and by-value function parameters are mutable.
- Value semantics: lists, maps, sets and structs (and tuples, options, results and enum values that contain them) are **values**. `let b = a`, passing `a` to a function, returning it, storing it in a container or field, reading an element into a variable and binding a loop/pattern variable all behave as if the value were copied. The backends do not copy (they share storage in different ways), so the checker makes sharing unobservable instead: once two places share a value and it is modified in place through one of them, any later use of the other is a compile error (`use of 'a' after the value it shares with 'b' was modified`) until that variable is assigned again. Consequences: a function that modifies a by-value parameter cannot change what the caller sees (the caller's variable cannot be used after such a call: `use of 'xs' after it was passed by value to 'f'`); to modify the caller's value take `&mut T` and pass `&mut x`; to keep both, make one independent with `copy(x)` (a deep copy, available on all four backends). Sharing that is never followed by a modification, or whose other side is never used again (a move), is free. The exceptions are reference types, which are one shared storage on every backend: typed arrays (`array<T>`: element writes through any handle are seen by all, and a function may write into an array argument only if the caller's binding is `let mut`), raw buffers, channels, arenas and function values. A method that modifies `self` modifies the receiver in place on every backend. A function value that modifies a by-value parameter in place cannot be stored, returned or handed to a built-in higher-order method (declare the parameter `&mut T`).
- Primitives: `int` (checked signed i64 with catchable errors on overflow, `MinInt64 / -1`, shifts outside `0..63`, and out-of-range float/string `int(...)`; explicit wrapping via `wrapping_add`/`wrapping_sub`/`wrapping_mul` and fixed-width constructors `int8`..`uint64`), `float` (f64), `bool`, `string`, `none`, `void`
- Exact numerics: `bigint("12345...")`, `decimal("19.99")`
- Interpolation: `"x=${x}, sum=${a + b}"`
- Collections: `list<T>` (`[1, 2]`, unannotated `let mut xs = []` infers `T` from `.push(v)`), `map<K, V>` (`{"a": 1}`), `set<T>`, `array<i64|f64|u8>` (`array.f64([])`), `[T; N]` fixed value arrays, `(T1, T2)` tuples (`(1, "a")`, access `.0`, `.1`)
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
  - When every fiber (main included) is blocked, the program prints `fatal error: all goroutines are asleep - deadlock!` to stderr and exits with status 2 on every backend.
  - Under `--opt`, fibers are stackful coroutines (8 MB guarded stacks, own recursion budget) run M:N on one worker thread per core (`VANTA_FIBER_WORKERS=n` overrides); a fiber blocked on a channel parks without blocking its thread. Scheduling is cooperative: a fiber yields only when it blocks on a channel or join. `VANTA_OPT_TSAN=1` builds with ThreadSanitizer (testing only).
- Debugging: `dbg(expr)` prints `[dbg] <val>` to stderr and returns `expr` with its exact type
- Cleanup & errors: `defer close()`, `try { throw "e" } catch e { ... } finally { ... }`; `.unwrap()` on `none` or `err` and runaway recursion (`"stack overflow"`) fail with catchable errors across all four backends including `--opt`

## 6. Standard Library Modules
`math`, `strings`, `json`, `os`, `io`, `time`, `random`, `re`, `datetime`, `net`, `http`, `crypto`, `url`, `proc`, `array`, `raw`, `arena`, `simd` (`f64x4`, `i64x4`, `dot`, `sum`, `add`, `sub`, `mul`, `scale`, `fma`, `dot_i64`, `add_i64`).

## 7. C Interop (`--opt`)
```vanta
@header("sqlite3.h")                  // #include; @include("dir") adds -I
@link("sqlite3")                      // -lsqlite3 (or a .a/.o path, or raw flags)
extern type sqlite3                   // opaque handle: none = NULL, h.is_null(), h.addr()
extern fn sqlite3_open(path: cstr, out: &mut sqlite3) -> i32
@cname("sqlite3_errmsg") extern fn errmsg(db: sqlite3) -> cstr
extern fn strdup(s: cstr) -> owned_cstr   // copied, then free()d
```
- Bodiless `extern fn` calls C directly under `--opt`. The VM and `--interp` raise `extern function 'f' is implemented in C and needs a compiled backend`. `--native` links only `Ext_<name>` Go functions from a project `ffi.go`.
- Boundary types:
  - `i8`..`i64`, `u8`..`u64`, `isize`, `usize`: range-checked `int`. An out-of-range value is a catchable runtime error.
  - `f32`/`f64` are `float`.
  - `cstr` is a borrowed `const char*`; `cstr?` lets you pass `none` as `NULL`.
  - `owned_cstr` is a `char*` result that Vanta frees.
  - `cptr` is a `void*`; `cptr(n)` makes one from an integer.
  - `&mut i32` / `&mut Handle` are out-parameters.
- Outside `extern` signatures, `i32` and the other C integer names mean `int`. `cstr` is an error there.
- `vanta bindgen header.h [-o out.vt] [--prefix p] [--link lib] [-I dir]` writes these declarations from a header. It skips variadics, `va_list`, by-value structs/unions and macros, with a comment for each. See `docs/bindgen.md` and `packages/sqlite`.
