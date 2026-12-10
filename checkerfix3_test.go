// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the second round of ownership work:
//   - value semantics of aggregates (sharing is unobservable on every backend),
//   - ownership rules that survive a missing type annotation (call-site
//     re-check of unannotated functions, untracked flows),
//   - the read side of the `par for` slot rule,
//   - copy(x) and self-modifying methods on every backend.

const cfx3Prelude = `struct P { x: int }
struct H { xs: list<int> }
struct W { p: P, n: int }
impl P {
    fn bump(self) -> int {
        self.x += 1
        return self.x
    }
}
fn set_p(p: &mut P) { p.x = 99 }
fn push_l(l: &mut list<int>) { l.push(99) }
fn put_m(m: &mut map<string, int>) { m["z"] = 99 }
fn set_ls(l: &mut list<P>) { l[0].x = 99 }
fn push_h(h: &mut H) { h.xs.push(99) }
fn mut_p(p: P) { p.x = 99 }
fn mut_l(l: list<int>) { l.push(99) }
fn mut_m(m: map<string, int>) { m["z"] = 99 }
fn mut_ls(l: list<P>) { l[0].x = 99 }
fn mut_h(h: H) { h.xs.push(99) }
fn ret_p(p: P) -> P { return p }
fn ret_l(l: list<int>) -> list<int> { return l }
fn ret_h(h: H) -> H { return h }
fn read_p(p: P) -> int { return p.x }
fn sum_l(l: list<int>) -> int {
    let mut t = 0
    for v in l { t += v }
    return t
}
fn with_l(l: list<int>, v: int) -> list<int> {
    let mut o = copy(l)
    o.push(v)
    return o
}
`

// cfx3Probe is one cell of the aliasing probe matrix: a function body that
// shares an aggregate between two places and then modifies it through one.
type cfx3Probe struct {
	name string
	body string
	want string // "" = accepted (and must print the same on every backend)
	// noOpt: uses a feature the C backend does not compile (it must then be
	// refused by `--opt` at build time, never miscompiled)
	noOpt bool
}

const cfx3Shared = "after the value it shares with"
const cfx3ByValue = "passed by value to"

