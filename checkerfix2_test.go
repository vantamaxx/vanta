// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the second round of checker soundness fixes:
//   1. `let` is deeply immutable,
//   2. `par for` bodies cannot mutate shared state,
//   3. `&mut T` is move-only (with implicit reborrow for calls),
//   4. hidden moves (out of elements/fields/`*r`, out of closures) and user
//      methods that mutate `self`.
// The case tables use cfxRun from checkerfix_test.go: want == "" means the
// program must be accepted.

const cfx2Types = `struct In { y: int }
struct P { x: int, inner: In }
struct W { xs: list<int> }
fn inc(r: &mut int) { *r += 1 }
fn fill(r: &mut list<int>) { r.push(1) }
fn grow(l: list<int>) { l.push(4) }
`

const cfx2Drop = `struct F { name: string }
impl F {
    fn drop(self) { print("drop", self.name) }
    fn show(self) { print(self.name) }
}
struct Wrap { f: F }
fn eat(f: F) { print("eat") }
fn peek(f: &F) { print(f.name) }
fn mk() -> F { return F(name: "x") }
`

const cfx2Counter = `struct C { n: int, xs: list<int> }
impl C {
    fn bump(self) { self.n += 1 }
    fn add(self, v: int) { self.xs.push(v) }
    fn bump_twice(self) { self.bump() self.bump() }
    fn via_ref(self) { let r = &mut self.n; *r += 1 }
    fn get(self) -> int { return self.n }
    fn total(self) -> int { let mut t = 0 for x in self.xs { t += x } return t }
}
`

const cfx2Refs = `fn g(p: &mut int) { *p += 1 }
fn two(a: &mut int, b: &mut int) { *a = 1; *b = 2 }
fn id(p: &mut int) -> &mut int { return p }
struct S { r: &mut int }
`

// ---- 1: deep immutability of `let` ----

func TestCfx2DeepLetRejects(t *testing.T) {
	const want = "cannot mutate '"
	cfxRun(t, []cfxCase{
		{"index_assign", "let xs = [1, 2, 3]\nxs[0] = 9\n", "cannot mutate 'xs': it is not declared `mut`"},
		{"hint", "let xs = [1, 2, 3]\nxs[0] = 9\n", "declare it with 'let mut xs'"},
		{"push", "let xs = [1, 2, 3]\nxs.push(4)\n", want},
		{"pop", "let xs = [1, 2, 3]\nlet v = xs.pop()\n", want},
		{"insert_clear", "let xs = [1, 2, 3]\nxs.clear()\n", want},
		{"compound_index", "let xs = [1, 2, 3]\nxs[1] += 2\n", want},
		{"map_assign", "let m = {\"a\": 1}\nm[\"b\"] = 2\n", "cannot mutate 'm'"},
		{"map_delete", "let m = {\"a\": 1}\nm.delete(\"a\")\n", "cannot mutate 'm'"},
		{"field_assign", cfx2Types + "let p = P(x: 1, inner: In(y: 2))\np.x = 2\n", "cannot mutate 'p'"},
		{"nested_field_assign", cfx2Types + "let p = P(x: 1, inner: In(y: 2))\np.inner.y = 3\n", "cannot mutate 'p'"},
		{"compound_field", cfx2Types + "let p = P(x: 1, inner: In(y: 2))\np.x += 1\n", "cannot mutate 'p'"},
		{"mut_borrow_of_field", cfx2Types + "let p = P(x: 1, inner: In(y: 2))\ninc(&mut p.x)\n", "cannot mutate 'p'"},
		{"mut_borrow_of_list_field", cfx2Types + "let w = W(xs: [])\nfill(&mut w.xs)\n", "cannot mutate 'w'"},
		{"method_on_field", cfx2Types + "let w = W(xs: [])\nw.xs.push(1)\n", "cannot mutate 'w'"},
		{"element_field", cfx2Types + "let ps = [P(x: 1, inner: In(y: 2))]\nps[0].x = 5\n", "cannot mutate 'ps'"},
		{"in_function", "fn f() {\n    let xs = [1]\n    xs.push(2)\n}\nf()\n", "cannot mutate 'xs'"},
		{"shared_ref_param_stays_readonly", "fn f(l: &list<int>) { l.push(1) }\n", "immutable reference"},
		{"const", "const N = [1, 2]\nN.push(3)\n", "cannot mutate 'N': it is declared `const`"},
		{"loop_variable", "let mut grid = [[1], [2]]\nfor row in grid { row.push(0) }\n", "cannot mutate 'row'"},
		{"pattern_binding", "let mut o = some([1])\nmatch o { some(v) => v.push(2), none => print(0) }\n", "cannot mutate 'v'"},
		{"user_method_mutating_self", cfx2Counter + "let c = C(n: 0, xs: [])\nc.bump()\n", "cannot mutate 'c'"},
	})
}

