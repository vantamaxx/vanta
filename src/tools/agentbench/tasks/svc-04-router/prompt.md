# URL router matching

Task `svc-04-router` · category `small-services` · difficulty `hard`

## Specification

Read `input.txt` commands: `ROUTE METHOD pattern` registers a route; `REQ METHOD path` prints the first registered pattern that matches (same method, same number of `/`-separated segments, literal segments equal, `<name>` segments match any single non-empty segment), or `404` if none matches.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
ROUTE GET /users/<id>
ROUTE GET /users/new
ROUTE POST /users/<id>
REQ GET /users/42
REQ GET /users/new
REQ DELETE /users/42
REQ GET /nope
Expected stdout:
/users/<id>
/users/<id>
404
404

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
