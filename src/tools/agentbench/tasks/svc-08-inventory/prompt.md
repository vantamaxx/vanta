# Inventory service

Task `svc-08-inventory` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt` commands: `ADD item qty`, `SELL item qty` (print `OK` and decrement if enough stock, else print `INSUFFICIENT` and change nothing), `STOCK item` (print current quantity, 0 if item unknown). Items are single tokens, quantities positive ints.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
ADD apples 10
SELL apples 4
STOCK apples
SELL apples 9
STOCK apples
STOCK pears
Expected stdout:
OK
6
INSUFFICIENT
6
0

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
