// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// Tests for the checker/parser/lexer soundness fixes: nested generic closers,
// nested tuple indices, parser depth limit, struct construction arity,
// missing returns, borrow/escape analysis, move analysis, type holes and
// match exhaustiveness.

type cfxCase struct {
	name string
	src  string
	want string // substring of an expected diagnostic; "" = must be accepted
}

// cfxCheck parses and checks src, returning all diagnostics (parse errors included).
func cfxCheck(t *testing.T, name, src string) []string {
	t.Helper()
	prog, err := ParseSource(src, name+".vt")
	if err != nil {
		return []string{err.Error()}
	}
	return CheckProgram(prog, name+".vt")
}

func cfxRun(t *testing.T, cases []cfxCase) {
	t.Helper()
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			errs := cfxCheck(t, tc.name, tc.src)
			joined := strings.Join(errs, "\n")
			if tc.want == "" {
				if len(errs) > 0 {
					t.Fatalf("expected the program to be accepted, got:\n%s", joined)
				}
				return
			}
			if len(errs) == 0 {
				t.Fatalf("expected an error containing %q, got none", tc.want)
			}
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("expected an error containing %q, got:\n%s", tc.want, joined)
			}
		})
	}
}

const cfxDrop = "struct F { name: string }\nimpl F { fn drop(self) { print(\"drop\") } }\nfn eat(f: F) { print(\"eat\") }\n"

// ---- A: `>>` closing nested generic argument lists ----

func TestCfxNestedGenericClose(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"map_of_list", "let m: map<string, list<int>> = {\"a\": [1]}\nprint(m)\n", ""},
		{"triple", "let m: list<list<list<int>>> = [[[1]]]\nprint(m)\n", ""},
		{"close_then_assign", "let m: map<string, list<int>>= {\"a\": [1]}\nprint(m)\n", ""},
		{"single_close_then_assign", "let m: list<int>= [1]\nprint(m)\n", ""},
		{"fn_param", "fn f(m: map<string, list<int>>) -> list<list<int>> { return [m[\"a\"]] }\nprint(f({\"a\": [1]}))\n", ""},
		{"shift_still_works", "let a = 256 >> 2\nlet mut b = 256\nb >>= 2\nprint(a, b, 3 >= 2)\n", ""},
		{"unclosed", "let m: map<string, list<int> = {}\n", "expected '>'"},
	})
	out, err := runVMSrc("let m: map<string, list<int>> = {\"a\": [1, 2]}\nprint(m[\"a\"][1], 256 >> 2)\n", t.TempDir())
	if err != nil || strings.TrimSpace(out) != "2 64" {
		t.Fatalf("vm: got %q, err %v", out, err)
	}
}

// ---- B: nested tuple index lexing ----

