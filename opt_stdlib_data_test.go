// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Differential tests for the json, strings, datetime, url and crypto modules
// on the --opt (Vanta -> C11 -> clang) backend. The tree-walking interpreter
// is the reference; the VM, the native (Go) backend and --opt must print
// byte-identical output. Every member of every module is exercised.

// optDataNativeGaps lists programs whose native-backend output is known to
// differ from the interpreter. These are native-backend bugs, reported rather
// than fixed here; the other three backends are still compared.
var optDataNativeGaps = map[string]string{
	"json_errors": "native says \"expected int, got string\" instead of \"list index must be int, got string\" for a json list indexed by a string",
	"json_static": "native json.stringify cannot encode structs (panics with \"cannot encode main.S_Point\")",
}

var optDataPrograms = []struct{ name, src string }{
	{"json_values", `import "json"

let d = json.parse("{\"name\": \"vanta\", \"n\": 3, \"f\": 2.5, \"neg\": -0, \"big\": 1e300, \"t\": true, \"z\": null, \"xs\": [1, \"two\", 3.0, [4], {\"k\": \"v\"}], \"o\": {\"b\": 1, \"a\": 2}, \"u\": \"\\u00e9\\ud83d\\ude00<&>\"}")
print(d)
print(d["name"], d["n"], d["f"], d["neg"], d["big"], d["t"], d["z"], d["missing"])
print(d["xs"][1], d["xs"][-1]["k"], d["o"])
print(len(d), len(d["xs"]), d.len(), type(d), type(d["xs"]), type(d["z"]), type(d["f"]))
print(d.keys())
print(d["o"].values())
print(d.get("n"), d.get("nope"), d.has("t"), d.has("q"))
print("n" in d, "q" in d, 3.0 in d["xs"], "two" in d["xs"])
print(d["n"] + 1, d["n"] * d["f"], d["n"] / 2, d["n"] % 2, d["n"] ** 2, -d["n"], d["n"] ** -1)
print(d["n"] == 3, d["n"] == 3.0, d["n"] != "3", d["n"] < 10, d["name"] < "zeta", d["xs"] == [1, "two", 3, [4], {"k": "v"}])
print(d["z"] ?? "default", d["n"] ?? 0)
if d["t"] { print("truthy") }
if !d["z"] { print("null falsy") }
let s: string = d["name"]
let n: int = d["n"]
let f: float = d["f"]
let xs: list<int> = json.parse("[1,2,3]")
let m: map<string, int> = d["o"]
print(s, n, f, xs, m)
print("interp: ${d["name"]} has ${d["n"]} and ${d["xs"]}")
print(str(d["o"]) + "!")
for k in d["o"] { print("key", k) }
for x in d["xs"] { print("x", x) }
for c in d["u"] { print(c) }
print(json.stringify(d))
print(json.stringify({"ok": true, "items": [1, 2, 3], "f": 1.0, "g": 1e21, "h": 1e-7, "i": 0.000001, "s": "a\"b\\c\n\t<>& "}))
print(json.stringify([1, 2.5, "x", true]))
print(json.stringify(xs), json.stringify(m), json.stringify("hi"), json.stringify(42), json.stringify(none))
print(int(d["f"]), float(d["n"]), int(json.parse("\" 12 \"")), float(json.parse("\"1e3\"")))
fn strify(x: string) -> string { return "<" + x + ">" }
print(strify(d["name"]))
`},
	{"json_errors", `import "json"

fn p(s: string) {
    try { print(json.parse(s)) } catch e { print("E", e) }
}
p("")
p("   ")
p("{")
p("[1, 2")
p("[1, 2,]")
p("{\"a\" 1}")
p("{\"a\": 1,}")
p("tru")
p("nul")
p("01")
p("-")
p("1.")
p("1e")
p("\"abc")
p("\"\\x\"")
p("\"\\u12\"")
p("\"a\tb\"")
p("[1] x")
p("1e400")
p("-1e400")
p("{\"a\":1,\"a\":2}")
p("[9007199254740993, 9007199254740992, 1.5e3, -0.0, 1E2, 123456789012345678901234567890]")
p("\"\\ud800\"")
p("\"\\udc00x\"")
p("\"\\ud83d\\ude00\\u0041\\/\"")
p("\"\xff\"")
p("[[[[[]]]]]")
p("{}")
p("[]")
p(" \t\n 42 \r\n")
p("\"\u0000\"")
let d = json.parse("{\"a\": [1, 2], \"s\": \"str\", \"n\": null, \"i\": 5, \"f\": 1.5}")
try { print(d["a"][5]) } catch e { print("E", e) }
try { print(d["a"]["x"]) } catch e { print("E", e) }
try { print(d["s"][10]) } catch e { print("E", e) }
try { print(d["s"][1]) } catch e { print("E", e) }
try { print(d["i"]["x"]) } catch e { print("E", e) }
try { print(d["n"]["x"]) } catch e { print("E", e) }
try { print(d[d["a"]]) } catch e { print("E", e) }
try { print(d["s"] + 1) } catch e { print("E", e) }
try { print(d["a"] + d["a"]) } catch e { print("E", e) }
try { print(d["i"] / 0) } catch e { print("E", e) }
try { print(d["i"] % 0) } catch e { print("E", e) }
try { print(d["f"] / 0) } catch e { print("E", e) }
try { print(d["a"] < d["i"]) } catch e { print("E", e) }
try { print(-d["s"]) } catch e { print("E", e) }
try { print(len(d["i"])) } catch e { print("E", e) }
try { print(int(d["s"])) } catch e { print("E", e) }
try { print(int(d["n"])) } catch e { print("E", e) }
try { print(float(d["a"])) } catch e { print("E", e) }
try { print(json.stringify(json.parse("1") / 0.0 * 0.0)) } catch e { print("E", e) }
try { print(json.stringify([1.0 / 0.0])) } catch e { print("E", e) }
try { print(json.stringify(-1.0 / 0.0)) } catch e { print("E", e) }
try { for x in d["i"] { print(x) } } catch e { print("E", e) }
try { print(d["s"] in d["i"]) } catch e { print("E", e) }
try { print(1 in d["s"]) } catch e { print("E", e) }
print(d["i"] + 9223372036854775800)
try { print(d["i"] * 9223372036854775800) } catch e { print("E", e) }
print(d["i"] + 0.5, d["f"] * 2, d["i"] - d["f"])
`},
	{"json_static", `import "json"

struct Point { y: float, x: int, label: string }
struct Box { items: list<Point>, tags: map<string, bool>, owner: option<string> }
enum Color { Red, Green }

fn total(n: int, f: float) -> float { return n + f }
fn first_tag(d: map<string, int>) -> int { return d["a"] }
fn mk() -> int {
    let d = json.parse("{\"v\": 41}")
    return d["v"]
}

let p = Point(1.5, 2, "p<1>")
print(json.stringify(p))
let b = Box([p, Point(0.0, -1, "")], {"z": true, "a": false}, some("me"))
print(json.stringify(b))
print(json.stringify(Box([], {}, none)))
let ok: Result<int, string> = Ok(3)
let er: Result<int, string> = Err("bad")
print(json.stringify(ok), json.stringify(er))
print(json.stringify([[1, 2], [3]]), json.stringify({"k": [1.5, 2.25]}), json.stringify([some(1), none]))
let im: map<int, string> = {}
print(json.stringify(im))
try { print(json.stringify({1: "a"})) } catch e { print("E", e) }
try { print(json.stringify(Color.Red)) } catch e { print("E", e) }
try { print(json.stringify((1, 2))) } catch e { print("E", e) }
try { print(json.stringify([0.1, 1.0 / 0.0])) } catch e { print("E", e) }
let d = json.parse("{\"n\": 2, \"f\": 0.5, \"m\": {\"a\": 7}, \"xs\": [3, 4], \"s\": \"str\"}")
print(total(d["n"], d["f"]), first_tag(d["m"]), mk())
let n2 = d["n"] * 10
print(n2, type(n2))
let ys: list<float> = d["xs"]
print(ys)
let maybe: option<int> = json.parse("null")
let maybe2 = 2
print(maybe, maybe2)
let mut acc = 0
for x in d["xs"] { acc = acc + x }
print(acc)
let mixed = [d["n"], "two", 3.5]
print(mixed, len(mixed), mixed[1])
let cfg = {"name": "x", "n": d["n"], "nested": {"deep": [1, "a"]}}
print(cfg, cfg["nested"]["deep"][1], json.stringify(cfg))
let nn = d["missing"] ?? d["n"]
print(nn, d["s"] ?? "dflt", d["nope"] ?? [1, 2])
print(json.parse(json.stringify(d)) == d)
`},
	{"strings", `import "strings"

let xs = ["hello", "ÄÖÜ straße", "ǅungla ǈ", "ﬃ ΣΑΣ ς", "İstanbul ı", "\x00a\x7f", "", "  \t\n x y \r\n", "日本語テキスト", "🙂😀👍🏽", "a\xcc\x81e", "a\xffb\xc3", "\xe2\x80\x85 sp \xc2\xa0"]
for s in xs {
    print(strings.upper(s), strings.lower(s), strings.len(s), strings.reverse(s))
    print("[" + strings.trim(s) + "]", "[" + strings.trim_left(s) + "]", "[" + strings.trim_right(s) + "]")
    print(strings.join(strings.split(s, ""), "|"), len(strings.split(s, "")), strings.join(strings.split(s, " "), "|"), strings.contains(s, ""), strings.starts_with(s, "a"), strings.ends_with(s, "e"))
    print(strings.replace(s, "", "-"), strings.replace(s, "a", "AA"), strings.repeat(s, 2), strings.join(strings.split(s, " "), "+"))
}
print(strings.join([], ","), strings.join(["a"], ","), strings.join(["a", "b", "c"], ", "), strings.join([1, 2.5, true], "|"))
print(strings.split("a,b,,c", ","), strings.split("", ","), strings.split("abc", "abc"), strings.split(",a,", ","))
print(strings.contains("seafood", "foo"), strings.contains("x", "xy"), strings.starts_with("", ""), strings.ends_with("abc", "bc"))
print(strings.repeat("ab", 0) + "|", strings.repeat("", 5) + "|")
try { print(strings.repeat("a", -1)) } catch e { print("E", e) }
`},
	{"string_methods", `let s = "  a,b,,c  "
print(s.trim_left() + "|", s.ltrim() + "|", "|" + s.trim_right(), "|" + s.rtrim())
print(s.split(","), "héllo".chars(), "".chars(), "abc".replace("b", "XX"), "ab".repeat(3), "-".join(["x", "y"]), ", ".join([1, 2]))
try { print("a".repeat(-1) + "|") } catch e { print("E", e) }
`},
	{"datetime", `import "datetime"

let t = datetime.from_timestamp(1700000000.123456789)
print(t)
print(t.year, t.month, t.day, t.hour, t.minute, t.second, t.weekday())
print(t.timestamp())
print(t.format("%Y-%m-%d %H:%M:%S"))
print(t.format("Mon Jan _2 15:04:05 MST 2006 -0700 Z07:00 .000 .999999999 ,000 pm PM 3 03 002 __2 January Monday 06 1 2 4 5"))
print(t.format("%Y/%m/%d %%Y %q literal text"))
let t2 = t.add_days(40)
print(t2, t2.weekday())
print(t.add_seconds(3600.5), t.add_seconds(-86400 * 200))
print(t.add_days(-365 * 3), t.add_days(0) == t, t2 == t, t2 != t)
let e = datetime.from_timestamp(0)
print(e, e.timestamp(), datetime.from_timestamp(-1.5), datetime.from_timestamp(1e10))
print(datetime.from_timestamp(1710054000), datetime.from_timestamp(1710054000).add_days(1))
print(datetime.from_timestamp(1699160400).add_days(1).format("%Y-%m-%d %H:%M:%S Z07:00 MST"))
let p = datetime.parse("2024-03-10 02:30:00", "%Y-%m-%d %H:%M:%S")
print(p, p.timestamp())
let q = datetime.parse("2023-11-05 01:30:00", "%Y-%m-%d %H:%M:%S")
print(q, q.timestamp())
let z = datetime.parse("2024-02-29T23:59:58Z", "%Y-%m-%dT%H:%M:%SZ07:00")
print(z, z.timestamp(), z.format("%H MST Z07:00"), z.add_days(365))
let o = datetime.parse("2024-06-01 12:00:00 +0530", "%Y-%m-%d %H:%M:%S -0700")
print(o, o.timestamp(), o.format("MST -07:00"))
let n = datetime.parse("2024-06-01 12:00:00 EST", "%Y-%m-%d %H:%M:%S MST")
print(n, n.timestamp(), n.format("MST -0700"))
let fr = datetime.parse("2024-06-01 12:00:00.123456", "%Y-%m-%d %H:%M:%S")
print(fr.timestamp(), fr.format(".000000"))
print(datetime.parse("Jun 3 2024", "Jan 2 2006"), datetime.parse("Tuesday, 04-Jun-24", "Monday, 02-Jan-06"))
print(datetime.parse("2024 100", "2006 002"), datetime.parse("3:04PM", "3:04PM"))
fn tp(s: string, f: string) {
    try { print(datetime.parse(s, f)) } catch e { print("E", e) }
}
tp("2024-13-01", "%Y-%m-%d")
tp("2024-02-30", "%Y-%m-%d")
tp("2024-01-01 25:00", "%Y-%m-%d %H:%M")
tp("2024-01-01x", "%Y-%m-%d")
tp("24-01-01", "%Y-%m-%d")
tp("2024/01/01", "%Y-%m-%d")
tp("", "%Y")
tp("2024-01-01 10:61", "%Y-%m-%d %H:%M")
tp("héllo\t\"", "%Y")
tp("2024 366", "2006 002")
tp("2023 366", "2006 002")
tp("Feb 2024 060", "Jan 2006 002")
tp("12:00 XM", "3:04 PM")
tp("2024-01-01 +2500", "2006-01-02 -0700")
tp("2024-01-01 Foo", "2006-01-02 MST")
let now = datetime.now()
print(now.timestamp() > 1.7e9, type(now))
print("d: ${t}")
print(str(t) + "|" + t.format("%d"))
`},
	{"url", `import "url"

fn up(s: string) {
    try { print(url.parse(s)) } catch e { print("E", e) }
}
up("https://user:pa%20ss@Example.COM:8080/a%20b/c?x=1&y=2&x=3&z=%41+b#frag%21")
up("HTTP://example.com")
up("mailto:joe@example.com?subject=hi")
up("/just/a/path?q")
up("//host.only:99/p")
up("http://[::1]:80/x")
up("http://[fe80::1%25en0]:8080/")
up("http://[::ffff:1.2.3.4]/")
up("http://[1.2.3.4]/")
up("http://[::1/")
up("http://[zz::1]/")
up("http://[::1]x/")
up("http://h:8a/")
up("http://h:99999999999999999999999/")
up("http://a b.com/")
up("http://h/%zz")
up("http://h/p#%zz")
up("1http://x")
up(":foo")
up("a:b/c")
up("rel:ative")
up("x/y:z")
up("cache_object:foo/bar")
up("http://x\x7f/")
up("http://us\xe2\x82\xacr@h/")
up("http://u@v@h/")
up("http://h:1:2/")
up("*")
up("")
up("?a=1;b=2")
up("http://h/?a=%zz&b=1")
up("http://h/?=x&&k&k2=&%41=%42")
up("http://h/ü?é=ü#ö")
up("http://%41.com/")
up("http://h%2e.com/")
up("http://[::1%2]/")
up("http://[::1%25%0a]/")
up("http://[1::2::3]/")
up("http://[12345::]/")
up("http://[1:2:3:4:5:6:7:8:9]/")
let u = url.parse("https://example.com:8443/path?a=1&b=two#top")
print(u["scheme"], u["host"], u["hostname"], u["port"] + 1, u["path"], u["query"]["b"], u["fragment"], u["query"])
print(url.encode_query({"b": "two words", "a": "x&y=z", "c": "ü/~-._*"}))
print(url.encode_query({"n": 1, "f": 2.5, "t": true}))
print(url.encode_query({}))
print(url.encode_query(u["query"]))
fn dq(s: string) {
    try { print(url.decode_query(s)) } catch e { print("E", e) }
}
dq("a=1&b=2&a=3")
dq("x=%20y+z&empty=&noval&=v")
dq("a=1;b=2")
dq("a=%zz&b=%yy")
dq("a=%zz&b=1;c")
dq("")
dq("&&&")
dq("%41%42=%43")
`},
	{"crypto", `import "crypto"
import "raw"

let lens = [0, 1, 3, 54, 55, 56, 57, 63, 64, 65, 111, 112, 119, 120, 127, 128, 129, 1000, 4097]
for n in lens {
    let s = "abcdefghijklmnopqrstuvwxyz0123456789".repeat(120)[0:n]
    print(n, crypto.sha256_hex(s), crypto.sha1_hex(s), crypto.md5_hex(s))
    print(crypto.hmac_sha256_hex(s, "msg"), crypto.hmac_sha256_hex("key", s))
}
let longkey = "k".repeat(200)
print(crypto.hmac_sha256_hex(longkey, "data"), crypto.hmac_sha256_hex("", ""), crypto.hmac_sha256_hex("x".repeat(64), "y"))
print(crypto.sha256_hex("héllo wörld 🙂"), crypto.md5_hex("\x00\xff\x80"))
let b = raw.from_string("bytes!")
print(crypto.sha256_hex(b), crypto.sha1_hex(b), crypto.md5_hex(b), crypto.hmac_sha256_hex(b, b))
let r = crypto.random_bytes(16)
print(r.len(), crypto.random_bytes(0).len())
try { print(crypto.random_bytes(-1).len()) } catch e { print("E", e) }
try { print(crypto.sha256_hex(5)) } catch e { print("E", e) }
try { print(crypto.md5_hex([1, 2])) } catch e { print("E", e) }
try { print(crypto.hmac_sha256_hex("k", 1.5)) } catch e { print("E", e) }
`},
}

