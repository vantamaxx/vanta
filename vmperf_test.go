// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// Fused binary instructions (OpBinLL/LK/KL/TL/TK) and the VM fast loop must
// keep exact semantics: int/float mixes, strings, != , and caught overflow,
// division and modulo errors raised from a fused instruction.
func TestVMFusedArith(t *testing.T) {
	src := `
fn f(a: int, b: int, x: float, y: float, s: string) {
    print(a + b, a - b, a * b, a / b, a % b, a ** 2, b - a)
    print(x + y, x - y, x * y, x / y, x ** 2.0)
    print(a < b, a <= b, a > b, a >= b, a == b, a != b)
    print(x < y, x <= y, x > y, x >= y, x == y, x != y)
    print(a + 1, 1 + a, a * 2.5, 2.5 * a, x + a, a + x, x < a, a < x, a == 3.0, 7 == a)
    print(s + "!", "<" + s, s == "hi", s != "hi", s < "zz", s > "a")
    let c = (a + b) * a - b
    print(c, (x + y) * x, (a + b) < b, (x * y) != y, 10 - (a - b), 2.0 * x * y + 1.0)
}
f(7, -3, 1.5, -0.25, "hi")
f(-8, 5, 0.0, -0.0, "zz")
fn g(a: int, b: int) -> string {
    try { return str(a * b) } catch e { return "caught " + str(e) }
}
fn h(a: int) -> string {
    let z = 0
    try { return str(a / z) } catch e { return "caught " + str(e) }
}
fn k(a: int) -> string {
    let z = 0
    try { return str(a % z) } catch e { return "caught " + str(e) }
}
fn m(a: int) -> string {
    try { return str(a + 9223372036854775807) } catch e { return "caught " + str(e) }
}
fn sub(a: int) -> string {
    let lo = -9223372036854775807
    try { return str(lo - a) } catch e { return "caught " + str(e) }
}
print(g(9223372036854775807, 2), g(3, 4), h(5), k(5), m(1), m(-1), sub(2), sub(1))
let mut i = 0
let mut total = 0.0
while i < 100 && total * 2.0 <= 1000.0 {
    total += float(i) * 1.5
    i += 1
}
print(i, total)
`
	assertAllFourBackends(t, src, "4 10 -21 -2 1 49 -10\n1.25 1.75 -0.375 -6 2.25\nfalse false true true false true\nfalse false true true false true\n8 8 17.5 17.5 8.5 8.5 true false false true\nhi! <hi true false true true\n31 1.875 false true 0 0.25\n-3 -13 -40 -1 -3 64 13\n0 0 -0 nan 0\ntrue true false false false true\nfalse true false true true false\n-7 -7 -20 -20 -8 -8 false true false false\nzz! <zz false true false true\n19 0 true false 23 1\ncaught integer overflow 12 caught division by zero caught modulo by zero caught integer overflow 9223372036854775806 caught integer overflow -9223372036854775808\n27 526.5\n")
}

// for-in compiles to OpIterNextLocal (no option allocated per element):
// break/continue, closures capturing the loop variable, nested loops,
// strings, maps, empty lists, early return, growth during iteration.
func TestVMForInFastIter(t *testing.T) {
	src := `
let xs = [1, 2, 3, 4, 5]
let mut acc = 0
for x in xs {
    if x == 2 { continue }
    if x == 5 { break }
    acc += x
}
print(acc)
let mut fns: list<fn() -> int> = []
for x in xs { fns.push(fn() => x * 10) }
let mut outs: list<int> = []
for f in fns { outs.push(f()) }
print(outs)
let mut pairs: list<string> = []
for a in ["p", "q"] {
    for b in [1, 2, 3] {
        if b == 2 { continue }
        pairs.push(a + str(b))
    }
}
print(pairs)
let mut letters = ""
for ch in "héllo" { letters = ch + letters }
print(letters)
let mut empty_count = 0
let none_list: list<int> = []
for x in none_list { empty_count += 1 }
print(empty_count)
fn first_even(ys: list<int>) -> int {
    for y in ys {
        if y % 2 == 0 { return y }
    }
    return -1
}
print(first_even([3, 5, 8, 10]), first_even([1]))
let m = {"b": 2, "a": 1, "c": 3}
let mut ks = ""
for k in m { ks = ks + k }
print(ks)
let mut grow = [1, 2, 3]
let mut seen = 0
for v in grow {
    seen += v
    if len(grow) < 6 { grow.push(v * 10) }
}
print(seen, grow)
let mut nested = [[1, 2], [3], []]
let mut flat: list<int> = []
for row in nested { for v in row { flat.push(v) } }
print(flat)
let opts: list<int?> = [1, none, 3]
let mut ocount = 0
for o in opts { if o != none { ocount += 1 } }
print(ocount)
`
	assertAllFourBackends(t, src, "8\n[10, 20, 30, 40, 50]\n[\"p1\", \"p3\", \"q1\", \"q3\"]\nolléh\n0\n8 -1\nabc\n66 [1, 2, 3, 10, 20, 30]\n[1, 2, 3]\n2\n")
}