func TestCfxNestedTupleIndex(t *testing.T) {
	toks, err := LexAll("n.0.1", "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []TokenKind
	for _, tk := range toks {
		kinds = append(kinds, tk.Kind)
	}
	want := []TokenKind{T_IDENT, T_DOT, T_INT, T_DOT, T_INT, T_EOF}
	if len(kinds) != len(want) {
		t.Fatalf("token kinds: got %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("token kinds: got %v, want %v", kinds, want)
		}
	}
	// floats are still floats where no member access precedes them
	toks, _ = LexAll("x = 0.1 + .5", "t.vt")
	if toks[2].Kind != T_FLOAT || toks[4].Kind != T_FLOAT {
		t.Fatalf("expected float literals, got %v and %v", toks[2], toks[4])
	}
	src := "let n = ((1, 2), (3, 4.5))\nlet l = [n]\nprint(n.0.1, n.1.0, n.1.1, l[0].1.0, 0.5 + .5)\n"
	if errs := cfxCheck(t, "nested_tuple", src); len(errs) > 0 {
		t.Fatalf("checker: %v", errs)
	}
	const want2 = "2 3 4.5 3 1"
	if out, err := runVMSrc(src, t.TempDir()); err != nil || strings.TrimSpace(out) != want2 {
		t.Fatalf("vm: got %q, err %v", out, err)
	}
	if out, err := runInterpSrc(src, t.TempDir()); err != nil || strings.TrimSpace(out) != want2 {
		t.Fatalf("interp: got %q, err %v", out, err)
	}
	cfxRun(t, []cfxCase{
		{"out_of_range", "let n = ((1, 2), 3)\nprint(n.0.5)\n", "out of range"},
	})
}

// ---- C: parser nesting-depth limit ----

func TestCfxParserDepthLimit(t *testing.T) {
	deep := func(open, body, close string, n int) string {
		return strings.Repeat(open, n) + body + strings.Repeat(close, n)
	}
	for name, src := range map[string]string{
		"parens":   "let x = " + deep("(", "1", ")", 100000) + "\n",
		"lists":    "let x = " + deep("[", "1", "]", 100000) + "\n",
		"unary":    "let x = " + strings.Repeat("-", 100000) + "1\n",
		"blocks":   deep("{ ", "print(1)", " }", 100000) + "\n",
		"types":    "let x: " + deep("list<", "int", ">", 100000) + " = []\n",
		"patterns": "match 1 { " + deep("some(", "x", ")", 100000) + " => 1 }\n",
	} {
		_, err := ParseSource(src, "deep.vt")
		if err == nil {
			t.Fatalf("%s: expected a nesting-depth diagnostic", name)
		}
		if !strings.Contains(err.Error(), "nesting too deep") {
			msg := err.Error()
			if len(msg) > 200 {
				msg = msg[:200]
			}
			t.Fatalf("%s: unexpected error: %s", name, msg)
		}
	}
	// reasonable nesting is unaffected
	src := "let x = " + deep("(", "1", ")", 500) + "\nprint(x)\n"
	if errs := cfxCheck(t, "ok_depth", src); len(errs) > 0 {
		t.Fatalf("500 nested parens should be accepted, got %v", errs[0])
	}
}

// ---- D: struct construction arity ----

func TestCfxStructConstruction(t *testing.T) {
	const decl = "struct P { x: int, y: string }\n"
	cfxRun(t, []cfxCase{
		{"positional_ok", decl + "let p = P(1, \"a\")\nprint(p.x)\n", ""},
		{"named_ok", decl + "let p = P(y: \"a\", x: 1)\nprint(p.x)\n", ""},
		{"mixed_ok", decl + "let p = P(1, y: \"a\")\nprint(p.x)\n", ""},
		{"generic_ok", "struct Box<T> { v: T }\nlet b = Box(v: 1)\nlet c = Box(\"s\")\nprint(b.v, c.v)\n", ""},
		{"empty_ok", "struct E { }\nlet e = E()\nprint(e)\n", ""},
		{"extra_positional", decl + "let p = P(1, \"a\", 3)\n", "too many arguments for struct P"},
		{"missing_named", decl + "let p = P(x: 1)\n", "missing field(s) 'y'"},
		{"missing_positional", decl + "let p = P(1)\n", "missing field(s) 'y'"},
		{"duplicate_named", decl + "let p = P(x: 1, x: 2, y: \"a\")\n", "duplicate field 'x'"},
		{"unknown_named", decl + "let p = P(x: 1, z: 2, y: \"a\")\n", "has no field 'z'"},
	})
}

// ---- E: definite return ----

func TestCfxMissingReturn(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"if_else_return", "fn f(x: int) -> int { if x > 0 { return 1 } else { return 2 } }\nprint(f(1))\n", ""},
		{"implicit_tail", "fn f(x: int) -> int { x * 2 }\nprint(f(1))\n", ""},
		{"implicit_if_tail", "fn f(x: int) -> int { if x > 0 { 1 } else { 2 } }\nprint(f(1))\n", ""},
		{"mixed_tail", "fn f(x: int) -> int { if x > 0 { return 1 } else { 2 } }\nprint(f(1))\n", ""},
		{"match_arms", "fn f(x: int) -> int { match x { 1 => { return 1 }, _ => { return 2 } } }\nprint(f(1))\n", ""},
		{"match_value", "fn f(x: int) -> int { return match x { 1 => 1, _ => 2 } }\nprint(f(1))\n", ""},
		{"throw", "fn f(x: int) -> int { throw \"no\" }\n", ""},
		{"while_true", "fn f(x: int) -> int { while true { if x > 0 { return 1 } } }\nprint(f(1))\n", ""},
		{"try_catch", "fn f(x: int) -> int { try { return 1 } catch e { return 2 } }\nprint(f(1))\n", ""},
		{"try_finally", "fn f(x: int) -> int { try { print(x) } finally { return 2 } }\nprint(f(1))\n", ""},
		{"after_loop", "fn f(xs: list<int>) -> int? { for x in xs { if x > 0 { return some(x) } } return none }\nprint(f([1]))\n", ""},
		{"void_fn", "fn f(x: int) { if x > 0 { print(x) } }\nf(1)\n", ""},
		{"untyped_fn", "fn f(x) { if x > 0 { return 1 } }\nprint(f(1))\n", ""},
		{"generator", "fn g(n: int) -> any { let mut i = 0 while i < n { yield i i += 1 } }\nfor v in g(2) { print(v) }\n", ""},
		{"lambda_ok", "let f = fn(x: int) -> int { if x > 0 { return 1 } return 0 }\nprint(f(1))\n", ""},

		{"if_without_else", "fn f(x: int) -> int { if x > 0 { return 1 } }\n", "missing return"},
		{"empty_body", "fn f() -> int { }\n", "missing return"},
		{"void_tail", "fn f() -> int { print(\"x\") }\n", "missing return"},
		{"let_tail", "fn f() -> int { let a = 1 }\n", "missing return"},
		{"else_falls_through", "fn f(x: int) -> int { if x > 0 { return 1 } else { print(x) } }\n", "missing return"},
		{"while_cond", "fn f(x: int) -> int { while x > 0 { return 1 } }\n", "missing return"},
		{"while_true_break", "fn f(x: int) -> int { while true { if x > 0 { break } return 1 } }\n", "missing return"},
		{"for_loop", "fn f(x: int) -> int { for i in 0..x { return i } }\n", "missing return"},
		{"catch_falls_through", "fn f(x: int) -> int { try { return 1 } catch e { print(e) } }\n", "missing return"},
		{"match_arm_falls", "fn f(x: int) -> int { match x { 1 => { return 1 }, _ => { print(x) } } }\n", "missing return"},
		{"method", "struct S { x: int }\nimpl S { fn get(self) -> int { if self.x > 0 { return 1 } } }\n", "missing return"},
		{"lambda", "let f = fn(x: int) -> int { if x > 0 { return 1 } }\n", "missing return"},
	})
}