func TestCfx2DeepLetAccepts(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"let_mut_list", "let mut xs = [1, 2, 3]\nxs[0] = 9\nxs.push(4)\nxs[1] += 2\nprint(xs)\n", ""},
		{"let_mut_struct", cfx2Types + "let mut p = P(x: 1, inner: In(y: 2))\np.x = 2\np.inner.y = 3\ninc(&mut p.x)\nprint(p.x)\n", ""},
		{"let_mut_nested", cfx2Types + "let mut w = W(xs: [])\nfill(&mut w.xs)\nw.xs.push(3)\nprint(w.xs)\n", ""},
		{"through_mut_ref_binding", "let mut x = 1\nlet r = &mut x\n*r = 5\n", ""},
		{"through_mut_ref_to_list", "let mut ys = [1]\nlet r = &mut ys\nr.push(3)\nr[0] = 7\n", ""},
		{"through_mut_ref_to_struct", cfx2Types + "let mut p = P(x: 1, inner: In(y: 2))\nlet r = &mut p\nr.x = 4\nr.inner.y = 5\n", ""},
		{"by_value_param_is_mutable", cfx2Types + "let xs = [1, 2, 3]\ngrow(xs)\n", ""},
		{"by_value_struct_param", cfx2Types + "fn reset(p: P) { p.x = 0 p.inner.y = 0 }\nlet p = P(x: 1, inner: In(y: 2))\nreset(p)\n", ""},
		{"mut_ref_param", "fn f(l: &mut list<int>) { l.push(1) l[0] = 2 }\nlet mut xs = [0]\nf(&mut xs)\n", ""},
		{"self_in_method", cfx2Counter + "let mut c = C(n: 0, xs: [])\nc.bump()\nc.add(2)\nprint(c.get())\n", ""},
		{"reading_is_fine", cfx2Types + "let xs = [1, 2, 3]\nlet p = P(x: 1, inner: In(y: 2))\nprint(xs[0], len(xs), xs.contains(2), p.x, p.inner.y)\nlet ys = xs.map(fn(v: int) -> int => v * 2)\nprint(ys)\n", ""},
		{"non_mutating_method_on_let", cfx2Counter + "let c = C(n: 0, xs: [1])\nprint(c.get(), c.total())\n", ""},
		{"rebind_needs_only_mut", "let mut n = 1\nn += 1\nn = 5\nprint(n)\n", ""},
		{"closure_mutating_mut_capture", "let mut xs = []\nlet add = fn(v: int) { xs.push(v) }\nadd(1)\nprint(xs)\n", ""},
	})
}

// ---- 2: `par for` and shared state ----

