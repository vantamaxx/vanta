# postgres

A PostgreSQL client speaking the v3 wire protocol over stdlib TCP
(`net`), in the same spirit as the `sqlite` package: errors throw as
`postgres: <severity>: <message> (sqlstate <code>)`, and results come
back as plain Vanta values. No C library, no extra processes.

```vanta
import "postgres"

let mut db = postgres.connect("db.example.com", 5432, "app", "secret", "shop")
// or: let mut db = postgres.connect_from_env()          // $POSTGRES_URL
// or: let mut db = postgres.connect_url("postgres://app:secret@db.example.com/shop")

print(db.query("select id, name from items order by id"))   // [["1", "pen"], ["2", "pad"]]
print(db.query_maps("select id, name from items"))          // [{"id": "1", "name": "pen"}, ...]
print(db.query_int("select count(*) from items"))           // 2
print(db.exec("insert into items (name) values ('ruler')")) // "INSERT 0 1"
let r = db.run("select name from items where name is null")
print(r.columns, r.rows, r.nulls, r.tag)
db.close()
```

Declare the connection `let mut`: `run`/`query`/`exec` update session
state (parameters, notices, transaction status).

- Connect: `connect(host, port, user, password, database)`,
  `connect_url(url)`, `connect_from_env()` ($POSTGRES_URL),
  `from_env_url()`, `parse_postgres_url(url) -> PgConfig` (exported for
  tests and tooling; the database defaults to the user name).
- Query: `run(sql) -> QueryResult{columns, rows, nulls, tag}`,
  `query(sql) -> list<list<string>>` (NULL as `""`, like sqlite),
  `query_maps(sql) -> list<map<string,string>>`,
  `query_int(sql) -> int`, `exec(sql) -> string` (command tag).
- Session: `parameters()` (server_version etc.), `get_notices()`,
  `pid`, `secret`, `status` fields, `close()` (sends Terminate),
  `is_closed()`. Dropping the value closes the socket quietly.
- Protocol helpers (exported, pure): `encode_startup`, `encode_query`,
  `encode_password`, `decode_row_description`, `decode_data_row`,
  `decode_error_fields`/`format_error`, `md5_auth_response`, and the
  `scram_*` functions behind SCRAM-SHA-256.

## Authentication and transport

Supported: trust, cleartext password, MD5 password, and
SCRAM-SHA-256 — including verification of the server's signature, so a
MITM cannot silently downgrade the proof. Unsupported methods (GSS,
SSPI, certificate, channel binding) throw naming the method code.

Limits, honestly:

- **No TLS.** Stdlib `net` is plain TCP and has no TLS dial, so the
  connection is unencrypted except for the SCRAM/MD5 proof itself.
  Servers with `hostssl`-only pg_hba rules will reject the startup;
  tunnel through SSH (`ssh -L`) or a local proxy for those.
- **Simple Query only.** One SQL string per call, text format.
  No extended query protocol, no prepared statements, no parameter
  binding, no COPY, no LISTEN/NOTIFY, no transactions API (you can
  still send `begin`/`commit` as SQL text). Values must be escaped by
  the caller and spliced into the SQL string yourself.
- One connection, one query at a time (no pooling). Queries are
  fully buffered in memory; a response message over 256 MiB is
  rejected. There is no read timeout in stdlib `net` — a stalled
  server stalls the client.
- Multiple `;`-separated statements in one call return the rows of
  all result sets appended, with `columns` from the last one.
  `query_maps` keeps the last value for duplicate column names.

## Tests

```
vanta test packages/postgres          # pure protocol tests + fake-server round trip
POSTGRES_URL=postgres://alice:wonder@127.0.0.1:5432/db vanta test packages/postgres
```

The live test (`test_live_postgres_url`) creates a temp table, inserts,
queries and checks nulls; it skips itself when `POSTGRES_URL` is unset.
It was verified against PostgreSQL 17 for SCRAM-SHA-256, MD5 and
cleartext passwords, plus the wrong-password error shape.

```
vanta run packages/postgres/examples/demo.vt   # needs POSTGRES_URL or edits
```
