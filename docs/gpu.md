# GPU evaluation: should Vanta compute on the GPU?

Roadmap §02 (Hardware). Short answer: **no GPU path ships today, and
CPU SIMD is the right default.** This evaluation records the honest
state of the code, the three integration routes Metal / CUDA / Vulkan
against each of Vanta's two compiled backends, a transfer-overhead
model with break-even arithmetic, and the measured CPU baselines the
GPU would have to beat. Nothing here claims GPU numbers: every GPU
field in the `gpbench` JSON records a probe observation, and
`gpu_compute_benchmarked` is hard-coded `false` because gpbench runs
no GPU kernels.

Reproduce the probes and baselines any time:

```
src/bootstrap/evidence.sh          # writes gpbench-*.json + evidence-*.json
# or directly:
go run ./src/tools/gpbench -vanta ./vanta -reduced
```

## Where the code stands

- The `simd` stdlib module exposes `gpu_available() -> bool`. It
  returns `false` on every backend, by design (`docs/api.md`:
  "`gpu_available() -> bool` (currently `false`)").
- The `--opt` (C11 → clang `-O3`) codegen contains a dormant Metal
  branch in `opt_codegen.go` (the `V_GPU_METAL` guards around
  `v_simd_backend` / `v_simd_gpu_available`): if `V_GPU_METAL` is
  defined, `backend()` reports `"metal-gpu"` and `gpu_available()`
  calls `v_metal_available()`. **That function is never defined
  anywhere in the tree**, so defining `V_GPU_METAL` today would break
  the link. The stub is a placeholder for the route evaluated below,
  not a half-finished feature.
- The VM/interpreter (`prelude.go` simd kernels) and the `--native`
  (Go transpiled) backend have no GPU hook at all; `backend()` reports
  `go-runtime` / `native-go` and `gpu_available()` is `false`.
- Vanta's floats are `f64` everywhere (`array<f64>`, `simd.f64x4`,
  `float` literals). This matters enormously for GPUs — see
  "The f64 problem" below.

## Probe results on a real dev machine (2026-12-12)

From `docs/evidence-data/gpbench-20261212T005700Z-reduced.json`
(MacBook Air, Apple M5, darwin/arm64, Apple clang 21.0.0):

| probe | found | evidence |
|---|---|---|
| clang/cc | yes | `Apple clang version 21.0.0 (clang-2100.4.1.1)` |
| Metal SDK headers | yes | `Metal.framework/Headers/Metal.h` under the macOS SDK |
| Metal kernel compile | **no** | `cannot execute tool 'metal' due to missing Metal Toolchain; use: xcodebuild -downloadComponent MetalToolchain` |
| nvcc | no | not in PATH |
| CUDA headers | no | `cuda_runtime.h` not in any checked prefix |
| vulkaninfo | no | not in PATH |
| Vulkan headers | no | `vulkan/vulkan.h` not in any checked prefix |
| MoltenVK ICD | no | `MoltenVK_icd.json` not in any checked prefix |
| host display GPU | yes | `Apple M5` (via `system_profiler`) |

Two lessons. First, **header presence is not toolchain presence**:
this machine has the Metal framework headers but cannot compile a
single Metal kernel until the ~1 GB Metal Toolchain component is
downloaded. Any `gpu_available()` that probed headers alone would lie.
Second, a stock dev machine is missing CUDA and Vulkan entirely — a
GPU backend would be dead code on most machines Vanta runs on, which
is exactly why the probe-before-claim design (`gpbench` tries an
actual compile, records the exact error) is the right shape for any
future `gpu_available()`.

## The two backends a GPU route must fit

| backend | shape | GPU consequence |
|---|---|---|
| `--opt` | emits a single C11 translation unit, `clang -O3 -march=native`, static, zero deps beyond libc | A GPU route needs extra translation units (ObjC++/CUDA), extra frameworks/libraries at link time, and a separate kernel-compile step. Feasible, but it breaks the "one C file + clang" simplicity and the freestanding mode must exclude it. |
| `--native` | transpiles to plain Go, `go build`, no cgo anywhere in the output | Every realistic Go GPU binding needs cgo (or purego-style dlopen machinery the transpiler does not have). A GPU route here means inventing a cgo emission mode — a new backend axis, not a flag. |

The VM (`--fast` default) and the interpreter are reference-semantics
backends; the differential fuzz harness (`fuzz_diff_test.go`) requires
byte-identical stdout across backends. Any GPU kernel whose reduction
order depends on hardware (see below) would violate that contract on
the VM-vs-opt axis unless the GPU path is excluded from differential
claims or made bitwise-deterministic.

## Route 1: Metal (Apple platforms, `--opt` only)

