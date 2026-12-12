# Repository layout — Vanta organized like rust-lang/rust

Vanta mirrors the [rust-lang/rust](https://github.com/rust-lang/rust)
top-level organization, adapted to a single Go module (`go.mod` ≈
`Cargo.toml` workspace) whose compiler is still one root `package main`.
Non-code assets have been moved to their Rust-analogue homes; the Go
package split is phased (see `compiler/README.md`).

| rust-lang/rust | Vanta | Notes |
|---|---|---|
| `compiler/` (rustc crates) | `compiler/` Go package (Phase 1 shipped) | frontend+VType extracted; checker/verifier blocked on Value/CallCtx split (see compiler/README.md) |
| `library/` (std) | `library/README.md`; `packages/` | Go stdlib runtime at root for now; self-hosted packages already in-tree |
| `src/bootstrap/` + `x.py` | `Makefile` + `src/bootstrap/` | `make build/test`; release + latency scripts |
| `src/tools/` | `src/tools/agentbench/`, `editors/`, `packaging/` | AgentBench harness, editor grammars, Homebrew formula |
| `src/doc/` | `docs/` (+ `docs/research/`) | spec, API, capability matrix, research reports |
| `tests/` (`ui/`, `run-pass/`, …) | `tests/testdata/`; `*_test.go` at root | Go requires tests beside their package |
| `Cargo.toml` | `go.mod` | zero external Go dependencies |
| `AGENTS.md`, `README.md` | root | same convention |
| `.github/` | `.github/` | CI workflows |

Directories that stay at root by design: `examples/` (Rust has
`src/doc` examples; Vanta's runnable programs are first-class),
`packages/` (in-tree library crates, like `library/`).

## Target tree

```
compiler/            future rustc-analogue packages (see its README)
library/             future std runtime package (see its README)
src/bootstrap/       build/release scripts (bench-latency.sh, release.sh)
src/tools/           agentbench/  editors/  packaging/
tests/testdata/      bindgen fixtures (tests themselves stay beside code)
docs/                api.md, capability-matrix.md, bindgen.md, packages.md,
                     perf-latency.md, vanta.1, research/
examples/            runnable example programs
packages/            self-hosted std packages (cli, csv, router, ...)
<root>               Go module: package main (117 files), Makefile,
                     VANTA_SPEC.md, AGENTS.md, llms.txt, CHANGELOG.md
```

## Phased Go package split

1. ✅ `compiler` package: `ast.go`, `lexer.go`, `parser.go`, `printer.go`
   (+ `VType` from `checker.go`); root keeps type-alias shims
   (`compiler_shim.go`). Verified by `go test ./compiler/` + full subsets.
2. ✅ Checker + verifier + runtime core (value/sandbox/permissions/
   builtins/stdlib2/nethttp/interpreter/VM/bytecode/debugger) into
   `compiler` — moved together since `CallCtx` methods and the
   `IFunc`/`VMFunction`/`Chunk` definitions live across those files;
   `bce.go` remains in main (reads opt/transpiler internals).
4. Native + `--opt` codegen packages; driver (`main.go`, `build.go`,
   `diag.go`, `mcp.go`) into `src/vanta/` as `package main`.
5. Stdlib runtime files into `library` package.

Each phase is one cherry-pickable commit verified by `go build` +
`go test` + the `--opt` coverage corpus, exactly like prior integrations.
