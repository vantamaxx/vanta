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
that `import "cli"` works from anywhere in the project. Every registered
package's tests run on the interpreter, the VM and the native backend
as part of `go test` (see `packages_test.go`); linalg's also run under
`--opt` in the suite, and tensor's pass under `--opt` as a spot check.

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
condition. linalg runs on every backend and is fastest under `--opt`,
which loads user modules directly (no amalgamation step needed).
`examples/bench.vt` times the main kernels.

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

## schema

Typed JSON validation against schema values: maps (or bare type names)
describing `type`, object `required`/`fields`/`additional`, array
`items` and length bounds, string lengths and numeric bounds.
`schema.validate` returns every failure as `{path, message}` with paths
like `$.user.name`; `validate_json` parses first, `assert_valid` throws
listing all errors, and `infer` derives a schema from an example value.

## eval

A deterministic case runner for functions under test. Cases are
`(name, input, expected)`; `eval.run` compares exactly and
`eval.run_tol` compares numbers within a tolerance, recursively inside
lists and maps. A throwing case is a recorded failure, not a fatal one.
`Summary` reports `passed/total`, `pass_rate`, per-failure detail with
the first differing path, and `first_failure()`.

## llm

An OpenAI-compatible chat-completions client over stdlib `http`. The
API key is read only from the environment variable named at client
construction (`llm.new_client(base, model, "OPENAI_API_KEY")`), is
never stored or logged, and a missing variable throws before any
network call. Timeouts are bounded by the stdlib client's fixed 30s
(`with_timeout` enforces `0 < s <= 30`); retries cover 408/429/5xx and
transport errors up to a bounded count. Request building and response
parsing are pure functions, and `chat_via` takes an injectable
transport so tests run with fakes and no network; the package has no
live-API test.

## mcp

A Model Context Protocol client and minimal server helper over
newline-delimited JSON-RPC on stdio. The client runs batch sessions
(requests spooled to a file fed as the server's stdin, since stdlib
`proc` has no interactive pipe) and exposes `list_tools`/`call_tool`;
the server helper registers Vanta functions as tools
(`mcp.tool` + `mcp.serve_stdio`, with pure `mcp.serve` for tests).
The package tests drive the real `vanta mcp` server and the
`examples/echo_server.vt` fixture over subprocesses when a `vanta`
binary is reachable (`$VANTA_BIN`, `./vanta`, or PATH).

## python

Bidirectional Python interoperability over a long-lived `python3`
subprocess: `python_worker.py` (shipped beside `python.vt`) speaks
one-JSON-object-per-line on loopback TCP, and the package lazily
spawns it in the background, reads its ephemeral port from a port
file, and holds one connection for the session — the transport the
`mcp` package's batch spooling cannot offer, because stdlib `proc`
has no interactive pipe. `python.call(module, func, args)` imports
and calls, `python.eval(expr, vars)` evaluates with session globals
plus `vars` as locals, and `python.exec(code)` runs statements whose
definitions persist across requests until `python.shutdown()` (the
next request respawns a fresh worker). Values cross as JSON
(none/bool/int/float/string/list/map; NumPy results via `.tolist()`),
and a Python exception throws `python: <Type>: <message>` while the
worker keeps serving. The worker is located via
`$VANTA_PYTHON_WORKER`, else by walking up from the working directory
for `packages/python/`, `vendor/python/` or `./python_worker.py`
(there is no `__file__` to be relative to). It is a subprocess, not
libpython embedding — no Vanta callbacks into Python yet — and it
executes arbitrary Python by design: spawning/connecting sit behind
the proc/net sandbox gates (`--allow-proc`/`--allow-net`), but the
worker itself is unconfined, so only trusted code should cross.
`examples/python-bridge.vt` demos it; the opposite direction
(Python calling Vanta) is `docs/python-interop.md`.

## agent

A pure task-graph runner: tasks with named dependencies, deterministic
topological execution (registration order breaks ties), per-task
retries, cooperative cancellation tokens checked between tasks, and
aggregated `TaskResult`s. A task whose dependency did not succeed is
skipped without running its handler. No I/O beyond caller handlers.

