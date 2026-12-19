# Scorecard: Vanta against C, C++, Rust, Python, Ruby and R

Each language is measured on a workload from its own home turf, at sizes
where process startup is noise. Every implementation must print the same
answer (the harness checks it). The programs are idiomatic for their
language: vectorized R, `Counter` in Python, `std::sort` in C++,
`sort_unstable` in Rust.

```sh
go run ./src/tools/scorecard -vanta ./vanta -out docs/scorecard-data   # full sizes, ~10 min
go run ./src/tools/scorecard -vanta ./vanta -small                    # smoke test
```

Sources: [src/tools/scorecard/programs](../src/tools/scorecard/programs).
Raw data: [docs/scorecard-data](scorecard-data).

## Run of 2026-12-19, third pass (Apple M5, macOS, median of 3 after a warm-up)

Each cell shows wall time and peak RSS. Bold marks the fastest. This run
follows the `words()`/`tally()` and `--opt` loop changes described below.
The other languages' columns match the earlier passes within host noise:
Python's wordfreq measured 350–449 ms across runs. Raw data:
[scorecard-20261219T202045Z](scorecard-data/scorecard-20261219T202045Z.md)
(second pass: [scorecard-20261219T194232Z](scorecard-data/scorecard-20261219T194232Z.md),
first pass: [scorecard-20261219T103044Z](scorecard-data/scorecard-20261219T103044Z.md)).

| workload (home turf) | Vanta --opt | Vanta VM | C (clang -O3) | C++ (clang++ -O3) | Rust (-O) | Python | Ruby (YJIT) | R |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Sieve of Eratosthenes, n=50000000 (C) | 142 ms · 49 MB | 4.53 s · 3095 MB | **117 ms** · 49 MB | 153 ms · 8 MB | 125 ms · 50 MB | 234 ms · 151 MB | 2.87 s · 399 MB | 676 ms · 973 MB |
| Generate + sort 5000000 ints (C++) | **37 ms** · 80 MB | 888 ms · 330 MB | 356 ms · 40 MB | 98 ms · 40 MB | 68 ms · 40 MB | 1.56 s · 251 MB | 545 ms · 114 MB | 487 ms · 236 MB |
| Mandelbrot 1024x640, 200 iters (Rust) | 61 ms · 2 MB | 1.65 s · 14 MB | **52 ms** · 2 MB | 59 ms · 2 MB | 61 ms · 2 MB | 1.89 s · 9 MB | 883 ms · 18 MB | 751 ms · 256 MB |
| Word frequencies, 5000000 words (Python / Ruby) | 101 ms · 113 MB | 262 ms · 373 MB | **74 ms** · 36 MB | 201 ms · 132 MB | 82 ms · 37 MB | 449 ms · 373 MB | 604 ms · 310 MB | 601 ms · 408 MB |
| Mean, sd, OLS slope over a 1000000-row CSV (R) | 53 ms · 100 MB | 444 ms · 271 MB | 82 ms · 17 MB | 54 ms · 32 MB | **28 ms** · 39 MB | 377 ms · 103 MB | 329 ms · 110 MB | 424 ms · 198 MB |

Source lines (non-blank, non-comment):

| workload | Vanta | C | C++ | Rust | Python | Ruby | R |
|---|---:|---:|---:|---:|---:|---:|---:|
| sieve | 19 | 17 | 14 | 18 | 10 | 15 | 7 |
| sort | 9 | 16 | 13 | 11 | 9 | 9 | 10 |
| mandel | 22 | 22 | 20 | 22 | 15 | 16 | 17 |
| wordfreq | 12 | 62 | 26 | 14 | 6 | 4 | 8 |
| stats | 28 | 26 | 29 | 23 | 15 | 20 | 5 |

## What it says

- **Vanta `--opt` beats Python, Ruby and R on every row.** That includes
  R and Python on their own turf: statistics in 53 ms against R's 424 ms,
  and word counting in 101 ms against Python's 449 ms.
- **Against C, C++ and Rust, `--opt` ranges from fastest to 1.9× slower.**
  - Fastest at sorting: radix sort for `list<int>`, 1.8× ahead of Rust.
  - Within 20% of the fastest on Mandelbrot and the sieve.
  - 1.4× slower than C on word counting.
  - 1.9× slower than Rust on CSV statistics.

  Every integer operation and index is still checked; none of the C,
  C++ or Rust programs check overflow.
- **The VM (what `vanta run` uses by default) now beats CPython on three
  of five rows:** sorting (888 ms against 1.56 s), Mandelbrot (1.65 s
  against 1.89 s) and word counting (262 ms against 449 ms; Ruby 604 ms,
  R 602 ms). It is 1.2× slower than Python on the CSV statistics. It is
  still the slowest column on the sieve: 4.5 s and 3.1 GB, because each
  list element is a 16-byte boxed value that the Go GC must scan. Use
  `vanta build` (which tries `--opt` first) for anything
  performance-sensitive.
- **Conciseness: closer, not ahead.** `text.words().tally()` brought the
  word counter from 21 lines to 12 (Python 6, Ruby 4, Rust 14, C 62).
  Python, Ruby and R still need fewer lines on the text and statistics
  workloads; R's `lm` and vectorized arithmetic are hard to beat there.

