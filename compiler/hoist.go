// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

func hoistTopLevelFns(prog []Stmt) []Stmt {
	n := 0
	for _, st := range prog {
		if _, ok := st.(*FnDecl); ok {
			n++
		}
	}
	if n == 0 {
		return prog
	}
	out := make([]Stmt, 0, len(prog))
	for _, st := range prog {
		if _, ok := st.(*FnDecl); ok {
			out = append(out, st)
		}
	}
	for _, st := range prog {
		if _, ok := st.(*FnDecl); !ok {
			out = append(out, st)
		}
	}
	return out
}

// hoistForCompile is hoistTopLevelFns for the bytecode compiler. A hoisted
// function body may size a fixed array with a top-level `const` declared
// further down, so those constants are recorded first (the compiler records
// the same literal values when it reaches the declarations).

func (c *Compiler) hoistForCompile(prog []Stmt) []Stmt {
	for _, st := range prog {
		d, ok := st.(*LetStmt)
		if !ok || !d.Const {
			continue
		}
		if il, ok := d.Value.(*IntLit); ok {
			c.consTInts[d.Name] = int(il.Val)
		}
		if ue, ok := d.Value.(*UnaryExpr); ok && ue.Op == "-" {
			if il, ok2 := ue.Expr.(*IntLit); ok2 {
				c.consTInts[d.Name] = -int(il.Val)
			}
		}
	}
	return hoistTopLevelFns(prog)
}

// checkTopLevelInitOrder: top-level functions are hoisted on every backend
// (a call may come before the declaration), but top-level `let`s are still
// initialised in order. A call made by top-level code to a function that
// reads (directly or through the functions it calls) a top-level `let`
// declared at or below the call would see an uninitialised variable: the
// interpreter reported "undefined variable", the VM computed with `none` and
// the native backend with a zero value. That is a compile error now.
// Function values that are stored and called later, closures and spawn
// bodies are not followed (no false positives).

func VoidBody(body []Stmt, ret *TypeExpr) []Stmt {
	if ret == nil || ret.Kind != TypNamed || ret.Name != "void" || len(body) == 0 {
		return body
	}
	last, ok := body[len(body)-1].(*ExprStmt)
	if !ok {
		return body
	}
	rs := &ReturnStmt{}
	rs.Pos = last.GetSpan()
	out := make([]Stmt, 0, len(body)+1)
	out = append(out, body...)
	return append(out, rs)
}

// iterElemExtra is the element type of `for x in v` for the iterables the
// checker's main switch does not list: typed arrays (`array<f64>` yields
// float, `array<i64>`/`array<u8>` yield int), fixed arrays `[T; N]`, and a
// reference to any iterable (`&list<T>`, `&mut array<f64>`), which every
// backend auto-dereferences.
