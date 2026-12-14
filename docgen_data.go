// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"sort"
)

// ---------------------------------------------------------------------------
// Backend x feature matrix (docs/capabilities.json).
//
// Canonical transcription of docs/capability-matrix.md; docgen_test.go
// parses that table and fails if any cell drifts from this record set.
// Status vocabulary: supported | unsupported | partial | unverified | na.
// ---------------------------------------------------------------------------

const (
	capSupported   = "supported"
	capUnsupported = "unsupported"
	capPartial     = "partial"
	capUnverified  = "unverified"
	capNA          = "na"
)

type capabilityRecord struct {
	Feature string            `json:"feature"`
	Support map[string]string `json:"support"`
	Notes   string            `json:"notes,omitempty"`
}

var capabilityCatalog = []capabilityRecord{
	{Feature: "Core language (functions, closures incl. mutating captures, enums+exhaustive match, tuples, comprehensions, pipes)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capPartial},
		Notes:   "Freestanding: arith/enum/simd/struct objects build; printing is elided (zero-libc)."},
	{Feature: "Checked int arithmetic (overflow, div/mod by zero, shift range, MinInt64/-1, int(float) range)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capSupported}},
	{Feature: "wrapping_add/sub/mul, width constructors (int8…)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified}},
	{Feature: "bigint / decimal (exact numerics)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "bigint and decimal are not supported in --freestanding mode."},
	{Feature: "Fixed arrays [T; N] (incl. const N lengths)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified}},
	{Feature: "Typed arrays array<i64/f64/u8> + simd kernels",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capSupported},
		Notes:   "simd.backend() is llvm-simd under opt; freestanding verified for simd arithmetic (object builds)."},
	{Feature: "Generics (fn f<T>, generic structs)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Erased on interp/VM, Go type params on native, monomorphized on opt."},
	{Feature: "Interfaces (static dispatch)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified}},
	{Feature: "Fibers + channels (spawn, chan[T], join/await/wait, close semantics)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "Opt: stackful coroutines; VANTA_FIBER_WORKERS."},
	{Feature: "par for (slot-write rule)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Opt uses pthreads."},
	{Feature: "Generators (yield, .next(), iteration)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported}},
	{Feature: "defer, try/catch/finally",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "Freestanding rejects defer; try unverified there."},
	{Feature: "Contracts (requires/ensures), memo fn, const fn",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified}},
	{Feature: "Ownership: drop, moves, &T/&mut T borrows, arenas (raw buffers)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capPartial},
		Notes:   "Freestanding: raw/arena object builds; static rules shared via checker."},
	{Feature: "Dynamic any containers (heterogeneous lists/maps, json values)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "Opt except free keys/values/split/pop/bool (undefined variable); use methods."},
	{Feature: "re (regex module + regex methods)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "Freestanding rejection by analogy with net/json; re itself unverified."},
	{Feature: "net (TCP listen/dial/accept/read/write)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported}},
	{Feature: "http client/server (plain HTTP)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported},
		Notes:   "Serialized handlers; 64 MiB body cap."},
	{Feature: "https client",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capPartial, "freestanding": capUnsupported},
		Notes:   "Go backends negotiate HTTP/2 over TLS; opt completes TLS via OpenSSL but is HTTP/1.1-only (see docs/http2.md)."},
	{Feature: "HTTP/2 client (over TLS)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capUnsupported, "freestanding": capUnsupported},
		Notes:   "Opt negotiates HTTP/1.1 only (no nghttp2); h2-only servers fail the handshake. resp.proto reports the negotiated protocol."},
	{Feature: "crypto, url, datetime, strings, json, encoding data modules",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnsupported}},
	{Feature: "proc (run/run_shell)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Opt uses posix_spawn."},
	{Feature: "os/io/time/random",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capPartial, "freestanding": capPartial},
		Notes:   "Opt: random.choice/random.shuffle unsupported (use --native); rand/randint/seed and os.stat/rename/walk supported. Freestanding: os.stat/rename/walk cleanly rejected; rest unverified."},
	{Feature: "FFI: extern fn with Vanta body",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified}},
	{Feature: "FFI: bodiless extern fn (calls C)",
		Support: map[string]string{"interp": capUnsupported, "vm": capUnsupported, "native": capPartial, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Native builds; runtime fails without Ext_<name> in ffi.go. Opt verified (hypot → libm)."},
	{Feature: "vanta bindgen (header → .vt)",
		Support: map[string]string{"interp": capNA, "vm": capNA, "native": capNA, "opt": capNA, "freestanding": capNA},
		Notes:   "CLI tool, backend-independent."},
	{Feature: "User file imports (`import \"./mod.vt\"`, bare and vendored packages)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capPartial}},
	{Feature: "Inclusive range to INT64_MAX (0..=9223372036854775807)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capSupported, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Terminates exactly at the bound on every backend (fixed 2026-12-13)."},
	{Feature: "Deadlock detection (all fibers blocked → exit 2)",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capUnverified, "opt": capSupported, "freestanding": capNA},
		Notes:   "Interp/VM print a Go goroutine dump; opt prints one line."},
	{Feature: "Native-only restrictions: return/break inside if expr as call arg",
		Support: map[string]string{"interp": capSupported, "vm": capSupported, "native": capUnsupported, "opt": capSupported, "freestanding": capUnverified},
		Notes:   "Native rejects with (use --fast); hoist to a variable."},
}

type capabilitiesDoc struct {
	Schema      string             `json:"schema"`
	Generated   string             `json:"generatedFrom"`
	Backends    []string           `json:"backends"`
	Conventions string             `json:"conventions"`
	Records     []capabilityRecord `json:"records"`
}

func generateCapabilitiesJSON() ([]byte, error) {
	recs := append([]capabilityRecord{}, capabilityCatalog...)
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].Feature < recs[j].Feature })
	doc := capabilitiesDoc{
		Schema:    "vanta-capabilities/1",
		Generated: "docs/capability-matrix.md (via vanta docgen; docgen_test.go cross-checks every cell)",
		Backends:  docgenBackends,
		Conventions: "support[backend] is one of supported|unsupported|partial|unverified|na, transcribed from the " +
			"leading symbol of each docs/capability-matrix.md cell (✅/❌/◐/?/—). " +
			"unverified means not probed — do not rely on it.",
		Records: recs,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ---------------------------------------------------------------------------
// Validated example snippets (docs/examples.jsonl).
//
// Every record's code is parse+check validated, and runnable records are
// executed on the VM and interpreter, by docgen_test.go. Sources cite
// docs/api.md sections and examples/ files the snippet is drawn from.
// ---------------------------------------------------------------------------

type exampleRecord struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Source   string   `json:"source"`
	Code     string   `json:"code"`
	Runnable bool     `json:"runnable"`
	Backends []string `json:"backends,omitempty"`
}

var exampleCatalog = []exampleRecord{
	{
		ID: "global-basics", Title: "Globals: conversions and printing",
		Source:   "docs/api.md#globals-no-import-needed",
		Runnable: true,
		Code: `print(len("héllo"), str(42), int("7"), float("1.5"), bool(0), type(1))
print(abs(-3), min(1, 9), max([1, 9]), sum([1, 2, 3]))
`,
	},
	{
		ID: "collections", Title: "Lists, maps and sets",
		Source:   "docs/api.md#globals-no-import-needed; docs/api.md#methods-by-receiver",
		Runnable: true,
		Code: `let mut xs = [3, 1, 2]
xs.push(4)
print(xs.len(), xs.pop(), xs.first(), xs.last(), xs.sum())
print(xs.map(fn(x) => x * 2), xs.slice(0, 2), xs.sorted())
print(range(3), range(2, 5), enumerate(["a", "b"]), zip([1], ["a"]))
let m = {"a": 1}
print(m.keys(), m.values(), m.get("b"), m["missing"], m.has("a"))
let st = set(1, 2, 2)
print(st.len(), st.contains(2), st.union(set(3)), st.to_list())
`,
	},
	{
		ID: "strings-methods", Title: "String methods and rune indexing",
		Source:   "docs/api.md#methods-by-receiver",
		Runnable: true,
		Code: `let s = "Héllo"
print(s.len(), s.upper(), s.lower(), s[1], s[-1], s[1:3])
print("a,b".split(","), ["x", "y"].join("-"), s.contains("ll"))
print("  x ".trim(), s.starts_with("H"), s.ends_with("o"))
`,
	},
	{
		ID: "options", Title: "Option type T?: some/none, ??, ?. and ?",
		Source:   "docs/api.md#methods-by-receiver; VANTA_SPEC.md#options-t",
		Runnable: true,
		Code: `let o: int? = some(5)
print(o.is_some(), o.is_none(), o.unwrap(), o.unwrap_or(0), none ?? 42)
let empty: int? = none
print(empty.is_none(), empty.map(fn(x) => x * 2), empty ?? 7)
fn half(x: int) -> int? {
    if x % 2 != 0 { return none }
    return x / 2
}
fn show(x: int) -> int? {
    let v: int = half(x) ?
    return v
}
print(show(10), show(7))
`,
	},
	{
		ID: "math-module", Title: "math and strings modules",
		Source:   "docs/api.md#math; docs/api.md#strings",
		Runnable: true,
		Code: `import "math"
import "strings"
print(math.sqrt(16.0), math.floor(2.7), math.abs(-3), math.atan2(1.0, 1.0))
print(math.max(1, 9, 3), math.min([4, 2]), 2.0 ** 10.0)
print(strings.upper("a"), strings.reverse("abc"), strings.repeat("ab", 2))
print(strings.split("a,b", ","), strings.join(["a", "b"], "+"))
print(strings.len("héllo"), strings.trim(" x "), strings.contains("abc", "b"))
`,
	},
	{
		ID: "json-module", Title: "JSON parse and stringify",
		Source:   "docs/api.md#json; examples/json_demo.vt",
		Runnable: true,
		Code: `import "json"
let d = json.parse("{\"a\": [1, 2]}")
print(d["a"][1], json.stringify({"k": true}))
print(json.parse("[1, 2.5, null]"))
`,
	},
	{
		ID: "os-io", Title: "os paths and file IO",
		Source:   "docs/api.md#os; docs/api.md#io",
		Runnable: true,
		Code: `import "os"
import "io"
print(os.basename("/a/b.txt"), os.extname("f.vt"), os.join("a", "b"))
print(os.dirname("/a/b"), os.exists("/tmp"), os.is_dir("/tmp"))
io.write_file("/tmp/agent-bundle.txt", "data")
print(io.read_file("/tmp/agent-bundle.txt"))
`,
	},
	{
		ID: "time-random", Title: "time and random (seeded)",
		Source:   "docs/api.md#time; docs/api.md#random",
		Runnable: true,
		Code: `import "time"
import "random"
print(time.time() > 0.0, time.now() > 0.0)
random.seed(42)
print(random.randint(5, 5), random.rand() >= 0.0)
time.sleep(0)
`,
	},
	{
		ID: "re-module", Title: "Regular expressions (pattern-first)",
		Source:   "docs/api.md#re; docs/api.md#methods-by-receiver",
		Runnable: true,
		Code: `import "re"
print(re.match("^a+$", "aaa"), re.find("[0-9]+", "x42y"))
print(re.find_all("[0-9]", "a1b2"), re.replace("[0-9]", "a1b2", "#"))
let rx = re.compile("([0-9]+)")
print(rx.match("a1"), rx.find("a42"), rx.groups("a42"))
`,
	},
	{
		ID: "datetime-module", Title: "datetime formatting and parsing",
		Source:   "docs/api.md#datetime; docs/api.md#methods-by-receiver",
		Runnable: true,
		Code: `import "datetime"
let dt = datetime.from_timestamp(86400.0)
print(dt.format("%Y-%m-%d"), dt.timestamp() > 0.0, dt.add_days(1).format("%d"))
print(datetime.parse("2024-01-02 03:04:05", "%Y-%m-%d %H:%M:%S").format("%Y"))
print(dt.weekday() >= 0)
`,
	},
	{
		ID: "array-raw-arena", Title: "Typed arrays, raw buffers and arenas",
		Source:   "docs/api.md#array--raw--arena; examples/systems.vt",
		Runnable: true,
		Code: `import "array"
import "raw"
import "arena"
let mut a = array.i64([1, 2, 3])
a.push(4)
print(a.sum(), a.to_list(), array.zeros(2).to_list())
let ar = arena.new()
let mut b = ar.alloc(raw.alloc(8))
b.put_u32(0, 42)
print(b.u32_at(0), raw.from_string("hi")[0])
ar.free()
`,
	},
	{
		ID: "crypto-url-proc", Title: "crypto hashes, URL parsing, subprocess",
		Source:   "docs/api.md#crypto--url--proc",
		Runnable: true,
		Code: `import "crypto"
import "url"
import "proc"
print(crypto.sha256_hex("hello").len(), crypto.md5_hex("x").len())
print(crypto.hmac_sha256_hex("k", "m").len(), len(crypto.random_bytes(4)))
print(url.parse("http://h:81/p?a=1")["port"], url.decode_query("a=1")["a"])
let r = proc.run_shell("echo hi")
print(r["status"], r["stdout"].contains("hi"))
`,
	},
	{
		ID: "simd-kernels", Title: "SIMD typed-array kernels",
		Source:   "docs/api.md#simd; examples/modern.vt",
		Runnable: true,
		Code: `import "simd"
let v = simd.f64x4(1.0, 2.0, 3.0, 4.0)
let w = simd.i64x4(1, 2, 3, 4)
print(simd.dot(v, v), simd.sum(v), simd.dot_i64(w, w))
print(simd.add(v, v).to_list(), simd.matmul(v, v, 2, 2, 2).to_list())
print(simd.gpu_available())
`,
	},
	{
		ID: "net-http-loopback", Title: "HTTP server and client on loopback (check-only here)",
		Source:   "docs/api.md#net--http; examples/http_server.vt",
		Runnable: false,
		Code: `import "net"
import "http"
let srv = http.listen("127.0.0.1:0", fn(req) { return http.response(200, "ok ${req.path}") })
let resp = http.get("http://" + srv.addr() + "/hi")
print(resp.status, resp.body)
srv.close()
let lst = net.listen("127.0.0.1:0")
print(lst.addr().len() > 0)
lst.close()
`,
	},
	{
		ID: "fibers-channels", Title: "Fibers, channels and generators",
		Source:   "docs/api.md#methods-by-receiver; examples/concurrent.vt",
		Runnable: true,
		Code: `fn squares(n: int) { let mut i = 0 while i < n { yield i * i i += 1 } }
for x in squares(3) { print(x) }
let ch = chan[int](1)
let f = spawn { ch <- 21 return 7 }
print(<-ch, f.join(), f.done())
`,
	},
	{
		ID: "numeric-checked", Title: "Checked arithmetic, wrapping and exact numerics",
		Source:   "docs/api.md#globals-no-import-needed; examples/numeric.vt",
		Runnable: true,
		Code: `print(7 / 2, -7 / 2, 7.0 / 2, 1.0 / 0.0)
print([10, 20, 30][1:3], "hello"[1:3], [1, 2, 3][-1])
print(bigint("99") + 1, decimal("1.5") * 2, int8(200), wrapping_add(1, 2))
try { print(9223372036854775807 + 1) } catch e { print(e) }
`,
	},
	{
		ID: "structs-tour", Title: "Structs, impl methods and exhaustive match",
		Source:   "examples/hello.vt; examples/structs.vt; VANTA_SPEC.md#4-structs-algebraic-enums-exhaustive-match-ownership",
		Runnable: true,
		Code: `struct Vec2 { x: float, y: float }
impl Vec2 {
    fn len2(self) -> float { return self.x * self.x + self.y * self.y }
}
enum Mode { Fast, Safe(int), Custom(float, float) }
let v = Vec2(x: 3.0, y: 4.0)
print(v.len2())
let m: Mode = Mode.Safe(7)
let label = match m {
    Mode.Fast => "fast",
    Mode.Safe(k) => "safe ${k}",
    Mode.Custom(a, b) => "custom",
}
print(label)
`,
	},
	{
		ID: "fib-memo", Title: "Memoized recursion (fib)",
		Source:   "examples/migration/python-vs-vanta/fib.vt; VANTA_SPEC.md#3-functions-contracts-memoization-generics",
		Runnable: true,
		Code: `memo fn fib(n: int) -> int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
print(fib(10), fib(0), fib(1))
print(memo_stats(fib)["hits"] >= 0)
`,
	},
}

func generateExamplesJSONL() ([]byte, error) {
	recs := append([]exampleRecord{}, exampleCatalog...)
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
	var buf bytes.Buffer
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}
