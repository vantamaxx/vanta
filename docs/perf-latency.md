# Latency profile & the `--opt` artifact cache

How long the everyday commands take, and how `vanta build --opt` avoids
re-invoking clang when nothing changed. Re-measure any time with:

```
src/bootstrap/bench-latency.sh        # VANTA_BIN=... REPS=7 to vary
```

## The `--opt` cache (Milestone C prep)

Every `--opt` compile — `vanta build --opt`, `vanta run --opt`, and
`vanta test --opt` (all funnel through `compileOptArtifact`) — is cached
content-addressed on disk. A hit skips the clang invocation entirely
(parse + check + C codegen still run; they are what produce the key).

- **Location:** `$VANTA_CACHE_DIR`, else `os.UserCacheDir()/vanta/optcache`
  (macOS: `~/Library/Caches/vanta/optcache`).
- **Disable:** `VANTA_NO_CACHE=1`.
- **Key:** SHA-256 over length-prefixed fields: the generated C source and
  header, compiler basename + first line of `cc --version`, vanta
  version+commit, GOOS/GOARCH, artifact kind (exe / lib-static / lib-shared
  / freestanding-obj), debug/lib/freestanding/TSan flags, effective
  FFI/OpenSSL flags, contents of local files those flags reference
  (linked `.a`/`.o`, headers under non-system `-I` dirs) — and, for
  `--debug` builds, the working directory (DWARF `comp_dir`). A toolchain
  or Vanta upgrade therefore can't be served a stale binary.
- **Entry:** artifact bytes in a file named by the key hex, plus a
  `<key>.sha256` sidecar. Both are installed via temp-file + rename;
  lookups verify the artifact hash against the sidecar, and any
  mismatch/absence falls back to compiling (then overwrites the entry).
  Installs to the output path use the same temp-beside-output + rename
  pattern as bytecode builds, so a failed build never truncates a good
  output. Concurrent builders race safely (unique temps, atomic renames).
- **Growth cap:** after each store, if the cache exceeds 2 GiB the oldest
  entries (by mtime, artifact + sidecar together) are evicted until it
  fits. Eviction is best-effort and never fails a build.
- **Failure posture:** any cache problem (unwritable dir, failed
  `cc --version` probe, corrupt entry) silently degrades to a normal
  compile. The cache can only make builds faster or identical, never
  wrong-or-failing where a plain build would succeed.
- **Limits:** system libs/headers reached via `-l`/`-L`/system `-I`
  prefixes are covered by the compiler-version key component, not by
  content hashing. And because executable builds use `-mcpu=native` /
  `-march=native`, cached executables are machine-specific — don't share
  one `VANTA_CACHE_DIR` across machines with different CPUs.

## Methodology

`src/bootstrap/bench-latency.sh` builds vanta once, then times each command
with a Python `perf_counter` harness: 1 warm-up + `REPS` (default 5)
timed runs, reporting median/min. "Cold" `--opt` builds use a fresh
`VANTA_CACHE_DIR` per repetition (full clang run); "warm" builds share
one seeded cache; the OS/clang page caches are already warm, so cold
numbers isolate vanta+clang work rather than first-ever machine state
(first-ever cold hello build on a fresh machine measured ~370 ms vs
~92 ms here). Programs: `examples/hello.vt` (general), `examples/numeric.vt`
(bigint/decimal/typed arrays, heavier codegen), and
`packages/log/log_test.vt` as the package-test cell. Total runtime ≈ 9 s.

## Results (2026-12-10, MacBook Air, arm64, Apple clang 21.0.0, Go 1.27.4)

```
date: 2026-12-10 20:00 PST
machine: Darwin MacBook-Air-2.local 27.2.0 ... arm64
vanta: vanta 1.1.0
clang/cc: Apple clang version 21.0.0 (clang-2100.4.1.1)
go: go version go1.27.4 darwin/arm64
reps: 5 (+1 warm-up per warm cell), median reported
```

