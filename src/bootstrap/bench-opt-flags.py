#!/usr/bin/env python3
"""Measure `--opt` tuning flags (--lto / --vec / two-phase PGO).

Builds the vanta binary (or uses $VANTA_BIN), then for each workload
builds the base / --lto / --vec / --pgo-use / combo (--lto --vec
--pgo-use) variants, checks byte-identical stdout across variants, and
times (medians of 5, +1 warm-up for executions; reps interleaved
across variants in rotating order to cancel host load drift):

  * cold --opt builds   (fresh VANTA_CACHE_DIR per rep, mandelbrot)
  * warm --opt builds   (seeded shared cache, mandelbrot)
  * startup latency     (trivial `print(42)` binary, per variant)
  * workload runtimes   (sieve, fib, numeric, mandelbrot, json)

PGO is two-phase per workload: build with --pgo-generate=<dir>, run the
instrumented binary once as training, merge *.profraw with
llvm-profdata, then build with --pgo-use=<merged.profdata>. Training
and merge time are workflow costs, reported separately, not hidden in
the --pgo-use numbers.

Output is Markdown on stdout (the tables published in
docs/perf-foundation.md). Exit non-zero on any build failure or stdout
mismatch. Tunable via env: VANTA_BIN, REPS (default 5).
"""

import glob
import os
import platform
import shutil
import statistics
import subprocess
import sys
import tempfile
import time

REPS = int(os.environ.get("REPS", "5"))

WORKLOADS = {
    "sieve": """
let n = 5000000
let mut is_prime = []
for i in 0..=n { is_prime.push(true) }
is_prime[0] = false
is_prime[1] = false
let mut i = 2
while i * i <= n {
  if is_prime[i] {
    let mut j = i * i
    while j <= n { is_prime[j] = false; j += i }
  }
  i += 1
}
let mut count = 0
for p in is_prime { if p { count += 1 } }
print(count)
""",
    "fib": """
fn fib(n: int) -> int { if n < 2 { return n } return fib(n - 1) + fib(n - 2) }
print(fib(34))
""",
    "numeric": """
let mut s = 0
for i in 0..50000000 { s += i % 97 }
print(s)
let mut f = 0.0
for i in 0..20000000 { f += float(i % 89) * 0.001 }
print(int(f))
""",
    "mandelbrot": """
import "array"
fn mandel(cx: float, cy: float) -> int {
    let mut zx = 0.0
    let mut zy = 0.0
    let mut it = 0
    while it < 200 && (zx * zx + zy * zy) <= 4.0 {
        let nx = zx * zx - zy * zy + cx
        zy = 2.0 * zx * zy + cy
        zx = nx
        it += 1
    }
    return it
}
let w = 1200
let h = 720
let mut out = array.i64([])
for _ in 0..(w * h) { out.push(0) }
par for py in 0..h {
    let cy = -1.17 + (float(py) / float(h)) * 2.34
    for px in 0..w {
        let cx = -2.07 + (float(px) / float(w)) * 2.74
        out[py * w + px] = mandel(cx, cy)
    }
}
print(out.sum())
""",
    "json": """
import "json"
let text = "{\\"name\\": \\"vanta\\", \\"tags\\": [\\"fast\\", \\"safe\\"], \\"stars\\": 1000, \\"score\\": 3.25}"
let mut total = 0
for r in 0..200000 {
    let d = json.parse(text)
    total += int(d["stars"])
}
print(total)
print(json.stringify({"ok": true, "n": total}))
""",
    "hello": """
print(42)
""",
}

BUILD_WORKLOAD = "mandelbrot"
VARIANTS = ["base", "lto", "vec", "pgo", "combo"]


def base_env(extra=None):
    env = dict(os.environ)
    for k in ("VANTA_OPT_TSAN", "VANTA_OPT_ASAN", "VANTA_OPT_UBSAN"):
        env.pop(k, None)
    env["VANTA_NO_CACHE"] = "1"
    env.pop("VANTA_CACHE_DIR", None)
    if extra:
        env.update(extra)
    return env


