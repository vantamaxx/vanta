# Vanta stdlib & package API (compact reference)

Signatures are extracted from the checker's tables
(`builtinCheckSigs` and `stdlibModuleType` in `checker.go`, runtime
`makeStdlibModule` in `builtins.go`/`stdlib2.go`) and spot-verified by
compiling/short-running snippets against this commit (guarded by
`go test -run TestAgentBundleExamples .`). Backend gaps are in
[capability-matrix.md](capability-matrix.md); do not copy signatures
marked ⚠ without reading the note.

## Globals (no import needed)

| Name | Signature | Notes |
|---|---|---|
| `print` / `eprint` | `print(...any) -> void` | Space-joined `str()` of args + newline; `eprint` → stderr |
| `len` | `len(x) -> int` | string (runes), list, map, array, fixed array, rawbuf, set |
| `str` | `str(x) -> string` | `some(v)` prints as `v`; `none` as `none` |
| `int` / `float` / `bool` | `int(x) -> int` etc. | Checked conversions; out-of-range throws `integer overflow`; `bool(x)` is truthiness |
| `type` | `type(x) -> string` | e.g. `"int"`, `"string"`, `"list"`, `"none"`. (No `typeof` — checker rejects it.) |
| `bigint` / `decimal` | `bigint(x) -> bigint`, `decimal(x) -> decimal` | From string/int; exact arithmetic/comparison with `int` |
| `int8`…`uint64` | `int8(x) -> int` (…16/32/64, uint8…64) | Wrap at width: `int8(200) == -56` |
| `wrapping_add/sub/mul` | `(int, int) -> int` | Two's-complement wrap, no overflow error |
| `abs`, `min`, `max` | `abs(x)`, `min/max(...xs)` or `min/max(list)` | `abs(MinInt64)` throws |
| `sum` | `sum(list/array) -> number` | |
| `range` | `range(n)`, `range(a, b) -> list<int>` | `a..b` / `a..=b` ranges in loops do not build a list |
| `map`, `filter`, `reduce` | `map(xs, f)`, `filter(xs, f)`, `reduce(xs, f, init)` | Also methods; `f` is `fn(x)=>…` lambda |
| `sorted` | `sorted(xs) -> list` | New list, stable; elements must be comparable |
| `keys`, `values` | `keys(m) -> list`, `values(m) -> list` | Sorted by key; same as `m.keys()`/`m.values()` |
| `enumerate`, `zip` | `enumerate(xs)`, `zip(a, b)` | Lists of tuples; `zip` truncates to shorter |
| `contains` | `contains(xs/s, v) -> bool` | Also `x in xs` |
| `push`, `pop` | `push(xs, v)`, `pop(xs) -> v` | Both need `let mut xs`; same on every backend |
| `join`, `split` | `join(list, sep) -> string`, `split(s, sep) -> list<string>` | Same on every backend |
| `set` | `set(...values) -> set` / `set(list) -> set` | Duplicates dropped |
| `copy` | `copy(x) -> deep copy` | Detaches arena tags |
| `dbg` | `dbg(x) -> x` | Prints `[dbg] <x>` to stderr, returns `x` unchanged |
| `some`/`Some`, `ok`/`Ok`, `err`/`Err` | `some(v)`, `ok(v)`, `err(e)` | Options don't nest: `some(none)` is `none` |
| `args` | `list<string>` | Program arguments (same as `os.args`) |
| `exit` | `exit(n) -> void` | Propagates `n` as process exit code |
| `assert`, `assert_eq`, `assert_ne` | `assert(cond[, msg])` … | Throw on failure |
| `input` | `input(prompt) -> string` | Reads a line |
| `memo_stats`, `memo_clear` | `memo_stats(f) -> map<string,int>`, `memo_clear(f)` | For `memo fn` |

## Methods (by receiver)

- **list**: `push(v)`/`append(v)`, `pop() -> v`, `len() -> int`,
  `map(f)`, `filter(f)`, `reduce(f, init)`, `sum()`, `join(sep)`,
  `contains(v)`, `index(v)` (first index or `none`), `slice(lo, hi)`
  (end-exclusive), `reverse()`, `sort()` (in place; returns the receiver
  list), `sorted()` (new list),
  `first() -> T?`, `last() -> T?`, `tally() -> map<T, int>` (element
  counts; list of int, string or bool).
