# csv

An RFC 4180 CSV reader and writer: quoted fields, embedded delimiters,
doubled quotes and embedded newlines, CRLF or LF input, custom delimiters,
and header rows mapped to `map<string, string>` records. Parse errors
carry the 1-based line and column.

```
vanta get csv
```

## Usage

```vanta
import "csv"

let text = "name,city,note\r\nada,London,\"likes \"\"engines\"\"\"\r\ngrace,\"New York\",\"two\nlines\"\r\n"
match csv.parse_maps(text) {
    Ok(rows) => {
        for r in rows {
            print("${r["name"] ?? ""} lives in ${r["city"] ?? ""}")
        }
        print(csv.write_maps(["name", "city"], rows))
    },
    Err(e) => print(csv.error_string(e)),
}
```

| Function | Meaning |
| --- | --- |
| `parse(text)` / `parse_with(text, opts)` | `Result<list<list<string>>, CsvError>` |
| `parse_maps(text)` / `parse_maps_with(text, opts)` | first row is the header; rejects duplicate or empty header names and ragged rows |
| `write(records)` / `write_with(records, opts)` | quotes only the fields that need it |
| `write_maps(header, rows)` / `write_maps_with(...)` | header row plus one record per map; missing keys become empty fields |
| `format_field(s, delimiter)` / `format_record(fields, opts)` | single-field and single-record helpers |
| `defaults()` / `with_delimiter(d)` | `Options { delimiter, crlf, strict }` |

With `strict: false` the reader accepts a stray quote inside an unquoted
field as literal text instead of failing.

See `examples/report.vt` for a small aggregation report.
