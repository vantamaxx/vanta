// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Differential tests for the re, net, http and proc modules: every program
// runs on the interpreter (the reference), the VM, the native Go backend (when
// a Go toolchain is available) and the --opt C backend (when a C compiler is
// available), and all outputs must be byte-identical.

func sysHaveCC() bool {
	for _, cc := range []string{"clang", "cc"} {
		if _, err := exec.LookPath(cc); err == nil {
			return true
		}
	}
	return false
}

// sysRunOpt compiles src with --opt and runs it with the given environment.
func sysRunOpt(t *testing.T, src string, env []string) (string, string, int) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sys_prog")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatalf("--opt compile failed: %v", err)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = append(os.Environ(), env...)
	code := 0
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting opt binary: %v", err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("running opt binary: %v", err)
			}
			code = ee.ExitCode()
		}
	case <-time.After(120 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("opt binary timed out; stdout so far: %q", stdout.String())
	}
	return stdout.String(), stderr.String(), code
}

// sysAllBackends runs src everywhere and requires identical output; it
// returns the interpreter's output. Programs must not fail on the interpreter.
func sysAllBackends(t *testing.T, src string, native bool) string {
	t.Helper()
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter (reference) failed: %v\noutput so far: %q", err, want)
	}
	if got, err := runVMSrc(src, "."); err != nil || got != want {
		t.Fatalf("vm differs from interp (err %v)\n%s", err, sysDiff(got, want))
	}
	if native && !testing.Short() {
		got, err := runNativeSrc(src, t.TempDir())
		switch {
		case errors.Is(err, errNativeSkip):
		case err != nil:
			t.Fatalf("native failed: %v\noutput so far: %q", err, got)
		case got != want:
			t.Fatalf("native differs from interp\n%s", sysDiff(got, want))
		}
	}
	if sysHaveCC() {
		got, stderr, code := sysRunOpt(t, src, nil)
		if code != 0 {
			t.Fatalf("--opt exited %d: %s\nstdout: %q", code, stderr, got)
		}
		if got != want {
			t.Fatalf("--opt differs from interp\n%s", sysDiff(got, want))
		}
	}
	return want
}

// sysOptSame compares only --opt with the interpreter (constructs the
// native backend does not support, e.g. comparing re.find's result to none).
func sysOptSame(t *testing.T, src string, env ...string) string {
	t.Helper()
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interpreter (reference) failed: %v\noutput so far: %q", err, want)
	}
	if !sysHaveCC() {
		t.Skip("no C compiler in PATH")
	}
	got, stderr, code := sysRunOpt(t, src, env)
	if code != 0 {
		t.Fatalf("--opt exited %d: %s\nstdout: %q", code, stderr, got)
	}
	if got != want {
		t.Fatalf("--opt differs from interp\n%s", sysDiff(got, want))
	}
	return want
}

func sysDiff(got, want string) string {
	gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(gl) || i < len(wl); i++ {
		var g, w string
		if i < len(gl) {
			g = gl[i]
		}
		if i < len(wl) {
			w = wl[i]
		}
		if g != w {
			return fmt.Sprintf("first difference at line %d:\n got:  %q\n want: %q", i+1, g, w)
		}
	}
	return "outputs differ"
}

