// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// Regression tests for Stage 1 (NLL, disjoint field borrows, spawn, channel
// cross-function moves, runtime-selected function values), Stage 2 (remaining
// static type holes), and Stage 3.1 (deterministic sorted map iteration).

func TestCheckerFix4NLLAndDisjointFieldBorrows(t *testing.T) {
	cases := []cfxCase{
		// NLL: borrow ends after last use so later mutation succeeds.
		{
			"nll_early_release",
			`fn main() {
    let mut x = 1
    let r = &x
    print(*r)
    x = 2
    print(x)
}
main()
`,
			"",
		},
		// Conflicting live borrow must still be rejected.
		{
			"nll_live_borrow_conflict",
			`fn main() {
    let mut x = 1
    let r = &x
    x = 2
    print(*r)
}
main()
`,
			"borrowed",
		},
		// Unused borrow before mutation is still rejected (no dead-borrow escape hatch).
		{
			"nll_unused_borrow_rejected",
			`fn main() {
    let mut x = 1
    let r = &x
    x = 2
}
main()
`,
			"borrowed",
		},
		// Disjoint field borrows: &mut p.x and &mut p.y simultaneously are allowed.
		{
			"disjoint_mut_fields_allowed",
			`struct Pair { x: int, y: int }
fn bump_two(a: &mut int, b: &mut int) {
    *a += 10
    *b += 20
}
fn main() {
    let mut p = Pair(x: 1, y: 2)
    bump_two(&mut p.x, &mut p.y)
    let rx = &mut p.x
    let ry = &mut p.y
    *rx += 1
    *ry += 1
    print(p.x, p.y)
}
main()
`,
			"",
		},
		// Overlapping field borrows (&mut p.x and &p.x, or two &mut p.x) are rejected.
		{
			"overlapping_mut_and_shared_field_rejected",
			`struct Pair { x: int, y: int }
fn main() {
    let mut p = Pair(x: 1, y: 2)
    let rx = &mut p.x
    let rx2 = &p.x
    print(*rx, *rx2)
}
main()
`,
			"borrowed",
		},
		{
			"overlapping_two_mut_fields_rejected",
			`struct Pair { x: int, y: int }
fn bump_two(a: &mut int, b: &mut int) { *a += 1; *b += 1 }
fn main() {
    let mut p = Pair(x: 1, y: 2)
    bump_two(&mut p.x, &mut p.x)
}
main()
`,
			"more than once",
		},
	}
	cfxRun(t, cases)
}

func TestCheckerFix4SpawnChannelAndRuntimeFn(t *testing.T) {
	cases := []cfxCase{
		// spawn direct outer mutation rejected
		{
			"spawn_direct_outer_mutation",
			`fn main() {
    let mut xs = [1, 2]
    let f = spawn {
        xs.push(3)
    }
    f.join()
}
main()
`,
			"inside spawn",
		},
		// spawn helper mutating outer variable rejected
		{
			"spawn_helper_outer_mutation",
			`fn main() {
    let mut n = 0
    fn bump() { n += 1 }
    let f = spawn {
        bump()
    }
    f.join()
}
main()
`,
			"inside spawn",
		},
		// spawn capturing reference rejected
		{
			"spawn_ref_capture",
			`fn main() {
    let x = 10
    let r = &x
    let f = spawn {
        print(*r)
    }
    f.join()
}
main()
`,
			"cannot capture reference",
		},
		// spawn moving a drop type and using after spawn rejected
		{
			"spawn_move_drop_used_after",
			`struct Guard { id: int }
impl Guard { fn drop(self) { print(self.id) } }
fn main() {
    let g = Guard(id: 7)
    let f = spawn {
        print(g.id)
    }
    print(g.id)
    f.join()
}
main()
`,
			"moved",
		},
		// spawn capturing aggregate and mutating afterwards rejected
		{
			"spawn_capture_then_outer_mutates",
			`fn main() {
    let mut xs = [1, 2]
    let f = spawn {
        print(len(xs))
    }
    xs.push(3)
    f.join()
}
main()
`,
			"spawn",
		},
		// safe spawn using copy(xs) and channels accepted
		{
			"spawn_safe_copy_and_channel",
			`fn main() {
    let ch = chan[int](1)
    let xs = [1, 2, 3]
    let xc = copy(xs)
    let f = spawn {
        ch <- len(xc)
    }
    print(<-ch)
    f.join()
    print(xs)
}
main()
`,
			"",
		},
		// cross-function channel send then caller mutates sent value rejected
		{
			"channel_cross_fn_send_then_mutate",
			`fn forward(c: chan<list<int>>, v: list<int>) {
    c <- v
}
fn main() {
    let ch = chan[list<int>](1)
    let mut xs = [1, 2]
    forward(ch, xs)
    xs.push(3)
}
main()
`,
			"sent over a channel",
		},
		// runtime-chosen function value conservatively checks potentially-mutating branches
		{
			"runtime_fn_value_mutator_rejected",
			`fn mutate_xs(xs: list<int>) { xs.push(9) }
fn read_xs(xs: list<int>) -> int { return len(xs) }
fn pick(flag: bool) {
    let mut a = [1, 2]
    let f = if flag { mutate_xs } else { read_xs }
    f(a)
    print(a)
}
pick(true)
`,
			"modif",
		},
	}
	cfxRun(t, cases)
}

