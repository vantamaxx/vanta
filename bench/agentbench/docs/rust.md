# Rust cheat sheet (AgentBench docs bundle)

Entrypoint: `solution.rs`, compiled by the harness with
`rustc -O -o solution_bin solution.rs` (single file, std only — no Cargo,
no external crates) and then executed. Print with `println!`.

## Core syntax

```rust
use std::env;
use std::collections::HashMap;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut total: i64 = 0;
    for a in &args { total += a.parse::<i64>().unwrap(); }
    println!("{}", total);
}
```

- Bindings: `let x = 1;` immutable; `let mut y = 2;` mutable (required to
  reassign or mutate). Shadowing with `let` again is allowed.
- Arithmetic: `+ - * / %`; integer `/` truncates toward zero. `i64` for
  integers, `f64` for floats (`2.5`, `9.0 / 5.0`). Cast with `as`.
  `x.pow(n as u32)`, `x.abs()`, `f.sqrt()`, `f.floor()`, `std::f64::consts::PI`.
- Control: `if cond { } else if { } else { }`, `for i in 0..n { }`
  (exclusive; `0..=n` inclusive), `for x in &xs { }`, `while cond { }`,
  `loop { }` with `break`. `match` expressions.
- Booleans print as `true`/`false` with `{}` — exactly as required.
- String interpolation: `format!("{} and {}", a, b)` or `println!("x={}", x)`.
- Functions: `fn gcd(mut a: i64, mut b: i64) -> i64 { ... }`.

## Data

- Vectors: `vec![1, 2, 3]`, `xs.len()`, `xs[i]`, `xs.push(v)`, `xs.pop()`
  (Option), `xs.sort()`, `xs.sort_by(|a, b| b.cmp(a))` for descending,
  `xs.contains(&v)`, `xs.iter().sum::<i64>()`, slicing `&xs[1..]`.
- HashMap: `HashMap::new()`, `map.insert(k, v)`, `map.get(&k)` (Option),
  `map.contains_key(&k)`, `map.remove(&k)`. Collect keys into a Vec and
  `sort()` them when sorted output is required.
- HashSet: `HashSet::new()`, `insert`, `contains`, `remove`, iterate directly.
- Strings: `s.to_uppercase()`, `s.to_lowercase()`, `s.trim()`,
  `s.split(',').collect::<Vec<_>>()`, `parts.join(" ")`,
  `s.contains(needle)`, `s.starts_with(p)`, `s.ends_with(p)`,
  `s.replace(a, b)`, `s.chars()` iterator, `s.chars().rev().collect::<String>()`.
  ASCII codes: `ch as i32` / `char::from_u32(code).unwrap()`; `char::is_ascii_lowercase()`.
  `parse::<i64>()` / `parse::<f64>()` return Result — `.unwrap()` on
  spec-guaranteed numeric input is fine.
- `env::args().skip(1)` for arguments; whole args are `String`s.

## Files & stdlib (typical for these tasks)

- Text file: `std::fs::read_to_string("input.txt").unwrap()`, then
  `.lines()` iterator (no trailing empty line artifact).
  Write: `std::fs::write("output.txt", content).unwrap()`.
- CSV: no csv crate (std only) — split lines on `,` manually.
- `std::collections::{HashMap, HashSet, BTreeMap, VecDeque}` —
  `BTreeMap` iterates in sorted key order; `VecDeque` is a queue
  (`push_back`/`pop_front`).

## Pitfalls seen in practice

- Immutable by default: loops that reassign need `let mut`.
- Borrowing: iterating `&xs` while mutating `xs` fails to compile —
  collect results into a new Vec, or index by position.
- Integer overflow panics in debug but the harness compiles `-O`
  (wraps silently in release arithmetic for plain ops) — inputs for
  these tasks are sized to fit `i64` regardless.
- `println!` with no trailing content is fine; empty output means
  printing nothing at all (guard empty cases explicitly).