func TestCfx2ParForRejects(t *testing.T) {
	const shared = "is shared by every par for iteration"
	cfxRun(t, []cfxCase{
		{"compound_assign_outer", "let mut total = 0\npar for i in 0..100 { total += 1 }\nprint(total)\n", "'total' is shared by every par for iteration"},
		{"why_and_what_instead", "let mut total = 0\npar for i in 0..100 { total += 1 }\n", "write to out[i] instead, or combine results after the loop"},
		{"assign_outer", "let mut last = 0\npar for i in 0..100 { last = i }\n", shared},
		{"push_outer", "let mut out = []\npar for i in 0..100 { out.push(i) }\n", shared},
		{"mut_borrow_outer", "fn g(p: &mut int) { *p += 1 }\nlet mut total = 0\npar for i in 0..100 { g(&mut total) }\n", shared},
		{"through_outer_mut_ref", "let mut total = 0\nlet r = &mut total\npar for i in 0..100 { *r += 1 }\n", shared},
		{"fixed_slot", "let mut out = [0, 0]\npar for i in 0..2 { out[0] = i }\n", "only the slot indexed by exactly the loop variable"},
		{"computed_slot", "let mut out = [0, 0, 0, 0]\npar for i in 0..2 { out[i + 1] = i }\n", shared},
		{"map_slot", "let mut m = {0: 0}\npar for i in 0..2 { m[i] = i }\n", shared},
		{"field_of_outer", "struct P { x: int }\nlet mut p = P(x: 0)\npar for i in 0..2 { p.x = i }\n", shared},
		{"not_a_range", "let mut out = [0, 0]\npar for i in [0, 0] { out[i] = 1 }\n", "the loop must iterate a range"},
		{"wrong_row_width", "let w = 3\nlet mut grid = [0, 0, 0, 0, 0, 0]\npar for i in 0..2 { for j in 0..w { grid[i * 2 + j] = 1 } }\n", shared},
		{"mutable_row_width", "let mut w = 3\nlet mut grid = [0, 0, 0, 0, 0, 0]\npar for i in 0..2 { for j in 0..w { grid[i * w + j] = 1 } }\n", shared},
		{"user_method_on_outer", cfx2Counter + "let mut c = C(n: 0, xs: [])\npar for i in 0..8 { c.bump() }\n", shared},
		{"closure_mutating_capture", "let mut total = 0\nlet bump = fn() { total += 1 }\npar for i in 0..8 { bump() }\n", "cannot use 'bump' inside par for"},
		{"fn_mutating_global", "let mut total = 0\nfn bump() { total += 1 }\npar for i in 0..8 { bump() }\n", "cannot use 'bump' inside par for"},
		{"fn_mutating_global_transitively", "let mut total = 0\nfn run() { bump() }\nfn bump() { total += 1 }\npar for i in 0..8 { run() }\n", "cannot use 'run' inside par for"},
		{"callee_mutates_argument", "fn add(l: list<int>, v: int) { l.push(v) }\nlet mut out = []\npar for i in 0..8 { add(out, i) }\n", "cannot pass 'out' to 'add'"},
		{"nested_closure_in_body", "let mut total = 0\npar for i in 0..8 {\n    let f = fn() { total += 1 }\n    f()\n}\n", shared},
		{"inside_function", "fn work(n: int) -> int {\n    let mut total = 0\n    par for i in 0..n { total += i }\n    return total\n}\nprint(work(10))\n", shared},
	})
}

func TestCfx2ParForAccepts(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"slot_assign", "let mut out = [0, 0, 0, 0]\npar for i in 0..4 { out[i] = i * i }\nprint(out)\n", ""},
		{"slot_compound_assign", "let mut out = [0, 0, 0, 0]\npar for i in 0..4 { out[i] += i }\nprint(out)\n", ""},
		{"typed_array_slot", "import \"array\"\nlet mut out = array.i64([])\nfor _ in 0..8 { out.push(0) }\npar for i in 0..8 { out[i] = out[i] + i }\nprint(out.sum())\n", ""},
		{"reads_of_outer", "let xs = [1, 2, 3, 4]\nlet k = 10\nlet mut out = [0, 0, 0, 0]\npar for i in 0..4 { out[i] = xs[i] * k + len(xs) }\nprint(out)\n", ""},
		{"locals_are_private", "let mut out = [0, 0, 0, 0]\npar for i in 0..4 {\n    let mut acc = 0\n    let mut tmp = []\n    for j in 0..i { acc += j tmp.push(j) }\n    out[i] = acc + len(tmp)\n}\nprint(out)\n", ""},
		{"pure_function_call", "fn sq(n: int) -> int { let mut r = n r *= n return r }\nlet mut out = [0, 0, 0]\npar for i in 0..3 { out[i] = sq(i) }\nprint(out)\n", ""},
		{"row_major_grid", "let w = 3\nlet h = 2\nlet mut grid = [0, 0, 0, 0, 0, 0]\npar for py in 0..h {\n    for px in 0..w { grid[py * w + px] = py + px }\n}\nprint(grid)\n", ""},
		{"param_arrays", "fn fill(n: int, ax: list<int>, ay: list<int>) {\n    par for i in 0..n {\n        ax[i] = i\n        ay[i] = i * 2\n    }\n}\nlet mut a = [0, 0]\nlet mut b = [0, 0]\nfill(2, a, b)\n", ""},
		{"local_closure", "let mut out = [0, 0, 0]\npar for i in 0..3 {\n    let mut n = 0\n    let add = fn(v: int) { n += v }\n    add(i)\n    out[i] = n\n}\n", ""},
		{"sequential_for_unaffected", "let mut total = 0\nlet mut out = []\nfor i in 0..10 { total += i out.push(i) }\nprint(total, out)\n", ""},
	})
}