- **string**: `upper()`, `lower()`, `trim()`, `trim_left()`/`ltrim()`,
  `trim_right()`/`rtrim()`, `split(sep)`, `words() -> list<string>`
  (split on runs of Unicode whitespace, no empty pieces), `contains(sub)`,
  `starts_with(p)`, `ends_with(p)`, `replace(old, new)`, `len()` (runes),
  `chars()`, `repeat(n)`, `find(sub) -> int` (rune index, `-1` if absent),
  `rfind(sub) -> int` (last index), `count(sub) -> int` (non-overlapping;
  `find("") == 0`, `rfind("") == len()` runes, `count("") == len() + 1`).
  ⚠ No string `slice`/`index`/`reverse` method —
  use `s[a:b]` slices and `strings.reverse(s)`.
- **map**: `len()`, `keys()` (sorted), `values()`, `entries()` ->
  `list<(k, v)>`, `get(k) -> V?`, `has(k) -> bool`, `delete(k)`/`remove(k)`.
  `m[k]` missing → `none`.
- **set**: `add(v)`, `remove(v)`, `has(v)`/`contains(v)`, `len()`,
  `is_empty()`, `clear()`, `union(s)`, `intersect(s)`, `difference(s)`,
  `to_list()`.
- **option `T?`**: `is_some()`, `is_none()`, `unwrap()` (throws
  `called unwrap on none`), `unwrap_or(d)`, `map(f)`. Plus `o ?? d`,
  `o?.field`, `expr?`.
- **result**: `is_ok()`, `is_err()`, `unwrap()` (throws on `err`).
  Pattern-match with `Ok(v)`/`Err(e)`; `expr?` propagates `err`.
- **regex** (from `re.compile`): `match(s) -> bool`, `find(s) -> string?`,
  `find_all(s) -> list<string>`, `groups(s) -> list<string>` (whole match
  first), `replace(s, repl)`, `split(s)`.
- **datetime**: `format(fmt) -> string` (strftime subset `%Y %m %d %H %M %S`),
  `timestamp() -> float` (seconds), `weekday() -> int` (0=Sunday, local time),
  `add_seconds(n)`, `add_minutes(n)`, `add_hours(n)` (n: number),
  `add_days(n)` (n: int), `sub_seconds/sub_minutes/sub_hours(n)`,
  `sub_days(n)`, `diff_seconds(other) -> float` (receiver − other, in
  seconds), `format_rfc3339() -> string`.
- **net listener**: `accept() -> conn`, `addr() -> string`, `close()`.
  **conn**: `read(n) -> string`, `read_line() -> string`, `write(s)`, `close()`.
  **http server**: `addr() -> string`, `close()`.
- **rawbuf**: `len()`, `get(i) -> int` (byte), `set(i, v)`,
  `u16_at(i)`/`u32_at(i)`/`u64_at(i)`/`f64_at(i)` (little-endian),
  `put_u16(i, v)`/`put_u32`/`put_u64`/`put_f64`, `slice(lo, hi)`,
  `to_string()`, `append_str(s)`. Indexing `buf[i]` reads/writes a byte.
- **rawptr** (`raw.ptr(buf, off)`): `get_u8`/`set_u8`, `get_u32`/`set_u32`,
  `get_f64`/`set_f64`, `add(n)`, `offset()`, `base()`, `remaining()`.
- **typed array**: `len()`, `get(i)`, `set(i, v)`, `push(v)`, `sum()`,
  `min()`/`max()`, `to_list()`. Element writes are shared across handles.
- **bigint/decimal**: `to_int()` (checked), `abs()`; ordinary operators apply.
- **fiber**: `join()` (aliases `await`, `wait`) -> result, `done() -> bool`.
  **generator**: `next() -> T?`, `close()`. Iterate with `for x in gen`.

## Modules (`import "name"`, or `import "path" as alias`)

### math
`sqrt(x) -> float`, `sin/cos/tan/exp/log/log10(x) -> float`,
`tanh/sinh/cosh(x) -> float`,
`pow(x, y) -> float` (same as `x ** y`), `floor/ceil/round(x) -> int`
(checked), `abs(x)`, `atan2(y, x) -> float`, `max(...)`, `min(...)`,
constants `pi`, `e`, `tau`.

### strings
`upper/lower/trim/trim_left/trim_right/reverse(s) -> string`,
`repeat(s, n)`, `replace(s, old, new)`, `split(s, sep) -> list<string>`,
`join(list, sep) -> string`, `contains(s, sub) -> bool`,
`starts_with(s, p)`, `ends_with(s, p)`, `len(s) -> int` (runes),
`find(s, sub) -> int`, `rfind(s, sub) -> int`, `count(s, sub) -> int`
(same semantics as the string methods).