| command | median ms | min ms |
|---|---:|---:|
| check examples/hello.vt | 5.0 | 4.8 |
| check examples/numeric.vt | 4.6 | 4.5 |
| run --interp examples/hello.vt | 18.8 | 18.7 |
| run --fast examples/hello.vt | 5.6 | 5.3 |
| run --interp examples/numeric.vt | 4.6 | 4.4 |
| run --fast examples/numeric.vt | 4.6 | 4.5 |
| test packages/log/log_test.vt (VM) | 7.7 | 7.6 |
| build --opt examples/hello.vt (cold) | 92.1 | 90.5 |
| build --opt examples/hello.vt (warm cache) | 15.1 | 14.5 |
| run --opt examples/hello.vt (warm cache) | 46.6 | 45.9 |
| build --opt examples/numeric.vt (cold) | 200.0 | 189.6 |
| build --opt examples/numeric.vt (warm cache) | 15.0 | 14.2 |
| test --opt packages/log/log_test.vt (cold) | 709.2 | 670.5 |
| test --opt packages/log/log_test.vt (warm cache) | 73.0 | 68.0 |

## Reading the numbers

- **`check` is at the floor.** ~5 ms is process startup (a bare
  `vanta version` measures the same); parse+check of these programs is
  sub-millisecond. No fix warranted.
- **`run --interp` hello (18.8 ms)** vs `--fast` (5.6 ms): the gap is the
  interpreted `fib(20)` workload, not startup. numeric.vt shows no gap —
  its work is mostly bigint/decimal builtins.
- **Warm `--opt` builds cost ~15 ms regardless of program.** The cache
  removes clang (92 ms hello / 200 ms numeric cold) but not the Go-side
  work: startup (~5 ms) + parse + check + C codegen to derive the key.
  Second identical builds are byte-identical (verified by test).
- **`run --opt` / `test --opt` warm numbers include ~30–45 ms of macOS
  first-exec assessment.** Both exec a freshly-written unsigned binary
  from a temp dir; measured separately, exec'ing a fresh copy costs
  ~32 ms vs ~2 ms for an already-assessed file, while `build --opt`
  never execs its product. On Linux this term should essentially
  vanish. (Fixed-size follow-up if it ever matters: exec the cached
  artifact directly instead of a fresh temp copy — deliberately not
  done here, it changes caller semantics for an environment quirk.)
- **Cold `test --opt` (709 ms)** is dominated by clang `-O3` over the
  whole test-file harness; warm it drops to the ~73 ms above.

## Bottleneck found and fixed

The VM test runner recompiled the entire test file **per test function**
(the code even apologized for it). Fixed trivially in `test_runner.go`:
compile once per file and reuse the immutable `Program`; each test still
gets a fresh VM that re-runs the top-level script, so isolation semantics
are unchanged (verified by a leaked-global regression probe across
VM/interp modes). Controlled synthetic (60-test file): 11.0 ms → 6.7 ms
per invocation, i.e. VM mode now beats `--interp` (7.3 ms).

## Known remaining costs (reported, not fixed)

- **Warm `--opt` still pays full C codegen.** The key is defined over the
  generated C, so parse/check/codegen (~10 ms of the 15 ms warm build)
  always run. A source-hash pre-key could skip codegen on hits, at the
  risk of key/codegen divergence — worth doing only with care.
- **`compileOptArtifact` flattens imports, then `TranspileOptCEx`
  flattens and checks again.** Real but small at these program sizes;
  restructuring is not a trivial win.
- **macOS first-exec assessment** on fresh temp binaries (above).

## Incremental (dependency-aware) builds

The `--opt` cache key includes a transitive import-graph hash
(`optDepHash` in `opt_cache.go`): every non-stdlib file reachable from
the main source contributes its path + content hash, so touching an
imported file invalidates dependents while unrelated files still hit.
Hit/miss/store counters are process-lifetime (`optCacheStats`); set
`VANTA_CACHE_DEBUG=1` to log each event (`vanta cache: hit key=...`) on
stderr. Incremental and clean builds are equivalence-tested in
`opt_cache_dep_test.go` (dep change -> miss + new output; clean build
agrees byte-for-byte on stdout).