def timed(argv, env=None, timeout=300):
    start = time.perf_counter()
    r = subprocess.run(argv, capture_output=True, text=True, env=env or base_env(), timeout=timeout)
    return time.perf_counter() - start, r


def find_profdata():
    p = shutil.which("llvm-profdata")
    if p:
        return p
    clang = shutil.which("clang") or shutil.which("cc")
    if clang:
        out = subprocess.run([clang, "-print-prog-name=llvm-profdata"],
                             capture_output=True, text=True).stdout.strip()
        if out and os.path.exists(out):
            return out
    xcrun = shutil.which("xcrun")
    if xcrun:
        out = subprocess.run([xcrun, "--find", "llvm-profdata"],
                             capture_output=True, text=True).stdout.strip()
        if out and os.path.exists(out):
            return out
    raise SystemExit("llvm-profdata not found (PATH / clang -print-prog-name / xcrun)")


class Bench:
    def __init__(self, vanta, work):
        self.vanta = vanta
        self.work = work
        self.src = {}
        for name, text in WORKLOADS.items():
            p = os.path.join(work, name + ".vt")
            with open(p, "w") as f:
                f.write(text.lstrip("\n"))
            self.src[name] = p
        self.profdata_tool = find_profdata()
        self.profdata = {}   # workload -> merged .profdata path
        self.pgo_train_seconds = {}

    def build(self, workload, out, flags, env=None):
        argv = [self.vanta, "build", "--opt"] + flags + [self.src[workload], "-o", out]
        dt, r = timed(argv, env=env)
        if r.returncode != 0:
            raise SystemExit(f"build failed ({workload} {flags}):\n{r.stdout}\n{r.stderr}")
        return dt

    def variant_flags(self, variant, workload):
        if variant == "base":
            return []
        if variant == "lto":
            return ["--lto"]
        if variant == "vec":
            return ["--vec"]
        if variant == "pgo":
            return ["--pgo-use=" + self.profdata[workload]]
        if variant == "combo":
            return ["--lto", "--vec", "--pgo-use=" + self.profdata[workload]]
        raise AssertionError(variant)

    def train_pgo(self, workload, tag):
        """Phase 1 + merge for one workload. Returns merged profdata path."""
        profdir = os.path.join(self.work, f"prof-{workload}-{tag}")
        gen_bin = os.path.join(self.work, f"gen-{workload}-{tag}")
        t0 = time.perf_counter()
        self.build(workload, gen_bin, ["--pgo-generate=" + profdir])
        _, r = timed([gen_bin])
        if r.returncode != 0:
            raise SystemExit(f"instrumented run failed ({workload}): {r.stderr}")
        raws = sorted(glob.glob(os.path.join(profdir, "*.profraw")))
        if not raws:
            raise SystemExit(f"no .profraw produced for {workload} in {profdir}")
        merged = os.path.join(self.work, f"{workload}-{tag}.profdata")
        r = subprocess.run([self.profdata_tool, "merge", "-output=" + merged] + raws,
                           capture_output=True, text=True)
        if r.returncode != 0:
            raise SystemExit(f"llvm-profdata merge failed ({workload}): {r.stderr}")
        self.pgo_train_seconds[workload] = time.perf_counter() - t0
        return merged

    def run_median(self, binary, expect=None):
        """1 warm-up + REPS timed runs of one binary; stdout byte-identical."""
        ms, out = self.run_medians_interleaved({"only": binary}, expect=expect)["only"]
        return ms, out

    def run_medians_interleaved(self, binaries, expect=None):
        """Warm each binary once, then REPS rounds over all binaries in
        rotating order (cancels host load drift between cells).
        Returns {key: (median_ms, stdout)}; stdout must be byte-identical
        across binaries and reps."""
        results = {}
        first_out = expect
        for key, binary in binaries.items():
            _, r = timed([binary])
            if r.returncode != 0:
                raise SystemExit(f"run failed ({binary}): {r.stderr}")
            if first_out is None:
                first_out = r.stdout
            elif r.stdout != first_out:
                raise SystemExit(f"stdout mismatch ({binary}): {r.stdout!r} != {first_out!r}")
        samples = {k: [] for k in binaries}
        keys = list(binaries)
        for rep in range(REPS):
            order = keys[rep % len(keys):] + keys[:rep % len(keys)]
            for key in order:
                dt, r = timed([binaries[key]])
                if r.returncode != 0:
                    raise SystemExit(f"run failed ({binaries[key]}): {r.stderr}")
                if r.stdout != first_out:
                    raise SystemExit(f"stdout unstable across reps ({binaries[key]})")
                samples[key].append(dt * 1000.0)
        for key in keys:
            results[key] = (statistics.median(samples[key]), first_out)
        return results

    def cold_warm_builds(self):
        """Median cold/warm build ms per variant on BUILD_WORKLOAD.
        Reps are interleaved across variants (rotating order) so host
        load drift does not masquerade as a variant effect."""
        def rotated(rep):
            return VARIANTS[rep % len(VARIANTS):] + VARIANTS[:rep % len(VARIANTS)]

        cold = {v: [] for v in VARIANTS}
        for rep in range(REPS):
            for variant in rotated(rep):
                flags = self.variant_flags(variant, BUILD_WORKLOAD)
                cache = tempfile.mkdtemp(prefix="vanta-cold-cache-")
                env = base_env({"VANTA_NO_CACHE": "", "VANTA_CACHE_DIR": cache})
                out = os.path.join(self.work, f"cold-{variant}-{rep}")
                dt = self.build(BUILD_WORKLOAD, out, flags, env=env)
                cold[variant].append(dt * 1000.0)
                shutil.rmtree(cache, ignore_errors=True)
                os.unlink(out)
        caches = {}
        for variant in VARIANTS:
            flags = self.variant_flags(variant, BUILD_WORKLOAD)
            cache = tempfile.mkdtemp(prefix="vanta-warm-cache-")
            env = base_env({"VANTA_NO_CACHE": "", "VANTA_CACHE_DIR": cache})
            self.build(BUILD_WORKLOAD, os.path.join(self.work, f"warm-seed-{variant}"), flags, env=env)
            caches[variant] = (cache, env)
        warm = {v: [] for v in VARIANTS}
        for rep in range(REPS):
            for variant in rotated(rep):
                cache, env = caches[variant]
                flags = self.variant_flags(variant, BUILD_WORKLOAD)
                out = os.path.join(self.work, f"warm-{variant}-{rep}")
                dt = self.build(BUILD_WORKLOAD, out, flags, env=env)
                warm[variant].append(dt * 1000.0)
                os.unlink(out)
        results = {}
        for variant in VARIANTS:
            shutil.rmtree(caches[variant][0], ignore_errors=True)
            results[variant] = (statistics.median(cold[variant]), statistics.median(warm[variant]))
        return results


