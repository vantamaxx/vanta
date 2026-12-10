// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// Element references, disjoint element borrows, and swaps.
//
// `&mut xs[i]` (and `&xs[i]`) is a reference to the element itself: a
// write through it is seen by xs, as --opt (which takes the element's
// address) always did. The interpreter, the VM and --native used to copy
// the element into a fresh cell, so `*r = v` changed only the copy.
//
// A borrow of an element of a list, typed array or fixed array held in a
// variable (`&mut xs[i]`, not through a reference) is a borrow of that
// element only. Two element borrows of the same variable conflict (as two
// borrows of the variable always did) unless the static verifier proves
// that their indices differ and are both in range (0 <= i < len: a
// negative index counts from the end, so -1 and n-1 differ as numbers but
// name the same element). The checker cannot ask the verifier while it
// runs (the verifier needs the checked types), so it records each such
// pair as a condition and goes on as if the borrows were disjoint; once
// the program is checked, resolveElemConds turns every condition the
// verifier did not establish back into the error the checker would have
// reported. Every other use of the variable while an element is borrowed
// is still a conflict.
//
// The swap idiom `let t = xs[I]; xs[I] = xs[J]; xs[J] = t` (three
// consecutive statements, I and J side-effect-free index expressions not
// mentioning xs or t) leaves every element of xs in exactly one slot, so
// its two stores do not make xs "hold a value twice" (alias.go): see
// markSwaps.

// elemState is the Checker's state for this file.
type elemState struct {
	place *IndexExpr            // the element place of the & / &mut being checked
	sites map[string]*IndexExpr // element-borrow token -> borrow site
	conds []elemCond
	swap  map[*AssignExpr]bool // element stores of a recognised swap
}

// elemCond: the borrow at b is accepted if index b provably differs from
// the index of the earlier borrow a, both in range; otherwise msg is
// reported at span.
type elemCond struct {
	a, b *IndexExpr
	span Span
	msg  string
}

func isElemTok(s string) bool { return strings.HasPrefix(s, "#") }

// elemTokFor returns the borrow token of place when it is an element
// `x[i]` of a list / typed array / fixed array variable x (sy), else "".
func (c *Checker) elemTokFor(place Expr, sy *sym) string {
	ix, ok := place.(*IndexExpr)
	if !ok || sy == nil || sy.typ == nil {
		return ""
	}
	if ve, ok := ix.Obj.(*VarExpr); !ok || ve.Name != sy.name {
		return ""
	}
	switch sy.typ.Kind {
	case "list", "array", "fixedarray":
	default:
		return ""
	}
	if c.elem.sites == nil {
		c.elem.sites = map[string]*IndexExpr{}
	}
	tok := fmt.Sprintf("#%p", ix)
	c.elem.sites[tok] = ix
	return tok
}

// elemPlaceOf returns place if it is an element place elemTokFor accepts.
func (c *Checker) elemPlaceOf(place Expr, s *scope) *IndexExpr {
	ix, ok := place.(*IndexExpr)
	if !ok {
		return nil
	}
	ve, ok := ix.Obj.(*VarExpr)
	if !ok {
		return nil
	}
	sy, found := s.lookup(ve.Name)
	if !found || !isValueSym(sy) || c.elemTokFor(ix, sy) == "" {
		return nil
	}
	return ix
}

// checkIndexObj checks the container of an index expression. For the
// element place of a borrow, the container variable is read as that
// element only (so a borrow of another element is no conflict by itself).
func (c *Checker) checkIndexObj(ex *IndexExpr, s *scope) *VType {
	if c.elem.place != ex || c.fieldReadSym != nil {
		return c.checkExpr(ex.Obj, s)
	}
	c.elem.place = nil
	ve := ex.Obj.(*VarExpr)
	sy, _ := s.lookup(ve.Name)
	tok := c.elemTokFor(ex, sy)
	prevSym, prevPath := c.fieldReadSym, c.fieldReadPath
	c.fieldReadSym, c.fieldReadPath = sy, tok
	t := c.checkExpr(ex.Obj, s)
	c.fieldReadSym, c.fieldReadPath = prevSym, prevPath
	return t
}

