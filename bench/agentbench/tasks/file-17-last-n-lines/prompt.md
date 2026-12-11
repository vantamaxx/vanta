# Print last n lines

Task `file-17-last-n-lines` · category `file-processing` · difficulty `easy`

## Specification

Argument: an integer n >= 0. Read `input.txt` and print its last n lines, in original order (all of them if the file has fewer than n).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

Arguments: 2
input.txt:
a
b
c
d
Expected stdout:
c
d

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
