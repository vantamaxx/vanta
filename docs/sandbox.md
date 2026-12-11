# Sandbox & permission manifests

Vanta programs can run restricted, in two layers that compose:

1. **CLI sandbox flags** (operator-enforced):
   `vanta run --sandbox [--allow-net] [--allow-proc] [--allow-write]
   [--allow-ffi] [--mem-limit <MB>] [--time-limit <sec>] <file.vt>`
   Specifying any sandbox flag activates the sandbox; each capability
   is denied unless its `--allow-*` flag is present. `--opt` builds get
   `RLIMIT_CPU`/`RLIMIT_AS` plus compile-time guards; `--native` gets
   permission globals plus the same rlimits; bytecode embeds the
   config so a built binary keeps its policy.

2. **In-language manifest** (program-declared, can only narrow):

   ```vanta
   permissions {
       fs.read("./data")
       fs.write("./output")
       network.none
       subprocess.none
       ffi.none
   }
   ```

   Must be the first declaration in the file. Directives:
   `fs.read("<relative-path>")`, `fs.write("<relative-path>")`
   (repeatable roots), and `network` / `subprocess` / `ffi` set to
   `.none` or `.all`. Paths must be relative, forward-slash, and free
   of `..` escapes (checked at compile time). Capabilities the block
   omits default to denied. Effective rights are the **intersection**
   of the manifest and the CLI flags: a manifest can never grant what
   `--sandbox` denies, and CLI flags can never widen a manifest. With
   no manifest and no sandbox flags, behavior is unchanged.

Denials are structured: runtime message `sandbox: ... denied` and, under
`--json`, code `VANTA092` with `capability` + `path` fields. Resource
limits (`--mem-limit`, `--time-limit`, plus the MCP runner's output cap)
kill the program uncatchably — user `try/catch` cannot swallow them.

Honest limits: fs roots are lexical prefix checks on the requested path
(symlink escapes are not resolved — run untrusted code in an OS sandbox
or container for hard isolation); `--opt` enforces net/proc/write/ffi
gates and rlimits, and rejects fs-root manifests it cannot enforce in
generated C rather than silently allowing them.

Example: `examples/sandbox.vt` (run from the repo root).