## What changed to get here (same date)

On the first run of this harness, `--opt` lost to Rust by these factors:

| workload | ratio |
|---|---:|
| sort | 3.9× |
| stats | 3.4× |
| wordfreq | 2.2× |

Five fixes, all keeping the four backends' output byte-identical (tests in
`optperf_test.go`):

- **Sorting.** `list<int>` sorts by LSD radix. `list<float>` uses a typed
  merge sort with the same order as before, so `-0.0`/`0.0` keep their
  positions. Both replace a comparator called through a function pointer.
- **`float(string)`.** An exact Clinger fast path covers up to 15
  significant digits and powers of ten up to 10^±22. It is correctly
  rounded, and bit-identical to Go's `ParseFloat`.
- **`split` with a one-byte separator.** It scans 8 bytes at a time and
  allocates the result exactly once at its final size. A 2-field CSV line
  used 256 bytes before and 32 bytes now.
- **Loops over a split are freed.** `for w in s.split(sep)` frees the list
  when the loop ends; before, every line's list stayed allocated.
- **Counting maps probe once.** `m[k] = (m[k] ?? d) + e` uses one hash probe
  instead of three, and `m[k] ?? literal` uses one probe instead of two.

Timings on the first run were also inflated by a busy host, so compare
ratios between runs, not milliseconds.

## VM changes (second pass)

The first pass had the VM behind Ruby everywhere and behind Python on all
five rows. Changes, with the VM's time before and after:

| workload | before | after | vs Python |
|---|---:|---:|---|
| sieve | 9.30 s | 4.42 s | slower (Python uses C slice assignment) |
| sort | 5.25 s | 889 ms | 1.7× faster |
| mandel | 4.36 s | 1.67 s | 1.1× faster |
| wordfreq | 1.22 s | 761 ms | 2.2× slower |
| stats | 591 ms | 456 ms | 1.2× slower |

- **Fused instructions.** `a * b`, `x + 1.0` and `expr < local` read their
  operands straight from local slots and the constant pool (`OpBinLL`,
  `OpBinLK`, `OpBinKL`, `OpBinTL`, `OpBinTK`); a loop or `if` comparison
  is fused with its branch (`OpCmpJumpTL`/`TK`). The Mandelbrot inner loop
  went from 33 VM instructions to 18.
- **A separate fast loop.** The main dispatch function is so large that
  Go stored about a dozen values to memory on every instruction. Simple
  instructions now run in a small separate function (`runFast` in
  `compiler/vm_fast.go`) that keeps them in registers. It returns to the
  main loop *before* anything it does not handle, so errors and edge cases
  keep the original code path.
- **`for … in` without allocation.** Each step used to allocate a
  `some(x)` wrapper; `OpIterNextLocal` pushes the element directly.
- **Typed sorts.** `sort()`/`sorted()` on all-int, all-string or all-float
  lists use a typed pdqsort instead of a reflective stable sort. That
  gives the same order, because equal elements in those lists are
  indistinguishable (floats with NaN or `-0.0` keep the stable path).
- **Direct map get/set** for scalar keys.

That work also found a correctness bug, fixed on every backend. Ints were
compared through `float64` in sorting, `==` on lists, `in`, `min` and `max`,
so `9007199254740993 == 9007199254740992` was true and `sort` left such
values out of order. Only `--opt` had been right. The tests are in
`vmperf_test.go`.

## Third pass: `words()` and `tally()`

Python and Ruby won the word counter on brevity and Python won it on VM
speed, because `split()` and `Counter`/`tally` run in C there. Vanta now
has both as built-ins on every backend:

- `s.words()` splits on runs of Unicode whitespace and drops empty pieces
  (Go's `strings.Fields`, Python's `split()`).
- `xs.tally()` counts a `list<int|string|bool>` into `map<T, int>` (Ruby's
  `tally`, Python's `Counter`).

The scorecard program is now:

```vanta
let words = io.read_file(args[0]).words()
let counts = words.tally()
```

followed by the max-by-count loop.

| wordfreq | before | after |
|---|---:|---:|
| VM | 761 ms | 262 ms |
| `--opt` | 104 ms · 43 MB | 101 ms · 113 MB |
| lines | 21 | 12 |

Under `--opt`, `words()` classifies 8 ASCII bytes at a time and walks the
word boundaries with `ctz`. That is 4× faster than a byte loop, which
mispredicts at every boundary. The words list is materialized, so peak
memory rose to 113 MB (5M × 16-byte string slices). The old line-by-line
loop still runs at 43 MB when memory matters more than lines.

`--opt` also got three loop rewrites, measured on the sieve (173 → 142 ms):

- a `push` of a literal over a range becomes one fill;
- `if c { x += 1 }` becomes a branch-free add;
- `..=` loops use a trip count instead of a per-iteration overflow check.

The pass also fixed `vanta fmt`, which printed `for (k, v) in xs` as the
parser's internal desugaring (`for __for_tup_6_1 in xs { let (k, v) = … }`).
