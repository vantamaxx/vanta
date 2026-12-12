// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// stdlibJSONRecord mirrors the docs/stdlib.json record shape emitted by
// `vanta docgen` (docgen.go).
type stdlibJSONRecord struct {
	Name      string `json:"name"`
	Qualified string `json:"qualified"`
	Kind      string `json:"kind"`
	Module    string `json:"module"`
	Receiver  string `json:"receiver"`
	Signature string `json:"signature"`
	Params    []struct {
		Name string `json:"name"`
	} `json:"params"`
}

// TestStdlibCompleteness enumerates docs/stdlib.json and verifies every
// record is callable through the checker registries (builtinCheckSigs,
// stdlibModuleType, builtinMemberNames + MethodTypeOn), and conversely
// that every checker-registry entry has a record — so the generated docs
// and the checker cannot silently drift apart in either direction.
// Registry-level callable checks are complemented by end-to-end
// cross-backend probes for the newest APIs below.
func TestStdlibCompleteness(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("docs", "stdlib.json"))
	if err != nil {
		t.Fatalf("read docs/stdlib.json: %v", err)
	}
	var doc struct {
		Records []stdlibJSONRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse docs/stdlib.json: %v", err)
	}
	if len(doc.Records) == 0 {
		t.Fatal("docs/stdlib.json has no records")
	}
	byQualified := map[string]stdlibJSONRecord{}
	for _, r := range doc.Records {
		if _, dup := byQualified[r.Qualified]; dup {
			t.Errorf("duplicate record %q", r.Qualified)
		}
		byQualified[r.Qualified] = r
	}

	chk := &Checker{}
	samples := receiverSamples()
	checkFn := func(q string, ft *VType, rec stdlibJSONRecord) {
		if ft == nil {
			t.Errorf("record %s: not callable via checker (no signature)", q)
			return
		}
		if ft.Kind == "fn" && len(rec.Params) != len(ft.Params) && !ft.Variadic {
			t.Errorf("record %s: docs/stdlib.json has %d params, checker has %d (regen with `vanta docgen docs`)",
				q, len(rec.Params), len(ft.Params))
		}
	}

	// Docs -> checker: every record resolves.
	// some/Some/ok/Ok/err/Err are special-cased in the checker's call
	// handling rather than builtinCheckSigs (see docgen.go).
	ctorGlobals := map[string]bool{"some": true, "Some": true, "ok": true, "Ok": true, "err": true, "Err": true}
	for _, r := range doc.Records {
		switch r.Kind {
		case "global-function":
			if !ctorGlobals[r.Name] {
				checkFn(r.Qualified, builtinCheckSigs[r.Name], r)
			}
		case "global-value":
			if builtinCheckSigs[r.Name] == nil {
				t.Errorf("record %s: global %q missing from builtinCheckSigs", r.Qualified, r.Name)
			}
		case "module-function", "module-value":
			mt := stdlibModuleType(r.Module)
			if mt == nil {
				t.Errorf("record %s: unknown module %q", r.Qualified, r.Module)
				continue
			}
			checkFn(r.Qualified, mt.Members[r.Name], r)
		case "method", "field":
			if samples[r.Receiver] == nil {
				t.Errorf("record %s: no receiver sample for kind %q", r.Qualified, r.Receiver)
				continue
			}
			found := false
			for _, n := range builtinMemberNames(r.Receiver) {
				if n == r.Name {
					found = true
				}
			}
			if !found {
				t.Errorf("record %s: not in builtinMemberNames(%q)", r.Qualified, r.Receiver)
				continue
			}
			// Methods with "->" in the signature must have a checker
			// function type; bare fields (datetime.year, …) need not.
			if strings.Contains(r.Signature, "->") {
				checkFn(r.Qualified, chk.MethodTypeOn(samples[r.Receiver], r.Name), r)
			}
		default:
			t.Errorf("record %s: unexpected kind %q", r.Qualified, r.Kind)
		}
	}

	// Checker -> docs: every registry entry has a record.
	requireRecord := func(q string) {
		if _, ok := byQualified[q]; !ok {
			t.Errorf("checker entry %s has no docs/stdlib.json record (regen with `vanta docgen docs`)", q)
		}
	}
	for name := range builtinCheckSigs {
		requireRecord(name)
	}
	for mod := range stdlibNames {
		for member := range stdlibModuleType(mod).Members {
			requireRecord(mod + "." + member)
		}
	}
	for _, kind := range methodReceiverKinds {
		for _, n := range builtinMemberNames(kind) {
			requireRecord(kind + "." + n)
		}
	}

	// The APIs added for stdlib completeness must also pass the real
	// checker on a call site (not just exist in the registries).
	probes := map[string]string{
		"os.stat":                    `import "os"` + "\nlet _s = os.stat(\"/tmp\")\n",
		"os.rename":                  `import "os"` + "\nlet _b = os.rename(\"/tmp/a\", \"/tmp/b\")\n",
		"os.walk":                    `import "os"` + "\nlet _w = os.walk(\"/tmp\")\n",
		"crypto.sha512_hex":          `import "crypto"` + "\nlet _s = crypto.sha512_hex(\"x\")\n",
		"crypto.sha512":              `import "crypto"` + "\nlet _s = crypto.sha512(\"x\")\n",
		"crypto.sha256":              `import "crypto"` + "\nlet _s = crypto.sha256(\"x\")\n",
		"crypto.pbkdf2":              `import "crypto"` + "\nlet _s = crypto.pbkdf2(\"p\", \"s\", 1, 32)\n",
		"encoding.base64_encode":     `import "encoding"` + "\nlet _s = encoding.base64_encode(\"x\")\n",
		"encoding.base64_decode":     `import "encoding"` + "\nlet _s = encoding.base64_decode(\"eA==\")\n",
		"encoding.base64_url_encode": `import "encoding"` + "\nlet _s = encoding.base64_url_encode(\"x\")\n",
		"encoding.base64_url_decode": `import "encoding"` + "\nlet _s = encoding.base64_url_decode(\"eA==\")\n",
		"encoding.hex_encode":        `import "encoding"` + "\nlet _s = encoding.hex_encode(\"x\")\n",
		"encoding.hex_decode":        `import "encoding"` + "\nlet _s = encoding.hex_decode(\"78\")\n",
		"string.find":                "let _s = \"hello\".find(\"l\")\n",
		"string.rfind":               "let _s = \"hello\".rfind(\"l\")\n",
		"string.count":               "let _s = \"hello\".count(\"l\")\n",
		"strings.find":               `import "strings"` + "\nlet _s = strings.find(\"hello\", \"l\")\n",
		"strings.rfind":              `import "strings"` + "\nlet _s = strings.rfind(\"hello\", \"l\")\n",
		"strings.count":              `import "strings"` + "\nlet _s = strings.count(\"hello\", \"l\")\n",
		"datetime.add_minutes":       `import "datetime"` + "\nlet _d = datetime.now().add_minutes(1)\n",
		"datetime.add_hours":         `import "datetime"` + "\nlet _d = datetime.now().add_hours(1)\n",
		"datetime.sub_seconds":       `import "datetime"` + "\nlet _d = datetime.now().sub_seconds(1)\n",
		"datetime.sub_minutes":       `import "datetime"` + "\nlet _d = datetime.now().sub_minutes(1)\n",
		"datetime.sub_hours":         `import "datetime"` + "\nlet _d = datetime.now().sub_hours(1)\n",
		"datetime.sub_days":          `import "datetime"` + "\nlet _d = datetime.now().sub_days(1)\n",
		"datetime.diff_seconds":      `import "datetime"` + "\nlet _d = datetime.now()\nlet _f = _d.diff_seconds(_d)\n",
		"datetime.format_rfc3339":    `import "datetime"` + "\nlet _s = datetime.now().format_rfc3339()\n",
		"datetime.parse_rfc3339":     `import "datetime"` + "\nlet _d = datetime.parse_rfc3339(\"2024-01-02T03:04:05Z\")\n",
	}
	qs := make([]string, 0, len(probes))
	for q := range probes {
		qs = append(qs, q)
	}
	sort.Strings(qs)
	for _, q := range qs {
		if _, ok := byQualified[q]; !ok {
			t.Errorf("new API %s missing from docs/stdlib.json", q)
		}
		if errs := checkSrc(probes[q]); len(errs) > 0 {
			t.Errorf("checker probe for %s: %v", q, errs)
		}
	}
}

