# Bank account commands

Task `svc-11-bank-account` · category `small-services` · difficulty `easy`

## Specification

Read `input.txt`: `DEPOSIT n` (no output), `WITHDRAW n` (print `OK` and subtract if balance covers it, else print `INSUFFICIENT` and change nothing), `BALANCE` (print balance). Start at 0.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
DEPOSIT 100
BALANCE
WITHDRAW 30
BALANCE
WITHDRAW 100
BALANCE
Expected stdout:
100
OK
70
INSUFFICIENT
70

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
