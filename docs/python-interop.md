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
Top-level statements run once at import (the same exported `vanta_init`
a C host calls before any other function); a throw there fails the
import. Exported functions need known types — annotations, or types the
code generator can infer unambiguously from call sites. Generic
functions, signatures whose types cannot be inferred uniquely, and
`extern fn` declarations are not exported (generation fails with a
clear error for the first two; add a concrete annotated wrapper for a
generic).

## Type mapping

| Vanta | Python input | Python output |
|---|---|---|
| `int` | `int` (C `int64_t`; values outside the range raise `OverflowError`) | `int` |
| `float` | `int` or `float` | `float` |
| `bool` | truthy/falsy object | `bool` |
| `string` | `str` (UTF-8) or `bytes` (raw bytes) | `str` (UTF-8, invalid bytes round-trip via `surrogateescape`) |
| `void` (return only) | — | `None` |
| `bigint` | `int` or `str` (invalid literals raise `ValueError`) | `int` |
| `decimal` | `int`, `float` (by exact binary value), `str`, or `Decimal` | `decimal.Decimal` |
| `list<T>` | sequence of `T` (numeric lists also accept buffers, below) | `list[T]` |
| `array<i64>` | 1-D int64 buffer or sequence of `int` | `array.array('q')` |
| `array<f64>` | 1-D float64 buffer or sequence of numbers | `array.array('d')` |
| `array<u8>` | 1-D uint8 buffer or sequence of ints in `0..255` | `array.array('B')` |
| `[T; N]` | sequence/buffer of exactly length `N` | `list[T]` |
| `T?` | `None` or a `T` | `T` or `None` |
| `(T1, T2, ...)` | tuple/list of the same length | `tuple` |
| `Result<T, E>` | a `T` (the `Ok` value) | `T`; an `Err` raises `RuntimeError` with the error's text |
| `map<K, V>` | `dict` | `dict` |
| `enum E` | variant name `str` (unit variants), or `(name, payload...)` tuple | same shape echoed back |
| `struct S { f: T, ... }` | `dict` with field names as keys (any object with matching attributes also works) | `dict` |
| `fn(A) -> R` (inputs only) | a Python callable; arguments convert recursively, its exceptions propagate unchanged, and it may call back into this module on the same thread | — (see Limitations) |

All of these nest recursively (`list<list<int>>`, `map<string, Pair>`,
`list<Node>` where `Node` contains `list<Node>`, …). A type that
contains itself *by value* (a struct holding itself directly, even
through options/tuples/results) cannot be laid out in C and is rejected
at generation time; recursion through containers (lists, maps — pointer
indirection) works.

Arguments may be passed positionally and/or by keyword (parameter
names); wrong arity, duplicates, missing, and unexpected keywords raise
`TypeError`.

## NumPy buffer exchange

For `array<f64>`/`array<i64>`/`array<u8>` parameters and for the numeric
`list<float>`/`list<int>` parameters, the wrapper accepts any object
implementing the buffer protocol (NumPy arrays, `array.array`,
`memoryview`, `bytes`-like objects):

- **Contiguous, exact dtype, 1-D** (`float64`, `int64`, `uint8` in PEP 3118
  format): **zero copy**. The Vanta function receives a view over the
  caller's buffer for the duration of the call. Index assignments by the
  Vanta function are visible through the caller's buffer afterwards
  (see `scale_in_place` in `examples/pyext/vmath.vt`). The buffer must
  be writable if the function mutates it.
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
  tuple already does this). The one thing a borrowed view must never do
  is *grow*: the generator statically analyzes each exported function
  (direct `push`/`append`, aliases, struct fields, and transitive calls
  to functions/methods that grow their parameters) and always copies an
  argument it may grow, so growth can never reallocate caller memory.
  Copies that Vanta code does grow are freed correctly at any size (the
  extension builds route generated vector growth through a
  registry-aware realloc). The analysis does not track growth through
  values stashed into containers or closures and retrieved later.
- **Outputs are fresh Python objects** copied out of Vanta memory. The
  underlying Vanta buffers (string arenas, vector storage) are owned by
  the Vanta runtime for the life of the process: callers must not free
  them, and C callers of the `--lib` header must copy before retaining.
  The same rules apply to the C-ABI header types (`VStr`, `VVec_*`,
  `S_*`, and the generated `VOpt_*`/`VTup_*`/`VRes_*`/`VMap_*`/`VFn_*`
  typedefs): every value crossing the boundary is a borrowed view. C
  hosts must call `vanta_init()` once before any other export.

## Errors, threading, and subinterpreters

A Vanta `throw` or runtime error (index out of range, division by zero,
length mismatch, …) is raised as a Python `RuntimeError` carrying the
Vanta message; it does not terminate the interpreter. Wrapper-side
problems raise `TypeError`/`OverflowError`/`ValueError` as usual.
Exceptions raised by Python callbacks passed as `fn` arguments propagate
unchanged (same type and value).

Each call runs on a big-stack worker thread (like a compiled program's
`main`), so recursion depth matches the interpreter, and the GIL is
released while the call executes — other Python threads progress
concurrently with long-running Vanta code. Calls are serialized
process-wide through one lock (the Vanta runtime's arenas and globals
are shared), and callbacks that re-enter this module on the same thread
run inline instead of deadlocking.

The module uses multi-phase initialization (PEP 489): each interpreter
gets its own module object and subinterpreters can import it. Vanta
runtime *state* is still process-global, though: top-level
initialization (`vanta_init`) runs once per process, not per
interpreter, so state such as module-level counters is shared across
interpreters, and concurrent calls from different interpreters are
serialized by the same lock.

## Limitations

- Generic functions are not exported directly (add a concrete annotated
  wrapper); signatures the generator cannot infer uniquely (no call
  sites, or several inferred variants) need explicit annotations.
- Function values can be passed *in* as callbacks but cannot be
  returned to Python, and a callback's own parameters cannot be
  function types.
- `Result` inputs are always the `Ok` value; the `Err` channel exists
  only on outputs, where it raises.
- Types recursive by value (a struct containing itself directly) are
  rejected; recursion through lists/maps works.
- Fibers and channels are not supported in `--lib` builds, hence not in
  extensions either.
- The grow analysis covers direct, aliased, field, and transitive named
  flows; growth that flows through containers or closures is not
  tracked (copied arguments remain memory-safe regardless, via the
  growth-tracking realloc).
- The module must be imported with the same Python major/minor ABI it
  was built for (the extension suffix encodes it); rebuild with the
  target interpreter's `python3-config` for a different one.

## Example

[`examples/pyext`](../examples/pyext) contains a small library
(`vmath.vt`: dot products over `list<float>` and `array<f64>`, string
transforms, struct/enum/option/result/map round-trips, callbacks, deep
recursion, and a top-level counter) and a Python driver (`driver.py`)
asserting scalar, compound, threaded, and — when NumPy is present —
buffer behavior, including zero-copy mutation visibility and copy
semantics for grow-risk arguments. Run it with:

```
vanta build --opt --lib --python examples/pyext/vmath.vt -o /tmp/vmath-build/vmath
python3 examples/pyext/driver.py /tmp/vmath-build
```
