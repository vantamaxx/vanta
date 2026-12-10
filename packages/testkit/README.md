# testkit

Richer assertions for `vanta test`: deep equality with a path-by-path diff
for lists, maps, sets, tuples and structs; approximate float comparison
(absolute, relative, and element-wise for lists); a table-driven test
helper that reports every failing case; and helpers that expect a function
to throw.

```
vanta get testkit
```

## Usage

```vanta
import "testkit"

fn divide(a: int, b: int) -> int {
    if b == 0 {
        throw "division by zero"
    }
    return a / b
}

fn test_examples() {
    testkit.eq({"a": [1, 2], "b": "x"}, {"a": [1, 2], "b": "x"})
    testkit.approx(0.1 + 0.2, 0.3, 1e-12)
    testkit.approx_list([1.0, 2.0000001], [1.0, 2.0], 1e-6)
    testkit.expect_error_contains(fn() -> void { divide(1, int("0")) }, "division by zero")
    testkit.table([(6, 3, 2), (9, 3, 3)], fn(c: (int, int, int)) -> void {
        testkit.eq(divide(c.0, c.1), c.2)
    })
}
```

A failing `testkit.eq([1, 2, 3], [1, 5])` reports:

```
testkit.eq: values differ
  [1]: got 2, want 5
  [2]: unexpected element 3
```

Every helper throws on failure, which `vanta test` reports with the message
and a stack trace, just like `assert`. Struct diffs are field by field on
the interpreter and VM; the native backend reports the whole value.

| Function | Meaning |
| --- | --- |
| `eq(got, want)`, `ne(a, b)`, `diff(got, want)` | deep equality; `diff` returns the difference lines |
| `approx(got, want, tol)`, `approx_rel(got, want, rel)`, `approx_list(got, want, tol)`, `is_close(a, b, tol)` | float tolerance |
| `expect_error(f)`, `expect_error_contains(f, part)` | `f` must throw; returns the message |
| `table(cases, check)` | run `check` on every case, then fail once listing each failing case |
| `check(cond, msg)`, `contains(s, part)` | small conveniences |
