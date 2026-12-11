// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// Interface-typed parameters and variables under --opt (opt_cover_iface.go):
// values are boxed (tag + pointer per conforming struct) and method calls,
// field accesses, printing, type() and equality dispatch on the tag. Every
// program must produce byte-identical output to the interpreter.

func TestOptInterfaceDispatch(t *testing.T) {
	// The TestInterfaceConformance program: an interface parameter and an
	// interface-typed let.
	optfixSame(t, `
interface Drawable { fn draw(self) -> string fn area(self) -> float }
struct Circle { r: float }
impl Circle {
    fn draw(self) -> string { return "circle" }
    fn area(self) -> float { return 3.0 * self.r * self.r }
}
fn describe(d: Drawable) { return d.draw() }
print(describe(Circle(r: 2.0)))
let c: Drawable = Circle(r: 3.0)
print(c.area())
`)
}

func TestOptInterfaceMultiConcrete(t *testing.T) {
	optfixSame(t, `
interface Drawable { fn draw(self) -> string fn area(self) -> float fn poke(self) }
struct Circle { r: float }
impl Circle {
    fn draw(self) -> string { return "circle" }
    fn area(self) -> float { return 3.0 * self.r * self.r }
    fn poke(self) { self.r = self.r + 1.0 }
}
struct Square { s: float }
impl Square {
    fn draw(self) -> string { return "square" }
    fn area(self) -> float { return self.s * self.s }
    fn poke(self) { self.s = self.s + 1.0 }
}
fn describe(d: Drawable) { return d.draw() }
fn make() -> Drawable { return Square(s: 7.0) }
print(describe(Circle(r: 2.0)))
print(describe(Square(s: 5.0)))
let mut c: Drawable = Circle(r: 3.0)
print(c.area())
c.poke()
print(c.area())
c.r = 10.0
print(c.r)
print(c)
print(type(c))
print(c == Circle(r: 10.0))
print(c != Square(s: 10.0))
c = Square(s: 4.0)
print(c.draw())
print(make().area())
let xs: list<Drawable> = [Circle(r: 1.0), Square(s: 2.0)]
print(xs[1].area())
for x in xs { print(x.draw()) }
struct Holder { d: Drawable }
let h = Holder(d: Circle(r: 2.0))
print(h.d.area())
`)
}

func TestOptInterfaceFreestanding(t *testing.T) {
	src := `
interface Drawable { fn draw(self) -> string }
struct Circle { r: float }
impl Circle {
    fn draw(self) -> string { return "circle" }
}
fn describe(d: Drawable) { return d.draw() }
print(describe(Circle(r: 2.0)))
`
	prog, err := ParseSource(src, "test.vt")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if errs := CheckProgram(prog, "test.vt"); len(errs) > 0 {
		t.Fatalf("check: %v", errs)
	}
	_, _, err = TranspileOptCEx(prog, "test.vt", optBuildOpts{Freestanding: true})
	if err == nil || !strings.Contains(err.Error(), "freestanding") {
		t.Fatalf("expected a clear freestanding error, got %v", err)
	}
}
