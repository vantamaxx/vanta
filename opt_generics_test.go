// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// Zero-cost generics in the --opt backend (opt_generics.go): every program is
// run on all four backends and must print the same thing; the generated C is
// inspected to make sure every generic is monomorphized (no boxing).

// optGenC transpiles src with --opt and returns the C source and the
// instantiation report.
func optGenC(t *testing.T, src string) (string, []string) {
	t.Helper()
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var rep []string
	c, _, err := TranspileOptCEx(prog, "test.vt", optBuildOpts{MonoReport: &rep})
	if err != nil {
		t.Fatalf("--opt transpile: %v", err)
	}
	return c, rep
}

// optGenThree runs src on the interpreter, the VM and --opt. It is used for
// generic methods (methods with their own type parameters), which --native
// cannot express: Go methods cannot have type parameters.
func optGenThree(t *testing.T, src, want string) {
	t.Helper()
	if errs := checkSrc(src); len(errs) > 0 {
		t.Fatalf("checker errors: %v", errs)
	}
	got, err := runInterpSrc(src, "")
	if err != nil || got != want {
		t.Fatalf("interp: err=%v\ngot:  %q\nwant: %q", err, got, want)
	}
	got, err = runVMSrc(src, "")
	if err != nil || got != want {
		t.Fatalf("vm: err=%v\ngot:  %q\nwant: %q", err, got, want)
	}
	if got := runOptSrc(t, src); got != want {
		t.Fatalf("opt mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func optGenNeedCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err2 := exec.LookPath("cc"); err2 != nil {
			t.Skip("no C compiler in PATH")
		}
	}
}

const optGenStructsSrc = `
struct Pair<A, B> { first: A, second: B }
impl Pair<A, B> {
    fn swap(self) -> Pair<B, A> { return Pair(first: self.second, second: self.first) }
    fn get_first(self) -> A { return self.first }
}
struct Box<T> { v: T }
impl Box<T> {
    fn get(self) -> T { return self.v }
    fn set(self, x: T) { self.v = x }
}
fn make_pair<A, B>(a: A, b: B) -> Pair<A, B> { return Pair(first: a, second: b) }
fn unbox<T>(b: Box<T>) -> T { return b.v }
let p = Pair(first: 1, second: "one")
print(p.first, p.second)
let q = p.swap()
print(q.first, q.second, q.get_first())
let mut b = Box(v: 3.5)
b.set(4.5)
print(b.get())
let bb = Box(v: [Pair(first: 1, second: "a"), Pair(first: 2, second: "b")])
print(len(bb.v), bb.v[1].second)
let mp = make_pair("x", true)
print(mp.first, mp.second)
let xs: list<Box<int>> = [Box(v: 1), Box(v: 2)]
let mut s = 0
for x in xs { s += x.get() }
print(s)
let m: map<string, Box<string>> = {"a": Box(v: "hello")}
print(m["a"].v)
let o: Box<int>? = some(Box(v: 9))
print(o.unwrap().v)
let none_box: Box<int>? = none
print((none_box ?? Box(v: 7)).v)
let deep = Box(v: Box(v: Box(v: "deep")))
print(deep.v.v.v)
print(unbox(Box(v: 3)) + 1, unbox(Box(v: "s")))
let nested: Box<list<Pair<int, string>>> = Box(v: [Pair(first: 5, second: "x")])
for e in nested.v { print(e.first, e.second) }
let t = (Box(v: 1), Box(v: "q"))
print(t.0.v, t.1.v)
let orig = Box(v: [1, 2, 3])
let mut cp = copy(orig)
cp.v.push(4)
print(len(orig.v), len(cp.v))
let r: Result<Box<string>, string> = ok(Box(v: "fine"))
print(r.unwrap().v)
`

func TestOptGenericStructsAllBackends(t *testing.T) {
	assertAllFourBackends(t, optGenStructsSrc, "1 one\none 1 one\n4.5\n2 b\nx true\n3\nhello\n9\n7\ndeep\n4 s\n5 x\n1 q\n3 4\nfine\n")
}

