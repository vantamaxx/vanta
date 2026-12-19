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
