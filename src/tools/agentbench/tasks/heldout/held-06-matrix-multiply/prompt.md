# Matrix multiplication

Task `held-06-matrix-multiply` · category `numerical-kernels` · difficulty `hard`

## Specification

Read `input.txt`: first line `r1 c1`, then r1 lines of matrix A (c1 space-separated integers per line), then line `r2 c2`, then r2 lines of matrix B (c2 == r1's partner: c1 == r2). Print the product A*B, one row per line, values space-joined.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
2 3
1 2 3
4 5 6
3 2
7 8
9 10
11 12
Expected stdout:
58 64
139 154

## Conventions (all tasks)

- Your program runs in a fresh working directory. Create exactly the
  entrypoint file named above (`solution.vt`, `solution.py`, or
  `solution.rs`); only that file is executed.
- Arguments are passed as command-line arguments (no quoting tricks:
  each argument is one argv entry). Booleans print as `true`/`false`.
- File inputs are read from `input.txt` in the working directory.
  Lines are separated by `\n`; a trailing newline after the last line
  is optional and does not create an extra empty line. An empty file
  has zero lines.
- Print every result line with a trailing newline. Print nothing else
  to stdout. Exit code 0.
- No network access; everything is deterministic and local.
