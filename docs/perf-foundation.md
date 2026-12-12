# Measured `--opt` optimization flags: `--lto`, `--vec`, two-phase PGO

Foundation work for the `--opt` (zero-GC Clang/LLVM) backend: three
opt-in flags whose effects are measured below, not assumed.

```
vanta build --opt [--lto] [--vec] <file.vt> -o prog
vanta build --opt --pgo-generate=<dir> <file.vt> -o prog-inst   # phase 1
vanta build --opt --pgo-use=<merged.profdata> <file.vt> -o prog # phase 2
```

The same flags work on `vanta run --opt …` (they imply `--opt`).
They are **not** accepted with `--native`/`--bytecode` (usage error),
with `--python` extension builds, or under sanitizer builds
(`VANTA_OPT_TSAN`/`VANTA_OPT_ASAN`/`VANTA_OPT_UBSAN`): a requested
flag is either honored or the build fails — never silently dropped.
`vanta test --opt` does not take them (build/run only).

Implementation (at HEAD `a511c7b` the `--opt` backend still lives in
package `main` at the repo root, not under `compiler/`):
`optBuildOpts` in `opt_codegen.go`, flag resolution/probing in
`opt_flags.go`, cache key in `opt_cache.go`, CLI parsing in
`build.go` (`cmdBuildOptModeSandbox`, `cmdBuildMode`) and `main.go`
(`cmdRunMode`). Guarded by `TestOptFlagsLTO`, `TestOptFlagsPGO`,
`TestOptFlagsVec`, `TestOptFlagsCacheKeySensitivity` in
`opt_flags_test.go` (each skips when the host compiler lacks the
feature).

## Semantics guarantee

None of these flags may change results, and the measurements below
verify it (the bench harness asserts byte-identical stdout for every
variant; the Go tests compare against a plain `--opt` build):

- **No fast-math, ever.** No `-ffast-math`/`-fassociative-math` (or
  reassociation-enabling equivalent) is emitted by any path; a test
  asserts this over the resolved flag set. The existing
  `-ffp-contract=off` and the checked-arithmetic C runtime (overflow,
  division-by-zero and shift traps stay catchable errors) are
  unchanged in every variant.
- `--vec` only steers the LLVM loop vectorizer's width choice.
  Without fast-math the vectorizer may not reassociate floating
  point, so element-wise and reduction results stay bit-identical.
- LTO and PGO are code-layout/inlining decisions only; both are
  semantics-preserving by construction in LLVM.

## What each flag does (spellings probed per compiler)

Resolution probes the actual `clang`/`cc` with tiny compile+link
tests (cached per process, and only on a cache *miss* — see Cache
key), trying spellings in order:

