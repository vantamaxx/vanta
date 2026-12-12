# autodiff

Self-contained reverse-mode automatic differentiation over small
dense `f64` tensors: build a tape (`Graph`) of leaves and ops, call
`backward` on a scalar loss, read per-node gradients. It duplicates
its own tiny tensor type instead of importing `ndarray`/`tensor` —
like `science` vis-à-vis `linalg`, packages here never import each
other, so this file stands alone. Pure Vanta over `array<f64>`:
runs on every backend.

```
vanta get autodiff
```

## Usage

```vanta
import "autodiff"

let mut g = autodiff.new_graph()
let x = autodiff.leaf_list(&mut g, [1.5, -0.5])
let y = autodiff.leaf_list(&mut g, [0.3, 1.2])
let f = autodiff.mean(&mut g, autodiff.mul(&mut g, x, y))
autodiff.backward(&mut g, f)
print(autodiff.to_list(autodiff.grad(&mut g, x)))   // [0.15, 0.6]
print(autodiff.to_list(autodiff.grad(&mut g, y)))   // [0.75, -0.25]
```

Ops return node ids (`int`); `value(g, id)` and `grad(g, id)` read a
node back as a `Tensor{shape, data}`. `backward(g, out)` seeds the
output gradient with ones — exact for scalar losses from `mean` /
`sum_all`, and a vector-Jacobian product for any other output — then
walks the tape in reverse creation order, accumulating into every
ancestor, so shared subexpressions (e.g. `mul(tanh(v), v)`) collect
gradients from all paths. Each `backward` call zeroes all gradients
and recomputes from scratch, so repeated calls are idempotent;
`zero_grad(g)` clears grads without a sweep. There is no
accumulate-across-steps mode and no second-order gradients.

| Area | Functions |
| --- | --- |
| tensors | `tensor_from_list(shape, xs)`, `tensor_vec(xs)`, `tensor_from_rows(rows)`, `tensor_full(shape, x)`, `tensor_zeros(shape)`, `to_list(t)` |
| graph | `new_graph()`, `node_count(g)`, `value(g, id)`, `grad(g, id)`, `zero_grad(g)`, `backward(g, out)` |
| leaves | `leaf(g, t)`, `leaf_list(g, xs)`, `leaf_rows(g, rows)`, `leaf_scalar(g, x)`, `leaf_zeros(g, shape)` |
| ops | `add`, `sub`, `mul` (broadcasting), `matmul` (2-D), `relu`, `sigmoid`, `tanh`, `mean` (→ scalar), `sum_all` (→ scalar) |

Elementwise ops broadcast with NumPy's trailing-alignment rule and
gradients are summed back down to each operand's shape, so a `[1]`
bias against an `[n, k]` activation works in both directions (the
example fits `y = 2x + 1` this way).

## Limits (honest)

- **Dense, CPU, f64 only, small graphs.** Nodes store full tensors;
  there is no checkpointing, no higher-order derivatives (gradients
  are plain numbers, not traced), no sparse or GPU tensors, and the
  tape grows without bound until the `Graph` is dropped.
- `matmul` is 2-D only (no batched matmul); reductions are only
  `mean`/`sum_all` over **all** elements — no axis reductions inside
  the graph. `relu'(0)` is defined as 0.
- Sigmoid/tanh are computed stably from `exp` (the stdlib has no
  `tanh`); both saturate gracefully for large |x| instead of
  overflowing.
- `backward` uses reverse creation order, correct because operands
  are always created before their results; it is not a topological
  sort, so hand-assembled tapes from raw `emit`-style tricks would
  be on you (there is no public raw-node constructor).
- The `Tensor` type here is deliberately not `ndarray.Array`: moving
  values between the two packages means copying through
  `to_list`/constructors. That duplication is the house style —
  packages stay dependency-free.
