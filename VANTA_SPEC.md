# Vanta AI-Ready Language Specification (v0.1)

A compact, self-contained specification enabling any LLM or developer to write
idiomatic, type-safe, LLVM-optimized Vanta (`.vt` or `.vanta`) in one pass.

## 1. CLI & Execution Modes
- `vanta run [--fast|--interp|--opt] file.vanta` — run on VM (default), interpreter, or zero-GC Clang/LLVM `-O3` (`--opt`)
- `vanta build [--native|--opt [--debug]] file.vanta -o out` — standalone bytecode, Go native, or zero-GC LLVM binary (`--debug` emits `#line` + DWARF for LLDB/GDB)
- `vanta check file.vanta` — static type, exhaustiveness, borrow-checker (`&T`/`&mut T`), move-ownership, and arena lifetime check
- `vanta profile [--trace out.json] file.vanta` — built-in function hotspot profiler + Chrome Trace / Perfetto JSON export
- `vanta debug file.vanta` — interactive source-level step debugger (`b`, `c`, `s`, `n`, `l`, `locals`, `p`, `bt`, `q`)
- `vanta test [path]` — runs `test_*` functions in `*_test.vt`
- `vanta fmt -w file.vanta` / `vanta doc file.vanta` / `vanta lsp` / `vanta bench`
- `vanta registry serve [--dir ./reg --port 8787]` / `vanta publish` / `vanta search` / `vanta get pkg@ver`

## 2. Syntax & Core Types
- Bindings: `let x = 1` (immutable), `let mut y = 2` (mutable), `const N = 10`
- Primitives: `int` (i64), `float` (f64), `bool`, `string`, `none`, `void`
- Exact numerics: `bigint("12345...")`, `decimal("19.99")`
- Interpolation: `"x=${x}, sum=${a + b}"`
- Collections: `list<T>` (`[1, 2]`, unannotated `let xs = []` infers `T` from `.push(v)`), `map<K, V>` (`{"a": 1}`), `set<T>`, `array<i64|f64|u8>` (`array.f64([])`), `[T; N]` fixed value arrays, `(T1, T2)` tuples (`(1, "a")`, access `.0`, `.1`)
- Option & Result: `T?`, `some(v)`, `none`, `x ?? default`, `obj?.field`, `ok(v)`, `err(e)`, `expr?` (early-return propagation on `Result` AND `Option`)
- Comprehensions & pipes: `[x * x for x in 0..10 if x % 2 == 0] |> map(x => x + 1) |> sum()`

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
// Arenas: `import "arena"` -> `let a = arena.new(); let b = a.alloc(raw.alloc(64)); a.free()`
```

## 5. Control Flow, Parallelism, Concurrency, Debugging
- Loops: `for i in 0..n` (exclusive), `for i in 0..=n` (inclusive), `for (i, x) in enumerate(xs)`, `for (k, v) in m.entries()`, `while cond { ... }`
- Multi-core data parallelism: `par for i in 0..n { out[i] = work(i) }` (POSIX `pthread` workers under `--opt`, goroutines under `--native`/`--interp`)
- Fibers & channels: `let ch = chan[int](4); spawn { ch <- 42 }; let v = <-ch`
- Debugging: `dbg(expr)` prints `[dbg] <val>` to stderr and returns `expr` with its exact type
- Cleanup & errors: `defer close()`, `try { throw "e" } catch e { ... } finally { ... }`

## 6. Standard Library Modules
`math`, `strings`, `json`, `os`, `io`, `time`, `random`, `re`, `datetime`, `net`, `http`, `crypto`, `url`, `proc`, `array`, `raw`, `arena`, `simd` (`f64x4`, `i64x4`, `dot`, `sum`, `add`, `sub`, `mul`, `scale`, `fma`, `dot_i64`, `add_i64`).
