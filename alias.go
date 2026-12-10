// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
	"strings"
)

// ---------- Value semantics of aggregates ----------
//
// Lists, maps, sets, structs (and tuples, options, results and enum values
// that contain them) are values: assigning one, passing it, returning it or
// storing it in a container behaves as if it were copied. The backends do not
// copy (the interpreter and the VM share one object, the native backend
// copies structs only, the C backend copies headers), so the checker makes
// the difference unobservable instead: it tracks which variables may share
// storage ("links") and, once the shared value is modified through one of
// them, rejects any later use of the others ("poison") until they are
// reassigned. `copy(x)` makes an independent deep copy; `&mut` shares on
// purpose. Typed arrays (`array<T>`), buffers, channels and other handles
// are reference types and are not tracked.
//
// Both facts are flow-sensitive. They live in Checker.moved under synthetic
// symbols, so every branch/loop merge that already handles moved values
// merges them too (a link or a poison holds after a join if it held on any
// path).
//
// A function call applies a summary of the callee's body (which parameters
// and outer variables it modifies, links or returns), computed by checking
// the body in a sandbox: once in general, and once more per call site whose
// argument types say more than the declared parameter types (unannotated
// parameters), in which case the ownership errors that only show up with the
// real argument types are reported at the call.

// aliasRoot says: the object at depth dv inside the value of an expression
// is the object at depth ds inside variable sym.
type aliasRoot struct {
	sym    *sym
	ds, dv int
}

// aliasLink says: the object at depth da inside a is the object at depth db
// inside b.
type aliasLink struct {
	a, b   *sym
	da, db int
}

type aliasPartner struct {
	other         *sym
	dSelf, dOther int
}

const aliasMaxDepth = 4

func clampDepth(d int) int {
	if d < 0 {
		return 0
	}
	if d > aliasMaxDepth {
		return aliasMaxDepth
	}
	return d
}

// sumEnd is one end of a summary fact: a parameter (by index) or a variable
// declared outside the function.
type sumEnd struct {
	param int // -1: outer variable
	sym   *sym
}

type sumEvent struct {
	end    sumEnd
	m      int
	wild   bool
	handle bool // the modified object is a reference-type handle (typed array, buffer)
}

type sumLink struct {
	a, b   sumEnd
	da, db int
}

type sumRet struct {
	end    sumEnd
	ds, dv int
}

// fnSummary is what a call needs to know about a function body.
type fnSummary struct {
	busy, recursed bool
	events         map[sumEvent]bool
	links          map[sumLink]bool
	rets           map[sumRet]bool
	uses           map[*sym]bool
	sentEnds       map[sumEnd]bool
	errs           []string // errors of the sandboxed check
	notes          []string // "value becomes untracked" errors found in the body
	retT           *VType
	deferred       []func()
}

func newSummary() *fnSummary {
	return &fnSummary{
		events:   map[sumEvent]bool{},
		links:    map[sumLink]bool{},
		rets:     map[sumRet]bool{},
		uses:     map[*sym]bool{},
		sentEnds: map[sumEnd]bool{},
	}
}

func (sm *fnSummary) size() int {
	return len(sm.events) + len(sm.links) + len(sm.rets) + len(sm.uses) + len(sm.sentEnds)
}

// aliasFrame collects the summary of one function body being checked.
type aliasFrame struct {
	depth  int // fnDepth of the body
	params map[*sym]int
	sum    *fnSummary
	spec   bool // parameters carry the argument types of one call site
	inline bool // closure literal checked in place (its outer effects already happened)
	noRet  bool // no declared return type
}

func (f *aliasFrame) end(sy *sym) (sumEnd, bool) {
	if i, ok := f.params[sy]; ok {
		return sumEnd{param: i}, true
	}
	if sy.fnDepth < f.depth && isValueSym(sy) && sy.link == nil && sy.poisonOf == nil {
		return sumEnd{param: -1, sym: sy}, true
	}
	return sumEnd{}, false
}

// sbRequest asks the next function body to be checked as a sandbox frame.
type sbRequest struct {
	sum    *fnSummary
	over   []*VType
	idents []*sym
	inline bool
}

// sbTarget identifies a callable body and how to check it.
type sbTarget struct {
	key    interface{} // *FnDecl or *FnExpr
	name   string
	params []Param
	hasRet bool
	scope  *scope
	run    func(c *Checker) *VType // returns the body's return type
}

type sumKey struct {
	key   interface{}
	scope *scope
	sig   string
}

// ---------- types ----------

// aliasType reports whether values of type t are aggregates with value
// semantics whose sharing must be tracked.
func (c *Checker) aliasType(t *VType) bool {
	return c.aliasTypeRec(t, map[string]bool{})
}

func (c *Checker) aliasTypeRec(t *VType, seen map[string]bool) bool {
	if t == nil {
		return true
	}
	switch t.Kind {
	case "ref":
		return c.aliasTypeRec(t.Elem, seen)
	case "list", "map", "set", "struct", "any", "typevar":
		return true
	case "option":
		return c.aliasTypeRec(t.Elem, seen)
	case "result":
		return c.aliasTypeRec(t.Elem, seen) || c.aliasTypeRec(t.Val, seen)
	case "tuple":
		for _, p := range t.Params {
			if c.aliasTypeRec(p, seen) {
				return true
			}
		}
	case "enum":
		if seen[t.Name] {
			return false
		}
		seen[t.Name] = true
		if info := c.enums[t.Name]; info != nil {
			for _, fts := range info.variants {
				for _, ft := range fts {
					if c.aliasTypeRec(ft, seen) {
						return true
					}
				}
			}
		}
	}
	return false
}

// handleType: reference-type storage that is modified in place through any
// handle (never copied by a backend).
func handleType(t *VType) bool {
	if t == nil {
		return false
	}
	if t.Kind == "ref" && t.Elem != nil {
		t = t.Elem
	}
	switch t.Kind {
	case "array", "rawbuf":
		return true
	}
	return false
}

func derefT(t *VType) *VType {
	if t != nil && t.Kind == "ref" && t.Elem != nil {
		return t.Elem
	}
	return t
}

// ---------- links and poison ----------

func (c *Checker) symID(sy *sym) int {
	if sy.id == 0 {
		c.symSeq++
		sy.id = c.symSeq
	}
	return sy.id
}

func (c *Checker) addLink(a *sym, da int, b *sym, db int, span Span) {
	if a == nil || b == nil {
		return
	}
	da, db = clampDepth(da), clampDepth(db)
	if c.symID(a) > c.symID(b) || (a == b && da > db) {
		a, b, da, db = b, a, db, da
	}
	k := aliasLink{a, b, da, db}
	if c.linkSyms == nil {
		c.linkSyms = map[aliasLink]*sym{}
	}
	key := c.linkSyms[k]
	if key == nil {
		kk := k
		key = &sym{name: "\x00link", link: &kk}
		c.linkSyms[k] = key
	}
	if c.moved == nil {
		c.moved = map[*sym]Span{}
	}
	if _, ok := c.moved[key]; !ok {
		c.moved[key] = span
	}
}

func (c *Checker) partners(x *sym) []aliasPartner {
	var out []aliasPartner
	for k := range c.moved {
		l := k.link
		if l == nil {
			continue
		}
		if l.a == x {
			out = append(out, aliasPartner{l.b, l.da, l.db})
		}
		if l.b == x && l.a != x {
			out = append(out, aliasPartner{l.a, l.db, l.da})
		}
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool {
			if out[i].other.id != out[j].other.id {
				return out[i].other.id < out[j].other.id
			}
			if out[i].dSelf != out[j].dSelf {
				return out[i].dSelf < out[j].dSelf
			}
			return out[i].dOther < out[j].dOther
		})
	}
	return out
}

// relate: given x(dx) ≡ y(dy) and x(px) ≡ z(pz), returns the depths of the
// implied y ≡ z relation.
func relate(dx, dy, px, pz int) (int, int) {
	if px >= dx {
		return dy + px - dx, pz
	}
	return dy, pz + dx - px
}

// link records a(da) ≡ b(db) and what it implies through the existing links
// of both.
func (c *Checker) link(a *sym, da int, b *sym, db int, span Span) {
	if a == nil || b == nil {
		return
	}
	pa, pb := c.partners(a), c.partners(b)
	c.addLink(a, da, b, db, span)
	if a == b {
		return
	}
	for _, p := range pa {
		y, z := relate(da, db, p.dSelf, p.dOther)
		if p.other == a {
			// a shares with itself: so does b
			y2, _ := relate(da, db, p.dOther, 0)
			c.addLink(b, y, b, y2, span)
			continue
		}
		if p.other == b {
			continue
		}
		c.addLink(b, y, p.other, z, span)
	}
	for _, p := range pb {
		y, z := relate(db, da, p.dSelf, p.dOther)
		if p.other == b {
			y2, _ := relate(db, da, p.dOther, 0)
			c.addLink(a, y, a, y2, span)
			continue
		}
		if p.other == a {
			continue
		}
		c.addLink(a, y, p.other, z, span)
	}
}

// store is link for a value put into a container/field of `a`: if x already
// shares storage with a, a now holds the same object twice.
func (c *Checker) store(x *sym, dx int, a *sym, da int, span Span) {
	if x == a {
		c.addLink(a, dx, a, da, span)
		return
	}
	for _, p := range c.partners(x) {
		if p.other == a {
			y, z := relate(dx, da, p.dSelf, p.dOther)
			c.addLink(a, y, a, z, span)
		}
	}
	c.link(x, dx, a, da, span)
}

