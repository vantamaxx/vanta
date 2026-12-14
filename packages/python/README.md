# python

Bidirectional Python interoperability from Vanta: one long-lived
`python3` subprocess per session, spoken to over loopback TCP with
JSON-lines. Call Python functions, evaluate expressions, and run
statements whose definitions persist across requests — NumPy included.

```
vanta get python
```

```vanta
import "python"

print(python.eval("21 * 2", {}))                       // 42
print(python.call("math", "sqrt", [16.0]))              // 4
python.exec("counter = 41")                             // session state...
print(python.eval("counter + 1", {}))                   // 42 (persists)
print(python.eval("x * y", {"x": 6, "y": 7}))           // 42 (vars = locals)
try {
    python.eval("1 / 0", {})
}
catch e {
    print(e)                                            // python: ZeroDivisionError: division by zero
}
python.shutdown()                                       // next request respawns a fresh worker
```

`examples/python-bridge.vt` (repo root) is the runnable demo; the
package tests exercise it when a `vanta` binary is reachable.

## API

One implicit session per process, started lazily by the first
request (or explicitly with `python.start()`):

| Function | Behaves as |
|---|---|
| `python.call(module, func, args)` | import `module`, traverse `func` (dotted paths like `"a.b.c"` work; `"builtins"` is fine), call with `*args` |
| `python.eval(expr, vars)` | evaluate `expr` with session globals as globals, `vars` as locals |
| `python.exec(code)` | execute statements in the session globals; definitions persist |
| `python.exec_with(code, vars)` | as `exec`, first merging `vars` into the session globals |
| `python.shutdown()` / `python.close()` | ask the worker to exit and drop the session (idempotent); the next request respawns with clean globals |
| `python.start()` / `python.running()` | explicit start / is a session up |
| `python.available()` | a `python3` answers on PATH |
| `python.find_worker()` | the resolved `python_worker.py` path (see below), or `""` |

Pure helpers (unit-tested, no subprocess): `build_call_request`,
`build_eval_request`, `build_exec_request`, `build_shutdown_request`,
`parse_envelope`, `result_of`, `parse_response`. A worker error reply
becomes a Vanta `throw` of the form `"python: <Type>: <message>"` —
the Python exception type and message, catchable like any throw, and
the worker keeps serving afterwards.

## Protocol and transports

The worker is [`python_worker.py`](python_worker.py): one JSON object
per line in each direction, `id` echoed back.

```
→ {"op":"call","id":1,"module":"math","func":"sqrt","args":[16.0]}
← {"id":1,"ok":true,"result":4.0}
→ {"op":"exec","id":2,"code":"counter = 41"}
← {"id":2,"ok":true,"result":null}
→ {"op":"eval","id":3,"expr":"counter + 1","vars":{}}
← {"id":3,"ok":true,"result":42}
→ {"op":"shutdown","id":4}
← {"id":4,"ok":true,"result":null}   (then the worker exits)
```

Errors come back as `{"id":N,"ok":false,"error":{"type":...,
"message":...,"traceback":...}}`.

Two transports, same shapes:

- **TCP (what this package uses).** `python3 python_worker.py
  --port-file PATH` binds `127.0.0.1` on an ephemeral port, writes
  the port to `PATH`, accepts **one** connection, and serves it until
  EOF or `shutdown`. `python.vt` spawns it in the background through
  `proc.run_shell` (stdio redirected to `/dev/null`), polls the port
  file in `/tmp`, and holds the connection for the session. TCP is
  necessary because stdlib `proc` has no interactive stdin pipe (the
  same limit the `mcp` package works around with batch spooling);
  a pipe could not offer a long-lived, resumable session.
- **stdio (manual/batch).** With no `--port-file`, the worker reads
  request lines from stdin and writes replies to stdout until EOF —
  handy for scripting: `printf '%s\n'
  '{"op":"eval","expr":"1+1"}' | python3 python_worker.py`.

## Value conversion