func TestCheckerFix4TypeHoles(t *testing.T) {
	cases := []cfxCase{
		// Mismatched if branches rejected
		{
			"if_branch_mismatch",
			`let x = if true { 1 } else { "hello" }
print(x)
`,
			"if branch",
		},
		// T vs none widens cleanly to T?
		{
			"if_t_or_none_ok",
			`fn f(c: bool) -> int? {
    let x = if c { 42 } else { none }
    return x
}
print(f(true))
`,
			"",
		},
		// Field access on T? without ?. rejected
		{
			"option_field_without_optchain",
			`struct P { x: int }
fn f(p: P?) -> int { return p.x }
`,
			"option",
		},
		// ?. on T? accepted
		{
			"option_field_with_optchain",
			`struct P { x: int }
fn f(p: P?) -> int? { return p?.x }
print(f(some(P(x: 7))))
`,
			"",
		},
		// Unknown builtin method rejected (with suggestion for typo)
		{
			"unknown_builtin_method_string",
			`print("hi".uppper())
`,
			"has no method",
		},
		{
			"unknown_builtin_method_list",
			`let xs = [1, 2]
print(xs.nonexistent())
`,
			"has no method",
		},
		// Generic struct fields & type arg mismatch
		{
			"generic_struct_field_typed",
			`struct Box<T> { val: T }
let b = Box(val: 42)
let n: int = b.val
print(n)
`,
			"",
		},
		{
			"generic_struct_field_mismatch",
			`struct Box<T> { val: T }
let b = Box(val: 42)
let s: string = b.val
print(s)
`,
			"type",
		},
		// Non-exhaustive int/float/string match rejected without catch-all
		{
			"non_exhaustive_int_match",
			`fn f(n: int) -> string {
    return match n {
        1 => "one",
        2 => "two",
    }
}
`,
			"non-exhaustive",
		},
		{
			"non_exhaustive_float_match",
			`fn f(x: float) -> int {
    return match x {
        1.0 => 1,
    }
}
`,
			"non-exhaustive",
		},
		{
			"non_exhaustive_string_match",
			`fn f(s: string) -> int {
    return match s {
        "a" => 1,
    }
}
`,
			"non-exhaustive",
		},
		{
			"exhaustive_primitive_matches_with_wildcard",
			`fn f(n: int, s: string) -> int {
    let a = match n { 1 => 10, _ => 0 }
    let b = match s { "ok" => 1, _ => 2 }
    return a + b
}
print(f(1, "no"))
`,
			"",
		},
		// Callback parameter inference
		{
			"callback_param_inference",
			`struct Item { val: int }
let nums = [1, 2, 3].map(fn(x) => x + 1)
let items = [Item(val: 5), Item(val: 15)]
let big = items.filter(fn(it) => it.val > 10)
print(nums, len(big))
`,
			"",
		},
	}
	cfxRun(t, cases)

	// Verify typo suggestion is included for close method name
	errs := cfxCheck(t, "typo", `print("hi".uppper())`)
	joined := strings.Join(errs, "\n")
	if !strings.Contains(joined, "upper") {
		t.Fatalf("expected suggestion 'upper' in diagnostic, got: %s", joined)
	}
}

func TestSortedMapIterationAllBackends(t *testing.T) {
	src := `
let m = {"zebra": 4, "apple": 1, "mango": 3, "banana": 2}
for k in m {
    print(k, m[k] ?? 0)
}
`
	want := "apple 1\nbanana 2\nmango 3\nzebra 4\n"
	assertAllFourBackends(t, src, want)
}