func (c *Checker) unlink(x *sym) {
	extK := (*sym)(nil)
	if c.extShareSyms != nil {
		extK = c.extShareSyms[x]
	}
	for k := range c.moved {
		if (k.link != nil && (k.link.a == x || k.link.b == x)) || k.poisonOf == x || (extK != nil && k == extK) {
			delete(c.moved, k)
		}
	}
}

func (c *Checker) extShareKey(y *sym) *sym {
	if c.extShareSyms == nil {
		c.extShareSyms = map[*sym]*sym{}
	}
	k := c.extShareSyms[y]
	if k == nil {
		k = &sym{name: "\x00extshare", poisonOf: y}
		c.extShareSyms[y] = k
	}
	return k
}

func (c *Checker) markExtShare(y *sym, span Span, why string) {
	if y == nil || !isValueSym(y) {
		return
	}
	for _, f := range c.frames {
		if e, ok := f.end(y); ok && !f.inline {
			f.sum.sentEnds[e] = true
		}
	}
	k := c.extShareKey(y)
	if c.moved == nil {
		c.moved = map[*sym]Span{}
	}
	if _, ok := c.moved[k]; !ok {
		c.moved[k] = span
		if c.extShareWhy == nil {
			c.extShareWhy = map[*sym]string{}
		}
		c.extShareWhy[y] = why
	}
}

func (c *Checker) poisonKey(y *sym) *sym {
	if c.poisonSyms == nil {
		c.poisonSyms = map[*sym]*sym{}
	}
	k := c.poisonSyms[y]
	if k == nil {
		k = &sym{name: "\x00poison", poisonOf: y}
		c.poisonSyms[y] = k
	}
	return k
}

func (c *Checker) poison(y *sym, span Span, why string) {
	if y == nil || !isValueSym(y) {
		return
	}
	k := c.poisonKey(y)
	if c.moved == nil {
		c.moved = map[*sym]Span{}
	}
	if _, ok := c.moved[k]; ok {
		return
	}
	c.moved[k] = span
	if c.poisonWhy == nil {
		c.poisonWhy = map[*sym]string{}
	}
	c.poisonWhy[y] = why
}

// aliasUse is called for every read of a variable.
func (c *Checker) aliasUse(ex *VarExpr, sy *sym) {
	for _, f := range c.frames {
		if e, ok := f.end(sy); ok && e.param < 0 && !f.inline {
			f.sum.uses[sy] = true
		}
	}
	if len(c.poisonSyms) == 0 {
		return
	}
	k := c.poisonSyms[sy]
	if k == nil {
		return
	}
	sp, ok := c.moved[k]
	if !ok {
		return
	}
	delete(c.moved, k)
	c.errAt(ex.GetSpan(), "use of '%s' after %s (line %d); the backends disagree on whether '%s' sees that change. Share it with `&mut`, give one side its own value with copy(...), or assign '%s' again before using it",
		ex.Name, c.poisonWhy[sy], sp.Line, ex.Name, ex.Name)
}

// aliasMutate records an in-place modification of the object at depth m
// inside x (any depth if wild): every variable sharing that object, or
// something inside it, can no longer be used.
func (c *Checker) aliasMutate(x *sym, m int, wild bool, span Span, what string) {
	if x == nil || !isValueSym(x) {
		return
	}
	if len(c.extShareSyms) > 0 {
		if ek := c.extShareSyms[x]; ek != nil {
			if sp, ok := c.moved[ek]; ok {
				delete(c.moved, ek)
				c.errAt(span, "cannot mutate '%s' after %s (line %d); give one side its own value with copy(%s)",
					x.name, c.extShareWhy[x], sp.Line, x.name)
			}
		}
	}
	for _, f := range c.frames {
		if e, ok := f.end(x); ok {
			f.sum.events[sumEvent{end: e, m: clampDepth(m), wild: wild}] = true
		}
	}
	for _, p := range c.partners(x) {
		if p.other == x {
			lo := p.dSelf
			if p.dOther < lo {
				lo = p.dOther
			}
			if (wild || m >= lo) && !c.aliasSlotStore {
				c.poison(x, span, fmt.Sprintf("a value it holds more than once was modified through one of its places%s", what))
			}
			continue
		}
		if !wild && m < p.dSelf {
			continue
		}
		if len(c.extShareSyms) > 0 {
			if ek := c.extShareSyms[p.other]; ek != nil {
				if sp, ok := c.moved[ek]; ok {
					delete(c.moved, ek)
					c.errAt(span, "cannot mutate '%s' because the value it shares with '%s' cannot be modified after %s (line %d); give one side its own value with copy(%s)",
						x.name, p.other.name, c.extShareWhy[p.other], sp.Line, x.name)
				}
			}
		}
		if !c.aliasSlotStore {
			c.poison(p.other, span, fmt.Sprintf("the value it shares with '%s' was modified%s", x.name, what))
		}
		for _, f := range c.frames {
			if _, isX := f.end(x); isX {
				continue
			}
			if e, ok := f.end(p.other); ok {
				f.sum.events[sumEvent{end: e, wild: true}] = true
			}
		}
	}
}

// placeSteps counts the field/index steps of a place expression.
func placeSteps(e Expr) (steps int, deref bool) {
	for {
		switch ex := e.(type) {
		case *FieldExpr:
			steps++
			e = ex.Obj
		case *IndexExpr:
			steps++
			e = ex.Obj
		case *SliceExpr:
			steps++
			e = ex.Obj
		case *UnaryExpr:
			if ex.Op != "*" {
				return steps, deref
			}
			deref = true
			e = ex.Expr
		default:
			return steps, deref
		}
	}
}

// aliasNoteMutation is called (from noteMutation) for every in-place
// modification of a place rooted at variable sy.
func (c *Checker) aliasNoteMutation(place Expr, sy *sym, span Span, kind mutKind, what string) {
	if kind == mutAssignVar || kind == mutArg {
		return
	}
	steps, deref := placeSteps(place)
	var objT *VType
	m, wild := steps, false
	switch kind {
	case mutPlace:
		switch p := place.(type) {
		case *FieldExpr:
			objT = c.exprT[p.Obj]
		case *IndexExpr:
			objT = c.exprT[p.Obj]
		case *SliceExpr:
			objT = c.exprT[p.Obj]
		case *UnaryExpr:
			objT = c.exprT[place]
			m++
		default:
			return // whole-variable assignment: see aliasAssign
		}
		m--
	case mutMethod:
		objT = c.exprT[place]
		if dt := derefT(objT); dt != nil && (dt.Kind == "struct" || dt.Kind == "enum" || ((dt.Kind == "any" || dt.Kind == "typevar") && !mutatingMethods[what])) {
			wild = true
		}
	default:
		objT = c.exprT[place]
		wild = true
	}
	if m < 0 {
		m = 0
	}
	if !c.aliasType(objT) {
		if handleType(objT) {
			for _, f := range c.frames {
				if e, ok := f.end(sy); ok {
					f.sum.events[sumEvent{end: e, handle: true}] = true
				}
			}
		}
		return
	}
	how := ""
	viaRef := deref || c.placeThroughRef(place, sy)
	if viaRef {
		n := 0
		for _, r := range sy.refs {
			if r.capture || r.sym == nil {
				continue
			}
			n++
			c.aliasMutate(r.sym, 0, true, span, how)
		}
		if n > 0 && sy.typ != nil && sy.typ.Kind == "ref" {
			return
		}
	}
	if !viaRef && kind == mutPlace && listSlotStore(place, c.exprT) {
		// Overwriting one element of a list writes into its shared
		// buffer, which every name sharing the list sees on every
		// backend (interp/VM/native share the object, --opt shares the
		// buffer behind copied headers). Partners therefore stay
		// usable; summary events and extShare errors are still raised.
		c.aliasSlotStore = true
		c.aliasMutate(sy, m, wild, span, how)
		c.aliasSlotStore = false
		return
	}
	c.aliasMutate(sy, m, wild, span, how)
}

// listSlotStore: place is x[i] (or a deeper place ending in [i]) where x has
// list type, so the mutation only replaces one slot of the list's buffer.
func listSlotStore(place Expr, types map[Expr]*VType) bool {
	ix, ok := place.(*IndexExpr)
	if !ok {
		return false
	}
	t := types[ix.Obj]
	return t != nil && t.Kind == "list"
}

// ---------- alias roots of expressions ----------

func shiftDown(rs []aliasRoot) []aliasRoot {
	out := make([]aliasRoot, 0, len(rs))
	for _, r := range rs {
		if r.dv > 0 {
			out = append(out, aliasRoot{r.sym, r.ds, r.dv - 1})
		} else {
			out = append(out, aliasRoot{r.sym, clampDepth(r.ds + 1), 0})
		}
	}
	return out
}

func wrapRoots(rs []aliasRoot) []aliasRoot {
	out := make([]aliasRoot, 0, len(rs))
	for _, r := range rs {
		out = append(out, aliasRoot{r.sym, r.ds, clampDepth(r.dv + 1)})
	}
	return out
}

// shareElems: a fresh container holding the elements of the value.
func shareElems(rs []aliasRoot) []aliasRoot {
	return wrapRoots(shiftDown(rs))
}