// ---- F: borrow checker ----

func TestCfxBorrowPlaces(t *testing.T) {
	cfxRun(t, []cfxCase{
		// F1 + F2: a borrow of an element/field borrows the root variable
		{"elem_ref_then_push", "let mut xs = [1, 2, 3]\nlet r = &xs[0]\nxs.push(4)\nprint(*r)\n", "because it is borrowed"},
		{"elem_ref_then_push_in_loop", "let mut xs = [\"a\"]\nlet r = &xs[0]\nfor i in 0..10 { xs.push(\"z\") }\nprint(*r)\n", "because it is borrowed"},
		{"field_ref_then_assign", "struct P { x: int }\nlet mut p = P(x: 1)\nlet r = &p.x\np.x = 2\nprint(*r)\n", "because it is borrowed"},
		{"mut_elem_ref_then_use", "let mut xs = [1]\nlet r = &mut xs[0]\nxs.push(2)\n*r = 3\n", "mutably borrowed"},
		{"shared_then_push", "let mut xs = [1, 2, 3]\nlet r = &xs\nxs.push(4)\nprint(len(*r))\n", "cannot call mutating method 'push'"},
		{"shared_then_index_assign", "let mut xs = [1, 2]\nlet r = &xs\nxs[0] = 5\nprint(len(*r))\n", "because it is borrowed"},
		{"shared_then_field_assign", "struct P { x: int }\nlet mut p = P(x: 1)\nlet r = &p\np.x = 99\nprint(r.x)\n", "because it is borrowed"},
		{"shared_then_map_assign", "let mut m = {\"a\": 1}\nlet r = &m\nm[\"b\"] = 2\nprint(len(*r))\n", "because it is borrowed"},
		{"shared_then_clear", "let mut xs = [1]\nlet r = &xs\nxs.clear()\nprint(len(*r))\n", "cannot call mutating method 'clear'"},
		{"mut_field_while_shared", "struct P { x: int }\nlet mut p = P(x: 1)\nlet a = &p\nlet b = &mut p.x\nprint(a.x, *b)\n", "already borrowed"},
		{"reborrow_param_then_mutate", "struct P { x: int }\nfn f(p: &mut P) { let r = &p.x\n p.x = 3\n print(*r) }\n", "because it is borrowed"},

		// accepted: borrow ended with its scope, or no reference is retained
		{"scoped_borrow_ok", "let mut xs = [1, 2, 3]\n{\n let r = &xs[0]\n print(*r)\n}\nxs.push(4)\nxs[0] = 9\n", ""},
		{"call_arg_borrow_ok", "fn sum(xs: &list<int>) -> int { let mut t = 0\n for x in *xs { t += x }\n return t }\nlet mut xs = [1]\nlet t = sum(&xs)\nxs.push(t)\n", ""},
		{"mut_call_ok", "struct P { x: int }\nfn bump(p: &mut P) { p.x += 1 }\nlet mut p = P(x: 1)\nbump(&mut p)\np.x = 5\nbump(&mut p)\n", ""},
		{"holder_mutates_ok", "let mut xs = [1]\nlet r = &mut xs\nr.push(2)\nprint(len(*r))\n", ""},
		{"rebind_releases_ok", "let mut x = 1\nlet mut y = 2\nlet mut r = &mut x\nr = &mut y\n*r = 5\nx = 3\nprint(x)\n", ""},
	})
}