Vanta values cross as JSON (`none`/bool/int/float/string/list/map;
map keys must be strings). In the other direction the worker converts
Python results recursively: `None`/bool/int/float/str pass through,
lists/tuples/sets become arrays, dicts become objects (int keys become
their decimal string; other key types are an error), bytes decode as
UTF-8/surrogateescape, and NumPy scalars/arrays come back via
`.tolist()` — so `np.arange(4)` arrives as `[0, 1, 2, 3]`. A
JSON-parsed integral float (like `4.0`) reads back as a Vanta `int`;
use `float(x)` where the distinction matters. Anything else raises a
worker `TypeError`; non-finite floats (inf/NaN) are an error because
JSON cannot represent them; nesting is capped at depth 100.

## Worker location

`python_worker.py` ships beside `python.vt`. Resolution, first match
wins:

1. `$VANTA_PYTHON_WORKER` — explicit path (must exist).
2. Walking up from the working directory (Vanta has no `__file__`, so
   this is cwd-based): `packages/python/python_worker.py` (in-repo),
   `vendor/python/python_worker.py` (`vanta get` layout), then
   `python_worker.py` in the directory itself.

Running from the repo root — or any subdirectory of it or of a
vendoring project — finds the worker; the tests cover the repo-root
case. `python.find_worker()` reports the choice.

## Sandbox and security

**The worker executes arbitrary Python by design.** `python.exec`,
`python.eval` and `python.call` inputs are code execution with this
user's privileges, environment and filesystem access; there is no
isolation inside the bridge. Only feed it trusted code (never build
expressions from untrusted input), and run the Vanta program under an
OS sandbox or container when the Python side is not fully trusted.

Under Vanta's own sandbox the spawn is gated by the stdlib gates:
`vanta run --sandbox --allow-proc --allow-net` is required — without
`--allow-proc` the spawn throws, without `--allow-net` the loopback
connect throws (each wrapped with context naming the flag). Those
flags permit *this program* to use proc/net; they do not confine the
Python worker, which is a separate process outside Vanta's policy.

The transport is loopback-only on an ephemeral port, the port file
goes to `/tmp` with a random suffix, and the worker accepts exactly
one connection. If the connect step fails (e.g. `--allow-net`
missing), a spawned worker can be left blocked in `accept()`; it
holds no state and exits when killed.

## Typed buffers (`call_f64`)

`python.call_f64(module, func, xs)` / `call_f64_2` exchange
`array<f64>` arguments and results as raw little-endian bytes
(base64) instead of JSON number lists: bit-exact (non-finite values
survive; JSON cannot represent them), ~3x smaller on the wire.
Measured overhead vs JSON is in `docs/python-bridge-perf.md` —
the Vanta-side per-element conversion currently dominates, so
buffers are not yet faster end-to-end (bulk conversion is future work).

## Limits

- **Subprocess, not embedding.** Values are copied across a JSON
  boundary per request; there is no shared memory, no zero-copy
  buffers (NumPy arrays arrive as nested lists), and per-request
  latency is a loopback round trip. For in-process embedding the
  other direction exists: build Vanta libraries as CPython extensions
  with `vanta build --opt --lib --python` (see
  [docs/python-interop.md](../../docs/python-interop.md)).
- **No Vanta callbacks into Python yet.** You can pass JSON values to
  Python, but not Vanta functions: Python code cannot call back into
  Vanta over this bridge.
- **One implicit session.** `python.*` functions share a single
  worker; `shutdown()` is the reset (state is lost). Concurrent
  Vanta fibers would interleave requests on the one connection —
  keep the bridge on one logical thread.
- **POSIX spawn.** Backgrounding uses `sh` redirection
  (`</dev/null >/dev/null 2>/dev/null &`); Windows is not supported
  by the spawn line.
- **Not `--opt`.** The session state and JSON values are `any`, which
  the `--opt` backend does not support yet; use the VM, interpreter
  or `--native`.
- A missing `python3`, an unlocatable worker, or a worker that dies
  mid-request throws a `python: ...` message; a dead worker is
  forgotten so the next request respawns it.

## Tests

`python_test.vt` covers the pure builders/parser always, and — when
`python3` and the worker are reachable — arithmetic `eval`, a
`math.sqrt` `call`, `exec`→`eval` state persistence, value
round-trips, exception propagation (the session survives), NumPy
skipped gracefully when absent, shutdown+respawn, and the
`examples/python-bridge.vt` program when a `vanta` binary is
reachable (`$VANTA_BIN`, `./vanta`, or PATH). They pass on the
interpreter, VM and native backends.