// The matrix. Every rejected probe printed different results on at least two
// backends before the rule existed (see VANTA_SPEC.md, "Value semantics").
var cfx3Matrix = []cfx3Probe{
	// --- assigning to a second name ---
	{"assign struct", "let mut a = P(x: 1)\nlet mut b = a\nb.x = 99\nprint(a.x)", cfx3Shared, false},
	{"assign list", "let mut a = [1]\nlet mut b = a\nb.push(99)\nprint(a)", cfx3Shared, false},
	{"assign map", "let mut a = {\"a\": 1}\nlet mut b = a\nb[\"z\"] = 99\nprint(a)", cfx3Shared, false},
	{"assign list<struct>", "let mut a = [P(x: 1)]\nlet mut b = a\nb[0].x = 99\nprint(a[0].x)", cfx3Shared, false},
	{"assign struct{list}", "let mut a = H(xs: [1])\nlet mut b = a\nb.xs.push(99)\nprint(a.xs)", cfx3Shared, false},
	{"assign set", "let mut a = set([1, 2])\nlet mut b = a\nb.add(99)\nprint(a.len())", cfx3Shared, true},
	{"assign, source modified", "let mut a = [1]\nlet b = a\na.push(99)\nprint(b)", cfx3Shared, false},
	{"assign struct: copy", "let mut a = P(x: 1)\nlet mut b = copy(a)\nb.x = 99\nprint(a.x, b.x)", "", false},
	{"assign list: copy", "let mut a = [1]\nlet mut b = copy(a)\nb.push(99)\na.push(5)\nprint(a, b)", "", false},
	{"assign map: copy", "let mut a = {\"a\": 1}\nlet mut b = copy(a)\nb[\"z\"] = 99\nprint(a.len(), b.len())", "", false},
	{"assign list<struct>: copy", "let mut a = [P(x: 1)]\nlet mut b = copy(a)\nb[0].x = 99\nprint(a[0].x, b[0].x)", "", false},
	{"assign struct{list}: copy", "let mut a = H(xs: [1])\nlet mut b = copy(a)\nb.xs.push(99)\nprint(a.xs, b.xs)", "", false},
	{"assign set: copy", "let mut a = set([1, 2])\nlet mut b = copy(a)\nb.add(99)\nprint(a.len(), b.len())", "", true},
	{"assign: source never used again", "let a = [1]\nlet mut b = a\nb.push(2)\nprint(b)", "", false},
	{"assign: reassigned before use", "let mut a = [1]\nlet mut b = a\na.push(2)\nb = [7]\nprint(a, b)", "", false},
	{"assign: nobody modifies", "let a = [1, 2]\nlet b = a\nprint(a, b, len(a) + len(b))", "", false},
	// --- passing to a function ---
	{"pass struct", "let mut a = P(x: 1)\nmut_p(a)\nprint(a.x)", cfx3ByValue, false},
	{"pass list", "let mut a = [1]\nmut_l(a)\nprint(a)", cfx3ByValue, false},
	{"pass map", "let mut a = {\"a\": 1}\nmut_m(a)\nprint(a)", cfx3ByValue, false},
	{"pass list<struct>", "let mut a = [P(x: 1)]\nmut_ls(a)\nprint(a[0].x)", cfx3ByValue, false},
	{"pass struct{list}", "let mut a = H(xs: [1])\nmut_h(a)\nprint(a.xs)", cfx3ByValue, false},
	{"pass plain let", "let a = [1]\nmut_l(a)\nprint(a)", cfx3ByValue, false},
	{"pass struct: &mut", "let mut a = P(x: 1)\nset_p(&mut a)\nprint(a.x)", "", false},
	{"pass list: &mut", "let mut a = [1]\npush_l(&mut a)\nprint(a)", "", false},
	{"pass map: &mut", "let mut a = {\"a\": 1}\nput_m(&mut a)\nprint(a.len(), a[\"z\"])", "", false},
	{"pass list<struct>: &mut", "let mut a = [P(x: 1)]\nset_ls(&mut a)\nprint(a[0].x)", "", false},
	{"pass struct{list}: &mut", "let mut a = H(xs: [1])\npush_h(&mut a)\nprint(a.xs)", "", false},
	{"pass: callee only reads", "let a = P(x: 4)\nlet l = [1, 2]\nprint(read_p(a), sum_l(l), a.x, l)", "", false},
	{"pass: callee copies", "let l = [1, 2]\nlet l2 = with_l(l, 5)\nprint(l, l2)", "", false},
	{"pass: argument not used again", "let a = [1]\nmut_l(a)\nprint(1)", "", false},
	{"pass: copy of the argument", "let mut a = [1]\nmut_l(copy(a))\na.push(2)\nprint(a)", "", false},
	// --- returning ---
	{"return struct", "let mut a = P(x: 1)\nlet mut b = ret_p(a)\nb.x = 99\nprint(a.x)", cfx3Shared, false},
	{"return list", "let mut a = [1]\nlet mut b = ret_l(a)\nb.push(99)\nprint(a)", cfx3Shared, false},
	{"return struct{list}", "let mut a = H(xs: [1])\nlet mut b = ret_h(a)\nb.xs.push(99)\nprint(a.xs)", cfx3Shared, false},
	{"return: copy", "let mut a = [1]\nlet mut b = copy(ret_l(a))\nb.push(99)\nprint(a, b)", "", false},
	{"return: fresh argument", "let mut b = ret_l([1, 2])\nb.push(3)\nprint(b)", "", false},
	// --- storing into a container or field ---
	{"store struct in list", "let mut p = P(x: 1)\nlet mut box = [P(x: 0)]\nbox.push(p)\np.x = 99\nprint(box[1].x)", cfx3Shared, false},
	{"store list in list", "let mut l = [1]\nlet mut box = [[0]]\nbox.push(l)\nl.push(99)\nprint(box)", cfx3Shared, false},
	{"store list in map", "let mut l = [1]\nlet mut m = {\"a\": [0]}\nm[\"b\"] = l\nl.push(99)\nprint(m[\"b\"])", cfx3Shared, false},
	{"store list in field", "let mut l = [1]\nlet mut h = H(xs: [0])\nh.xs = l\nl.push(99)\nprint(h.xs)", cfx3Shared, false},
	{"store struct in field", "let mut p = P(x: 1)\nlet mut w = W(p: P(x: 0), n: 0)\nw.p = p\np.x = 99\nprint(w.p.x)", cfx3Shared, false},
	{"constructor argument", "let mut l = [1]\nlet h = H(xs: l)\nl.push(99)\nprint(h.xs)", cfx3Shared, false},
	{"list literal element", "let mut p = P(x: 1)\nlet ps = [p]\np.x = 99\nprint(ps[0].x)", cfx3Shared, false},
	{"same value stored twice", "let p = P(x: 1)\nlet mut ps = [p, p]\nps[0].x = 99\nprint(ps[1].x)", "holds more than once", false},
	{"store: copy", "let mut p = P(x: 1)\nlet mut box = [P(x: 0)]\nbox.push(copy(p))\np.x = 99\nprint(box[1].x, p.x)", "", false},
	{"store: source not used again", "let p = P(x: 1)\nlet mut box = [P(x: 0)]\nbox.push(p)\nbox[1].x = 5\nprint(box[1].x, box.len())", "", false},
	{"store list in field: copy", "let mut l = [1]\nlet mut h = H(xs: [0])\nh.xs = copy(l)\nl.push(99)\nprint(h.xs, l)", "", false},
	{"store: container grows after", "let p = P(x: 1)\nlet mut box = [P(x: 0)]\nbox.push(p)\nbox.push(P(x: 2))\nprint(p.x, box.len())", "", false},
	// --- reading an element or field into a variable ---
	{"read struct elem", "let mut ls = [P(x: 1)]\nlet mut e = ls[0]\ne.x = 99\nprint(ls[0].x)", cfx3Shared, false},
	{"read list elem", "let mut ll = [[1]]\nlet mut e = ll[0]\ne.push(99)\nprint(ll)", cfx3Shared, false},
	{"read list field", "let mut h = H(xs: [1])\nlet mut f = h.xs\nf.push(99)\nprint(h.xs)", cfx3Shared, false},
	{"read struct map value", "let mut m = {\"a\": P(x: 1)}\nlet mut v = m[\"a\"]\nv.x = 99\nprint(m[\"a\"].x)", cfx3Shared, false},
	{"read: copy", "let mut ls = [P(x: 1)]\nlet mut e = copy(ls[0])\ne.x = 99\nprint(ls[0].x, e.x)", "", false},
	{"read: only read", "let ls = [P(x: 1), P(x: 2)]\nlet e = ls[1]\nprint(e.x, ls.len())", "", false},
	{"read: modified in place instead", "let mut ll = [[1]]\nll[0].push(99)\nlet mut h = H(xs: [1])\nh.xs.push(2)\nprint(ll, h.xs)", "", false},
	{"read: container replaced after", "let mut ls = [P(x: 1)]\nlet e = ls[0]\nls.push(P(x: 2))\nprint(e.x, ls.len())", "", false},
	// --- loops ---
	{"loop: element copy modified", "let mut ls = [P(x: 1)]\nfor q in ls {\n    let mut qq = q\n    qq.x = 99\n}\nprint(ls[0].x)", cfx3Shared, false},
	{"loop: push selected, then modify", "let mut ps = [P(x: 1), P(x: 2)]\nlet mut sel = [P(x: 0)]\nfor p in ps { sel.push(p) }\nsel[1].x = 99\nprint(ps[0].x)", cfx3Shared, false},
	{"loop: same list pushed each time", "let mut rows = [[0]]\nlet mut cur = [0]\nfor i in 0..3 {\n    cur.push(i)\n    rows.push(cur)\n}\nprint(rows)", cfx3Shared, false},
	{"loop: read only", "let ls = [P(x: 1), P(x: 2)]\nlet mut t = 0\nfor q in ls { t += q.x }\nprint(t)", "", false},
	{"loop: modify through index", "let mut ls = [P(x: 1), P(x: 2)]\nfor i in 0..len(ls) { ls[i].x += 10 }\nprint(ls[0].x, ls[1].x)", "", false},
	{"loop: copy then modify", "let ls = [P(x: 1), P(x: 2)]\nlet mut out = [P(x: 0)]\nfor q in ls {\n    let mut c = copy(q)\n    c.x += 100\n    out.push(c)\n}\nprint(ls[0].x, out[1].x, out[2].x)", "", false},
	{"loop: fresh list each time", "let mut rows = [[0]]\nfor i in 0..3 {\n    let mut cur = [i]\n    cur.push(i * 2)\n    rows.push(cur)\n}\nprint(rows)", "", false},
	{"loop: group and reset", "let xs = [1, 2, 3, 4, 5]\nlet mut groups = [[0]]\nlet mut cur = [0]\nfor v in xs {\n    cur.push(v)\n    if v % 2 == 0 {\n        groups.push(cur)\n        cur = [0]\n    }\n}\nprint(groups, cur)", "", false},
	// --- derived containers ---
	{"filter shares elements", "let mut ps = [P(x: 1), P(x: 2)]\nlet mut ys = ps.filter(fn(p: P) => p.x > 1)\nys[0].x = 99\nprint(ps[1].x)", cfx3Shared, false},
	{"concat shares elements", "let mut ps = [P(x: 1)]\nlet mut cp = ps + [P(x: 2)]\ncp[0].x = 99\nprint(ps[0].x)", cfx3Shared, true},
	{"option holds the value", "let mut xs = [1]\nlet o = some(xs)\nxs.push(2)\nprint(o)", cfx3Shared, true},
	{"filter: new list grows", "let xs = [1, 2, 3]\nlet mut ys = xs.filter(fn(v) => v > 1)\nys.push(9)\nprint(xs, ys)", "", false},
	{"filter: lists of lists, new list grows", "let ll = [[1], [2, 3]]\nlet mut ys = ll.filter(fn(l) => len(l) > 1)\nys.push([9])\nprint(ll, ys)", "", true},
	{"slice of plain values", "let mut xs = [1, 2, 3]\nlet mut sl = xs[0:2]\nsl[0] = 99\nxs[1] = 50\nprint(xs, sl)", "", true},
	// --- methods ---
	{"method: self", "let mut p = P(x: 1)\np.bump()\nprint(p.x)", "", false},
	{"method: element receiver", "let mut ps = [P(x: 1), P(x: 5)]\nps[1].bump()\nprint(ps[1].x)", "", false},
	{"method: field receiver", "let mut w = W(p: P(x: 1), n: 0)\nw.p.bump()\nw.p.bump()\nprint(w.p.x)", "", false},
	{"method: map element receiver", "let mut m = {\"a\": P(x: 1)}\nm[\"a\"].bump()\nprint(m[\"a\"].x)", "", false},
	{"method: receiver shared", "let mut p = P(x: 1)\nlet q = p\np.bump()\nprint(q.x)", cfx3Shared, false},
	// --- typed arrays are reference types: one storage, every handle sees it ---
	{"array: second handle", "let mut a = array.f64([0.0, 0.0, 0.0])\nlet b = a\na[0] = 9.0\nprint(b[0])", "", false},
	{"array: written by callee", "let mut a = array.f64([0.0, 0.0, 0.0])\nfill(a)\nprint(a[2])", "", false},
	{"array: plain let written by callee", "let a = array.f64([0.0, 0.0, 0.0])\nfill(a)\nprint(a[2])", "not declared `mut`", false},
	// --- closures and globals (the C backend does not compile these closures) ---
	{"closure modifies captured list", "let mut n = [1]\nlet add = fn(v: int) { n.push(v) }\nadd(2)\nprint(n)", "", true},
	{"closure modifies shared list", "let mut n = [1]\nlet m = n\nlet add = fn(v: int) { n.push(v) }\nadd(2)\nprint(m)", cfx3Shared, true},
	{"swap elements", "let mut xs = [[1], [2]]\nlet t = xs[0]\nxs[0] = xs[1]\nxs[1] = t\nprint(xs)", "", true},
}

