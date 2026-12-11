# mcp

A Model Context Protocol client and a minimal server helper, over
newline-delimited JSON-RPC 2.0 on stdio. The client drives real
servers (`vanta mcp` itself is exercised by this package's tests);
the server helper exposes Vanta functions as tools.

```
vanta get mcp
```

## Client

```vanta
import "mcp"

let names = mcp.list_tools(["vanta", "mcp"])          // ["vanta_check", ...]
let r = mcp.call_tool(["my-server"], "add", {"a": 2, "b": 3})
print(mcp.result_text(r))                              // tool text content
print(r["structuredContent"])                          // {"sum": 5} when present
```

How the transport works: the stdlib `proc` module has no interactive
stdin pipe, so each client call is one **batch session** — requests
(initialize, `notifications/initialized`, then your request) are
written to a spool file and the server runs with it as stdin
(`server < spool`); response lines are parsed in order. MCP servers
answer in order, so pipelining is safe for well-behaved servers.
`mcp.run_batch(argv, lines)` is the general form.
`mcp.find_vanta_bin()` locates a `vanta` binary via `$VANTA_BIN`,
`./vanta`, then PATH.

Pure helpers (unit-tested, no subprocess): `build_initialize`,
`build_tools_list`, `build_tools_call`, `build_notification`,
`parse_message`, `result_of` (throws with the server's error),
`find_response`, `tool_names`, `result_text`, `shell_quote`.

## Server

```vanta
import "mcp"

let tools = [
    mcp.tool("add", "Add two integers", {"type": "object"}, fn(args: any) -> any {
        return {"sum": int(args["a"] ?? 0) + int(args["b"] ?? 0)}
    }),
]
mcp.serve_stdio(tools)
```

`initialize`, `ping`, `tools/list` and `tools/call` are handled; a
handler's return value becomes the text content (JSON-encoded unless
it is already a string) plus `structuredContent` when it is a
map/list. A throwing handler becomes a result with `isError: true`.
Unknown methods/tools are JSON-RPC errors (-32601/-32602).
`mcp.serve(tools, lines)` is the pure, testable form of the loop;
`examples/echo_server.vt` is a runnable server.

Note: `serve_stdio` uses `io.readline`, which `--opt` does not support
yet; the client batch transport and pure `serve` work on all backends.

## Tests

`mcp_test.vt` covers the pure builders/dispatch with a fixture tool
table, and — when a `vanta` binary is reachable (`$VANTA_BIN`, `./vanta`
in the working directory, or PATH) — drives that binary's `vanta mcp`
server (`tools/list`, `vanta_format`, `vanta_check`) and the
`examples/echo_server.vt` fixture server over real subprocesses.
Without a reachable binary the integration tests pass trivially and
only the pure tests assert anything; that is deliberate, since
`go test` builds no `./vanta` binary.