func TestOptGenericEnumsAllBackends(t *testing.T) {
	src := `
enum Maybe<T> { Just(T), Nothing }
impl Maybe<T> {
    fn or_else(self, d: T) -> T {
        return match self { Maybe.Just(x) => x, Maybe.Nothing => d }
    }
}
fn unwrap_or<T>(m: Maybe<T>, d: T) -> T {
    return match m { Maybe.Just(x) => x, Maybe.Nothing => d }
}
let a = Maybe.Just(5)
let b: Maybe<int> = Maybe.Nothing
print(a.or_else(0), b.or_else(7))
print(Maybe.Just("s").or_else("z"))
print(unwrap_or(Maybe.Just(2.5), 0.0))
let n: Maybe<string> = Maybe.Nothing
print(unwrap_or(n, "dflt"))
print(a == Maybe.Just(5), a == b)
print(a, b)
`
	assertAllFourBackends(t, src, "5 7\ns\n2.5\ndflt\ntrue false\nMaybe.Just(5) Maybe.Nothing\n")
}

func TestOptGenericRecursionAllBackends(t *testing.T) {
	src := `
struct Node<T> { val: T, kids: list<Node<T>> }
fn total(n: Node<int>) -> int {
    let mut s = n.val
    for k in n.kids { s += total(k) }
    return s
}
fn count<T>(n: Node<T>) -> int {
    let mut c = 1
    for k in n.kids { c += count(k) }
    return c
}
let leaf1: Node<int> = Node(val: 2, kids: [])
let leaf2: Node<int> = Node(val: 3, kids: [])
let root = Node(val: 1, kids: [leaf1, leaf2])
print(total(root), count(root))
let sroot: Node<string> = Node(val: "r", kids: [])
print(count(sroot))
enum Tree<T> { Leaf(T), Br(list<Tree<T>>) }
fn sum_list(ts: list<Tree<int>>) -> int {
    let mut s = 0
    for x in ts { s += sum_tree(x) }
    return s
}
fn sum_tree(t: Tree<int>) -> int {
    return match t {
        Tree.Leaf(v) => v,
        Tree.Br(ts) => sum_list(ts),
    }
}
let tr: Tree<int> = Tree.Br([Tree.Leaf(1), Tree.Leaf(2), Tree.Br([Tree.Leaf(4)])])
print(sum_tree(tr))
`
	assertAllFourBackends(t, src, "6 3\n1\n7\n")
}

func TestOptGenericClosuresAllBackends(t *testing.T) {
	src := `
fn map_list<T, U>(xs: list<T>, f: fn(T) -> U) -> list<U> {
    let mut out: list<U> = []
    for x in xs { out.push(f(x)) }
    return out
}
fn keep<T>(xs: list<T>, p: fn(T) -> bool) -> list<T> {
    let mut out: list<T> = []
    for x in xs { if p(x) { out.push(x) } }
    return out
}
fn compose<A, B, C>(f: fn(A) -> B, g: fn(B) -> C, x: A) -> C { return g(f(x)) }
fn twice<T>(x: T, f: fn(T) -> T) -> T { return f(f(x)) }
let base = 100
print(map_list([1, 2, 3], fn(x: int) -> int => x + base))
print(map_list([1, 2, 3], fn(x: int) -> string => "n${x}"))
print(map_list(["a", "bc"], fn(s: string) -> int => len(s)))
print(map_list([1, 2, 3], x => x * 2))
print(keep([1, 5, 8, 2], x => x > 3))
print(keep(["a", "bb", "ccc"], s => len(s) != 2))
print(compose(fn(x: int) -> float => float(x) * 1.5, fn(y: float) -> string => "r=${y}", 4))
print(twice(3, fn(x: int) -> int => x + 10), twice("ab", fn(s: string) -> string => s + s))
struct Handler<T> { f: fn(T) -> T, name: string }
fn run<T>(h: Handler<T>, x: T) -> T { return h.f(x) }
let h = Handler(f: fn(x: int) -> int => x * 3, name: "triple")
print(run(h, 7), h.name)
struct Sq { s: float }
impl Sq { fn area(self) -> float { return self.s * self.s } }
struct Circ { r: float }
impl Circ { fn area(self) -> float { return 3.0 * self.r * self.r } }
fn area_of<T>(x: T) -> float { return x.area() }
print(area_of(Sq(s: 2.0)), area_of(Circ(r: 1.0)))
`
	assertAllFourBackends(t, src, "[101, 102, 103]\n[\"n1\", \"n2\", \"n3\"]\n[1, 2]\n[2, 4, 6]\n[5, 8]\n[\"a\", \"ccc\"]\nr=6\n23 abababab\n21 triple\n4 3\n")
}

