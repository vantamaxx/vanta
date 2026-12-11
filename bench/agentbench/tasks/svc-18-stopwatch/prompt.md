# Stopwatch log processor

Task `svc-18-stopwatch` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt` timed commands (integer seconds): `START t` (begin if not running), `STOP t` (if running, print elapsed t - start and stop), `LAP t` (if running, print t - last_lap and reset the lap marker). Commands that don't apply are ignored.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
START 0
LAP 10
LAP 25
STOP 40
Expected stdout:
10
15
40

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
