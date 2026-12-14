# linalg

Dense linear algebra over `array<f64>`: vectors are plain `array<f64>`
values, matrices are row-major `Matrix` structs. Includes construction,
indexing, add/sub/scale, `dot` (via `simd.dot`), `matmul` (via
`simd.matmul`), transpose, identity, LU factorisation with partial
pivoting, `solve`, `det`, `inverse` and norms. Shape mismatches are
contract violations (`requires`) whose error names the broken condition.

```
vanta get linalg
```

## Usage

```vanta
import "linalg"

let a = linalg.from_rows([[4.0, 3.0], [6.0, 3.0]])
let b = linalg.vec([10.0, 12.0])
match linalg.solve(a, b) {
    Ok(x) => print("x = ${x[0]}, y = ${x[1]}"),   // x = 1, y = 2
    Err(e) => print(e),
}
print(linalg.det(a))                              // -6
print(linalg.format(linalg.matmul(a, linalg.identity(2))))
```

| Area | Functions |
| --- | --- |
| vectors | `vec`, `vzeros`, `vfill`, `vadd`, `vsub`, `vscale`, `axpy`, `dot`, `norm`, `norm1`, `norm_inf`, `vapprox_eq` |
| matrices | `zeros`, `fill`, `identity`, `from_list`, `from_rows`, `diag`, `get`, `with`, `set`, `row`, `col` |
| arithmetic | `add`, `sub`, `scale`, `matmul`, `matvec`, `transpose`, `trace`, `frobenius`, `approx_eq` |
| solving | `lu`, `lu_solve`, `solve`, `det`, `inverse` |

## Backends and `--opt`

linalg runs on every backend. It is fastest under `--opt`, where the
`simd` calls compile to vectorised C. The `--opt` backend loads user
modules directly (it flattens imports internally), so no amalgamation is
needed — the same `import "linalg"` works everywhere:

```
vanta run --opt examples/bench.vt
vanta test --opt linalg_test.vt
```

(`tools/amalgamate.vt` remains available as a general-purpose tool for
producing a single self-contained source file, but it is not required for
any backend.) On an M-series laptop
`examples/bench.vt` reports matmul 256×256 in about 3 ms under `--opt`
(about 10 ms on the VM) and an LU solve of 256×256 in about 5 ms (about
900 ms on the VM).