func TestCfxDanglingReferences(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"ret_ref_field", "struct P { x: int }\nfn f() -> &int { let p = P(x: 7)\n return &p.x }\n", "dangling reference"},
		{"ret_ref_elem", "fn f() -> &int { let xs = [1]\n return &xs[0] }\n", "dangling reference"},
		{"ret_via_helper", "fn id(r: &int) -> &int { return r }\nfn f() -> &int { let x = 41\n return id(&x) }\n", "dangling reference"},
		{"ret_in_struct", "struct H { r: &int }\nfn mk() -> H { let x = 5\n return H(r: &x) }\n", "dangling reference"},
		{"ret_struct_var", "struct H { r: &int }\nfn mk() -> H { let x = 5\n let h = H(r: &x)\n return h }\n", "dangling reference"},
		{"ret_in_list", "fn mk() -> list<&int> { let x = 5\n return [&x] }\n", "dangling reference"},
		{"ret_in_tuple", "fn mk() -> (&int, int) { let x = 5\n return (&x, 1) }\n", "dangling reference"},
		{"ret_in_option", "fn mk() -> any { let x = 5\n return some(&x) }\n", "dangling reference"},
		{"ret_list_elem", "fn mk() -> &mut list<int> { let mut xs = [1, 2, 3]\n let h = [&mut xs]\n return h[0] }\n", "dangling reference"},
		{"ret_pushed", "fn mk() -> list<&int> { let x = 1\n let mut out: list<&int> = []\n out.push(&x)\n return out }\n", "dangling reference"},
		{"ret_closure_capture", "fn mk() -> fn() -> int { let x = 5\n let r = &x\n return fn() -> int => *r }\n", "dangling reference"},
		{"ret_copy_chain", "fn f() -> &int { let x = 1\n let r = &x\n let q = r\n return q }\n", "dangling reference"},
		{"implicit_tail", "fn f() -> &int { let x = 1\n let r = &x\n r }\n", "dangling reference"},
		{"block_scope_escape", "let mut x = 1\nlet mut r = &x\n{\n let y = 2\n r = &y\n}\nprint(*r)\n", "does not live long enough"},
		{"loop_var_escape", "let xs = [1, 2]\nlet mut r = &xs[0]\nfor v in xs { r = &v }\nprint(*r)\n", "does not live long enough"},
		{"global_container_escape", "let mut g: list<&int> = []\nfn f() { let y = 1\n g.push(&y)\n print(len(g)) }\n", "does not live long enough"},
		{"field_store_escape", "struct H { r: &int }\nlet z = 0\nlet mut h = H(r: &z)\n{\n let y = 2\n h.r = &y\n}\nprint(*h.r)\n", "does not live long enough"},

		// accepted: references that outlive the function
		{"param_ref_ok", "fn pick(a: &int, b: &int) -> &int { let r = a\n if *r > 3 { return r }\n return b }\nlet p = 1\nlet q = 2\nprint(*pick(&p, &q))\n", ""},
		{"param_field_ok", "struct P { x: int }\nfn getx(p: &P) -> &int { return &p.x }\nlet p = P(x: 1)\nprint(*getx(&p))\n", ""},
		{"param_elem_ok", "fn first(xs: &list<int>) -> &int { return &xs[0] }\nlet xs = [1]\nprint(*first(&xs))\n", ""},
		{"param_passthrough_ok", "fn g(xs: &mut list<int>) -> &mut list<int> { let l = xs\n return l }\nlet mut xs = [1]\ng(&mut xs).push(2)\n", ""},
		{"closure_value_capture_ok", "fn mk() -> fn() -> int { let x = 5\n return fn() -> int => x }\nprint(mk()())\n", ""},
		{"counter_closure_ok", "fn counter() { let mut n = 0\n return fn() { n += 1\n return n } }\nprint(counter()())\n", ""},
		{"value_from_ref_ok", "fn f() -> int { let x = 1\n let r = &x\n return *r }\nprint(f())\n", ""},
		{"helper_value_ok", "fn get(r: &int) -> int { return *r }\nfn f() -> int { let x = 1\n return get(&x) }\nprint(f())\n", ""},
		{"same_scope_store_ok", "let x = 1\nlet y = 2\nlet mut r = &x\nr = &y\nprint(*r)\n", ""},
		{"global_ref_ok", "let g = 1\nfn f() -> &int { return &g }\nprint(*f())\n", ""},
	})
}

