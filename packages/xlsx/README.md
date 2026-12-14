# xlsx

Minimal Excel workbooks: rows of cell strings in, rows out.

```vanta
import "xlsx"

xlsx.write_xlsx("out.xlsx", [["name", "score"], ["ada", "9.5"]])
let rows = xlsx.read_xlsx("out.xlsx")   // -> [["name","score"],["ada","9.5"]]
```

Writer: stored ZIP, inline strings for text, plain numbers for
numeric-looking cells. Reader: shared strings, inlineStr and plain
numbers from the first worksheet (missing cells read as `""`),
stored or deflated entries via the in-package inflate. Fixtures in
`testdata/` are deflated ZIPs generated with Python's zipfile.
