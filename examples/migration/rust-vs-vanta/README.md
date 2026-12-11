# Migrating Rust → Vanta

Same programs, side by side. The `.vt` files are the ones that run
(and are tested by `TestMigrationExamples` on the VM, interpreter,
native and opt backends); the `.rs` files are the originals.

| File | Rust idea | Vanta counterpart |
|---|---|---|
| `fib.vt` | `checked_add` → `Option`, explicit overflow handling | checked `int` arithmetic everywhere: overflow throws a catchable error on all backends; `wrapping_add` only when wrap is intended |
| `csv.vt` | `HashMap::get` → `Option`, `unwrap_or_else` fallback parse | `scores[name]` is `int?` (`none` if missing — map indexing never throws), `??` supplies the fallback |
| `http_client.vt` | `struct Request`, pure `classify`/`handle` over response text | identical logic over raw text (no network, identical output on every backend); values are passed by value with checker-enforced sharing rules |

Points that differ from Rust habits:

- **Ownership / `let mut`:** lists, maps, sets and structs are
  values with Rust-like mutation discipline instead of lifetimes:
  bindings are immutable (deeply) unless `let mut`, `&T`/`&mut T`
  borrows are checker-enforced, and `copy(x)` makes an independent
  deep copy. No borrow annotations are needed on ordinary values.
- **Options:** `T?` is `T` plus the single value `none` (no
  wrapper type, no nesting). `o.unwrap()` throws catchably
  (`called unwrap on none`); `o ?? d`, `o?.field` and `expr?`
  propagate without panics. Flow narrowing after
  `if x != none` needs no `if let`.
- **Checked arithmetic:** overflow, `x/0`, bad shifts and
  out-of-range `int(float)` conversions are catchable errors on
  every backend — never silent wraps (debug) or UB. Exact
  numerics: `bigint("…")`, `decimal("…")`.
- **Collections:** comprehensions and pipes
  (`xs |> map(f) |> sum()`), `sorted(xs)` (new list) vs
  `xs.sort()` (in place), string slices are rune-based
  (`s[1:3]`, `s[-1]`), and `m["missing"]` is `none`.
