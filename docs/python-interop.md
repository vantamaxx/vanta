# Calling Vanta from Python

Vanta libraries (`vanta build --opt --lib`) export a plain C ABI. A
Python extension module wraps that ABI with the CPython C API, so a
Vanta library can be imported and called from Python like any other
extension. The wrapper is generated: inputs are copied across the
boundary, outputs are fresh Python objects, and Vanta throws become
Python exceptions. The one deliberate exception is numeric buffers:
contiguous `float64`/`int64` buffers (NumPy arrays, `array.array`,
`memoryview`) are viewed in place with no copy.

## Building

```
vanta build --opt --lib --python examples/pyext/vmath.vt -o vmath
# equivalent:
vanta pyext examples/pyext/vmath.vt -o vmath
```

Both forms need `python3` (plus `python3-config` when available, else a
sysconfig fallback) and a C compiler (`clang`/`cc`) in `PATH`. NumPy is
*not* needed to build or run the extension; it is used opportunistically
at the Python level.

`-o <module>` is a module name or a path stem (`build/vmath`). The module
name must be a valid Python identifier. The build writes, beside the
module:

- `<module><extension-suffix>` — the importable `.so`/`.pyd`
  (from `python3-config --extension-suffix`, e.g.
  `vmath.cpython-313-darwin.so`);
- `<module>_pyext.c` — the combined generated C plus Python wrapper
  (kept for inspection/debugging; regenerate rather than editing);
- `<module>.h` — the C-ABI header for the same library.

`--debug`/`-g` builds with `-g -O0` instead of `-O3`. Extension builds
are always dynamic (hosted libc, symbols resolved from the host Python
process); `--freestanding` is rejected for `--python`.

Only top-level `fn` declarations are exported, under their Vanta names.
Top-level statements do not run in library mode. Exported functions need
known types — annotate parameters and the return type (inferred
signatures that the code generator cannot export, and generic functions,
fail generation with a clear error; `extern fn` declarations are not
exported).

## Type mapping

| Vanta | Python input | Python output |
|---|---|---|
| `int` | `int` (C `int64_t`; values outside the range raise `OverflowError`) | `int` |
| `float` | `int` or `float` | `float` |
| `bool` | truthy/falsy object | `bool` |
| `string` | `str` (UTF-8) or `bytes` (raw bytes) | `str` (UTF-8, invalid bytes round-trip via `surrogateescape`) |
| `void` (return only) | — | `None` |
| `list<int>` | list/tuple of `int`, or a 1-D int64 buffer | `list[int]` |
| `list<float>` | list/tuple of numbers, or a 1-D float64 buffer | `list[float]` |
| `list<bool>` | sequence (each item tested for truth) | `list[bool]` |
| `list<string>` | sequence of `str`/`bytes` | `list[str]` |
| `array<i64>` | 1-D int64 buffer or sequence of `int` | `array.array('q')` |
| `array<f64>` | 1-D float64 buffer or sequence of numbers | `array.array('d')` |
| `array<u8>` | 1-D uint8 buffer or sequence of ints in `0..255` | `array.array('B')` |
| `struct S { f: T, ... }` | `dict` with field names as keys (any object with matching attributes also works) | `dict` |

Calls are positional-only: keyword arguments and wrong arity raise
`TypeError`. Unsupported types in an exported signature — maps, options,
results, enums, function types, `bigint`/`decimal`, fixed arrays, nested
lists (e.g. `list<list<int>>`), lists of structs, and recursive structs —
are generation-time errors naming the function and parameter.

## NumPy buffer exchange

For `array<f64>`/`array<i64>`/`array<u8>` parameters and for the numeric
`list<float>`/`list<int>` parameters, the wrapper accepts any object
implementing the buffer protocol (NumPy arrays, `array.array`,
`memoryview`, `bytes`-like objects):

- **Contiguous, exact dtype, 1-D** (`float64`, `int64`, `uint8` in PEP 3118
  format): **zero copy**. The Vanta function receives a view over the
  caller's buffer for the duration of the call. Index assignments by the
  Vanta function are visible through the caller's buffer afterwards
  (see `scale_in_place` in `examples/pyext/vmath.vt`). A borrowed view
  must not be grown from Vanta (`push` past its length would reallocate
  memory the caller owns), and must be writable if the function mutates
  it.
- **Non-contiguous, exact dtype, 1-D** (e.g. a strided or reversed NumPy
  view): copied element-wise (stride gather) before the call.
- **Anything else** (a plain Python sequence, or a buffer of a different
  dtype such as `float32`): copied element-wise through the sequence
  protocol with numeric conversion.

Outputs for `array<...>` returns are stdlib `array.array` objects
(`'q'`/`'d'`/`'B'`), which NumPy views without a copy via
`np.asarray(...)`. `list<...>` returns are plain Python lists. The
extension itself has no NumPy build or runtime dependency; the buffer
protocol is the entire contract.

## Ownership and lifetimes

- **Inputs are copied** across the boundary before the Vanta function
  runs, and the copies are freed when the call returns. A Vanta function
  must not retain pointers into its arguments (strings, lists, struct
  fields) beyond the call — for example by storing them in a global.
- **Zero-copy buffers are the exception**: the view is valid only during
  the call, the buffer is released back to Python afterwards, and the
  caller must keep the buffer object alive for the call (the argument
  tuple already does this).
- **Outputs are fresh Python objects** copied out of Vanta memory. The
  underlying Vanta buffers (string arenas, vector storage) are owned by
  the Vanta runtime for the life of the process: callers must not free
  them, and C callers of the `--lib` header must copy before retaining.
  The same rules apply to the C-ABI header types (`VStr`, `VVec_*`,
  `S_*`): every value crossing the boundary is a borrowed view.

## Errors

A Vanta `throw` or runtime error (index out of range, division by zero,
length mismatch, …) is raised as a Python `RuntimeError` carrying the
Vanta message; it does not terminate the interpreter. Wrapper-side
problems (wrong argument count, keywords, wrong types) raise
`TypeError`/`OverflowError` as usual.

## Limitations

- Single-phase module initialization: the module is not
  subinterpreter-safe, and Vanta runtime state is process-global.
- Calls run under the GIL, so long-running Vanta calls block other
  Python threads; calls from multiple Python threads are serialized.
- Recursion depth is bounded by the host thread's C stack (the
  compiled-program deep-stack thread used by `main` does not apply to
  library calls).
- The module must be imported with the same Python major/minor ABI it
  was built for (the extension suffix encodes it); rebuild with the
  target interpreter's `python3-config` for a different one.

## Example

[`examples/pyext`](../examples/pyext) contains a small library
(`vmath.vt`: dot products over `list<float>` and `array<f64>`, a string
transform, struct round-trips) and a Python driver (`driver.py`)
asserting scalar, struct, and — when NumPy is present — buffer behavior,
including zero-copy mutation visibility. Run it with:

```
vanta build --opt --lib --python examples/pyext/vmath.vt -o /tmp/vmath-build/vmath
python3 examples/pyext/driver.py /tmp/vmath-build
```