func TestOptGenericDropAllBackends(t *testing.T) {
	src := `
struct Guard<T> { name: string, val: T }
impl Guard<T> {
    fn drop(self) { print("drop ${self.name}") }
}
fn make<T>(n: string, v: T) -> Guard<T> { return Guard(name: n, val: v) }
fn scope() {
    let a = Guard(name: "a", val: 1)
    let b = make("b", "two")
    print(a.val, b.val)
}
scope()
print("after")
`
	assertAllFourBackends(t, src, "1 two\ndrop b\ndrop a\nafter\n")
}

const optGenVecSrc = `
struct Vec<T> { data: list<T>, n: int }
impl Vec<T> {
    fn push(self, x: T) {
        self.data.push(x)
        self.n += 1
    }
    fn at(self, i: int) -> T { return self.data[i] }
}
struct IntVec { data: list<int>, n: int }
impl IntVec {
    fn push(self, x: int) {
        self.data.push(x)
        self.n += 1
    }
    fn at(self, i: int) -> int { return self.data[i] }
}
fn sum_generic(v: Vec<int>) -> int {
    let mut s = 0
    for i in 0..v.n { s += v.at(i) }
    return s
}
fn sum_int(v: IntVec) -> int {
    let mut s = 0
    for i in 0..v.n { s += v.at(i) }
    return s
}
fn new_vec<T>(x: T) -> Vec<T> {
    let mut v = Vec(data: [x], n: 1)
    return v
}
let mut a: Vec<int> = Vec(data: [], n: 0)
let mut b = IntVec(data: [], n: 0)
for i in 0..1000 {
    a.push(i)
    b.push(i)
}
print(sum_generic(a), sum_int(b))
let mut w = new_vec("a")
w.push("b")
print(w.at(1), w.n)
`

func TestOptGenericVecAllBackends(t *testing.T) {
	assertAllFourBackends(t, optGenVecSrc, "499500 499500\nb 2\n")
}

// A generic Vec<T> over int must compile to the same code as the
// hand-written int version: same hot loop, same element access and push,
// only the names differ.
func TestOptGenericVecMatchesHandWritten(t *testing.T) {
	c, _ := optGenC(t, optGenVecSrc)
	pairs := [][2]string{
		{"static int64_t fn_sum_generic(S_3Vec_i v_v) {", "static int64_t fn_sum_int(S_IntVec v_v) {"},
		{"static int64_t S_3Vec_i_at(S_3Vec_i v_self, int64_t v_i) {", "static int64_t S_IntVec_at(S_IntVec v_self, int64_t v_i) {"},
		{"static void S_3Vec_i_push(S_3Vec_i* v_self, int64_t v_x) {", "static void S_IntVec_push(S_IntVec* v_self, int64_t v_x) {"},
	}
	temps := regexp.MustCompile(`__t[0-9]+`)
	pos := regexp.MustCompile(`vrt_(call_)?pos = "[^"]*"`)
	norm := func(body string) string {
		body = strings.NewReplacer("S_3Vec_i", "S_V", "S_IntVec", "S_V", "fn_sum_generic", "fn_sum", "fn_sum_int", "fn_sum").Replace(body)
		body = temps.ReplaceAllString(body, "__t")
		return pos.ReplaceAllString(body, "vrt_pos = X")
	}
	for _, p := range pairs {
		g, h := optGenFnBody(t, c, p[0]), optGenFnBody(t, c, p[1])
		if norm(g) != norm(h) {
			t.Fatalf("generic and hand-written code differ:\n--- generic\n%s\n--- hand-written\n%s", g, h)
		}
	}
}

// optGenFnBody returns the C function definition that starts with header.
func optGenFnBody(t *testing.T, c, header string) string {
	t.Helper()
	i := strings.Index(c, "\n"+header+"\n")
	if i < 0 {
		t.Fatalf("function %q not found in the generated C", header)
	}
	rest := c[i+1:]
	j := strings.Index(rest, "\n}\n")
	if j < 0 {
		t.Fatalf("unterminated function %q", header)
	}
	return rest[:j+3]
}

