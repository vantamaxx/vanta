# Parse URL query params

Task `svc-10-url-params` · category `small-services` · difficulty `medium`

## Specification

Argument: one URL string. Strip any `#fragment`, take the query after `?` (if none, print nothing), split on `&`, and print each `key=value` param on its own line sorted by (key, value). A param without `=` has an empty value.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read its inputs from command-line arguments.

## Example

Arguments: https://x.io/p?b=2&a=1#frag
Expected stdout:
a=1
b=2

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
