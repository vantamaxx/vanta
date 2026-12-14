# parquet

A reader for Apache Parquet files, plus a minimal PLAIN/uncompressed
writer for round-trips. Pure Vanta: the footer metadata is parsed as
Thrift Compact Protocol by code in this package (stdlib has no thrift
or snappy), and Snappy page decompression is implemented here too.

```vanta
import "parquet"

let t = parquet.read_file("data.parquet")
print(t.names)                        // ["id", "name", "score"]
print(t.kinds)                        // ["int64", "byte_array", "double"]
print(parquet.num_rows(t))            // 3
print(t.rows)                         // [[1, "ada", 9.5], [2, none, 7.0], ...]
print(parquet.column(t, "name"))      // ["ada", none, ...]
print(parquet.file_info("data.parquet"))
// {"num_rows": 3, "row_groups": 1, "columns": [...], "kinds": [...]}

let out = parquet.table(["id", "name"], ["int64", "byte_array"],
                      [[1, "ada"], [2, none]])
parquet.write_file("out.parquet", out)   // or write_bytes(t) -> list<int>
```

`Table` is deliberately plain data — parallel `names`/`kinds` lists and
`rows: list<list<any>>` with `none` for nulls — matching the dataframe
package's conventions without importing it. Convert with
`parquet.column(t, name)` when you need one column.

## Supported subset

Reader:

- Flat schemas only (root + leaf columns). Nested/repeated fields
  throw `parquet: nested schema elements are not supported ...`.
- Physical types: BOOLEAN, INT32, INT64, FLOAT, DOUBLE, BYTE_ARRAY,
  FIXED_LEN_BYTE_ARRAY (read as strings). INT96 throws.
- Encodings: PLAIN, PLAIN_DICTIONARY and RLE_DICTIONARY (dictionary
  pages are decoded), data pages v1, optional-field definition levels
  (RLE/bit-packed hybrid), multiple pages and row groups.
- Compression: UNCOMPRESSED and SNAPPY. Other codecs throw naming the
  codec. DATA_PAGE_V2 throws (pyarrow's default is v1).
- Logical types: values are returned by physical kind. UTF8 byte
  arrays read as strings; DATE/TIMESTAMP columns read as their raw
  int32/int64 values (no unit conversion). DECIMAL (converted or
  logical type) throws rather than silently misreading the scale.

Writer: one row group, PLAIN encoding, uncompressed, all columns
OPTIONAL (nulls through definition levels), kinds `boolean`, `int32`,
`int64`, `float`, `double`, `byte_array`. Its output was verified by
reading it back with pyarrow.

Everything is buffered in memory (`list<int>` bytes); there is no
streaming or column projection. Corrupt offsets/lengths throw
`parquet: corrupt ...` errors instead of reading out of bounds.

## Tests and fixtures

```
vanta test packages/parquet
```

Fixtures in `testdata/` are real pyarrow output with known values:
`plain.parquet` (PLAIN, statistics on), `snappy.parquet`,
`dict.parquet` (dictionary-encoded), `pages.parquet` (300 rows over
tiny pages). Regenerate with `python3 tools/gen_fixtures.py`
(requires pyarrow). The demo writes a file and reads it back:

```
vanta run packages/parquet/examples/demo.vt
```
