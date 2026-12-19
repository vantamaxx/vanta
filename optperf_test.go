// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// --opt sorts list<int> by radix and list<float> by a typed merge sort;
// both must give exactly the interpreter's order (stable for floats, so
// -0.0/0.0 keep their input order) on every size path.
func TestOptSortSpecialized(t *testing.T) {
	src := `
let mut small = [5, -3, 9223372036854775807, -9223372036854775807 - 1, 0, 7, -3, 2]
small.sort()
let mut big: list<int> = []
let mut x = 12345
for i in 0..1000 {
    x = wrapping_add(wrapping_mul(x, 6364136223846793005), 1442695040888963407)
    big.push(x)
}
for i in 0..300 { big.push(i % 3 - 1) }
let s = sorted(big)
let mut ok = true
for i in 1..len(s) { if s[i - 1] > s[i] { ok = false } }
let mut same: list<int> = []
for i in 0..100 { same.push(7) }
same.push(1)
same.sort()
print(small, ok, s[0], s[650], s[len(s) - 1], big[0], same[0], same[100])
let mut fs = [3.5, -0.0, 0.0, -1.25, 0.0, -0.0, 2.0, 1e300, -1e300, 0.5]
fs.sort()
let mut fb: list<float> = []
for i in 0..500 { fb.push(float((i * 7919) % 211) / 7.0 - 10.0) }
fb.push(-0.0)
fb.push(0.0)
fb.push(-0.0)
let fbs = sorted(fb)
let mut fok = true
for i in 1..len(fbs) { if fbs[i - 1] > fbs[i] { fok = false } }
print(fs, fok, fbs[0], fbs[250], fbs[502])
`
	want, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatal(err)
	}
	assertAllFourBackends(t, src, want)
}

// float(string) has an exact fast path in --opt; every result must be
// bit-identical to Go's strconv.ParseFloat (the interpreter's).
func TestOptFloatParseFastPath(t *testing.T) {
	src := `
let cases = ["0.1", "-0.0", "0", "-0", "1e22", "1e23", "-1e-22", "1e-23", "123456789012345",
    "1234567890123456", "9007199254740993", ".5", "5.", "+.5e-3", "0.000001", "00012.50",
    " 2.5 ", "4.9e-324", "1.7976931348623157e308", "0e400", "-0e-400", "1E5", "3.14159265358979",
    "2.718281828459045", "100000000000000000000000", "0.30000000000000004", "1e+2", "7e-10",
    "999999999999999e22", "999999999999999e-22", "12345678901234.5", "000000000000000000001.5"]
for c in cases { print(c, float(c)) }
let mut x = 987654321
let mut acc = 0.0
let mut out: list<string> = []
for i in 0..20000 {
    x = wrapping_add(wrapping_mul(x, 6364136223846793005), 1442695040888963407)
    let a = abs(x >> 20) % 100000000
    let b = abs(x >> 3) % 1000000
    let e = abs(x >> 40) % 61 - 30
    let mut s = str(a) + "." + str(b)
    if i % 3 == 0 { s = s + "e" + str(e) }
    if i % 5 == 0 { s = "-" + s }
    let f = float(s)
    if i % 997 == 0 { out.push(str(f)) }
    acc = acc + f / 1e30
}
print(out, acc)
for bad in ["", "1e", "abc", "1.2.3", "--1", "1e309"] {
    try { print(float(bad)) } catch err { print("caught", err) }
}
`
	want, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatal(err)
	}
	assertAllFourBackends(t, src, want)
}

// split with a one-byte separator scans 8 bytes at a time in --opt, and a
// loop over a fresh split frees the list afterwards; results must match
// the interpreter at every chunk boundary and edge.
func TestOptSplitFastPath(t *testing.T) {
	src := `
import "strings"
let cases = ["", ",", ",,", "a", "a,", ",a", "a,b", "abcdefg,", "abcdefgh,", "abcdefghi,j",
    ",,,,,,,,,,,,,,,,,", "aaaaaaa,bbbbbbb,ccccccc,ddddddd,", "héllo,wörld,ünï,cödé", "x,,y,,,z"]
for c in cases {
    let p = c.split(",")
    print(len(p), p)
    print(strings.split(c, ",") == p)
}
let mut long = ""
for i in 0..300 { long = long + str(i % 7) + if i % 5 == 0 { " " } else { "" } }
let words = long.split(" ")
print(len(words), words[0], words[len(words) - 1])
let mut n = 0
for line in "a b c\nd e\n\nf g h i j k l m n o p q\n".split("\n") {
    for w in line.split(" ") {
        if w == "k" { break }
        n += len(w)
    }
}
print(n)
let mut first = ""
for w in "q w e r t y u i o p".split(" ") {
    first = first + w
    if w == "t" { break }
}
print(first, "multi-byte sep:", "a::b::c".split("::"))
`
	want, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatal(err)
	}
	assertAllFourBackends(t, src, want)
}

