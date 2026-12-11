# eval

A deterministic case runner for functions under test: named
`(input, expected)` cases, exact or float-tolerant comparison, and a
summary with counts plus the first failure. Cases run in list order,
failures are reported in case order, and reports contain no timestamps,
so output is stable enough to assert on or diff.

```
vanta get eval
```

## Usage

```vanta
import "eval"

let cases = [
    eval.case("square", 3, 9),
    eval.case("square-neg", -4, 16),
]
let s = eval.run(cases, fn(x: any) -> any { return int(x) * int(x) })
print(s.report())                    // 2/2 passed (0 failed)
eval.assert_all_pass(s)              // throws with first-failure detail
```

- `eval.run(cases, f)` — exact comparison. With `eval.run_tol(cases, f,
  tol)`, numbers compare within absolute tolerance `tol`, recursively
  inside lists and maps.
- A case whose function throws is recorded as a failure
  (`got == "<threw>"`), not fatal to the run.
- `Summary` fields: `total`, `passed`, `failures` (each `{name,
  expected, got, detail}`); methods `ok()`, `failed()`, `pass_rate()`
  (1.0 for an empty run), `first_failure()`, `report()`.
- `eval.matches(got, want, tol)` and `eval.first_diff("", got, want,
  tol)` expose the comparison itself; diffs name the nested path of the
  first difference.
