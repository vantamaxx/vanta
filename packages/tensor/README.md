# tensor

Small dense tensors over native `array<f64>` buffers: a shape plus one
flat row-major buffer, with construction, indexing, reshape, elementwise
ops and small `dot` / `matvec` / `matmul` kernels. Shape mismatches throw
with both shapes named. For large dense linear algebra (LU, solve,
inverse) use the `linalg` package instead.

```
vanta get tensor
```

## Usage

```vanta
import "tensor"

let m = tensor.from_rows([[1.0, 2.0], [3.0, 4.0]])
let x = tensor.vec([1.0, 1.0])
print(tensor.to_list(tensor.matvec(m, x)))    // [3.0, 7.0]
print(tensor.get(m, [1, 0]))                  // 3.0
print(tensor.to_list(tensor.matmul(m, m)))    // [7.0, 10.0, 15.0, 22.0]
```

| Area | Functions |
| --- | --- |
| construction | `from_list(shape, xs)`, `vec(xs)`, `from_rows(rows)`, `zeros(shape)`, `ones(shape)`, `fill(shape, x)` |
| inspection | `size(t)`, `rank(t)`, `to_list(t)`, `format(t)`, `sum_all(t)` |
| indexing | `get(t, idxs)`, `with(t, idxs, v)`, `reshape(t, shape)` |
| ops | `add`, `sub`, `scale`, `dot` (1-D), `matvec`, `matmul`, `transpose` |