// cfx3NoNative: probes the native backend cannot run for a reason unrelated
// to sharing (it cannot call a closure literal handed to `.filter`).
var cfx3NoNative = map[string]bool{
	"filter: new list grows":                 true,
	"filter: lists of lists, new list grows": true,
}

const cfx3ProbeExtra = `import "array"
fn fill(a: array<f64>) {
    for i in 0..len(a) { a[i] = 7.0 }
}
`

func cfx3Wrap(p cfx3Probe) string {
	return cfx3ProbeExtra + cfx3Prelude + "fn main() {\n" + p.body + "\n}\nmain()\n"
}

func TestCfx3ProbeMatrixRejects(t *testing.T) {
	var cases []cfxCase
	for _, p := range cfx3Matrix {
		if p.want != "" {
			cases = append(cases, cfxCase{p.name, cfx3Wrap(p), p.want})
		}
	}
	cfxRun(t, cases)
}

// TestCfx3ProbeMatrixDifferential runs every accepted probe of the matrix on
// all four backends and requires identical output: for programs the checker
// accepts, sharing of lists, maps, sets, structs and their nestings is not
// observable.
func TestCfx3ProbeMatrixDifferential(t *testing.T) {
	build := func(optOnly, nativeOK bool) (string, []string) {
		var sb strings.Builder
		var names []string
		sb.WriteString(cfx3ProbeExtra + cfx3Prelude)
		n := 0
		for _, p := range cfx3Matrix {
			if p.want != "" || (optOnly && p.noOpt) || (nativeOK && cfx3NoNative[p.name]) {
				continue
			}
			sb.WriteString("fn probe_" + itoa(n) + "() {\n" + p.body + "\n}\n")
			names = append(names, p.name)
			n++
		}
		for i := range names {
			sb.WriteString("print(\"## " + itoa(i) + "\")\nprobe_" + itoa(i) + "()\n")
		}
		return sb.String(), names
	}
	blocks := func(out string) map[string]string {
		m := map[string]string{}
		for _, b := range strings.Split(out, "## ")[1:] {
			nl := strings.Index(b, "\n")
			if nl < 0 {
				continue
			}
			m[b[:nl]] = b[nl+1:]
		}
		return m
	}
	compare := func(names []string, ref, got, backend string) {
		t.Helper()
		rb, gb := blocks(ref), blocks(got)
		for i, name := range names {
			k := itoa(i)
			if rb[k] != gb[k] {
				t.Errorf("probe %q: %s prints %q, the interpreter prints %q", name, backend, gb[k], rb[k])
			}
		}
	}
	// each probe on its own first: every accepted probe must pass the checker
	for _, p := range cfx3Matrix {
		if p.want == "" {
			if errs := checkSrc(cfx3Wrap(p)); len(errs) > 0 {
				t.Fatalf("probe %q should be accepted, got: %v", p.name, errs)
			}
		}
	}
	all, names := build(false, false)
	if errs := checkSrc(all); len(errs) > 0 {
		t.Fatalf("checker errors: %v", errs)
	}
	ref, err := runInterpSrc(all, "")
	if err != nil {
		t.Fatalf("interp error: %v", err)
	}
	if got := blocks(ref); len(got) != len(names) {
		t.Fatalf("interp ran %d of %d probes:\n%s", len(got), len(names), ref)
	}
	vmOut, err := runVMSrc(all, "")
	if err != nil {
		t.Fatalf("vm error: %v", err)
	}
	compare(names, ref, vmOut, "the VM")
	natSrc, natNames := build(false, true)
	natRef, err := runInterpSrc(natSrc, "")
	if err != nil {
		t.Fatalf("interp error: %v", err)
	}
	natOut, err := runNativeSrc(natSrc, "")
	if errors.Is(err, errNativeSkip) {
		t.Log("go not in PATH: native backend skipped")
	} else if err != nil {
		t.Fatalf("native error: %v", err)
	} else {
		compare(natNames, natRef, natOut, "the native backend")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Log("no C compiler in PATH: --opt backend skipped")
			return
		}
	}
	optSrc, optNames := build(true, false)
	optRef, err := runInterpSrc(optSrc, "")
	if err != nil {
		t.Fatalf("interp error: %v", err)
	}
	compare(optNames, optRef, runOptSrc(t, optSrc), "the --opt backend")
}

