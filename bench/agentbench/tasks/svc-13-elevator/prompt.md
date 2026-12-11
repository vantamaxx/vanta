# Elevator controller

Task `svc-13-elevator` · category `small-services` · difficulty `easy`

## Specification

Read `input.txt`: `FLOOR n` — if 1 <= n <= 10, move there and print n, else print `ERROR` and stay. `STATE` prints the current floor. Start at floor 1.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
STATE
FLOOR 5
STATE
FLOOR 99
STATE
FLOOR 0
Expected stdout:
1
5
5
ERROR
5
ERROR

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
