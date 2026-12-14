# gpu

Metal-accelerated f32 matmul from Vanta, via a small ObjC shim
(`gpu_shim.m`) and bodiless `extern` declarations — `--opt` only.

```vanta
import "gpu"

if gpu.available() {
    let c = gpu.matmul_f32_lists(a, b, n) // n*n row-major f32 lists
}
```

Build the shim once (macOS; needs the Metal Toolchain component:
`xcodebuild -downloadComponent MetalToolchain`):

```sh
sh packages/gpu/build.sh
LIBRARY_PATH=$PWD/packages/gpu vanta run --opt packages/gpu/examples/matmul.vt
```

The shim is linked by absolute install name at build time, so the
built dylib must stay at the path where it was compiled (rebuild
after moving the checkout), and the `--opt` artifact cache does not
key on the dylib's contents — rebuild shim + `VANTA_NO_CACHE=1` once
after changing it.

Limits: macOS/Metal only (CUDA/Vulkan routes are documented in
`docs/gpu-kernels.md`), f32 arithmetic only (Apple GPUs have no
FP64; results are f32-rounded vs Vanta's f64 semantics — use
tolerance comparisons), single matmul kernel, no async overlap.
`available()` returns false on interp/VM/native without touching
the shim (bodiless externs are `--opt`-only by design).