// ---- item 2: more value-semantics rules ----

func TestCfx3ValueSemantics(t *testing.T) {
	pre := cfx3Prelude
	cfxRun(t, []cfxCase{
		{"global_modified_by_callee", "let mut g = [1]\nfn add(x: int) { g.push(x) }\nfn main() {\n    let h = g\n    add(2)\n    print(h)\n}\nmain()\n", "after the value it shares with 'g' was modified by 'add'"},
		{"global_returned", "let mut reg = [1]\nfn getreg() -> list<int> { return reg }\nfn main() {\n    let mut r = getreg()\n    r.push(2)\n    print(reg)\n}\nmain()\n", cfx3Shared},
		{"method_returns_field", "struct B { items: list<int> }\nimpl B { fn its(self) -> list<int> { return self.items } }\nlet mut b = B(items: [1])\nlet mut it = b.its()\nit.push(2)\nprint(b.items)\n", cfx3Shared},
		{"method_keeps_argument", "struct B { items: list<list<int>> }\nimpl B { fn add(self, l: list<int>) { self.items.push(l) } }\nlet mut b = B(items: [])\nlet mut l = [1]\nb.add(l)\nl.push(2)\nprint(b.items)\n", cfx3Shared},
		{"callee_links_two_refs", pre + "fn keep(reg: &mut list<P>, p: &mut P) { reg.push(*p) }\nlet mut reg = [P(x: 0)]\nlet mut p = P(x: 1)\nkeep(&mut reg, &mut p)\np.x = 5\nprint(reg[1].x)\n", cfx3Shared},
		{"tuple_destructure", "let mut xs = [1]\nlet pair = (xs, 1)\nlet (u, n) = pair\nxs.push(5)\nprint(u)\n", cfx3Shared},
		{"match_binding", "let mut xs = [1]\nlet o = some(xs)\nmatch o {\n    some(v) => {\n        xs.push(1)\n        print(v)\n    }\n    none => {}\n}\n", cfx3Shared},
		{"if_expression", "let mut a = [1]\nlet mut b = [2]\nlet c = if len(a) > 0 { a } else { b }\nb.push(1)\nprint(c)\n", cfx3Shared},
		{"closure_returns_captured", "let mut xs = [1]\nlet f = fn() { return xs }\nlet mut ys = f()\nys.push(1)\nprint(xs)\n", cfx3Shared},
		{"comprehension_shares_elements", pre + "let mut ps = [P(x: 1)]\nlet mut qs = [p for p in ps]\nqs[0].x = 9\nprint(ps[0].x)\n", cfx3Shared},
		{"untyped_local_alias", "fn f(a) {\n    let mut b = a\n    b.push(1)\n    return a\n}\nprint(f([1]))\n", cfx3Shared},
		{"loop_var_element_next_iteration", pre + "let mut ps = [P(x: 1), P(x: 2)]\nfor i in 0..2 {\n    let mut p = ps[i]\n    p.x = 5\n}\n", cfx3Shared},
		{"fn_value_in_list", "let fs = [fn(l) { l.push(1) }]\n", "modifies its parameter 'l' in place"},
		{"fn_value_to_builtin_method", pre + "let mut ps = [P(x: 1)]\nlet qs = ps.map(fn(p) {\n    p.x = 5\n    return p\n})\n", "modifies its parameter 'p' in place"},
		{"fn_value_in_field", "struct Hd { cb: fn(list<int>) }\nfn grow(l: list<int>) { l.push(1) }\nlet h = Hd(cb: grow)\n", "modifies its parameter 'l' in place"},
		{"fn_value_returned", "fn mk() { return fn(l) { l.push(1) } }\n", "modifies its parameter 'l' in place"},
		{"fn_value_passed_to_user_fn", "fn apply(f, x) { f(x) }\nlet mut xs = [1]\napply(fn(l) { l.push(2) }, xs)\nprint(xs)\n", cfx3ByValue},
		// accepted
		{"ok_fn_value_mut_ref_param", "fn ok(l: &mut list<int>) { l.push(1) }\nlet gs = [ok]\nprint(gs.len())\n", ""},
		{"ok_pure_fn_values", "let ys = [1, 2].map(fn(v) => v * 2)\nlet fs = [fn(a) => a + 1]\nprint(ys, fs.len())\n", ""},
		{"ok_named_fn_alias", "fn grow(l: &mut list<int>) { l.push(1) }\nlet g2 = grow\nlet mut xs = [1]\ng2(&mut xs)\nprint(xs)\n", ""},
		{"ok_recursive_reader", "struct Node { val: int, kids: list<Node> }\nfn count(n: Node) -> int {\n    let mut t = 1\n    for k in n.kids { t += count(k) }\n    return t\n}\nlet mut root = Node(val: 1, kids: [Node(val: 2, kids: [])])\nprint(count(root))\nroot.kids.push(Node(val: 3, kids: []))\nprint(count(root))\n", ""},
		{"ok_builder_returns_param", "fn add(items: list<int>, x: int) -> list<int> {\n    items.push(x)\n    return items\n}\nlet mut ys = add([1], 2)\nys.push(3)\nlet zs = add(ys, 4)\nprint(zs)\n", ""},
		{"ok_reassign_result_to_argument", "fn add(items: list<int>, x: int) -> list<int> {\n    items.push(x)\n    return items\n}\nlet mut ys = [1]\nys = add(ys, 4)\nys.push(5)\nprint(ys)\n", ""},
		{"ok_pop_then_push", pre + "let mut stack = [P(x: 1)]\nlet top = stack.pop()\nstack.push(P(x: 5))\nprint(top, stack)\n", ""},
		{"ok_map_get_then_insert", "let mut m = {\"a\": [1]}\nlet l = m[\"a\"]\nm[\"b\"] = [2]\nprint(l, m)\n", ""},
		{"ok_best_of", pre + "fn best(ps: list<P>) -> P {\n    let mut b = ps[0]\n    for p in ps { if p.x > b.x { b = p } }\n    return b\n}\nlet mut top = best([P(x: 3), P(x: 7)])\ntop.x = 0\nprint(top)\n", ""},
		{"ok_linked_traversal", "struct N { v: int, next: list<N> }\nfn total(n: N) -> int {\n    let mut cur = n\n    let mut t = cur.v\n    while len(cur.next) > 0 {\n        cur = cur.next[0]\n        t += cur.v\n    }\n    return t\n}\nprint(total(N(v: 1, next: [N(v: 2, next: [])])))\n", ""},
		{"ok_copy_of_plain", "let a = copy(3)\nlet s = copy(\"x\")\nprint(a, s)\n", ""},
	})
}