### json
`parse(s) -> any` (numbers integral in `|x|<2^53` become `int`),
`stringify(x) -> string` (map keys must be strings; `none` → `null`).

### os
`getenv(name) -> string` (`""` if unset), `env() -> map<string,string>`,
`cwd() -> string`, `args` (list), `exit(n)`,
`join(...parts) -> string`, `dirname(p)`, `basename(p)`, `extname(p)`,
`exists(p) -> bool`, `is_dir(p) -> bool`, `list_dir(p) -> list<string>` (sorted),
`mkdir_all(p) -> bool`, `remove(p) -> bool` (recursive),
`stat(p) -> map` with `size` (int bytes), `is_dir`, `is_file` (bools),
`mtime` (float Unix seconds; missing path throws),
`rename(old, new) -> bool` (throws on failure),
`walk(dir) -> list<string>` (recursive paths relative to `dir`, files and
directories, sorted; symlinks not followed; missing dir throws).

### io
`readline() -> string`, `read_file(path) -> string`,
`write_file(path, data) -> void`, `print(...)`, `eprint(...)`.

### time
`now() -> float` (seconds, = `time()`), `time() -> float`,
`sleep(seconds: float) -> void`.

### random
`rand() -> float` in `[0,1)`, `randint(a, b) -> int` (inclusive both ends),
`seed(n)`, `choice(list) -> elem`, `shuffle(list) -> list` (in place).
⚠ `choice`/`shuffle` unsupported in `--opt`.

### re
`compile(pattern) -> regex`, `match(pattern, s) -> bool`,
`find(pattern, s) -> string?`, `find_all(pattern, s) -> list<string>`,
`replace(pattern, s, repl) -> string`. ⚠ Argument order is
**pattern first** (Go-RE2 syntax, no backreferences).

### datetime
`now() -> datetime`, `from_timestamp(seconds: float) -> datetime`,
`parse(s, fmt) -> datetime` (strftime fmt as for `format`),
`parse_rfc3339(s) -> datetime` (e.g. `"2024-01-02T03:04:05Z"` or with a
`+02:00` offset; the zone from the string is kept). Others are local time.

### array · raw · arena
`array.i64(list)`, `array.f64(list)`, `array.u8(list) -> array<T>`,
`array.zeros(n) -> array<i64>`.
`raw.alloc(n) -> rawbuf`, `raw.from_string(s) -> rawbuf`,
`raw.ptr(buf, off) -> rawptr`. `arena.new() -> arena` with `.alloc(v)`, `.free()`.

### crypto · url · proc
`crypto.sha256_hex/sha1_hex/md5_hex/sha512_hex(x) -> string` (x: string/rawbuf/u8-array),
`crypto.sha256(x) -> rawbuf`, `crypto.sha512(x) -> rawbuf` (raw digests),
`crypto.hmac_sha256_hex(key, msg) -> string`,
`crypto.pbkdf2(password, salt, iterations, keylen) -> rawbuf`
(PBKDF2-HMAC-SHA256, RFC 2898; iterations/keylen must be positive),
`crypto.random_bytes(n) -> rawbuf`.

### encoding
`base64_encode(x) -> string`, `base64_decode(s) -> rawbuf` (standard
alphabet, padded; invalid input throws with the byte offset),
`base64_url_encode(x) -> string`, `base64_url_decode(s) -> rawbuf`
(URL-safe alphabet, padded), `hex_encode(x) -> string` (lowercase),
`hex_decode(s) -> rawbuf`. Encoders accept string/rawbuf/u8-array;
decoders return raw bytes (use `.to_string()` for text).
`url.parse(s) -> map` with keys `scheme, hostname, host, port (int, 0 if none),
path, query (map), fragment`; `url.encode_query(map) -> string`,
`url.decode_query(s) -> map<string,string>` (first value per key).
`proc.run(argv: list<string>) -> map{status:int, stdout:string, stderr:string}`,
`proc.run_shell(s) -> map` (via `sh -c`); spawn failure throws, non-zero
exit is reported in `status`.

