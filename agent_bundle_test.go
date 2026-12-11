// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAgentBundleSnippets guards the code snippets quoted in AGENTS.md,
// docs/api.md, docs/capability-matrix.md and llms.txt: each must parse and
// type-check cleanly, and the runtime spot-checks must produce the claimed
// output. If a signature or behaviour drifts, this test fails instead of
// the agent bundle silently rotting.
func TestAgentBundleSnippets(t *testing.T) {
	snippets := map[string]string{
		"globals": `
print(len("héllo"), str(42), int("7"), float("1.5"), bool(0), type(1))
print(abs(-3), min(1, 9), max([1, 9]), sum([1, 2, 3]))
print(range(3), range(2, 5))
print(map([1, 2], fn(x) => x * 2), filter([1, 2, 3], fn(x) => x > 1))
print(reduce([1, 2, 3], fn(a, b) => a + b, 0), sorted([3, 1]))
print(enumerate(["a", "b"]), zip([1], ["a"]), contains([1, 2], 2))
print(set(1, 2, 2), copy([1]), dbg(1))
print(bigint("99") + 1, decimal("1.5") * 2, int8(200), wrapping_add(1, 2))
`,
		"methods": `
let mut xs = [3, 1, 2]
xs.push(4)
print(xs.len(), xs.pop(), xs.first(), xs.last(), xs.sum())
print(xs.map(fn(x) => x * 2), xs.slice(0, 2), xs.sorted())
let s = "Héllo"
print(s.len(), s.upper(), s.lower(), s[1], s[-1], s[1:3])
print("a,b".split(","), ["x", "y"].join("-"), s.contains("ll"))
let m = {"a": 1}
print(m.keys(), m.values(), m.get("b"), m["missing"], m.has("a"))
print(m.entries())
let st = set(1, 2)
print(st.len(), st.contains(2), st.union(set(3)), st.to_list())
let o: int? = some(5)
print(o.is_some(), o.unwrap(), o.unwrap_or(0), none ?? 42)
`,
		"math_strings": `
import "math"
import "strings"
print(math.sqrt(16.0), math.floor(2.7), math.abs(-3), math.atan2(1.0, 1.0))
print(math.max(1, 9, 3), math.min([4, 2]), 2.0 ** 10.0)
print(strings.upper("a"), strings.reverse("abc"), strings.repeat("ab", 2))
print(strings.split("a,b", ","), strings.join(["a", "b"], "+"))
print(strings.len("héllo"), strings.trim(" x "), strings.contains("abc", "b"))
`,
		"json_os_io": `
import "json"
import "os"
import "io"
let d = json.parse("{\"a\": [1, 2]}")
print(d["a"][1], json.stringify({"k": true}))
print(os.basename("/a/b.txt"), os.extname("f.vt"), os.join("a", "b"))
print(os.dirname("/a/b"), os.exists("/tmp"), os.is_dir("/tmp"))
io.write_file("/tmp/agent-bundle.txt", "data")
print(io.read_file("/tmp/agent-bundle.txt"))
`,
		"time_random": `
import "time"
import "random"
print(time.time() > 0.0, time.now() > 0.0)
random.seed(42)
print(random.randint(5, 5), random.rand() >= 0.0)
time.sleep(0)
`,
		"re_datetime": `
import "re"
import "datetime"
print(re.match("^a+$", "aaa"), re.find("[0-9]+", "x42y"))
print(re.find_all("[0-9]", "a1b2"), re.replace("[0-9]", "a1b2", "#"))
let rx = re.compile("([0-9]+)")
print(rx.match("a1"), rx.find("a42"), rx.groups("a42"))
let dt = datetime.from_timestamp(86400.0)
print(dt.format("%Y-%m-%d"), dt.timestamp(), dt.add_days(1).format("%d"))
print(datetime.parse("2024-01-02 03:04:05", "%Y-%m-%d %H:%M:%S").format("%Y"))
`,
		"array_raw_arena": `
import "array"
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
		"crypto_url_proc": `
import "crypto"
import "url"
import "proc"
print(crypto.sha256_hex("hello").len(), crypto.md5_hex("x").len())
print(crypto.hmac_sha256_hex("k", "m").len(), len(crypto.random_bytes(4)))
print(url.parse("http://h:81/p?a=1")["port"], url.decode_query("a=1")["a"])
let r = proc.run_shell("echo hi")
print(r["status"], r["stdout"].contains("hi"))
`,
		"simd": `
import "simd"
let v = simd.f64x4(1.0, 2.0, 3.0, 4.0)
let w = simd.i64x4(1, 2, 3, 4)
print(simd.dot(v, v), simd.sum(v), simd.dot_i64(w, w))
print(simd.add(v, v).to_list(), simd.matmul(v, v, 2, 2, 2).to_list())
print(simd.gpu_available())
`,
		"net_http": `
import "net"
import "http"
let srv = http.listen("127.0.0.1:0", fn(req) { return http.response(200, "ok ${req.path}") })
let resp = http.get("http://" + srv.addr() + "/hi")
print(resp.status, resp.body)
srv.close()
let lst = net.listen("127.0.0.1:0")
print(lst.addr().len() > 0)
lst.close()
`,
		"fibers_generators": `
fn squares(n: int) { let mut i = 0 while i < n { yield i * i i += 1 } }
for x in squares(3) { print(x) }
let ch = chan[int](1)
let f = spawn { ch <- 21 return 7 }
print(<-ch, f.join(), f.done())
`,
		"numeric_edge": `
print(7 / 2, -7 / 2, 7.0 / 2, 1.0 / 0.0)
print([10, 20, 30][1:3], "hello"[1:3], [1, 2, 3][-1])
try { print(9223372036854775807 + 1) } catch e { print(e) }
`,
	}
	for name, src := range snippets {
		if errs := checkSrc(src); len(errs) > 0 {
			t.Errorf("snippet %s: checker errors: %v", name, errs)
		}
	}

	// Runtime spot-checks for behaviours claimed in VANTA_SPEC.md §2/§5 and
	// docs/api.md (identical on interpreter and VM).
	runtimeCases := []struct{ name, src, want string }{
		{"rune-index", `print("héllo"[1], len("héllo"))`, "é 5\n"},
		{"negative-index", `print([1, 2, 3][-1], "abc"[-1])`, "3 c\n"},
		{"colon-slice", `print([10, 20, 30, 40][1:3], "hello"[1:3])`, "[20, 30] el\n"},
		{"map-missing-none", `let m = {"a": 1} print(m["missing"])`, "none\n"},
		{"overflow-caught", `try { print(1 / 0) } catch e { print("caught", e) }`, "caught division by zero\n"},
		{"sorted-nonmutating", `
let mut xs = [3, 1, 2]
let ys = sorted(xs)
xs.push(4)
print(ys, xs)`, "[1, 2, 3] [3, 1, 2, 4]\n"},
		{"copy-independent", `
let mut xs = [1, 2]
let mut ys = copy(xs)
ys.push(3)
print(xs, ys)`, "[1, 2] [1, 2, 3]\n"},
		{"re-replace-order", `
import "re"
print(re.replace("[0-9]", "a1b2", "#"))`, "a#b#\n"},
		{"set-len-method", `print(set(1, 2, 2).len())`, "2\n"},
	}
	for _, tc := range runtimeCases {
		for _, run := range []struct {
			name string
			fn   func(string, string) (string, error)
		}{{"vm", runVMSrc}, {"interp", runInterpSrc}} {
			got, err := run.fn(tc.src, ".")
			if err != nil {
				t.Errorf("%s/%s: run error: %v (out=%q)", tc.name, run.name, err, got)
				continue
			}
			if got != tc.want {
				t.Errorf("%s/%s: got %q, want %q", tc.name, run.name, got, tc.want)
			}
		}
	}
}

// TestAgentBundleExamples checks every reference example parses/checks and
// runs the fast, side-effect-free subset on the VM, so the examples quoted
// from AGENTS.md/llms.txt cannot silently rot. Deliberately check-only:
// json_demo (writes out.json), http_server (sockets), showcase_* and
// bench_chart (heavy), owned by the full suite in mainstream_test.go.
func TestAgentBundleExamples(t *testing.T) {
	checkOnly := []string{
		"bench_chart.vt", "http_server.vt", "json_demo.vt",
		"showcase_contracts_dp.vt", "showcase_mandelbrot.vt", "showcase_ml.vt",
	}
	runVM := []string{
		"hello.vt", "fizzbuzz.vt", "modern.vt", "numeric.vt",
		"concurrent.vt", "structs.vt", "systems.vt", "ownership.vt", "todo.vt",
	}
	for _, name := range append(append([]string{}, checkOnly...), runVM...) {
		path := filepath.Join("examples", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		prog, err := ParseSource(string(data), path)
		if err != nil {
			t.Errorf("%s: parse: %v", name, err)
			continue
		}
		if errs := CheckProgram(prog, path); len(errs) > 0 {
			t.Errorf("%s: check: %v", name, errs)
		}
	}
	for _, name := range runVM {
		path := filepath.Join("examples", name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		prog, err := ParseSource(string(data), path)
		if err != nil {
			t.Fatalf("%s: parse: %v", name, err)
		}
		out, rerr := runVMSrc(string(data), filepath.Dir(path))
		_ = prog
		if rerr != nil {
			t.Errorf("%s: VM run: %v (out=%.200q)", name, rerr, out)
		}
		if strings.TrimSpace(out) == "" {
			t.Errorf("%s: VM run produced no output", name)
		}
	}
	// Project-layout example must check (relative import lib/mathx).
	for _, rel := range []string{
		filepath.Join("examples", "project", "main.vt"),
		filepath.Join("examples", "project", "lib", "mathx.vt"),
	} {
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		prog, err := ParseSource(string(data), rel)
		if err != nil {
			t.Errorf("%s: parse: %v", rel, err)
			continue
		}
		if errs := CheckProgram(prog, rel); len(errs) > 0 {
			t.Errorf("%s: check: %v", rel, errs)
		}
	}
}
