# Validate IPv4 address

Task `held-02-ipv4-validate` · category `small-services` · difficulty `medium`

## Specification

Argument: a string. Print `true` if it is a valid dotted-quad IPv4 address: exactly four decimal parts separated by dots, each 0-255, with no leading zeros unless the part is exactly `0`, and no empty parts. Otherwise print `false`.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read its inputs from command-line arguments.

## Example

Arguments: 192.168.0.1
Expected stdout:
true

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
