# Filter log lines by level

Task `svc-03-log-filter` · category `small-services` · difficulty `easy`

## Specification

Argument: a minimum level, one of DEBUG, INFO, WARN, ERROR (in that severity order). Read `input.txt` log lines of the form `LEVEL message...` and print each line whose level is at or above the minimum.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

Arguments: WARN
input.txt:
DEBUG boot
INFO start
WARN slow
ERROR boom
INFO ok
Expected stdout:
WARN slow
ERROR boom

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
