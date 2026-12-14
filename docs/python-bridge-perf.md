# Python bridge: typed buffers measured

The `python` package exchanges `array<f64>` values with the worker as
raw little-endian bytes (base64) via `{"__f64b64": ...}` markers
(`python.call_f64` / `python.call_f64_2`), instead of JSON number lists.
This page records the measured overhead on this host (Apple M5, macOS,
debug build of the interp/VM from repo root, python3 + numpy 2.5.2,
`examples/python-bench.vt`, `numpy.sin` round trip, median single run —
treat as indicative, not a benchmark suite):

| n | JSON list (`python.call`) | Buffer (`python.call_f64`) |
|---|---|---|
| 1,000 | ~0.8 ms | ~1.0 ms |
| 100,000 | ~52 ms | ~81 ms |

Verdict: at these sizes the buffer path is **slower**, because the
Vanta side converts element-by-element (`rawbuf.put_f64` / `f64_at`
loops) while the JSON path rides Go's optimized `encoding/json` on
both sides. The buffer path wins on wire size (8 bytes/elem raw vs
~18–24 bytes/elem decimal text) and exactness (every f64 round-trips
bit-exactly, including non-finite values JSON cannot represent), and
it is the only path that preserves values such as infinities/NaN and
int64-precision floats losslessly — the JSON path rejects non-finite
results in the worker.

Making buffers actually faster needs a bulk `array<f64>` ⇄ `rawbuf`
conversion in the stdlib runtime (one memcpy instead of n put_f64
calls); until then, prefer `call_f64` for exactness/width and plain
`call` for small plain-JSON-shaped data. Re-measure with:

```sh
vanta run --fast examples/python-bench.vt
```

Warm-worker, loopback TCP transport included above (spawn/connection
cost excluded; first call in a process pays worker startup).