func TestStdlibCryptoSha512AndPbkdf2(t *testing.T) {
	src := `
import "crypto"
import "encoding"
import "array"
print(crypto.sha512_hex("abc"))
print(crypto.sha512_hex(""))
print(crypto.sha512_hex("abc") == encoding.hex_encode(crypto.sha512("abc")))
print(crypto.sha256("abc").len(), crypto.sha512("abc").len())
print(encoding.hex_encode(crypto.sha256("abc")))
print(crypto.sha512_hex(array.u8([104, 105])) == crypto.sha512_hex("hi"))
print(encoding.hex_encode(crypto.pbkdf2("password", "salt", 1, 32)))
print(encoding.hex_encode(crypto.pbkdf2("password", "salt", 2, 32)))
print(crypto.pbkdf2("password", "salt", 1, 16).len(), encoding.hex_encode(crypto.pbkdf2("password", "salt", 4096, 16)))
print(encoding.hex_encode(crypto.pbkdf2("password", "salt", 1, 40)))
try { crypto.pbkdf2("p", "s", 0, 32) } catch e { print(e) }
try { crypto.pbkdf2("p", "s", 1, -1) } catch e { print(e) }
try { crypto.sha512_hex(5) } catch e { print(e) }
`
	want := "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f\n" +
		"cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e\n" +
		"true\n32 64\n" +
		"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad\n" +
		"true\n" +
		"120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b\n" +
		"ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43\n" +
		"16 c5e478d59288c841aa530db6845c4c8d\n" +
		"120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b4dbf3a2f3dad3377\n" +
		"pbkdf2: iterations must be positive\n" +
		"pbkdf2: keylen must be positive\n" +
		"expected string or bytes, got int\n"
	assertAllFourBackends(t, src, want)
}

