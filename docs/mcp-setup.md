# Connecting coding agents to Vanta over MCP

`vanta mcp` is a stdio MCP server (newline-delimited JSON-RPC,
protocol `2025-03-26`). Point your agent at it and it gets the full
toolchain as structured tools — no terminal scraping. Schemas are
documented in [mcp-tools.md](mcp-tools.md); envelope version
`vanta-mcp/1`.

## Claude Code

```json
{
  "mcpServers": {
    "vanta": {
      "command": "vanta",
      "args": ["mcp"]
    }
  }
}
```

Add via CLI: `claude mcp add vanta -- vanta mcp`

## Codex

In `~/.codex/config.toml`:

```toml
[mcp_servers.vanta]
command = "vanta"
args = ["mcp"]
```

## Gemini CLI

In `.gemini/settings.json` (project) or `~/.gemini/settings.json`:

```json
{
  "mcpServers": {
    "vanta": {
      "command": "vanta",
      "args": ["mcp"]
    }
  }
}
```

Use an absolute path to the `vanta` binary in `command` if it is not on
the agent's PATH. Verify with the agent's MCP list command — you should
see `vanta_check`, `vanta_test`, `vanta_symbols`, `vanta_run`,
`vanta_format`, `vanta_verify`, `vanta_docs`, `vanta_build`, and
`vanta_repair`, plus the `vanta://spec` resource.

## Recommended agent workflow

1. `vanta_verify` — diagnostics + proof obligations (proven / violated /
   unknown with explanations). Unknown ≠ proven: runtime checks remain.
2. `vanta_repair` (dry-run) — structured patches with `sourceSha256`;
   re-issue with `apply: true` only for machine-applicable patches.
3. `vanta_check` — recheck; empty diagnostics means clean.
4. `vanta_run` — sandboxed by default (no net/proc/write/ffi); pass
   `sandbox: false` only for trusted local programs.
5. `vanta_build` — `opt` | `native` | `bytecode`, no silent fallback.