## sandbox

Permission manifests and a subprocess runner. `sandbox.manifest`
renders a deterministic v1 policy, `parse_manifest` is its inverse,
and `run_sandboxed` writes the manifest, inserts
`vanta run --sandbox <file>` flags, runs via `proc`, and returns
structured `{status, stdout, stderr, denied, unsupported}` results.
Honest status: the `vanta` CLI does not yet accept `--sandbox`, so
today the runner reports `unsupported: true` when the child rejects
the flag rather than claiming enforcement; the manifest/flag format
is the contract for when it does.

## tensor

Small dense tensors over native `array<f64>` buffers: shape plus one
flat row-major buffer, with `from_list`/`vec`/`from_rows`/`zeros`
construction, `get`/`with`/`reshape`, elementwise `add`/`sub`/`scale`,
and `dot`, `matvec`, `matmul`, `transpose`. For large dense linear
algebra (LU, solve) use `linalg`.

## vector

`array<f64>` vectors with `dot`, norms, `euclidean`, `cosine`
(0.0 for zero vectors, never NaN) and deterministic top-k search over
a corpus (`topk`/`topk_indices`, ties broken by lower index).

## science

Dense numerical linear algebra beyond the BLAS kernels, over
row-major `Matrix` values (same conventions as `linalg`): LU solve
with partial pivoting (`solve`, `det`, `inverse`), least squares by
normal equations (`lstsq`, `lstsq_ridge`), Householder QR (`qr`,
`qr_solve` — exact for square systems, least-squares for `m > n`),
Jacobi eigenvalues for symmetric matrices (`eig_sym`, values sorted
descending; asymmetric input throws), and `top_singular_pair` — the
largest singular value/pair by power iteration on `A^T A`, honestly
named (there is no full SVD). Dense only, no sparse or iterative
eigensolvers. `science` is pure Vanta and runs on every backend; the
`blas` package wraps system CBLAS kernels under `--opt` for hot
matmul/dot work and the two compose.

## optimize

Unconstrained minimisation over `array<f64>` points with callback
objectives/gradients (length-checked): batch `gradient_descent`
(fixed learning rate), `adam` (beta1 0.9, beta2 0.999, eps 1e-8),
derivative-free `nelder_mead` simplex, 1-D `golden_section` on a
unimodal bracket, and central-difference `numerical_grad`. Results
report `{x, fx, iters, converged}`; there is no line search,
minibatching, curvature or constraints.

## ode

Integration of systems `y' = f(t, y)` with a callback RHS
(`fn(float, array<f64>) -> array<f64>`, length-checked): fixed-step
`rk4`/`rk4_step`/`rk4_path`, and `integrate_adaptive` — RK45-style by
step doubling (h vs h/2+h/2, Richardson-extrapolated accept,
`{y, steps, rejected, evals}` counters). Forward only, explicit
methods only (stiff problems need tiny steps).

## fft

Iterative radix-2 FFT/IFFT for power-of-two sizes over parallel
`re`/`im` buffers (`fft`, `fft_complex`, `ifft`), plus linear
`convolve` via FFT (zero-padded, then trimmed) and `next_pow2` /
`is_pow2` helpers. Non-power-of-two lengths throw; there is no
Bluestein fallback.

## mltrain

Tiny neural-net training in pure Vanta: dense MLPs with manual
backpropagation, SGD/Adam, seeded dataset helpers (CPU only, small
models). See `packages/mltrain/README.md`.

## onnx

Minimal ONNX reader/executor: protobuf wire parsing, TensorProto
decoding, MLP-shaped graph execution (documented op subset; throws
outside it). Fixtures generated by `packages/onnx/tools/gen_fixtures.py`.
See `packages/onnx/README.md`.

## ndarray