// ---- 3: `&mut T` is move-only ----

func TestCfx2MutRefMoveRejects(t *testing.T) {
	const moved = "use of moved value 'a'"
	cfxRun(t, []cfxCase{
		{"let_copy", "let mut x = 0\nlet a = &mut x\nlet b = a\n*a = 1\n*b = 2\n", moved},
		{"assign_copy", "let mut x = 0\nlet mut y = 0\nlet a = &mut x\nlet mut b = &mut y\nb = a\n*a = 1\n", moved},
		{"push_copy", "let mut x = 0\nlet a = &mut x\nlet mut rs = []\nrs.push(a)\n*a = 1\n", moved},
		{"list_literal_copy", "let mut x = 0\nlet a = &mut x\nlet rs = [a]\n*a = 1\n", moved},
		{"list_literal_twice", "let mut x = 0\nlet a = &mut x\nlet rs = [a, a]\n", moved},
		{"struct_field_copy", cfx2Refs + "let mut x = 0\nlet a = &mut x\nlet s = S(r: a)\n*a = 1\n", moved},
		{"option_copy", "let mut x = 0\nlet a = &mut x\nlet o = some(a)\n*a = 1\n", moved},
		{"if_value_copy", "let mut x = 0\nlet a = &mut x\nlet b = if true { a } else { a }\n*a = 1\n", moved},
		{"move_in_loop", "let mut x = 0\nlet a = &mut x\nlet mut rs = []\nfor i in 0..2 { rs.push(a) }\n", "moved in previous iteration"},
		{"index_read", "let mut x = 0\nlet rs = [&mut x]\nlet a = rs[0]\nlet b = rs[0]\n", "cannot move a `&mut` out of 'rs[0]'; borrow it in place"},
		{"field_read", cfx2Refs + "let mut x = 0\nlet s = S(r: &mut x)\nlet a = s.r\n", "cannot move a `&mut` out of 's.r'"},
		{"index_into_list_literal", "let mut x = 0\nlet rs = [&mut x]\nlet both = [rs[0], rs[0]]\n", "cannot move a `&mut` out of 'rs[0]'"},
		{"method_read", "let mut x = 0\nlet rs = [&mut x]\nlet a = rs.first()\n", "cannot move a `&mut` out of 'rs'"},
		{"slice_read", "let mut x = 0\nlet rs = [&mut x]\nlet part = rs[0:1]\n", "cannot move a `&mut` out of"},
		{"loop_variable_escape", "let mut x = 0\nlet rs = [&mut x]\nlet mut keep = []\nfor r in rs { keep.push(r) }\n", "cannot move a `&mut` out of loop variable 'r'"},
		{"container_copy", "let mut x = 0\nlet rs = [&mut x]\nlet rs2 = rs\n*rs[0] = 1\n", "use of moved value 'rs'"},
		{"struct_copy", cfx2Refs + "let mut x = 0\nlet s = S(r: &mut x)\nlet s2 = s\n*s.r = 1\n", "use of moved value 's'"},
		{"same_ref_twice_in_call", cfx2Refs + "let mut x = 0\nlet a = &mut x\ntwo(a, a)\n", "cannot borrow 'a' as mutable more than once"},
		{"same_element_twice_in_call", cfx2Refs + "let mut x = 0\nlet rs = [&mut x]\ntwo(rs[0], rs[0])\n", "cannot borrow 'rs' as mutable more than once"},
		{"ref_and_reborrow_in_call", cfx2Refs + "let mut x = 0\nlet a = &mut x\ntwo(a, &mut *a)\n", "more than once"},
		{"returned_alias_keeps_borrow", cfx2Refs + "let mut x = 0\nlet a = &mut x\nlet b = id(a)\n*a = 1\n*b = 2\n", "cannot use 'a' because it is mutably borrowed"},
		{"push_borrow_in_loop", "let mut x = 0\nlet mut rs = []\nfor i in 0..3 { rs.push(&mut x) }\n", "cannot borrow 'x' as mutable more than once at a time"},
		{"push_borrow_in_while", "let mut x = 0\nlet mut rs = []\nlet mut i = 0\nwhile i < 3 { rs.push(&mut x) i += 1 }\n", "previous iteration of the loop"},
		{"closure_holds_the_ref", "let mut x = 0\nlet a = &mut x\nlet f = fn() { *a += 1 }\n*a = 2\nf()\n", "cannot use 'a' because it is mutably borrowed"},
		{"param_copy", "fn f(p: &mut int) {\n    let q = p\n    *p = 1\n    *q = 2\n}\n", "use of moved value 'p'"},
		{"callee_keeps_the_ref", "fn keep(rs: &mut list<&mut int>, p: &mut int) { rs.push(p) }\nlet mut x = 0\nlet mut rs = []\nlet a = &mut x\nkeep(&mut rs, a)\nkeep(&mut rs, a)\n", "use of moved value 'a'"},
		{"callee_keeps_transitively", "struct B { r: &mut int }\nfn wrap(p: &mut int) -> B { return B(r: p) }\nfn wrap2(p: &mut int) -> B { return wrap(p) }\nlet mut x = 0\nlet a = &mut x\nlet b1 = wrap2(a)\n*a = 1\n", "use of moved value 'a'"},
	})
}

