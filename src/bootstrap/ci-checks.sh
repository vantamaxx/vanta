#!/bin/bash
# ci-checks.sh — local mirror of the CI `correctness` job
# (.github/workflows/ci.yml, docs/ci.md): seeded fuzz smoke, differential
# backends, --opt ASan/UBSan/TSan sanitizer corpus, and a scoped
# -race concurrency run. Prints PASS/FAIL/SKIP per step and exits
# non-zero if any step failed. Unlike the CI job (which stops at the
# first failing step) this script runs every step so one local run
# reports all failures at once.
#
# Usage:
#   src/bootstrap/ci-checks.sh
#
# Environment knobs (same names/meanings as the suites themselves;
# defaults below mirror the CI job):
#   VANTA_FUZZ_N             differential seeds (default 60; CI: 60)
#   VANTA_FUZZ_SEED          single seed to replay (passed through)
#   VANTA_FUZZ_OPT_EVERY     --opt sampling period (default 8)
#   VANTA_FUZZ_NAT_EVERY     native sampling period (default 16)
#   VANTA_FUZZ_INVALID_N     invalid-program mutations (default 150)
#   VANTA_STRESS_N           concurrency-stress seeds (passed through;
#                            -short default is 3)
#   VANTA_CI_TSAN_FIBER=0    skip the TestFiberOptTSan corpus step
#   VANTA_CI_SKIP_SANITIZERS=1  skip steps 4-6 (fast, no clang needed)
#   VANTA_CI_TIMEOUT         per-step `go test -timeout` (default 10m)
#
# Needs: go; clang or cc for the --opt-backed steps (sanitizer steps
# SKIP — counted separately, not as passes — when no C compiler is in
# PATH or when a suite self-skips because the platform cannot build
# that sanitizer). Typical runtime: a few minutes (dominated by the
# TSan fiber corpus and the differential native builds); the CI job
# budgets 20 minutes for the same steps.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$ROOT"

if ! command -v go >/dev/null 2>&1; then
  echo "ci-checks.sh: go toolchain not found in PATH" >&2
  exit 2
fi

FUZZ_N="${VANTA_FUZZ_N:-60}"
FUZZ_INVALID_N="${VANTA_FUZZ_INVALID_N:-150}"
FUZZ_OPT_EVERY="${VANTA_FUZZ_OPT_EVERY:-8}"
FUZZ_NAT_EVERY="${VANTA_FUZZ_NAT_EVERY:-16}"
TIMEOUT="${VANTA_CI_TIMEOUT:-10m}"
TSAN_FIBER="${VANTA_CI_TSAN_FIBER:-1}"
SKIP_SAN="${VANTA_CI_SKIP_SANITIZERS:-0}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0
SKIPPED=0

# run_step NAME CMD... — runs CMD, prints PASS/FAIL (plus the command's
# tail, or its full output on failure). Sanitizer steps whose suites
# self-skip (platform cannot build that sanitizer) report SKIP.
run_step() {
  local name="$1"
  shift
  echo "==> [$name] $*"
  local log="$WORK/$name.log"
  if "$@" >"$log" 2>&1; then
    tail -n 3 "$log" || true
    case "$name" in
      *asan* | *ubsan* | *tsan*)
        if grep -q -- "--- SKIP" "$log"; then
          echo "SKIP: $name"
          SKIPPED=$((SKIPPED + 1))
          return 0
        fi
        ;;
    esac
    echo "PASS: $name"
    PASSED=$((PASSED + 1))
  else
    echo "FAIL: $name"
    cat "$log"
    FAILED=$((FAILED + 1))
  fi
}

skip_step() {
  echo "SKIP: $1 ($2)"
  SKIPPED=$((SKIPPED + 1))
}

HAVE_CC=1
if ! command -v clang >/dev/null 2>&1 && ! command -v cc >/dev/null 2>&1; then
  HAVE_CC=0
fi

# 1-2. Seeded fuzz smoke: invalid-program mutations + the regression
# corpus (fixed seeds of previously found divergences).
run_step fuzz-invalid env "VANTA_FUZZ_INVALID_N=$FUZZ_INVALID_N" \
  go test -run '^TestFuzzInvalidPrograms$' -count=1 -timeout "$TIMEOUT" -v .

