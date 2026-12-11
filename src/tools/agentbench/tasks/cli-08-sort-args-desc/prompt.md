# Sort integer arguments descending

Task `cli-08-sort-args-desc` · category `cli-tools` · difficulty `easy`

## Specification

Print the integer arguments sorted in descending numeric order, joined by single spaces on one line. With no arguments print nothing.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read its inputs from command-line arguments.

## Example

Arguments: 5 1 4 1
Expected stdout:
5 4 1 1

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
