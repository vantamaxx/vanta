# Library loan service

Task `svc-12-library-loan` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt`: `BORROW <title>` (rest of line is the title; print `OK`, or `UNAVAILABLE` if already borrowed), `RETURN <title>` (print `OK`, or `NOT_BORROWED`), `AVAILABLE <title>` (print `true` if not currently borrowed, else `false`).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
BORROW Dune
AVAILABLE Dune
BORROW Dune
RETURN Dune
AVAILABLE Dune
RETURN Dune
Expected stdout:
OK
false
UNAVAILABLE
OK
true
NOT_BORROWED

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