run_step fuzz-regression \
  go test -run '^TestFuzzRegressionCorpus$' -count=1 -timeout "$TIMEOUT" -v .

# 3. Differential fuzz: interpreter vs VM on every seed, sampled
# --opt/native. Seeds are 1..VANTA_FUZZ_N (or VANTA_FUZZ_SEED if set
# in the caller's environment, which `env` passes through).
run_step fuzz-differential env \
  "VANTA_FUZZ_N=$FUZZ_N" \
  "VANTA_FUZZ_OPT_EVERY=$FUZZ_OPT_EVERY" \
  "VANTA_FUZZ_NAT_EVERY=$FUZZ_NAT_EVERY" \
  go test -run '^TestFuzzDiffBackends$' -count=1 -timeout "$TIMEOUT" -v .

# 4-6. --opt sanitizer corpus (opt_sanitizer_test.go). ASan implies
# UBSan (-fsanitize=address,undefined); TSan takes priority over both
# in optSanitizerArgs, so each step clears the other knobs explicitly
# (matters when the caller has one exported globally).
if [ "$SKIP_SAN" = "1" ]; then
  skip_step opt-asan "VANTA_CI_SKIP_SANITIZERS=1"
  skip_step opt-ubsan "VANTA_CI_SKIP_SANITIZERS=1"
  skip_step opt-tsan "VANTA_CI_SKIP_SANITIZERS=1"
  [ "$TSAN_FIBER" = "1" ] && skip_step opt-tsan-fiber "VANTA_CI_SKIP_SANITIZERS=1"
elif [ "$HAVE_CC" = "0" ]; then
  skip_step opt-asan "no clang/cc in PATH"
  skip_step opt-ubsan "no clang/cc in PATH"
  skip_step opt-tsan "no clang/cc in PATH"
  [ "$TSAN_FIBER" = "1" ] && skip_step opt-tsan-fiber "no clang/cc in PATH"
else
  run_step opt-asan env -u VANTA_OPT_TSAN -u VANTA_OPT_UBSAN VANTA_OPT_ASAN=1 \
    go test -run '^TestOptSanitizerASan$' -count=1 -timeout "$TIMEOUT" -v .

  run_step opt-ubsan env -u VANTA_OPT_TSAN -u VANTA_OPT_ASAN VANTA_OPT_UBSAN=1 \
    go test -run '^TestOptSanitizerUBSan$' -count=1 -timeout "$TIMEOUT" -v .

  run_step opt-tsan env -u VANTA_OPT_ASAN -u VANTA_OPT_UBSAN VANTA_OPT_TSAN=1 \
    go test -run '^TestOptSanitizerTSan$' -count=1 -timeout "$TIMEOUT" -v .

  if [ "$TSAN_FIBER" = "1" ]; then
    run_step opt-tsan-fiber env -u VANTA_OPT_ASAN -u VANTA_OPT_UBSAN VANTA_OPT_TSAN=1 \
      go test -run '^TestFiberOptTSan$' -count=1 -timeout "$TIMEOUT" -v .
  else
    skip_step opt-tsan-fiber "VANTA_CI_TSAN_FIBER=0"
  fi
fi

# 7. Race detector over the interpreter/VM concurrency tests, scoped
# with -short; VANTA_STRESS_N (if exported) overrides the seed count.
run_step race-concurrency \
  go test -race -short -run '^(TestConcurrencyStress|TestFiberPrograms|TestFiberConcurrentPrints)$' -count=1 -timeout "$TIMEOUT" -v .

# 8. WASM deployment smoke: build the hello example and verify the
# artifacts (magic bytes + host page). Execution under node is
# covered by TestBuildWasm when node is present.
run_step wasm-deploy bash -c '
  set -eu
  WORK=$(mktemp -d)
  go build -o "$WORK/vanta" .
  "$WORK/vanta" build --wasm examples/wasm/hello.vt -o "$WORK/hello.wasm"
  test -s "$WORK/hello.wasm"
  test -s "$WORK/hello.html"
  head -c 4 "$WORK/hello.wasm" | od -An -tx1 | tr -s " " | grep -q " 00 61 73 6d"
'

echo "ci-checks: $PASSED passed, $FAILED failed, $SKIPPED skipped"
if [ "$FAILED" -ne 0 ]; then
  exit 1
fi
