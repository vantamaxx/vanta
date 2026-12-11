# LRU cache simulation

Task `svc-20-lru-cache` · category `small-services` · difficulty `hard`

## Specification

Argument: capacity (positive int). Read `input.txt`: `PUT k v` (insert/update; evict the least recently used key if over capacity), `GET k` (print the value or `MISS`; a hit makes k the most recently used). Keys/values are single tokens.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` plus the stated command-line arguments, both from the working directory / argv.

## Example

Arguments: 2
input.txt:
PUT a 1
PUT b 2
GET a
PUT c 3
GET b
GET c
GET a
Expected stdout:
1
MISS
3
1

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
