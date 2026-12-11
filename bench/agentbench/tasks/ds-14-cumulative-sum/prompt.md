# Cumulative sums

Task `ds-14-cumulative-sum` · category `data-structures` · difficulty `easy`

## Specification

Arguments are integers. Print the running totals, joined by single spaces on one line (e.g. args `1 2 3` -> `1 3 6`). No arguments prints nothing.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read its inputs from command-line arguments.

## Example

Arguments: 1 2 3 4
Expected stdout:
1 3 6 10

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