func TestCfxAliasing(t *testing.T) {
	const two = "fn two(a: &mut int, b: &mut int) { *a += 1; *b += 10 }\n"
	cfxRun(t, []cfxCase{
		{"two_mut_same_field", "struct P { x: int }\n" + two + "let mut p = P(x: 1)\ntwo(&mut p.x, &mut p.x)\n", "more than once at a time"},
		{"two_mut_same_elem", two + "let mut xs = [1]\ntwo(&mut xs[0], &mut xs[0])\n", "more than once at a time"},
		{"shared_and_mut_field", "struct P { x: int }\nfn rd(a: &int, b: &mut int) { *b = *a }\nlet mut p = P(x: 1)\nrd(&p.x, &mut p.x)\n", "also borrowed as immutable"},
		{"mut_then_shared_elem", "fn rd(b: &mut int, a: &int) { *b = *a }\nlet mut xs = [1]\nrd(&mut xs[0], &xs[0])\n", "also borrowed as mutable"},
		{"tuple_two_mut", "let mut x = 1\nlet t = (&mut x, &mut x)\n*t.0 = 2\n", "more than once at a time"},
		{"list_two_mut", "let mut x = 1\nlet l = [&mut x, &mut x]\n", "more than once at a time"},
		{"struct_lit_two_mut", "struct H { a: &mut int, b: &mut int }\nlet mut x = 1\nlet h = H(a: &mut x, b: &mut x)\n", "more than once at a time"},

		{"distinct_vars_ok", two + "let mut a = 1\nlet mut b = 2\ntwo(&mut a, &mut b)\nprint(a, b)\n", ""},
		{"two_shared_ok", "fn add(a: &int, b: &int) -> int { return *a + *b }\nlet x = 1\nprint(add(&x, &x))\n", ""},
		{"tuple_distinct_ok", "let mut x = 1\nlet mut y = 2\nlet t = (&mut x, &mut y)\n*t.0 = 2\n", ""},
	})
}

func TestCfxBorrowKeyedBySymbol(t *testing.T) {
	cfxRun(t, []cfxCase{
		// F5: an unrelated variable that merely shares the borrowed name
		{"same_name_in_fn", "let mut x = 1\nlet r = &mut x\n*r = 2\nfn f() -> int { let mut x = 10\n x = 11\n return x }\nprint(f())\n", ""},
		{"same_name_param", "let mut v = 1\nlet r = &v\nfn f(v: list<int>) -> int { v.push(1)\n return len(v) }\nprint(f([]), *r)\n", ""},
		{"same_name_two_fns", "fn a() -> int { let mut v = 1\n let r = &mut v\n *r = 2\n return 0 }\nfn b() -> int { let mut v = 5\n v = 6\n return v }\nprint(a(), b())\n", ""},
		{"shadow_in_block", "let mut x = 1\nlet r = &x\n{\n let mut x = 5\n x = 6\n print(x)\n}\nprint(*r)\n", ""},
		// the real borrowed variable is still protected, including from inside a function
		{"real_target_in_fn", "let mut x = 1\nlet r = &x\nfn f() { x = 11 }\nf()\nprint(*r)\n", "because it is borrowed"},
	})
}

// ---- G: moves ----

func TestCfxMoves(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"tuple_double_move", cfxDrop + "let b = F(name: \"a\")\nlet t = (b, b)\n", "use of moved value 'b'"},
		{"list_double_move", cfxDrop + "let b = F(name: \"a\")\nlet l = [b, b]\n", "use of moved value 'b'"},
		{"args_double_move", cfxDrop + "fn eat2(a: F, b: F) { print(1) }\nlet b = F(name: \"a\")\neat2(b, b)\n", "use of moved value 'b'"},
		{"tuple_then_use", cfxDrop + "let b = F(name: \"a\")\nlet t = (b, 1)\neat(b)\n", "use of moved value 'b'"},
		{"struct_arg_then_use", cfxDrop + "struct W { f: F }\nlet f = F(name: \"a\")\nlet w = W(f: f)\neat(f)\n", "use of moved value 'f'"},
		{"move_in_for", cfxDrop + "let f = F(name: \"a\")\nfor i in 0..3 { eat(f) }\n", "moved in previous iteration of loop"},
		{"move_in_while", cfxDrop + "let f = F(name: \"a\")\nlet mut i = 0\nwhile i < 3 { i += 1\n eat(f) }\n", "moved in previous iteration of loop"},
		{"move_then_continue", cfxDrop + "let f = F(name: \"a\")\nfor i in 0..3 { if i == 1 { eat(f)\n continue } }\n", "moved in previous iteration of loop"},
		{"inner_break_outer_loop", cfxDrop + "let f = F(name: \"a\")\nfor i in 0..2 { for j in 0..2 { if j == 1 { eat(f)\n break } } }\n", "moved in previous iteration of loop"},
		{"if_then_use", cfxDrop + "fn g(c: bool) { let f = F(name: \"a\")\n if c { eat(f) }\n eat(f) }\n", "use of moved value 'f'"},
		{"match_then_use", cfxDrop + "fn g(n: int) { let f = F(name: \"a\")\n match n { 1 => eat(f), _ => print(n) }\n eat(f) }\n", "use of moved value 'f'"},
		{"break_then_use", cfxDrop + "let f = F(name: \"a\")\nfor i in 0..3 { if i == 1 { eat(f)\n break } }\nprint(f.name)\n", "use of moved value 'f'"},

		{"both_branches_ok", cfxDrop + "fn g(c: bool) { let f = F(name: \"a\")\n if c { eat(f) } else { eat(f) } }\ng(true)\n", ""},
		{"early_return_ok", cfxDrop + "fn h(c: bool) { let f = F(name: \"a\")\n if c { eat(f)\n return }\n eat(f) }\nh(false)\n", ""},
		{"match_arms_ok", cfxDrop + "fn g(n: int) { let f = F(name: \"a\")\n match n { 1 => eat(f), _ => eat(f) } }\ng(1)\n", ""},
		{"loop_local_ok", cfxDrop + "for i in 0..3 { let f = F(name: \"a\")\n eat(f) }\n", ""},
		{"loop_reassign_ok", cfxDrop + "let mut g = F(name: \"g\")\nfor i in 0..3 { eat(g)\n g = F(name: \"h\") }\n", ""},
		{"loop_break_ok", cfxDrop + "let f = F(name: \"a\")\nfor i in 0..3 { if i == 1 { eat(f)\n break } }\n", ""},
		{"loop_return_ok", cfxDrop + "fn g() { let f = F(name: \"a\")\n let mut i = 0\n while i < 3 { i += 1\n if i == 2 { eat(f)\n return } } }\ng()\n", ""},
		{"tuple_distinct_ok", cfxDrop + "let a = F(name: \"a\")\nlet b = F(name: \"b\")\nlet t = (a, b)\n", ""},
		{"reassign_ok", cfxDrop + "let mut f = F(name: \"a\")\neat(f)\nf = F(name: \"b\")\neat(f)\n", ""},
	})
}

