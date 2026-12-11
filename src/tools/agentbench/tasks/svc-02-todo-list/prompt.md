# Todo list commands

Task `svc-02-todo-list` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt` commands: `ADD <text>` (append the rest of the line as a task, no output), `LIST` (print each task as `N. text`, 1-based), `DONE n` (remove task n, 1-based; invalid n ignored, no output), `COUNT` (print the number of tasks).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
ADD buy milk
ADD code
LIST
COUNT
DONE 1
LIST
Expected stdout:
1. buy milk
2. code
2
1. code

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
