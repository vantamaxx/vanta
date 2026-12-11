# Merge intervals

Task `ds-08-merge-intervals` · category `data-structures` · difficulty `hard`

## Specification

Read `input.txt`: each line is `start end` (integers, start <= end). Print the merged intervals, sorted by start, one per line as `start end`. Intervals merge when they overlap or touch (next.start <= current.end).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
1 3
2 6
8 10
15 18
Expected stdout:
1 6
8 10
15 18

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
