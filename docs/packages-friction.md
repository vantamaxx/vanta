# Language friction found while writing the official packages

Every awkward idiom, checker false positive or false negative, crash and
backend disagreement hit while writing `packages/` (cli, router, linalg,
log, testkit, csv, and later schema, eval, agent, llm, mcp, sandbox,
tensor, vector), most severe first. Each has a minimal repro. Items
marked **fixed** were small, local fixes made in the same change; they are
covered by `TestPackageCompilerFixes` and `TestPackagesIndex` in
`packages_test.go`; items verified in the 2026-12-13 backend-consistency
review are additionally covered by the `TestP0*` tests in
`backendparity_p0_test.go` (each such item carries a "Verified
2026-12-13" note). Everything else is open, and the packages work around
it.

Backends: interp = `--interp`, VM = default, native = `--native`/`build
--native`, opt = `--opt`.

## Crashes and wrong results

1. **fixed — interp: any module that imports a module deadlocks.**
   `importMu` was not reentrant, so loading `m.vt` that does `import
   "math"` hung forever.
   ```
   // m.vt
   import "math"
   fn f() -> float { return math.sqrt(4.0) }
   // main.vt
   import "m"
   print(m.f())          // interp: hangs
   ```

2. **fixed — VM: builtins called inside a module function fail with
   "cannot call none".** Module globals were prefixed, so `print` inside
   `m.vt` resolved to an undefined `m.print`.
   ```
   // m.vt
   fn p() { print("p ok") }
   // main.vt
   import "m"
   m.p()                 // VM: cannot call none
   ```

3. **fixed — `vanta get` from a registry entry with `dir` vendored the whole
   repository.** The subdirectory was copied over the clone root and
   everything else was kept, so `vanta get cli` from a monorepo index
   produced `vendor/cli/{cli.vt, packages/..., main.go, ...}`. It now
   vendors only the subdirectory.
   ```
   {"packages":{"cli":{"latest":"0.1.0","versions":{"0.1.0":{"vcs":"<repo>","dir":"packages/cli"}}}}}
   VANTA_REGISTRY=index.json vanta get cli && ls vendor/cli   # had packages/ and every root file
   ```

4. **fixed — `Some(x)` patterns disagree across all four backends.** A value
   returned as `return x` from a `-> int?` function, or read from a map,
   does not match `Some(n)` on interp or VM. Native matches the first and
   crashes on the second, and opt matches both.
   ```
   fn f(x: int) -> int? {
       if x > 0 { return x }
       return none
   }
   let m: map<string, int> = {"a": 1}
   for v in [f(1), m["a"]] {
       match v {
           Some(n) => print("some", n),
           none => print("none"),
           _ => print("neither"),
       }
   }
   // interp/VM: neither neither
   // native:    some 1, then "type assertion failed: expected main.VOption, got int"
   // opt:       some 1 some 1
   ```
    Verified 2026-12-13: interp/VM/native now agree (`some 1` twice). Remaining divergence: `--opt` rejects `Some` patterns on a dynamically typed scrutinee with a clean unsupported error (exit 3); typed option matching works everywhere (`TestP0SomeOnDynamicRejectedInOpt`).
5. **fixed — native: `copy()` of an `array<f64>` returned the same backing
   array**, so mutating the copy changed the original. Values were wrong
   with no error.
   ```
   import "array"
   let a = array.f64([1.0, 2.0])
   let mut b = copy(a)
   b[0] = 9.0
   print(a[0], b[0])     // native printed 9 9
   ```

6. **fixed — native: `==` on structs reached through `any` compared
   pointers** whenever a field was a list.
   ```
   struct Box { name: string, items: list<int> }
   let x: any = Box(name: "b", items: [1, 2])
   let y: any = Box(name: "b", items: [1, 2])
   print(x == y)         // native printed false
   ```

7. **fixed — `None =>` in a match is a catch-all binding, not the none
   pattern.** The real pattern is lowercase `none`. Nothing warns, so the
   arm silently matches everything.
   ```
   fn f(x: int) -> int? { if x > 0 { return x } return none }
   match f(5) {
       None => print("None arm caught 5"),   // runs on every backend
   }
   ```
    Verified 2026-12-13: fixed — the checker now rejects a bare capitalised `None` pattern with `unknown pattern 'None': did you mean \`none\`?` on every backend.
8. **fixed — `??` binds looser than `==`, and `assert` accepts any truthy
   value**, so a natural test line passes whatever the value is. (Several
   router tests were vacuous until this was noticed.)
   ```
   let m: map<string, string> = {"k": "v"}
   assert(m["k"] ?? "" == "something else")   // passes: parsed as m["k"] ?? ("" == ...)
   print("assert passed")
   // opt additionally fails to compile it: incompatible operand types ('VStr' and 'int')
   ```
    Verified 2026-12-13: fixed — `m["k"] ?? "" == "something else"` now fails the assertion on every backend (it parses as `(m["k"] ?? "") == "something else"`); no backend accepts it vacuously.
9. **fixed — a top-level function named like an imported module silently
   shadows the module** inside that file. The checker accepts it, and every
   backend fails at runtime. (The router's `json` helper had to be named
   `json_response`.)
   ```
   import "json"
   fn json(v) -> string { return json.stringify(v) }
   print(json([1]))      // fn has no method 'stringify'
   ```
    Verified 2026-12-13: fixed — the checker rejects a top-level function sharing an imported module's name (`function 'json' has the same name as the module imported at line 1 … rename it, or import … as …`).
10. **fixed — the checker accepts members that a stdlib module does not
    have.**
    ```
    import "array"
    let a = array.nope([1.0])   // vanta check: ok; every backend fails at runtime
    ```
    Verified 2026-12-13: fixed — unknown stdlib members are checker errors on every backend (`module array has no member 'nope' (it has: …)`).
11. **fixed — calling a function before its definition in top-level code**
    passes the checker, fails on interp and VM, and works on native and opt.
    ```
    print(g())
    fn g() -> int { return 1 }
    // interp: undefined variable 'g'   VM: cannot call none   native/opt: 1
    ```
    Verified 2026-12-13: fixed — calling a function before its definition in top-level code prints `1` on interp/VM/native/opt (guarded by `TestP0StaleFrictionGuards`).
12. **fixed — interp/VM: `len()` of a `&mut list` parameter fails at
    runtime.** Native and opt accept it, and so does the checker.
    ```
    fn f(out: &mut list<int>) -> void {
        out.push(len(out))   // interp/VM: len expects string, list, map, or array, got ref
        return
    }
    let mut xs: list<int> = [7]
    f(&mut xs)
    print(xs)                // native/opt: [7, 1]
    ```
    Workaround: `len(*out)`.
    Verified 2026-12-13: fixed — `len()` of a `&mut list` parameter works on interp/VM (and everywhere else).
13. **fixed — VM: `continue` inside a match arm is rejected** with
    "'continue' outside a loop". Interp, native and opt run it.
    ```
    for i in [1, 2, 3] {
        match i {
            2 => { continue },
            _ => print(i),
        }
    }
    ```
    Verified 2026-12-13: fixed — VM no longer rejects `continue` inside a match arm; all backends print `1` then `3`.
14. **fixed — VM: `exit(n)` inside a module function** was reported as an
    internal VM error instead of exiting with status n.
    ```
    // m.vt
    fn quit() { exit(3) }
    // main.vt
    import "m"
    m.quit()             // VM: internal error, exit status 1
    ```

15. **fixed — interp: an empty function body `fn noop() {}`** was treated
    as an extern with no implementation ("extern function has no default
    implementation").

## Native backend compile failures (generated Go does not build)

16. **fixed — a `match` used as a statement** (top level, or anywhere its
    value is discarded) declared an unused Go temporary: `declared and not
    used: __vt3`.
    ```
    fn f(x: int) -> Result<int, string> { if x > 0 { return Ok(x) } return Err("neg") }
    match f(1) {
        Ok(v) => print(v),
        Err(e) => print(e),
    }
    ```

17. **fixed — indexing or assigning an `array<f64>` struct field** failed
    with "cannot index array" or "cannot assign index on array".
    ```
    import "array"
    struct Grid { n: int, data: array<f64> }
    fn bump(g: &mut Grid) -> void { g.data[1] = g.data[1] + 1.5 }
    ```

18. **fixed — `!xs.contains(x)`** produced invalid Go (`!` applied to `any`).

19. **fixed — a function whose last statement calls a `-> void`
    function** produced "f() (no value) used as value".
    ```
    fn say(s: string) -> void { print(s) }
    fn shout() { say("x") }
    ```

20. **fixed — `"[" + join(xs, ",")`** produces invalid Go (`mismatched types
    string and any`). The `xs.join(",")` method form works.
    Verified 2026-12-13: fixed — `"[" + join(xs, ",")` builds and runs on native (and every backend).
21. **fixed — `json.stringify` of a struct throws** "cannot encode main.S_P"
    at runtime. This is why testkit's struct diffs report the whole value on
    native.
    ```
    import "json"
    struct P { x: int }
    print(json.stringify(P(x: 1)))   // interp/VM: {"x":1}
    ```
    Verified 2026-12-13: fixed — native `json.stringify` of a struct prints `{"x":1}` like the other backends.
22. **fixed — native prints and names structs differently.** `type(P(x:
    1))` is `main.S_P` (`P` elsewhere), and `print(P(s: "hi"))` shows
    `P(s: hi)` without the quotes the other backends print.

## `--opt` gaps
    Verified 2026-12-13: fixed — native `type(P(x: 1))` is `P` and struct printing is quoted identically (`P(s: "hi")`) on all backends.

23. **fixed — `--opt` loads user modules.** An earlier `--opt` rejected
    every user module ("module "m" is not yet supported in --opt"), which
    is why linalg shipped `tools/amalgamate.vt`. The optimized backend now
    flattens imports before code generation (`opt_modules.go`:
    `optFlattenImports`, called from `compileOptArtifact` and
    `TranspileOptCEx`, so `run --opt`, `build --opt` and `test --opt` all
    resolve relative (`./mod.vt`), bare (`import "mod"`) and vendored
    (`vendor/<pkg>/<pkg>.vt`) imports via `ResolveImportPath`, including
    multi-level chains, and the flattened program is then checked exactly
    as on the other backends. `TestPackageLinalgOpt` now runs linalg's
    tests directly under `--opt`, and
    `TestOptModulesRunBuildTestEntryPoints` locks in byte-identical
    interp/VM/opt/native-build output for a relative+vendored fixture; the
    amalgamation tool is kept only as a general-purpose single-file
    inliner. Two module shapes still diverge under `--opt` (clean errors,
    not silent miscompiles): two modules defining the same struct/enum
    type name (the flattened program has one global type namespace;
    `--native` rejects this too, while interp/VM accept it), and import
    cycles (rejected with `import cycle through ...`; the VM tolerates
    them).

24. **open — `--opt` code generation errors on valid programs:**
24. **fixed — `--opt` code generation errors on valid programs:**
    ```
    print(float("2.5") + 1.0)                 // C: operand of type 'VStr' where arithmetic ... required
    struct C { flags: list<string> }
    impl C { fn add(self, f: string) -> C { let mut c: C = self; c.flags.push(f); return c } }
                                              // C: initializing 'S_C' with ... 'S_C *'
    import "array"
    fn f(x: &mut array<f64>) { x[1] = 2.0 }   // "type any is not yet supported" (fine with -> void)
    ```
    Verified 2026-12-13: fixed — all three sub-cases now run under `--opt`: `float("2.5") + 1.0`, a method building on `let mut c: C = self` (the return value is correct on every backend; whether the caller's original observes a push through the shared list remains the documented shared-storage caveat in AGENTS.md), and `&mut array<f64>` parameters with or without `-> void`.
25. **fixed — `--opt` lacks `eprint`, `exit`, `args`, `type`, `str` in
    some positions, `.chars()`, `join` and the `json` module.** The csv,
    cli, log and router packages cannot run under `--opt` for these reasons.
    (The `vanta test --opt` harness reports failure by throwing, because
    `exit` is unavailable; user-module loading itself is fixed — see 23.)

## Checker false positives and type-system gaps
    Verified 2026-12-13: fixed — `eprint`, `exit`, `args`, `type`, `str`, `.chars()`, free `join` and the `json` module all work under `--opt` (guarded by `TestP0OptFreeFunctionForms` for the related free forms).
26. **fixed — `self` is `any` inside methods**, so field types are lost and
    typos are not caught.
    ```
    struct P { name: string }
    impl P { fn a(self) -> string { return self.name + "!" } }
    // operator + requires two numbers or two strings, got any and string
    ```
    Workaround used throughout: `let me: P = self`.
    Verified 2026-12-13: fixed — `self` is typed in methods (`self.name + "!"` checks and runs on every backend).
27. **fixed — qualified type names are a parse error**, and imported struct
    and enum names leak into the importer unqualified, where they can
    collide.
    ```
    import "m"                                 // m.vt: struct Point { x: int }
    fn f(p: m.Point) -> int { return p.x }     // expected ')', found "."
    ```
    Packages are therefore used as `fn h(req: Request) -> Response`, which
    reads as if the types were local.
    Verified 2026-12-13: fixed — qualified type names parse when the module is imported (`fn f(p: m.Point)` works on every backend; without the import the checker says so).
28. **fixed — elements of a recursive struct field are `any`.**
    ```
    struct Node { name: string, kids: list<Node> }
    fn names(n: Node) -> string {
        let mut s = n.name
        for k in n.kids { s = s + "/" + k.name }   // got string and any
        return s
    }
    ```
    Verified 2026-12-13: fixed — iterating `list<Node>` inside `Node`'s own methods keeps the element type (`TestP0RecursiveStructIteration`).
29. **fixed — a `-> void` function ending in `xs.push(...)` is rejected**:
    "function should return void, last expression has type list<string>".
    Workaround: an explicit `return`.
    ```
    fn f(xs: &mut list<string>) -> void {
        xs.push("a")
    }
    ```
    Verified 2026-12-13: fixed — a `-> void` function ending in `xs.push(...)` checks and runs on every backend.
30. **fixed — errors found while checking an imported module show a code
    snippet from the importing file** at the same line number.
    ```
    // m4.vt
    fn bad() -> int {
        return "x"
    }
    // main.vt (line 2 is empty)
    import "m4"

    print(m4.bad())
    // m4.vt:2:5: return type mismatch ... followed by main.vt's empty line 2
    ```
    Verified 2026-12-13: fixed — diagnostics in imported modules show that module's own source line (`m4.vt:2:5` with m4's line 2; guarded by `TestP0ImportedModuleErrorSnippet`).
31. **fixed — `for x in a` over an `array<f64>` is rejected** ("cannot
    iterate over array<f64>"). Workaround: `for i in 0..len(a)`.
    Verified 2026-12-13: fixed — `for x in a` over an `array<f64>` works on every backend.
32. **open — a function returning an opaque stdlib value cannot be
    annotated**, because there is no spelling for `http-server` or
    `http-response`. So `router.serve(...)` returns `any`, and callers
    write `str(srv.addr())`.

## Tooling and library gaps

33. **fixed — `vanta test` and `vanta test .` found no tests**, because the
    walk skipped its own root `.` as a dot-directory.

34. **open — the `http` module drops information routers need.**
    `http.listen` requests carry the path without its query string and only
    the first value of each header, and the client has only `get` and
    `post` (no PUT/DELETE/PATCH, no custom method). router documents the
    empty `req.query` for served requests.

35. **fixed — `vanta run file.vt -- a b` passes the `--` through** to the
    program, so `args` is `["--", "a", "b"]` and a CLI parser treats
    everything after it as positional.
    Verified 2026-12-13: fixed — `vanta run file.vt -- a b` passes `args == ["a", "b"]` (the `--` is consumed) on run/interp/opt.
36. **open — `--verify` reports intentional contract violations in
    tests.** A test that checks `divide(1, 0)` throws must hide the zero
    (`divide(1, int("0"))`) to keep `vanta check --verify` clean.

37. **open idioms that cost lines in every package:** map indexing returns
    an option, so `m[k] ?? default` appears everywhere. There are no default
    or keyword parameters (log uses `.with(k, v)` chaining, cli uses
    builder methods). There is no `f64` zeros constructor (`array.zeros` is
    i64), so linalg builds vectors with `push`. Builder methods must start
    with `let mut c: T = copy(self)`. `copy()` returns `any`, so every copy
    needs a type annotation.
    Verified 2026-12-13 (partial): `copy()` results no longer need a type annotation to use typed fields (`let q = copy(p); q.x` works everywhere). The remaining idioms (option-returning map indexing, no default/keyword parameters, i64-only `array.zeros`) are language-design items, still open.
38. **fixed — native: a free-function call statement inside a `catch` block
    of a non-void function** makes the generated Go fail with "too many
    return values … want ()": the transpiler emits the function's
    control-flow return inside the deferred recover closure. Found in
    `packages/mcp` (batch-session spawn) and `packages/sandbox`
    (manifest-run spawn); both work around it by recording the error in
    the catch, cleaning up after the try, and throwing afterwards.
    ```
    fn f() -> int {
        let mut r = 0
        try { r = 1 } catch e { cleanup() }   // statement call in catch
        return r
    }
    // native build: main.go: too many return values, have (int64), want ()
    ```
    Verified 2026-12-13: fixed — a free-function call statement inside a `catch` block of a non-void function builds and runs on native.
39. **fixed — native: `array<f64>.to_list()` does not exist** ("array has no
    method 'to_list'") although interp and VM accept it. `packages/tensor`
    builds its list result with an explicit loop instead.
    Verified 2026-12-13: fixed — `array<f64>.to_list()` exists on native (and everywhere).
40. **fixed — an empty `catch` block neither catches nor survives `vanta
    fmt`.** On the VM the error still propagates, and the formatter drops
    the empty clause entirely, leaving a bare `try`. Workaround: give the
    catch a body that records the error in a variable.
    ```
    try { throw "x" } catch e {
    }
    // VM: thrown: x propagates; after fmt the catch is gone
    ```
    Verified 2026-12-13: fixed — an empty `catch` block catches on interp/VM/native/opt like everywhere else, and `vanta fmt` retains the clause (`TestP0EmptyCatchAndFinally`).
41. **open — stdlib `proc` has no stdin and no interactive subprocess
    handle** (`proc.run`/`run_shell` capture output after exit only), so
    `packages/mcp`'s client sends a whole batch session at once:
    requests go to a spool file and the server runs as
    `server < spool`. Fine for in-order JSON-RPC servers, but there is
    no true request/response interactivity.

42. **fixed — stdlib `math` has no `tanh`** (nor `sigmoid`/`sinh`/`cosh`):
    `math.tanh(0.5)` fails the checker with "module math has no member
    'tanh' (did you mean 'tan'?)". `packages/autodiff` computes tanh
    stably from `exp` instead ((1-e^-2x)/(1+e^-2x) for x >= 0, mirrored
    below 0, which also keeps exp away from overflow). Every
    activation-function user otherwise re-derives this.
    ```
    import "math"
    print(math.tanh(0.5))   // checker: module math has no member 'tanh'
    ```
    Verified 2026-12-13: fixed — `math.tanh`, `math.sinh` and `math.cosh` exist on interp/VM/native/opt (`TestP0MathHyperbolic`).
43. **fixed — VM: a `let` declaration inside a match arm, after a call in
    the same arm, can initialize to `none`.** Found in
    `packages/parquet`'s thrift encoder (`let mut idx = 0` after a helper
    call in the `TBytes` arm read back as none, so the loop threw
    "cannot compare none with int"). Workaround used there: no `let`s in
    match arms — arms are single calls into helper functions.
    ```
    enum E { A(bool), B(int), C(float), D(list<int>) }
    fn sink(xs: list<int>, n: int) { print(n) }
    fn f(v: E) {
        match v {
            E.A(_) => {},
            E.B(n) => print(n),
            E.C(x) => print(x),
            E.D(xs) => {
                sink(xs, len(xs))
                let mut i = 0
                print(i)          // VM: none
            },
        }
    }
    f(E.D([104, 105]))
    ```
    Verified 2026-12-13: fixed — the VM no longer reads a `let` in a later match arm as `none` (failed arms leaked their bind slots; guarded by `TestP0VMLetInsideMatchArm`).
44. **fixed — native: matching an enum inside a list-element helper can
    assert the wrong payload type** ("type assertion failed: expected
    *main.VList, got none") even though the same match is fine at top
    level. Observed in `packages/parquet`'s thrift element encoder when
    the enum has list/map payload variants; the workaround is to
    dispatch on a type-code function (`value_type`) instead of matching.
    Verified 2026-12-13: fixed — the minimal list-element enum-match repro now runs on native (matching `list`/`map` payload variants inside a helper called per element).
45. **fixed — native: `encoding.base64_encode`/`hex_decode` return `any`**,
    so the results need `str(...)` (or an `: any` annotation) before they
    can be stored in a `string` variable or concatenated:
    `let s: string = encoding.base64_encode("hi")` fails the native Go
    build ("cannot use ... (value of interface type any) as string").
    `packages/postgres` wraps SCRAM/MD5 results in `str(...)`.
    Verified 2026-12-13: fixed — native `encoding.base64_encode`/`hex_encode` return `string` and the decoders return `rawbuf`, so typed assignments build (`TestP0EncodingTypedResults`).
46. **open — stdlib `net` conn `read(n)` is a single OS read**, so it may
    return fewer than `n` bytes (and `""` at EOF); there is no
    exact-read helper and no read-side buffering shared with
    `read_line`. Binary protocols (`packages/postgres`) loop over
    `read` with a byte accumulator (converting chunks through
    `raw.from_string`, since `len(string)` counts runes, not bytes).