func TestCfx2MutRefMoveAccepts(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"reborrow_in_calls", cfx2Refs + "fn f(p: &mut int) { g(p); g(p); *p = 3 }\nlet mut x = 0\nf(&mut x)\n", ""},
		{"reborrow_local_ref", cfx2Refs + "let mut x = 0\nlet a = &mut x\ng(a)\ng(a)\n*a = 5\n", ""},
		{"move_once", cfx2Refs + "let mut x = 0\nlet a = &mut x\nlet b = a\n*b = 2\ng(b)\n", ""},
		{"move_into_container_once", "let mut x = 0\nlet a = &mut x\nlet mut rs = []\nrs.push(a)\n*rs[0] = 1\n", ""},
		{"use_in_place", cfx2Refs + "let mut x = 0\nlet mut ys = [1]\nlet rs = [&mut x]\n*rs[0] = 1\n*rs[0] += 2\ng(rs[0])\ng(rs[0])\nlet ls = [&mut ys]\nls[0].push(1)\n", ""},
		{"field_in_place", cfx2Refs + "let mut x = 0\nlet s = S(r: &mut x)\n*s.r = 6\ng(s.r)\ng(s.r)\n", ""},
		{"iterate_in_place", cfx2Refs + "let mut x = 0\nlet mut y = 0\nlet rs = [&mut x, &mut y]\nfor r in rs { *r += 1; g(r) }\n", ""},
		{"pop_transfers", cfx2Refs + "let mut x = 0\nlet mut rs = [&mut x]\nlet a = rs.pop()\n", ""},
		{"distinct_refs_in_call", cfx2Refs + "let mut x = 0\nlet mut y = 0\nlet a = &mut x\nlet b = &mut y\ntwo(a, b)\ntwo(b, a)\n", ""},
		{"return_moves", cfx2Refs + "fn pass(p: &mut int) -> &mut int { *p += 1 return p }\n", ""},
		{"shared_refs_stay_copyable", "fn rd(p: &int) -> int { return *p }\nlet x = 1\nlet a = &x\nlet b = a\nlet c = a\nprint(rd(a), rd(b), rd(c), *a)\nlet rs = [a, a, b]\nprint(len(rs))\n", ""},
		{"reassign_after_move", "let mut x = 0\nlet mut y = 0\nlet mut a = &mut x\nlet b = a\na = &mut y\n*a = 1\n*b = 2\n", ""},
		{"mut_ref_method_receiver", "fn f(l: &mut list<int>) { l.push(1) l.push(2) print(len(l)) }\nlet mut xs = []\nf(&mut xs)\n", ""},
		{"closure_then_scope_ends", "let mut x = 0\nlet a = &mut x\nif true {\n    let f = fn() { *a += 1 }\n    f()\n    f()\n}\n*a = 2\n", ""},
		{"callee_keeps_once", "fn keep(rs: &mut list<&mut int>, p: &mut int) { rs.push(p) }\nlet mut x = 0\nlet mut rs = []\nlet a = &mut x\nkeep(&mut rs, a)\n*rs[0] = 1\n", ""},
		{"push_distinct_borrows_in_loop", "let mut cells = [[0], [0]]\nfor i in 0..2 {\n    let r = &mut cells[i]\n    r.push(i)\n}\n", ""},
	})
}

// ---- 4a: moving a droppable value out of a place the checker cannot track ----

