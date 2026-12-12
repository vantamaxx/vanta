# compiler/ — Vanta compiler package (Rust `compiler/` analogue)

Status: **Phases 1+2 shipped** — this is a real Go package (`package compiler`),
verified by `go test ./compiler/` + the full main suite. The rest of
the toolchain in root `package main` uses it through alias shims in
`compiler_shim.go`, so existing call sites are unchanged.

## In this package today

| Rust crate | Files |
|---|---|
| `rustc_middle` (shared AST + types) | `ast.go`, `vtype.go` (VType + constructors/compatibility, extracted from `checker.go`) |
| `rustc_parse` | `lexer.go`, `parser.go`, `printer.go` (`vanta fmt`) |
| (shared helpers) | `permissions.go` (`ValidatePermissionPath`, used by the parser for `permissions {}` blocks) |

Entry points exported for the driver/backends: `ParseSource`, `LexAll`,
`FormatSource`, `FormatProgram`, `SetDynWant`, plus the `VType` constructors
(`ListOf`, `OptionOf`, `FnType`, …) and compatibility predicates
(`Compatible`, `FnCompatible`, `IsConcrete`, `CptrString`, …).

## Remaining phases (not yet extracted)

| Rust crate | Files (current root home) | Blocker |
|---|---|---|
| `rustc_hir_typeck` | ✅ `checker.go`, `consteval.go`, `lang_rules.go`, `option_sema.go`, `spawn_borrow.go`, `alias*.go`, `disjoint*.go` | moved with the runtime core (below) |
| verifier / const-eval | ✅ `verifier*.go` | moved; `bce.go` stays in main (reads opt/transpiler structs) |
| runtime core | ✅ `value.go`, `sandbox.go`, `permissions_manifest.go`, `builtins.go`, `stdlib2.go`, `nethttp.go`, `interpreter.go`, `interp_drop.go`, `vm.go`, `vm_matchctl.go`, `compiler.go` (bytecode), `debugger.go`, `option_rt.go` | moved together: CallCtx methods live in sandbox/permissions, IFunc/VMFunction in interpreter/VM |
| `rustc_mir::interpret` | `interpreter.go`, `vm*.go`, `compiler.go` (bytecode), `value.go` | `CallCtx` method surface |
| codegen backends | `transpiler*.go`, `prelude*.go`, `opt_*.go` | read checker/verifier registries directly |
| `rustc_driver` | `main.go`, `build.go`, `diag.go`, `mcp.go`, `lsp.go`, `test_runner.go` | moves last, to `src/vanta/` |

Phase 2 execution note: the checker/verifier extraction required moving
the runtime core it depends on (`Value`/`CallCtx` in `value.go` +
`sandbox.go`/`permissions_manifest.go`, `IFunc`/`VMFunction`/`Env`/
`Chunk` type definitions in interpreter/VM/bytecode files, and the
builtin tables in `builtins.go`) in the same step — done behind the
`compiler_shim.go` alias surface. Remaining in `package main`:
`bce.go` (reads opt/transpiler internals) and the codegen backends +
CLI driver below.
