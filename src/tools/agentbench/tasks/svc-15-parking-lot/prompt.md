# Parking lot service

Task `svc-15-parking-lot` · category `small-services` · difficulty `medium`

## Specification

Argument: capacity (positive int). Read `input.txt`: `ENTER plate` (print `OK`; `FULL` if at capacity; re-entering a parked plate prints `OK` and changes nothing), `EXIT plate` (print `OK` or `NOT_FOUND`), `LIST` (parked plates sorted, space-joined, one line), `COUNT` (print number parked).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` plus the stated command-line arguments, both from the working directory / argv.

## Example

Arguments: 2
input.txt:
ENTER A1
ENTER B2
ENTER C3
COUNT
LIST
EXIT A1
LIST
EXIT A1
Expected stdout:
OK
OK
FULL
2
A1 B2
OK
B2
NOT_FOUND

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