func TestCfx2MoveOutOfPlaceRejects(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"list_element", cfx2Drop + "let l = [mk()]\neat(l[0])\neat(l[0])\n", "cannot move out of 'l[0]'"},
		{"list_element_let", cfx2Drop + "let l = [mk()]\nlet f = l[0]\n", "cannot move out of 'l[0]'"},
		{"suggests_borrow_or_pop", cfx2Drop + "let l = [mk()]\neat(l[0])\n", "borrow it (`&l[0]`) or take it out first (`.pop()`"},
		{"map_element", cfx2Drop + "let m = {\"k\": mk()}\neat(m[\"k\"])\n", "cannot move out of"},
		{"struct_field", cfx2Drop + "let w = Wrap(f: mk())\neat(w.f)\n", "cannot move out of 'w.f'"},
		{"field_in_return", cfx2Drop + "fn take(w: Wrap) -> F { return w.f }\n", "cannot move out of 'w.f'"},
		{"tuple_element", cfx2Drop + "let t = (mk(), 1)\neat(t.0)\n", "cannot move out of 't.0'"},
		{"through_deref", cfx2Drop + "fn steal(r: &F) { eat(*r) }\n", "cannot move out of '*r'"},
		{"nested_drop_field", cfx2Drop + "struct Outer { w: Wrap }\nfn eatw(w: Wrap) { print(1) }\nlet o = Outer(w: Wrap(f: mk()))\neatw(o.w)\n", "cannot move out of 'o.w'"},
		{"builtin_accessor", cfx2Drop + "let l = [mk()]\neat(l.first())\n", "cannot move out of 'l' with '.first()'"},
		{"loop_variable", cfx2Drop + "let l = [mk()]\nfor f in l { eat(f) }\n", "out of loop variable 'f'"},
		{"pattern_on_element", cfx2Drop + "let l = [mk()]\nmatch l[0] { v => eat(v) }\n", "out of pattern binding 'v'"},
		{"option_unwrapped_twice", cfx2Drop + "let o = some(mk())\neat(o.unwrap())\neat(o.unwrap())\n", "use of moved value 'o'"},
		{"tuple_destructured_twice", cfx2Drop + "let t = (mk(), 1)\nlet (a, n) = t\nlet (b, m) = t\n", "use of moved value 't'"},
		{"option_matched_twice", cfx2Drop + "let o = some(mk())\nmatch o { some(v) => eat(v), none => print(0) }\nmatch o { some(v) => eat(v), none => print(0) }\n", "use of moved value 'o'"},
	})
}

func TestCfx2MoveOutOfPlaceAccepts(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"move_variable_once", cfx2Drop + "let f = mk()\neat(f)\n", ""},
		{"move_call_result", cfx2Drop + "eat(mk())\neat(F(name: \"y\"))\n", ""},
		{"borrow_element", cfx2Drop + "let l = [mk()]\npeek(&l[0])\npeek(&l[0])\nprint(l[0].name)\nl[0].show()\n", ""},
		{"borrow_field", cfx2Drop + "let w = Wrap(f: mk())\npeek(&w.f)\nprint(w.f.name)\nw.f.show()\n", ""},
		{"pop_transfers", cfx2Drop + "let mut l = [mk(), mk()]\neat(l.pop())\neat(l.pop())\n", ""},
		{"iterate_in_place", cfx2Drop + "let l = [mk(), mk()]\nfor f in l { peek(&f) f.show() print(f.name) }\n", ""},
		{"match_consumes_owned_option", cfx2Drop + "let o = some(mk())\nmatch o { some(v) => eat(v), none => print(0) }\n", ""},
		{"match_consumes_temporary", cfx2Drop + "fn find() -> F? { return some(mk()) }\nmatch find() { some(v) => eat(v), none => print(0) }\n", ""},
		{"plain_values_unaffected", "struct P { x: int }\nstruct Q { p: P }\nfn use_p(p: P) { print(p.x) }\nlet l = [P(x: 1)]\nlet q = Q(p: P(x: 2))\nlet t = (P(x: 3), 1)\nuse_p(l[0])\nuse_p(l[0])\nuse_p(q.p)\nuse_p(q.p)\nuse_p(t.0)\nlet a = l[0]\nlet b = l[0]\nlet r = &q.p\nuse_p(*r)\n", ""},
		{"list_of_lists", cfx2Drop + "let grid = [[mk()], [mk()]]\nlet row = grid[0]\nprint(len(row), row[0].name)\n", ""},
		{"move_in_branches", cfx2Drop + "fn pick(c: bool) {\n    let f = mk()\n    if c { eat(f) } else { eat(f) }\n}\n", ""},
	})
}

