# AGENTS.md — writing Vanta with no prior knowledge

Vanta is a statically checked language (`.vt`/`.vanta` files) with four
backends sharing one semantics. This file is the workflow contract: build
the compiler, then `check → test → build → run`. Every command and claim
here was verified against the CLI at this commit. For language rules use
[VANTA_SPEC.md](VANTA_SPEC.md); for exact stdlib signatures
[docs/api.md](docs/api.md); for what each backend supports
[docs/capability-matrix.md](docs/capability-matrix.md).

## Build the `vanta` binary (from this repo)

Requirements: Go 1.27+ (`go.mod` sets `toolchain go1.27.0`; older Go
downloads it automatically). Regex semantics follow Go 1.27's
`regexp/syntax` (e.g. `\p{ASCII}`, case-insensitive class names), which
the `--opt` engine ports, so an older toolchain would make backends disagree.
A C compiler (`clang`, else `cc`) is only needed for the `--opt` backend — check with `vanta version --verbose`
(it prints `opt-cc:`).

```sh
make build                 # → ./vanta in the repo root (static, zero deps)
# equivalent without make:
go build -o vanta .
./vanta version            # vanta 1.1.0
./vanta --help             # full usage text (source of truth for flags)
```

Homebrew alternative (no repo build): `brew tap vantamaxx/vanta && brew install vanta`.

## The one predictable workflow

Run these in order, from the repo root or your project directory. File
extensions `.vt` and `.vanta` are interchangeable.

```sh
vanta check path/to/file.vt        # 1. parse + type/borrow/ownership/arena check (exit 1 on any error)
vanta test path/to/project         # 2. run *_test.vt `test_*` functions (VM default; exit 1 if any fail)
vanta build path/to/file.vt -o prog   # 3. standalone binary (default backend chain, see below)
./prog arg1 arg2                   # 4. run it; args arrive as the global `args` list
```

For quick iteration without building a binary:

