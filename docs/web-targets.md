# Web targets — WebAssembly (`vanta build --wasm`)

`vanta build --wasm <file.vt> -o <out.wasm>` builds a Vanta program for
the browser (or any JS host) as a Go `js/wasm` binary. It is a scoped,
honest first step — Master Roadmap §07 — not a DOM framework.

## How it works

`--wasm` reuses the `--native` pipeline verbatim: the program is parsed,
type/borrow/ownership-checked (there is no `--no-check` for compiled
builds, wasm included), and transpiled to a single Go module
(`prelude.go`'s generated-program template plus the program). That
module is then built in a temp directory with:

```sh
GOOS=js GOARCH=wasm CGO_ENABLED=0 go build -o <out.wasm> .
```

Next to the wasm it writes a host page and a copy of Go's JS bootstrap:

| Output | Meaning |
|---|---|
| `<out>.wasm` | The WebAssembly binary. With no `-o`, the input base name gains `.wasm` (`hello.vt` → `hello.wasm`). |
| `<out>.html` | Host page (the `.wasm` suffix of `<out>` is replaced by `.html`; an output without `.wasm` gains `.html`). It loads the wasm by relative name, captures `console.log`/`console.error` into its `<pre id="output">`, starts the Go program, and drains `go.run(...)` until the program exits (`[program exited]`). |
| `wasm_exec.js` | Copied next to the outputs from `go env GOROOT` — `lib/wasm/wasm_exec.js` if present, else `misc/wasm/wasm_exec.js`. **If neither exists** (or `go env GOROOT` fails), the build still succeeds: the page includes a stub script and a visible note saying where to copy `wasm_exec.js` from, the build prints a warning on stderr, and no copy is made. |

Serve the output directory over HTTP and open the page — browsers block
`fetch()` of local files from `file://` pages:

```sh
vanta build --wasm examples/wasm/hello.vt -o hello.wasm
python3 -m http.server
# open http://localhost:8000/hello.html
```

## Flag rules

- `--wasm` is its own backend flag, mutually exclusive with `--native`,
  `--opt`, and `--bytecode` (and with any different `--backend=...`).
  Conflicts are usage errors: exit code **2**, with a
  `conflicting backend flags` message (JSON form under `--json`).
  `--backend=wasm` is accepted as a synonym.
- `--wasm` never falls back. There is no chain: it builds as wasm or it
  fails (checker errors exit 1, a missing `go` toolchain exits 4,
  `go build` failures exit 4 with the generated Go source kept at
  `<out-base>.wasm.go` next to the output — set `VANTA_KEEP_NATIVE=1`
  to also keep/print the temp module path, exactly as `--native` does).
- `--target` is pinned by `--wasm`. `--target=js/wasm` (or
  `--target js/wasm`) is accepted and means the same thing; any other
  value is a usage error (exit 2). Use `--native --target=goos/goarch`
  for native cross-compiles.
- `--opt` tuning flags (`--lto`, `--vec`, `--pgo-*`), `--python`, and
  `--debug`/`--lib`/`--freestanding` modes do not apply; the tuning and
  `--python` combinations are usage errors at the `build` level.
- Sandbox flags are accepted but resource limits are not applied (see
  Limits); the FFI denial check (`--sandbox` without `--allow-ffi`)
  still runs at build time.

## Known limits (read before relying on this target)

1. **`main()` returning exits the wasm instance.** The generated Go
   program's `main` runs the Vanta top-level statements and returns.
   Under Go's `js/wasm` runtime, `main` returning terminates the
   instance: the page prints `[program exited]` and nothing runs after
   that — no timers, no event handlers, no goroutine leftovers. A
   long-running browser app needs a *blocking* main; in generated-Go
   terms that is a keep-alive `select {}` after the program body.
   **The transpiler does not inject a keep-alive today.** Until it (or
   a DOM bridge) lands, treat `--wasm` as “run a batch program, print,
   exit” — the same shape as a native CLI run.
2. **Stdlib surface = Go's `js/wasm` stdlib surface.** The generated
   prelude imports the usual Go packages, but on this target many are
   stubs: `net` cannot dial/listen, `net/http` can neither serve nor
   (reliably) fetch, `os/exec` cannot run processes, and filesystem
   access is virtual/read-limited. Programs using `net`/`http`/`proc`/
   filesystem APIs may compile and then fail at run time, or fail
   `go build` — either way the generated source is kept for diagnosis.
   The WebAssembly rows in [capability-matrix.md](capability-matrix.md)
   spell out the current state per feature.
3. **No DOM bindings.** Vanta code cannot see `document`, canvas, DOM
   events, `fetch`, or any browser API. The only JS↔Go channel today is
   stdout/stderr → `console.log` → the host page's `<pre>`. Roadmap
   (design note only, **not implemented**): a `syscall/js` bridge in the
   generated prelude behind a small Vanta-facing surface (e.g. an
   opt-in `dom` module exposing element lookup, text content, and event
   subscription), gated so non-wasm builds keep working with the
   existing native prelude. That bridge is what would also motivate
   the blocking-main change in (1).
4. **No FFI / no cgo.** A project-local `ffi.go` is not copied into the
   wasm module, `CGO_ENABLED=0`, and bodiless `extern fn` calls cannot
   link. `extern fn` declarations with Vanta bodies transpile like any
   other function.
5. **Uncached builds.** Like `--native`, every `--wasm` build is fresh:
   transpile into a new temp module and `go build` it. Vanta keeps no
   artifact cache for these backends (unlike `--opt`'s cache); the Go
   toolchain's own package build cache may still make repeat builds of
   the stdlib fast.

## Verifying a build

- `file out.wasm` / first bytes `\0asm` confirm a wasm binary.
- Open the sibling `.html` page (served over HTTP) — program output
  appears in the `<pre>`.
- Headless (optional): if `node` is available, `TestBuildWasm` runs the
  wasm under node with the copied `wasm_exec.js` and asserts the
  program's output. Without node, the test asserts magic bytes + host
  page contents only and never executes the wasm.

See `examples/wasm/` for the hello program and its README.
