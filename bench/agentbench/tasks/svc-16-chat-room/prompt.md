# Chat room service

Task `svc-16-chat-room` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt`: `JOIN name` (add user, no output), `LEAVE name` (remove, no output), `SEND name <text...>` (if name is currently joined, print `name: text`; otherwise print nothing).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
JOIN ana
SEND ana hello all
SEND bob hi
JOIN bob
SEND bob hey ana
LEAVE ana
SEND ana again
Expected stdout:
ana: hello all
bob: hey ana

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
