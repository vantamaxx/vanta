# Python cheat sheet (AgentBench docs bundle)

Entrypoint: `solution.py`, run with `python3 solution.py [args...]`.
Print with `print(x)` (adds a trailing newline).

## Core syntax

```python
import sys
args = sys.argv[1:]            # list[str] of command-line arguments
x = 1                          # int (arbitrary precision)
y = 2.5                        # float
name = "world"
print(f"hello {name}, sum={a + b}")   # f-strings
total = sum(int(a) for a in args)     # generators/comprehensions
evens = [x * x for x in range(10) if x % 2 == 0]
```

- Arithmetic: `+ - * /` (`/` always float) `//` floor division, `%` modulo
  (sign of divisor), `**` power. For truncation toward zero use
  `int(a / b)` with care, or `abs(a) // abs(b)` with a sign fix.
- Booleans print as `True`/`False` in Python — tasks require lowercase
  `true`/`false`: print `str(ok).lower()`.
- `if`/`elif`/`else`, `for i in range(n)`, `for x in xs`, `for i, x in enumerate(xs)`,
  `for k, v in m.items()`, `while cond:`. Functions with `def`; no return
  type annotations needed.
- `None`, `True`, `False`. Truthiness: empty containers/0/"" are falsy.

## Data

- Lists: `[1, 2, 3]`, `xs[i]` (negative from end), `xs.append(v)`,
  `xs.pop()`, `xs[i:j]`, `xs.index(v)`, `v in xs`, `xs.sort()` (in place),
  `sorted(xs)`, `reversed(xs)`, `len(xs)`, `sum(xs)`, `max(xs)`, `min(xs)`.
- Dicts: `{"a": 1}`, `m[k] = v`, `m.get(k)` (None if absent), `k in m`,
  `m.keys()`, `m.values()`, `m.items()`, `del m[k]`, `sorted(m)`.
- Sets: `{1, 2, 2}`, `s.add(x)`, `x in s`, `len(s)`, iterate directly.
- Strings: `"abc"[0]`, `len(s)`, `s.upper()`, `s.lower()`, `s.strip()`,
  `s.split(",")`, `",".join(xs)`, `needle in s`, `s.startswith(p)`,
  `s.endswith(p)`, `s.replace(a, b)`, `s[::-1]` reverses characters,
  `"  x ".strip()`. `chr(code)` / `ord(ch)` exist for ASCII codes.
- `collections.Counter` for histograms; `dict.fromkeys(xs)` for ordered dedup.

## Files & stdlib (typical for these tasks)

- Text file: `open("input.txt").read().splitlines()` gives lines without
  trailing-newline artifacts; `open("output.txt", "w").write(content)`.
- `csv` module: `csv.reader(open("input.txt"))` yields field lists.
- `math`: `math.sqrt`, `math.floor`, `math.ceil`, `math.gcd`, `math.pi`.
- `json`: `json.loads(text)`, `json.dumps(value)`.
- `sys.argv`, `sys.exit(n)`.

## Pitfalls seen in practice

- `print(True)` outputs `True`, not `true` — convert explicitly.
- Integer division: `/` yields float; use `//` only when floor semantics
  are wanted (negative operands differ from truncation).
- Iterating a dict's `sorted(m)` keys vs insertion order — sort explicitly
  when the spec requires sorted output.
- Reading lines: a final trailing newline does not create an extra empty
  line with `splitlines()`; an all-newline file yields empty strings.