// The VM's direct map get/set path: missing keys are none, int/float/string
// keys, overwrite, and the counting idiom m[k] = (m[k] ?? 0) + 1.
func TestVMMapIndexFast(t *testing.T) {
	src := `
let mut counts: map<string, int> = {}
let words = "a b a c b a d".split(" ")
for w in words { counts[w] = (counts[w] ?? 0) + 1 }
print(counts["a"], counts["b"], counts["z"], counts["z"] ?? -1, len(counts))
let mut im: map<int, string> = {}
im[3] = "three"
im[-1] = "neg"
im[3] = "THREE"
print(im[3], im[-1], im[4], len(im))
let mut fm: map<float, int> = {}
fm[1.5] = 1
fm[2.0] = 2
print(fm[1.5], fm[2.0], fm[3.0])
let mut big: map<int, int> = {}
for i in 0..1000 { big[i % 37] = (big[i % 37] ?? 0) + i }
print(big[0], big[36], len(big))
`
	assertAllFourBackends(t, src, "3 2 none -1 4\nTHREE neg none 2\n1 2 none\n13986 13959 37\n")
}

// Ints compare exactly (not through float64, which merges values above
// 2^53) in sort/sorted/min/max/==/in on every backend; typed sort fast
// paths (int, float, string) give the same order as the generic stable sort.
func TestExactIntCompareAndTypedSort(t *testing.T) {
	src := `
let mut a = [9007199254740993, 9007199254740992, 1, -9007199254740993, -9007199254740992]
a.sort()
print(a)
print(sorted([9007199254740993, 9007199254740992]))
print(min(9007199254740993, 9007199254740992), max(9007199254740993, 9007199254740992))
print([9007199254740993] == [9007199254740992], 9007199254740993 in [9007199254740992], 9007199254740993 == 9007199254740992)
let mut s = ["pear", "apple", "fig", "apple", "Zed", ""]
s.sort()
print(s, sorted(["b", "a"]))
let mut fs = [2.5, -1.0, 3.25, 0.5, -7.75, 2.5]
fs.sort()
print(fs)
let mut ints: list<int> = []
let mut x = 7
for i in 0..2000 {
    x = x * 48271 % 2147483647
    ints.push(x % 1000 - 500)
}
let si = sorted(ints)
let mut ok = true
for i in 1..len(si) { if si[i - 1] > si[i] { ok = false } }
print(ok, si[0], si[1000], si[1999], ints[0])
`
	assertAllFourBackends(t, src, "[-9007199254740993, -9007199254740992, 1, 9007199254740992, 9007199254740993]\n[9007199254740992, 9007199254740993]\n9007199254740992 9007199254740993\nfalse false false\n[\"\", \"Zed\", \"apple\", \"apple\", \"fig\", \"pear\"] [\"a\", \"b\"]\n[-7.75, -1, 0.5, 2.5, 2.5, 3.25]\ntrue -499 15 499 397\n")
}

// string.words() is Go's strings.Fields (Unicode White_Space, empty pieces
// dropped); list.tally() counts elements into map<T, int>. Same on all
// backends, including non-ASCII spaces (U+0085, U+00A0, U+2003, U+3000;
// U+200B is not White_Space).
func TestWordsAndTally(t *testing.T) {
	src := `
print("".words(), "   ".words(), " a ".words())
print("x\xc2\x85y\xc2\xa0z\xe2\x80\x83w\xe3\x80\x80v\xe2\x80\x8bu\r\n\x0b\x0cq".words())
print("héllo wörld  héllo".words().tally()["héllo"])
let c = "b a c a b a".words().tally()
print(len(c), c["a"], c["b"], c["c"], c["d"])
for (w, n) in c.entries() { print(w, n) }
let empty: list<int> = []
print(len(empty.tally()), [5, -1, 5].tally()[5], [true, true, false].tally()[false])
// Long mixed text: words cross 8-byte chunk boundaries, with a non-ASCII
// space and letters mid-stream; compare with a char-by-char reference.
let seps = [" ", "\t", "  ", "\n", "\r\n", "\xc2\xa0", " \x0b\x0c "]
let wordsl = ["a", "bb", "ccccccc", "dddddddd", "eeeeeeeeeeeee", "\xc3\xa9t\xc3\xa9", "f"]
let mut text = " "
let mut x = 11
for i in 0..400 {
    x = x * 48271 % 2147483647
    text = text + wordsl[x % 7] + seps[(x / 7) % 7]
}
let mut ref: list<string> = []
let mut cur = ""
for ch in text.chars() {
    if ch == " " || ch == "\t" || ch == "\n" || ch == "\r" || ch == "\x0b" || ch == "\x0c" || ch == "\xc2\xa0" {
        if cur != "" { ref.push(cur) }
        cur = ""
    } else {
        cur = cur + ch
    }
}
if cur != "" { ref.push(cur) }
let got = text.words()
print(len(got), got == ref)
`
	assertAllFourBackends(t, src, "[] [] [\"a\"]\n[\"x\", \"y\", \"z\", \"w\", \"v\\u200bu\", \"q\"]\n2\n3 3 2 1 none\na 3\nb 2\nc 1\n0 2 1\n400 true\n")
}
