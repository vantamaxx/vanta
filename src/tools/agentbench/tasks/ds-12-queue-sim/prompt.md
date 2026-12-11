# Queue simulation

Task `ds-12-queue-sim` · category `data-structures` · difficulty `medium`

## Specification

Read `input.txt` commands, one per line: `ENQ x` (enqueue integer x, no output), `DEQ` (print the dequeued value or `empty`), `FRONT` (print the front value or `empty`), `SIZE` (print the queue size).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
ENQ 1
ENQ 2
FRONT
DEQ
SIZE
DEQ
DEQ
Expected stdout:
1
1
1
2
empty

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