### net · http
`net.listen(addr) -> listener`, `net.dial(addr) -> conn` (TCP).
`http.listen(addr, handler) -> server` where `handler(req) -> string|response`
and `req` has `method`, `path`, `headers`, `body` (no query string);
server methods `addr()`, `close()` (drains in-flight).
`http.get(url)`, `http.post(url, body[, headers])`,
`http.response(status, body[, headers])` — responses have `status: int`,
`headers`, `body: string`, `proto: string` (the protocol the response
arrived over, e.g. `"HTTP/2.0"` or `"HTTP/1.1"`; `""` for a locally built
`http.response(...)`). Client timeout 30s; bodies capped at 64 MiB.
Handlers serialize per server. See [http2.md](http2.md) for per-backend
HTTP/2 status (Go backends negotiate h2 over TLS; `--opt` is HTTP/1.1
only) and the capability matrix for `https`.

### simd
`f64x4(a,b,c,d) -> array<f64>`, `i64x4(a,b,c,d) -> array<i64>`,
`dot(a, b) -> float`, `dot_i64(a, b) -> int`, `sum(a) -> float`,
`add/sub/mul/div(a, b)`, `scale(a, k)`, `fma(a, b, c)`, `sqrt/exp/relu(a)`,
`min/max(a, b)`, `add_i64(a, b)`, `matmul(a, b, m, k, n)`,
`backend() -> string` (backend-dependent, informational),
`gpu_available() -> bool` (currently `false`).

## Official packages (`vanta get <name>` → `import "<name>"`; see docs/packages.md)

- **cli**: `command(name, desc)` builder with `.flag_bool(name, short, help)`,
  `.flag_int/.flag_float/.flag_str(name, short, default, help)`, `.require(name)`,
  `.arg/.opt_arg/.rest_args`, `.sub(cmd)`, `.with_version(v)`;
  `parse(cmd, argv) -> Result<Parsed, CliError>`, `run(cmd, argv)` (prints help,
  exits 0/2), `help(cmd)`. Results: `get_bool/get_int/get_float/get_str`, `has`,
  `arg`, `rest`, `command()`.
- **csv**: `parse(text) -> Result<list<list<string>>, CsvError>`,
  `parse_maps(text)`, `parse_with/parse_maps_with(text, opts)`,
  `write(records)`, `write_maps(header, rows)`, `write_with/write_maps_with`,
  `format_field(s, delim)`, `format_record(fields, opts)`,
  `defaults()`, `with_delimiter(d)`, `error_string(e)`. RFC 4180, CRLF out.
- **router**: `new()`, `.handle(method, pattern, handler)`,
  `.get/.post/.put/.patch/.delete(pattern, handler)`, `.use(mw)`;
  `dispatch(app, req) -> Response` (pure, no sockets), `serve(app, addr)`,
  `request(method, target, body)`, `text/json_response/error_json/response`,
  `set_header`, `logger_middleware`, `require_json`. `:param` and `*wildcard`
  segments; 404/405 semantics in docs/packages.md.
- **linalg** (over `array<f64>`): vectors `vec/vzeros/vfill/vadd/vsub/vscale/axpy/
  dot/norm/norm1/norm_inf`; matrices `zeros/fill/identity/from_list/from_rows/diag/get/
  with/set/row/col`; arithmetic `add/sub/scale/matmul/matvec/transpose/trace/frobenius`;
  solving `lu/lu_solve/solve/det/inverse`, `format(m)`. Shape errors are contracts.
- **log**: `new()`, `from_env()`, `from_env_vars(levelVar, fmtVar)`; immutable
  logger chain `.with(k, v)`, `.named(n)`, `.json()`, `.text()`, `.with_level(l)`,
  `.to_stdout()/.to_stderr()/.silent()`, `.without_time()`, `.enabled(level)`;
  `.debug/.info/.warn/.error(msg) -> string` (returns the rendered line).
- **testkit**: `eq(got, want)`, `ne(a, b)`, `diff(got, want) -> list<string>`,
  `approx/approx_rel/approx_list/is_close`, `expect_error(f) -> string`,
  `expect_error_contains(f, part)`, `table(cases, check)`, `check(cond, msg)`,
  `contains(s, part)`. All throw on failure (for `vanta test`).
- **sqlite** (needs `--opt` + system libsqlite3/header): `open(path) -> Db`,
  `Db.exec(sql)`, `Db.prepare(sql) -> Stmt`, `Db.query(sql) -> list<list<string>>`,
  `Db.query_int/changes/last_insert_rowid`; `Stmt.bind_int/bind_float/bind_text/
  bind_null`, `step() -> bool`, `reset/clear_bindings`, `column_*` accessors.
  Handles close via `drop`; errors throw (e.g. `sqlite: exec: … (code 1)`).
  Generate/refresh bindings with `vanta bindgen` (docs/bindgen.md).