// ---- 4b: closures and captured droppable values ----

func TestCfx2ClosureMoves(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"move_inside_closure", cfx2Drop + "let b = mk()\nlet f = fn() { eat(b) }\nf()\nf()\n", "cannot move captured variable 'b' out of a closure"},
		{"move_inside_nested_closure", cfx2Drop + "fn run() {\n    let b = mk()\n    let f = fn() { let g = fn() { eat(b) } g() }\n    f()\n}\n", "cannot move captured variable 'b'"},
		{"move_global_inside_function", cfx2Drop + "let b = mk()\nfn again() { eat(b) }\nagain()\nagain()\n", "cannot move captured variable 'b' out of a function"},
		{"move_while_captured", cfx2Drop + "let b = mk()\nlet f = fn() { print(b.name) }\neat(b)\nf()\n", "cannot move 'b' because it is borrowed"},
		{"move_while_borrowed", cfx2Drop + "let b = mk()\nlet r = &b\neat(b)\npeek(r)\n", "cannot move 'b' because it is borrowed"},
		// accepted
		{"closure_only_reads", cfx2Drop + "let b = mk()\nlet f = fn() { print(b.name) peek(&b) b.show() }\nf()\nf()\n", ""},
		{"closure_moves_its_own_value", cfx2Drop + "let f = fn() { let b = mk() eat(b) }\nf()\nf()\n", ""},
		{"closure_moves_its_parameter", cfx2Drop + "let f = fn(b: F) { eat(b) }\nf(mk())\nf(mk())\n", ""},
		{"move_after_closure_scope", cfx2Drop + "let b = mk()\nif true {\n    let f = fn() { print(b.name) }\n    f()\n}\neat(b)\n", ""},
		{"capture_plain_values", "let n = 3\nlet xs = [1, 2]\nlet f = fn() -> int { return n + len(xs) }\nprint(f(), f(), n, xs)\n", ""},
	})
}

// ---- 4c: user methods that mutate `self` ----

func TestCfx2SelfMutatingMethods(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"through_shared_ref", cfx2Counter + "fn f(c: &C) { c.bump() }\n", "cannot call mutating method 'bump' through immutable reference"},
		{"builtin_on_field", cfx2Counter + "fn f(c: &C) { c.add(1) }\n", "cannot call mutating method 'add' through immutable reference"},
		{"transitively", cfx2Counter + "fn f(c: &C) { c.bump_twice() }\n", "cannot call mutating method 'bump_twice' through immutable reference"},
		{"mut_borrow_of_field", cfx2Counter + "fn f(c: &C) { c.via_ref() }\n", "cannot call mutating method 'via_ref' through immutable reference"},
		{"on_immutable_let", cfx2Counter + "let c = C(n: 0, xs: [])\nc.bump()\n", "cannot mutate 'c': it is not declared `mut`"},
		{"on_immutable_let_transitively", cfx2Counter + "let c = C(n: 0, xs: [])\nc.bump_twice()\n", "cannot mutate 'c'"},
		{"on_element_of_immutable_let", cfx2Counter + "let cs = [C(n: 0, xs: [])]\ncs[0].bump()\n", "cannot mutate 'cs'"},
		{"while_borrowed", cfx2Counter + "let mut c = C(n: 0, xs: [])\nlet r = &c\nc.bump()\nprint(r.get())\n", "because it is borrowed"},
		{"mutual_recursion", "struct T { n: int }\nimpl T {\n    fn a(self, k: int) { if k > 0 { self.b(k - 1) } }\n    fn b(self, k: int) { self.n += 1 self.a(k) }\n}\nfn f(t: &T) { t.a(3) }\n", "cannot call mutating method 'a' through immutable reference"},
		{"helper_function_mutates_self", "struct T { xs: list<int> }\nfn fill(t: T) { t.xs.push(1) }\nimpl T { fn go(self) { fill(self) } }\nfn f(t: &T) { t.go() }\n", "cannot call mutating method 'go' through immutable reference"},
		// accepted
		{"read_only_through_shared_ref", cfx2Counter + "fn f(c: &C) -> int { return c.get() + c.total() }\nlet c = C(n: 1, xs: [2])\nprint(f(&c))\n", ""},
		{"through_mut_ref", cfx2Counter + "fn f(c: &mut C) { c.bump() c.add(1) c.bump_twice() }\nlet mut c = C(n: 0, xs: [])\nf(&mut c)\n", ""},
		{"on_let_mut", cfx2Counter + "let mut c = C(n: 0, xs: [])\nc.bump()\nc.add(1)\nc.via_ref()\nprint(c.get())\n", ""},
		{"by_value_param", cfx2Counter + "fn f(c: C) { c.bump() }\nlet c = C(n: 0, xs: [])\nf(c)\n", ""},
		{"drop_is_exempt", "struct R { n: int }\nimpl R { fn drop(self) { self.n = 0 } }\nfn f() { let r = R(n: 1) print(r.n) }\nf()\n", ""},
		{"local_mutation_is_not_self", "struct T { n: int }\nimpl T { fn twice(self) -> int { let mut v = self.n v *= 2 return v } }\nfn f(t: &T) -> int { return t.twice() }\nlet t = T(n: 2)\nprint(f(&t), t.twice())\n", ""},
	})
}

