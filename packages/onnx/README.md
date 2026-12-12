# onnx

A minimal ONNX reader/executor in pure Vanta: generic protobuf
wire-format parsing, TensorProto decoding, and execution of small
MLP-shaped graphs on `list<float>` tensors. This is **not** ONNX
Runtime — it implements a documented op subset and throws on
anything outside it rather than guessing.

```
vanta get onnx
```

## Usage

```vanta
import "onnx"

let m = onnx.load("model.onnx")                    // or onnx.parse_bytes(bytes)
let y = onnx.run(m, "X", onnx.from_rows([[1.0, 2.0], [-1.0, 0.5]]))
print(y.shape, y.data)
let y2 = onnx.run_with(m, {"X": onnx.vec([1.0, 2.0])})   // multi-input graphs
```

| Function | Notes |
| --- | --- |
| `load(path)` / `parse_bytes(bytes)` | bytes are `list<int>` 0..255; `load` reads the file as binary |
| `run(m, name, t)` / `run_with(m, inputs)` | returns the first declared graph output |
| `tensor(shape, data)`, `from_rows(rows)`, `vec(xs)` | `TensorVal{shape, data, idata}` constructors |
| `supported_ops()` | the executable op list below |
| `element_count(shape)` | product of dims (1 for `[]`) |

`Model` exposes `ir_version`, `producer`, `graph_name`, `nodes`
(`Node{op, name, inputs, outputs, iattrs, fattrs, ilists, flists}`),
`initializers` (name → `TensorVal`), `inputs`, `outputs`.

## Coverage — exactly this, no more

- **Protobuf**: wire types 0 (varint), 1 (fixed64), 2
  (length-delimited), 5 (fixed32), scanned generically; groups
  (3/4) and invalid wires throw.
- **Tensor data_types**: FLOAT(1), UINT8(2), INT8(3), UINT16(4),
  INT16(5), INT32(6), INT64(7), BOOL(9), FLOAT16(10), DOUBLE(11),
  UINT32(12), UINT64(13) — from `raw_data` or the repeated
  `*_data` fields, packed or unpacked. Integer tensors also carry
  exact values in `idata`. String tensors and external-data
  tensors throw.
- **Ops**: `Gemm` (transA/transB, alpha/beta, [N] or [M,N] bias),
  `MatMul` (2-D plus 1-D promotions; no batched matmul), `Add`
  (same-shape plus rank≤2 broadcasting), `Relu`, `Sigmoid`,
  `Softmax` (1-D/2-D, `axis` attr), `Reshape` (shape tensor input,
  `0` copy and `-1` inference), `Flatten` (`axis` attr).
- **Not supported** (throw `onnx: unsupported op "..."`): Conv,
  attention, LayerNorm, Gather, control flow, sequences, custom
  ops, opset domains other than the default, dynamic/unknown
  shapes beyond what Reshape/Flatten compute from the input.

Execution is plain f64 loops on the CPU. Expect tiny MLPs and
fixtures, not production models.

## Test fixtures

`testdata/*.onnx` are hand-encoded protobuf — the `onnx` Python
package was not available (and is not needed). `tools/gen_fixtures.py`
(stdlib `struct` only) writes them deterministically and prints the
reference outputs the tests assert:

```
python3 packages/onnx/tools/gen_fixtures.py
```

Layout per fixture (ONNX proto field numbers): ModelProto
1/2/7/8, GraphProto 1/2/5/11/12, NodeProto 1/2/3/4/5,
AttributeProto 1/2/3/20, TensorProto 1/2/4/8/9, ValueInfoProto
1/2. `tiny_mlp.onnx` = Gemm(alpha attr, raw float32 weights,
unpacked float_data bias) → Relu → Gemm(transB=1) → Softmax;
`tiny_ops.onnx` = Flatten → MatMul (packed float_data) → Add →
Sigmoid → Reshape(raw int64 shape [-1]); `tiny_unknown.onnx`
holds one `Bogus` node for the unsupported-op test.

Run the tests with `vanta test packages/onnx` (repo root) or
`vanta test .` (inside this directory). `examples/demo.vt` runs
tiny_mlp end to end.