// ---- item 1: ownership rules do not depend on type annotations ----

const cfx3Drop = `struct F { fd: int }
impl F {
    fn drop(self) { print("close", self.fd) }
}
fn mk() -> F { return F(fd: 1) }
fn eat(f: F) { }
`

const cfx3Counter = `struct C { n: int }
impl C {
    fn bump(self) { self.n += 1 }
    fn get(self) -> int { return self.n }
}
`

func TestCfx3UntypedOwnership(t *testing.T) {
	cfxRun(t, []cfxCase{
		// a `&mut` duplicated by an unannotated function
		{"dup_mut_ref", "fn dup(p) { return [p, p] }\nlet mut x = 1\nlet r = &mut x\nlet two = dup(r)\n", "in this call to 'dup': use of moved value 'p'"},
		{"dup_mut_ref_typed_reference", "fn dup(p: &mut int) -> list<&mut int> { return [p, p] }\n", "use of moved value 'p'"},
		// a self-modifying method reached through an unannotated parameter
		{"poke_immutable", cfx3Counter + "fn poke(c) { c.bump() }\nlet c = C(n: 0)\npoke(c)\nprint(c.n)\n", "after it was passed by value to 'poke'"},
		{"poke_loop_variable", cfx3Counter + "fn all(cs) {\n    for c in cs { c.bump() }\n}\nlet cs = [C(n: 0)]\nall(cs)\n", "cannot mutate 'c'"},
		{"any_receiver_loop_variable", cfx3Counter + "fn all(cs) {\n    for c in cs { c.bump() }\n}\n", "cannot mutate 'c'"},
		// a destructor-owning value consumed twice inside an unannotated function
		{"eat_twice_inside", cfx3Drop + "fn eat_any(x) {\n    eat(x)\n    eat(x)\n}\nfn main() {\n    let f = mk()\n    eat_any(f)\n}\nmain()\n", "in this call to 'eat_any': use of moved value 'x'"},
		{"eat_twice_outside", cfx3Drop + "fn eat_any(x) { }\nfn main() {\n    let f = mk()\n    eat_any(f)\n    eat_any(f)\n}\nmain()\n", "use of moved value 'f'"},
		{"move_out_of_untyped_list", cfx3Drop + "fn first(xs) {\n    eat(xs[0])\n}\nfn main() {\n    let l = [mk()]\n    first(l)\n}\nmain()\n", "in this call to 'first': cannot move out of 'xs[0]'"},
		// closures handed to an unannotated function that runs them in parallel
		{"par_for_closure_param", "fn run(f) {\n    par for i in 0..100 { f() }\n}\nlet mut total = 0\nrun(fn() { total += 1 })\nprint(total)\n", "in this call to 'run': cannot use 'f' inside par for"},
		{"par_for_named_fn_param", "let mut total = 0\nfn inc() { total += 1 }\nfn run(f) {\n    par for i in 0..100 { f() }\n}\nrun(inc)\n", "in this call to 'run': cannot use 'f' inside par for"},
		{"par_for_unknown_fn_value", "fn pick() { return fn() { } }\nfn main() {\n    let f = pick()\n    par for i in 0..4 { f() }\n}\nmain()\n", "function value of unknown identity"},
		{"par_for_fn_field", "struct Hd { cb: fn() }\nfn main() {\n    let h = Hd(cb: fn() { })\n    par for i in 0..4 { h.cb() }\n}\nmain()\n", "function value of unknown identity"},
		// values that would leave the checker's sight
		{"mut_ref_into_any_list", "let mut x = 1\nlet r = &mut x\nlet mut anys: list<any> = []\nanys.push(r)\n", "lose track"},
		{"drop_value_into_any_map", cfx3Drop + "fn main() {\n    let f = mk()\n    let mut m: map<string, any> = {}\n    m[\"f\"] = f\n}\nmain()\n", "lose track"},
		{"mut_ref_returned_untyped", "fn pass(p) { return p }\nlet mut x = 1\nlet r = &mut x\nlet q = pass(r)\n", "declares no return type"},
		{"mut_ref_to_unknown_fn_value", "fn pick() { return fn(a) { } }\nfn main() {\n    let f = pick()\n    let mut x = 1\n    let r = &mut x\n    f(r)\n}\nmain()\n", "lose track"},
		// accepted: ordinary untyped code keeps compiling
		{"ok_untyped_plain", "fn total(xs) {\n    let mut t = 0\n    for x in xs { t = t + x }\n    return t\n}\nfn longest(a, b) {\n    if len(a) > len(b) { return a }\n    return b\n}\nfn main() {\n    let mut xs = [1, 2, 3]\n    let t = total(xs)\n    xs.push(t)\n    print(t, xs, longest(\"abc\", \"de\"))\n    let names = [\"a\", \"bb\"]\n    let m = {\"a\": 1}\n    print(longest(names, [\"z\"]), m)\n}\nmain()\n", ""},
		{"ok_untyped_grid", "fn main() {\n    let mut grid = [[0, 0], [0, 0]]\n    grid[0][1] = 5\n    for row in grid { print(row) }\n    let mut acc = []\n    for i in 0..3 {\n        let mut row = []\n        for j in 0..2 { row.push(i * j) }\n        acc.push(row)\n    }\n    let sq = [x * x for x in [1, 2, 3]]\n    print(acc, sq)\n}\nmain()\n", ""},
		{"ok_untyped_helpers", "fn swap(xs, i, j) {\n    let t = xs[i]\n    xs[i] = xs[j]\n    xs[j] = t\n    return xs\n}\nfn sorted_copy(xs) {\n    let mut out = copy(xs)\n    for i in 0..len(out) {\n        for j in 0..len(out) - 1 {\n            if out[j] > out[j + 1] { out = swap(out, j, j + 1) }\n        }\n    }\n    return out\n}\nlet data = [3, 1, 2]\nprint(sorted_copy(data), data)\n", ""},
		{"ok_untyped_higher_order", "fn apply(f, x) { return f(x) }\nfn twice(f, x) { return f(f(x)) }\nfn inc(n) { return n + 1 }\nprint(apply(inc, 1), twice(fn(n) => n * 2, 3), apply(fn(s) => len(s), \"hi\"))\n", ""},
		{"ok_untyped_counter_mut", cfx3Counter + "fn poke(c) { c.bump() }\nlet mut c = C(n: 0)\npoke(c)\n", ""},
		{"ok_untyped_mut_ref_once", "fn inc(p) { *p += 1 }\nlet mut x = 1\nlet r = &mut x\ninc(r)\n*r += 1\nprint(*r)\n", ""},
		{"ok_untyped_drop_once", cfx3Drop + "fn eat_any(x) { eat(x) }\nfn main() {\n    let f = mk()\n    eat_any(f)\n}\nmain()\n", ""},
		{"ok_par_for_pure_fn_param", "fn sq(i: int) -> int { return i * i }\nfn run(f, n: int) -> list<int> {\n    let mut out: list<int> = []\n    for i in 0..n { out.push(0) }\n    par for i in 0..n { out[i] = f(i) }\n    return out\n}\nprint(run(sq, 4))\n", ""},
		{"ok_typed_any_list_of_plain", "let mut anys: list<any> = []\nanys.push(1)\nanys.push(\"s\")\nprint(anys)\n", ""},
	})
}

