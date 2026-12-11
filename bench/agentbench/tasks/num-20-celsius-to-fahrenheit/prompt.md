# Celsius to Fahrenheit

Task `num-20-celsius-to-fahrenheit` · category `numerical-kernels` · difficulty `easy`

## Specification

Arguments: floating-point temperatures in Celsius. For each, print the Fahrenheit value (C * 9/5 + 32) on its own line, in order. Tolerance 1e-6 per value.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read its inputs from command-line arguments.

## Example

Arguments: 0.0 100.0 37.0
Expected stdout:
32.0
212.0
98.6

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
