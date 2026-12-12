#!/usr/bin/env python3
"""Generate the tiny ONNX test fixtures in ../testdata/ by hand.

No `onnx` package is needed (and none was available when this was
written): the files are protobuf wire format encoded directly.

Layout used (ONNX proto field numbers):
  ModelProto    1 ir_version, 2 producer_name, 7 graph, 8 opset_import
  GraphProto    1 node, 2 name, 5 initializer, 11 input, 12 output
  NodeProto     1 input, 2 output, 3 name, 4 op_type, 5 attribute
  AttributeProto 1 name, 2 f (fixed32), 3 i (varint), 20 type
  TensorProto   1 dims (packed varint), 2 data_type, 4 float_data
                (wire-2 packed or wire-5 repeated), 8 name, 9 raw_data
  ValueInfoProto 1 name, 2 type {1 tensor_type {1 elem_type, 2 shape}}

Run:  python3 tools/gen_fixtures.py     (from packages/onnx)
It rewrites ../testdata/*.onnx deterministically and prints the
reference outputs the Vanta tests assert against.
"""
import math
import os
import struct

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "..", "testdata")


def varint(n):
    n &= (1 << 64) - 1
    out = bytearray()
    while True:
        b = n & 0x7F
        n >>= 7
        if n:
            out.append(b | 0x80)
        else:
            out.append(b)
            return bytes(out)


def tag(field, wire):
    return varint((field << 3) | wire)


def f_varint(field, value):
    return tag(field, 0) + varint(value)


def f_bytes(field, payload):
    return tag(field, 2) + varint(len(payload)) + payload


def f_str(field, s):
    return f_bytes(field, s.encode("utf-8"))


def f_fixed32(field, x):
    return tag(field, 5) + struct.pack("<f", x)


def packed_varints(field, values):
    payload = b"".join(varint(v) for v in values)
    return f_bytes(field, payload)


def packed_f32(field, values):
    return f_bytes(field, b"".join(struct.pack("<f", v) for v in values))


def tensor_proto(name, dims, data_type, *, raw=None, float_data=(),
                 float_data_packed=False):
    out = packed_varints(1, dims)
    out += f_varint(2, data_type)
    if float_data_packed:
        out += packed_f32(4, list(float_data))
    else:
        for v in float_data:
            out += f_fixed32(4, v)
    out += f_str(8, name)
    if raw is not None:
        out += f_bytes(9, raw)
    return out


def value_info(name, dims):
    shape = b""
    for d in dims:
        shape += f_bytes(1, f_varint(1, d))
    tensor_type = f_varint(1, 1) + f_bytes(2, shape)  # elem_type FLOAT
    return f_str(1, name) + f_bytes(2, f_bytes(1, tensor_type))


def attr_int(name, v):
    # AttributeProto: 1 name, 20 type=INT(2), 3 i
    return f_str(1, name) + f_varint(20, 2) + f_varint(3, v)


def attr_float(name, v):
    # AttributeProto: 1 name, 20 type=FLOAT(1), 2 f
    return f_str(1, name) + f_varint(20, 1) + f_fixed32(2, v)


def node(op, inputs, outputs, name, attrs=()):
    out = b""
    for i in inputs:
        out += f_str(1, i)
    for o in outputs:
        out += f_str(2, o)
    out += f_str(3, name)
    out += f_str(4, op)
    for a in attrs:
        out += f_bytes(5, a)
    return out


def model(graph_name, nodes, initializers, inputs, outputs):
    graph = b""
    for n in nodes:
        graph += f_bytes(1, n)
    graph += f_str(2, graph_name)
    for t in initializers:
        graph += f_bytes(5, t)
    for v in inputs:
        graph += f_bytes(11, v)
    for v in outputs:
        graph += f_bytes(12, v)
    opset = f_str(1, "") + f_varint(2, 13)
    return (f_varint(1, 7)
            + f_str(2, "vanta-onnx-fixtures (hand-encoded)")
            + f_bytes(7, graph)
            + f_bytes(8, opset))


def raw_f32(values):
    return b"".join(struct.pack("<f", v) for v in values)


def raw_i64(values):
    return b"".join(struct.pack("<q", v) for v in values)


def write(name, data):
    os.makedirs(OUT, exist_ok=True)
    path = os.path.join(OUT, name)
    with open(path, "wb") as fh:
        fh.write(data)
    print(f"{name}: {len(data)} bytes")


