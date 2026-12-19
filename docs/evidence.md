# Evidence: measured behaviour of the Vanta toolchain

Roadmap §10. This page summarises one dated run of the evidence
harness (`src/tools/evidence`, driven by `src/bootstrap/evidence.sh`)
and its companion GPU probe (`src/tools/gpbench`, evaluated in
[docs/gpu.md](gpu.md)). It **measures; it does not assert** — there is
no pass bar, and the trade-offs section at the end is part of the
evidence, not an apology appended to it.

For the cross-language comparison at realistic sizes (C, C++, Rust,
Python, Ruby, R), see [scorecard.md](scorecard.md). The ComputeBench
cells below are reduced-size and were run on a loaded host; for instance,
at full size `--opt` ties Rust on Mandelbrot.

Re-run any time:

```
REDUCED=1 src/bootstrap/evidence.sh    # reduced workloads, ~4–8 min
src/bootstrap/evidence.sh              # full workloads + native cells
SUITES=compute,science src/bootstrap/evidence.sh   # subset
```

Each run writes timestamped JSON with pinned versions and hardware to
`docs/evidence-data/`; the table below traces to the run named there.
Numbers from different runs are **not** comparable cell-by-cell (see
Methodology caveats) — always re-run rather than quoting stale cells.

## This run (REDUCED — labelled, not full)

- Report: `docs/evidence-data/evidence-20261212T005700Z-reduced.json`
  (+ `gpbench-20261212T005700Z-reduced.json`), generated
  2026-12-12T00:57:02Z, **mode=reduced, reps=3** (median of 3 + 1
  warm-up per cell).
- Reduced sizes: sieve N=200000, fib(21) naive, Mandelbrot 256×160
  single-threaded, numeric loop 2,000,000 iters, matmul 48×48,
  20 loopback requests, CSV 500 rows, log 2000 lines. The
  `--native` backend cells are skipped in reduced mode (recorded as
  `skipped`, not omitted silently).
- Versions pinned in the JSON: `vanta 1.1.0` (full
  `version --verbose` text included), `go1.27.4`, `rustc 1.100.0`,
  `Python 3.13.13`, `numpy 2.5.2`, `Apple clang 21.0.0`.
- Hardware: MacBook Air, Apple M5 (darwin/arm64), 16 GiB RAM,
  10 logical CPUs. The host was **shared with other work** during
  the run; several cells show it (see caveats).

## ComputeBench (median ms, reduced; all outputs agreed)

| case | vanta-vm | vanta-opt | go | rust | python3 |
|---|---:|---:|---:|---:|---:|
| sieve 200k → 17984 | 339.7 | 19.3 | 9.8 | 12.5 | 35.0 |
| fib(21) naive → 10946 | 17.7 | 54.1¹ | 18.3 | 67.2¹ | 183.7 |
| mandelbrot 256×160 seq → 2163094 | 1345.7 | 102.3 | 54.5 | 20.3 | 1339.4 |
| numeric loop 2M → 95998839 | 512.8 | 193.5 | 251.6 | 46.0 | 1408.7 |

¹ Small-workload cells on this loaded host are noise-dominated (the
fib cell is ~10–60 ms of mostly process startup; the same cell
measured 8.5 ms for vanta-opt in an earlier same-day smoke run).
Treat sub-100 ms rankings as indicative only. The large gaps
(sieve/mandelbrot VM vs `--opt`) are 10–20× and stable across runs.

Methodology notes: Vanta VM = `vanta run` (default `--fast`);
Vanta opt = `vanta build --opt` binary; Go/Rust built once (`go
build`, `rustc -O`), execution timed. Mandelbrot is a sequential
loop in **every** language here — Vanta's `par for` parallel variant
is a different workload and is not claimed by this table (see
`examples/showcase_mandelbrot.vt` and `docs/perf-latency.md`). Every
implementation printed the identical checksum per case; the harness
records disagreements in the case note rather than passing silently
(none occurred in this run).

## MemoryBench (peak RSS, ru_maxrss; single run per impl)

| case | vanta-vm | vanta-opt | go | rust | python3 |
|---|---:|---:|---:|---:|---:|
| sieve | 28.7 MB | 2.1 MB | 4.7 MB | 2.1 MB | 11.0 MB |
| mandelbrot seq | 16.2 MB | 2.2 MB | 4.7 MB | 2.2 MB | 9.7 MB |