**How it would work.** A `--opt` build that uses GPU kernels would:
(1) compile `kernels.metal` with `xcrun metal` into a `.metallib`,
(2) embed the metallib bytes into the generated C (a byte array, the
same way the bytecode backend embeds programs), (3) emit an ObjC++
shim translation unit (`clang++ -framework Metal -framework
Foundation`) exposing `v_metal_available()` and a dispatch function
that creates an `MTLDevice`/`MTLCommandBuffer`, copies or shares
buffers, encodes the pipeline, and copies results back.

**Fit:** `--opt` only. `--native` would need cgo — out of scope.
Freestanding `--opt` must reject it (no libc, let alone Foundation).

**Blockers, in order of severity:**

1. **No `f64` in Metal.** Metal Shading Language has no `double` type;
   Apple GPUs expose no float64 arithmetic (the M-series has none in
   hardware or MSL). Vanta's `simd` kernels are `array<f64>`-typed, so
   a Metal kernel must either compute in `f32` — silently changing
   results versus every other backend — or emulate `f64` in software
   (pairs of `f32`), which destroys the speed advantage and still
   changes rounding. This alone disqualifies a drop-in
   `simd.matmul`-on-Metal.
2. **Toolchain fragility.** As the probe above shows, `xcrun metal`
   fails on a machine without the Metal Toolchain component, even with
   Xcode installed. Build failures would become environment-dependent
   in a way the current `--opt` backend (clang+cc, gracefully falling
   back to `--native`) never is.
3. **New codegen surface.** The opt emitter is C11-only today; an
   ObjC++ shim is a second emitter with its own memory-management
   rules (autorelease pools, ARC-off manual rules) inside a compiler
   whose differential tests demand byte-identical behaviour.

## Route 2: CUDA (NVIDIA, Linux/Windows, `--opt` only)

**How it would work.** Emit kernels to a `.cu` file, compile with
`nvcc` to an object/archive, link `cudart` into the `--opt` binary,
and dispatch from C through the CUDA runtime/driver API.

**Fit:** `--opt` only, and only where an NVIDIA toolkit is installed.
`--native`: same cgo wall as Metal. macOS is excluded (no CUDA).

**Blockers:**

1. **`f64` exists but is crippled on consumer cards.** CUDA supports
   `double`, but GeForce-class GPUs run FP64 at 1/32–1/64 of FP32
   throughput. Vanta's f64 kernels would land on the slow pipe. Only
   datacenter cards (A100/H100 class) have competitive FP64, and those
   are not Vanta's user machines.
2. **Install footprint.** CUDA toolkit + driver version coupling is
   the heaviest dependency any Vanta backend carries today — versus
   zero deps for `--opt` now. `nvcc` is absent on the probe machine
   above (and on most laptops).
3. **Reduction-order determinism** (shared with all routes, below).

## Route 3: Vulkan (portable, `--opt` conceivable, `--native` no)

**How it would work.** The C-side fit is the best of the three: the
Vulkan loader API is plain C, headers are self-contained, and a
compute pipeline (instance → device → queues → descriptor sets →
dispatch) can live beside the generated C. Shaders need SPIR-V:
either hand-authored SPIR-V (fragile, unreadable in reviews) or
GLSL compiled by `glslangValidator`/`shaderc` at build time — two more
toolchain dependencies.

**Fit:** `--opt`: the most code (thousands of lines for device/queue/
memory plumbing before the first kernel runs) but no
language-runtime gymnastics. On macOS it additionally needs MoltenVK
(absent on the probe machine). `--native`: Go Vulkan bindings are
cgo; same wall.

**Blockers:**

1. **`f64` is an optional Vulkan extension** (`shaderFloat64`),
   supported on some desktop GPUs, absent on most mobile/Apple paths;
   a portable Vanta would need capability probing per device and a
   fallback story per kernel.
2. **Surface area vs payoff.** Vulkan plumbing is the largest upfront
   investment of the three routes, on top of the same determinism and
   toolchain-absence problems.

## The f64 problem (applies to every route)

Vanta semantics are float64 semantics: the checker, the VM, `--opt`,
and `--native` all compute in IEEE double, and the fuzz-diff harness
compares outputs **byte-identically** across backends. GPU kernels
break this twice over:

- Metal / most Vulkan devices: no FP64 at all → `f32` kernels change
  results (different rounding, different overflow points) — a
  *semantic* difference per backend, not a performance knob.
- CUDA consumer GPUs: FP64 present but 32–64× slower than FP32, so the
  headline GPU speedup evaporates for f64 workloads; and parallel
  reductions (dot, matmul summation) sum in hardware-dependent order,
  so even FP64 GPU results differ in last ulps from the CPU order —
  enough to fail byte-identical differential tests that print full
  precision, and enough to make `simd.gpu_available()` programs
  non-reproducible across machines.

