// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// optForThroughRef generates `for x in xs` where xs is a reference
// (`&list<T>`, `&mut array<f64>`, `&map<K, V>`, `&string`) as a loop over the
// referent `*xs`. The dereference is a place, so a list body that pushes
// through the reference re-reads the live vector on every step.
func (g *optCodegen) optForThroughRef(d *ForStmt) bool {
	itT := g.typeOf(d.Iter)
	if itT == nil || itT.Kind != "ref" || itT.Elem == nil {
		return false
	}
	deref := &UnaryExpr{Op: "*", Expr: d.Iter}
	deref.Pos = d.Iter.GetSpan()
	g.types[deref] = itT.Elem
	nd := *d
	nd.Iter = deref
	g.genStmt(&nd)
	return true
}