// ---- H: type holes ----

func TestCfxFunctionTypes(t *testing.T) {
	const apply = "fn apply(f: fn(int) -> int, x: int) -> int { return f(x) }\n"
	cfxRun(t, []cfxCase{
		{"wrong_arity_and_types", apply + "fn bad(s: string, t: string) -> string { return s + t }\nprint(apply(bad, 3))\n", "argument 1: expected fn(int) -> int"},
		{"wrong_param_type", apply + "fn bad(s: string) -> int { return len(s) }\nprint(apply(bad, 3))\n", "argument 1: expected fn(int) -> int"},
		{"wrong_ret_type", apply + "fn bad(n: int) -> string { return str(n) }\nprint(apply(bad, 3))\n", "argument 1: expected fn(int) -> int"},
		{"wrong_ret_lambda", "let f: fn(int) -> string = fn(x: int) -> int => x + 1\n", "type mismatch"},

		{"typed_ok", apply + "fn inc(n: int) -> int { return n + 1 }\nprint(apply(inc, 3))\n", ""},
		{"typed_lambda_ok", apply + "print(apply(fn(v: int) -> int => v + 1, 1))\n", ""},
		{"untyped_lambda_ok", apply + "print(apply(x => x * 2, 2))\n", ""},
		{"untyped_fn_ok", apply + "fn dbl(x) { return x * 2 }\nprint(apply(dbl, 2))\n", ""},
		{"builtin_ok", "fn conv(f: fn(int) -> string, x: int) -> string { return f(x) }\nprint(conv(str, 2))\n", ""},
		{"void_callback_ok", "fn each(xs: list<int>, cb: fn(int)) { for x in xs { cb(x) } }\neach([1], fn(v: int) -> int => v + 1)\neach([1], x => print(x))\n", ""},
		{"int_to_float_ok", "fn app(f: fn(float) -> float, x: float) -> float { return f(x) }\nfn half(v: float) -> float { return v / 2 }\nprint(app(half, 3))\n", ""},
	})
}

func TestCfxCallArityAndVoid(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"zero_param_fn", "fn z() -> int { return 1 }\nprint(z(1, 2, 3))\n", "expected 0 argument(s), got 3"},
		{"zero_param_lambda", "let z = fn() -> int => 1\nprint(z(1))\n", "expected 0 argument(s), got 1"},
		{"zero_param_method", "struct S { x: int }\nimpl S { fn get(self) -> int { return self.x } }\nprint(S(x: 1).get(5))\n", "expected 0 argument(s), got 1"},
		{"void_result_as_value", "fn v(x: int) { let y = x }\nlet r: int = v(1)\n", "cannot assign void"},
		{"empty_fn_result_as_value", "fn v(x: int) { }\nlet r: int = v(1)\n", "cannot assign void"},

		{"zero_param_ok", "fn z() -> int { return 1 }\nprint(z())\n", ""},
		{"builtin_methods_ok", "let mut xs = [3, 1]\nprint(xs.sort(), xs.pop(), \"a b\".split(\" \"), xs.len())\n", ""},
		{"void_call_stmt_ok", "fn v(x: int) { let y = x }\nv(1)\nlet r = v(2)\n", ""},
		{"untyped_returning_ok", "fn v(x) { if x > 0 { return 1 } }\nlet r: int = v(1)\nprint(r)\n", ""},
	})
}

