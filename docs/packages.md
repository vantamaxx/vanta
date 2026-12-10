# Official packages

These packages live in `packages/` of the Vanta repository and are listed in
`packages/index.json`, a registry index in the format `vanta get` reads.
Each one is a plain Vanta module with a `vanta.toml`, a README with a usage
example, `*_test.vt` tests and at least one program under `examples/`.

```
VANTA_REGISTRY=path/to/vanta/packages/index.json vanta get cli   # fetches from GitHub
vanta get path/to/vanta/packages/cli                             # or copies from a checkout
```

`vanta get` copies the package to `vendor/<name>/`, records it under
`[requires]` in `vanta.toml` and pins its checksum in `vanta.lock`; after
that `import "cli"` works from anywhere in the project. Every package's
tests run on the interpreter, the VM and the native backend as part of
`go test` (see `packages_test.go`), and linalg's also run under `--opt`.

## cli

Command-line parsing. Build a `Command` with chained methods
(`flag_bool`, `flag_int`, `flag_float`, `flag_str`, `require`, `arg`,
`opt_arg`, `rest_args`, `sub`, `with_version`), then `cli.parse(cmd, argv)`
returns `Result<Parsed, CliError>` or `cli.run(cmd, argv)` prints help or
errors and exits with 0 or 2. Flags take long and short forms, `--x=y` and
`--x y`, bundled short booleans, `--no-x` and `--`. Subcommands inherit
their parents' flags. Help text is generated with aligned columns, and
unknown flags or commands get a "did you mean" hint.

## router

An HTTP router on top of the `http` module. Routes are method plus path
patterns with `:param` segments and a trailing `*wildcard`, and the most
specific match wins. Unmatched paths get a JSON 404; a path that exists
under another method gets a 405 with an `Allow` header. HEAD falls back to
GET, and a throwing handler becomes a JSON 500. Middleware has the shape
`fn(Request, fn(Request) -> Response) -> Response` and composes in
registration order. `router.dispatch(app, request)` is a pure function, so
applications are tested without sockets; `router.serve(app, addr)` puts
the same router behind `http.listen`.

## linalg

Dense linear algebra over `array<f64>`. It covers vectors, row-major
`Matrix` values, construction and indexing, and add, sub and scale. `dot`
and `matmul` use `simd.dot` and `simd.matmul`. Also included are
transpose, identity, trace, the Frobenius, 1, 2 and infinity norms, LU
factorisation with partial pivoting, `solve`, `det` and `inverse`. Shape
errors are `requires` contracts, so the error message names the violated
condition. linalg runs on every backend and is fastest under `--opt`; the
package ships `tools/amalgamate.vt` to inline itself into a program
because `--opt` does not load user modules yet. `examples/bench.vt` times
the main kernels.

## log

Leveled structured logging. A `Logger` is an immutable value: `with(key,
value)`, `named`, `json`, `text`, `with_level` and the sink setters
(`to_stdout`, `to_stderr`, `silent`) return new loggers. Output is either
logfmt-style text (`TIME LEVEL msg k=v`) or one JSON object per line.
`log.from_env()` takes the level from `VANTA_LOG` and the format from
`VANTA_LOG_FORMAT`. Level methods return the line they wrote, which keeps
logging code easy to test.

## testkit

Assertions for `vanta test` beyond `assert`. `testkit.eq` is deep equality
with a path-by-path diff for lists, maps, sets, tuples and structs.
`approx`, `approx_rel` and `approx_list` compare floats within a
tolerance. `expect_error` and `expect_error_contains` require a function
to throw. `table` runs a check over a list of cases and reports every
failing case at once. All helpers throw on failure, so `vanta test`
reports them like any other failing assertion.

## csv

An RFC 4180 reader and writer. `csv.parse` handles quoted fields,
embedded delimiters, doubled quotes, embedded newlines and both CRLF and LF
input, and reports errors with line and column. `parse_maps` turns a
header row into `map<string, string>` records and rejects duplicate
headers and ragged rows. `write` and `write_maps` quote only the fields
that need it and use CRLF line endings by default. `with_delimiter`
switches to tabs, semicolons and so on.

## Language friction

Problems found in the language and toolchain while writing these packages
are recorded, with minimal repros, in
[packages-friction.md](packages-friction.md).
