# science

Dense numerical linear algebra over `array<f64>`: vectors are plain
`array<f64>` values, matrices are row-major `Matrix` structs (the same
conventions as `linalg`). Beyond `linalg`'s LU/solve/det/inverse it
adds Householder QR, least squares (normal equations and QR), Jacobi
eigenvalues for symmetric matrices, and a power-iteration
top-singular-pair routine. Pure Vanta: runs on every backend.

```
vanta get science
```

## Usage

```vanta
import "science"

let a = science.from_rows([[2.0, 1.0], [1.0, 3.0]])
print(science.solve(a, science.vec([5.0, 8.0])).unwrap())   // [1.4, 2.2]
let eig = science.eig_sym(science.from_rows([[2.0, 1.0], [1.0, 2.0]]))
print(eig.values)                                           // [3, 1]
```

| Area | Functions |
| --- | --- |
| vectors | `vec`, `vzeros`, `vfill`, `dot`, `norm`, `vsub`, `vapprox_eq` |
| matrices | `zeros`, `identity`, `from_list`, `from_rows`, `diag`, `get`, `with`, `row`, `col`, `transpose`, `matmul`, `matvec`, `frobenius`, `approx_eq`, `format` |
| LU solving | `lu`, `lu_solve`, `solve`, `det`, `inverse` (partial pivoting; singular → `Err`, pivot tol `1e-12 * (1 + max\|a\|)`) |
| least squares | `lstsq` (normal equations), `lstsq_ridge(a, b, lambda)`, `qr_solve` (exact for square systems, least-squares for `m > n`) |
| QR | `qr(a) -> QRFact{q, r, singular}` (Householder, `m >= n`) |
| eigen (symmetric) | `eig_sym(a) -> SymEig{values, vectors}` (Jacobi, values descending), `eigvals_sym(a)` |
| SVD-lite | `top_singular_pair(a, max_iter, tol) -> TopSingular{sigma, u, v}` (power iteration on `A^T A`, largest pair only) |

## Relationship to `linalg` and `blas`

- `linalg` provides the basic dense ops and LU solve/det/inverse;
  `science` mirrors those conventions (standalone, so no cross-package
  import) and adds the algorithms above. For basic solves either
  package works; use `science` when you need QR/least-squares/eigen.
- `blas` wraps system CBLAS kernels (`--opt` + Accelerate/libblas
  only). `science` does not call it — BLAS has no QR/eigen/SVD
  solvers, and `science` must run on all backends — but the two
  compose: use `blas`/`simd` kernels for hot matmul/dot work and
  `science` for factorisations on small-to-medium dense problems.

## Limits (honest)

- **Dense only**, O(n^3) factorisations. No sparse storage, no
  iterative solvers (there is no sparse/iterative eigensolver), no
  generalised or non-symmetric eigenproblem (Jacobi is symmetric-only
  and throws on asymmetry beyond 1e-9 relative tolerance).
- **SVD-lite means lite**: `top_singular_pair` returns only the
  largest singular value/pair by power iteration. There is no full
  SVD, no rank-revealing factorisation, and convergence is slow when
  the top two singular values are close. The name says so.
- `lstsq` uses the **normal equations**, which square the condition
  number; prefer `qr_solve` for ill-conditioned least squares.
  `lstsq_ridge` adds `lambda*I` for regularisation.
- Everything assumes modest dense sizes that fit comfortably in
  memory; there are no blocking, threading, or out-of-core paths.