| flag | clang invocation | host finding (Apple clang 21.0.0) |
|---|---|---|
| `--lto` | `-flto=thin`, else `-flto` | ThinLTO accepted → **chosen** (faster builds than full LTO; for this backend's single translation unit its runtime effect is expected to be small — see Reading the numbers) |
| `--vec` | `-mllvm -prefer-vector-width=<w>`, else `-mllvm -force-vector-width=<w>` | Apple clang 21's LLVM has **no** `-prefer-vector-width` option (probed: "Unknown command line argument … Did you mean '--force-vector-width'") → the probed **force** spelling is used on this host. Width `<w>` is 256 on amd64 (AVX2), 128 elsewhere (NEON on arm64) |
| `--pgo-generate=<dir>` | `-fprofile-instr-generate=<absdir>/vanta-%p.profraw` | supported; the dir is created at build time |
| `--pgo-use=<profdata>` | `-fprofile-instr-use=<abs profdata>` | supported |

For `--lib`/`--freestanding` the flags apply to the compile step as
well; note `--lto` there produces a ThinLTO bitcode object/archive —
link it with a clang driver (`clang -flto=thin …`) rather than a
plain `ld`/gcc.

`--vec` and `--pgo-*` require a clang with the LLVM options/profile
runtime (a gcc `cc` fails the probe and the build errors clearly);
LTO falls back to full `-flto`, which gcc accepts.

## Cache key

Every `--opt` compile goes through the content-addressed artifact
cache (`docs/perf-latency.md`). The key (now `vanta-opt-cache-v2`) is
SHA-256 over, among the pre-existing fields (generated C/header,
compiler basename+`--version`, vanta version+commit, GOOS/GOARCH,
artifact kind, sandbox/TSan config, FFI flags and referenced-file
contents, dependency hash):

- `lto=` / `vec=` booleans and their resolved spellings when known,
- the `--pgo-generate` directory (it is embedded in the binary),
- the `--pgo-use` path **and the SHA-256 of the profile's contents**
  — retraining a profile therefore never serves a stale artifact
  (covered by `TestOptFlagsCacheKeySensitivity`, including the
  same-path/different-contents case).

Because probing costs a tiny compile, it runs only after a cache
miss; the key uses the boolean flags (deterministic per compiler,
whose basename+version is already in the key), so warm builds with
flags stay as fast as plain warm builds (table below) and are
byte-identical to their cold builds.

## Two-phase PGO workflow

Phase 1 builds an instrumented binary; running it (the *training*
run — representative inputs matter) writes `vanta-<pid>.profraw`
files into the generate dir (override the location at run time with
`LLVM_PROFILE_FILE`). Merge them with `llvm-profdata`, then phase 2
builds the optimized binary:

```sh
# training program (exercises recursion, typed-array loops, json):
cat > train.vt <<'EOF'
import "array"
import "json"
fn fib(n: int) -> int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
print(fib(22))
let mut a = array.f64([])
for i in 0..200000 { a.push(float(i % 97) * 0.25) }
let mut s = 0.0
for i in 0..a.len() { s += a[i] }
print(int(s))
print(json.stringify({"ok": true, "n": int(s)}))
EOF

vanta build --opt --pgo-generate=./pgo-raw train.vt -o train-inst
./train-inst                                   # training run(s)
llvm-profdata merge -output=train.profdata ./pgo-raw/*.profraw
vanta build --opt --pgo-use=./train.profdata train.vt -o train
./train                                        # same stdout, profiled layout
```

`llvm-profdata` is located via `PATH`, else `clang
-print-prog-name=llvm-profdata`, else `xcrun --find llvm-profdata`
(macOS). Profile counters are keyed by function name/CFG hash, so
the per-build temporary `main.c` path does not matter, but the
profile must come from the *same source* that `--pgo-use` compiles;
mismatched profiles produce clang warnings and degraded (still
correct) layout. `--pgo-generate` and `--pgo-use` cannot be combined
in one build. The profile content hash is in the artifact cache key
(above), so swapping in a retrained profile is always a miss.

## Measurements

Reproduce with `src/bootstrap/bench-opt-flags.py` (builds vanta
unless `VANTA_BIN` is set; `REPS` env, default 5). Methodology:
medians of 5 (+1 warm-up for executions), reps **interleaved**
across variants in rotating order so host load drift does not
masquerade as a variant effect; cold builds use a fresh
`VANTA_CACHE_DIR` per rep, warm builds a seeded shared cache — both
on the mandelbrot workload (heaviest generated C of the set);
startup is a trivial `print(42)` binary per variant; runtimes assert
byte-identical stdout across all variants and reps. Cold `--pgo`
builds use the already-merged profile; the one-time phase-1 +
training + merge cost is reported separately at the end.

```
date: 2026-12-11 17:05 PST
machine: Darwin MacBook-Air-2.local 27.2.0 arm64
uname: Darwin MacBook-Air-2.local 27.2.0 Darwin Kernel Version 27.2.0: Wed Oct 14 23:48:06 PDT 2026; root:xnu-13432.41.4~25/RELEASE_ARM64_T8142 arm64
vanta: vanta 1.1.0
clang/cc: Apple clang version 21.0.0 (clang-2100.4.1.1)
go: go version go1.27.4 darwin/arm64
reps: 5 (+1 warm-up per execution cell), median reported
```

### Cold/warm build times — mandelbrot (median ms)

| variant | cold build ms | warm-cache build ms |
|---|---:|---:|
| base | 241.3 | 32.7 |
| lto | 302.3 | 34.6 |
| vec | 362.5 | 33.9 |
| pgo | 299.1 | 35.4 |
| combo | 527.1 | 34.5 |

### Startup latency — `print(42)` binary (median ms)

| variant | startup ms |
|---|---:|
| base | 5.3 |
| lto | 5.7 |
| vec | 5.4 |
| pgo | 5.5 |
| combo | 5.2 |

### Runtime (median ms, byte-identical stdout verified)

| workload | base | lto | vec | pgo | combo | output |
|---|---:|---:|---:|---:|---:|---|
| sieve | 32.4 | 29.9 | 30.3 | 30.8 | 31.5 | `348513` |
| fib | 98.0 | 117.4 | 106.8 | 105.3 | 89.4 | `5702887` |
| numeric | 88.0 | 92.5 | 69.0 | 105.5 | 80.3 | `2399999644
879999` |
| mandelbrot | 58.0 | 53.2 | 55.0 | 60.1 | 56.3 | `45410647` |
| json | 210.5 | 179.3 | 312.4 | 181.0 | 178.3 | `200000000
{"n":200000000,"ok":true}` |

### PGO workflow cost (phase 1 build + 1 training run + merge)

| workload | seconds |
|---|---:|
| sieve | 1.84 |
| fib | 0.61 |
| numeric | 0.61 |
| mandelbrot | 0.66 |
| json | 1.95 |
| hello | 0.41 |

## Reading the numbers

An earlier interleaved run the same day (same harness) is used as a
cross-check; where the two runs disagree, no claim is made.

- **Cold builds** order consistently: base < lto ≈ pgo < vec <
  combo. The vec/combo premium is mostly the one-time feature
  probes (two tiny clang compiles for vec on this host: the prefer
  spelling fails, then force succeeds) — they are included in the
  cold numbers, honestly. Warm builds are flat (~33–35 ms for every
  variant): probes are skipped on hits, exactly as designed.
- **Startup** is flat (5.2–5.7 ms): no variant materially changes
  process startup.
- **sieve, mandelbrot**: all variants within ±8% in both runs —
  treat as no effect. (For LTO this is structural: the generated
  program is a *single* translation unit, so there is no cross-TU
  inlining for LTO to add; the same single-TU property is why a
  Vanta-level escape analysis would duplicate clang's — see below.)
- **fib**: ±10–20% swings between variants and runs; only `combo`
  was fastest in both runs (−13%, −9% vs base), which is suggestive,
  not conclusive, at this noise level.
- **numeric**: `--vec` was fastest in both runs (−22%, −22% vs
  base) — the one runtime win that replicated. PGO was *slower*
  here in both runs (+20%, +7%): profile-guided layout does not
  help this loop pair.
- **json** (200k parse/stringify rounds): `--lto`, `--pgo` and
  `combo` were 12–37% faster than base in both runs (branch-heavy
  parser code benefits from layout/inlining). `--vec` on json
  **flipped sign** between runs (−27%, then +48%) — do not use
  `--vec` for json-heavy programs on this host without measuring
  your own workload; treat the vec/json cell as unstable
  (alignment-sensitive vectorization on a shared host).
- Absolute times vary run-to-run with host load (cold base was
  155–420 ms across the day's runs); the interleaved design keeps
  *within-run* comparisons meaningful, which is how the bullets
  above are phrased.

## Escape analysis: investigated, no safe win (no code change)

A Vanta-level "escape-analysis-lite" (stack-allocate values that
provably do not escape) was considered and rejected on evidence:

- The generated C is **one translation unit** containing both the
  runtime and the program, all `static`/`static inline`. Clang `-O3`
  already runs SROA/mem2reg and escape analysis over the whole
  program and inlines the runtime helpers; a Vanta-level pass would
  duplicate analysis clang performs with strictly more information
  (exact C-level pointer flow).
- Auditing the generated C's allocation sites: SIMD/list/map/json
  buffers are *returned* or stored (they escape by design — Vanta
  values are shared until modified, per VANTA_SPEC §2); string
  formatting/interpolation already uses a bump arena (a pointer
  increment, cheaper than either malloc or stack probing); the
  remaining non-escaping temporaries are cold or syscall-dominated:
  the 80-byte index-error message (error path only), `io` path
  NUL-termination copies (one `open` syscall dwarfs the malloc),
  and `defer` bookkeeping nodes (allocated across `setjmp`/`longjmp`
  unwind paths, where stack allocation would be unsafe without a
  much deeper redesign). Small-buffer stack cases that are safe
  (e.g. `< 63` byte conversions) are already stack buffers in the
  runtime.
- Measured consequence: `--lto` on this single-TU backend is
  runtime-neutral (above), which is the empirical signature that
  clang's existing whole-program analyses have already taken the
  available wins.

If a future multi-TU or lazy-runtime backend appears, revisit.

## Limitations

- `--vec`/`--pgo-*` need clang; a gcc-only host gets a clear
  toolchain error on those flags (LTO still works via `-flto`).
- `--pgo-use` from a stale/different source yields clang profile
  mismatch warnings and partial benefit, never wrong results.
- Measurements are one host (Apple silicon, above); x86-64 numbers
  will differ, in particular `--vec` takes the prefer-width path at
  width 256 there when the LLVM build offers it.
- Absolute build times include this host's clang exec overhead;
  relative within-run comparisons are the publishable signal.
