# Parse config file

Task `svc-06-config-parser` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt` config lines `key = value` (spaces around `=` optional). Ignore blank lines and lines whose first non-space character is `#`. If a key repeats, the last value wins. Print `key=value` lines sorted by key.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
# comment
port = 8080
host=localhost
port = 9090

debug = true
Expected stdout:
debug=true
host=localhost
port=9090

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