// Generic methods (their own type parameters) on generic and ordinary types.
func TestOptGenericMethods(t *testing.T) {
	src := `
struct Box<T> { v: T }
impl Box<T> {
    fn get(self) -> T { return self.v }
    fn map<U>(self, f: fn(T) -> U) -> Box<U> { return Box(v: f(self.v)) }
    fn pair_with<U>(self, u: U) -> (T, U) { return (self.v, u) }
}
struct Counter { n: int }
impl Counter {
    fn apply<R>(self, f: fn(int) -> R) -> R { return f(self.n) }
}
enum Maybe<T> { Just(T), Nothing }
impl Maybe<T> {
    fn map<U>(self, f: fn(T) -> U) -> Maybe<U> {
        return match self { Maybe.Just(x) => Maybe.Just(f(x)), Maybe.Nothing => Maybe.Nothing }
    }
    fn get_or(self, d: T) -> T {
        return match self { Maybe.Just(x) => x, Maybe.Nothing => d }
    }
}
fn id<T>(x: T) -> T { return x }
fn lift<T>(x: T) -> Box<T> {
    let b = Box(v: id(x))
    return b.map(fn(y: T) -> T => id(y))
}
let b = Box(v: 21)
let c = b.map(fn(x: int) -> string => "v=${x * 2}")
print(c.get())
print(c.map(fn(s: string) -> int => len(s)).v)
let k = Counter(n: 5)
print(k.apply(fn(x: int) -> float => float(x) / 2.0), k.apply(fn(x: int) -> bool => x > 3))
print(Maybe.Just(4).map(fn(x: int) -> string => "#${x}").get_or("none"))
let nm: Maybe<int> = Maybe.Nothing
print(nm.map(fn(x: int) -> float => float(x)).get_or(1.5))
print(lift(8).v, lift("w").v)
let t = Box(v: 2).pair_with("two")
print(t.0, t.1)
`
	optGenThree(t, src, "v=42\n4\n2.5 true\n#4\n1.5\n8 w\n2 two\n")
}

// Printing instances (--native quotes nested strings differently for every
// struct, generic or not, so it is left out here).
func TestOptGenericPrintInstances(t *testing.T) {
	src := `
struct Pair<A, B> { first: A, second: B }
enum Maybe<T> { Just(T), Nothing }
print(Pair(first: 1, second: "one"))
print([Pair(first: Maybe.Just("x"), second: 2.5)])
let m: Maybe<Pair<int, string>> = Maybe.Just(Pair(first: 3, second: "c"))
print(m)
`
	optGenThree(t, src, "Pair(first: 1, second: \"one\")\n[Pair(first: Maybe.Just(\"x\"), second: 2.5)]\nMaybe.Just(Pair(first: 3, second: \"c\"))\n")
}

// The instantiation report lists exactly what the program uses, with stable
// names, and nothing is left as `any`.
func TestOptGenericMonoReport(t *testing.T) {
	_, rep := optGenC(t, optGenStructsSrc)
	want := []string{
		"fn make_pair<string, bool> => fn_9make_pair_sb",
		"fn unbox<int> => fn_5unbox_i",
		"fn unbox<string> => fn_5unbox_s",
		"method Box<float>.get => S_3Box_d_get",
		"method Box<float>.set => S_3Box_d_set",
		"method Box<int>.get => S_3Box_i_get",
		"method Pair<int, string>.swap => S_4Pair_is_swap",
		"method Pair<string, int>.get_first => S_4Pair_si_get_first",
		"struct Box<Box<Box<string>>> => S_3Box_S3BoxS3Boxs",
		"struct Box<Box<string>> => S_3Box_S3Boxs",
		"struct Box<float> => S_3Box_d",
		"struct Box<int> => S_3Box_i",
		"struct Box<list<Pair<int, string>>> => S_3Box_LS4Pairis",
		"struct Box<list<int>> => S_3Box_Li",
		"struct Box<string> => S_3Box_s",
		"struct Pair<int, string> => S_4Pair_is",
		"struct Pair<string, bool> => S_4Pair_sb",
		"struct Pair<string, int> => S_4Pair_si",
	}
	if strings.Join(rep, "\n") != strings.Join(want, "\n") {
		t.Fatalf("instantiation report:\n%s\nwant:\n%s", strings.Join(rep, "\n"), strings.Join(want, "\n"))
	}
	for _, r := range rep {
		if strings.Contains(r, "any") {
			t.Fatalf("instantiation with an unknown type argument: %s", r)
		}
	}
}

