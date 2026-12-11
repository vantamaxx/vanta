# sandbox

Permission manifests and a subprocess runner for running Vanta programs
under a declared policy: generate a deterministic manifest, hand it to
`vanta run --sandbox <manifest-file>`, and get structured results
(including honest "the CLI rejected the flag" reporting).

```
vanta get sandbox
```

## Status: manifest + runner today, enforcement pending

The `vanta` CLI at the commit this package was written against
(b2e2370) does **not** accept `--sandbox` — it treats the flag as a
program path and the run fails. This package therefore does not
pretend to enforce anything on its own: `run_sandboxed` classifies
that rejection as `unsupported: true, denied: false`. When the CLI
gains `--sandbox <manifest-file>` enforcement, the same calls return
the program's real output and `denied: true` for policy rejections.
Until then, treat the manifest text and flags as the contract this
package offers the future CLI, and generate them now so tooling and
policy review can happen ahead of enforcement.

## Usage

```vanta
import "sandbox"

let p0 = sandbox.new_policy("etl")                  // deny everything, 30s
let p1 = sandbox.allow_network(p0, ["api.example.com"])
let p = sandbox.writable(sandbox.read_only(p1, ["/tmp/in"]), ["/tmp/out"])
print(sandbox.manifest(p))
// # vanta sandbox manifest v1
// name: etl
// network: allow
// net_allow: api.example.com
// fs_read: /tmp/in
// fs_write: /tmp/out
// env_allow:
// exec: deny
// timeout_seconds: 30

let r = sandbox.run_sandboxed(["vanta", "run", "etl.vt"], p)
print(r.status, r.denied, r.unsupported)
```

| Function | Notes |
| --- | --- |
| `new_policy(name)` | deny network/exec, empty allows, 30s |
| `allow_network/deny_network`, `read_only`, `writable`, `allow_env`, `allow_exec`, `with_timeout` | policy copies |
| `manifest(p)` | deterministic v1 text |
| `parse_manifest(text)` | inverse; throws naming the bad line |
| `sandbox_flags(policy)` | real CLI gates: `--sandbox` + `--allow-net`/`--allow-proc`/`--allow-write`/`--time-limit` per policy (FFI never allowed) |
| `sandboxed_argv(argv, policy)` | inserts flags after the subcommand |
| `write_manifest(p)` | fresh temp file; caller removes it |
| `run_sandboxed(argv, p)` | `SandboxResult{status, stdout, stderr, denied, unsupported, manifest}` |
| `result_json(r)` | JSON rendering for logs/reports |

Manifest fields: `name`, `network` (allow/deny), `net_allow` hosts,
`fs_read`, `fs_write`, `env_allow` variables, `exec` (allow/deny),
`timeout_seconds`. Comment (`#`) and blank lines are ignored by the
parser; unknown keys are an error.