func TestCfxOperatorTypes(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"compound_int_string", "let mut x = 1\nx += \"a\"\n", "operator +="},
		{"compound_string_int", "let mut s = \"a\"\ns += 1\n", "operator +="},
		{"compound_int_float", "let mut x = 1\nx -= 2.5\n", "would store a float"},
		{"compound_sub_string", "let mut x = 1\nx -= \"a\"\n", "requires numbers"},
		{"compound_field", "struct P { x: int }\nlet mut p = P(x: 1)\np.x += \"a\"\n", "operator +="},
		{"str_mul_str", "let a = \"a\" * \"b\"\n", "operator * requires numbers"},
		{"str_minus_int", "let a = \"a\" - 1\n", "operator - requires numbers"},
		{"list_div", "let a = [1] / 2\n", "operator / requires numbers"},
		{"bool_plus_int", "let a = true + 1\n", "operator + requires"},
		{"cmp_int_string", "let a = 1 < \"x\"\n", "cannot compare int with string"},
		{"cmp_bool_int", "let a = true >= 1\n", "cannot compare bool with int"},
		{"negate_string", "let d = -\"s\"\n", "cannot negate string"},

		{"compound_ok", "let mut s = \"a\"\ns += \"b\"\nlet mut f = 1.5\nf += 1\nf *= 2.5\nlet mut i = 1\ni += 2\ni **= 2\nlet mut xs = [1]\nxs += [2]\nprint(s, f, i, xs)\n", ""},
		{"arith_ok", "print(1 + 2.5, 2 * 3, 7 % 2, 2 ** 8, \"a\" + \"b\", [1] + [2], -1, -2.5)\n", ""},
		{"cmp_ok", "print(1 < 2.5, \"a\" < \"b\", true == false, 1 == \"x\", [1] == [1])\n", ""},
		{"dynamic_ok", "fn f(a, b) { return a * b - a }\nprint(f(2, 3), f(1.5, 2) < 10, !f(1, 1))\n", ""},
		{"not_is_truthy_ok", "print(!5, !\"\", !none)\n", ""},
	})
}

func TestCfxTypedContainers(t *testing.T) {
	cfxRun(t, []cfxCase{
		{"map_wrong_key", "let mut m: map<string, int> = {\"a\": 1}\nm[5] = 2\n", "cannot index map<string, int> with a key of type int"},
		{"map_wrong_value", "let mut m: map<string, int> = {\"a\": 1}\nm[\"b\"] = \"x\"\n", "cannot assign string to a value of map<string, int>"},
		{"list_wrong_elem", "let mut xs: list<int> = [1, 2]\nxs[0] = \"a\"\n", "cannot assign string to an element of list<int>"},
		{"mixed_list_annotated", "let xs: list<int> = [1, \"a\", 2.5]\n", "list element 2: expected int, got string"},
		{"none_in_int_list", "let xs: list<int> = [1, none, 3]\n", "list element 2: expected int, got none"},
		{"coalesce_wrong_default", "let o: int? = none\nlet a: int = o ?? \"x\"\n", "cannot assign string to 'a' of type int"},

		{"map_ok", "let mut m: map<string, int> = {\"a\": 1}\nm[\"b\"] = 2\nm[\"a\"] += 1\nprint(m)\n", ""},
		{"untyped_map_ok", "let mut m = {}\nm[\"a\"] = 1\nm[2] = \"x\"\nprint(m)\n", ""},
		{"list_ok", "let mut xs: list<float> = [1, 2.5]\nxs[0] = 3\nlet ys: list<int?> = [1, none]\nlet zs: list<any> = [1, \"a\"]\nlet ws = [1, \"a\", 2.5]\nprint(xs, ys, zs, ws)\n", ""},
		{"coalesce_ok", "let o: int? = none\nlet a: int = o ?? 0\nprint(a, o ?? \"n/a\")\n", ""},
	})
}

