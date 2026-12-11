# library/ — Vanta standard library (Rust `library/` analogue)

Status: **planned home**. Today the Go-implemented standard library lives
in root `package main` files; the self-hosted (Vanta-written) library
already lives in `packages/` at the repo root, like Rust's in-tree crates.

| Rust | Vanta |
|---|---|
| `library/std` | `builtins.go`, `stdlib*.go`, `nethttp.go`, `value.go` (Go runtime) |
| `library/core`/`alloc` | `prelude*.go` (native-backend runtime template) |
| official crates (`test`, `proc_macro`, …) | `packages/`: cli, csv, router, linalg, log, testkit, sqlite, blas |
| `library/std/src/sys` | `opt_sys_codegen.go`, `opt_rt_*.go` (per-backend syscalls) |

Extraction follows the compiler split in `docs/repo-layout.md`: once
`interpreter`/`vm` move to the `compiler` package, the runtime files above
become `package library` and `packages/` stays as-is (it is already
separate Vanta source, fetched by the package manager).