func TestStdlibStringFindRFindCount(t *testing.T) {
	src := `
import "strings"
print("hello".find("l"), "hello".find("z"), "hello".find(""), "hello".rfind("l"), "hello".rfind(""))
print("aaa".count("a"), "aaa".count("aa"), "hello".count(""), "".count(""), "".find("x"), "".rfind(""), "".find(""))
print("héllo".find("llo"), "héllo".rfind("l"), "héllo".count("l"), "héllo".len())
print("abcabc".find("bc"), "abcabc".rfind("bc"), "abcabc".count("bc"))
print(strings.find("hello", "l"), strings.rfind("hello", "l"), strings.count("aaa", "a"))
`
	want := "2 -1 0 3 5\n" +
		"3 1 6 1 -1 0 0\n" +
		"2 3 2 5\n" +
		"1 4 2\n" +
		"2 3 3\n"
	assertAllFourBackends(t, src, want)
}

func TestStdlibDatetimeArithmetic(t *testing.T) {
	src := `
import "datetime"
let d = datetime.parse_rfc3339("2024-01-02T03:04:05Z")
print(d.format_rfc3339())
print(d.format("%Y-%m-%d %H:%M:%S"))
print(d.add_seconds(90).format("%H:%M:%S"), d.add_minutes(90).format("%H:%M"), d.add_hours(26).format("%d %H"), d.add_days(1).format("%d"))
print(d.sub_seconds(5).format("%H:%M:%S"), d.sub_minutes(4).format("%H:%M"), d.sub_hours(3).format("%H"), d.sub_days(1).format("%d"))
print(d.add_seconds(1.5).diff_seconds(d), d.diff_seconds(d.add_seconds(0.25)))
print(d.diff_seconds(d), d.add_days(2).diff_seconds(d), d.diff_seconds(d.add_hours(1)))
let e = datetime.parse_rfc3339("2024-01-02T03:04:05+02:00")
print(e.format_rfc3339(), e.hour, e.diff_seconds(d))
try { datetime.parse_rfc3339("2024-13-02T03:04:05Z") } catch err { print(err) }
try { datetime.parse_rfc3339("junk") } catch err { print(err) }
`
	want := "2024-01-02T03:04:05Z\n" +
		"2024-01-02 03:04:05\n" +
		"03:05:35 04:34 03 05 03\n" +
		"03:04:00 03:00 00 01\n" +
		"1.5 -0.25\n" +
		"0 172800 -3600\n" +
		"2024-01-02T03:04:05+02:00 3 -7200\n" +
		"datetime.parse_rfc3339: parsing time \"2024-13-02T03:04:05Z\": month out of range\n" +
		"datetime.parse_rfc3339: parsing time \"junk\" as \"2006-01-02T15:04:05Z07:00\": cannot parse \"junk\" as \"2006\"\n"
	assertAllFourBackends(t, src, want)

	// Wrong-type diff_seconds argument: `any` variables are not
	// supported in --opt at all, so this runs on the Go backends.
	badSrc := `
import "datetime"
let d = datetime.parse_rfc3339("2024-01-02T03:04:05Z")
let x: any = 5
try { d.diff_seconds(x) } catch err { print(err) }
`
	badWant := "diff_seconds argument must be a datetime, got int\n"
	run := func(name string, fn func(string, string) (string, error)) {
		out, err := fn(badSrc, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out != badWant {
			t.Fatalf("%s: got %q want %q", name, out, badWant)
		}
	}
	run("interp", runInterpSrc)
	run("vm", runVMSrc)
	run("native", runNativeSrc)
}

func TestStdlibEncoding(t *testing.T) {
	src := `
import "encoding"
print(encoding.base64_encode("hello"), encoding.base64_encode(""))
print(encoding.base64_decode("aGVsbG8=").to_string(), encoding.base64_decode("").len())
print(encoding.base64_url_encode("\xfb\xff"), encoding.base64_url_decode("-_8=").len())
print(encoding.hex_encode("hi"), encoding.hex_decode("6869").to_string(), encoding.hex_encode(encoding.hex_decode("00ff")))
print(encoding.hex_encode(encoding.base64_decode(encoding.base64_encode("\xfb\xff\x00abc"))))
print(encoding.base64_encode(encoding.hex_decode("fbff00")))
try { encoding.base64_decode("a!") } catch e { print(e) }
try { encoding.base64_decode("ab=") } catch e { print(e) }
try { encoding.base64_decode("abc") } catch e { print(e) }
try { encoding.hex_decode("6g") } catch e { print(e) }
try { encoding.hex_decode("686") } catch e { print(e) }
`
	want := "aGVsbG8= \n" +
		"hello 0\n" +
		"-_8= 2\n" +
		"6869 hi 00ff\n" +
		"fbff00616263\n" +
		"+/8A\n" +
		"encoding.base64_decode: illegal base64 data at input byte 1\n" +
		"encoding.base64_decode: illegal base64 data at input byte 3\n" +
		"encoding.base64_decode: illegal base64 data at input byte 0\n" +
		"encoding.hex_decode: encoding/hex: invalid byte: U+0067 'g'\n" +
		"encoding.hex_decode: encoding/hex: odd length hex string\n"
	assertAllFourBackends(t, src, want)
}

func TestStdlibOsStatRenameWalk(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, data string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("a.txt", "hello")
	mk("sub/b.txt", "x")
	mk("sub/deep/c.txt", "yz")
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	q := strconv.Quote
	src := fmt.Sprintf(`
import "os"
let root = %s
let a = os.join(root, "a.txt")
let r = os.join(root, "r.txt")
if os.exists(a) { os.rename(a, r) }
print(os.exists(r))
let st = os.stat(r)
print(st["size"], st["is_dir"], st["is_file"], st["mtime"] > 0.0)
let sd = os.stat(os.join(root, "sub"))
print(sd["size"] > 0, sd["is_dir"], sd["is_file"])
print(os.walk(root))
print(os.walk(os.join(root, "empty")))
try { os.stat(os.join(root, "nope")) } catch e { print(e) }
try { os.rename(r, os.join(root, "no-dir", "x")) } catch e { print(e) }
try { os.walk(os.join(root, "nope")) } catch e { print(e) }
`, q(root))
	// The guarded rename makes the program idempotent across the four
	// backend runs (only the first renames a.txt -> r.txt).
	want := "true\n" +
		"5 false true true\n" +
		"true true false\n" +
		`["empty", "r.txt", "sub", "sub/b.txt", "sub/deep", "sub/deep/c.txt"]` + "\n" +
		"[]\n" +
		fmt.Sprintf("os.stat: stat %s: no such file or directory\n", filepath.Join(root, "nope")) +
		fmt.Sprintf("os.rename: rename %s %s: no such file or directory\n", filepath.Join(root, "r.txt"), filepath.Join(root, "no-dir", "x")) +
		fmt.Sprintf("os.walk: lstat %s: no such file or directory\n", filepath.Join(root, "nope"))
	assertAllFourBackends(t, src, want)

	// Guard against accidental state leakage into other tests: the
	// fixture tree must be exactly as the program left it.
	entries, err := filepath.Glob(filepath.Join(root, "*"))
	if err != nil || len(entries) != 3 {
		t.Fatalf("fixture tree changed unexpectedly: %v (%v)", entries, err)
	}
	if !strings.HasSuffix(strings.Join(entries, ","), "r.txt") && !strings.Contains(strings.Join(entries, ","), "r.txt") {
		t.Fatalf("expected r.txt in fixture tree, got %v", entries)
	}
}