func dedupRoots(rs []aliasRoot) []aliasRoot {
	if len(rs) < 2 {
		return rs
	}
	seen := map[aliasRoot]bool{}
	out := rs[:0:0]
	for _, r := range rs {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

func (c *Checker) aliasOf(e Expr) []aliasRoot {
	if e == nil {
		return nil
	}
	return c.aliasR[e]
}

func (c *Checker) tailAlias(stmts []Stmt) []aliasRoot {
	if len(stmts) == 0 {
		return nil
	}
	if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
		return c.aliasOf(es.Expr)
	}
	return nil
}

// freshContainerMethods return a new container holding (some of) the
// receiver's elements.
var freshContainerMethods = map[string]bool{
	"filter": true, "map": true, "slice": true, "sorted": true, "sort_by": true, "reversed": true,
	"keys": true, "values": true, "items": true, "entries": true, "enumerate": true, "zip": true,
	"take": true, "skip": true, "drop": true, "concat": true, "flatten": true, "chunks": true,
	"windows": true, "unique": true, "dedup": true, "to_list": true, "to_set": true, "collect": true,
	"union": true, "intersection": true, "difference": true, "flat_map": true, "partition": true,
	"group_by": true, "take_while": true, "skip_while": true, "rev": true, "list": true, "set": true,
	"zip_with": true, "each_slice": true, "sort": true, "reverse": true, "copy_within": true,
}

// pairingFns return a list of tuples around the elements of their operands.
var pairingFns = map[string]bool{"enumerate": true, "zip": true, "items": true, "entries": true}

// aliasExpr is called for every checked expression (after its
// sub-expressions): it applies the aliasing effects of calls and records the
// variables the expression's value shares storage with.
func (c *Checker) aliasExpr(e Expr, t *VType, s *scope) {
	if c.aliasSeen == nil {
		c.aliasSeen = map[Expr]int{}
	}
	if c.aliasSeen[e] == c.aliasGen+1 {
		return
	}
	c.aliasSeen[e] = c.aliasGen + 1
	var rs []aliasRoot
	switch lit := e.(type) {
	case *ListLit:
		for _, el := range lit.Elems {
			c.fnValueEscapes(el, s)
		}
	case *TupleLit:
		for _, el := range lit.Elems {
			c.fnValueEscapes(el, s)
		}
	case *DictLit:
		for _, el := range lit.Values {
			c.fnValueEscapes(el, s)
		}
	}
	if be, ok := e.(*BinaryExpr); ok && be.Op == "<-" {
		// `ch <- v`: the channel holds v until it is received
		var csySent *sym
		if root, _, _ := placeRoot(be.Left); root != nil {
			if csy, found := s.lookup(root.Name); found && isValueSym(csy) {
				csy.isChan = true
				csySent = csy
				if vt := c.exprT[be.Right]; vt == nil || vt.Kind != "ref" {
					if rs := c.aliasOf(be.Right); len(rs) > 0 {
						steps, _ := placeSteps(be.Left)
						c.storeInto(csy, steps+1, rs, e.GetSpan())
					}
				}
			}
		}
		if vt := c.exprT[be.Right]; vt == nil || vt.Kind != "ref" {
			if rs := c.aliasOf(be.Right); len(rs) > 0 {
				isChanObj := func(sy *sym) bool {
					return sy == nil || sy == csySent || sy.isChan || (sy.typ != nil && sy.typ.Kind == "chan")
				}
				for _, r := range rs {
					if isChanObj(r.sym) {
						continue
					}
					c.markExtShare(r.sym, e.GetSpan(), "it was sent over a channel")
					c.poison(r.sym, e.GetSpan(), "it was sent over a channel (so a receiver may modify it)")
					for _, p := range c.partners(r.sym) {
						if p.other == r.sym || isChanObj(p.other) {
							continue
						}
						c.markExtShare(p.other, e.GetSpan(), "a value it shares was sent over a channel")
						c.poison(p.other, e.GetSpan(), "a value it shares was sent over a channel")
					}
				}
			}
		}
	}
	if ce, ok := e.(*CallExpr); ok {
		rs = c.aliasCall(ce, s) // effects happen even when the result is plain
		if rt := c.refinedType(e, t); !c.aliasType(t) || !c.aliasType(rt) {
			rs = nil
		}
	} else if c.aliasType(t) {
		rs = c.aliasCompute(e, t, s)
	}
	if len(rs) > 16 {
		rs = rs[:16]
	}
	if len(rs) == 0 {
		if c.aliasR != nil {
			delete(c.aliasR, e)
		}
		return
	}
	if c.aliasR == nil {
		c.aliasR = map[Expr][]aliasRoot{}
	}
	c.aliasR[e] = rs
}

func (c *Checker) aliasCompute(e Expr, t *VType, s *scope) []aliasRoot {
	switch ex := e.(type) {
	case *VarExpr:
		sy, ok := s.lookup(ex.Name)
		if !ok || !isValueSym(sy) || sy.decl != nil {
			return nil
		}
		if sy.typ != nil && sy.typ.Kind == "ref" && len(sy.refs) > 0 {
			var out []aliasRoot
			for _, r := range sy.refs {
				if r.sym != nil && !r.capture {
					out = append(out, aliasRoot{r.sym, 0, 0})
				}
			}
			if len(out) > 0 {
				return out
			}
		}
		return []aliasRoot{{sy, 0, 0}}
	case *FieldExpr:
		return shiftDown(c.aliasOf(ex.Obj))
	case *IndexExpr:
		return shiftDown(c.aliasOf(ex.Obj))
	case *SliceExpr:
		return shareElems(c.aliasOf(ex.Obj))
	case *TryPropExpr:
		return shiftDown(c.aliasOf(ex.Expr))
	case *UnaryExpr:
		switch ex.Op {
		case "*":
			return c.aliasOf(ex.Expr)
		case "&", "&mut":
			// the operand of a borrow is a place that is not itself checked
			// as an expression
			return c.aliasPlace(ex.Expr, s)
		}
		return nil
	case *ListLit:
		var out []aliasRoot
		for _, el := range ex.Elems {
			out = append(out, wrapRoots(c.aliasOf(el))...)
		}
		return out
	case *TupleLit:
		var out []aliasRoot
		for _, el := range ex.Elems {
			out = append(out, wrapRoots(c.aliasOf(el))...)
		}
		return out
	case *DictLit:
		var out []aliasRoot
		for _, el := range ex.Values {
			out = append(out, wrapRoots(c.aliasOf(el))...)
		}
		return out
	case *IfExpr:
		return dedupRoots(append(append([]aliasRoot{}, c.tailAlias(ex.Then)...), c.tailAlias(ex.Else)...))
	case *BlockExpr:
		return c.tailAlias(ex.Stmts)
	case *MatchExpr:
		var out []aliasRoot
		for _, arm := range ex.Arms {
			out = append(out, c.aliasOf(arm.Body)...)
		}
		return dedupRoots(out)
	case *BinaryExpr:
		switch ex.Op {
		case "+":
			return append(shareElems(c.aliasOf(ex.Left)), shareElems(c.aliasOf(ex.Right))...)
		case "??", "||", "&&", "or", "and":
			return dedupRoots(append(append([]aliasRoot{}, shiftDown(c.aliasOf(ex.Left))...), c.aliasOf(ex.Right)...))
		}
		return nil
	case *RecvExpr:
		// a received value leaves the channel: it shares storage with whatever
		// was sent, not with the channel
		var out []aliasRoot
		for _, r := range c.aliasPlace(ex.Ch, s) {
			for _, p := range c.partners(r.sym) {
				if p.other != r.sym && p.dSelf > r.ds {
					out = append(out, aliasRoot{p.other, p.dOther, p.dSelf - r.ds - 1})
				}
			}
		}
		return dedupRoots(out)
	case *AssignExpr:
		return nil
	}
	return nil
}

// ---------- bindings ----------

// bindRoots links a freshly bound variable to what its initial value shares.
func (c *Checker) bindRoots(h *sym, roots []aliasRoot, span Span) {
	if h == nil || len(roots) == 0 || !isValueSym(h) {
		return
	}
	if h.typ != nil && h.typ.Kind == "ref" {
		return // a reference is tracked by the borrow rules
	}
	if !c.aliasType(h.typ) {
		return
	}
	for i, r := range roots {
		if r.sym == h {
			continue
		}
		c.link(r.sym, r.ds, h, r.dv, span)
		for _, q := range roots[:i] {
			if q.sym == r.sym {
				// the same object reaches the value along two paths
				a, b := relate(q.ds, q.dv, r.ds, r.dv)
				c.addLink(h, a, h, b, span)
			}
		}
	}
}

func (c *Checker) aliasLet(h *sym, value Expr, span Span) {
	if value == nil {
		return
	}
	c.bindRoots(h, c.aliasOf(value), span)
}

// aliasAssign handles `target op= value` after both sides were checked.
func (c *Checker) aliasAssign(ex *AssignExpr, s *scope) {
	roots := c.aliasOf(ex.Value)
	if vt := c.exprT[ex.Value]; vt != nil && vt.Kind == "ref" {
		roots = nil
	}
	span := ex.GetSpan()
	c.fnValueEscapes(ex.Value, s)
	if ve, ok := ex.Target.(*VarExpr); ok {
		sy, found := s.lookup(ve.Name)
		if !found || !isValueSym(sy) {
			return
		}
		if sy.typ != nil && sy.typ.Kind == "ref" {
			return
		}
		if ex.Op != "=" {
			if c.aliasType(sy.typ) {
				c.aliasMutate(sy, 0, false, span, "")
				for _, r := range roots {
					if r.sym != sy {
						c.link(r.sym, r.ds, sy, r.dv, span)
					}
				}
			}
			return
		}
		// a new value: what the old one shared no longer concerns sy, except
		// through a new value derived from the old one
		olds := c.partners(sy)
		c.unlink(sy)
		for _, f := range c.frames {
			if e, ok := f.end(sy); ok && e.param < 0 && !f.inline {
				// an outer variable gets a new value: its sharers go stale
				f.sum.events[sumEvent{end: e, wild: true}] = true
			}
		}
		var rest []aliasRoot
		for _, r := range roots {
			if r.sym != sy {
				rest = append(rest, r)
				continue
			}
			for _, p := range olds {
				if p.other == sy {
					continue
				}
				y, z := relate(r.ds, r.dv, p.dSelf, p.dOther)
				c.addLink(sy, y, p.other, z, span)
			}
		}
		c.bindRoots(sy, rest, span)
		return
	}
	if len(roots) == 0 || c.elem.swap[ex] {
		return // (a recognised swap stores no value twice: see markSwaps)
	}
	root, _, _ := placeRoot(ex.Target)
	if root == nil {
		return
	}
	sy, found := s.lookup(root.Name)
	if !found || !isValueSym(sy) {
		return
	}
	steps, _ := placeSteps(ex.Target)
	c.storeInto(sy, steps, roots, span)
}

// storeInto links a value stored at depth `depth` inside variable a.
func (c *Checker) storeInto(a *sym, depth int, roots []aliasRoot, span Span) {
	targets := []*sym{a}
	if a.typ != nil && a.typ.Kind == "ref" && len(a.refs) > 0 {
		targets = nil
		for _, r := range a.refs {
			if r.sym != nil && !r.capture {
				targets = append(targets, r.sym)
			}
		}
	}
	for _, tg := range targets {
		for i, r := range roots {
			c.store(r.sym, r.ds, tg, depth+r.dv, span)
			for _, q := range roots[:i] {
				if q.sym == r.sym && q.sym != tg {
					x, y := relate(q.ds, q.dv, r.ds, r.dv)
					c.addLink(tg, depth+x, tg, depth+y, span)
				}
			}
		}
	}
}

// aliasFor binds a loop variable to the elements of the iterated value.
func (c *Checker) aliasFor(lv *sym, iter Expr, span Span) {
	c.unlink(lv)
	c.bindRoots(lv, shiftDown(c.aliasOf(iter)), span)
}

// aliasPat binds a pattern variable to (part of) the matched value.
func (c *Checker) aliasPat(psy *sym, span Span) {
	if len(c.patAlias) == 0 {
		return
	}
	var rs []aliasRoot
	for _, r := range c.patAlias {
		rs = append(rs, aliasRoot{r.sym, r.ds, 0})
	}
	c.bindRoots(psy, rs, span)
}

// ---------- loops ----------

// aliasLoopRepass re-checks a loop body when its first pass created sharing
// that the next iteration starts with (the back edge of the loop).
func (c *Checker) aliasLoopRepass(lf *loopFrame, body func()) {
	if c.repassDepth >= 2 {
		return
	}
	end := unionMoved(c.moved, lf.contMoved)
	fresh := false
	for k := range end {
		if k.link == nil && k.poisonOf == nil {
			continue
		}
		if _, was := lf.before[k]; was {
			continue
		}
		// only facts about variables that outlive one iteration matter
		if k.link != nil {
			if c.outlivesLoop(k.link.a, lf) && c.outlivesLoop(k.link.b, lf) {
				fresh = true
			}
		} else if c.outlivesLoop(k.poisonOf, lf) {
			fresh = true
		}
		if fresh {
			break
		}
	}
	if !fresh {
		return
	}
	start := unionMoved(lf.before, nil)
	if start == nil {
		start = map[*sym]Span{}
	}
	for k, sp := range end {
		if k.link != nil || k.poisonOf != nil {
			if _, ok := start[k]; !ok {
				start[k] = sp
			}
		}
	}
	firstEnd := c.moved
	c.moved = start
	n := len(c.errors)
	c.repassDepth++
	c.aliasGen++
	c.repassed = true
	body()
	c.repassDepth--
	c.moved = unionMoved(firstEnd, c.moved)
	// keep only the errors the first pass did not already report
	have := map[string]bool{}
	for _, e := range c.errors[:n] {
		have[e] = true
	}
	kept := c.errors[:n]
	for _, e := range c.errors[n:] {
		if !have[e] {
			have[e] = true
			kept = append(kept, e)
		}
	}
	c.errors = kept
}

func (c *Checker) outlivesLoop(sy *sym, lf *loopFrame) bool {
	return sy != nil && sy.scope != nil && sy.scope.encloses(lf.outer)
}

// ---------- function bodies ----------

// aliasEnterBody is called when a function/closure body starts being checked
// (its parameters are defined in s).
func (c *Checker) aliasEnterBody(s *scope, params []Param, hasRet bool) *aliasFrame {
	req := c.sbNext
	c.sbNext = nil
	if req == nil {
		return nil
	}
	f := &aliasFrame{depth: c.fnDepth + 1, params: map[*sym]int{}, sum: req.sum, inline: req.inline, noRet: !hasRet}
	for i, prm := range params {
		psy := s.vars[prm.Name]
		if psy == nil {
			continue
		}
		f.params[psy] = i
		if i < len(req.over) && req.over[i] != nil && (prm.Type == nil || psy.typ == nil || psy.typ.Kind == "any") {
			psy.typ = req.over[i]
			f.spec = true
		}
		if i < len(req.idents) && req.idents[i] != nil {
			id := req.idents[i]
			psy.decl, psy.fnExpr, psy.fnScope, psy.identKnown = id.decl, id.fnExpr, id.fnScope, true
			f.spec = true
		}
	}
	c.frames = append(c.frames, f)
	return f
}

// aliasExitPoint records what a body shares on the way out (at a `return`
// or at its end): links between parameters / outer variables, and what the
// returned value shares with them.
func (c *Checker) aliasExitPoint(f *aliasFrame, value Expr) {
	if f == nil {
		return
	}
	for k := range c.moved {
		l := k.link
		if l == nil {
			continue
		}
		ea, oka := f.end(l.a)
		eb, okb := f.end(l.b)
		if oka && okb && !(f.inline && ea.param < 0 && eb.param < 0) {
			f.sum.links[sumLink{ea, eb, l.da, l.db}] = true
		}
	}
	if value == nil {
		return
	}
	for _, r := range c.aliasOf(value) {
		if e, ok := f.end(r.sym); ok {
			f.sum.rets[sumRet{e, r.ds, r.dv}] = true
			continue
		}
		for _, p := range c.partners(r.sym) {
			if e, ok := f.end(p.other); ok {
				y, z := relate(r.ds, r.dv, p.dSelf, p.dOther)
				f.sum.rets[sumRet{e, clampDepth(z), clampDepth(y)}] = true
			}
		}
	}
	if f.spec && f.noRet {
		if t := c.exprT[value]; t != nil && t.Kind != "any" && c.untrackable(t) {
			f.sum.notes = append(f.sum.notes, fmt.Sprintf("it returns a value of type %s but declares no return type, so the checker would lose track of it; add a return type annotation (at %s)", t, value.GetSpan().String()))
		}
	}
}

func (c *Checker) aliasExitBody(f *aliasFrame, body []Stmt, s *scope) {
	var tail Expr
	if len(body) > 0 {
		if es, ok := body[len(body)-1].(*ExprStmt); ok {
			tail = es.Expr
		}
	}
	if tail != nil {
		c.fnValueEscapes(tail, s)
	}
	if f == nil {
		return
	}
	c.aliasExitPoint(f, tail)
	c.frames = c.frames[:len(c.frames)-1]
}

// aliasReturn is called for `return value` statements.
func (c *Checker) aliasReturn(value Expr, s *scope) {
	if value != nil {
		c.fnValueEscapes(value, s)
	}
	if n := len(c.frames); n > 0 {
		if f := c.frames[n-1]; f.depth == c.fnDepth {
			c.aliasExitPoint(f, value)
		}
	}
}

// untrackable: a value of this type is move-only or owns a destructor (the
// rules that must not be lost by dropping a type annotation).
func (c *Checker) untrackable(t *VType) bool {
	if t == nil {
		return false
	}
	return c.holdsMutRef(t) || c.dropDeep(t) || c.ownsDrop(t)
}

// ---------- summaries ----------

func (c *Checker) summaryFor(t *sbTarget, over []*VType, idents []*sym) *fnSummary {
	var sb strings.Builder
	for i := range over {
		if over[i] != nil {
			fmt.Fprintf(&sb, "%d:%s;", i, over[i].String())
		}
	}
	for i := range idents {
		if idents[i] != nil {
			fmt.Fprintf(&sb, "%d=%p/%p/%p;", i, idents[i].decl, idents[i].fnExpr, idents[i].fnScope)
		}
	}
	k := sumKey{t.key, t.scope, sb.String()}
	if c.summaries == nil {
		c.summaries = map[sumKey]*fnSummary{}
	}
	if sm := c.summaries[k]; sm != nil {
		if sm.busy {
			sm.recursed = true
		}
		return sm
	}
	if c.sbDepth >= 24 || c.sbCount >= 6000 {
		return nil
	}
	if k.sig != "" {
		if c.specCount == nil {
			c.specCount = map[interface{}]int{}
		}
		if c.specCount[t.key] >= 12 {
			return nil
		}
		c.specCount[t.key]++
	}
	sm := newSummary()
	sm.busy = true
	c.summaries[k] = sm
	for iter := 0; iter < 3; iter++ {
		sm.recursed = false
		before := sm.size()
		c.runSandbox(t, over, idents, sm)
		if !sm.recursed || sm.size() == before {
			break
		}
	}
	sm.busy = false
	return sm
}

// runSandbox checks the body of t with a clean checker state, collecting its
// summary into sm; nothing it reports or records reaches the real check.
func (c *Checker) runSandbox(t *sbTarget, over []*VType, idents []*sym, sm *fnSummary) {
	keep := *c
	c.errors = nil
	c.types, c.patTypes, c.taints = nil, nil, nil
	c.exprT = map[Expr]*VType{}
	c.refs = map[Expr][]refRoot{}
	c.mixed, c.refined, c.voidStmts, c.callMoves = nil, nil, nil, nil
	c.aliasR, c.aliasSeen, c.aliasGen = nil, nil, 0
	c.moved, c.loops, c.loopDepth = nil, nil, 0
	c.fnDepth = t.scope.fnDepth
	c.retStack, c.retInfer, c.yieldInfer, c.generics = nil, nil, nil, nil
	c.capStack, c.parFrames, c.fnBounds, c.fxStack = nil, nil, nil, nil
	c.pendingFx, c.deferred, c.patRefs, c.patAlias = nil, nil, nil, nil
	c.unsafeDepth, c.repassDepth = 0, 0
	c.freedArenas = map[int]bool{}
	c.frames = nil
	c.spawnFrames = nil
	c.fieldReadSym, c.fieldReadPath = nil, ""
	c.exprFnTargets = nil
	c.stmtPos = nil
	c.allowAnyIf = false
	c.fnParamHints = nil
	c.patNoMove, c.patMoveBinds = false, 0
	c.sbDepth++
	c.sbCount++
	c.sbNext = &sbRequest{sum: sm, over: over, idents: idents}
	retT := t.run(c)
	c.sbNext = nil
	sm.retT = retT
	sm.errs = c.errors
	sm.deferred = c.deferred
	seq, cnt, spec, sums := c.symSeq, c.sbCount, c.specCount, c.summaries
	links, poisons, why := c.linkSyms, c.poisonSyms, c.poisonWhy
	extSyms, extWhy := c.extShareSyms, c.extShareWhy
	fx := c.fx
	*c = keep
	c.symSeq, c.sbCount, c.specCount, c.summaries = seq, cnt, spec, sums
	c.linkSyms, c.poisonSyms, c.poisonWhy = links, poisons, why
	c.extShareSyms, c.extShareWhy = extSyms, extWhy
	if c.fx == nil {
		c.fx = fx
	}
}

// targetOfDecl / targetOfFnExpr describe a callable body.
func (c *Checker) targetOfDecl(d *FnDecl, sc *scope) *sbTarget {
	if d == nil || d.Body == nil {
		return nil
	}
	if sc == nil {
		sc = c.fnScope[d]
	}
	if sc == nil {
		return nil
	}
	return &sbTarget{key: d, name: d.Name, params: d.Params, hasRet: d.RetType != nil, scope: sc, run: func(c *Checker) *VType {
		return c.checkFnBody(d.Params, d.RetType, d.Generics, d.Body, sc, d.GetSpan())
	}}
}

func (c *Checker) targetOfFnExpr(fe *FnExpr, sc *scope) *sbTarget {
	if fe == nil || sc == nil {
		return nil
	}
	name := fe.Name
	if name == "" {
		name = "closure"
	}
	return &sbTarget{key: fe, name: name, params: fe.Params, hasRet: fe.RetType != nil, scope: sc, run: func(c *Checker) *VType {
		var old *sym
		had := false
		if fe.Name != "" {
			old, had = sc.vars[fe.Name]
		}
		ft := c.checkFnExpr(fe, sc)
		if fe.Name != "" {
			if had {
				sc.vars[fe.Name] = old
			} else {
				delete(sc.vars, fe.Name)
			}
		}
		if ft != nil && ft.Kind == "fn" {
			return ft.Ret
		}
		return tAny
	}}
}

// fnIdentOf returns a symbol carrying the identity of the function value e
// (a closure literal, or a variable known to hold one / a named function).
func (c *Checker) fnIdentOf(e Expr, s *scope) *sym {
	switch x := e.(type) {
	case *FnExpr:
		return &sym{fnExpr: x, fnScope: s}
	case *VarExpr:
		if sy, ok := s.lookup(x.Name); ok {
			if sy.decl != nil || sy.fnExpr != nil {
				return sy
			}
		}
	}
	return nil
}

func (c *Checker) targetOfSym(sy *sym) *sbTarget {
	if sy == nil {
		return nil
	}
	if sy.decl != nil {
		return c.targetOfDecl(sy.decl, sy.fnScope)
	}
	if sy.fnExpr != nil {
		return c.targetOfFnExpr(sy.fnExpr, sy.fnScope)
	}
	return nil
}

func (c *Checker) targetsOfSym(sy *sym) []*sbTarget {
	if sy == nil {
		return nil
	}
	if t := c.targetOfSym(sy); t != nil {
		return []*sbTarget{t}
	}
	return sy.fnTargets
}

func mergeFnTargets(a, b []*sbTarget) []*sbTarget {
	if len(b) == 0 {
		return a
	}
	out := append([]*sbTarget{}, a...)
	seen := map[interface{}]bool{}
	for _, t := range out {
		if t != nil {
			seen[t.key] = true
		}
	}
	for _, t := range b {
		if t != nil && !seen[t.key] {
			seen[t.key] = true
			out = append(out, t)
		}
	}
	return out
}

func (c *Checker) recordExprFnTargets(e Expr, ts []*sbTarget) {
	if e == nil || len(ts) == 0 {
		return
	}
	if c.exprFnTargets == nil {
		c.exprFnTargets = map[Expr][]*sbTarget{}
	}
	c.exprFnTargets[e] = ts
}

func (c *Checker) fnTargetsOf(e Expr, s *scope) []*sbTarget {
	if e == nil {
		return nil
	}
	if c.exprFnTargets != nil {
		if ts := c.exprFnTargets[e]; len(ts) > 0 {
			return ts
		}
	}
	switch x := e.(type) {
	case *FnExpr:
		if t := c.targetOfFnExpr(x, s); t != nil {
			return []*sbTarget{t}
		}
	case *VarExpr:
		if s != nil {
			if sy, ok := s.lookup(x.Name); ok {
				return c.targetsOfSym(sy)
			}
		}
	case *IfExpr:
		return mergeFnTargets(c.tailFnTargets(x.Then, s), c.tailFnTargets(x.Else, s))
	case *BlockExpr:
		return c.tailFnTargets(x.Stmts, s)
	case *MatchExpr:
		var out []*sbTarget
		for _, arm := range x.Arms {
			out = mergeFnTargets(out, c.fnTargetsOf(arm.Body, s))
		}
		return out
	}
	return nil
}

func (c *Checker) tailFnTargets(stmts []Stmt, s *scope) []*sbTarget {
	if len(stmts) == 0 {
		return nil
	}
	if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
		return c.fnTargetsOf(es.Expr, s)
	}
	return nil
}

