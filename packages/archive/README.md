# archive

ZIP read/write in pure Vanta — **stored entries only** (no compression).

The stdlib exposes no compression codec to Vanta programs (its gzip
support is internal to `http`), so this package writes uncompressed
(method 0) archives and reads them back with CRC-32 verification.
Deflated or otherwise compressed entries, encrypted entries, ZIP64 and
multi-disk archives are rejected with errors naming the unsupported
feature rather than being silently mishandled.

```
vanta get archive
```

## Usage

```vanta
import "archive"

archive.write_file("out.zip", [
    archive.text_entry("hello.txt", "hello world\n"),
    archive.dir_entry("docs"),
    archive.entry("docs/raw.bin", [0, 255, 10]),
])
let entries = archive.read_file("out.zip").unwrap()
for e in entries {
    print(e.name, archive.entry_text(e))
}
```

| Function | Meaning |
| --- | --- |
| `entry(name, bytes)` / `text_entry(name, text)` / `dir_entry(name)` | constructors (`ZipEntry { name, data, is_dir }`, data = byte values) |
| `write_zip(entries) -> list<int>` | deterministic stored ZIP bytes: fixed 1980-01-01 timestamps, no extras/comments |
| `read_zip(bytes) -> Result<list<ZipEntry>, ZipError>` | parse + CRC verify |
| `write_file(path, entries)` / `read_file(path) -> Result<...>` | file helpers (binary-safe) |
| `crc32(data) -> int` | IEEE CRC-32 as unsigned 32-bit int |
| `find(entries, name) -> ZipEntry?`, `names(entries)`, `entry_text(e)` | lookups |
| `string_to_bytes(s)` / `bytes_to_string(bytes)` | rawbuf conversions |

Notes:

- Writing the same entries always produces identical bytes.
- Archives produced here are readable by Python `zipfile`, `unzip`, and
  every standard ZIP reader (verified).
- Reading accepts archives from other tools as long as every entry is
  stored (method 0); entries written by streaming writers (data
  descriptors) are fine since sizes/CRCs come from the central
  directory.
- >65535 entries or ZIP64-sized fields on write throw; ZIP64 on read
  is an error.

See `examples/bundle.vt`.
