# MCP tools (`vanta mcp`, envelope `vanta-mcp/1`)

Every `tools/call` result separates program **stdout** from
**diagnostics/stderr** and returns machine-readable fields. Tool
results carry both a text rendering and `structuredContent`.

## Diagnostics shape (vanta_check / vanta_verify)

```json
{
  "severity": "error",
  "code": "VANTA010",
  "message": "undefined variable 'couter' (did you mean 'counter'?)",
  "file": "main.vt", "line": 2, "col": 7,
  "byteSpan": [23, 23],
  "expected": "int", "actual": "string"
}
```

`code` is the stable `VANTA0xx` code from `--json` diagnostics;
`expected`/`actual` appear when the message carries them.

## Tools

| Tool | Inputs | structuredContent |
|---|---|---|
| `vanta_check` | `source` xor `file` | `{diagnostics[]}` — empty = clean |
| `vanta_verify` | `source` xor `file` | `{schema, diagnostics[], obligations[], proofSummary{proven,unknown,violated}}`; obligations carry `kind/status/detail/explanation/span` |
| `vanta_docs` | `name`, optional `source`/`file` | `{name, kind: declaration|builtin, signature, doc, file, line}` |
| `vanta_symbols` | `source` xor `file` | `{symbols[{name,kind,line}]}` |
| `vanta_run` | `source` xor `file`, `backend: interp|fast`, `args[]`, `timeoutMs`, `sandbox` (default `true`) | `{stdout, stderr, backend, timedOut, sandbox, exitCode, error?}` — output bounded to 64KiB |
| `vanta_test` | `path` (default `.`) | `{exitCode}` + bounded combined output in text |
| `vanta_format` | `source` | `{formatted}` |
| `vanta_build` | `file`, `backend: opt|native|bytecode` (default `opt`), `output` (default temp) | `{backendRequested, output, exitCode, built, stdout, stderr}` |
| `vanta_repair` | `source` xor `file`, `apply` (default false) | vanta-fix/1: `{sourceSha256, patches[{code,kind,span{startByte,endByte,start,end},replacement?,reason,message}], applied, rolledBack?}` |

## Semantics notes

- `vanta_run` is **restricted by default**: deny-all sandbox (no
  network, subprocesses, writes, or FFI) with time/output limits.
  Proven/unknown proof obligations never disable runtime checks.
- `vanta_repair` without `apply` never writes. With `apply: true`
  (file mode only) machine-applicable patches are written only after
  the patched source rechecks clean of their originating diagnostics
  and introduces no new ones; otherwise the original is retained.
- `vanta_build` never falls back silently: the requested backend is
  reported, and failures surface their exit code and stderr.

Contract tests: `mcp_test.go` + `mcp_tools_test.go`
(`go test -run TestMCP`).
