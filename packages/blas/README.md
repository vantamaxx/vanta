# blas

A small Vanta wrapper over a system BLAS (CBLAS). It needs `--opt`, a C
compiler, and a BLAS library with its header. The shipped bindings target
macOS's Accelerate framework; on Linux, regenerate them (below) against
your `cblas.h`/`-lblas` and the wrapper works unchanged.

```vanta
import "./blas.vt" as blas      // or: vanta get <path> and import "blas"
import "array"

let x = array.f64([1.0, 2.0, 3.0])
let y = array.f64([4.0, 5.0, 6.0])
print(blas.dot(x, y))           // 32
print(blas.norm(x))             // 3.74166
print(blas.sum_abs(x))          // 6
```

- `dot(xs, ys) -> float` (BLAS `ddot`; length mismatch is a Vanta error)
- `norm(xs) -> float` (`dnrm2`), `sum_abs(xs) -> float` (`dasum`)

`blas_ffi.vt` is generated and should not be edited:
`vanta bindgen vecLib/cblas.h --prefix cblas_ --link "-framework Accelerate" -o blas_ffi.vt`
(146 functions). The wrapper redeclares the kernels it uses with
`rawbuf` buffer parameters instead of bindgen's `cptr`; see the comment
in `blas.vt`.

```
vanta run --opt examples/dot.vt
vanta test --opt tests
```
