# Python extension example

`vmath.vt` is a small Vanta library (dot products over lists and
`array<f64>`, a string transform, a struct round-trip) built as a
CPython extension module. `driver.py` imports the built module and
asserts its behavior, including NumPy buffer exchange when NumPy is
available.

```
vanta build --opt --lib --python examples/pyext/vmath.vt -o /tmp/vmath-build/vmath
python3 examples/pyext/driver.py /tmp/vmath-build
```

`vanta pyext examples/pyext/vmath.vt -o /tmp/vmath-build/vmath` is the
same build through the dedicated subcommand. Besides the `.so`, the
build writes `vmath_pyext.c` (the combined generated C + Python wrapper)
and `vmath.h` (the C-ABI header) next to the module.

The type mapping, ownership rules, and limitations are documented in
[docs/python-interop.md](../../docs/python-interop.md).
