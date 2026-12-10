# <picture><source media="(prefers-color-scheme: dark)" srcset="docs/img/logo.png"><img src="docs/img/logo-light.png" width="28" height="28" alt=""></picture> Vanta

**Python-simple. Rust-safe. C/LLVM-fast.**

Vanta is a modern programming language implemented from scratch in Go
(lexer, parser, static type checker with rich diagnostics, tree-walking
interpreter, bytecode compiler + VM, Go native backend, **zero-GC Clang/LLVM
`-O3` optimizing AOT backend (`--opt`)**, built-in **LSP server**, REPL,
formatter, doc generator, test runner, and standalone-binary builder — zero
dependencies).

Created by [Daniel Huang](https://djhuang.cv). Open source under
[Apache-2.0](LICENSE); the name "Vanta" is a trademark, see
[TRADEMARKS.md](TRADEMARKS.md).

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/bench-dark.svg">
    <img src="docs/img/bench-light.svg" width="860" alt="Benchmark chart: on six small programs, Vanta --opt finishes in 4 to 33 ms, level with or ahead of Rust -O, and well ahead of Node and Python. Full numbers are in the Benchmarks table below.">
  </picture>
</p>

<p align="center">
  <img src="docs/img/galaxy-merger.svg" width="860" alt="Four frames of a simulated collision between two galaxies of 512 stars each: approach, first passage, tidal bridges, merged core.">
  <br>
  <sub>Two galaxies colliding: a 1,024-body gravity simulation computed and drawn by one Vanta program
  (<a href="research/nbody_research.vanta">source</a>, <a href="research/report.md">write-up</a>).
  The chart above is drawn by <a href="examples/bench_chart.vt">a Vanta program</a> too.</sub>
</p>

```vanta
let name = "world"
print("hello ${name}!")                       // string interpolation

fn fib(n: int) -> int {                        // typed, inferred where omitted
    if n < 2 { return n }
    fib(n - 1) + fib(n - 2)
}
print(fib(20))                                 // 6765

let evens = [x * x for x in 0..10 if x % 2 == 0]   // comprehensions + ranges
print(evens |> map(fn(x) => x + 1) |> sum())      // pipe operator
```

## Quick start

```sh
make build                   # single static binary, zero external dependencies
# or via Homebrew:
brew tap vantamaxx/vanta && brew install vanta

vanta -e 'print("hello vanta!", 21 * 2)'                     # inline one-liner
vanta run examples/hello.vt                                  # bytecode VM (default)
vanta run --opt examples/modern.vt                           # zero-GC LLVM -O3
vanta repl                                                   # interactive REPL
vanta check examples/structs.vt                              # static type/borrow/arena check
vanta build --opt examples/modern.vt -o modern               # standalone LLVM -O3 binary
vanta build --opt --debug examples/modern.vt -o modern       # with #line + DWARF for LLDB/GDB
vanta build --opt --lib vmath.vanta -o libvmath.a            # C-ABI library + .h header
vanta build --opt --freestanding kern.vanta -o kern.o        # zero-libc freestanding object
vanta profile --trace out.json examples/modern.vt            # hotspot profiler + Chrome Trace
vanta debug examples/hello.vt                                # interactive step debugger
vanta lsp                                                    # built-in Language Server (stdio)
vanta fmt -w examples/hello.vt                               # canonical formatter
vanta test examples/project                                  # isolated *_test.vt runner
vanta doc examples/project/lib/mathx.vt                      # Markdown docs from ///
vanta registry serve --dir ./reg --port 8787                 # self-hosted HTTP package registry
                                                             # (localhost only; set VANTA_REGISTRY_TOKEN and --host to expose it)
vanta publish --registry http://127.0.0.1:8787               # publish package (vanta.toml)
vanta completion zsh                                         # bash / zsh / fish completions
vanta bench                                                  # benchmark vs Rust / Node / Python 3
```

See [VANTA_SPEC.md](VANTA_SPEC.md) for the 1-page AI-ready language specification,
[CHANGELOG.md](CHANGELOG.md) for release notes, and
[research/report.md](research/report.md) for a full computational astrophysics
N-body simulation & scaling study built 100% in Vanta.

## Why Vanta

| | Vanta | Python | Rust | Go | JavaScript |
|---|---|---|---|---|---|
| Static checking + rich diagnostics | ✅ (gradual, inferred, carets, hints) | ❌ | ✅ | ✅ | ❌ |
| Null safety (`T?`, `none`, `??`, `?.`) | ✅ | ❌ | ✅ (`Option`) | ❌ | ❌ |
| Immutable by default (`let` vs `let mut`) | ✅ | ❌ | ✅ | ❌ | ❌ |
| Algebraic `enum` + exhaustive `match` | ✅ (uniform `.` syntax) | ❌ | ✅ | ❌ | ❌ |
| `?` error propagation (`Result` & `Option`) | ✅ | ❌ | ✅ | ❌ | ❌ |
| Tuples, destructuring, pipes, comprehensions | ✅ | partial | partial | ❌ | ❌ |
| Cheap concurrency (fibers + channels) | ✅ | ❌ | ✅ (threads) | ✅ (goroutines) | ❌ |
| Borrow checker (`&T`/`&mut T`) + arenas + `Drop` | ✅ (all 4 backends; raw ptrs in `--opt`) | ❌ | ✅ | ❌ | ❌ |
| Zero-GC LLVM `-O3` + C-ABI `--lib` + `--freestanding` | ✅ | ❌ | ✅ | ❌ | ❌ |
| Built-in `requires`/`ensures` contracts | ✅ (all 4 backends) | ❌ | ❌ | ❌ | ❌ |
| First-class `par for` multi-core loops | ✅ (persistent pthread pool!) | ❌ (GIL) | crate (`rayon`) | manual | ❌ |
| Auto-memoized `memo fn` | ✅ (compiler built-in) | decorator | ❌ | ❌ | ❌ |
| Built-in LSP, profiler, debugger, fmt, test, registry | ✅ (single binary) | ❌ | separate tools | separate tools | ❌ |

### Safety that Python doesn't give you

The checker runs before execution (and can be run standalone with
`vanta check`) and rejects, among other things:

- assigning to an immutable binding (`let x = 1` then `x = 2` — use `let mut`)
- type mismatches against annotations (`let x: int = "s"`)
- passing `none` where a non-optional is required
- argument/return type mismatches, undefined variables, unknown types
- `break`/`continue` outside loops, `return` outside functions

Types are inferred (`let xs = [1, 2, 3]` knows `list<int>`) and annotations
are optional — the checker is gradual: unannotated code is still checked
against everything it can prove.

### Concurrency like Go, syntax like a scripting language

Fibers are goroutine-backed and communicate over typed channels
(available in every backend):

```vanta
fn sum_range(ch, lo: int, hi: int) {
    let mut s = 0
    for i in lo..hi { s += i }
    ch <- s
}
let ch = chan[int](4)
spawn { sum_range(ch, 0, 250) }
spawn { sum_range(ch, 250, 500) }
// ...
for _ in 0..4 { total += <-ch }
```

## Language tour

```vanta
// bindings: immutable by default
let mut count = 0
count += 1
const PI = 3.14159

// functions, closures, arrow lambdas
let inc = fn(x) => x + 1
fn counter() { let mut n = 0 return fn() { n += 1 return n } }

// control flow as expressions
let grade = if score >= 90 { "A" } else { "pass" }
for i in 0..10 { ... }        // range loop (counting loop, no list built)
for x in xs { ... }
while cond { ... }

// match with guards and alternation
return match x {
    0 => "zero",
    1 | 2 => "tiny",
    n if n > 100 => "huge",
    _ => "regular",
}

// structs + methods (Rust-style impl blocks)
struct Point { x: float, y: float }
impl Point { fn dist(self) -> float { return self.x * self.x + self.y * self.y } }

// algebraic enums with exhaustive match checking (uniform `.` syntax, no `::`)
enum Shape { Circle(float), Rect(float, float), Point }
let area = match Shape.Circle(2.0) {
    Shape.Circle(r) => 3.14159 * r * r,
    Shape.Rect(w, h) => w * h,
    Shape.Point => 0.0,
}

// tuples, destructuring, and `?` error propagation (for Result AND Option)
fn half_even(xs: list<int>) -> int? {
    let v = find_even(xs)?
    return some(v / 2)
}
let (a, b) = (42, "vanta")
for (i, item) in enumerate(["a", "b"]) { print("${i}: ${item}") }

// built-in Design-by-Contract (`requires` / `ensures` with `result`)
fn withdraw(balance: int, amount: int) -> int
    requires amount > 0
    requires amount <= balance
    ensures result >= 0
{
    return balance - amount
}

// auto-memoized pure functions (`memo fn`) — O(2^n) DP solved in microseconds
memo fn fib(n: int) -> int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}

// first-class multi-core data parallelism (`par for` -> pthreads under --opt)
par for i in 0..n { out[i] = compute(i) }

// transparent expression/pipeline debugger (`dbg`)
let total = [1, 2, 3, 4] |> filter(x => x % 2 == 0) |> dbg() |> sum()

// Option / Result
let maybe: int? = some(5)
print(maybe.unwrap_or(0))     // 5
print(none ?? 42)             // 42
print(match ok(7) { Ok(v) => v * 2, Err(e) => -1 })

// errors you can catch
try { throw "boom" } catch e { print("caught ${e}") } finally { print("done") }

// deterministic cleanup (runs LIFO on every exit path)
fn with_file() {
    defer print("closed")
    print("working")
}

// generators: yield suspends; iterate or pull with .next()
fn squares(n) { let mut i = 0 while i < n { yield i * i i += 1 } }
for x in squares(3) { print(x) }

// bitwise + width-wrapping conversions
print((0xFF & 0x0F) << 2, int8(200))

// collections everywhere
let m = {"a": 1}
m["b"] = 2
print(m.get("b"))             // some(2)
print(m["missing"])           // none (indexing a missing key yields none)
```

More in [`examples/`](examples/): `showcase_mandelbrot.vt` (`par for` fractal renderer & multi-core speedup),
`showcase_contracts_dp.vt` (`requires`/`ensures`, `memo fn`, enums, `?`, `dbg`),
`showcase_ml.vt` (SIMD + `par for` ML trainer & 200k batch inference),
`modern.vt` (enums + tuples + `?` + SIMD), `hello.vt`, `fizzbuzz.vt`, `structs.vt`,
`project/` (init layout with lib + tests),
`concurrent.vt` (fibers), `json_demo.vt`, `todo.vt` (CLI args),
`http_server.vt` (HTTP server + client), `numeric.vt` (bigint/decimal/arrays), `ownership.vt` (drop + tail calls),
`systems.vt` (arenas + raw buffers), `ffi/` (extern + ffi.go demo).

### Stdlib modules

`import "math"`, `"strings"`, `"json"`, `"os"`, `"io"`, `"time"`, `"random"`,
`"re"` (regex), `"datetime"` (typed date-times with strftime-style formats),
`"net"` (TCP listen/dial/connections), `"http"` (client + server),
`"array"` (typed numeric arrays: `array.i64/f64/u8`) — plus exact numerics:
`bigint("...")` arbitrary-precision integers and `decimal("19.99")` exact
decimals participate in ordinary arithmetic/comparison. Bitwise operators
(`& | ^ << >> ~`) and width-wrapping constructors (`int8(200) == -56`) too.
globals (`print`, `len`, `map`/`filter`/`reduce`, `range`, `sorted`, `args`, …),
methods on lists/strings/maps/sets (`push`, `upper`, `keys`, `get`, `union`, …),
bitwise operators (`& | ^ << >> ~`) and width-wrapping constructors
(`int8(200) == -56`).

Imports resolve relative paths (`import "./util.vt" as util`) and bare paths
by searching upward from the importer (`import "lib/util"`) or under
`vendor/<name>/<name>.vt`. `vanta init` scaffolds a project (vanta.toml +
main.vt); `vanta get <git-url-or-local-path>` fetches packages into vendor/
and records them under `[requires]`. With `$VANTA_REGISTRY` pointing at a
JSON index (file or URL: `{"packages": {"cool": {"latest": "1.0.0",
"versions": {"1.0.0": {"vcs": "<git-or-path>", "dir": "lib"}}}}}`), bare
names work too: `vanta get cool@1.0.0`, `vanta search cool`. `vanta fmt`
formats source in place (`-w` rewrites). Errors carry Vanta-level stack
traces.

## Ownership & determinism

Structs with a `drop` method are **moved, not copied**: the checker tracks
unique ownership for drop types (use-after-move, copying a drop value, and
capturing one in a spawn are compile-time errors), and `drop()` runs
deterministically at scope exit — reverse declaration order, on return and
throw paths alike — skipping values still reachable elsewhere (e.g. moved to
the caller). Tail calls are optimized everywhere (`return f(...)` reuses the
frame; 100k-deep tail recursion runs in constant stack on the VM/interpreter).
Fixed-size arrays (`let a: [int; 3] = [1, 2, 3]`) have value semantics at
every assignment boundary and compile-time lengths (including `const N`
lengths).

## Systems programming

For low-level work, three pieces compose ([examples/systems.vt](examples/systems.vt)):

- **`raw` byte buffers** — `raw.alloc(n)`, `raw.from_string(s)`, indexed bytes,
  little-endian `u16/u32/u64/f64_at` + `put_*`, shared-backing slice views.
- **Arenas** — `arena.new()` + `a.alloc(v)`: values are bulk-freed at
  `a.free()` with no per-value GC work. The checker tracks arena-derived
  values (taint) and rejects use-after-free, allocation from a freed arena,
  returns/escapes of arena values, and spawn captures at compile time; a
  runtime poison check backstops anything the checker can't see.
- **FFI** — declare `extern fn hypot(x: float, y: float) -> float { ... }` with a
Vanta default body (used by the interpreter/VM and native builds without
extras). Put matching `Ext_<name>` Go functions in a project-local `ffi.go`
(same package, may cgo-link C libraries) and `vanta build --native` links
them instead of the defaults — see `examples/ffi/`.

Polymorphism via interfaces (checked statically, erased at runtime):

```vanta
interface Drawable { fn draw(self) -> string }
fn describe(d: Drawable) { return d.draw() }
```

## Four backends, one language

| backend | flag | notes |
|---|---|---|
| **Zero-GC LLVM/Clang (`-O3`)** | `build --opt` / `run --opt` | zero-GC C11 -> `clang -O3 -mcpu=native`; stack structs/enums/tuples, bump-arena strings, hardware SIMD, RAII drops; matches or beats `rustc -O` |
| Native (transpiled Go) | `build --native` | full stdlib + fibers + generics -> Go machine code |
| Bytecode VM | `--fast` (default for `run`) | compiled chunks, upvalue closures, `try/catch` handlers, TCO |
| Tree-walking interpreter | `--interp` | reference semantics; REPL |

All backends share one semantics (the test suite verifies identical output across backends).

## Benchmarks

Measured with `vanta bench` on an Apple Silicon laptop (Apple Clang `-O3
-mcpu=native`, `rustc 1.100 -O`, Go 1.27, Node 24, CPython 3.14). Each cell is
the best of five runs of the whole process, in seconds, so the smallest
numbers are mostly process start-up. Every implementation prints the same
result (checked by the harness). Lowest time per row in bold.

| benchmark | vanta `--opt` | rust `-O` | vanta `--native` | vanta VM | vanta interp | node | python3 |
|---|---:|---:|---:|---:|---:|---:|---:|
| fib(28) naive recursion | **0.004** | 0.005 | 0.008 | 0.121 | 1.428 | 0.053 | 0.050 |
| sieve to 200k | **0.004** | **0.004** | 0.021 | 0.087 | 0.261 | 0.060 | 0.029 |
| numeric loop, 20M iters | **0.015** | 0.019 | 0.054 | 1.506 | 3.935 | 0.051 | 0.652 |
| string build 300k + join | **0.006** | 0.018 | 0.038 | 0.078 | 0.186 | 0.078 | 0.052 |
| dot product 2M f64 × 20 (Vanta: `simd.dot`) | **0.019** | 0.032 | 0.106 | 0.983 | 1.415 | 0.099 | 1.941 |
| Mandelbrot 1000×600 (Vanta: `par for`, others sequential) | **0.033** | 0.087 | 0.047 | 20.293 | 16.962 | 0.271 | 3.068 |

How to read this:

- **`--opt` is in the same class as `rustc -O`** on these small kernels,
  ahead of Node, and far ahead of CPython.
- **Two rows are not like-for-like.** The dot product uses Vanta's built-in
  `simd.dot` against a plain loop in the other languages, and Mandelbrot uses
  `par for` on all cores against single-threaded code. They show what one
  keyword buys you, not that the compiler beats LLVM-compiled Rust.
- **The default `vanta run` (bytecode VM) is slow on tight loops**, slower
  than CPython on the numeric loop and Mandelbrot. Use `--opt` or `--native`
  for compute-heavy code.
- These are micro-benchmarks. They say nothing about large programs.

Reproduce with `vanta bench`; redraw the chart with
`vanta run examples/bench_chart.vt`.

## Built-in Language Server (`vanta lsp`)

Run `vanta lsp` from any editor supporting LSP (VS Code, Neovim, Zed, Helix, Emacs) over JSON-RPC 2.0 stdio:
- Real-time diagnostics (parse, static types, immutability, null-safety, arena lifetimes, exhaustive enum match, "did you mean?" typo hints)
- Hover inferred types
- Autocomplete (keywords, builtins, symbols, plus `.` member completions for struct fields/methods, enum variants, and stdlib modules)
- Go-to-definition and document formatting (`vanta fmt`)

## Limitations (known, documented)

- **Zero-GC `--opt` subset:** `--opt` compiles statically-typed compute,
  systems, enum/struct/tuple, ownership/drop, arena/raw, and SIMD code
  directly to zero-GC C11 + Clang/LLVM `-O3`. Programs using dynamic `any`
  containers, fibers (`spawn`/channels), regex, or `net`/`http` should use
  `vanta build --native` or `vanta run`.
- **Native Go backend subset:** `return`/`break`/`continue` inside *nested*
  if/match/block expressions (e.g. as a call argument) are rejected with a
  clear error directing you to `--fast`; struct/`impl` declarations inside
  functions and method-as-value for builtin methods are unsupported;
  method calls on `any`-typed receivers dispatch dynamically. The checker
  must pass (no `--no-check` for native/`--opt` builds).
- Generics are erased on the interpreter/VM; the native Go backend emits
  real Go type parameters (zero-cost) for generic functions/structs.
  The checker is gradual (`any` is a deliberate escape hatch).
- Ownership is enforced statically for `drop` types, `arena` lifetimes and
  `&T` / `&mut T` borrows rooted in a variable; see the open issues below
  for what the borrow checker does not yet catch.
- Fixed-width int constructors wrap at construction; arithmetic is int64
  (arbitrary precision via `bigint`/`decimal`).
- Native Go drops without stack unwinds: a `throw` unwinding past a native
  drop local may skip its drop.
- Package registries support local indexes or self-hosted HTTP servers via
  `vanta registry serve` and `vanta publish`; version resolution is exact/latest
  with `vanta.lock` pinning.
- Concurrent mutation of shared globals from fibers is synchronized in the
  VM/interpreter; in native Go builds, ordinary Go data-race rules apply.

### Known open issues

Found by differential testing of the four backends and an audit of the
checker. These are bugs or unfinished design, not intended behavior:

- **Struct and list copy semantics differ between backends.** The interpreter
  and VM alias structs on assignment and when passed to functions; `--native`
  and `--opt` copy them, and `--opt` also copies lists. A program that mutates
  a struct or list through a second name can print different results per
  backend.
- **`let` is binding-immutable only.** `let xs = []` followed by
  `xs.push(1)`, `xs[0] = 2` or `p.x = 3` is accepted.
- **`par for` does not reject shared mutable state.** A loop body that
  updates a shared variable is a data race and gives a different answer on
  each backend. Writing to distinct indices of a list is fine.
- **The borrow checker is lexical and conservative, and still has holes:**
  copying a `&mut` out of a container, moving out of a list element or
  through `*r`, moves inside closures, and user methods that mutate `self`
  through `&T` are not caught. Under `--opt` these can still corrupt memory.
- **Remaining type holes:** `if` expressions whose branches have different
  types, field access on `T?`, unknown methods on builtin types, generic
  struct fields, and unannotated functions all fall back to `any`.
  Integer, string and float `match` without a catch-all is a run-time error.
- **Map iteration order** for `for k in m` is unspecified on the interpreter
  and VM, and sorted on `--native` and `--opt`. `keys()`, `values()` and
  `entries()` are sorted everywhere.
- **`--opt` does not support** `defer`, generators, nested functions,
  iterating a string, or lambdas stored in lists; reading a missing map key
  yields the zero value instead of `none`; `upper()`/`lower()` are ASCII-only.
- **`vanta fmt` cannot preserve comments**, so `fmt -w` refuses files that
  contain any.
- **Packages:** `vanta.lock` records no commit or content hash, and a
  registry entry can point at a local path. Only use registries you trust.
- **`http.listen` handlers run concurrently** without synchronizing shared
  dicts or lists.

## Release & Homebrew packaging

- Formula: `packaging/homebrew/vanta.rb` (installs `vanta`, `docs/vanta.1` man page, and `bash`/`zsh`/`fish` completions)
- Release helper: `./scripts/release.sh 1.1.0 vantamaxx`
- GitHub Actions: `.github/workflows/ci.yml` (macOS + Linux `-race` CI) and `.github/workflows/release.yml` (tagged `v*` cross-compiled release archives + `SHA256SUMS.txt`)
- Editor & GitHub Linguist support: `editors/vscode/` TextMate grammar, `.gitattributes`, and `editors/linguist-grammar.yml`

## Project layout

```
lexer.go            tokens, string interpolation parts
parser.go           recursive-descent/Pratt parser + desugaring
checker.go          static type, exhaustiveness, borrow (&T/&mut T), move, & arena checker
diag.go             Elm/Rust-style source snippets, carets, and "did you mean?" hints
consteval.go        compile-time const fn evaluator
interpreter.go      tree-walking interpreter, fibers, modules, profiler/debugger hooks
compiler.go         AST -> bytecode (upvalues, refs, handlers, pattern codegen)
vm.go               stack VM (frames, closures, refs, exception handlers, fibers, TCO)
transpiler*.go      AST + recorded types -> Go source (native backend)
opt_codegen.go      AST -> zero-GC C11/LLVM -O3 (`--opt`, `--debug`, `--lib`, `--freestanding`)
prelude.go          Go runtime support for transpiled programs
builtins.go         global builtins, methods, stdlib modules
stdlib2.go          crypto, url, proc, os paths, and portable `simd` vectors
nethttp.go          net/http module implementations (host side)
lsp.go              built-in JSON-RPC 2.0 Language Server (`vanta lsp`)
profiler.go         built-in function profiler + Chrome Trace JSON (`vanta profile`)
debugger.go         interactive source-level step debugger (`vanta debug`)
completion.go       shell completion generator (`vanta completion bash|zsh|fish`)
registry.go         package registry index, `vanta registry serve`, `vanta publish`, `vanta search`
get.go              `vanta get` package fetching + `vanta.lock`
printer.go          `vanta fmt` AST printer
doc.go              `vanta doc` Markdown generator from `///` comments
test_runner.go      `vanta test` runner
imports.go          import resolution + `vanta init`
value.go            runtime values shared by interpreter/VM
main.go             CLI entry point (`-e`, run, repl, check, build, profile, debug, ...)
build.go            `vanta build` (bytecode, `--native`, `--opt`, `--debug`, `--lib`, `--freestanding`)
bench.go            `vanta bench` (vanta-opt vs rust vs vanta-nat vs vm vs node vs python3)
packaging/homebrew/ Homebrew formula (`vanta.rb`)
editors/            VS Code TextMate grammar + GitHub Linguist definition
docs/vanta.1        Unix man page
research/           100% Vanta-computed N-body astrophysics research project & figures
examples/           runnable programs (`modern.vt`, `systems.vt`, `ownership.vt`, ...)
*_test.go           full multi-backend, borrow-checker, --opt, and CLI test suites
```

Run the tests:

```sh
make test-race
```

## License, credit and the Vanta name

Vanta was created by [Daniel Huang](https://djhuang.cv).

| What | Terms |
|---|---|
| Compiler, interpreter, runtime, tools, example programs | [Apache License 2.0](LICENSE). Keep [NOTICE](NOTICE) when you redistribute. |
| Documentation, spec, research write-ups | [CC BY 4.0](LICENSE-docs.md): reuse with credit |
| The name "Vanta" and any logo | Trademark, **not** covered by the code license: [TRADEMARKS.md](TRADEMARKS.md) |
| Programs you write in Vanta | Yours. No license obligations. |

You can use Vanta for anything, including commercial work, and you can fork
it. A fork must keep the copyright and NOTICE credits, say what it changed,
and use a different name. Version 1.0.0 was released under the MIT License.

To cite Vanta, use the "Cite this repository" button on GitHub
([CITATION.cff](CITATION.cff)). To contribute, see
[CONTRIBUTING.md](CONTRIBUTING.md).
