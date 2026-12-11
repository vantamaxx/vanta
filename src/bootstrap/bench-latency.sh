#!/bin/bash
# bench-latency.sh — wall-clock latency profile for the vanta CLI paths that
# gate the edit->run loop: check, run --interp, run --fast, run --opt,
# build --opt (cold vs cache-warm), and `vanta test` (VM + --opt).
#
# Usage:  src/bootstrap/bench-latency.sh
# Env:    VANTA_BIN=/path/to/vanta   reuse a binary instead of `go build`
#         REPS=5                     repetitions per cell (default 5)
# Needs:  go (unless VANTA_BIN), python3, clang or cc. Runs in well under
#         two minutes on a typical dev machine (dominated by the cold
#         --opt builds).
#
# Output is a Markdown table on stdout; docs/perf-latency.md pastes one run.
# Methodology per cell: 1 warm-up invocation, then REPS timed invocations;
# report median and min. "Cold" --opt builds use a fresh VANTA_CACHE_DIR
# per repetition; "warm" builds share one cache dir seeded by the warm-up.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
REPS="${REPS:-5}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [ -n "${VANTA_BIN:-}" ]; then
  BIN="$VANTA_BIN"
else
  BIN="$WORK/vanta"
  go build -o "$BIN" .
fi

export BENCH_BIN="$BIN" BENCH_WORK="$WORK" BENCH_REPS="$REPS"

python3 - <<'PYEOF'
import os, statistics, subprocess, sys, tempfile, time

BIN = os.environ["BENCH_BIN"]
WORK = os.environ["BENCH_WORK"]
REPS = int(os.environ["BENCH_REPS"])
BASE_ENV = {k: v for k, v in os.environ.items()
            if not k.startswith("VANTA_") or k.startswith("VANTA_BIN")}

def run_timed(cmd, env_extra=None):
    env = dict(BASE_ENV)
    env.update(env_extra or {})
    t0 = time.perf_counter()
    r = subprocess.run(cmd, capture_output=True, text=True, env=env)
    dt = (time.perf_counter() - t0) * 1000.0
    if r.returncode != 0:
        sys.stderr.write(f"FAIL: {' '.join(cmd)}\n{r.stdout}\n{r.stderr}\n")
        sys.exit(1)
    return dt

def bench(label, cmd, env_extra=None, warmup=True):
    if warmup:
        run_timed(cmd, env_extra)
    samples = [run_timed(cmd, env_extra) for _ in range(REPS)]
    med = statistics.median(samples)
    print(f"| {label} | {med:.1f} | {min(samples):.1f} |")
    return med

def cold_bench(label, cmd_fn):
    # Fresh cache dir per rep: exercises the full clang path every time.
    samples = []
    for _ in range(REPS):
        cache = tempfile.mkdtemp(prefix="vanta-cold-", dir=WORK)
        samples.append(run_timed(cmd_fn(), {"VANTA_CACHE_DIR": cache}))
    med = statistics.median(samples)
    print(f"| {label} | {med:.1f} | {min(samples):.1f} |")
    return med

def info():
    def first_line(cmd):
        try:
            out = subprocess.run(cmd, capture_output=True, text=True)
            return out.stdout.splitlines()[0] if out.stdout else "?"
        except Exception:
            return "?"
    return [
        f"date: {time.strftime('%Y-%m-%d %H:%M %Z')}",
        f"machine: {subprocess.run(['uname','-a'],capture_output=True,text=True).stdout.strip()}",
        f"vanta: {first_line([BIN,'version'])}",
        f"clang/cc: {first_line(['clang','--version'])}",
        f"go: {first_line(['go','version'])}",
        f"python: {sys.version.split()[0]}",
        f"reps: {REPS} (+1 warm-up per warm cell), median reported",
    ]

print("```")
print("\n".join(info()))
print("```\n")
print("| command | median ms | min ms |")
print("|---|---:|---:|")

H = "examples/hello.vt"
N = "examples/numeric.vt"
T = "packages/log/log_test.vt"

bench(f"check {H}", [BIN, "check", H])
bench(f"check {N}", [BIN, "check", N])
bench(f"run --interp {H}", [BIN, "run", "--interp", H])
bench(f"run --fast {H}", [BIN, "run", "--fast", H])
bench(f"run --interp {N}", [BIN, "run", "--interp", N])
bench(f"run --fast {N}", [BIN, "run", "--fast", N])
bench(f"test {T} (VM)", [BIN, "test", T])

# --opt builds: cold (fresh cache each rep) vs warm (shared seeded cache).
hello_out = os.path.join(WORK, "hello")
warm_cache = tempfile.mkdtemp(prefix="vanta-warm-", dir=WORK)
cold_bench(f"build --opt {H} (cold)", lambda: [BIN, "build", "--opt", H, "-o", hello_out])
bench(f"build --opt {H} (warm cache)", [BIN, "build", "--opt", H, "-o", hello_out],
      {"VANTA_CACHE_DIR": warm_cache})
bench(f"run --opt {H} (warm cache)", [BIN, "run", "--opt", H],
      {"VANTA_CACHE_DIR": warm_cache})

num_out = os.path.join(WORK, "numeric")
cold_bench(f"build --opt {N} (cold)", lambda: [BIN, "build", "--opt", N, "-o", num_out])
bench(f"build --opt {N} (warm cache)", [BIN, "build", "--opt", N, "-o", num_out],
      {"VANTA_CACHE_DIR": warm_cache})

cold_bench(f"test --opt {T} (cold)", lambda: [BIN, "test", "--opt", T])
bench(f"test --opt {T} (warm cache)", [BIN, "test", "--opt", T],
      {"VANTA_CACHE_DIR": warm_cache})
PYEOF
