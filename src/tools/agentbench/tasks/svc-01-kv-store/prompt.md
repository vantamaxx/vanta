# Key-value store commands

Task `svc-01-kv-store` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt` commands: `SET k v` (store, no output), `GET k` (print the value, or `NULL` if absent), `DEL k` (print `OK` if the key existed and was removed, else `NULL`), `KEYS` (print all keys sorted lexicographically, space-joined, on one line; empty line if none). Keys and values are single tokens.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
SET a 1
SET b 2
GET a
GET c
KEYS
DEL a
GET a
KEYS
Expected stdout:
1
NULL
a b
OK
NULL
b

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
