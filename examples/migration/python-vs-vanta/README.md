# Migrating Python → Vanta

Same programs, side by side. The `.vt` files are the ones that run
(and are tested by `TestMigrationExamples` on the VM, interpreter,
native and opt backends); the `.py` files are the originals.

| File | Python idea | Vanta counterpart |
|---|---|---|
| `fib.vt` | recursion + hand-rolled `lru_cache` | `memo fn` declaration; `let mut` list accumulator (deep immutability is checker-enforced) |
| `csv.vt` | `csv.DictReader`, `int()` conversion | core string `split` methods; checked `int(...)` throws catchably on malformed input, never wraps silently |
| `http_client.vt` | `urllib` request building + status handling | struct `Request`, `url.parse`, pure `classify`/`handle` logic over raw response text (no network, so output is identical everywhere) |

Points that differ from Python habits:

- **Ownership / `let mut`:** bindings are immutable by default and
  immutability is deep — `push`, index assignment and field
  assignment through a `let` are compile errors. Declare `let mut`
  for accumulators. Aliased values reject use-after-mutation;
  `copy(x)` detaches shared storage.
- **Options:** there is no `None` ambiguity to guess at — `T?` is
  `T` plus `none`, `m[key]` on a missing key is `none`, and
  `x ?? default`, `o?.field`, `expr?` propagate explicitly.
- **Checked arithmetic:** `int` overflow, division by zero and
  out-of-range conversions throw catchable errors on every backend.
  Use `wrapping_add/sub/mul` only when two's-complement wrap is
  the intent.
- **Collections are values:** `let b = a` has value semantics (the
  checker makes sharing unobservable); `sorted(xs)` returns a new
  list while `xs.sort()` mutates in place.