// ---- item 3: `par for` reads ----

func TestCfx3ParForReads(t *testing.T) {
	pre := "fn mk(n: int) -> list<int> {\n    let mut l: list<int> = []\n    for i in 0..n { l.push(i) }\n    return l\n}\nfn total(xs: list<int>) -> int { return 0 }\n"
	const want = "another iteration may be writing"
	cfxRun(t, []cfxCase{
		{"read_other_slot", pre + "fn main() {\n    let n = 8\n    let mut out = mk(n)\n    par for i in 0..n { out[i] = out[(i + 1) % n] }\n}\nmain()\n", want},
		{"read_neighbour_in_expression", pre + "fn main() {\n    let n = 8\n    let mut out = mk(n)\n    par for i in 0..n {\n        let v = out[i + 1]\n        out[i] = v\n    }\n}\nmain()\n", want},
		{"iterate_written_container", pre + "fn main() {\n    let n = 8\n    let mut out = mk(n)\n    par for i in 0..n {\n        out[i] = 0\n        for x in out { }\n    }\n}\nmain()\n", want},
		{"pass_written_container", pre + "fn main() {\n    let n = 8\n    let mut out = mk(n)\n    par for i in 0..n { out[i] = total(out) }\n}\nmain()\n", want},
		{"row_major_other_slot", pre + "fn main() {\n    let n = 4\n    let w = 4\n    let mut g = mk(n * w)\n    par for i in 0..n {\n        for j in 0..w { g[i * w + j] = g[i * w] }\n    }\n}\nmain()\n", want},
		{"ok_same_slot", pre + "fn main() {\n    let n = 8\n    let mut out = mk(n)\n    let inp = mk(n)\n    par for i in 0..n { out[i] = inp[i] * 2 + len(out) }\n    par for i in 0..n { out[i] = out[i] + 1 }\n    par for i in 0..n { out[i] += inp[(i + 1) % n] + out.len() }\n    print(out)\n}\nmain()\n", ""},
		{"ok_row_major_same_slot", pre + "fn main() {\n    let n = 4\n    let w = 4\n    let mut g = mk(n * w)\n    par for i in 0..n {\n        for j in 0..w {\n            g[i * w + j] = i + j\n            let v = g[i * w + j]\n        }\n    }\n    print(g)\n}\nmain()\n", ""},
		{"callee_reads_written_global", pre + "let mut out = mk(8)\nfn peek() -> int { return out[0] }\nfn main() {\n    par for i in 0..8 { out[i] = peek() }\n}\nmain()\n", "cannot call a function that reads 'out'"},
		{"ok_callee_reads_nothing_shared", pre + "let mut out = mk(8)\nfn pure(i: int) -> int { return i * 2 }\nfn main() {\n    par for i in 0..8 { out[i] = pure(i) }\n    print(out)\n}\nmain()\n", ""},
		{"ok_read_only_container", pre + "fn main() {\n    let n = 8\n    let inp = mk(n)\n    let mut out = mk(n)\n    par for i in 0..n { out[i] = inp[(i + 1) % n] + total(inp) }\n    print(out)\n}\nmain()\n", ""},
	})
}