// elemBorrowConflicts is activeBorrowsForField for the element token tok
// of target. A borrow of another element that would conflict (one of the
// two is mutable) becomes a condition for the verifier instead: forMut
// selects the check made for a new &mut borrow (against shared borrows),
// otherwise the one made when the place reads target (against mutable
// borrows).
func (c *Checker) elemBorrowConflicts(s *scope, target *sym, tok string, span Span, forMut bool) (hasShared, hasMut bool) {
	ix := c.elem.sites[tok]
	for sc := s; sc != nil; sc = sc.parent {
		if sc.borrows == nil {
			continue
		}
		for _, b := range sc.borrows[target] {
			if a := c.elem.sites[b.field]; a != nil && b.field != tok && ix != nil {
				switch {
				case forMut && !b.mutable:
					c.elem.conds = append(c.elem.conds, elemCond{a: a, b: ix, span: span,
						msg: fmt.Sprintf("cannot borrow '%s' as mutable because it is already borrowed (another element of '%s' is borrowed at line %d, and the verifier cannot prove the two indices differ and are in range)", target.name, target.name, a.GetSpan().Line)})
					continue
				case !forMut && b.mutable:
					c.elem.conds = append(c.elem.conds, elemCond{a: a, b: ix, span: span,
						msg: fmt.Sprintf("cannot use '%s' because it is mutably borrowed (another element of '%s' is borrowed at line %d, and the verifier cannot prove the two indices differ and are in range)", target.name, target.name, a.GetSpan().Line)})
					continue
				}
			}
			if !fieldsOverlap(b.field, tok) {
				continue
			}
			if b.mutable {
				hasMut = true
			} else {
				hasShared = true
			}
		}
	}
	return
}

// resolveElemConds reports every element-borrow condition the verifier
// did not establish. It runs the verifier if the checker has not (and
// could: no other error).
func (c *Checker) resolveElemConds(prog []Stmt) {
	conds := c.elem.conds
	c.elem.conds = nil
	if len(conds) == 0 {
		return
	}
	info := c.Verify
	if info == nil && len(c.errors) == 0 {
		info = runStaticVerifier(prog, c)
		c.Verify = info
	}
	seen := map[string]bool{}
	for _, cd := range conds {
		if info != nil && !info.Aborted && info.IndexNeq[cd.b][cd.a] && info.ProvenBounds[cd.a] && info.ProvenBounds[cd.b] {
			continue
		}
		msg := fmt.Sprintf("%s: %s", cd.span.String(), cd.msg)
		if !seen[msg] {
			seen[msg] = true
			c.errors = append(c.errors, msg)
		}
	}
}

// markSwaps records the element stores of the swap idiom in stmts.
func (c *Checker) markSwaps(stmts []Stmt) {
	for i := 0; i+2 < len(stmts); i++ {
		s1, ok := stmts[i].(*LetStmt)
		if !ok || s1.Value == nil {
			continue
		}
		v1, ok := s1.Value.(*IndexExpr)
		if !ok {
			continue
		}
		x, ok := v1.Obj.(*VarExpr)
		if !ok || x.Name == s1.Name {
			continue
		}
		a2, a3 := swapStore(stmts[i+1]), swapStore(stmts[i+2])
		if a2 == nil || a3 == nil {
			continue
		}
		t2, v2, t3 := a2.Target.(*IndexExpr), a2.Value.(*IndexExpr), a3.Target.(*IndexExpr)
		tv, ok := a3.Value.(*VarExpr)
		if !ok || tv.Name != s1.Name {
			continue
		}
		same := func(e Expr) bool { ve, ok := e.(*VarExpr); return ok && ve.Name == x.Name }
		if !same(t2.Obj) || !same(v2.Obj) || !same(t3.Obj) {
			continue
		}
		I, J := v1.Index, v2.Index
		if !swapIndexPure(I, x.Name, s1.Name) || !swapIndexPure(J, x.Name, s1.Name) || !swapSameExpr(I, t2.Index) || !swapSameExpr(J, t3.Index) {
			continue
		}
		if c.elem.swap == nil {
			c.elem.swap = map[*AssignExpr]bool{}
		}
		c.elem.swap[a2] = true
		c.elem.swap[a3] = true
	}
}