// optDataNeedCC skips the test when no C compiler is available for --opt.
func optDataNeedCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
}

// optDataBuild compiles src with --opt and returns the binary path.
func optDataBuild(t *testing.T, src string) string {
	t.Helper()
	optDataNeedCC(t)
	bin := filepath.Join(t.TempDir(), "optdata_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("compileOptBinary failed: %v", err)
	}
	return bin
}

// optDataRun runs an --opt binary with extra environment variables and
// returns its stdout; a non-zero exit fails the test.
func optDataRun(t *testing.T, bin string, env ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("opt binary failed: %v\nstdout: %q\nstderr: %q", err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// optDataDiff reports the first differing line of two outputs.
func optDataDiff(t *testing.T, backend, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			t.Fatalf("%s differs from --interp at line %d:\n %s: %q\n interp: %q", backend, i+1, backend, gl, wl)
		}
	}
	t.Fatalf("%s differs from --interp", backend)
}

// optDataCompare runs src on all four backends and requires identical output.
// skipNative names a known native-backend gap ("" compares native too).
func optDataCompare(t *testing.T, src, skipNative string) {
	t.Helper()
	if errs := checkSrc(src); len(errs) > 0 {
		t.Fatalf("checker errors: %v", errs)
	}
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter (reference) failed: %v\noutput so far: %q", err, want)
	}
	vm, err := runVMSrc(src, ".")
	if err != nil {
		t.Fatalf("vm failed: %v", err)
	}
	optDataDiff(t, "vm", vm, want)
	if skipNative != "" {
		t.Logf("native backend not compared (known gap): %s", skipNative)
	} else if nat, err := runNativeSrc(src, "."); errors.Is(err, errNativeSkip) {
		t.Log("native backend skipped: go toolchain not available")
	} else if err != nil {
		t.Fatalf("native failed: %v\noutput: %q", err, nat)
	} else {
		optDataDiff(t, "native", nat, want)
	}
	optDataDiff(t, "opt", optDataRun(t, optDataBuild(t, src)), want)
}

