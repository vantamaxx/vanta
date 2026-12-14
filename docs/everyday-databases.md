# Everyday databases: status

- **PostgreSQL** — `packages/postgres`: wire-protocol client over stdlib
  `net` with trust / cleartext / MD5 / SCRAM-SHA-256 auth and Simple
  Query protocol. Live-tested against PostgreSQL 17 under all three
  password auth methods. Limits: no TLS (stdlib `net` has no TLS dial),
  Simple Query only (no binds/COPY), caller-escaped SQL, fully buffered
  results. See the package README.
- **SQLite** — `packages/sqlite` (existing official package).
- **MySQL** — not implemented. The MySQL protocol (handshake, auth
  plugins, prepared statements) is a separate significant build; today
  use FFI bindings (`vanta bindgen` against libmysqlclient) under
  `--opt`, or a sidecar service. Tracked as future work, not silently
  absent.
- **Redis** — `packages/redis`: RESP2 client (see docs/packages.md).
- **Parquet** — `packages/parquet`: PLAIN + dictionary-encoded reader
  (UNCOMPRESSED + SNAPPY), minimal writer; cross-validated with pyarrow
  in both directions. Nested/repeated schemas, INT96, DECIMAL and
  DATA_PAGE_V2 are rejected with clear errors.