// ---------- calls ----------

// isOwnershipErr: errors of the ownership rules (as opposed to type errors,
// which a sandboxed re-check with concrete argument types must not report:
// dynamically typed code stays dynamically checked).
func isOwnershipErr(msg string) bool {
	for _, k := range []string{
		"moved", "cannot move", "borrow", "cannot mutate", "cannot assign to immutable", "cannot assign through immutable",
		"mutating method", "inside par for", "inside spawn", "sent over a channel", "dangling", "after the value it shares",
		"holds more than once", "passed by value", "lose track", "not declared `mut`", "unknown identity", "another iteration",
	} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

// stripPos splits "file:line:col: msg" into position and message.
func stripPos(e string) (pos, msg string) {
	if i := strings.Index(e, ": "); i >= 0 {
		return e[:i], e[i+2:]
	}
	return "", e
}

func (c *Checker) reportSpecErrs(ex *CallExpr, name string, gen, spec *fnSummary) {
	if spec == nil {
		return
	}
	have := map[string]bool{}
	if gen != nil {
		for _, e := range gen.errs {
			have[e] = true
		}
	}
	n := 0
	emit := func(e string) {
		if have[e] {
			return
		}
		have[e] = true
		pos, msg := stripPos(e)
		if !isOwnershipErr(msg) || n >= 3 {
			return
		}
		n++
		c.errAt(ex.GetSpan(), "in this call to '%s': %s (in '%s' at %s, checked with the types of these arguments)", name, msg, name, pos)
	}
	for _, e := range spec.errs {
		emit(e)
	}
	for _, e := range spec.notes {
		if !have[e] && n < 3 {
			have[e] = true
			n++
			c.errAt(ex.GetSpan(), "in this call to '%s': %s", name, e)
		}
	}
	if len(spec.deferred) > 0 {
		span := ex.GetSpan()
		ds := spec.deferred
		c.deferred = append(c.deferred, func() {
			n0 := len(c.errors)
			for _, d := range ds {
				d()
			}
			late := append([]string{}, c.errors[n0:]...)
			c.errors = c.errors[:n0]
			for _, e := range late {
				pos, msg := stripPos(e)
				c.errAt(span, "in this call to '%s': %s (in '%s' at %s, checked with the types of these arguments)", name, msg, name, pos)
			}
		})
	}
}

// interestingArg: an argument type that tells an unannotated parameter
// something the ownership rules need.
func (c *Checker) interestingArg(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "any", "typevar", "none", "void", "arena", "module", "structtype", "enumtype", "int", "float", "bool", "string", "error":
		return false
	}
	return true
}

