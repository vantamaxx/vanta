// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// @verified functions: every obligation inside must be proven, and every
// analyzed direct call must prove the function's requires (VANTA022).

const verifiedAt = `
@verified
fn at(xs: list<int>, i: int) -> int
    requires i >= 0 && i < len(xs)
{
    return xs[i]
}
`

func verifiedErrs(t *testing.T, src string) []string {
	t.Helper()
	prog, err := ParseSource(src, "v.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// CheckProgram is the run/build path (no verifier unless @verified is
	// present); CheckAndCollect is the check path. Both must agree.
	errs := CheckProgram(prog, "v.vt")
	errs2, _, _, _, _ := CheckAndCollect(prog, "v.vt")
	if strings.Join(errs, "\n") != strings.Join(errs2, "\n") {
		t.Fatalf("CheckProgram and CheckAndCollect disagree:\n%v\n---\n%v", errs, errs2)
	}
	return errs
}

func TestVerifiedFn(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string // substrings, one per expected error; empty = clean
	}{
		{"proven", verifiedAt + `
@verified
fn sum(xs: list<int>) -> int {
    let mut s = 0
    let mut i = 0
    while i < len(xs) {
        s = wrapping_add(s, at(xs, i))
        i = i + 1
    }
    return s
}
print(sum([1, 2, 3]), at([4], 0))
`, nil},
		{"overflow unproven", verifiedAt + `
@verified
fn sum(xs: list<int>) -> int {
    let mut s = 0
    for i in 0..len(xs) { s = s + at(xs, i) }
    return s
}
`, []string{"overflow obligation not proved in @verified fn sum"}},
		{"kinds restrict", verifiedAt + `
@verified(bounds, contract)
fn sum(xs: list<int>) -> int {
    let mut s = 0
    for i in 0..len(xs) { s = s + at(xs, i) }
    return s
}
`, nil},
		{"caller must prove requires", verifiedAt + `
fn caller(xs: list<int>, k: int) -> int { return at(xs, k) }
`, []string{"requires of @verified fn at not proved at this call"}},
		{"caller requires discharges", verifiedAt + `
fn caller(xs: list<int>, k: int) -> int
    requires k >= 0 && k < len(xs)
{
    return at(xs, k)
}
`, nil},
		{"bounds unproven", `
@verified(bounds)
fn pick(xs: list<int>, i: int) -> int { return xs[i] }
`, []string{"bounds obligation not proved in @verified fn pick"}},
		{"closure belongs to enclosing fn", `
@verified(bounds)
fn f(xs: list<int>, k: int) -> int {
    let g = fn(j: int) -> int { return xs[j] }
    return g(k)
}
`, []string{"bounds obligation not proved in @verified fn f"}},
		{"ensures unproven", `
@verified(contract)
fn inc(x: int) -> int
    ensures result > x
{
    return x
}
`, []string{"contract obligation not proved in @verified fn inc"}},
		{"ensures proven", `
@verified(contract)
fn clamp(x: int) -> int
    ensures result >= 0
{
    if x < 0 { return 0 }
    return x
}
`, nil},
		{"method", `
struct Buf { items: list<int> }
impl Buf {
    @verified(bounds)
    fn first(self) -> int { return self.items[0] }
}
`, []string{"bounds obligation not proved in @verified fn first"}},
		// len(b) appears only in a requires clause: its length fact must
		// survive the call to at(a, i) on the loop's back edge.
		{"equal lengths through calls", verifiedAt + `
@verified(bounds, contract)
fn dot(a: list<int>, b: list<int>) -> int
    requires len(a) == len(b)
{
    let mut s = 0
    for i in 0..len(a) { s = wrapping_add(s, wrapping_mul(at(a, i), at(b, i))) }
    return s
}
`, nil},
		{"shrunk between calls", verifiedAt + `
fn shrink(ys: &mut list<int>) { ys.pop() }
@verified(contract)
fn f(a: list<int>, b: list<int>) -> int
    requires len(a) == len(b)
{
    let mut s = 0
    for i in 0..len(a) {
        s = wrapping_add(s, at(b, i))
        shrink(&mut b)
    }
    return s
}
`, []string{"contract obligation not proved in @verified fn f"}},
		// Midpoint rule + path-aware join: the classic binary search
		// verifies completely (0 <= lo <= mid < hi <= len(xs)).
		{"binary search", `
@verified
fn search(xs: list<int>, target: int) -> int {
    let mut lo = 0
    let mut hi = len(xs)
    while lo < hi {
        let mid = lo + (hi - lo) / 2
        if xs[mid] < target { lo = mid + 1 } else { hi = mid }
    }
    return lo
}
`, nil},
		// (lo + hi) / 2 can overflow: it must stay unproven.
		{"overflowing midpoint", `
@verified(overflow)
fn mid(lo: int, hi: int) -> int
    requires lo >= 0 && lo <= hi
{
    return (lo + hi) / 2
}
`, []string{"overflow obligation not proved in @verified fn mid"}},
		// Without lo >= 0, hi - lo can overflow and the rule must not fire.
		{"midpoint needs lo >= 0", `
@verified(overflow)
fn mid(lo: int, hi: int) -> int
    requires lo <= hi
{
    return lo + (hi - lo) / 2
}
`, []string{"overflow obligation not proved in @verified fn mid", "overflow obligation not proved in @verified fn mid"}},
		// hi may exceed len(xs): xs[mid] keeps its obligation.
		{"midpoint past the end", `
@verified(bounds)
fn f(xs: list<int>, hi: int) -> int
    requires hi > 0
{
    let mid = 0 + (hi - 0) / 2
    return xs[mid]
}
`, []string{"bounds obligation not proved in @verified fn f"}},
		{"unverified fn untouched", `
fn pick(xs: list<int>, i: int) -> int { return xs[i] }
`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := verifiedErrs(t, tc.src)
			if len(errs) != len(tc.want) {
				t.Fatalf("got %d error(s), want %d:\n%s", len(errs), len(tc.want), strings.Join(errs, "\n"))
			}
			for i, w := range tc.want {
				if !strings.Contains(errs[i], w) {
					t.Errorf("error %d = %q, want it to contain %q", i, errs[i], w)
				}
				if code := diagCodeForMessage(errs[i]); code != "VANTA022" {
					t.Errorf("error %d has code %s, want VANTA022", i, code)
				}
			}
		})
	}
}

