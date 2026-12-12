# mltrain

Tiny neural-net training in pure Vanta: dense MLPs with manual
backpropagation, SGD/Adam optimizers, and seeded dataset helpers.
CPU only — there is no autodiff package in this tree, so gradients
are the MLP chain rule worked out by hand, and there is no GPU path
(the VM's `simd.gpu_available()` is false everywhere). This is for
small models (hundreds of rows, a handful of layers); for large
dense linear algebra use `linalg`, and to run a *trained* ONNX
model use the `onnx` package.

```
vanta get mltrain
```

## Usage

```vanta
import "mltrain"

let net = mltrain.new_net([2, 4, 1], "tanh", "sigmoid", 42)
let ds = mltrain.xor_dataset()
let res = mltrain.train_adam(net, ds.x, ds.y, 300, 4, 0.05, 7)
print(mltrain.forward(res.net, [0.0, 1.0]))     // ~[0.99]
print(res.losses[len(res.losses) - 1])          // ~0.00017
```

Data is rows of floats (`list<list<float>>`). Convert to/from the
`tensor` package with `tensor.from_rows(rows)` / `tensor.to_list(t)`.

| Area | Functions |
| --- | --- |
| construction | `new_net(sizes, hidden, output, seed)` (Glorot-uniform), `net_from_weights(sizes, weights, biases, hidden, output)` |
| forward | `forward(net, x)`, `predict(net, xs)`, `predict_class(net, x)`, `activate(name, z)`, `softmax(xs)` |
| metrics | `loss(net, xs, ys)` (mean 0.5·Σ²), `accuracy(net, xs, labels)` |
| training | `train(net, xs, ys, epochs, batch, lr, "sgd"/"adam", seed)`, `train_sgd`, `train_adam` → `TrainResult{net, losses}` |
| datasets | `dataset(x, y)`, `dataset_from_labels(x, labels, k)`, `one_hot(label, k)`, `xor_dataset()`, `linear_dataset(n, seed)`, `iris_lite_dataset(seed)` |
| splitting | `shuffle_indices(n, seed)`, `batch_indices(n, batch, seed)`, `split_indices(n, test_fraction, seed)` |

Activations: `relu`, `tanh`, `sigmoid`, `identity`/`linear` for any
layer; `softmax` for the output layer (trained with the exact
softmax/MSE Jacobian). Loss is mean over samples of
0.5·Σ(pred−y)² for every output activation. Adam uses β1=0.9,
β2=0.999, ε=1e-8. The caller's net is never mutated by `train`.

## Determinism

All randomness is a Park-Miller generator over a plain int state —
`new_net` seeds the init, `train`'s seed drives per-epoch shuffles.
The stdlib `random` module is deliberately not used (its seeding is
not something this package wants to depend on), so results are
bit-reproducible across the VM, interpreter and native backends.

## Datasets, honestly

- `xor_dataset()` — the 4-row XOR problem.
- `linear_dataset(n, seed)` — synthetic regression data with
  y = 2·x0 − 3·x1 + 1, x uniform in [−1, 1]². Fit it with a
  `[2, 1]` identity net and check weight recovery.
- `iris_lite_dataset(seed)` — **not** the real Iris dataset. 30
  synthetic rows (10/class) with Iris-shaped features/units
  generated around the well-known per-species means with small
  seeded jitter. Fine for smoke-testing a classifier; accuracy on
  it says nothing about real Iris.

## Tests / demo

`vanta test packages/mltrain` trains XOR (final loss < 0.01,
predictions within 0.1), the linear fit (recovered weights within
0.1 of [2, −3], bias within 0.1 of 1), and iris-lite
(accuracy ≥ 0.9), plus a finite-difference check that one SGD step
moves every parameter by −lr·∂loss/∂param. `examples/demo.vt`
runs all three end to end.