// aliasUserCall applies the summary of a resolved callee to a call. args are
// the argument expressions in parameter order (the receiver first for a
// method). It returns what the result shares.
func (c *Checker) aliasUserCall(ex *CallExpr, s *scope, t *sbTarget, args []Expr, recv bool) []aliasRoot {
	if t == nil {
		return nil
	}
	c.callResolved = true
	gen := c.summaryFor(t, nil, nil)
	sum := gen
	if len(args) == len(t.params) {
		var over []*VType
		var idents []*sym
		any := false
		for i, a := range args {
			over = append(over, nil)
			idents = append(idents, nil)
			at := c.refinedType(a, c.exprT[a])
			untyped := t.params[i].Type == nil
			if (untyped || (i == 0 && t.params[i].Name == "self")) && c.interestingArg(at) && at.Kind != "fn" {
				over[i] = at
				any = true
			}
			if at == nil || at.Kind == "fn" || at.Kind == "any" {
				if id := c.fnIdentOf(a, s); id != nil {
					idents[i] = id
					any = true
				}
			}
		}
		if any {
			if sp := c.summaryFor(t, over, idents); sp != nil {
				if !sp.busy {
					c.reportSpecErrs(ex, t.name, gen, sp)
				}
				sum = sp
			}
		}
	}
	if sum == nil {
		return c.aliasUnknownCall(ex, args)
	}
	if !t.hasRet && !sum.busy && sum.retT != nil && sum.retT.Kind != "any" && sum.retT.Kind != "typevar" && !c.mayHoldRef(sum.retT, true) {
		// no declared return type, but the body returns a value that cannot
		// carry a reference: the result does not borrow from the arguments
		c.setRefs(ex, nil)
	}
	return c.applySummary(ex, s, t.name, sum, args, false, recv)
}

