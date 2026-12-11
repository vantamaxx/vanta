# compiler/ — Vanta compiler crates (Rust `compiler/` analogue)

Status: **planned home**. Today the compiler is a single Go `package main`
at the repository root (117 files). This directory documents the target
crate split, mirroring rustc's organization; extraction is phased because
checker internals (`VType`, scopes, alias/disjoint sets) are reached
directly by every backend.

| Rust crate | Vanta files (current root home) |
|---|---|
| `rustc_middle` (shared AST + types) | `ast.go`, `checker.go` (`VType`), `span` in `ast.go` |
| `rustc_parse` | `lexer.go`, `parser.go`, `printer.go` (`vanta fmt`) |
| `rustc_hir_typeck` | `checker*.go`, `lang_rules.go`, `option_sema.go`, `spawn_borrow.go`, `alias*.go`, `disjoint*.go` |
| `rustc_const_eval` / verifier | `verifier*.go`, `bce.go`, `consteval*.go`, `verifier_proof.go` |
| `rustc_mir::interpret` | `interpreter.go`, `vm*.go`, `compiler.go` (bytecode), `value.go` |
| `rustc_codegen_cranelift` | `transpiler*.go`, `prelude*.go` (native Go backend, `--native`) |
| `rustc_codegen_llvm` | `opt_*.go` (C11/LLVM `--opt` backend), `opt_bigint.go` |
| `rustc_driver` | `main.go`, `build.go`, `diag.go`, `mcp.go`, `lsp.go`, `test_runner.go` (→ future `src/vanta/`) |

Extraction order: (1) `rustc_middle`+parse into `package compiler` with
type-alias shims at root; (2) checker; (3) interpret/vm; (4) codegen
backends; (5) driver into `src/vanta/`. See `docs/repo-layout.md`.
