# Self-hosting assessment

Goal (Roadmap §09, long-term): compile Vanta with a Vanta-written
compiler, bootstrapped from the current Go implementation.

## Where the compiler stands today

| Component | Implementation | Size (approx.) |
|---|---|---|
| Lexer | Go (`compiler/lexer.go`) | ~660 lines |
| Parser + AST | Go (`compiler/parser.go`, `compiler/ast.go`) | ~2,700 lines |
| Checker | Go (`compiler/checker.go` + friends) | ~9,000 lines |
| Verifier | Go (`compiler/verifier*.go`) | ~5,000 lines |
| Interpreter / VM / bytecode | Go (`compiler/interpreter.go`, `vm.go`, `compiler.go`) | ~12,000 lines |
| Native codegen | Go transpiler + Go prelude template | ~8,000 lines |
| `--opt` codegen | Go → C11 runtime templates | ~25,000 lines |

## What self-hosting needs first

1. **Language completeness for compiler code.** The frontend is
   metaprogramming-heavy (tree walks, symbol tables, string building).
   Vanta already supports the needed surface (structs/enums, generics,
   closures, pattern matching, maps/lists/sets, fibers), but a
   self-hosted checker will exercise it far harder than user code.
   Gaps found along the way (see `docs/packages-friction.md`) should be
   fixed in that order.
2. **A bootstrap subset.** Stage 0 (written in today's Vanta, compiled
   by today's Go-built `vanta`): lexer + parser + AST + pretty-printer,
   emitting *Go source* (the native backend's output form). This fits
   entirely in the currently supported language and needs no
   self-hosted checker yet — correctness is diffed against the Go
   implementation's output on the full test corpus.
3. **Stage 1:** the checker (types, scopes, borrow/ownership) in
   Vanta, diffed against Go-checker verdicts on the corpus
   (the differential fuzzer already provides the harness shape).
4. **Stage 2:** bytecode compiler + VM in Vanta, or direct-to-Go
   emission as the permanent backend (the native transpiler's output
   is already a complete compiled form — a self-hosted frontend
   emitting Go may be the pragmatic end state, with `--opt` remaining
   a Go-implemented C emitter until its templates are ported).
5. **Stage 3 (optional):** verifier port; `--opt` C templates port.

## Known blockers / risks

- **C runtime templates** (~25k lines of generated-template Go in
  `opt_*.go`): porting is mechanical but large; do last.
- **Native prelude** (a full Go runtime as a string template in
  `prelude.go`): a self-hosted transpiler can reuse the template
  verbatim — it is already target-language source, not compiler logic.
- **Performance of the bootstrap compiler** itself doesn't matter
  initially; correctness parity (byte-identical diagnostics/artifacts
  where claimed) is the gating metric, enforced by differential tests.
- **`bce.go`** depends on opt/transpiler internals by design and would
  be re-expressed against the self-hosted checker's facts.

## Recommendation

Sequence Stage 0→1 (lexer/parser, then checker) as ordinary packages
under `compiler/selfhost/` in this repo, each differentially tested
against the Go implementation, before any flag-day. Estimate: Stage 0
is weeks of focused work; full self-hosting is a multi-quarter project
that should only start once the language surface above has stabilized.