// endRoots maps a summary end to caller-side roots: (variable, depth inside
// it, depth inside the argument value).
func (c *Checker) endRoots(e sumEnd, args []Expr) []aliasRoot {
	if e.param < 0 {
		return []aliasRoot{{e.sym, 0, 0}}
	}
	if e.param >= len(args) {
		return nil
	}
	return c.aliasOf(args[e.param])
}

func (c *Checker) applySummary(ex *CallExpr, s *scope, name string, sum *fnSummary, args []Expr, inline, recv bool) []aliasRoot {
	span := ex.GetSpan()
	// what the callee reads
	if !inline {
		uses := make([]*sym, 0, len(sum.uses))
		for sy := range sum.uses {
			uses = append(uses, sy)
		}
		sort.Slice(uses, func(i, j int) bool { return c.symID(uses[i]) < c.symID(uses[j]) })
		for _, sy := range uses {
			for _, pf := range c.parFrames {
				if pf.calleeUses == nil {
					pf.calleeUses = map[*sym]Span{}
				}
				if _, seen := pf.calleeUses[sy]; !seen {
					pf.calleeUses[sy] = span
				}
			}
			for _, f := range c.frames {
				if e, ok := f.end(sy); ok && e.param < 0 && !f.inline {
					f.sum.uses[sy] = true
				}
			}
			if k := c.poisonSyms[sy]; k != nil {
				if sp, ok := c.moved[k]; ok {
					delete(c.moved, k)
					c.errAt(span, "'%s' uses '%s' after %s (line %d); the backends disagree on whether '%s' sees that change. Share it with `&mut`, give one side its own value with copy(...), or assign '%s' again first",
						name, sy.name, c.poisonWhy[sy], sp.Line, sy.name, sy.name)
				}
			}
		}
	}
	// links first, then modifications (a modification may follow the link)
	links := make([]sumLink, 0, len(sum.links))
	for l := range sum.links {
		links = append(links, l)
	}
	sort.Slice(links, func(i, j int) bool { return fmt.Sprint(links[i]) < fmt.Sprint(links[j]) })
	for _, l := range links {
		if inline && l.a.param < 0 && l.b.param < 0 {
			continue
		}
		ra, rb := c.endRoots(l.a, args), c.endRoots(l.b, args)
		for _, x := range ra {
			for _, y := range rb {
				// param depth da ≡ x.sym at ...
				xd, extraB := depthIn(x, l.da)
				yd, extraA := depthIn(y, l.db)
				if x.sym == y.sym {
					c.addLink(x.sym, xd+extraA, y.sym, yd+extraB, span)
					continue
				}
				c.link(x.sym, xd+extraA, y.sym, yd+extraB, span)
			}
		}
	}
	events := make([]sumEvent, 0, len(sum.events))
	for e := range sum.events {
		events = append(events, e)
	}
	sort.Slice(events, func(i, j int) bool { return fmt.Sprint(events[i]) < fmt.Sprint(events[j]) })
	for _, e := range events {
		if e.end.param < 0 {
			if !inline && !e.handle {
				c.aliasMutate(e.end.sym, e.m, e.wild, span, fmt.Sprintf(" by '%s'", name))
			}
			continue
		}
		if e.end.param >= len(args) {
			continue
		}
		arg := args[e.end.param]
		at := c.exprT[arg]
		// a method receiver is modified in place on every backend
		byRef := (at != nil && at.Kind == "ref") || (recv && e.end.param == 0)
		if e.handle {
			// in-place write to a reference-type handle: visible to the caller on
			// every backend, so the caller's binding must allow it
			if !byRef && handleType(at) {
				c.handleArgMutation(arg, s, name)
			}
			continue
		}
		if handleType(at) {
			c.handleArgMutation(arg, s, name)
			continue
		}
		for _, r := range c.aliasOf(arg) {
			if byRef {
				c.aliasMutate(r.sym, r.ds+e.m, e.wild || r.dv > 0, span, fmt.Sprintf(" by '%s'", name))
				continue
			}
			if !e.wild && e.m < r.dv {
				continue // only a temporary around the shared object was modified
			}
			c.aliasMutate(r.sym, r.ds, true, span, fmt.Sprintf(" by '%s'", name))
			c.poison(r.sym, span, fmt.Sprintf("it was passed by value to '%s', which modifies its parameter in place", name))
			for _, f := range c.frames {
				if fe, ok := f.end(r.sym); ok {
					f.sum.events[sumEvent{end: fe, wild: true}] = true
				}
			}
		}
	}
	// channel-sent parameters
	if len(sum.sentEnds) > 0 {
		for se := range sum.sentEnds {
			for _, x := range c.endRoots(se, args) {
				if x.sym == nil || x.sym.isChan || (x.sym.typ != nil && x.sym.typ.Kind == "chan") {
					continue
				}
				c.markExtShare(x.sym, span, fmt.Sprintf("it was sent over a channel in '%s'", name))
				c.poison(x.sym, span, fmt.Sprintf("it was sent over a channel in '%s'", name))
				for _, p := range c.partners(x.sym) {
					if p.other == x.sym || p.other.isChan || (p.other.typ != nil && p.other.typ.Kind == "chan") {
						continue
					}
					c.markExtShare(p.other, span, fmt.Sprintf("a value it shares was sent over a channel in '%s'", name))
					c.poison(p.other, span, fmt.Sprintf("a value it shares was sent over a channel in '%s'", name))
				}
			}
		}
	}
	// the result
	var out []aliasRoot
	rets := make([]sumRet, 0, len(sum.rets))
	for r := range sum.rets {
		rets = append(rets, r)
	}
	sort.Slice(rets, func(i, j int) bool { return fmt.Sprint(rets[i]) < fmt.Sprint(rets[j]) })
	for _, r := range rets {
		for _, x := range c.endRoots(r.end, args) {
			xd, extra := depthIn(x, r.ds)
			out = append(out, aliasRoot{x.sym, clampDepth(xd), clampDepth(r.dv + extra)})
		}
	}
	return dedupRoots(out)
}

// depthIn converts "depth d inside the argument value" into a depth inside
// the root variable x.sym; when the value is a temporary wrapped around the
// shared object (x.dv > d), extra is how much deeper the other side sits.
func depthIn(x aliasRoot, d int) (depth, extra int) {
	if d >= x.dv {
		return x.ds + d - x.dv, 0
	}
	return x.ds, x.dv - d
}

// handleArgMutation: a callee writes into a typed array / buffer argument.
func (c *Checker) handleArgMutation(arg Expr, s *scope, name string) {
	root, _, deref := placeRoot(arg)
	if root == nil || deref {
		return
	}
	sy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(sy) || sy.mutable || sy.isParam {
		return
	}
	if c.placeThroughRef(arg, sy) {
		return
	}
	c.errAt(arg.GetSpan(), "cannot pass '%s' to '%s', which writes into it: '%s' is not declared `mut` (declare it with 'let mut %s')", root.Name, name, root.Name, root.Name)
}

