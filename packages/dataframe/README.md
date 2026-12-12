# dataframe

Typed-column table (`Frame` of `Column`s) built from CSV with per-column
int/float/string inference and null tracking.

```vanta
import "dataframe"

let df = dataframe.unwrap(dataframe.from_csv("name,age\nalice,30\nbob,25\n"))
let adults = dataframe.filter(df, fn(row) { return dataframe.as_int(row["age"]) >= 18 })
let grouped = dataframe.group_agg(df, "name", "age", "mean")
print(dataframe.to_csv(adults))
```

Transforms (`select`, `filter`, `sort_by`, `head`/`tail`, `map_values`,
`group_agg`, `join_frames`, `describe`) return new frames. See
`dataframe_test.vt` for the full surface. In-memory only.