// The counting idiom m[k] = (m[k] ?? d) op e compiles to one probe in
// --opt; values, insertion and overflow behaviour must match.
func TestOptMapUpsert(t *testing.T) {
	src := `
let mut counts: map<string, int> = {}
for w in "b a c a b a d".split(" ") { counts[w] = (counts[w] ?? 0) + 1 }
print(counts)
let mut f: map<int, float> = {}
for i in 0..20 { let k = i % 3
    f[k] = (f[k] ?? 0.5) * 2.0 }
print(f)
let mut big: map<string, int> = {"x": 9223372036854775800}
let d = 10
try { big["x"] = (big["x"] ?? 0) + d } catch e { print("caught", e) }
try { big["y"] = (big["y"] ?? 9223372036854775807) + d } catch e { print("caught", e) }
print(big, len(big))
let mut m: map<string, int> = {}
for i in 0..5000 { let k = str(i % 1234)
    m[k] = (m[k] ?? 100) - 1 }
print(len(m), m["0"], m["1233"], m["17"])
`
	want, err := runInterpSrc(src, "")
	if err != nil {
		t.Fatal(err)
	}
	assertAllFourBackends(t, src, want)
}

// --opt compiles `for _ in lo..hi { xs.push(LIT) }` as one exact-size
// grow plus a fill loop: empty and reversed ranges, inclusive ranges,
// existing elements, int/float/bool/negative literals, push and append,
// locals and globals must give the interpreter's list. A non-literal push
// (`a.push(i)`) keeps the general inclusive loop.
func TestOptRangeFill(t *testing.T) {
	src := `
let mut a: list<int> = [7]
for _ in 0..3 { a.push(-2) }
for i in 5..=6 { a.append(9) }
for i in 3..1 { a.push(100) }
for i in 2..=1 { a.push(200) }
print(a, len(a))
let mut b = []
for i in -2..=2 { b.push(true) }
b[1] = false
print(b)
let mut f: list<float> = []
for _ in 0..4 { f.push(1.5) }
for _ in 0..0 { f.push(2.5) }
f.push(-0.5)
print(f, f.sum())
fn build(n: int) -> list<int> {
    let mut out: list<int> = []
    for i in 0..n { out.push(0) }
    out.push(n)
    return out
}
print(build(3), len(build(1000)), build(0))
let mut big: list<bool> = []
for i in 0..=99999 { big.push(false) }
big[99999] = true
print(len(big), big[0], big[99999])
let mut lo = 3
let mut hi = 5
for i in lo..=hi { a.push(i) }
print(a)
`
	assertAllFourBackends(t, src, "[7, -2, -2, -2, 9, 9] 6\n[true, false, true, true, true]\n[1.5, 1.5, 1.5, 1.5, -0.5] 5.5\n[0, 0, 0, 3] 1001 [0]\n100000 false true\n[7, -2, -2, -2, 9, 9, 3, 4, 5]\n")
}

// --opt compiles `if c { x += 1 }` branch-free as x + (int64_t)c with the
// same overflow check: the counts, a caught overflow (and the value left
// behind), and a skipped increment at INT64_MAX must match the interpreter.
func TestOptCondIncrement(t *testing.T) {
	src := `
let xs = [true, false, true, true, false]
let mut n = 0
for p in xs { if p { n += 1 } }
print(n)
let mut evens = 0
for i in 0..10 { if i % 2 == 0 { evens += 1 } }
print(evens)
fn near_max(k: int) -> string {
    let mut x = 9223372036854775806
    try {
        for i in 0..k { if i >= 0 { x += 1 } }
        return str(x)
    } catch e {
        return "caught " + str(e) + " at x=" + str(x)
    }
}
print(near_max(1), near_max(2), near_max(0))
let mut skipped = 9223372036854775807
for i in 0..3 { if i > 5 { skipped += 1 } }
print(skipped)
let mut c2 = 0
let flags = [false, false]
for f in flags { if f { c2 += 1 } else { c2 += 0 } }
print(c2)
`
	assertAllFourBackends(t, src, "3\n5\n9223372036854775807 caught integer overflow at x=9223372036854775807 9223372036854775806\n9223372036854775807\n0\n")
}