// aliasUnknownCall: a call whose callee cannot be resolved (a function value
// of unknown identity, a function of an imported module): its result may
// share storage with any argument.
func (c *Checker) aliasUnknownCall(ex *CallExpr, args []Expr) []aliasRoot {
	var out []aliasRoot
	for _, a := range args {
		if t := c.exprT[a]; t != nil && t.Kind == "fn" {
			continue
		}
		for _, r := range c.aliasOf(a) {
			out = append(out, aliasRoot{r.sym, r.ds, 0})
		}
	}
	return dedupRoots(out)
}

// userMethodMutates: some user struct declares a self-modifying method with
// this name (used for receivers whose type is not known).
func (c *Checker) userMethodMutates(name string) bool {
	for _, ms := range c.methodDecls {
		if d := ms[name]; d != nil && name != "drop" && c.paramMutated(d, 0) {
			return true
		}
	}
	return false
}

func (c *Checker) userMethodNamed(name string) bool {
	for _, ms := range c.methodDecls {
		if ms[name] != nil {
			return true
		}
	}
	return false
}

// aliasCall applies the aliasing effects of a call (after the callee, the
// receiver and the arguments were checked) and returns what its result
// shares storage with.
func (c *Checker) aliasCall(ex *CallExpr, s *scope) []aliasRoot {
	c.callResolved = false
	out := c.aliasCallInner(ex, s)
	if !c.callResolved {
		// the callee is not a function whose body was checked with these
		// arguments: a function value handed to it must be safe to call with
		// by-value arguments
		for _, a := range ex.Args {
			c.fnValueEscapes(a, s)
		}
	}
	return out
}

func (c *Checker) aliasCallInner(ex *CallExpr, s *scope) []aliasRoot {
	span := ex.GetSpan()
	wrapArgs := func() []aliasRoot {
		var out []aliasRoot
		for _, a := range ex.Args {
			if t := c.exprT[a]; t != nil && t.Kind == "ref" {
				continue
			}
			out = append(out, wrapRoots(c.aliasOf(a))...)
		}
		return out
	}
	switch fn := ex.Fn.(type) {
	case *FnExpr:
		// immediately invoked closure (comprehensions desugar to this); its body
		// was just checked in place
		if sum := c.inlineSums[fn]; sum != nil {
			return c.applySummary(ex, s, "closure", sum, ex.Args, true, false)
		}
		return c.aliasUnknownCall(ex, ex.Args)
	case *VarExpr:
		sy, found := s.lookup(fn.Name)
		if _, isStruct := c.structs[fn.Name]; isStruct && (!found || (sy.typ != nil && sy.typ.Kind == "structtype")) {
			c.untrackedStore(ex, s)
			return wrapArgs()
		}
		if !found || sy.builtin {
			switch fn.Name {
			case "some", "Some", "ok", "Ok", "err", "Err":
				return wrapArgs()
			}
		}
		if !found {
			return nil
		}
		if sy.builtin {
			switch fn.Name {
			case "copy", "__range", "__range_incl", "range", "len", "str", "int", "float", "print", "println", "type", "typeof":
				return nil
			case "dbg", "min", "max":
				return c.aliasUnknownCall(ex, ex.Args)
			}
			var out []aliasRoot
			for _, a := range ex.Args {
				rs := shareElems(c.aliasOf(a))
				if pairingFns[fn.Name] {
					rs = wrapRoots(rs) // a list of tuples around the elements
				}
				out = append(out, rs...)
			}
			return out
		}
		if sy.typ != nil && sy.typ.Kind == "structtype" {
			return wrapArgs()
		}
		if targets := c.targetsOfSym(sy); len(targets) > 0 {
			if len(targets) == 1 {
				t := targets[0]
				t.name = fn.Name
				return c.aliasUserCall(ex, s, t, ex.Args, false)
			}
			var out []aliasRoot
			for _, t := range targets {
				out = append(out, c.aliasUserCall(ex, s, t, ex.Args, false)...)
			}
			return dedupRoots(out)
		}
		c.unknownCallee(ex, s, sy, fn.Name)
		return c.aliasUnknownCall(ex, ex.Args)
	case *FieldExpr:
		rt := derefT(c.exprT[fn.Obj])
		if rt == nil {
			rt = tAny
		}
		switch rt.Kind {
		case "module":
			if msc := c.modScope[rt]; msc != nil {
				// a function of an imported file: its body is known
				if msy := msc.vars[fn.Name]; msy != nil {
					if t := c.targetOfSym(msy); t != nil {
						return c.aliasUserCall(ex, s, t, ex.Args, false)
					}
				}
			}
			if stdlibModuleType(rt.Name) != nil {
				return nil
			}
			if ft := c.exprT[ex.Fn]; ft != nil && ft.Kind == "structtype" {
				return wrapArgs()
			}
			c.untrackedArgs(ex, s, "a function of module '"+rt.Name+"'", nil)
			return c.aliasUnknownCall(ex, ex.Args)
		case "enumtype", "structtype":
			return wrapArgs()
		}
		recvRoots := c.aliasOf(fn.Obj)
		if rt.Kind == "struct" && !rt.StructAny {
			if d := c.methodDecls[rt.Name][fn.Name]; d != nil {
				args := append([]Expr{fn.Obj}, ex.Args...)
				return c.aliasUserCall(ex, s, c.targetOfDecl(d, nil), args, true)
			}
			// a field holding a function value
			c.unknownCallee(ex, s, nil, fn.Name)
			return c.aliasUnknownCall(ex, append([]Expr{fn.Obj}, ex.Args...))
		}
		if rt.Kind == "enum" {
			return c.aliasUnknownCall(ex, append([]Expr{fn.Obj}, ex.Args...))
		}
		isAny := rt.Kind == "any" || rt.Kind == "typevar"
		if isAny && !mutatingMethods[fn.Name] && !freshContainerMethods[fn.Name] && c.userMethodNamed(fn.Name) {
			// possibly a user method: unknown callee
			c.untrackedArgs(ex, s, "method '"+fn.Name+"' of a receiver whose type is not known", nil)
			return c.aliasUnknownCall(ex, append([]Expr{fn.Obj}, ex.Args...))
		}
		// built-in container method
		if storingMethods[fn.Name] && (c.aliasType(rt) || isAny) {
			c.untrackedStore(ex, s)
			if root, _, _ := placeRoot(fn.Obj); root != nil {
				if rsy, ok := s.lookup(root.Name); ok && isValueSym(rsy) {
					steps, _ := placeSteps(fn.Obj)
					depth := steps + 1
					if fn.Name == "extend" {
						depth = steps
					}
					for _, a := range ex.Args {
						if at := c.exprT[a]; at != nil && (at.Kind == "ref" || at.Kind == "fn") {
							continue
						}
						if rs := c.aliasOf(a); len(rs) > 0 {
							c.storeInto(rsy, depth, rs, span)
						}
					}
				}
			}
			return nil
		}
		var out []aliasRoot
		if freshContainerMethods[fn.Name] {
			out = append(out, shareElems(recvRoots)...)
			for _, a := range ex.Args {
				if at := c.exprT[a]; at != nil && at.Kind == "fn" {
					continue
				}
				out = append(out, shareElems(c.aliasOf(a))...)
			}
			if pairingFns[fn.Name] {
				out = wrapRoots(out)
			}
			return out
		}
		for _, r := range recvRoots {
			if r.dv > 0 {
				out = append(out, aliasRoot{r.sym, r.ds, 0})
			} else {
				out = append(out, aliasRoot{r.sym, clampDepth(r.ds + 1), 0})
			}
		}
		for _, a := range ex.Args {
			if at := c.exprT[a]; at != nil && at.Kind == "fn" {
				continue
			}
			for _, r := range c.aliasOf(a) {
				out = append(out, aliasRoot{r.sym, r.ds, 0})
			}
		}
		return dedupRoots(out)
	}
	if targets := c.fnTargetsOf(ex.Fn, s); len(targets) > 0 {
		var out []aliasRoot
		for _, t := range targets {
			out = append(out, c.aliasUserCall(ex, s, t, ex.Args, false)...)
		}
		return dedupRoots(out)
	}
	c.unknownCallee(ex, s, nil, "")
	return c.aliasUnknownCall(ex, ex.Args)
}

// ---------- values that would become untracked (ownership) ----------

// untrackedArgs rejects passing a move-only / destructor-owning value to a
// callee the checker cannot see into.
func (c *Checker) untrackedArgs(ex *CallExpr, s *scope, what string, skip map[int]bool) {
	for i, a := range ex.Args {
		if skip[i] {
			continue
		}
		t := c.exprT[a]
		if t == nil || !c.untrackable(t) {
			continue
		}
		c.errAt(a.GetSpan(), "cannot pass a value of type %s to %s: its parameters are not visible here, so the checker would lose track of the value; call a function declared in this file with a type annotation on that parameter", t, what)
	}
}