```sh
vanta run path/to/file.vt [args...]        # bytecode VM (default)
vanta run --interp path/to/file.vt         # tree-walking interpreter (reference semantics)
vanta run --opt path/to/file.vt            # zero-GC Clang/LLVM -O3 (needs clang/cc)
vanta -e 'print("hello", 21 * 2)'          # inline snippet (checker on)
vanta run --no-check path/to/file.vt       # VM/interpreter only — skips the checker (see pitfalls)
vanta run path/to/file.vt -- --weird-arg   # `--` ends flag parsing; the rest are program args
vanta fmt -w path/to/file.vt               # canonical format in place (multiple files OK)
vanta doc path/to/file.vt                  # Markdown docs from `///` comments
```

Exit codes (verified 2026-12-13): `0` success · `1` parse/checker errors,
uncaught `throw`/runtime errors, missing files, failing `vanta test`,
explicit-backend **compile** failures · `2` usage errors (unknown command,
missing argument) and channel deadlock · `3` explicit-backend
**unsupported-feature** failures (`--opt backend: … not yet supported`) ·
`4` toolchain failures (missing/broken C compiler or Go build) ·
`exit(n)`/`os.exit(n)` in a program propagates `n`. Plain `vanta build`
fallback is not an error.

## Backend selection and fallback (verified)

| Want | Command |
|---|---|
| Run (dev) | `vanta run [--fast\|--interp\|--opt] [--no-check] file.vt [args]` (`--fast` = VM, default) |
| Build binary | `vanta build [--opt\|--native\|--bytecode] [--debug\|--lib\|--freestanding] file.vt -o out` |
| Test | `vanta test [--interp\|--native\|--opt] [path]` (VM default) |

- Plain `vanta build file.vt -o out` **tries `--opt`, then `--native`, then
  bytecode**, printing e.g. `vanta build: --opt backend unavailable; falling
  back to --native` on stderr when it falls back. Use this unless you need a
  specific backend.
- Explicit `build --opt`, `build --native`, or `build --bytecode` **never**
  falls back: unsupported features fail with exit 3 and a `--opt backend: …`
  (or `native backend: …`) diagnostic (checker errors exit 1, toolchain
  failures exit 4). The output binary never overwrites its own source file.
- `--opt` = zero-GC C11→Clang `-O3` (fastest; `--debug` adds DWARF;
  `--lib` emits a C-ABI `.a`+header; `--freestanding` emits a zero-libc `.o`;
  measured tuning flags `--lto`/`--vec`/`--pgo-generate=<dir>`/
  `--pgo-use=<profdata>` — see [docs/perf-foundation.md](docs/perf-foundation.md)).
- `--native` transpiles to Go and runs `go build` (needs `go` in `PATH`;
  `--target=goos/goarch` cross-compiles). There is no `vanta run --native`:
  native code is build-only.
- `--bytecode` embeds the compiled program in a copy of the `vanta` binary.
- There is no Erlang-style "native run": to compare backends, run with
  `run`/`run --interp`/`run --opt`, or build three binaries.

## Language in 60 seconds (details in VANTA_SPEC.md)

- `let x = 1` immutable; `let mut xs = []` mutable. Immutability is
  **deep**: you cannot `push`, index-assign, or field-assign through a
  `let` binding — declare `let mut`. Function parameters are mutable.
- Lists/maps/sets/structs are values. `let b = a` shares storage
  internally, so the checker forbids using `a` after `b` was mutated
  (`use of 'a' after the value it shares with 'b' was modified`). Use
  `copy(x)` for an independent deep copy, or `&mut T` parameters to mutate
  the caller's value. `sorted(xs)` returns a new list; `xs.sort()` mutates.
- `string` indexes are runes; negative indexes count from the end
  (`s[-1]`, `xs[-1]`). Slices use colons, end-exclusive and clamping:
  `xs[1:3]`, `s[1:3]` — **not** `xs[1..3]`. `m["missing"]` is `none`, never
  an error. `int` division truncates (`-7/2 == -3`); `1.0/0.0 == inf`.
- Checked `int` arithmetic everywhere: overflow, `x/0`, `x%0`, shifts
  outside `0..63`, `MinInt64/-1`, and out-of-range `int(float)` all throw
  catchable errors (`integer overflow`, `division by zero`, …). Use
  `wrapping_add/sub/mul`, `int8(200)`, `bigint("…")`, `decimal("…")` explicitly.
- Typing is gradual and inferred; annotate (`let x: int`, `fn f(a: int) -> int`)
  when you need the checker to follow ownership/contracts. `T?` options do
  not nest; `some(v)` is just `v` typed `T?`; patterns `Some(p)`/`none`.
  `expr?` propagates `none`/`err` from the enclosing function.
- Errors: `throw "msg"` / `try { … } catch e { … } finally { … }`;
  `defer f()` runs LIFO on every exit; contracts `requires`/`ensures
  result …` throw catchable `contract violation in f: requires failed: …` (`Type.method`
  for methods, on every backend).
- `@verified fn f(...)` makes the verifier's checks mandatory: every bounds/
  overflow/shift/contract obligation in `f` must be proven at compile time
  (else VANTA022, exit 1), and each direct caller must prove `f`'s `requires`.
  Add `requires` clauses or use `wrapping_add` etc. to discharge them.
  `@verified(bounds, contract)` limits the kinds. Struct-field lengths are
  tracked (`requires i < len(self.items)` proves `self.items[i]`, also in
  `@verified` methods) until anything could shrink the field (pop, field or
  whole-struct reassignment, `&mut`, a method call, a closure). Method-call
  sites (`s.at(i)`) are not yet required to prove `requires`; the callee's
  entry check still runs there, and `--opt` keeps field-index checks.
  Write midpoints as `lo + (hi - lo) / 2` (proven) — `(lo + hi) / 2` can
  overflow and stays unproven; a binary search written that way verifies.

## Pitfalls (each re-verified 2026-12-13 — see docs/capability-matrix.md)

Fixed in the 2026-12-13 backend-consistency review (each covered by
`TestP0*` in `backendparity_p0_test.go`): `--opt` free `keys`/`values`/
`split`/`pop`/`bool`; `len(set)` on interp/VM; `..=INT64_MAX` ranges on
interp/native; empty `catch`/`finally` blocks (and `vanta fmt` retaining
them); freestanding struct/enum print helpers; `list.sort()` in-place
semantics on all backends. Do not carry those workarounds forward.

1. **`--no-check` does not apply to `--opt`/native**: `run --opt` ignores it
   and still type-checks; native/opt builds require a clean check.
2. **`math.pow(x, y)` works on all backends** (checker fixed); the `**`
   operator (`2.0 ** 10.0`) is equivalent. (`math.tanh`/`sinh`/`cosh` too.)
3. **`random.choice`/`random.shuffle` are unsupported in `--opt`**
   (clean error, exit 3, suggesting `--native`); plain `vanta build`
   falls back opt→native.
4. **`vanta check` takes exactly one file**: extra arguments are silently
   ignored (`check good.vt bad.vt` exits 0). Loop over files yourself.
   (`vanta fmt` does accept multiple files.)
5. **`simd.backend()` differs per backend** (`"go-runtime"` / `"native-go"` /
   `"llvm-simd"`) — never branch on its value for correctness.
6. **Native rejects `return`/`break` inside an `if`/match expression used as
   a call argument** (`native backend: return/break inside if expression is
   not supported … (use --fast)`). Hoist to a variable first.
7. **Bodiless `extern fn`**: calls C under `--opt`; errors at run time on
   VM/interpreter, and on `--native` builds without an `Ext_<name>` in a
   project-local `ffi.go`. `--native` builds use `CGO_ENABLED=0` unless that
   `ffi.go` imports "C" (or you set `CGO_ENABLED` yourself). An `extern fn` **with a Vanta body** runs
   everywhere. See docs/bindgen.md.
8. **Freestanding (`--opt --freestanding`)** cleanly rejects generators,
   fibers/channels, `defer`, `net`/`http`/`json`, case conversion, and
   `bigint`/`decimal` (exit 3). Printing is elided (zero-libc objects);
   struct/enum values build fine.
9. **Deadlock prints a Go goroutine dump** after the `fatal error: all
   goroutines are asleep - deadlock!` line on interpreter/VM (not `--opt`);
   exit code is 2 everywhere.
10. **HTTPS/`http2` under `--opt` is HTTP/1.1-only**: HTTPS is verified
    end-to-end when the build probe finds OpenSSL (connection-refused
    behaviour matches Go backends), but ALPN offers only `http/1.1` (no
    nghttp2), so h2-only servers fail the handshake. The Go backends
    (interp/VM/`--native`) negotiate HTTP/2 over TLS automatically;
    check `resp.proto`. See [docs/http2.md](docs/http2.md).
11. **Matching `Some`/`Ok`/`Err` patterns on a dynamically typed
    (`any`/json) value works on interp/VM/native but is a clean error
    in `--opt`** (exit 3, "not supported in --opt (use --native)").
    Typed option/result matching works everywhere; match loop values
    by literal/`_` patterns under `--opt`, or annotate the option type.

## Pointers

- [VANTA_SPEC.md](VANTA_SPEC.md) — 1-page language spec (audited; start here).
- [docs/api.md](docs/api.md) — stdlib + package signatures (checker-derived).
- [docs/capability-matrix.md](docs/capability-matrix.md) — backend × feature,
  probe-verified at this commit.
- [docs/scorecard.md](docs/scorecard.md) — measured Vanta vs C/C++/Rust/Python/Ruby/R
  on each language's home-turf workload (`go run ./src/tools/scorecard`).
- [docs/http2.md](docs/http2.md) — HTTP/2/HTTP/3 per backend (verified
  server-side; `--opt` is HTTP/1.1-only).
- [docs/bindgen.md](docs/bindgen.md) — calling C (`extern`, `@header`/`@link`, `vanta bindgen`).
- [docs/packages.md](docs/packages.md) — official packages (cli, csv, router, linalg, log, testkit, sqlite).
- [examples/](examples/) — hello, modern, numeric, concurrent, systems, ffi, project layout.
- [docs/stdlib.json](docs/stdlib.json), [docs/diagnostics.json](docs/diagnostics.json),
  [docs/capabilities.json](docs/capabilities.json), [docs/examples.jsonl](docs/examples.jsonl) —
  machine-readable knowledge generated from the checker registries by `vanta docgen [dir]`
  (rerun it after registry changes; `go test -run TestDocgen .` guards drift). Grammar:
  [docs/grammar.ebnf](docs/grammar.ebnf).
- [llms.txt](llms.txt) — machine-readable index of the above.
- `go test -run TestAgentBundleExamples .` — guards the snippets in docs/api.md
  and the reference examples against rot (fast, <30s).
