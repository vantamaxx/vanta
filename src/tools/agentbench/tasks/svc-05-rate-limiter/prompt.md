# Token-bucket rate limiter

Task `svc-05-rate-limiter` · category `small-services` · difficulty `hard`

## Specification

Arguments: capacity cap, refill period R seconds (both positive ints). Read `input.txt`: one integer timestamp per line, non-decreasing. Simulate a token bucket starting full: before each request, add floor((t - last)/R) tokens (capped at cap) and advance last by that many periods. Print `ALLOW` and spend a token if one is available, else `DENY`.

## Interface

Create `solution.vt` (Vanta), `solution.py` (Python), or `solution.rs` (Rust) in the working directory; the entrypoint must read `input.txt` (and any arguments stated) from the working directory.

## Example

Arguments: 2 10
input.txt:
0
1
2
10
11
25
Expected stdout:
ALLOW
ALLOW
DENY
ALLOW
DENY
ALLOW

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
