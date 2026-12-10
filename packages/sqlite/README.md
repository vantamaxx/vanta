# sqlite

A safe Vanta wrapper around the SQLite C library. It needs `--opt`, a C
compiler, and libsqlite3 with its header (`libsqlite3-dev` on Debian/Ubuntu;
macOS ships with both).

```vanta
import "./sqlite.vt" as sqlite      // or: vanta get <path> and import "sqlite"

let db = sqlite.open(":memory:")
db.exec("create table t (id integer primary key, name text)")
let st: Stmt = db.prepare("insert into t (name) values (?1)")
st.bind_text(1, "ada")
st.step()
print(db.query("select id, name from t"))   // [["1", "ada"]]
```

- `open(path) -> Db` (`":memory:"` for a private in-memory database), `version()`
- `Db`: `exec`, `prepare`, `query` (rows of strings), `query_int`, `changes`, `last_insert_rowid`
- `Stmt`: `bind_int/float/text/null`, `step` (true while there is a row), `reset`,
  `clear_bindings`, `column_count/name/type`, `is_null`, `column_int/float/text`
- Errors come back as Vanta errors, e.g. `sqlite: exec: no such table: x (code 1)`.
  `Db` and `Stmt` close their handles when dropped.

`sqlite3_ffi.vt` is generated and should not be edited:
`vanta bindgen sqlite3.h --prefix sqlite3_ --link sqlite3 -o sqlite3_ffi.vt`.

```
vanta run --opt examples/todo.vt
vanta test --opt tests
```
