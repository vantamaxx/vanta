# compiler/ — Vanta compiler package (Rust `compiler/` analogue)

Status: **Phase 1 shipped** — this is a real Go package (`package compiler`),
verified by `go test ./compiler/`. The rest of the toolchain in root
`package main` uses it through alias shims in `compiler_shim.go`, so
existing call sites are unchanged.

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
| `rustc_hir_typeck` | `checker.go`, `lang_rules.go`, `option_sema.go`, `spawn_borrow.go`, `alias*.go`, `disjoint*.go` | checker + `consteval.go` need `Value`, whose `CallCtx` methods live in the runtime (`builtins.go`, interpreter, VM) — Go forbids methods on a foreign type across packages |
| verifier / const-eval | `verifier*.go`, `bce.go` (`bce.go` also reads opt/transpiler structs, so it stays with the backends) | same `Value`/`CallCtx` split |
| `rustc_mir::interpret` | `interpreter.go`, `vm*.go`, `compiler.go` (bytecode), `value.go` | `CallCtx` method surface |
| codegen backends | `transpiler*.go`, `prelude*.go`, `opt_*.go` | read checker/verifier registries directly |
| `rustc_driver` | `main.go`, `build.go`, `diag.go`, `mcp.go`, `lsp.go`, `test_runner.go` | moves last, to `src/vanta/` |

**Next step for Phase 2** (attempted and reverted — see git history):
split `value.go` into pure data types (stay movable to `compiler/`) vs
`CallCtx` runtime hooks (behind an interface the backends implement), then
move checker+verifier. Until that split, `checker.go`/`verifier*.go` stay
in `package main` and reach `VType` through the shim aliases.