Best-effort: RSS comes from wait4 `ru_maxrss` (bytes on darwin;
converted from KiB on Linux). The VM/interpreter carries the Go
runtime (~14–32 MB before the program's own allocations); `--opt`
binaries are static C at ~2 MB. That is the honest price of the
default dev-loop backend versus the production backend.

## CompileBench (`vanta build --opt`, median ms)

| cell | median | min |
|---|---:|---:|
| hello, cold (fresh cache/rep) | 836.1 | 483.2 |
| hello, warm cache | 106.3 | 63.1 |
| hello, cache off (`VANTA_NO_CACHE=1`) | 461.4 | 434.0 |
| numeric, cold | 1234.8 | 1101.1 |
| numeric, warm cache | 181.0 | 66.9 |

Cold cells include full clang `-O3` runs and show the widest spread
(load + disk state); warm cells confirm the content-addressed cache
(`docs/perf-latency.md`) removes most of it. Cache-off ≈ cold, as
expected — the cache is pure win when present. The `--native` cell
runs only in full mode.

## ScienceBench (matmul 48×48 vs numpy)

| impl | median ms | checksum `int(sum*1e6)` |
|---|---:|---:|
| vanta-opt (`simd.matmul`) | 5.3 | 546875 |
| vanta-vm | 17.3 | 546875 |
| numpy (`@`, BLAS) | 187.6 | 546875 |

Identical deterministic inputs and identical printed checksums
(first element also compared: `-875000` everywhere; recorded
relative error vs numpy = 0 for both Vanta backends at this size).
Caveat, honestly: at 48×48 the numpy wall time is import + startup
dominated, so this table proves **correctness agreement**, not a
speed claim at scale. Full mode runs 128×128; a serious scaling
comparison would need larger matrices and a BLAS thread count pin,
which the harness does not currently do.

## PlotBench

**Skipped, with note (this is a finding, not a failure):**
`packages/plot` does not exist in this tree, so there is no plot
package to benchmark. The suite checks for the directory and records
`skipped: packages/plot absent`. Re-run after a plot package lands;
the suite currently also reports `skipped` (workload not
implemented) if the directory appears, rather than inventing one.

## WebBench (loopback only, bounded)

| case | result |
|---|---|
| Vanta server + Go client, 20 GETs | median 0.25 ms/req, 1429.6 req/s, 20/20 responses verified (`200`, body `hello from vanta`) |
| `examples/http_server.vt` self-test (median of 3 runs) | 35.1 ms end-to-end: 4 in-program round trips, outputs as shipped |

The server is a Vanta program (`http.listen` on `127.0.0.1:0`,
address read from its stdout line); the client is Go `net/http` in
the harness. No external network is touched at any size. These are
loopback numbers — they say nothing about Internet-facing
throughput, TLS, or concurrent-connection behaviour, and the
per-request median includes connection setup under the client's
default keep-alive policy.

## DailyBench (everyday tasks, outputs agreed)

| task | vanta (median) | python3 (median) | output |
|---|---:|---:|---|
| csv_sum (500 rows, shipped `packages/csv`) | 42.3 ms | 77.5 ms | 250750 |
| grep_error_count (2000 lines, `ERROR` count) | 64.7 ms | 30.3 ms | 118 |

Both include process startup on both sides. The CSV task uses the
real `packages/csv` package placed beside the program (the same
relative-import resolution `vanta get` produces); the grep task is a
self-contained program. Vanta is faster on the CSV cell and slower
on the grep cell in this run — both are within startup-noise range
at these sizes, and both outputs matched python3 exactly.

## SafetyBench (existing entry points, reported as-is)

| check | result |
|---|---|
| `go test -run TestFuzzRegressionCorpus .` | **ok** — `ok vanta 2.237s` (test time; 6.6 s wall incl. build/cache) |
| `vanta test packages/csv/csv_test.vt` | **ok** — 15 passed, 0 failed |

Full mode adds `TestFuzzDiffBackends`, `TestFuzzInvalidPrograms`,
and the `log` package tests. A pass here means the regression
corpus and package tests passed on this machine at this commit; it
is not a proof of soundness, and the harness labels it exactly so.

## AgentBench (existing harness, one task)

Ran `src/tools/agentbench` Track A, `--langs vanta --agent scripted
--task num-01-fib`: exit clean, 672 ms wall, 5 output files
(`results.jsonl`, `summary.md`, `DOCS.md`, `prompt.md`,
`solution.vt`). The scripted agent copies reference solutions — this
validates the harness plumbing end-to-end and is **not** an
agent-capability result. Real-agent runs are recorded by running
AgentBench directly (see its README); the evidence harness
intentionally does not fake one.

## GPU (gpbench summary; full evaluation in docs/gpu.md)

CPU baselines (median ms, reduced): `simd.matmul` 96³ — VM 35.7,
`--opt` 7.0; `simd.dot` 100k×3 — VM 54.1, `--opt` 12.8; outputs
identical across backends. Toolchain probes: clang present; Metal
SDK headers present but the Metal **compiler component is missing**
(exact error recorded in the JSON); nvcc, CUDA headers, Vulkan
tooling and MoltenVK all absent; host display GPU = Apple M5.
`gpu_compute_benchmarked: false` — no GPU kernels were run and no
GPU timings exist anywhere in this report.

## Honest failures and trade-offs

- **VM is slow where it matters most.** Sieve (VM 339.7 ms vs opt
  19.3 ms) and sequential Mandelbrot (1345.7 vs 102.3 ms) show the
  bytecode VM paying 13–18× over `--opt` on list-heavy loops. The VM
  is the dev-loop default for startup latency, not throughput;
  production paths should use `--opt`. (The shipped `vanta bench`
  and `examples/showcase_mandelbrot.vt` show the same shape.)
- **Small cells are noise.** Sub-100 ms medians moved by 3–6×
  between same-day runs on this shared host (e.g. fib vanta-opt
  8.5 ms smoke vs 54.1 ms canonical; science vanta-vm 742→17 ms
  across runs as load changed). Only order-of-magnitude gaps in
  this report should be quoted without a re-run.
- **Cold `--opt` builds are expensive and variable** (hello cold
  median 836 ms, min 483 ms). The warm cache (106 ms) is the
  mitigation; first-ever cold builds on a fresh machine are worse.
  See `docs/perf-latency.md` for the cache design and its known
  remaining costs.
- **Memory:** VM/interpreter processes carry ~14–32 MB RSS minimum
  (Go runtime) vs ~2 MB for `--opt` binaries. Fine for a dev loop;
  relevant if embedding the VM in a constrained process.
- **PlotBench is skipped** — no `packages/plot` exists to measure.
- **`--native` cells are absent in reduced mode** (explicit
  `skipped` records). Full mode builds them; reduced numbers must
  not be quoted as native-backend numbers.
- **ScienceBench proves agreement, not speed**, at 48×48 (numpy
  dominated by import/startup). No BLAS-vs-Vanta scaling claim is
  made.
- **WebBench is loopback-only** by design; no WAN/TLS/concurrency
  claims.
- **SafetyBench passes are regression results**, not proofs;
  AgentBench here is harness plumbing (scripted agent), not agent
  capability.
- **No GPU numbers exist.** `simd.gpu_available()` is `false` by
  design; see [docs/gpu.md](gpu.md) for why, and for the probe
  evidence (missing Metal Toolchain, no nvcc/Vulkan on this host)
  behind that decision.

## Methodology caveats (apply to every table above)

- Medians of 3 (+1 warm-up) in reduced mode; the shared host's load
  visibly moves small cells between runs. Prefer full mode
  (`reps=5`, larger workloads) for quoting, and always re-run.
- Outputs are compared across implementations by the harness;
  disagreements are written into the JSON case notes. Warm-up runs
  absorb macOS first-exec assessment skew (see
  `docs/perf-latency.md`), imperfectly on a loaded host.
- Timings are process wall-clock including interpreter/binary
  startup on both sides — this is end-to-end evidence for users,
  not kernel-only microbenchmarks. `vanta bench` remains the
  kernel-focused comparison; this harness adds compile, memory,
  science-agreement, web, daily, safety, and agent plumbing.
