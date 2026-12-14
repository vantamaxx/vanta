# CI correctness checks: fuzzing, differential tests, sanitizers

Roadmap P0 ("Fuzzing, differential tests and sanitizer checks in CI").
Two entry points run the same seeded, count-bounded steps:

- **GitHub Actions**: the `correctness` job in
  [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) — Ubuntu-only,
  independent of the `test` matrix job (it runs in parallel; the matrix
  job does not wait on it), `timeout-minutes: 20`.
- **Locally**: `src/bootstrap/ci-checks.sh` — same steps, same env
  knobs, `PASS`/`FAIL`/`SKIP` per step, non-zero exit on any failure.
  It runs all steps even after a failure (CI stops at the first failing
  step), so one local run reports everything at once.

The main `test` job (`go test -race -timeout 300s ./...` on Ubuntu and
macOS) is unchanged; the correctness job adds the heavier seeded
campaigns that do not belong in every 5-minute suite run.

## What runs where

| Step | Test(s) | CI bound |
|---|---|---|
| Fuzz smoke (invalid) | `TestFuzzInvalidPrograms` | `VANTA_FUZZ_INVALID_N=150` mutations |
| Fuzz smoke (regression) | `TestFuzzRegressionCorpus` | fixed regression seeds + minimized corpus |
| Differential backends | `TestFuzzDiffBackends` | seeds 1..60 (`VANTA_FUZZ_N=60`); `--opt` every 8th seed, native every 16th |
| ASan smoke | `TestOptSanitizerASan` (`VANTA_OPT_ASAN=1`) | 5-program corpus in `opt_sanitizer_test.go` |
| UBSan smoke | `TestOptSanitizerUBSan` (`VANTA_OPT_UBSAN=1`) | same corpus |
| TSan smoke | `TestOptSanitizerTSan` (`VANTA_OPT_TSAN=1`) | same corpus |
| TSan fiber corpus | `TestFiberOptTSan` (`VANTA_OPT_TSAN=1`) | fiber/concurrency corpus in `opt_fiber_test.go` |
| Race detector | `TestConcurrencyStress`, `TestFiberPrograms`, `TestFiberConcurrentPrints` | `-race -short` (3 stress seeds) |

Notes on the wiring:

- The differential seeds are fixed (1..N, or the single seed in
  `VANTA_FUZZ_SEED`), so a failure reproduces byte-for-byte anywhere:
  `VANTA_FUZZ_SEED=<seed> go test -run TestFuzzDiffBackends -count=1 -v .`
- ASan already implies UBSan (`-fsanitize=address,undefined`,
  `optASanArgs` in `opt_fiber.go`); the separate UBSan step isolates
  UBSan-only findings. TSan takes priority over ASan/UBSan in
  `optSanitizerArgs`, so each sanitizer gets its own `go test`
  invocation — the local script also clears the other two knobs
  (`env -u …`) in case one is exported in your shell.
- Sanitizer suites are env-gated in the tests and self-skip when the
  platform compiler cannot build that sanitizer. The CI job installs
  clang on the runner first, so they really run there; locally the
  script reports such steps as `SKIP` (counted separately, never as
  passes), and skips them outright when no `clang`/`cc` is in `PATH`.
- `--opt`/`native` sampling inside the differential and stress suites
  likewise self-skips per seed when the toolchain is missing.

## Reproduce locally

```sh
src/bootstrap/ci-checks.sh            # full set, CI-identical bounds
VANTA_FUZZ_N=300 src/bootstrap/ci-checks.sh   # widen the differential campaign
VANTA_FUZZ_SEED=42 src/bootstrap/ci-checks.sh # replay one failing seed
VANTA_CI_TSAN_FIBER=0 src/bootstrap/ci-checks.sh        # skip the slowest step
VANTA_CI_SKIP_SANITIZERS=1 src/bootstrap/ci-checks.sh   # no-clang fast path
```

Other knobs honored (see the header of `ci-checks.sh`):
`VANTA_FUZZ_OPT_EVERY`, `VANTA_FUZZ_NAT_EVERY`, `VANTA_FUZZ_INVALID_N`,
`VANTA_STRESS_N` (passed through to the race step), and
`VANTA_CI_TIMEOUT` (per-step `go test -timeout`, default `10m`).

## Budgets

- CI: job ceiling 20 minutes; per-step `go test -timeout 10m`. Added
  wall time over the existing `test` job is a few minutes on the
  hosted Ubuntu runner (the TSan fiber corpus and the sampled native
  builds dominate).
- Local reference run (Apple-silicon Mac, warm caches, 2026-12-13):
  all 8 steps passed in ~57 s. Cold-cache first runs are slower
  (every `--opt` sample compiles C); budget a few minutes.
- Widening `VANTA_FUZZ_N` costs roughly
  0.1–0.3 s/seed plus one `--opt` compile per `VANTA_FUZZ_OPT_EVERY`
  seeds and one Go build per `VANTA_FUZZ_NAT_EVERY` seeds — raise the
  sampling periods together with N to keep a campaign interactive.

## Failure triage

- Differential mismatch: the test prints the seed and a minimized
  program; replay with `VANTA_FUZZ_SEED=<seed> … -v` (above), then add
  the seed to `fuzzRegressionSeeds` in `fuzz_diff_test.go` once fixed.
- Sanitizer report: the test names the corpus case and prints the
  sanitizer output; reproduce with the single env-gated suite, e.g.
  `VANTA_OPT_ASAN=1 go test -run TestOptSanitizerASan -count=1 -v .`
- Race report: `go test -race -run TestConcurrencyStress -count=1 -v .`
  with `VANTA_STRESS_SEED=<seed>` to pin one generated program.
