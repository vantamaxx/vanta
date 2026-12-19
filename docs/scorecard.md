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

## Run of 2026-12-19 (Apple M5, macOS, median of 3 after a warm-up)

Each cell shows wall time and peak RSS. Bold marks the fastest.

| workload (home turf) | Vanta --opt | Vanta VM | C (clang -O3) | C++ (clang++ -O3) | Rust (-O) | Python | Ruby (YJIT) | R |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Sieve of Eratosthenes, n=50000000 (C) | 178 ms · 51 MB | 9.30 s · 3328 MB | **119 ms** · 49 MB | 153 ms · 8 MB | 126 ms · 50 MB | 243 ms · 151 MB | 2.76 s · 399 MB | 672 ms · 973 MB |
| Generate + sort 5000000 ints (C++) | **37 ms** · 80 MB | 5.25 s · 317 MB | 371 ms · 40 MB | 99 ms · 40 MB | 68 ms · 40 MB | 1.58 s · 251 MB | 556 ms · 114 MB | 495 ms · 236 MB |
| Mandelbrot 1024x640, 200 iters (Rust) | 60 ms · 2 MB | 4.36 s · 14 MB | **52 ms** · 2 MB | 59 ms · 2 MB | 61 ms · 2 MB | 1.89 s · 9 MB | 882 ms · 18 MB | 753 ms · 256 MB |
| Word frequencies, 5000000 words (Python / Ruby) | 104 ms · 43 MB | 1.22 s · 120 MB | **71 ms** · 36 MB | 196 ms · 132 MB | 82 ms · 37 MB | 344 ms · 403 MB | 555 ms · 311 MB | 578 ms · 408 MB |
| Mean, sd, OLS slope over a 1000000-row CSV (R) | 50 ms · 100 MB | 591 ms · 287 MB | 85 ms · 17 MB | 54 ms · 32 MB | **28 ms** · 39 MB | 372 ms · 104 MB | 330 ms · 110 MB | 419 ms · 198 MB |

Source lines (non-blank, non-comment):

| workload | Vanta | C | C++ | Rust | Python | Ruby | R |
|---|---:|---:|---:|---:|---:|---:|---:|
| sieve | 19 | 17 | 14 | 18 | 10 | 15 | 7 |
| sort | 9 | 16 | 13 | 11 | 9 | 9 | 10 |
| mandel | 22 | 22 | 20 | 22 | 15 | 16 | 17 |
| wordfreq | 21 | 62 | 26 | 14 | 6 | 4 | 8 |
| stats | 28 | 26 | 29 | 23 | 15 | 20 | 5 |

## What it says

- **Vanta `--opt` beats Python, Ruby and R on every row.** That includes
  R and Python on their own turf: statistics in 50 ms against R's 419 ms,
  and word counting in 104 ms against Python's 344 ms.
- **Against C, C++ and Rust, `--opt` ranges from fastest to 1.8× slower.**
  - Fastest at sorting: radix sort for `list<int>`, 1.8× ahead of Rust.
  - Within 15% of the fastest on Mandelbrot.
  - 1.3–1.5× slower on the sieve and word counting.
  - 1.8× slower than Rust on CSV statistics.

  Every integer operation and index is still checked; none of the C,
  C++ or Rust programs check overflow.
- **The VM is far behind.** The VM is what `vanta run` uses by default, and
  it is the slowest column here, behind Ruby. On the sieve it took 9.3 s
  and 3.3 GB, because every list element is a boxed value. Use `vanta build`
  (which tries `--opt` first) for anything performance-sensitive.
- **Vanta is not the most concise.** Python, Ruby and R need fewer lines on
  the text and statistics workloads, mostly because of `Counter`, `table` and
  `lm`. Vanta's line counts sit with C and Rust.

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