def main():
    work = tempfile.mkdtemp(prefix="vanta-bench-optflags-")
    vanta = os.environ.get("VANTA_BIN")
    if not vanta:
        vanta = os.path.join(work, "vanta")
        repo = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
        r = subprocess.run(["go", "build", "-o", vanta, "."], cwd=repo,
                           capture_output=True, text=True, timeout=600)
        if r.returncode != 0:
            raise SystemExit(f"go build vanta failed:\n{r.stdout}\n{r.stderr}")
    bench = Bench(vanta, work)

    # Phase 1 for every workload (incl. hello for the startup cell).
    for name in WORKLOADS:
        bench.profdata[name] = bench.train_pgo(name, "main")
        print(f"# pgo trained {name} ({bench.pgo_train_seconds[name]:.2f}s incl. build+train+merge)", file=sys.stderr, flush=True)

    # Runtime binaries per workload x variant; byte-identical check.
    # Each workload's five variants are timed interleaved (see
    # run_medians_interleaved) to cancel host load drift.
    runtime = {}   # (workload, variant) -> median ms
    outputs = {}
    for name in WORKLOADS:
        if name == "hello":
            continue
        binaries = {}
        for variant in VARIANTS:
            binary = os.path.join(work, f"{name}-{variant}")
            bench.build(name, binary, bench.variant_flags(variant, name))
            binaries[variant] = binary
        medians = bench.run_medians_interleaved(binaries)
        outputs[name] = medians["base"][1]
        for variant in VARIANTS:
            runtime[(name, variant)] = medians[variant][0]
            print(f"# runtime {name}/{variant}: {medians[variant][0]:.1f} ms", file=sys.stderr, flush=True)

    # Startup: trivial hello binary per variant, interleaved.
    hello_binaries = {}
    for variant in VARIANTS:
        binary = os.path.join(work, f"hello-{variant}")
        bench.build("hello", binary, bench.variant_flags(variant, "hello"))
        hello_binaries[variant] = binary
    startup = {v: ms for v, (ms, _out) in bench.run_medians_interleaved(hello_binaries, expect="42\n").items()}

    cold_warm = bench.cold_warm_builds()

    def firstline(argv):
        try:
            return subprocess.run(argv, capture_output=True, text=True, timeout=30).stdout.strip().splitlines()[0]
        except Exception:
            return "n/a"

    lines = []
    lines.append(f"date: {time.strftime('%Y-%m-%d %H:%M %Z')}")
    lines.append(f"machine: {platform.uname().system} {platform.uname().node} {platform.uname().release} {platform.uname().machine}")
    lines.append(f"uname: {subprocess.run(['uname','-a'],capture_output=True,text=True).stdout.strip()}")
    lines.append(f"vanta: {firstline([vanta,'version'])}")
    lines.append(f"clang/cc: {firstline([shutil.which('clang') or 'cc','--version'])}")
    lines.append(f"go: {firstline(['go','version'])}")
    lines.append(f"reps: {REPS} (+1 warm-up per execution cell), median reported")
    lines.append("")
    lines.append("## Cold/warm build times — mandelbrot (median ms)")
    lines.append("")
    lines.append("| variant | cold build ms | warm-cache build ms |")
    lines.append("|---|---:|---:|")
    for v in VARIANTS:
        c, w = cold_warm[v]
        lines.append(f"| {v} | {c:.1f} | {w:.1f} |")
    lines.append("")
    lines.append("## Startup latency — `print(42)` binary (median ms)")
    lines.append("")
    lines.append("| variant | startup ms |")
    lines.append("|---|---:|")
    for v in VARIANTS:
        lines.append(f"| {v} | {startup[v]:.1f} |")
    lines.append("")
    lines.append("## Runtime (median ms, byte-identical stdout verified)")
    lines.append("")
    lines.append("| workload | " + " | ".join(VARIANTS) + " | output |")
    lines.append("|---|" + "---:|" * len(VARIANTS) + "---|")
    for name in WORKLOADS:
        if name == "hello":
            continue
        cells = " | ".join(f"{runtime[(name, v)]:.1f}" for v in VARIANTS)
        lines.append(f"| {name} | {cells} | `{outputs[name].strip()}` |")
    lines.append("")
    lines.append("## PGO workflow cost (phase 1 build + 1 training run + merge, per workload)")
    lines.append("")
    lines.append("| workload | seconds |")
    lines.append("|---|---:|")
    for name in WORKLOADS:
        lines.append(f"| {name} | {bench.pgo_train_seconds[name]:.2f} |")
    print("\n".join(lines))
    print(f"# workdir {work} (kept for inspection)", file=sys.stderr)


if __name__ == "__main__":
    main()
