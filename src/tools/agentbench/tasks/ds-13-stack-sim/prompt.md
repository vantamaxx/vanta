# Stack simulation

Task `ds-13-stack-sim` · category `data-structures` · difficulty `easy`

## Specification

Read `input.txt` commands, one per line: `PUSH x` (push integer x, no output), `POP` (print the popped value or `empty`), `PEEK` (print the top value or `empty`), `SIZE` (print the stack size).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
PUSH 1
PUSH 2
PEEK
POP
SIZE
POP
POP
Expected stdout:
2
2
1
1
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