// swapStore returns st if it is `x[i] = <index expression or variable>`.
func swapStore(st Stmt) *AssignExpr {
	es, ok := st.(*ExprStmt)
	if !ok {
		return nil
	}
	ae, ok := es.Expr.(*AssignExpr)
	if !ok || ae.Op != "=" {
		return nil
	}
	if _, ok := ae.Target.(*IndexExpr); !ok {
		return nil
	}
	switch ae.Value.(type) {
	case *IndexExpr, *VarExpr:
		return ae
	}
	return nil
}

// swapIndexPure: e is built from int literals, variables other than x and
// t, and arithmetic, so evaluating it twice around the swap's stores gives
// the same value.
func swapIndexPure(e Expr, x, t string) bool {
	switch ex := e.(type) {
	case *IntLit:
		return true
	case *VarExpr:
		return ex.Name != x && ex.Name != t
	case *UnaryExpr:
		return ex.Op == "-" && swapIndexPure(ex.Expr, x, t)
	case *BinaryExpr:
		switch ex.Op {
		case "+", "-", "*", "/", "%":
			return swapIndexPure(ex.Left, x, t) && swapIndexPure(ex.Right, x, t)
		}
	}
	return false
}

func swapSameExpr(a, b Expr) bool {
	switch x := a.(type) {
	case *IntLit:
		y, ok := b.(*IntLit)
		return ok && x.Val == y.Val
	case *VarExpr:
		y, ok := b.(*VarExpr)
		return ok && x.Name == y.Name
	case *UnaryExpr:
		y, ok := b.(*UnaryExpr)
		return ok && x.Op == y.Op && swapSameExpr(x.Expr, y.Expr)
	case *BinaryExpr:
		y, ok := b.(*BinaryExpr)
		return ok && x.Op == y.Op && swapSameExpr(x.Left, y.Left) && swapSameExpr(x.Right, y.Right)
	}
	return false
}

// elemRef returns a reference to element idx of a list or typed array, or
// nil for any other container. The index is checked now, with the error a
// read would raise; the container cannot change length while the
// reference lives (it is borrowed), so the element stays the same one.
func elemRef(obj, idx Value, isMut bool, span Span) *VRef {
	o := unwrapRef(obj)
	switch o.(type) {
	case *VList, *VArray:
	default:
		return nil
	}
	_ = indexValue(o, idx, span)
	return &VRef{
		Mut: isMut,
		Get: func() Value { return indexValue(o, idx, span) },
		Set: func(nv Value) { setIndexValue(o, idx, nv, span) },
	}
}

// nativeElemRef returns the Go code for `&xs[i]` / `&mut xs[i]` in the
// --native backend: a reference to the element of a list or typed array.
func (t *transpiler) nativeElemRef(ix *IndexExpr, isMut bool) string {
	ot := t.typesOf(ix.Obj)
	if ot != nil && ot.Kind == "ref" {
		ot = ot.Elem
	}
	if ot == nil || (ot.Kind != "list" && ot.Kind != "array") {
		return ""
	}
	oc := t.genExpr(ix.Obj)
	ic := t.genExpr(ix.Index)
	if ot.Kind == "array" && !t.usesArena && isVarExpr(ix.Obj) {
		// typed arrays held in a variable are Go slices here
		get, set := map[string]string{"i64": "pIdxI64", "f64": "pIdxF64", "u8": "pIdxU8"}[ot.Name],
			map[string]string{"i64": "pSetIdxI64", "f64": "pSetIdxF64", "u8": "pSetIdxU8"}[ot.Name]
		if get != "" {
			return fmt.Sprintf("(func() *VRef { __o, __i := %s, any(%s); _ = %s(__o, __i); return &VRef{Mut: %v, Get: func() any { return %s(__o, __i) }, Set: func(__v any) { %s(__o, __i, __v) }} })()",
				oc, ic, get, isMut, get, set)
		}
	}
	return fmt.Sprintf("(func() *VRef { __o, __i := any(%s), any(%s); _ = vIndex(__o, __i); return &VRef{Mut: %v, Get: func() any { return vIndex(__o, __i) }, Set: func(__v any) { vSetIndex(__o, __i, __v) }} })()",
		oc, ic, isMut)
}