// untrackedStore rejects storing a move-only / destructor-owning value into
// a slot whose static type is `any`.
func (c *Checker) untrackedStore(ex *CallExpr, s *scope) {
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return
	}
	rt := derefT(c.exprT[fe.Obj])
	if rt == nil {
		return
	}
	slotAny := false
	switch rt.Kind {
	case "any", "typevar":
		slotAny = true
	case "list", "set":
		slotAny = rt.Elem == nil || rt.Elem.Kind == "any"
	case "map":
		slotAny = rt.Val == nil || rt.Val.Kind == "any"
	}
	if !slotAny {
		return
	}
	if ve, isVar := fe.Obj.(*VarExpr); isVar {
		if sy, found := s.lookup(ve.Name); found && sy.inferredList {
			return // `let xs = []`: the element type is inferred from this push
		}
	}
	for _, a := range ex.Args {
		t := c.exprT[a]
		if t == nil || !c.untrackable(t) {
			continue
		}
		c.errAt(a.GetSpan(), "cannot store a value of type %s in a container whose element type is not known (%s): the checker would lose track of it; add a type annotation to the container", t, rt)
	}
}

// unknownCallee: a call through a function value whose identity is unknown.
func (c *Checker) unknownCallee(ex *CallExpr, s *scope, sy *sym, name string) {
	ft := c.exprT[ex.Fn]
	if ft != nil && ft.Kind != "fn" && ft.Kind != "any" && ft.Kind != "typevar" {
		return
	}
	// move-only arguments: a typed function value declares what it takes
	if ft == nil || ft.Kind != "fn" {
		c.untrackedArgs(ex, s, "a function value whose parameters are not known", nil)
	} else {
		skip := map[int]bool{}
		for i := range ex.Args {
			if i < len(ft.Params) && ft.Params[i] != nil && ft.Params[i].Kind != "any" && ft.Params[i].Kind != "typevar" {
				skip[i] = true
			}
		}
		c.untrackedArgs(ex, s, "a function value with an unannotated parameter", skip)
	}
	if (sy == nil || !sy.isParam) && (ft == nil || ft.Kind == "any" || ft.Kind == "typevar") {
		what := "this function value"
		if name != "" {
			what = "'" + name + "'"
		}
		for _, a := range ex.Args {
			at := c.exprT[a]
			if handleType(at) {
				c.handleArgMutation(a, s, what)
				continue
			}
			if at != nil && at.Kind == "ref" {
				continue
			}
			for _, r := range c.aliasOf(a) {
				c.aliasMutate(r.sym, r.ds, true, ex.GetSpan(), fmt.Sprintf(" by %s", what))
				c.poison(r.sym, ex.GetSpan(), fmt.Sprintf("it was passed to %s, which may modify it in place", what))
			}
		}
	}
	if len(c.parFrames) == 0 {
		return
	}
	if sy != nil && sy.isParam && !sy.identKnown {
		// a parameter: lenient in the general check of the body; the call
		// sites are checked with the function that is actually passed
		n := len(c.frames)
		if n == 0 || !c.frames[n-1].spec {
			return
		}
		if _, isParam := c.frames[n-1].params[sy]; !isParam {
			return
		}
	}
	if sy != nil {
		inside := true
		for _, f := range c.parFrames {
			if !f.scope.encloses(sy.scope) {
				inside = false
			}
		}
		if inside {
			return // declared inside the par for body
		}
	}
	if name == "" {
		name = "this function value"
	} else {
		name = "'" + name + "'"
	}
	c.errAt(ex.GetSpan(), "cannot call %s inside par for: it is a function value of unknown identity, so it cannot be checked for writes to shared state; call a named function or a closure bound with `let`, or pass one directly", name)
}

func (c *Checker) noteFnScope(d *FnDecl, s *scope) {
	if c.fnScope == nil {
		c.fnScope = map[*FnDecl]*scope{}
	}
	c.fnScope[d] = s
}

// checkParReads enforces the read side of the `par for` slot rule: a
// container the body writes by slot (`out[i] = ...`) may only be read at the
// slot expression(s) it writes; `len(out)` is fine. Any other read (another
// index, iterating it, passing it whole) could observe a slot while another
// iteration is writing it.
func (c *Checker) checkParReads(d *ForStmt, outer *scope, pf *parFrame) {
	// containers written by slot, with the index texts written
	written := map[string]map[string]bool{}
	walkDeep(d.Body, func(e Expr) {
		ae, ok := e.(*AssignExpr)
		if !ok {
			return
		}
		ix, ok := ae.Target.(*IndexExpr)
		if !ok {
			return
		}
		ve, ok := ix.Obj.(*VarExpr)
		if !ok {
			return
		}
		sy, found := outer.lookup(ve.Name)
		if !found || !isValueSym(sy) {
			return
		}
		if written[ve.Name] == nil {
			written[ve.Name] = map[string]bool{}
		}
		written[ve.Name][contractExprText(ix.Index)] = true
	})
	if len(written) == 0 {
		return
	}
	// a function called in the body that reads a slot-written container
	// reads it whole
	var names []string
	for name := range written {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if sy, found := outer.lookup(name); found {
			if sp, used := pf.calleeUses[sy]; used {
				c.errAt(sp, "cannot call a function that reads '%s' here inside par for: the body writes '%s' by slot, and another iteration may be writing the slot the function reads. Pass the values it needs as arguments, or combine results after the loop", name, name)
			}
		}
	}
	allowed := map[*VarExpr]bool{}
	walkDeep(d.Body, func(e Expr) {
		switch ex := e.(type) {
		case *IndexExpr:
			if ve, ok := ex.Obj.(*VarExpr); ok && written[ve.Name][contractExprText(ex.Index)] {
				allowed[ve] = true
			}
		case *CallExpr:
			if fn, ok := ex.Fn.(*VarExpr); ok && fn.Name == "len" && len(ex.Args) == 1 {
				if ve, ok2 := ex.Args[0].(*VarExpr); ok2 {
					allowed[ve] = true
				}
			}
			if fe, ok := ex.Fn.(*FieldExpr); ok && fe.Name == "len" && len(ex.Args) == 0 {
				if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
					allowed[ve] = true
				}
			}
		}
	})
	reported := map[string]bool{}
	walkDeep(d.Body, func(e Expr) {
		ve, ok := e.(*VarExpr)
		if !ok || allowed[ve] || written[ve.Name] == nil || reported[ve.Name] {
			return
		}
		reported[ve.Name] = true
		var slots []string
		for t := range written[ve.Name] {
			slots = append(slots, ve.Name+"["+t+"]")
		}
		sort.Strings(slots)
		c.errAt(ve.GetSpan(), "cannot read '%s' here inside par for: the body writes %s, so an iteration may only read that slot (or len(%s)); another iteration may be writing the slot read here. Read from a separate input container, or combine results after the loop",
			ve.Name, strings.Join(slots, " and "), ve.Name)
	})
}

// fnValueEscapes rejects a function value that modifies a by-value parameter
// in place when it flows somewhere its calls are not checked with their
// arguments (a container, a field, a built-in higher-order method, a return
// value): whether such a call changes the caller's value depends on the
// backend.
func (c *Checker) fnValueEscapes(e Expr, s *scope) {
	if e == nil || s == nil {
		return
	}
	targets := c.fnTargetsOf(e, s)
	if len(targets) == 0 {
		if id := c.fnIdentOf(e, s); id != nil {
			if t := c.targetOfSym(id); t != nil {
				targets = []*sbTarget{t}
			}
		}
	}
	reported := false
	for _, t := range targets {
		if t == nil {
			continue
		}
		sum := c.summaryFor(t, nil, nil)
		if sum == nil {
			continue
		}
		bad := -1
		for ev := range sum.events {
			if ev.handle || ev.end.param < 0 || ev.end.param >= len(t.params) {
				continue
			}
			if pt := t.params[ev.end.param].Type; pt != nil && pt.Kind == TypRef {
				continue
			}
			if bad < 0 || ev.end.param < bad {
				bad = ev.end.param
			}
		}
		// what the function does to variables outside itself happens whenever it
		// is called from wherever it now goes: assume it does from here on
		for ev := range sum.events {
			if ev.end.param < 0 && !ev.handle {
				c.aliasMutate(ev.end.sym, ev.m, ev.wild, e.GetSpan(), fmt.Sprintf(" by '%s'", t.name))
			}
		}
		if bad >= 0 && !reported {
			reported = true
			pn := t.params[bad].Name
			c.errAt(e.GetSpan(), "this function modifies its parameter '%s' in place, but here it is used as a value whose calls pass arguments by value: whether the caller's value changes would depend on the backend. Declare the parameter as `%s: &mut T`, or modify a copy (`let mut c = copy(%s)`) and return it", pn, pn, pn)
		}
	}
}

func (c *Checker) noteModScope(mt *VType, sc *scope) {
	if c.modScope == nil {
		c.modScope = map[*VType]*scope{}
	}
	c.modScope[mt] = sc
}

// aliasPlace computes the roots of a place expression (variable, field,
// element path) directly.
func (c *Checker) aliasPlace(e Expr, s *scope) []aliasRoot {
	if rs := c.aliasOf(e); rs != nil {
		return rs
	}
	switch ex := e.(type) {
	case *VarExpr:
		return c.aliasCompute(ex, nil, s)
	case *FieldExpr:
		return shiftDown(c.aliasPlace(ex.Obj, s))
	case *IndexExpr:
		return shiftDown(c.aliasPlace(ex.Obj, s))
	case *UnaryExpr:
		if ex.Op == "*" {
			return c.aliasPlace(ex.Expr, s)
		}
	}
	return nil
}
