# Vanta in the browser: WebAssembly example

Build the hello program as WebAssembly:

```sh
vanta build --wasm examples/wasm/hello.vt -o hello.wasm
```

This writes three files next to each other:

| File | What |
|---|---|
| `hello.wasm` | The compiled program (`GOOS=js GOARCH=wasm`, via the `--native` Go transpiler). |
| `hello.html` | A small host page: it captures `console.log`/`console.error` into a `<pre>`, instantiates the wasm, and runs it to completion. |
| `wasm_exec.js` | Go's JS bootstrap, copied from your Go toolchain (`$GOROOT/lib/wasm/wasm_exec.js`, or `$GOROOT/misc/wasm/wasm_exec.js` on older Go). If it cannot be found, the build still succeeds and the page carries a stub plus a note explaining where to copy it from. |

Serve the directory over HTTP (browsers will not `fetch()` a wasm file
from a `file://` page) and open the page:

```sh
python3 -m http.server
# then visit http://localhost:8000/hello.html
```

You should see `hello from Vanta (wasm)`, `answer = 42`, and
`[program exited]`.

Node users (optional, for smoke-testing without a browser): with
`node` in `PATH`, the same wasm can be run headlessly using the copied
`wasm_exec.js`; `TestBuildWasm` does exactly this when node is present
and skips the execution check when it is not.

## Known limits (by design, today)

- **The program runs and exits.** The generated Go `main()` returning
  ends the wasm instance. Long-running apps that must stay alive
  (timers, event handlers, a UI loop) need a blocking `main` — in Go
  terms a keep-alive `select {}` at the end of `main`. The transpiler
  does **not** inject one today, so do not rely on callbacks firing
  after the top-level program finishes.
- **Stdlib surface = Go's `js/wasm` surface.** Whatever Go supports
  under `GOOS=js GOARCH=wasm` is what you get: no `net` listen/dial,
  no `http` server, no `os/exec`, no real filesystem. Programs using
  those modules may still compile (the generated prelude imports them)
  and then fail or misbehave at run time. See the WebAssembly rows in
  [docs/capability-matrix.md](../../docs/capability-matrix.md).
- **No DOM bindings yet.** There is no way to touch `document`, canvas,
  or browser events from Vanta today. The roadmap is a future
  `syscall/js` bridge in the *generated prelude* (design note in
  [docs/web-targets.md](../../docs/web-targets.md)) — not implemented,
  and the host page's `<pre>` output capture is the only JS↔Vanta
  channel.
- **No FFI.** A project-local `ffi.go` is not copied into wasm builds
  and cgo does not exist on this target; bodiless `extern fn` calls
  will not link.
- **Uncached builds.** Like `--native`, every `--wasm` build
  re-transpiles and runs `go build` on a fresh temp module (the Go
  toolchain's own build cache may still reuse stdlib packages). Unlike
  `--opt`, there is no Vanta artifact cache.

## Non-goals for this scoped target

- DOM/UI bindings, browser event handlers, canvas/WebGL.
- Networking from inside the wasm (fetch/XHR bridges, websockets).
- A long-lived runtime that outlives top-level program exit.
- Sharing code with native builds beyond what already transpiles to Go.

Full details, flag rules, and the capability table:
[docs/web-targets.md](../../docs/web-targets.md).