A deterministic GPU kernel (fixed tree reduction, f64 emulation) is
possible, but it costs most of the speed that justified the GPU.
This is the single strongest technical argument for keeping CPU SIMD
the default: **Vanta's floats are doubles, and doubles are what
consumer GPUs are worst at.**

## Transfer-overhead model

For a kernel moving `B` bytes in and `B` bytes out, with `F` flops,
on a bus of effective bandwidth `W` (bytes/s), launch overhead `L`
(seconds), CPU throughput `P_cpu` and GPU throughput `P_gpu`
(flop/s):

```
T_cpu = F / P_cpu
T_gpu = L + 2B / W + F / P_gpu
GPU wins iff  F / P_cpu  >  L + 2B / W + F / P_gpu
```

Illustrative constants (labelled as model inputs, not measurements):
discrete GPU over PCIe gen4 x16, `W ≈ 25 GB/s`; launch+sync
`L ≈ 20 µs` (kernel launch, buffer map, fence wait); unified-memory
systems (Apple Silicon) make the `2B/W` term ~0 via shared buffers
but keep `L` and add synchronisation latency of the same order.
Break-even input size for a memory-bound elementwise kernel
(`F ≈ B`, arithmetic intensity ~1 flop/byte): the CPU at ~10 GB/s
effective streaming time `B/10GB/s` vs GPU transfer `2B/25GB/s` —
the GPU loses on transfers alone before launch overhead. For dense
matmul (intensity ~`n/3` flops/byte for `n×n`…`n×n`), GPU wins once
`n` is in the high hundreds **provided** FP64 throughput is real —
which, per above, it usually is not on consumer parts.

Measured CPU baselines from the `gpbench` run above (median of 3,
reduced sizes, same machine):

| workload | VM (`--fast`) | `--opt` (LLVM SIMD) |
|---|---:|---:|
| `simd.matmul` 96×96×96 | 35.7 ms | 7.0 ms |
| `simd.dot` 100k elems × 3 | 54.1 ms | 12.8 ms |

At these sizes (≤ a few hundred KB of data, ≤ milliseconds of work)
*any* GPU route is launch- and transfer-bound: a discrete-GPU round
trip for the dot inputs (~1.6 MB) costs ~0.13 ms of bus time plus
~20 µs launch before the first flop, against 12.8 ms of total
process wall time that is mostly startup and allocation. The
workloads Vanta programs actually run (CLI tools, agent tasks, file
processing — see `docs/evidence.md`) are overwhelmingly in this
launch-bound regime.

## Why CPU SIMD is the default (and stays)

1. **Semantics.** One float64 semantics, byte-identical across four
   backends, enforced by the differential fuzz harness. GPU FP32 (or
   hardware-ordered FP64 reductions) would fork results per machine —
   a correctness-model change, not an optimisation.
2. **Portability and zero deps.** `--opt` needs clang/cc and nothing
   else; binaries are static. Every GPU route adds a multi-hundred-MB
   toolchain that is *absent on typical dev machines* (probe table
   above: no nvcc, no Vulkan, Metal compiler component missing).
3. **Already vectorised.** `--opt` compiles the same `simd` kernels to
   NEON/SVE/AVX via `-O3 -march=native`; the measured `simd.dot`
   `--opt` cell (12.8 ms) is 4.2× the VM cell, and `examples/`'s
   `par for` Mandelbrot uses every CPU core with no boilerplate.
4. **Workload shape.** Vanta's target programs are small-to-medium;
   at those sizes GPU launch + transfer overhead dominates (model
   above), and process startup already exceeds kernel time.

## Recommendation

- Keep `simd.gpu_available()` returning `false` on all backends; keep
  the `V_GPU_METAL` stub as documentation of intent, not a switch.
- If a GPU route is ever pursued: Metal via `--opt` only (Apple is
  Vanta's best-supported platform), behind an explicit opt-in flag,
  with `f32` kernels exposed under a *separate* API whose precision
  contract is stated in the type system — never by silently running
  `array<f64>` kernels in single precision — and with `gpbench`-style
  compile probes gating `gpu_available()` (headers alone must never
  suffice, per the probe table).
- CUDA and Vulkan are not recommended: CUDA's consumer-FP64 cliff and
  toolkit weight, Vulkan's plumbing surface, both buy nothing for
  f64 workloads over a Metal-first experiment.
- Re-run `gpbench` after any toolchain change; treat its JSON as the
  evidence base for revisiting this decision. Do not add GPU timings
  anywhere until a real kernel has run on a real machine and its
  outputs have been diffed against the CPU kernels.