// No boxing: every instance is a C struct with the concrete field types, the
// generic declarations themselves are never emitted, and methods take and
// return unboxed values.
func TestOptGenericNoBoxing(t *testing.T) {
	c, _ := optGenC(t, optGenStructsSrc)
	for _, want := range []string{
		"struct S_3Box_i {\n    int64_t v_v;\n};",
		"struct S_3Box_d {\n    double v_v;\n};",
		"struct S_4Pair_is {\n    int64_t v_first;\n    VStr v_second;\n};",
		"struct S_3Box_S3Boxs {\n    S_3Box_s v_v;\n};",
		"static int64_t S_3Box_i_get(S_3Box_i v_self);",
		"static void S_3Box_d_set(S_3Box_d* v_self, double v_x);",
		"static S_4Pair_si S_4Pair_is_swap(S_4Pair_is v_self);",
		"static int64_t fn_5unbox_i(S_3Box_i v_b);",
	} {
		if !strings.Contains(c, want) {
			t.Fatalf("generated C lacks %q", want)
		}
	}
	for _, bad := range []string{"S_Box ", "S_Box;", "S_Box)", "S_Pair ", "S_Pair;", "S_Pair)", "void* v_v", "void* v_first"} {
		if strings.Contains(c, bad) {
			t.Fatalf("generated C contains a boxed / unmonomorphized generic: %q", bad)
		}
	}
}

// Each instantiation is emitted exactly once, however many places use it.
func TestOptGenericEmittedOnce(t *testing.T) {
	src := `
struct Box<T> { v: T }
impl Box<T> { fn get(self) -> T { return self.v } }
fn a(b: Box<int>) -> int { return b.get() }
fn c<T>(x: T) -> Box<T> { return Box(v: x) }
fn d() -> int { return c(1).get() + c(2).get() }
let xs: list<Box<int>> = [Box(v: 1), c(3)]
print(a(xs[0]) + a(xs[1]) + d() + Box(v: 4).get())
`
	c, _ := optGenC(t, src)
	for _, s := range []string{"struct S_3Box_i {", "static int64_t S_3Box_i_get(S_3Box_i v_self) {", "static S_3Box_i fn_1c_i(int64_t v_x) {"} {
		if n := strings.Count(c, s); n != 1 {
			t.Fatalf("%q emitted %d times, want 1", s, n)
		}
	}
	optGenNeedCC(t)
	if got := runOptSrc(t, src); got != "11\n" {
		t.Fatalf("got %q", got)
	}
}

// Names depend only on the types (not on the order they are first used) and
// cannot collide with user names: the previous scheme named id<int>
// "fn_id__int64_t", which a user function id__int64_t also produced.
func TestOptGenericManglingStableAndCollisionFree(t *testing.T) {
	a := `
struct Box<T> { v: T }
print(Box(v: 1).v, Box(v: "s").v, Box(v: [2.5]).v)
`
	b := `
struct Box<T> { v: T }
print(Box(v: [2.5]).v, Box(v: "s").v, Box(v: 1).v)
`
	_, ra := optGenC(t, a)
	_, rb := optGenC(t, b)
	if strings.Join(ra, "\n") != strings.Join(rb, "\n") {
		t.Fatalf("instance names depend on use order:\n%v\n%v", ra, rb)
	}
	src := `
fn id<T>(x: T) -> T { return x }
fn id__int64_t(x: int) -> int { return x + 100 }
struct Box<T> { v: T }
struct Box_i { v: int, w: int }
print(id(1), id__int64_t(1), Box(v: 2).v, Box_i(v: 3, w: 4).w)
`
	assertAllFourBackends(t, src, "1 101 2 4\n")
}

// The mangling code is injective over a family of distinct types.
func TestOptGenericEncodingInjective(t *testing.T) {
	g := &optCodegen{}
	g.gen = &optGenState{insts: map[string]*optGenInst{}, structs: map[string]*StructDecl{}, enums: map[string]*EnumDecl{}}
	leaves := []*VType{tInt, tFloat, tBool, tString,
		{Kind: "struct", Name: "A"}, {Kind: "struct", Name: "AB"}, {Kind: "struct", Name: "A_B"}, {Kind: "enum", Name: "A"}}
	var all []*VType
	all = append(all, leaves...)
	for _, l := range leaves {
		all = append(all, listOf(l), optionOf(l), refOf(l, true), refOf(l, false))
		for _, r := range leaves {
			all = append(all, mapOf(l, r), &VType{Kind: "result", Elem: l, Val: r},
				&VType{Kind: "tuple", Params: []*VType{l, r}}, fnType([]*VType{l}, r), listOf(mapOf(l, r)))
		}
	}
	seen := map[string]string{}
	for _, ty := range all {
		e := g.genEnc(ty)
		if !regexp.MustCompile(`^[A-Za-z0-9_]+$`).MatchString(e) {
			t.Fatalf("encoding of %s is not a C identifier fragment: %q", ty, e)
		}
		if prev, dup := seen[e]; dup && prev != ty.String()+"/"+ty.Kind {
			t.Fatalf("%s and %s share the encoding %q", prev, ty, e)
		}
		seen[e] = ty.String() + "/" + ty.Kind
	}
	// concatenations used for multi-argument instances stay unambiguous
	pairs := map[string]bool{}
	for _, x := range leaves {
		for _, y := range all {
			k := g.genEnc(x) + g.genEnc(y)
			if pairs[k] {
				t.Fatalf("ambiguous argument list encoding %q", k)
			}
			pairs[k] = true
		}
	}
}

