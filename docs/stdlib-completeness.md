# Stdlib completeness — coverage for the §02/§09 additions

This page records what was added to close the confirmed standard-library
gaps, how each piece behaves on every backend, and the few places where
behavior is knowingly partial. The machine-readable truth is
[stdlib.json](stdlib.json) (regenerated with `vanta docgen docs`); this
file is the human-readable companion.

`TestStdlibCompleteness` (`stdlib_completeness_test.go`) guards the
invariant in both directions: every record in `docs/stdlib.json` resolves
to a callable checker signature (`builtinCheckSigs`, `stdlibModuleType`,
`builtinMemberNames` + `MethodTypeOn`), and every checker-registry entry
has a record. Per-feature tests (`TestStdlibCryptoSha512AndPbkdf2`,
`TestStdlibStringFindRFindCount`, `TestStdlibDatetimeArithmetic`,
`TestStdlibEncoding`, `TestStdlibOsStatRenameWalk`) run the same program
on interp, VM, native and `--opt` and require byte-identical stdout,
including caught-error text.

## Coverage table

✅ supported · ❌ clean error · ◐ partial (see Notes)

| API | interp | VM | native | opt | freestanding |
|---|---|---|---|---|---|
| `os.stat(path) -> map{size,is_dir,is_file,mtime}` | ✅ | ✅ | ✅ | ✅ | ❌ clean error |
| `os.rename(old, new) -> bool` | ✅ | ✅ | ✅ | ✅ | ❌ clean error |
| `os.walk(dir) -> list<string>` | ✅ | ✅ | ✅ | ✅ | ❌ clean error |
| `crypto.sha512_hex(x)`, `crypto.sha512(x) -> rawbuf` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `crypto.sha256(x) -> rawbuf` (raw twin of `sha256_hex`) | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `crypto.pbkdf2(pw, salt, iter, keylen) -> rawbuf` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `string.find/rfind/count` (methods) | ✅ | ✅ | ✅ | ✅ | ✅ |
| `strings.find/rfind/count` (module) | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `datetime` `add_minutes/add_hours`, `sub_seconds/sub_minutes/sub_hours/sub_days` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `datetime.diff_seconds(other)` (method) | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `datetime.parse_rfc3339(s)`, `dt.format_rfc3339()` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `encoding.base64_encode/decode`, `base64_url_encode/decode` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |
| `encoding.hex_encode/decode` | ✅ | ✅ | ✅ | ✅ | ❌ module rejected |

`math.pow(x, y)` was already fixed at HEAD before this work; the stale
"checker bug" notes in `docs/api.md`, `docs/capability-matrix.md`,
`AGENTS.md` and the docgen backend table were corrected here.

## Semantics chosen (matching existing conventions)

- **`os.stat`** returns a map like `url.parse`/`proc.run`: `size` (int,
  bytes), `is_dir`, `is_file` (regular file), `mtime` (float Unix
  seconds, same scale as `datetime.timestamp()`). Missing paths throw
  `os.stat: stat <path>: no such file or directory` on every backend.
  Sandbox manifests treat it as a filesystem read, like `os.exists`.
- **`os.rename`** returns `true`, throws `os.rename: rename <old> <new>:
  …` on failure, and is a write under sandbox manifests.
- **`os.walk`** returns paths relative to the given directory (files and
  directories, `/`-separated), sorted for determinism. Like Go's
  `filepath.WalkDir`, symlinks are not followed and a symlinked root
  directory is not descended into; a missing root throws
  `os.walk: lstat <path>: …`. A non-directory root yields `[]`.
- **`crypto.sha512_hex` / `sha256` / `sha512`** accept the same inputs as
  the existing `sha256_hex` (string, rawbuf, `array<u8>`). The raw forms
  return `rawbuf`, mirroring `crypto.random_bytes`.
- **`crypto.pbkdf2`** is PBKDF2-HMAC-SHA256 (RFC 2898) implemented
  directly on HMAC-SHA256 — `golang.org/x/crypto` is not a dependency.
  Non-positive iterations/keylen throw `pbkdf2: … must be positive`.
- **`string.find`/`rfind`/`count`** follow Go's `strings` package,
  reported as *rune* indexes to match Vanta string indexing:
  `find("") == 0`, `rfind("") == runeLen`, `count("") == runeLen + 1`,
  absent → `-1` for find/rfind. `count` is non-overlapping.
- **datetime arithmetic**: `add_seconds/add_minutes/add_hours` take a
  number (like the existing `add_seconds`), `add_days` takes an int;
  `sub_*` negate. `diff_seconds` is a method
  (`a.diff_seconds(b) == a − b` in seconds) — there is intentionally no
  `datetime.diff_seconds(a, b)` module twin, because module-function and
  method records share the `datetime.` qualified-name namespace in
  `docs/stdlib.json` and would collide. `parse_rfc3339`/`format_rfc3339`
  use Go's `time.RFC3339` layout; parsing keeps the zone in the string.
- **`encoding`** is a new module. Base64 is the padded standard alphabet
  (`base64_encode/decode`) and the padded URL-safe alphabet
  (`base64_url_encode/decode`), mirroring Go's `StdEncoding`/
  `URLEncoding`; hex is lowercase. Decoders return `rawbuf` and throw
  Go-shaped errors (`illegal base64 data at input byte N`,
  `encoding/hex: invalid byte: U+XXXX`, `encoding/hex: odd length hex
  string`), prefixed with `encoding.<fn>:`.

## Known partials and divergences

- **`os.stat` under `--opt`** returns a JSON-backed map (the same
  internal representation as `url.parse`). Indexing and printing behave
  identically; explicitly annotating the result `map<string, any>` in
  `--opt` is not specially handled — prefer the inferred type.
- **Native `pbkdf2` iteration/keylen coercion**: the native prelude
  converts numbers with its usual truncating `vAsInt64`, so a float that
  reaches it via an `any` value is truncated instead of rejected. The
  checker signature is `int`, so checked programs never reach this.
  (The same pre-existing pattern applies to other native int arguments.)
- **Base64 truncated-quantum error offsets** match Go for all probed
  inputs except a partial quantum immediately followed by a trailing
  newline (`"ab\n"` reports byte 0 in the C decoder, byte 1 in Go).
  Invalid bytes, bad padding, and extra data after padding all report
  Go's offset.
- **RFC 3339 parsing in `--opt`** reuses the generic Go-layout parser
  port rather than Go's fast RFC 3339 path. Probed error messages match
  byte-for-byte; exotic inputs (e.g. lowercase `t`/`z` separators) may
  be accepted or rejected differently.
- **`rawbuf.to_string()`** was missing in `--opt` (pre-existing gap for
  all raw buffers); it is now implemented, which decode results rely on.
- Freestanding rejects all `encoding`/`crypto`/`datetime`/`strings`
  module imports (the existing data-module rule) and the three new
  `os` calls explicitly; string *methods* (`find`/`rfind`/`count`) do
  build freestanding.

## Not added here

`crypto.sha1/md5` raw-byte twins, a `crypto.pbkdf2_hex` convenience, and
`datetime.diff_seconds(a, b)` as a module function (see above). Nothing
from the confirmed-gap list was left unimplemented.
