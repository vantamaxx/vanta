# GPU kernels: validated Metal path (f32 matmul)

Status: **working on this host** (Apple M5, macOS, Xcode 27.2 after
`xcodebuild -downloadComponent MetalToolchain` — an 839 MB component
download; without it every `metal` invocation fails with
"cannot execute tool 'metal' due to missing Metal Toolchain").

## What was validated

- `packages/gpu/gpu_shim.m` compiles a `matmul_f32` kernel at first
  use (`newLibraryWithSource`), dispatches on shared buffers, and
  completes synchronously. Standalone harness: 256³ f32 matmul in
  **0.53 ms** (best of 3) vs **1.71 ms** naive scalar CPU loop on the
  same host; max abs err 0.0 at that size/values. (The CPU number is
  a naive triple loop, not BLAS — with Accelerate dgemm the CPU
  baseline is far stronger; treat GPU numbers as kernel validation,
  not a speedup claim.)
- Through Vanta: `packages/gpu/examples/matmul.vt` under `--opt`
  prints `gpu available: true` and correct results; the package test
  compares GPU output against an f64 CPU reference within f32
  tolerance. Gated in Go by `TestGPUShimOpt` (skips cleanly without
  clang/Metal).

## The f32 problem (why this is opt-in, not a backend)

Vanta floats are f64 everywhere and backends must agree byte-for-byte.
Apple GPUs have no FP64; consumer CUDA cripples it; Vulkan FP64 is
optional. Any GPU kernel therefore changes numerics. The `gpu`
package makes that explicit: f32-only API (`matmul_f32_lists`), so
callers opt into f32 rounding deliberately. There is deliberately
no automatic GPU offload in `--opt` until tolerance semantics are a
language-level decision.

## Integration route (as built)

`extern` declarations + `@header("gpu_shim.h")` +
`@link("vantagpu")`, mirroring `packages/blas`. The shim is built
separately (`packages/gpu/build.sh`) into `libvantagpu.dylib` with an
absolute install name; link via `LIBRARY_PATH`. CUDA/Vulkan would
follow the same C-ABI shim shape (`vanta_gpu_available` /
`vanta_gpu_matmul_f32`) with nvcc/Vulkan loaders — not present on
this host (no `nvcc`, no Vulkan headers), so unvalidated here.