func TestCfxGenericCalls(t *testing.T) {
	const first = "fn first<T>(a: T, b: T) -> T { return b }\n"
	cfxRun(t, []cfxCase{
		{"conflicting_binding", first + "let x: int = first(1, \"str\")\n", "conflicting types for generic parameter T"},
		{"ret_substituted", "fn idt<T>(a: T) -> T { return a }\nlet x: string = idt(5)\n", "type mismatch"},
		{"list_ret_substituted", "fn wrap<T>(a: T) -> list<T> { return [a] }\nlet x: list<string> = wrap(5)\n", "type mismatch"},
		{"nested_conflict", "fn put<T>(xs: list<T>, v: T) -> list<T> { xs.push(v)\n return xs }\nlet r = put([1, 2], \"s\")\n", "conflicting types for generic parameter T"},

		{"consistent_ok", first + "let x: int = first(1, 2)\nlet y: float = first(1, 2.5)\nlet z: string = first(\"a\", \"b\")\nprint(x, y, z)\n", ""},
		{"ident_ok", "fn idt<T>(a: T) -> T { return a }\nlet x: int = idt(5)\nlet l: list<int> = idt([1])\nprint(x, l)\n", ""},
		{"two_params_ok", "fn pair<A, B>(a: A, b: B) -> (A, B) { return (a, b) }\nlet p: (int, string) = pair(1, \"a\")\nprint(p)\n", ""},
		{"empty_list_ok", "fn put<T>(xs: list<T>, v: T) -> list<T> { xs.push(v)\n return xs }\nlet r = put([], \"s\")\nlet q: list<int> = put([1], 2)\nprint(r, q)\n", ""},
		{"untyped_arg_ok", first + "fn dyn(v) { return v }\nlet x = first(dyn(1), \"s\")\nprint(x)\n", ""},
		{"generic_inside_generic_ok", "fn idt<T>(a: T) -> T { return a }\nfn twice<T>(a: T) -> T { return idt(idt(a)) }\nlet x: int = twice(3)\nprint(x)\n", ""},
	})
}

// ---- I: match exhaustiveness ----

func TestCfxMatchExhaustiveness(t *testing.T) {
	const enums = "enum I { X, Y }\nenum O { W(I), Z }\n"
	cfxRun(t, []cfxCase{
		{"nested_variant_partial", enums + "fn f(o: O) -> int { return match o { O.W(I.X) => 1, O.Z => 2 } }\n", "non-exhaustive match on enum O: missing O.W"},
		{"literal_payload", "enum E { A(int), B }\nfn f(e: E) -> int { return match e { E.A(1) => 1, E.B => 2 } }\n", "missing E.A"},
		{"through_reference", "enum E { A, B, C }\nfn f(e: &E) -> int { return match e { E.A => 1 } }\n", "missing E.B, E.C"},
		{"option_some_only", "fn f(o: int?) -> int { return match o { some(n) => n } }\n", "missing none"},
		{"option_literal_some", "fn f(o: int?) -> int { return match o { some(1) => 1, none => 0 } }\n", "missing some(_)"},
		{"option_none_only", "fn f(o: int?) -> int { return match o { none => 0 } }\n", "missing some(_)"},
		{"bool_true_only", "fn g(b: bool) -> int { return match b { true => 1 } }\n", "non-exhaustive match on bool: missing false"},
		{"guard_does_not_cover", "fn g(b: bool) -> int { return match b { true => 1, false if 1 > 2 => 0 } }\n", "missing false"},

		{"nested_variant_all_ok", enums + "fn f(o: O) -> int { return match o { O.W(I.X) => 1, O.W(I.Y) => 3, O.Z => 2 } }\nprint(f(O.Z))\n", ""},
		{"nested_binding_ok", enums + "fn f(o: O) -> int { return match o { O.W(i) => 1, O.Z => 2 } }\nprint(f(O.Z))\n", ""},
		{"nested_wildcard_ok", enums + "fn f(o: O) -> int { return match o { O.W(_) => 1, O.Z => 2 } }\nprint(f(O.Z))\n", ""},
		{"nested_partial_plus_catchall_ok", enums + "fn f(o: O) -> int { return match o { O.W(I.X) => 1, _ => 2 } }\nprint(f(O.Z))\n", ""},
		{"multi_field_ok", "enum I { X, Y }\nenum E { V(int, I), U }\nfn f(e: E) -> int { return match e { E.V(n, I.X) => n, E.V(n, I.Y) => 0, E.U => 1 } }\nprint(f(E.U))\n", ""},
		{"option_ok", "fn f(o: int?) -> int { return match o { some(n) => n, none => 0 } }\nprint(f(none))\n", ""},
		{"option_literal_then_binding_ok", "fn f(o: int?) -> int { return match o { some(1) => 1, some(n) => n, none => 0 } }\nprint(f(none))\n", ""},
		{"option_enum_ok", "enum E { A, B }\nfn f(o: E?) -> int { return match o { some(E.A) => 1, some(E.B) => 2, none => 0 } }\nprint(f(none))\n", ""},
		{"bool_ok", "fn g(b: bool) -> int { return match b { true => 1, false => 0 } }\nprint(g(true))\n", ""},
		{"bool_or_pattern_ok", "fn g(b: bool) -> int { return match b { true | false => 1 } }\nprint(g(true))\n", ""},
		{"int_with_catchall_ok", "fn f(n: int) -> int { return match n { 1 => 10, _ => 0 } }\nprint(f(1))\n", ""},
	})
}