// ---- copy(x) and self-modifying methods on every backend ----

func TestCfx3CopyAllBackends(t *testing.T) {
	src := `struct P { x: int, tags: list<int> }
struct W { p: P }
fn mkm() -> map<string, list<int>> { return {"a": [1, 2]} }
fn main() {
    let mut p = P(x: 1, tags: [1])
    let q = copy(p)
    p.tags.push(100)
    p.x = 50
    print(q.x, q.tags, p.x, p.tags)
    let mut w = W(p: copy(p))
    let w2 = copy(w)
    w.p.tags.push(200)
    print(w2.p.tags, w.p.tags)
    let mut m = mkm()
    let m2 = copy(m)
    m["a"] = [1, 2, 3]
    print(m2["a"], m["a"])
    let l = [[1, 2], [3]]
    let mut l2 = copy(l)
    l2[0].push(9)
    print(l, l2)
    print(copy("s"), copy(3))
}
main()
`
	assertAllFourBackends(t, src, "1 [1] 50 [1, 100]\n[1, 100] [1, 100, 200]\n[1, 2] [1, 2, 3]\n[[1, 2], [3]] [[1, 2, 9], [3]]\ns 3\n")
}

func TestCfx3SelfModifyingMethodsAllBackends(t *testing.T) {
	src := `struct P { x: int, tags: list<int> }
struct W { p: P, ps: list<P> }
impl P {
    fn bump(self) -> int {
        self.x = self.x + 1
        return self.x
    }
    fn add(self, t: int) -> int {
        self.tags.push(t)
        return self.tags.len()
    }
    fn get(self) -> int { return self.x }
}
fn via_ref(p: &mut P) -> int { return p.bump() }
fn main() {
    let mut p = P(x: 1, tags: [1])
    p.bump()
    p.add(7)
    let mut ps = [P(x: 1, tags: [1]), P(x: 2, tags: [2])]
    ps[1].bump()
    ps[1].add(9)
    print(p.x, p.tags, ps[1].x, ps[1].tags, p.get())
    let mut w = W(p: P(x: 1, tags: []), ps: [P(x: 1, tags: [])])
    w.p.bump()
    w.ps[0].bump()
    w.ps[0].add(3)
    let mut m = {"a": P(x: 1, tags: [])}
    m["a"].bump()
    print(w.p.x, w.ps[0].x, w.ps[0].tags, m["a"].x, via_ref(&mut p), p.x)
}
main()
`
	assertAllFourBackends(t, src, "2 [1, 7] 3 [2, 9] 2\n2 2 [3] 2 3 3\n")
}

// ---- more sharing paths: channels, paired iteration, imported modules ----