// vtLit renders s as a Vanta string literal that round-trips every byte.
func vtLit(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			b.WriteString(`\\`)
		case c == '"':
			b.WriteString(`\"`)
		case c == '$':
			b.WriteString(`\$`)
		case c == '\n':
			b.WriteString(`\n`)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var sysRegexPatterns = []string{
	``, `a`, `abc`, `a*`, `a+`, `a?`, `a*?`, `a+?`, `a??`, `(a)`, `(a)(b)`, `(a|b)*c`, `a|b|c`, `ab|cd`, `abc|abd`, `a(b|c)d`,
	`^abc`, `abc$`, `^$`, `^`, `$`, `\Aabc\z`, `(?m)^a$`, `(?m)^`, `(?m)$`, `(?s).`, `.`, `.*`, `.+`, `(?s).*`, `\b`, `\B`, `\bfoo\b`, `\Bo\B`,
	`[abc]`, `[^abc]`, `[a-z]+`, `[^a-z]+`, `[a-]`, `[-a]`, `[]a]`, `[^]a]`, `[\d]`, `[\D]`, `[\s\S]`, `\d+`, `\D+`, `\w+`, `\W+`, `\s+`, `\S+`,
	`[[:alpha:]]+`, `[[:^alpha:]]+`, `[[:digit:][:upper:]]+`, `[[:word:]]`, `[[:punct:]]+`, `[[:xdigit:]]+`, `[[:space:]]`,
	`\pL+`, `\p{L}+`, `\PL+`, `\p{^L}+`, `\P{^L}+`, `\p{Greek}+`, `\p{Han}+`, `\p{Lu}`, `\p{Ll}+`, `\p{Nd}+`, `\pN+`, `\p{Cyrillic}+`, `\p{Latin}+`, `[\p{Greek}\p{Cyrillic}]+`, `[^\p{L}]+`,
	`\p{Any}+`, `\p{ASCII}+`, `\p{greek}`, `\p{Old_Italic}`, `\p{L&}`, `\p{LC}`, `\p{Lc}`,
	`(?i)abc`, `(?i)ABC`, `(?i)[a-c]+`, `(?i)k`, `(?i)ß`, `(?i)σ`, `(?i)[^k]`, `(?i)\pL`, `(?i)\p{Lu}+`, `(?i)[[:upper:]]+`, `(?i:a)b`, `a(?i:b)c`, `(?i)a(?-i)b`, `(?im)^x`, `(?U)a+`, `(?U)a+?`, `(?s:.)`, `(?i)δ`, `(?i)Ǆ`,
	`a{2}`, `a{2,}`, `a{2,4}`, `a{,4}`, `a{0}`, `a{0,0}`, `a{1}`, `a{1,1}`, `(a{2}){2}`, `(ab){1,3}`, `(ab){1,3}?`, `a{2,4}?`, `x{3}y{2,}`, `(a|ab)(c|bcd)(d*)`, `(a*)*`, `(a*)+`, `(a|)+`, `(|a)+`, `(a*|b)*`, `(a?)*?`,
	`(?P<first>\w+) (?P<last>\w+)`, `(?P<x>a)|(?P<y>b)`, `((a)|b)+`, `(a)|b`, `(a)?b`, `(a)*`, `(a(b(c)))`, `(?:a(b))c`, `(?:ab)+`,
	`\x41`, `\x{263a}`, `\101`, `\0`, `\07`, `\n`, `\t`, `\.`, `\*`, `\\`, `\Q.*+\E`, `\Qab`, `\-`, `\_`, `[\n]`, `[\x41-\x43]+`, `[\x{100}-\x{17f}]+`, `\a\f\v\r`,
	`[a-c[:digit:]]+`, `[^\n]+`, `[\w-]+`, `[.]`, `[*+?]+`, `[\^]`, `[a\]]+`, `x*y*z*`, `(x|y|z)*`, `foo|foobar`, `foobar|foo`, `(foo|foobar)$`, `a.c`, `a..c`, `.*c`, `.*?c`,
	`(a+)(b+)?`, `(\d+)\.(\d+)`, `([a-z]+)@([a-z]+)\.com`, `\$\d+`, `\d{3}-\d{4}`, `^\s*#`, `\s*$`, `(?m)\s*$`, `(?m)^\s*`, `[[:alpha:]_][[:alnum:]_]*`, `é+`, `[é-ë]+`, `[^é]`, `日本`, `[日本]+`, `\p{Hiragana}+`,
	// invalid patterns: the error text must match the interpreter's
	`(`, `)`, `(a`, `a)`, `[a`, `[a-`, `[z-a]`, `*`, `+a`, `a**`, `a++`, `a*+`, `a{2}{3}`, `a{1001}`, `a{2,1}`, `{`, `a{`, `a{,}`, `(x{2}){1000}`, `\1`, `\8`, `\x`, `\xZ`, `\x{}`, `\x{110000}`, `\C`, `\pX`, `\p{Foo}`, `\p{`, `\p`, `\P`, `[\pX]`,
	`(?P<n>a`, `(?P<>a)`, `(?P<n!>a)`, `(?P<name`, `(?'n'x)`, `(?=a)`, `(?!a)`, `(?<=a)`, `(?<!a)`, `(?z)`, `(?i`, `(?-)`, `(?i-)`, `(?--i)`, `(?:`, `\`, `a\`, `[[:foo:]]`, `[[:alpha:]`, `(?#comment)`, `\Z`, `a{1,1001}`, `[\d-z]`, `\e`, `\cA`, `\k`, `\g1`,
	"\xff", "a\xffb", "[\xff]", "(?P<\xff>a)", "\\p{\xff}",
}

var sysRegexSubjects = []string{
	"", "a", "abc", "aaa", "ab", "aabbcc", "abd", "acd", "abcabc", "foo bar", "foobar", "foo.bar", "x foo y", "barfoo", "ABC", "AbC", "aBc", "Kk\u212a", "ss\u00df\u1e9e", "\u03a3\u03c3\u03c2",
	"hello world", "John Smith", "2026-12-09", "12.34", "a1 b22 c333", "line1\nline2\n", "\nx\n", "  # comment", "tab\there", "x\ty\nz", "αβγ δεζ", "привет мир", "日本語テキスト", "ひらがな", "émile éclair", "naïve café",
	"aaaaaaaaaa", "abababab", "xyz", "xxyyyzzz", "a.c abc a-c", "$100 and $25", "555-1234", "under_score-dash", "[brackets]", "*+?", "^caret", "\x01\x02", "\u263a smile", "AAAbbb", "Ǆǅǆ", "foo@bar.com", "Δδ",
}

// sysRegexCases returns the hand-written patterns plus deterministic random
// ones, each paired with several subjects.
func sysRegexCases() (pats []string, subs [][]string) {
	rnd := rand.New(rand.NewSource(20261209))
	toks := []string{"a", "b", "c", ".", "*", "+", "?", "|", "(", ")", "(?:", "[", "]", "^", "$", `\b`, `\B`, "{2}", "{1,2}", "{0,}", `\d`, `\w`, `\s`, "x", "é", "(?i)", "(?m)", "(?s)", "-", "[^", `\`, "{", "}", ",", "1", "0", `\pL`, `\p{Greek}`, "σ", "K", `\x41`, "(?P<n>", "??", "*?", "+?", "{2,}", "{,3}", "(?U)", "[[:alpha:]]", `\Q`, `\E`, "(?i:", `\pN`, "[a-z]", `\z`, `\A`, "[a-cx]", "(?P<m>", `[^\n]`, `\p{Lu}`, "(?-i)", "(?i)[k-s]", "ß", `\x{3c3}`, "[[:^space:]]", "{3,5}?", "{0}"}
	pats = append(pats, sysRegexPatterns...)
	for i := 0; i < 160; i++ {
		var b strings.Builder
		for j, n := 0, 1+rnd.Intn(10); j < n; j++ {
			b.WriteString(toks[rnd.Intn(len(toks))])
		}
		pats = append(pats, b.String())
	}
	pool := append([]string{}, sysRegexSubjects...)
	alpha := []string{"a", "b", "c", "x", " ", "\n", "é", "σ", "Σ", "k", "K", "1", "2", "-", ".", "Δ"}
	for i := 0; i < 24; i++ {
		var b strings.Builder
		for j, n := 0, rnd.Intn(10); j < n; j++ {
			b.WriteString(alpha[rnd.Intn(len(alpha))])
		}
		pool = append(pool, b.String())
	}
	for pi := range pats {
		var row []string
		for k := 0; k < 8; k++ {
			row = append(row, pool[(pi*5+k*11)%len(pool)])
		}
		subs = append(subs, row)
	}
	return pats, subs
}

func sysRegexProgram(pats []string, subs [][]string) string {
	var b strings.Builder
	b.WriteString("import \"re\"\nlet cases = [\n")
	for i, p := range pats {
		parts := []string{vtLit(p)}
		for _, s := range subs[i] {
			parts = append(parts, vtLit(s))
		}
		fmt.Fprintf(&b, "    [%s],\n", strings.Join(parts, ", "))
	}
	b.WriteString(`]
let mut i = 0
for row in cases {
    let p = row[0]
    try {
        let r = re.compile(p)
        print("P", i, r)
        for j in 1..len(row) {
            let s = row[j]
            print(r.match(s), r.find(s), r.find_all(s), r.groups(s), r.split(s))
            print(r.replace(s, "<\$1>"), r.replace(s, "[\${name}|\$0|\$\$|\$x|\${2}|\$1x|\${first}\${last}]"), r.replace(s, ""), r.replace(s, "\${1"))
        }
    } catch e {
        print("E", i, e)
    }
    i += 1
}
`)
	return b.String()
}

// TestOptSysRegexTable: a large pattern x subject table (valid and invalid
// patterns, Unicode classes, case folding, anchors, lazy quantifiers,
// alternation precedence, empty matches) on all four backends.
func TestOptSysRegexTable(t *testing.T) {
	pats, subs := sysRegexCases()
	src := sysRegexProgram(pats, subs)
	out := sysAllBackends(t, src, true)
	// Sanity: the table really exercises both successful and failing compiles
	// and agrees with Go's regexp on what compiles.
	nerr := strings.Count(out, "\nE ")
	want := 0
	for _, p := range pats {
		if _, err := regexp.Compile(p); err != nil {
			want++
		}
	}
	if nerr != want || nerr < 50 {
		t.Fatalf("expected %d invalid patterns in the table, saw %d", want, nerr)
	}
	ncases := 0
	for _, s := range subs {
		ncases += len(s)
	}
	t.Logf("regex table: %d patterns (%d invalid), %d pattern x subject cases", len(pats), nerr, ncases)
}

// Module-level helpers, regex printing and str() forms.
func TestOptSysRegexModule(t *testing.T) {
	sysAllBackends(t, `
import "re"
print(re.match("^[a-z]+$", "hello"), re.match("^[a-z]+$", "Hello"))
print(re.find("[0-9]+", "ab12cd34"), re.find("z", "ab"))
print(re.find_all("[0-9]+", "a1b22c333"), re.find_all("x*", "abc"))
print(re.replace("(\\w+)@(\\w+)", "joe@site and ann@web", "\$2:\$1"))
print(re.replace("a|", "banana", "<\$0>"))
let r = re.compile("(?P<k>\\w+)=(?P<v>\\d+)")
print(r, "${r}")
print(r.groups("x=1, y=22"), r.groups("none here"))
print(r.split("a=1;b=2;c"), re.compile(",").split("a,b,,c,"), re.compile("").split("abc"))
print(re.compile("\\d").split(""), re.compile("").split(""))
print(re.compile("a\"b\\\\c\n\u00e9\u0007"))
print([re.find("b", "abc"), re.find("q", "abc")])
// invalid UTF-8 subjects (printed unquoted: list quoting of such bytes is a
// separate, pre-existing --opt printing difference)
let bad = ["\xff\xfe", "a\xffb", "\xe2\x82", "ok\xc0\xafz", "\xf0\x9f\x98\x80x"]
let pats2 = [".", "\\xff", "[^a]", "a.b", "(?s).", "\\p{L}", "\\W", "", "x*", "\\x{fffd}"]
for s in bad {
    for p in pats2 {
        let r = re.compile(p)
        print(r.match(s), r.find(s), r.find_all(s).join("|"), len(r.find_all(s)), r.replace(s, "<\$0>"), r.split(s).join("|"))
    }
}
let words = ["apple", "Banana", "cherry", "date"]
let caps = re.compile("^[A-Z]")
for w in words {
    if caps.match(w) { print("cap", w) }
}
try {
    re.compile("a(b")
} catch e {
    print(e)
}
try {
    re.match("[z-a]", "x")
} catch e {
    print(e)
}
try {
    print(re.find_all("(?<=a)b", "ab"))
} catch e {
    print(e)
}
`, true)
}

// Raw-option behaviour of re.find / groups that the native backend does not
// support: comparisons with none, ??, int() and string interpolation.
func TestOptSysRegexRawOption(t *testing.T) {
	out := sysOptSame(t, `
import "re"
let f = re.find("[0-9]+", "ab12cd")
let g = re.find("z", "ab")
print(f, g, f == none, g == none, f != none)
print(f ?? "dflt", g ?? "dflt")
print(int(re.find("[0-9]+", "x41y")) + 1)
print("i=${f} j=${g}", str(f), str(g))
let r = re.compile("(a)(b)?")
let gr = r.groups("ab") ?? []
print(len(gr), r.groups("zz") ?? ["none"])
fn first_num(s: string) -> int {
    let m = re.find("-?[0-9]+", s)
    if m == none {
        return 0
    }
    return int(m)
}
print(first_num("t=-17C"), first_num("none"))
try {
    print(int(re.find("[0-9]+", "abc")))
} catch e {
    print(e)
}
`)
	if !strings.Contains(out, "cannot convert none to int") {
		t.Fatalf("unexpected output %q", out)
	}
}

// Unsupported raw-option usage is rejected at compile time with a clear error.
func TestOptSysRegexMatchRejected(t *testing.T) {
	optfixCompileErr(t, `
import "re"
let f = re.find("a", "abc")
match f {
    some(x) => print(x)
    none => print("none")
}
`, "match on the result of re.find")
	optfixCompileErr(t, `
import "re"
let f = re.find("a", "abc")
print(f.unwrap())
`, "has no method 'unwrap'")
}

// A single-threaded TCP exchange through the kernel's listen backlog.
func TestOptSysNetTCP(t *testing.T) {
	sysAllBackends(t, `
import "net"
let l = net.listen("127.0.0.1:0")
print(l)
let addr = l.addr()
print(addr.starts_with("127.0.0.1:"), addr != "127.0.0.1:0")
let c = net.dial(addr)
print(c)
print(c.write("hello\r\nworld\npartial"))
let s = l.accept()
print(s.read_line())
print(s.read_line())
c.close()
print(s.read_line())
print(s.read_line() == "", s.read(10) == "")
s.close()
l.close()
let l2 = net.listen("127.0.0.1:0")
let c2 = net.dial(l2.addr())
let s2 = l2.accept()
s2.write("pong")
print(c2.read(4))
c2.write("tail")
print(s2.read(0), s2.read(100))
c2.close()
s2.close()
l2.close()
try {
    net.listen("127.0.0.1:99999")
} catch e {
    print(e)
}
try {
    net.listen("nonsense")
} catch e {
    print(e)
}
try {
    net.dial("127.0.0.1")
} catch e {
    print(e)
}
`, true)
}

// Errors whose text contains a port chosen by the OS are checked by shape.
func TestOptSysNetErrors(t *testing.T) {
	sysOptSame(t, `
import "net"
let l = net.listen("127.0.0.1:0")
let addr = l.addr()
l.close()
try {
    net.dial(addr)
} catch e {
    let m: string = e
    print(m.starts_with("net.dial: dial tcp 127.0.0.1:"), m.ends_with(": connect: connection refused"))
}
try {
    l.accept()
} catch e {
    let m: string = e
    print(m.starts_with("accept: accept tcp 127.0.0.1:"), m.ends_with("use of closed network connection"))
}
let l2 = net.listen("127.0.0.1:0")
try {
    net.listen(l2.addr())
} catch e {
    let m: string = e
    print(m.starts_with("net.listen: listen tcp 127.0.0.1:"), m.ends_with("bind: address already in use"))
}
l2.close()
`)
}

const sysHTTPProgram = `
import "http"
let srv = http.listen("127.0.0.1:0", fn(req) {
    if req.path == "/echo" {
        let h = req.headers
        return http.response(201, "${req.method} ${req.body} ua=${h["User-Agent"]} ae=${h["Accept-Encoding"]} x=${h["X-Thing"] ?? "-"} cl=${h["Content-Length"] ?? "-"} ct=${h["Content-Type"] ?? "-"} host=${h["Host"] ?? "-"}", {"X-Reply": "yes", "content-type": "application/json"})
    }
    if req.path == "/html" {
        return "<html><body>hi</body></html>"
    }
    if req.path == "/boom" {
        throw "kaboom"
    }
    if req.path == "/num" {
        return 42
    }
    if req.path == "/empty" {
        return http.response(204, "")
    }
    if req.path == "/sniff" {
        return http.response(200, "<!DOCTYPE html><p>x</p>")
    }
    if req.path == "/big" {
        let b = "0123456789"
        let mut out = ""
        for i in 0..500 {
            out = out + b
        }
        return out
    }
    if req.path == "/redir" {
        return http.response(302, "", {"Location": "/ref?a=1"})
    }
    if req.path == "/ref" {
        return "ref=${req.headers["Referer"] ?? "-"} ${req.method} [${req.body}]"
    }
    if req.path == "/r307" {
        return http.response(307, "", {"Location": "ref"})
    }
    if req.path == "/loop" {
        return http.response(307, "", {"Location": "/loop"})
    }
    if req.path == "/a b" {
        return "space path"
    }
    if req.path == "/status0" {
        return http.response(0, "zero")
    }
    return http.response(404, "not found: ${req.path}")
})
let base = "http://" + srv.addr()
let r1 = http.get(base + "/echo")
print(r1.status, r1.body)
print(r1.headers["X-Reply"], r1.headers["Content-Type"], r1.headers["Content-Length"], r1.headers.has("Date"), len(r1.headers))
let r2 = http.post(base + "/echo", "payload", {"X-Thing": "t1", "Content-Type": "text/x"})
print(r2.status, r2.body)
let r3 = http.get(base + "/html")
print(r3.status, r3.body, r3.headers["Content-Type"])
let r4 = http.get(base + "/boom")
print(r4.status, r4.body, r4.headers["Content-Type"])
print(http.get(base + "/num"))
let r6 = http.get(base + "/empty")
print(r6, r6.headers.has("Content-Length"), r6.headers.has("Content-Type"))
let r7 = http.get(base + "/big")
print(r7.status, len(r7.body), r7.headers.has("Content-Length"), r7.headers["Content-Type"])
let rs = http.get(base + "/sniff")
print(rs.headers["Content-Type"])
let r8 = http.get(base + "/redir")
print(r8.status, r8.body == "ref=" + base + "/redir GET []")
let r8b = http.post(base + "/redir", "gone")
print(r8b.status, r8b.body == "ref=" + base + "/redir GET []")
let r8c = http.post(base + "/r307", "kept")
print(r8c.status, r8c.body == "ref=" + base + "/r307 POST [kept]")
let r9 = http.get(base + "/a%20b?q=1")
print(r9.body)
let r10 = http.get(base + "/x/../echo")
print(r10.status, r10.body)
let r11 = http.post(base + "/echo", "")
print(r11.body)
let r12 = http.post(base + "/echo", "p2", {})
print(r12.body)
print(http.get(base + "/status0"))
print(http.get(base + "/nowhere"))
let made = http.response(200, "a\"b", {"K": "v"})
print(made, made.status, made.body, made.headers)
try {
    http.get(base + "/loop")
} catch e {
    let m: string = e
    print(m)
}
srv.close()
try {
    http.get(base + "/hello")
} catch e {
    let m: string = e
    print(m.starts_with("http request failed: Get \"http://127.0.0.1:"), m.ends_with("connect: connection refused"))
}
try {
    http.get("ftp://x/y")
} catch e {
    print(e)
}
try {
    http.get("not a url")
} catch e {
    print(e)
}
try {
    http.get("http://[::1")
} catch e {
    print(e)
}
`

func TestOptSysHTTP(t *testing.T) {
	sysAllBackends(t, sysHTTPProgram, true)
}

// The --opt HTTP client and server against Go's net/http, both ways.
func TestOptSysHTTPAgainstGo(t *testing.T) {
	if !sysHaveCC() {
		t.Skip("no C compiler in PATH")
	}
	// Go server, --opt client: the request the client sends must look like
	// the interpreter's (Go's) client request.
	var seenMu sync.Mutex
	var seen []string
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("hello gzip world"))
	zw.Close()
	goSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var keys []string
		for k := range r.Header {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		seenMu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s %q %v %s", r.Method, r.URL.RequestURI(), body, keys, r.Host))
		seenMu.Unlock()
		switch r.URL.Path {
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(gz.Bytes())
		case "/chunked":
			w.Header().Set("X-Mode", "stream")
			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "part%d;", i)
				w.(http.Flusher).Flush()
			}
		default:
			fmt.Fprintf(w, "ua=%s ae=%s ct=%s cl=%d x=%s", r.UserAgent(), r.Header.Get("Accept-Encoding"), r.Header.Get("Content-Type"), r.ContentLength, r.Header.Get("X-Custom"))
		}
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go goSrv.Serve(ln)
	defer goSrv.Close()
	base := "http://" + ln.Addr().String()
	src := fmt.Sprintf(`
import "http"
let base = %s
let a = http.get(base + "/plain?x=1")
print(a.status, a.body, a.headers["Content-Type"])
let b = http.post(base + "/post", "data!", {"x-custom": "c1", "Content-Type": "application/x-test"})
print(b.status, b.body)
let g = http.get(base + "/gzip")
print(g.body, g.headers.has("Content-Encoding"), g.headers.has("Content-Length"))
let c = http.get(base + "/chunked")
print(c.body, c.headers["X-Mode"], c.headers.has("Transfer-Encoding"))
`, vtLit(base))
	want, err := runInterpSrc(src, ".")
	if err != nil {
		t.Fatalf("interp: %v", err)
	}
	seenMu.Lock()
	interpSeen := seen
	seen = nil
	seenMu.Unlock()
	got, stderr, code := sysRunOpt(t, src, nil)
	seenMu.Lock()
	defer seenMu.Unlock()
	if code != 0 || got != want {
		t.Fatalf("--opt client vs Go server differs (exit %d, %s)\n%s", code, stderr, sysDiff(got, want))
	}
	if strings.Join(seen, "\n") != strings.Join(interpSeen, "\n") {
		t.Fatalf("requests differ:\n opt:    %q\n interp: %q", seen, interpSeen)
	}

	// --opt server, Go client: drive it with raw and net/http requests while
	// the Vanta program blocks on a TCP accept.
	srvSrc := `
import "http"
import "net"
let ctl = net.listen("127.0.0.1:0")
let mut n = 0
let srv = http.listen("127.0.0.1:0", fn(req) {
    let h = req.headers
    if req.path == "/count" {
        n += 1
        return "${n}"
    }
    return http.response(200, "${req.method} ${req.path} [${req.body}] ${h["X-A"] ?? "-"} ${h.has("Host")}", {"X-Seen": "1"})
})
print(ctl.addr() + " " + srv.addr())
let c = ctl.accept()
print(c.read_line())
srv.close()
c.write("closed\n")
c.close()
`
	bin := filepath.Join(t.TempDir(), "srv")
	if err := compileOptBinary(srvSrc, "test.vt", bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := stdout.Read(buf)
		if err != nil {
			t.Fatalf("reading server address: %v", err)
		}
		if n == 1 && buf[0] == '\n' {
			break
		}
		line = append(line, buf[:n]...)
	}
	ctlAddr, httpAddr, _ := strings.Cut(string(line), " ")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post("http://"+httpAddr+"/p%2Fq?z=1", "text/plain", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "POST /p/q [body] - false" || resp.Header.Get("X-Seen") != "1" ||
		resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" || resp.Header.Get("Date") == "" {
		t.Fatalf("unexpected response %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// concurrent clients: handlers are serialized, so every count is distinct
	var wg sync.WaitGroup
	counts := make([]string, 40)
	errs := make([]error, 40)
	for i := range counts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := client.Get("http://" + httpAddr + "/count")
			if err != nil {
				errs[i] = err
				return
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			counts[i] = string(b)
		}(i)
	}
	wg.Wait()
	seenCount := map[string]bool{}
	for i, c := range counts {
		if errs[i] != nil {
			t.Fatalf("concurrent request %d: %v", i, errs[i])
		}
		seenCount[c] = true
	}
	for i := 1; i <= 40; i++ {
		if !seenCount[fmt.Sprint(i)] {
			t.Fatalf("handler counts are not 1..40: %v", counts)
		}
	}
	// keep-alive: several requests on one connection, then a chunked upload
	raw, err := net.Dial("tcp", httpAddr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(raw, "GET /one HTTP/1.1\r\nHost: x\r\nX-A: 1\r\n\r\nPOST /two HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\nGET /bad HTTP/1.1\r\n\r\n")
	raw.SetReadDeadline(time.Now().Add(10 * time.Second))
	all, _ := io.ReadAll(raw)
	raw.Close()
	text := string(all)
	for _, want := range []string{"GET /one [] 1 false", "POST /two [abcde] - false", "HTTP/1.1 400 Bad Request: missing required Host header"} {
		if !strings.Contains(text, want) {
			t.Fatalf("raw exchange missing %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "HTTP/1.1 200 OK\r\n") != 2 {
		t.Fatalf("expected two responses on one connection:\n%s", text)
	}
	ctl, err := net.Dial("tcp", ctlAddr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(ctl, "stop\n")
	ctl.SetReadDeadline(time.Now().Add(10 * time.Second))
	rest, _ := io.ReadAll(ctl)
	ctl.Close()
	if string(rest) != "closed\n" {
		t.Fatalf("server did not shut down cleanly: %q", rest)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server exited with %v", err)
	}
}

// sysOptOpenSSL reports whether the --opt probe found OpenSSL for cc.
func sysOptOpenSSL() bool {
	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, _ = exec.LookPath("cc")
	}
	if cc == "" {
		return false
	}
	return optProbeOpenSSL(cc).have
}

// https to a refused port fails at the TCP dial stage, like the interpreter;
// without OpenSSL the build keeps the "TLS unavailable" error instead.
func TestOptSysHTTPSRefused(t *testing.T) {
	if !sysHaveCC() {
		t.Skip("no C compiler in PATH")
	}
	got, _, code := sysRunOpt(t, `
import "http"
try {
    http.get("https://127.0.0.1:1/")
} catch e {
    print(e)
}
`, nil)
	want := "http request failed: Get \"https://127.0.0.1:1/\": https is not supported by the --opt backend (TLS unavailable)\n"
	if sysOptOpenSSL() {
		want = "http request failed: Get \"https://127.0.0.1:1/\": dial tcp 127.0.0.1:1: connect: connection refused\n"
	}
	if code != 0 || got != want {
		t.Fatalf("got %q (exit %d), want %q", got, code, want)
	}
}

// https GET/POST against a local TLS server: with the server cert trusted via
// SSL_CERT_FILE (honored by both Go and OpenSSL) the fetch succeeds; without
// trust it fails with Go's unknown-authority message.
func TestOptSysHTTPSLocalServer(t *testing.T) {
	if !sysHaveCC() {
		t.Skip("no C compiler in PATH")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprintf(w, "hello https:%s", b)
	}))
	defer ts.Close()

	url := ts.URL + "/"
	src := fmt.Sprintf(`
import "http"
try {
    let g = http.get(%q)
    print(g.status, g.body)
    let p = http.post(%q, "ping")
    print(p.status, p.body)
} catch e {
    print(e)
}
`, url, url)

	if !sysOptOpenSSL() {
		got, _, code := sysRunOpt(t, src, nil)
		want := fmt.Sprintf("http request failed: Get %q: https is not supported by the --opt backend (TLS unavailable)\n", url)
		if code != 0 || got != want {
			t.Fatalf("no-OpenSSL: got %q (exit %d), want %q", got, code, want)
		}
		return
	}

	// Trusted: SSL_CERT_FILE points at the (self-signed) server cert.
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(certFile, pemBytes, 0644); err != nil {
		t.Fatal(err)
	}
	got, stderr, code := sysRunOpt(t, src, []string{"SSL_CERT_FILE=" + certFile})
	if code != 0 || got != "200 hello https:\n201 hello https:ping\n" {
		t.Fatalf("trusted https: got %q (exit %d, stderr %q)", got, code, stderr)
	}

	// Untrusted: an empty cert file leaves the pool empty.
	emptyFile := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(emptyFile, nil, 0644); err != nil {
		t.Fatal(err)
	}
	got, _, code = sysRunOpt(t, src, []string{"SSL_CERT_FILE=" + emptyFile})
	want := fmt.Sprintf("http request failed: Get %q: tls: failed to verify certificate: x509: certificate signed by unknown authority\n", url)
	if code != 0 || got != want {
		t.Fatalf("untrusted https: got %q (exit %d), want %q", got, code, want)
	}
}

func TestOptSysProc(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	t.Setenv("VANTA_SYS_ENV", "env-value")
	sysAllBackends(t, `
import "proc"
let r = proc.run(["echo", "hi", "there"])
print(r)
print(r["status"], r["stdout"])
let s = proc.run_shell("echo out; echo err 1>&2; exit 3")
print(s["status"], s["stdout"], s["stderr"])
print("x=" + str(s))
print(proc.run_shell("kill -9 $$")["status"])
print(proc.run_shell("printf '%s' \"$VANTA_SYS_ENV\"")["stdout"])
print(proc.run(["cat"]))
try {
    proc.run(["definitely-not-a-cmd-xyz"])
} catch err {
    print(err)
}
try {
    proc.run(["./no/such/prog"])
} catch err {
    print(err)
}
let big = proc.run_shell("i=0; while [ $i -lt 5000 ]; do echo line$i; echo eline$i 1>&2; i=$((i+1)); done")
print(len(big["stdout"]), len(big["stderr"]))
`, true)
	// the native backend words this error differently; --opt follows the interpreter
	sysOptSame(t, `
import "proc"
try {
    proc.run([])
} catch err {
    print(err)
}
`)
}

// The bundled example runs unchanged under --opt.
func TestOptSysHTTPExample(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("examples", "http_server.vt"))
	if err != nil {
		t.Fatal(err)
	}
	sysOptSame(t, string(src))
}

// close() waits for a handler that is still running, like the interpreter's
// server (which drains in-flight handlers after closing its listeners).
func TestOptSysHTTPCloseDrains(t *testing.T) {
	if !sysHaveCC() {
		t.Skip("no C compiler in PATH")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep(1)")
	}
	src := `
import "http"
import "net"
import "proc"
let ctl = net.listen("127.0.0.1:0")
let srv = http.listen("127.0.0.1:0", fn(req) {
    print("handler start")
    proc.run(["sleep", "0.4"])
    print("handler done")
    return "slow"
})
print(ctl.addr() + " " + srv.addr())
let c = ctl.accept()
print(c.read_line())
srv.close()
print("closed")
c.close()
`
	bin := filepath.Join(t.TempDir(), "drain")
	if err := compileOptBinary(src, "test.vt", bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	lines := make(chan string, 16)
	go func() {
		var cur []byte
		buf := make([]byte, 256)
		for {
			n, err := stdout.Read(buf)
			for _, b := range buf[:n] {
				if b == '\n' {
					lines <- string(cur)
					cur = nil
				} else {
					cur = append(cur, b)
				}
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	next := func() string {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("program exited early")
			}
			return l
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for output")
		}
		return ""
	}
	ctlAddr, httpAddr, _ := strings.Cut(next(), " ")
	go func() {
		c := &http.Client{Timeout: 10 * time.Second}
		if r, err := c.Get("http://" + httpAddr + "/slow"); err == nil {
			r.Body.Close()
		}
	}()
	if l := next(); l != "handler start" {
		t.Fatalf("got %q, want handler start", l)
	}
	ctl, err := net.Dial("tcp", ctlAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	fmt.Fprintf(ctl, "close now\n")
	var got []string
	for i := 0; i < 3; i++ {
		got = append(got, next())
	}
	if strings.Join(got, "|") != "close now|handler done|closed" {
		t.Fatalf("close did not drain the in-flight handler: %q", got)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("exit: %v", err)
	}
}

// Handlers as named functions (top level and nested), arrow lambdas and
// lambdas without a result; a handler's closure state survives across calls.
func TestOptSysHTTPHandlers(t *testing.T) {
	sysOptSame(t, `
import "http"
fn handle(req) {
    if req.path == "/n" {
        return http.response(200, "n ${req.headers["User-Agent"]}")
    }
    return "path=${req.path}"
}
let mut hits = 0
let s1 = http.listen("127.0.0.1:0", handle)
let s2 = http.listen("127.0.0.1:0", fn(req) => "arrow ${req.method}")
let s3 = http.listen("127.0.0.1:0", fn(req) {
    hits += 1
    print("side effect", req.path, hits, req)
})
print(s1, http.get("http://" + s1.addr() + "/n").body)
print(http.get("http://" + s1.addr() + "/zz").body)
print(http.get("http://" + s2.addr() + "/").body)
let r = http.get("http://" + s3.addr() + "/q")
print(r.status, r.body == "", r.headers.has("Content-Type"), r.headers["Content-Length"])
http.get("http://" + s3.addr() + "/q2")
print(hits)
s1.close()
s2.close()
s3.close()
fn serve(prefix: string) {
    fn inner(req) {
        return "${prefix}:${req.path}"
    }
    let s = http.listen("127.0.0.1:0", inner)
    let s4 = http.listen("127.0.0.1:0", fn(req) => http.response(202, "lam ${req.method}"))
    let a = http.get("http://" + s.addr() + "/x")
    let b = http.get("http://" + s4.addr() + "/y")
    print(a.body, b.status, b.body)
    s.close()
    s4.close()
}
serve("p")
`)
}
