# Vanta cheat sheet (AgentBench docs bundle)

Entrypoint: `solution.vt`, run with `vanta run solution.vt [args...]`.
Print with `print(x)` (one line). `args` is a global `list<string>` of
command-line arguments. Exit 0 by falling off the end; `exit(n)` also exists.

## Core syntax

```vanta
let x = 1                 // immutable binding
let mut y = 2             // mutable binding (required for reassignment/mutation)
const PI = 3.14159
fn fib(n: int) -> int {   // typed or untyped params; annotations optional
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
let inc = fn(x) => x + 1  // lambda
for i in 0..10 { }        // range loop, exclusive; 0..=10 inclusive
for x in xs { }
for (i, x) in enumerate(xs) { }
while cond { }
let grade = if score >= 90 { "A" } else { "pass" }   // if is an expression
print("hello ${name}, sum=${a + b}")                  // interpolation
let evens = [x * x for x in 0..10 if x % 2 == 0]      // comprehension
```

- Arithmetic: `+ - * / % **` integer power is `**` (e.g. `2 ** 10`).
  Int division truncates toward zero (`-7 / 2 == -3`, `-7 % 2 == -1`).
  Floats: write `1.0`, `9.0 / 5.0`. `int(x)`, `float(x)`, `str(x)` convert.
- Comparisons/logic: `== != < <= > >= && || !`. `"k" in map`, `list.contains(v)`.
- Options: `T?`, `some(v)`, `none`, `x ?? d`, `o.is_some()`, `o.unwrap_or(d)`.
- Collections are VALUES: bindings must be `let mut` to mutate in place
  (index writes, `push`, `pop`, `sort`, map writes, `m.delete(k)`).
  `let b = a` shares; once one side is modified in place the other side
  must not be read again — use `copy(x)` for an independent copy when needed.

## Data

- Lists: `[1, 2, 3]`, `xs.len()`, `xs[i]` (negative indices count from the
  end), `xs.push(v)`, `xs.pop()`, `xs.slice(a, b)` (there is no `xs[a..b]`
  range-index syntax), `xs.index(v)` (-1 if absent), `xs.contains(v)`,
  `xs.sort()` / `xs.sorted()` / `sorted(xs)` — all RETURN a new sorted list
  and do NOT mutate the receiver, so write `xs = xs.sorted()`.
  `xs.reverse()` likewise returns a new list. `sum(xs)`, `max(xs)`,
  `min(xs)`, `len(xs)`, iteration, `map`/`filter` methods, pipes `|>`
  (e.g. `[1,2,3] |> map(fn(x) => x + 1) |> sum()`); the receiver binding
  still needs `let mut` for `push`/`pop`/index assignment.
- Maps: `{"a": 1}`, `let mut m: map<string, int> = {}`, `m[k]` (missing key
  yields `none` — check with `k in m` first), `m.get(k)`, `m.keys()`,
  `m.values()`, `m.entries()`, `m.delete(k)`, `for (k, v) in m.entries()`.
- Sets: `set([1, 2, 2])`, `s.contains(x)`, `s.add(x)`, `s.to_list()`.
  NOTE: sets are not directly iterable and `len(set)` is unsupported —
  convert with `to_list()` if you need either.
- Strings: `"abc".len()`, `.chars()` (list of 1-char strings), `"abc"[0]`,
  `.upper()`, `.lower()`, `.trim()`, `.split(",")` (list; `"a\nb".split("\n")`
  keeps a trailing `""` after a final newline — drop it if unwanted),
  `",".join(list)`, `.contains(s)`, `.starts_with(s)`, `.ends_with(s)`,
  `.replace(a, b)`, `.repeat(n)`. Module form: `import "strings"` gives
  `strings.reverse(s)`, `strings.split/join/contains/...`.
  There is NO `ord`/`chr`. For ASCII codes use `import "raw"`:
  `raw.from_string(s)[i]` is the byte value (int); build characters via an
  alphabet string index, e.g. `"abc...z"[code - 97]`.
- Structs/enums: `struct P { x: int, y: int }`, `impl P { fn f(self) {...} }`,
  `enum E { A, B(int) }`, `match e { E.A => 1, E.B(v) => v }` (exhaustive).

## Modules (`import "name"`)

- `io`: `io.read_file(path) -> string` (throws on missing file),
  `io.write_file(path, content)`, `io.readline()`.
- `os`: `os.cwd()`, `os.getenv(k)`, `os.exit` is global `exit(n)`, `os.exists(p)`.
- `math`: `math.sqrt`, `math.floor`, `math.ceil`, `math.round`, `math.abs`,
  `math.max`, `math.min`, `math.sin/cos/tan`, `math.exp`, `math.log`,
  `math.pow` takes (base, exp) at runtime — prefer the `**` operator.
  Constants `math.pi`, `math.e`, `math.tau`.
- `json`: `json.parse(text)`, `json.stringify(value)`.
- `strings`, `array` (`array.f64(xs)` typed arrays), `re` (regex),
  `time`, `random` — rarely needed for these tasks.

## Errors & control

- `try { ... } catch e { ... } finally { ... }`, `throw "msg"`.
- Runtime errors (index out of range, int overflow, `int("x")`) are catchable.
- `defer f()` runs `f` at scope exit.

## Pitfalls seen in practice

- Mutating a `let` (not `let mut`) binding is a compile error.
- `len()` accepts string/list/map/array — not sets.
- Integer `args` need parsing: `[int(a) for a in args]`.
- A function that mutates a by-value list parameter does not change the
  caller's list; results must be returned (or use `&mut` parameters).
- Iterate `for c in some_string` yields 1-char strings, like `.chars()`.