func TestVerifiedParse(t *testing.T) {
	for src, want := range map[string]string{
		"@verified(speed)\nfn f() {}\n":                                    `unknown @verified kind "speed"`,
		"@verified\nlet x = 1\n":                                           "@verified must precede a function declaration",
		"@verified()\nfn f() {}\n":                                         "needs at least one obligation kind",
		"struct S { a: int }\nimpl S {\n    @verified\n    let x = 1\n}\n": "",
	} {
		_, err := ParseSource(src, "p.vt")
		if err == nil {
			t.Errorf("%q: parsed, want error %q", src, want)
			continue
		}
		if want != "" && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %q, want %q", src, err, want)
		}
	}
	src := "@verified(bounds, contract)\nfn f(xs: list<int>) -> int {\n    return len(xs)\n}\n"
	out, err := FormatSource(src, "f.vt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "@verified(bounds, contract)\nfn f(") {
		t.Errorf("fmt dropped or changed the attribute:\n%s", out)
	}
}

// An imported module's @verified functions are enforced when it is checked
// as part of the importing program.
func TestVerifiedImportedModule(t *testing.T) {
	dir := t.TempDir()
	lib := "@verified(bounds)\nfn pick(xs: list<int>, i: int) -> int {\n    return xs[i]\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "lib.vt"), []byte(lib), 0644); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(dir, "main.vt")
	src := "import \"./lib.vt\" as lib\nprint(lib.pick([1, 2], 1))\n"
	prog, err := ParseSource(src, main)
	if err != nil {
		t.Fatal(err)
	}
	errs := CheckProgram(prog, main)
	if len(errs) != 1 || !strings.Contains(errs[0], "lib.vt:3:14: bounds obligation not proved in @verified fn pick") {
		t.Fatalf("errors: %v", errs)
	}
}