N-d dense `f64` arrays over one flat row-major `array<f64>` buffer
(shape list plus buffer, in `tensor`'s style): construction
(`from_list`/`vec`/`from_rows`/`from_blocks`/`zeros`/`ones`/`full`/
`arange`/`identity`), N-d `get`/`with` indexing with independent-copy
semantics, NumPy-style broadcasting `add`/`sub`/`mul`/`div` (plus
`scale`/`add_scalar`/`broadcast_to`), 2-D `matmul`/`matvec`, axis
reductions (`sum_axis`/`mean_axis`/`min_axis`/`max_axis`, axis
dropped), `reshape` with one inferred `-1`, `transpose` and general
`permute`. Quantization helpers do symmetric per-tensor int8:
`quantize` (codes in [-127, 127], `scale = max|a|/127`), `dequantize`,
`fake_quant`, `dot_quant` (integer-domain dot, rescaled once) and
`quant_max_error`. Dense CPU only; for hot BLAS kernels use `linalg`
or `blas`.

## autodiff

Reverse-mode automatic differentiation over its own small dense
`f64` tensor type (self-contained like `science` — it does not
import `ndarray`). Build a `Graph` tape with leaves (`leaf`,
`leaf_list`, `leaf_rows`, `leaf_scalar`), apply `add`/`sub`/`mul`
(broadcasting, gradients summed back down), 2-D `matmul`, `relu`,
`sigmoid`, `tanh` (computed stably from `exp`; the stdlib has no
`tanh`), `mean` and `sum_all`, then `backward(g, out)` — which
zeroes grads, seeds ones and sweeps in reverse creation order —
and read gradients with `grad(g, id)`. Tests validate every op
against central finite differences (eps 1e-6, tol 1e-5). No
higher-order derivatives, axis reductions or batched matmul.

## plot

Publication-quality figures from pure Vanta: `plot.figure_grid` builds a
rows×cols panel grid; `set_panel`/`set_xlim`/`set_ylim`/`annotate`
configure panels; `line`/`scatter`/`bar`/`hist`/`box`/`boxes`/`quiver`/
`surface`/`wireframe` series (appended with `add`/`add_*`,
copy-returning like the router builder) render with auto nice-tick
axes, legends and a colourblind-safe (Okabe–Ito) palette. Exports are
deterministic SVG (primary; XML-escaped text, `<desc>` alternatives),
PNG via an in-package rasteriser with stored-deflate zlib (the stdlib
has no compression module; PNG carries no text), standalone HTML with
hover tooltips, a dashboard page (per-series toggle checkboxes +
Download-SVG, static JS), and `animated_html` stepping caller-computed
frames via `requestAnimationFrame`. LaTeX-ish labels pass through
literally — there is no TeX typesetting. See
`packages/plot/README.md` and its examples (multipanel paper figure,
RK4 pendulum animation, climate dashboard).

## symbolic

Multivariate polynomial algebra over `bigint` coefficients: parse/format,
add/sub/mul/pow, degree, derivative, evaluation, and exact univariate
GCD (primitive pseudo-remainder sequence). See `packages/symbolic/README.md`.

## dataframe

Typed-column frames from CSV (int/float/string inference), select/filter/
sort/head/tail, groupby aggregation, inner/left joins, describe summaries
and CSV round-trips. Transforming operations return new frames.
See the package README in `packages/dataframe/`.

## stats

Descriptive statistics, correlation and OLS regression, common
distributions, Welch's t-test helper and seeded sampling. See
`packages/stats/README.md`.

## numbertheory

Exact integer arithmetic over `bigint`: floor division/modulo,
gcd/lcm/extended Euclid, `powmod` and modular inverse,
deterministic Miller-Rabin primality (exact below 2^64) with a
sieve, factorisation by trial division plus deterministic
Pollard rho, Euler's totient, and continued-fraction expansions
with convergents. See `packages/numbertheory/README.md`.

## graph

Directed weighted graphs (`int` nodes, `float` weights) as
immutable values with copy-returning builders: BFS/DFS
traversals with parent trees, Dijkstra (throws on negative
weights) and Bellman-Ford with reachable negative-cycle
detection, deterministic topological sort (throws on a cycle),
cycle finding, and connected components of the underlying
undirected graph. See `packages/graph/README.md`.

## postgres

A PostgreSQL wire-protocol client over stdlib `net` (plain TCP): v3
startup, Simple Query protocol, text-format RowDescription/DataRow
decoding, and trust/cleartext/MD5 plus SCRAM-SHA-256 authentication
(server-signature verification included; `crypto` provides MD5,
HMAC-SHA256 and PBKDF2). `query` returns rows of strings like the
`sqlite` package (NULL as `""`), `query_maps` one map per row, and
`run` a `QueryResult` with a null mask and command tag; server errors
throw as `postgres: SEVERITY: message (sqlstate CODE)`. Connections
come from `connect`, `connect_url` or `$POSTGRES_URL`
(`connect_from_env`). No TLS (stdlib `net` has none — tunnel if the
server requires `hostssl`), no extended-protocol parameters or COPY.
The pure protocol tests and an in-process fake-server round trip
always run; the live test is gated on `POSTGRES_URL`. Verified
against PostgreSQL 17 (SCRAM, MD5, cleartext). See
`packages/postgres/README.md`.

## parquet

An Apache Parquet reader plus a minimal PLAIN/uncompressed writer:
Thrift Compact footer parsing (generic value tree), flat schemas,
PLAIN and dictionary-encoded data pages v1, definition levels,
multiple pages/row groups, and UNCOMPRESSED or SNAPPY compression
(the Snappy decompressor is implemented in-package; stdlib has no
codec). INT96, DECIMAL, repeated fields and DATA_PAGE_V2 throw
naming the unsupported feature. Results are plain `Table` values
(names/kinds/rows with `none` nulls, the dataframe conventions
without importing it). Fixtures in `testdata/` are real pyarrow
output (`tools/gen_fixtures.py`); the writer's output was read back
by pyarrow. See `packages/parquet/README.md`.

## xml / yaml / toml

Document parsers: `xml` (tree + query + writer with escaping), `yaml`
(block/flow subset, no anchors/tags), `toml` (tables, values, dates as
strings). See each package README for the exact supported subset.

## files / archive

`files`: recursive walk, glob, grep-lines, tree summaries, batch
copy/move. `archive`: zip read/write (stored + deflate via stdlib
compression where available).

## redis / websocket

`redis`: RESP2 client (PING/SET/GET/DEL/INCR/EXPIRE) with pure-protocol
unit tests and a `REDIS_URL`-gated live test. `websocket`: RFC6455
client (handshake, masked frames, ping/pong, close) with codec tests
and gated live echo.

## html

Forgiving HTML tokenizer + DOM-lite tree (`find_all`, `find_by_id`,
`text_content`, `attr`); never throws on malformed markup. See
`packages/html/README.md`.

## gpu

Metal-accelerated f32 matmul via a small ObjC shim (`packages/gpu`),
`--opt` only, f32-rounded by design (Apple GPUs have no FP64).
Build with `packages/gpu/build.sh`; see `docs/gpu-kernels.md`.

## pdf / docx / xlsx / image

Documents and media (Roadmap §05/P2): `pdf` minimal writer + text
extraction (uncompressed streams), `docx` paragraphs via stored-ZIP
write / stored+deflated read, `xlsx` first-sheet rows (shared strings
+ inlineStr + numbers), `image` PNG decode/encode (in-package DEFLATE
decoder; 8-bit types 0/2/3/4/6), PPM IO, and pixel transforms
(grayscale/flip/crop/resize). See docs/everyday-databases.md for the
database status table.

## inference (documentation only, not registered)

There is no `import "inference"` module. `packages/inference/README.md`
documents the supported extension point instead: build Vanta
libraries as CPython extensions with
`vanta build --opt --lib --python` and run model inference in Python
(NumPy buffers cross the boundary without copies), keeping hosted
APIs on the `llm` package. It is deliberately absent from
`packages/index.json` — there is no `inference.vt` to vendor, and a
fake inference API would be worse than none.

## Language friction

Problems found in the language and toolchain while writing these packages
are recorded, with minimal repros, in
[packages-friction.md](packages-friction.md).