def f32(x):
    return struct.unpack("<f", struct.pack("<f", x))[0]


def main():
    # ---- tiny_mlp.onnx: Gemm -> Relu -> Gemm(transB=1) -> Softmax
    w1 = tensor_proto("W1", [2, 3], 1, raw=raw_f32([0.5, -1.0, 2.0, 1.5, 0.25, -0.5]))
    b1 = tensor_proto("b1", [3], 1, float_data=[0.25, -0.5, 0.5])
    w2s = tensor_proto("W2s", [2, 3], 1, raw=raw_f32([1.0, -1.0, 0.5, 0.0, 2.0, -0.5]))
    b2 = tensor_proto("b2", [2], 1, raw=raw_f32([0.25, -0.25]))
    nodes = [
        node("Gemm", ["X", "W1", "b1"], ["H"], "gemm1",
             attrs=[attr_float("alpha", 1.0)]),
        node("Relu", ["H"], ["H2"], "relu1"),
        node("Gemm", ["H2", "W2s", "b2"], ["S"], "gemm2",
             attrs=[attr_int("transB", 1)]),
        node("Softmax", ["S"], ["Y"], "softmax1",
             attrs=[attr_int("axis", 1)]),
    ]
    mlp = model("tiny_mlp", nodes, [w1, b1, w2s, b2],
                [value_info("X", [2, 2])], [value_info("Y", [2, 2])])
    write("tiny_mlp.onnx", mlp)

    # Reference: X = [[1, 2], [-1, 0.5]]
    def gemm(a, b, c):
        return [[sum(a[i][k] * b[k][j] for k in range(len(b))) + c[j]
                 for j in range(len(c))] for i in range(len(a))]

    h = gemm([[1.0, 2.0], [-1.0, 0.5]],
             [[f32(0.5), f32(-1.0), f32(2.0)], [f32(1.5), f32(0.25), f32(-0.5)]],
             [0.25, -0.5, 0.5])
    h = [[max(0.0, v) for v in row] for row in h]
    s = gemm(h, [[1.0, 0.0], [-1.0, 2.0], [0.5, -0.5]], [0.25, -0.25])
    y = []
    for row in s:
        m = max(row)
        exps = [math.exp(v - m) for v in row]
        tot = sum(exps)
        y.append([e / tot for e in exps])
    print("tiny_mlp expected Y (X=[[1,2],[-1,0.5]]):", y)

    # ---- tiny_ops.onnx: Flatten -> MatMul -> Add -> Sigmoid -> Reshape([-1])
    w = tensor_proto("W", [4, 2], 1, float_data=[0.5, 0.0, 0.0, 0.5, 0.5, -0.5, -0.5, 1.0],
                     float_data_packed=True)
    bias = tensor_proto("bias", [2], 1, raw=raw_f32([0.5, -1.0]))
    shape_t = tensor_proto("shape_t", [1], 7, raw=raw_i64([-1]))
    nodes = [
        node("Flatten", ["X"], ["F"], "flatten1", attrs=[attr_int("axis", 1)]),
        node("MatMul", ["F", "W"], ["M"], "matmul1"),
        node("Add", ["M", "bias"], ["A"], "add1"),
        node("Sigmoid", ["A"], ["S"], "sigmoid1"),
        node("Reshape", ["S", "shape_t"], ["R"], "reshape1"),
    ]
    ops = model("tiny_ops", nodes, [w, bias, shape_t],
                [value_info("X", [2, 2, 2])], [value_info("R", [4])])
    write("tiny_ops.onnx", ops)

    # Reference: X flat rows [1,2,3,4] and [0,-1,2,1]
    m = [[0.0, 3.5], [0.5, -0.5]]
    flat = [v + b for row in m for v, b in zip(row, [0.5, -1.0])]
    sig = [1.0 / (1.0 + math.exp(-v)) for v in flat]
    print("tiny_ops expected R (X=[[[1,2],[3,4]],[[0,-1],[2,1]]]):", sig)

    # ---- tiny_unknown.onnx: one unsupported op, for the error test
    unk = model("tiny_unknown",
                [node("Bogus", ["X"], ["Y"], "bogus1")],
                [],
                [value_info("X", [1])], [value_info("Y", [1])])
    write("tiny_unknown.onnx", unk)


if __name__ == "__main__":
    main()
