# Template rendering

Task `svc-07-template-render` · category `small-services` · difficulty `medium`

## Specification

Read the whole of `input.txt` as a template. Arguments are `key=value` pairs. Replace every occurrence of `{{key}}` with the value (placeholders without a matching argument stay unchanged; keys inside braces contain no spaces). Print the rendered template followed by a newline. (Test templates have no trailing newline.)

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` plus the stated command-line arguments, both from the working directory / argv.

## Example

Arguments: name=Ada item=book
input.txt:
Hello {{name}}, you bought a {{item}}. Bye {{name}}.
Expected stdout:
Hello Ada, you bought a book. Bye Ada.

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