func TestOptStdlibDataBackends(t *testing.T) {
	for _, p := range optDataPrograms {
		t.Run(p.name, func(t *testing.T) {
			optDataCompare(t, p.src, optDataNativeGaps[p.name])
		})
	}
}

// The json_demo and todo examples need json/args and now build under --opt.
func TestOptStdlibDataExamples(t *testing.T) {
	for _, name := range []string{"json_demo.vt", "todo.vt"} {
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("examples", name))
			if err != nil {
				t.Fatal(err)
			}
			t.Chdir(t.TempDir()) // json_demo writes out.json
			optDataCompare(t, string(src), "")
		})
	}
}

// TestOptDataInterpHelper is not a real test: TestOptStdlibDatetimeZones
// re-runs the test binary with it selected and a different TZ, because the
// interpreter's local zone (time.Local) is fixed when the process starts.
func TestOptDataInterpHelper(t *testing.T) {
	src, out := os.Getenv("VANTA_OPTDATA_SRC"), os.Getenv("VANTA_OPTDATA_OUT")
	if src == "" || out == "" {
		t.Skip("helper process only")
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	res, rerr := runInterpSrc(string(b), ".")
	if rerr != nil {
		res += "ERROR: " + rerr.Error()
	}
	if err := os.WriteFile(out, []byte(res), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The datetime module formats and parses in the local zone; check --opt
// against the interpreter in zones with DST, half-hour and 30-minute-DST rules.
func TestOptStdlibDatetimeZones(t *testing.T) {
	var src string
	for _, p := range optDataPrograms {
		if p.name == "datetime" {
			src = p.src
		}
	}
	bin := optDataBuild(t, src)
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "dt.vt")
	if err := os.WriteFile(srcFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"UTC", "America/New_York", "Asia/Kolkata", "Australia/Lord_Howe", "Europe/Dublin"} {
		t.Run(strings.ReplaceAll(zone, "/", "_"), func(t *testing.T) {
			if _, err := time.LoadLocation(zone); err != nil {
				t.Skipf("zone %s not available: %v", zone, err)
			}
			outFile := filepath.Join(dir, "out_"+strings.ReplaceAll(zone, "/", "_"))
			cmd := exec.Command(os.Args[0], "-test.run=^TestOptDataInterpHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "TZ="+zone, "VANTA_OPTDATA_SRC="+srcFile, "VANTA_OPTDATA_OUT="+outFile)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("interpreter helper failed: %v\n%s", err, out)
			}
			want, err := os.ReadFile(outFile)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(want), "ERROR: ") {
				t.Fatalf("interpreter failed: %s", want)
			}
			if zone == "UTC" && !strings.Contains(string(want), " UTC 2023 +0000 Z ") {
				t.Fatalf("helper did not run in UTC:\n%s", want)
			}
			optDataDiff(t, "opt", optDataRun(t, bin, "TZ="+zone), string(want))
		})
	}
}

// optDataVantaLit renders arbitrary bytes as a Vanta string literal.
func optDataVantaLit(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\' || c == '$':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "\\x%02x", c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// optDataGenJSON produces a random, mostly valid JSON document.
func optDataGenJSON(r *rand.Rand, depth int) string {
	k := r.Intn(10)
	if depth > 3 && k >= 7 {
		k = r.Intn(7)
	}
	switch k {
	case 0:
		return []string{"null", "true", "false"}[r.Intn(3)]
	case 1:
		return strconv.FormatInt(r.Int63n(2000)-1000, 10)
	case 2:
		return []string{"9223372036854775807", "-9223372036854775808", "9223372036854775808", "12345678901234567890123",
			"0", "-0", "1e2", "1E+2", "2.5e-3", "-0.0", "1e308", "1e-320", "123.456", "0.1", "1e21", "1e20", "5e-324",
			"9007199254740993", "100000000000000000000000.5", "3.0", "4.000"}[r.Intn(21)]
	case 3:
		return strconv.FormatFloat((r.Float64()-0.5)*math10(r.Intn(40)-20), 'g', -1, 64)
	case 4, 5:
		var b strings.Builder
		b.WriteByte('"')
		pieces := []string{"a", "Z", " ", "\\\"", "\\\\", "\\/", "\\b", "\\f", "\\n", "\\r", "\\t", "\\u0041", "\\u00e9",
			"\\u2028", "\\ud83d\\ude00", "\\ud800", "\\udfff", "\\u0000", "\\u001f", "é", "日本", "🙂", "<", ">", "&",
			"\x7f", "'", "${x}", "%", "\xc3\xa9", "\\uFFFE"}
		for n := r.Intn(6); n > 0; n-- {
			b.WriteString(pieces[r.Intn(len(pieces))])
		}
		b.WriteByte('"')
		return b.String()
	case 6:
		return optDataGenJSON(r, depth+4)
	case 7, 8:
		var parts []string
		for n := r.Intn(4); n > 0; n-- {
			parts = append(parts, optDataGenJSON(r, depth+1))
		}
		return "[" + strings.Join(parts, []string{",", ", ", " ,\n"}[r.Intn(3)]) + "]"
	default:
		var parts []string
		keys := []string{"a", "b", "z", "A", "", "key", "é", "a b", "1", "\\u0061"}
		for n := r.Intn(4); n > 0; n-- {
			parts = append(parts, "\""+keys[r.Intn(len(keys))]+"\": "+optDataGenJSON(r, depth+1))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
}

func math10(n int) float64 {
	f := 1.0
	for ; n > 0; n-- {
		f *= 10
	}
	for ; n < 0; n++ {
		f /= 10
	}
	return f
}

// Fuzz-style table: random JSON documents (and corrupted variants) are parsed,
// printed, stringified and round-tripped; --opt must match the interpreter,
// including every parse-error message.
func TestOptStdlibJSONRoundTripFuzz(t *testing.T) {
	optDataNeedCC(t)
	r := rand.New(rand.NewSource(20261210))
	var prog strings.Builder
	prog.WriteString(`import "json"

fn p(s: string) {
    try {
        let v = json.parse(s)
        let a = json.stringify(v)
        let b = json.stringify(json.parse(a))
        print(type(v), v)
        print(a, a == b, len(a))
    } catch e { print("E", e) }
}
`)
	docs := 0
	for i := 0; i < 160; i++ {
		doc := optDataGenJSON(r, 0)
		docs++
		fmt.Fprintf(&prog, "p(%s)\n", optDataVantaLit(doc))
		if i%2 == 0 && len(doc) > 1 {
			// Corrupt the document: truncate, drop, duplicate or replace a byte.
			bad := []byte(doc)
			pos := r.Intn(len(bad))
			switch r.Intn(4) {
			case 0:
				bad = bad[:pos]
			case 1:
				bad = append(bad[:pos], bad[pos+1:]...)
			case 2:
				bad = append(bad[:pos+1], bad[pos:]...)
			default:
				bad[pos] = "{}[],:\"\\ x0-.e\xff\x01"[r.Intn(17)]
			}
			docs++
			fmt.Fprintf(&prog, "p(%s)\n", optDataVantaLit(string(bad)))
		}
	}
	src := prog.String()
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter failed: %v", err)
	}
	if n := strings.Count(want, "\n"); n < docs {
		t.Fatalf("expected at least %d output lines, got %d", docs, n)
	}
	vm, err := runVMSrc(src, ".")
	if err != nil {
		t.Fatalf("vm failed: %v", err)
	}
	optDataDiff(t, "vm", vm, want)
	optDataDiff(t, "opt", optDataRun(t, optDataBuild(t, src)), want)
}

// Hash table: random inputs around the 55/56/64-byte padding boundaries and
// multi-block lengths, checked against Go's crypto packages and the
// interpreter.
func TestOptStdlibCryptoHashTable(t *testing.T) {
	optDataNeedCC(t)
	r := rand.New(rand.NewSource(7))
	lens := []int{0, 1, 2, 3, 31, 32, 33, 54, 55, 56, 57, 63, 64, 65, 100, 111, 112, 113, 119, 120, 127, 128, 129, 191, 192, 255, 256, 257, 1000, 4095, 4096, 4097}
	for i := 0; i < 16; i++ {
		lens = append(lens, r.Intn(700))
	}
	var prog, want strings.Builder
	prog.WriteString("import \"crypto\"\n\n")
	for i, n := range lens {
		msg := make([]byte, n)
		for j := range msg {
			if i%3 == 0 {
				msg[j] = byte('a' + r.Intn(26))
			} else {
				msg[j] = byte(r.Intn(256))
			}
		}
		key := make([]byte, []int{0, 5, 63, 64, 65, 200}[i%6])
		for j := range key {
			key[j] = byte(r.Intn(256))
		}
		m, k := optDataVantaLit(string(msg)), optDataVantaLit(string(key))
		fmt.Fprintf(&prog, "print(crypto.sha256_hex(%s), crypto.sha1_hex(%s), crypto.md5_hex(%s), crypto.hmac_sha256_hex(%s, %s))\n", m, m, m, k, m)
		s256, s1, m5 := sha256.Sum256(msg), sha1.Sum(msg), md5.Sum(msg)
		mac := hmac.New(sha256.New, key)
		mac.Write(msg)
		fmt.Fprintf(&want, "%s %s %s %s\n", hex.EncodeToString(s256[:]), hex.EncodeToString(s1[:]), hex.EncodeToString(m5[:]), hex.EncodeToString(mac.Sum(nil)))
	}
	src := prog.String()
	interp, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter failed: %v", err)
	}
	optDataDiff(t, "interp vs Go crypto", interp, want.String())
	optDataDiff(t, "opt", optDataRun(t, optDataBuild(t, src)), want.String())
}
