# redis

A RESP2 client for Redis (and Redis-compatible servers) in pure Vanta
over stdlib `net` TCP, with a fully tested pure codec.

```
vanta get redis
```

## Usage

```vanta
import "redis"

let c = redis.connect_url("redis://127.0.0.1:6379")
print(c.ping())
c.set("k", "v")
print(c.get("k") ?? "missing")
print(c.incr("n"))
c.del(["k", "n"])
c.close()
```

| Function | Meaning |
| --- | --- |
| `connect(addr)` / `connect_url(url)` / `connect_env()` | dial `host:port`; URL form `redis://[:pass@]host[:port][/db]` (AUTH/SELECT sent when present; `rediss://` throws — no TLS) |
| `c.ping() -> string`, `c.auth(pw)`, `c.select(db)` | |
| `c.set(k, v) -> string`, `c.get(k) -> string?`, `c.del(keys) -> int`, `c.incr(k) -> int` | typed helpers; error replies throw `"redis: <server error>"` |
| `call(c, args) -> RespValue` | raw command; error replies return as values |
| `encode_command(args) -> list<int>` | RESP array of bulk strings |
| `encode_value(v) -> list<int>` | any → RESP (string bulk, int `:`, bool `:1/:0`, float bulk, none null bulk, list array) |
| `decode(bytes) -> Result<RespValue, RedisError>` / `decode_at(bytes, pos) -> {value, next}` | pure decoder (`kind`: string/error/int/array/null) |
| `read_exact(conn, n)` / `read_line_from_conn(conn)` | socket readers (see note below) |

## Notes and limits

- RESP2 only: no RESP3 maps/sets, no pub/sub, no TLS, no pipelining
  API (`decode_at` still lets you read pipelined replies yourself).
  There is no client-side timeout: stdlib `net` connections have none,
  so reads block until reply or server close.
- Stdlib quirk worked around here: mixing `conn.read_line()` with
  `conn.read()` loses buffered bytes. This package therefore reads
  exclusively with `read()` (its own byte-wise line reader).
- Tests: the codec is unit-tested purely; the client tests run against
  an in-process fake RESP server over real sockets, and additionally
  against a real Redis when `REDIS_URL` is set in the environment.

See `examples/counter.vt`.
