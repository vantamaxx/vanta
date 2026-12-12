# ndarray

N-d dense `f64` arrays with NumPy-style broadcasting: a shape plus one
flat row-major `array<f64>` buffer, in the `tensor` package's style but
with trailing-dimension broadcasting, N-d indexing, axis reductions,
`-1`-inferring reshape, general transpose/permute and symmetric
per-tensor int8 quantization helpers. Every op returns a fresh array;
inputs never alias outputs. Shape mismatches throw with both shapes
named. Pure Vanta over `array<f64>`: runs on every backend.

```
vanta get ndarray
```

## Usage

```vanta
import "ndarray"

let a = ndarray.from_rows([[1.0, 2.0, 3.0], [4.0, 5.0, 6.0]])
let b = ndarray.vec([10.0, 20.0, 30.0])
print(ndarray.to_rows(ndarray.add(a, b)))     // [[11, 22, 33], [14, 25, 36]]
print(ndarray.to_list(ndarray.sum_axis(a, 1)))   // [6.0, 15.0]
print(ndarray.format(ndarray.matmul(a, ndarray.transpose(a))))
```

| Area | Functions |
| --- | --- |
| construction | `from_list(shape, xs)`, `vec(xs)`, `from_rows(rows)`, `from_blocks(blocks)`, `zeros(shape)`, `ones(shape)`, `full(shape, x)`, `arange(n)`, `arange_step(start, stop, step)`, `identity(n)` |
| inspection | `size(a)`, `rank(a)`, `strides(a)`, `clone(a)`, `to_list(a)`, `to_rows(a)` (2-D), `flatten_array(a)`, `format(a)` |
| indexing | `get(a, idxs)`, `with(a, idxs, v)` (returns a modified copy), `flat_index(a, idxs)` |
| elementwise (broadcasting) | `add`, `sub`, `mul`, `div`, `scale(a, k)`, `add_scalar(a, k)`, `broadcast_to(a, shape)` |
| linear algebra | `dot` (1-D), `matvec`, `matmul` (2-D) |
| reductions (axis dropped) | `sum_all`, `mean_all`, `min_all`, `max_all`, `sum_axis`, `mean_axis`, `min_axis`, `max_axis` (negative axes count from the end) |
| shape ops | `reshape(a, shape)` (one `-1` inferred), `transpose(a)` (2-D), `permute(a, axes)` (N-d) |
| quantization | `quantize(a) -> Quantized{shape, codes, scale}`, `dequantize(q)`, `fake_quant(a)`, `dot_quant(qa, qb)`, `quant_max_error(a)` |

## Quantization

`quantize` is symmetric per-tensor int8: `scale = max|a| / 127`
(`1.0` for an all-zero array), `code = clamp(round(x / scale), -127,
127)` with halves rounded away from zero. `fake_quant` rounds and
dequantizes in one step so tests (and loss curves) see the real
rounding error; `dot_quant` multiplies the integer codes and rescales
once, which agrees with `dot(dequantize(a), dequantize(b))` up to
float round-off. There is no per-channel scaling, no zero-point and
no packed int8 buffer — codes are stored as `array<i64>`.

## Copy semantics

Arrays are values. `with(a, idxs, v)` and `clone(a)` return
independent arrays; mutating a `let mut` clone's buffer never touches
the original. Because `let b = a` shares storage internally, declare
`let mut` (or clone) before assigning through `b.data[i]`.

## Limits (honest)

- **Dense, CPU, f64 only.** No sparse storage, no GPU, no other
  element types (int32/int8 last one inside this process only —
  `Quantized.codes` is `array<i64>` holding values in [-127, 127]).
- `matmul`/`matvec` are plain triple loops over the flat buffer;
  `linalg` and `blas` (under `--opt`) remain the fast paths for hot
  linear algebra. Nothing here is threaded or blocked.
- Broadcasting follows NumPy's trailing-alignment rule exactly,
  including on rank-0 (`[]`) scalars.
- Reductions drop the reduced axis (no `keepdims`); reducing a 1-D
  array along axis 0 yields a scalar of shape `[]`.
- `arange_step` accumulates in `f64`, so long small-step ranges drift
  like any float loop. Sizes are assumed modest: a handful of
  dimensions over buffers that fit comfortably in memory.
