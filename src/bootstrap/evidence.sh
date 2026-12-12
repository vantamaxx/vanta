#!/bin/bash
# evidence.sh — canonical entry point for the Roadmap §10 evidence runs
# and the §02 GPU evaluation (docs/evidence.md, docs/gpu.md).
#
# Builds vanta (unless VANTA_BIN is set), the evidence harness and
# gpbench, then writes timestamped JSON reports with pinned toolchain
# versions and hardware into docs/evidence-data/.
#
# Usage:
#   src/bootstrap/evidence.sh                 # full suites, reps=5
#   REDUCED=1 src/bootstrap/evidence.sh       # reduced workloads, reps=3 (labelled mode=reduced)
#   SUITES=compute,science src/bootstrap/evidence.sh
#   REPS=3 src/bootstrap/evidence.sh
#   VANTA_BIN=/path/to/vanta src/bootstrap/evidence.sh
#
# Needs: go, python3 (+numpy for ScienceBench; absent numpy is reported
# as skipped, not faked), rustc for the Rust comparison cells (absent
# rustc is reported as skipped), and clang/cc for the --opt cells.
# Runtime: reduced ≈ 4–8 min (dominated by the SafetyBench fuzz
# regression corpus); full is longer (larger workloads + the native
# backend cells + more safety checks). Loopback HTTP only — no
# external network is touched.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$ROOT"

MODE="full"
REDUCED_FLAG=""
if [ "${REDUCED:-0}" = "1" ]; then
  MODE="reduced"
  REDUCED_FLAG="-reduced"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [ -n "${VANTA_BIN:-}" ]; then
  BIN="$VANTA_BIN"
else
  BIN="$WORK/vanta"
  echo "evidence.sh: building vanta -> $BIN"
  go build -o "$BIN" .
fi

echo "evidence.sh: building harnesses"
go build -o "$WORK/evidence" ./src/tools/evidence
go build -o "$WORK/gpbench" ./src/tools/gpbench

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT_DIR="$ROOT/docs/evidence-data"
mkdir -p "$OUT_DIR"
EV_JSON="$OUT_DIR/evidence-$STAMP-$MODE.json"
GP_JSON="$OUT_DIR/gpbench-$STAMP-$MODE.json"

ARGS=(-root "$ROOT" -vanta "$BIN" -out "$EV_JSON")
[ -n "$REDUCED_FLAG" ] && ARGS+=("$REDUCED_FLAG")
[ -n "${REPS:-}" ] && ARGS+=(-reps "$REPS")
[ -n "${SUITES:-}" ] && ARGS+=(-suites "$SUITES")

echo "evidence.sh: running evidence harness (mode=$MODE) -> $EV_JSON"
"$WORK/evidence" "${ARGS[@]}"

echo "evidence.sh: running gpbench (mode=$MODE) -> $GP_JSON"
"$WORK/gpbench" -vanta "$BIN" $REDUCED_FLAG -out "$GP_JSON"

echo "evidence.sh: done. Reports:"
echo "  $EV_JSON"
echo "  $GP_JSON"
echo "Summarise a run into docs/evidence.md by hand from the JSON (the harness prints a human summary on stderr during the run)."