// ---- programs whose consequence under --opt was memory corruption, a data
// race or a repeated destructor run: the whole build pipeline now refuses them ----

func TestCfx2OptPipelineRejects(t *testing.T) {
	cases := []cfxCase{
		{"par_for_race", "let mut total = 0\npar for i in 0..100000 { total += 1 }\nprint(total)\n", "shared by every par for iteration"},
		{"two_live_mut_refs", "let mut x = 0\nlet a = &mut x\nlet b = a\n*a = 1\n*b = 2\nprint(*b)\n", "use of moved value 'a'"},
		{"mut_ref_copied_out_of_list", "let mut x = 0\nlet rs = [&mut x]\nlet a = rs[0]\nlet b = rs[0]\n*a = 1\n*b = 2\n", "cannot move a `&mut` out of"},
		{"double_drop_from_element", cfx2Drop + "let l = [mk()]\neat(l[0])\neat(l[0])\n", "cannot move out of 'l[0]'"},
		{"double_drop_through_deref", cfx2Drop + "fn steal(r: &F) { eat(*r) }\nlet f = mk()\nsteal(&f)\nsteal(&f)\n", "cannot move out of '*r'"},
		{"double_drop_from_closure", cfx2Drop + "let b = mk()\nlet f = fn() { eat(b) }\nf()\nf()\n", "cannot move captured variable 'b'"},
		{"mutation_through_shared_ref", cfx2Counter + "fn f(c: &C) { c.bump() }\nlet c = C(n: 0, xs: [])\nf(&c)\nprint(c.n)\n", "through immutable reference"},
		{"mutation_of_immutable_let", "let xs = [1, 2, 3]\nxs.push(4)\nprint(xs)\n", "cannot mutate 'xs'"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := compileOptBinary(tc.src, tc.name+".vt", filepath.Join(t.TempDir(), "prog"))
			if err == nil {
				t.Fatalf("expected the --opt build to be refused with %q, but it succeeded", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected the --opt build to be refused with %q, got: %v", tc.want, err)
			}
		})
	}
}

// The sound `par for` pattern still runs, with the same result, on the
// interpreter and the VM.
func TestCfx2ParForStillRuns(t *testing.T) {
	src := "let w = 4\nlet h = 3\nlet mut out = [0, 0, 0]\nlet mut grid = []\nfor _ in 0..(w * h) { grid.push(0) }\n" +
		"par for i in 0..h {\n    out[i] = i * i\n    for j in 0..w { grid[i * w + j] = i + j }\n}\n" +
		"let mut s = 0\nfor v in grid { s += v }\nprint(out, s)\n"
	if errs := cfxCheck(t, "par_ok", src); len(errs) > 0 {
		t.Fatalf("checker: %v", errs)
	}
	const want = "[0, 1, 4] 30"
	if out, err := runVMSrc(src, t.TempDir()); err != nil || strings.TrimSpace(out) != want {
		t.Fatalf("vm: got %q, err %v", out, err)
	}
	if out, err := runInterpSrc(src, t.TempDir()); err != nil || strings.TrimSpace(out) != want {
		t.Fatalf("interp: got %q, err %v", out, err)
	}
}
