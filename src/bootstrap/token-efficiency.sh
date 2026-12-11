#!/bin/bash
# token-efficiency.sh — build tokenbench + vanta, verify the tokeneff
# example pairs are semantically equivalent, then print the P1
# token-efficiency report (equivalent programs, documentation
# payloads, diagnostics text-vs-JSON, and the repair-turn model).
# See docs/token-efficiency.md for methodology and findings.
#
# Usage:  src/bootstrap/token-efficiency.sh
# Env:    VANTA_BIN=/path/to/vanta   reuse a binary instead of `go build`
#         SKIP_RUST=1                skip the rustc equivalence check
# Needs:  go (unless VANTA_BIN), python3 (equivalence check; skipped
#         with a note if absent), rustc (unless SKIP_RUST=1).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

echo "==> building vanta"
if [ -n "${VANTA_BIN:-}" ]; then
  BIN="$VANTA_BIN"
else
  BIN="$WORK/vanta"
  go build -o "$BIN" .
fi
"$BIN" version

echo "==> building tokenbench and running its tests"
go build -o "$WORK/tokenbench" ./src/tools/tokenbench
go test ./src/tools/tokenbench/

echo "==> verifying tokeneff pairs are semantically equivalent"
# Every .vanta must pass `vanta check`. fib/sieve/csvsum must print
# identical stdout in all three languages. httpget needs a live
# server, so it is check-only here (docs/token-efficiency.md records
# the local-server run used to verify it by hand).
for f in examples/tokeneff/*.vanta; do
  "$BIN" check "$f" >/dev/null
  echo "check ok: $f"
done
verify_pair() {
  prog="$1"
  v_out="$("$BIN" run "examples/tokeneff/$prog.vanta")"
  if command -v python3 >/dev/null 2>&1; then
    p_out="$(python3 "examples/tokeneff/$prog.py")"
    if [ "$v_out" != "$p_out" ]; then
      echo "MISMATCH $prog: vanta='$v_out' python='$p_out'" >&2
      exit 1
    fi
    echo "equivalent vanta/python: $prog -> $v_out"
  else
    echo "note: python3 absent, skipping python equivalence for $prog"
  fi
  if [ -z "${SKIP_RUST:-}" ] && command -v rustc >/dev/null 2>&1; then
    rustc -O -o "$WORK/$prog" "examples/tokeneff/$prog.rs"
    r_out="$("$WORK/$prog")"
    if [ "$v_out" != "$r_out" ]; then
      echo "MISMATCH $prog: vanta='$v_out' rust='$r_out'" >&2
      exit 1
    fi
    echo "equivalent vanta/rust: $prog"
  fi
}
verify_pair fib
verify_pair sieve
verify_pair csvsum

echo "==> token-efficiency report"
"$WORK/tokenbench" -vanta "$BIN" -root "$ROOT"

echo "==> JSON report smoke check (--json)"
"$WORK/tokenbench" -vanta "$BIN" -root "$ROOT" --json > "$WORK/report.json"
if command -v python3 >/dev/null 2>&1; then
  python3 - "$WORK/report.json" <<'PYEOF'
import json, sys
rep = json.load(open(sys.argv[1]))
assert rep["tool"] == "tokenbench/1", rep.get("tool")
assert "APPROXIMATION" in rep["estimator"], rep["estimator"]
assert len(rep["compare"]) == 4, len(rep["compare"])
assert len(rep["docs"]) == 3, len(rep["docs"])
assert len(rep["diagnostics"]) == 5, len(rep["diagnostics"])
assert len(rep["repairs"]) == 5, len(rep["repairs"])
assert all(r["fixed_checks_ok"] for r in rep["repairs"]), rep["repairs"]
print("JSON report ok: compare=4 docs=3 diagnostics=5 repairs=5, all fixed sources check clean")
PYEOF
fi
echo "done: token-efficiency report printed above (methodology + findings in docs/token-efficiency.md)"
