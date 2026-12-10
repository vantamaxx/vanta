# Contributing to Vanta

Thanks for helping. Bug reports with a small `.vt` program that reproduces the
problem are the most useful contribution.

## Before you open a pull request

```sh
gofmt -l .          # must print nothing
go vet ./...
go test -race ./...
```

A language change needs a test that runs on every backend it applies to
(interpreter, bytecode VM, `--native`, `--opt`). The backends must agree.

## Licensing of contributions

- Vanta's code is licensed under Apache-2.0 and its documentation under
  CC BY 4.0. By submitting a contribution you agree that it is licensed under
  those same terms (Apache License section 5).
- You keep the copyright to what you write. Add yourself to `AUTHORS`.
- Sign off every commit to certify the
  [Developer Certificate of Origin](https://developercertificate.org/): that
  you wrote the change or otherwise have the right to submit it.

  ```sh
  git commit -s -m "Fix tuple field lexing"
  ```

  This adds a `Signed-off-by: Your Name <you@example.com>` line.
- Do not paste code from projects whose license is incompatible with
  Apache-2.0 (for example GPL-only code).

## The name

Forks are welcome but must use a different name. See `TRADEMARKS.md`.

## Security problems

Do not open a public issue for a vulnerability. Use GitHub's private
"Report a vulnerability" button on the repository's Security tab.
