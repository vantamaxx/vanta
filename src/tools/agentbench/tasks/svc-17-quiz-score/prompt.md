# Quiz scoring service

Task `svc-17-quiz-score` · category `small-services` · difficulty `medium`

## Specification

Read `input.txt`: the first line is `KEY ans1 ans2 ...` (the correct answers). Then commands: `ANSWER x` (print `true` if x matches the next key answer in order, else `false`; advances to the next question), `SCORE` (print `correct/answered`).

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

input.txt:
KEY A B C
ANSWER A
ANSWER X
SCORE
ANSWER C
SCORE
Expected stdout:
true
false
1/2
true
2/3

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