// A type parameter that nothing determines is a clean diagnostic, never a
// guessed type; the expected type of the result resolves it.
func TestOptGenericUnresolvedDiagnostics(t *testing.T) {
	optfixCompileErr(t, "fn empty<T>() -> list<T> { return [] }\nprint(len(empty()))\n", "cannot infer type parameter T of empty")
	src := `
fn empty<T>() -> list<T> { return [] }
let a: list<string> = empty()
print(len(a))
enum Maybe<T> { Just(T), Nothing }
let n: Maybe<int> = Maybe.Nothing
print(n)
`
	optGenNeedCC(t)
	if got := optfixSame(t, src); got != "0\nMaybe.Nothing\n" {
		t.Fatalf("got %q", got)
	}
}

// ---- checker fixes ----

func TestGenericCheckerFixes(t *testing.T) {
	cases := []struct {
		name, src, wantErr string
	}{
		// field types of an instantiation inside its own impl (Pair<B, A>)
		{"swapped_fields", `struct Pair<A, B> { first: A, second: B }
impl Pair<A, B> {
    fn swap(self) -> Pair<B, A> { return Pair(first: self.second, second: self.first) }
}
let q = Pair(first: 1, second: "one").swap()
let n: int = q.first
`, "cannot assign string to 'n' of type int"},
		// a generic function's result is concrete when its arguments fix it
		{"generic_result", `struct Pair<A, B> { first: A, second: B }
fn make_pair<A, B>(a: A, b: B) -> Pair<A, B> { return Pair(first: a, second: b) }
let s: int = make_pair("x", true).first
`, "cannot assign string to 's' of type int"},
		// type parameters bind through a callback's result type
		{"callback_result", `fn map_list<T, U>(xs: list<T>, f: fn(T) -> U) -> list<U> {
    let mut out: list<U> = []
    for x in xs { out.push(f(x)) }
    return out
}
let r: list<int> = map_list([1, 2], fn(x: int) -> string => "s")
`, "cannot assign list<string> to 'r' of type list<int>"},
		// an untyped lambda is typed from the generic call's other arguments
		{"lambda_hint", `fn keep<T>(xs: list<T>, p: fn(T) -> bool) -> list<T> {
    let mut out: list<T> = []
    for x in xs { if p(x) { out.push(x) } }
    return out
}
let r = keep(["a", "bb"], s => s > 3)
`, "cannot compare string with int"},
		// a recursive generic enum refers to itself
		{"recursive_enum", `enum Tree<T> { Leaf(T), Node(list<Tree<T>>) }
let t: Tree<int> = Tree.Node([Tree.Leaf(1), Tree.Node([])])
print(t)
`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			errs := checkSrc(c.src)
			if c.wantErr == "" {
				if len(errs) > 0 {
					t.Fatalf("unexpected errors: %v", errs)
				}
				return
			}
			if len(errs) == 0 || !strings.Contains(strings.Join(errs, "\n"), c.wantErr) {
				t.Fatalf("want an error containing %q, got %v", c.wantErr, errs)
			}
		})
	}
}

// The impl's type parameters are in scope in method bodies: `T` in an
// annotation inside a method of `impl Box<T>` is the type parameter, not an
// unknown struct named T (--native used to fail with "cannot use ... any as T").
func TestGenericImplTypeParamsInBodies(t *testing.T) {
	src := `struct Box<T> { v: T }
impl Box<T> {
    fn put(self, x: T) -> T {
        let y: T = x
        let z: list<T> = [y, self.v]
        return z[0]
    }
}
print(Box(v: 1).put(2), Box(v: "a").put("b"))
`
	assertAllFourBackends(t, src, "2 b\n")
}
