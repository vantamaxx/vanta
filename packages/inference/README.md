# inference (extension point — no package code)

There is deliberately **no `import "inference"` module** in this
directory, and this README is the whole package. A fake inference API
that silently returns canned numbers would be worse than none: agent
and application code built on it would believe it ran a model when it
did not. The supported route to model inference from Vanta today is
the Python extension interop (`--python`), where a real Python
runtime — with NumPy, a transformer/ONNX/PyTorch stack, or an HTTP
client of your choice — does the inference and Vanta supplies the
typed glue around it.

Full details: [docs/python-interop.md](../../docs/python-interop.md).
The verified example lives at `examples/pyext/` in the repository
(`vmath.vt` + `driver.py`).

## The extension point

```sh
# Build a Vanta library as a CPython extension module:
vanta build --opt --lib --python path/to/infer.vt -o infer
# equivalent:
vanta pyext path/to/infer.vt -o infer
```

This needs `python3` (plus `python3-config` when available) and a C
compiler. It writes an importable module (`infer<extension-suffix>`),
the generated wrapper C, and the C-ABI header. Only top-level `fn`
declarations are exported, under their Vanta names; exported
signatures need known types (annotate, or let the generator infer
them unambiguously — generics and `extern fn` are not exported).

From Python, the module is used like any extension:

```python
import infer          # the built extension
import numpy as np    # optional at build time; used opportunistically

scores = infer.score_embeddings(np.array(weights, dtype=np.float64))
```

Relevant conversion facts from the interop layer (see the doc for the
full table):

- Contiguous `float64`/`int64` buffers (NumPy arrays, `array.array`,
  `memoryview`) are viewed **in place with no copy** across the
  boundary — this is the path embedding vectors and logits take.
- `array<f64>` maps to a 1-D float64 buffer on the Python side;
  `list<T>`, maps, structs and enums convert recursively.
- Vanta `throw`s become Python exceptions; `Result<T, E>` `Err`
  values raise `RuntimeError` with the error text.
- NumPy is not needed to build or run the extension.

## Suggested shape for inference glue

Keep the Vanta side thin and typed, and the Python side responsible
for the model:

1. Vanta `.vt` exports small annotated functions
   (e.g. `topk(scores: array<f64>, k: int) -> array<i64>`) that call
   back into Python callables passed as `fn` arguments, or are called
   by Python drivers that own the model.
2. Python loads the model (torch/onnxruntime/transformers/…), runs it,
   and passes buffers in; Vanta post-processing (the `vector` and
   `tensor` packages in this repository cover cosine/top-k and small
   dense ops) runs on the same buffers without copies.
3. For hosted APIs instead of local models, use the `llm` package
   (OpenAI-compatible chat completions over stdlib http) rather than
   shelling out to Python.

## What would change this

A native `inference` package would need a real, versioned binding to
an inference runtime (ONNX Runtime C API via `--opt` FFI is the
obvious candidate) with its own build/link story — that is a
compiler/FFI feature decision, not a `.vt` library. Until that exists,
this directory stays documentation-only on purpose, and it is **not**
listed in `packages/index.json` (there is no `inference.vt` to vendor).