func TestCfx3MoreSharingPaths(t *testing.T) {
	pre := cfx3Prelude
	cfxRun(t, []cfxCase{
		{"enumerate_element", pre + "let mut ps = [P(x: 1)]\nfor (i, p) in enumerate(ps) {\n    ps[i].x = 5\n    print(p.x)\n}\n", cfx3Shared},
		{"map_entries_value", "let mut m = {\"a\": [1]}\nfor (k, v) in m.entries() {\n    m[k].push(2)\n    print(v)\n}\n", cfx3Shared},
		{"sent_then_modified", pre + "let mut ps = [P(x: 1)]\nlet ch = chan[list<P>](1)\nch <- ps\nps[0].x = 9\nlet got = <-ch\nprint(got)\n", cfx3Shared},
		{"closure_call_modifies_capture", "let mut zs = [1]\nlet g = fn() { zs.push(1) }\nlet ws = zs\ng()\nprint(ws)\n", "was modified by 'g'"},
		{"ok_enumerate_read_only", pre + "let mut qs = [P(x: 1)]\nfor (i, q) in enumerate(qs) { print(i, q.x) }\nqs[0].x = 3\nprint(qs)\n", ""},
		{"ok_channel_pipeline", "struct Job { id: int, done: bool }\nfn worker(jobs, results) {\n    for k in 0..2 {\n        let mut job = <-jobs\n        job.done = true\n        results <- job\n    }\n}\nfn main() {\n    let jobs = chan[Job](4)\n    let results = chan[Job](4)\n    jobs <- Job(id: 1, done: false)\n    jobs <- Job(id: 2, done: false)\n    worker(jobs, results)\n    let a = <-results\n    let b = <-results\n    print(a, b)\n}\nmain()\n", ""},
	})
}

// A closure that modifies a captured variable and is handed to something that
// calls it later counts as modifying that variable from there on.
func TestCfx3EscapingClosureEffects(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"hof_closure_mutates_shared", "fn main() {\n    let mut zs = [1]\n    let g = fn(v: int) { zs.push(v) }\n    let ws = zs\n    let r = [1, 2].map(g)\n    print(ws)\n}\nmain()\n", cfx3Shared},
		{"ok_hof_closure_mutates_unshared", "fn main() {\n    let mut zs = [1]\n    let g = fn(v: int) { zs.push(v) }\n    let r = [1, 2].map(g)\n    print(zs)\n}\nmain()\n", ""},
	})
}

func TestCfx3ImportedModuleFunctions(t *testing.T) {
	dir := t.TempDir()
	util := "fn grow(xs: list<int>) { xs.push(1) }\nfn same(xs) { return xs }\nfn fresh(xs: list<int>) -> list<int> { return [len(xs)] }\nfn dup(p) { return [p, p] }\n"
	if err := os.WriteFile(filepath.Join(dir, "util.vt"), []byte(util), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(body string) string {
		t.Helper()
		path := filepath.Join(dir, "main.vt")
		src := "import \"util.vt\"\nfn main() {\n" + body + "\n}\nmain()\n"
		prog, err := ParseSource(src, path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(CheckProgram(prog, path), "\n")
	}
	for _, tc := range []struct{ name, body, want string }{
		{"callee_modifies", "let mut xs = [1]\nutil.grow(xs)\nprint(xs)", "passed by value to 'grow'"},
		{"callee_returns_argument", "let mut ys = [1]\nlet mut zs = util.same(ys)\nzs.push(2)\nprint(ys)", cfx3Shared},
		{"untyped_dup_of_mut_ref", "let mut x = 1\nlet r = &mut x\nlet two = util.dup(r)", "in this call to 'dup': use of moved value 'p'"},
		{"ok_fresh_result", "let mut a = [1]\nlet mut b = util.fresh(a)\nb.push(1)\nprint(a, b)", ""},
	} {
		got := check(tc.body)
		if tc.want == "" && got != "" {
			t.Errorf("%s: expected to be accepted, got:\n%s", tc.name, got)
		}
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: expected an error containing %q, got:\n%s", tc.name, tc.want, got)
		}
	}
}

// ---- item 4: precision ----

func TestCfx3Precision(t *testing.T) {
	cfxRun(t, []cfxCase{
		// the result of a function without a declared return type that
		// returns a plain value does not borrow from its `&mut` argument
		{"ok_untyped_return_no_borrow", "fn bump(r: &mut int) {\n    *r += 1\n    return 5\n}\nfn main() {\n    let mut x = 1\n    let a = &mut x\n    let n = bump(a)\n    *a = 2\n    print(n, *a)\n}\nmain()\n", ""},
		{"untyped_return_of_the_ref_still_borrows", "fn pass(r: &mut int) -> &mut int { return r }\nfn main() {\n    let mut x = 1\n    let a = &mut x\n    let b = pass(a)\n    *a = 2\n    *b = 3\n}\nmain()\n", "borrowed"},
		// two different `&mut` fields of one struct are two references
		{"ok_two_distinct_fields", "struct S { a: &mut int, b: &mut int }\nfn f(p: &mut int, q: &mut int) {\n    *p += 1\n    *q += 1\n}\nfn main() {\n    let mut x = 1\n    let mut y = 2\n    let s = S(a: &mut x, b: &mut y)\n    f(s.a, s.b)\n}\nmain()\n", ""},
		{"same_field_twice", "struct S { a: &mut int, b: &mut int }\nfn f(p: &mut int, q: &mut int) {\n    *p += 1\n    *q += 1\n}\nfn main() {\n    let mut x = 1\n    let mut y = 2\n    let s = S(a: &mut x, b: &mut y)\n    f(s.a, s.a)\n}\nmain()\n", "more than once at a time"},
		{"same_element_twice", "fn f(p: &mut int, q: &mut int) {\n    *p += 1\n    *q += 1\n}\nfn main() {\n    let mut x = 1\n    let rs = [&mut x]\n    f(rs[0], rs[0])\n}\nmain()\n", "more than once at a time"},
		// a local alias of a parameter that does not escape does not keep it
		{"ok_local_alias_not_kept", "fn g(p: &mut int) {\n    let q = p\n    *q += 1\n}\nfn main() {\n    let mut x = 1\n    let a = &mut x\n    g(a)\n    *a = 5\n    print(*a)\n}\nmain()\n", ""},
		{"local_alias_stored_is_kept", "fn g(p: &mut int, out: &mut list<&mut int>) {\n    let q = p\n    out.push(q)\n}\nfn main() {\n    let mut x = 1\n    let mut out: list<&mut int> = []\n    let a = &mut x\n    g(a, &mut out)\n    *a = 5\n}\nmain()\n", "moved"},
	})
}
