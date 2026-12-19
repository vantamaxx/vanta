// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"math"
	"sort"
	"strings"
)

// Abstract domain of the static verifier (verifier.go).
//
// A state (vEnv) describes a set of concrete program states by facts over
// *terms*. A term is an int variable ("i"), the length of a container
// variable ("#len:xs") or a verifier-made pseudo variable ("#c0x..."), such as
// a range loop's counter. Facts are
//
//   - an interval per term (missing = unconstrained; a length is always >= 0),
//   - difference constraints a + w <= b between terms (a "zone"), and
//   - disequalities a != b.
//
// Interval bounds use math.MinInt64 / math.MaxInt64 as -inf / +inf and all
// bound arithmetic saturates toward those infinities (or gives up), so it
// never wraps. Weights of difference constraints use checked arithmetic and a
// constraint is dropped when its weight would overflow.

const (
	vNegInf = math.MinInt64
	vPosInf = math.MaxInt64
)

type itv struct{ lo, hi int64 }

var itvFull = itv{vNegInf, vPosInf}

func itvConst(n int64) itv { return itv{n, n} }

func (a itv) isConst() bool { return a.lo == a.hi }

func (a itv) meet(b itv) itv {
	if b.lo > a.lo {
		a.lo = b.lo
	}
	if b.hi < a.hi {
		a.hi = b.hi
	}
	return a
}

func (a itv) hull(b itv) itv {
	if b.lo < a.lo {
		a.lo = b.lo
	}
	if b.hi > a.hi {
		a.hi = b.hi
	}
	return a
}

// loAdd adds c to a lower bound: -inf stays -inf, overflow saturates.
func loAdd(lo, c int64) int64 {
	if lo == vNegInf || c == vNegInf {
		return vNegInf
	}
	if c == vPosInf || lo == vPosInf {
		return vPosInf
	}
	if r, ok := checkedAdd64(lo, c); ok {
		return r
	}
	if c > 0 {
		return vPosInf
	}
	return vNegInf
}

// hiAdd adds c to an upper bound: +inf stays +inf, overflow saturates.
func hiAdd(hi, c int64) int64 {
	if hi == vPosInf || c == vPosInf {
		return vPosInf
	}
	if c == vNegInf || hi == vNegInf {
		return vNegInf
	}
	if r, ok := checkedAdd64(hi, c); ok {
		return r
	}
	if c > 0 {
		return vPosInf
	}
	return vNegInf
}

func itvAdd(a, b itv) itv { return itv{loAdd(a.lo, b.lo), hiAdd(a.hi, b.hi)} }

func itvNeg(a itv) itv {
	lo, hi := int64(vNegInf), int64(vPosInf)
	if a.hi != vPosInf && a.hi != vNegInf {
		lo = -a.hi
	}
	if a.lo != vNegInf {
		hi = -a.lo
	}
	return itv{lo, hi}
}

func itvSub(a, b itv) itv { return itvAdd(a, itvNeg(b)) }

func itvMul(a, b itv) itv {
	if a.lo == vNegInf || a.hi == vPosInf || b.lo == vNegInf || b.hi == vPosInf {
		// Only the simple non-negative case keeps information.
		if a.lo >= 0 && b.lo >= 0 {
			lo, ok := checkedMul64(a.lo, b.lo)
			if !ok {
				lo = vPosInf
			}
			return itv{lo, vPosInf}
		}
		return itvFull
	}
	ps := [4][2]int64{{a.lo, b.lo}, {a.lo, b.hi}, {a.hi, b.lo}, {a.hi, b.hi}}
	out := itv{vPosInf, vNegInf}
	for _, p := range ps {
		r, ok := checkedMul64(p[0], p[1])
		if !ok {
			return itvFull
		}
		if r < out.lo {
			out.lo = r
		}
		if r > out.hi {
			out.hi = r
		}
	}
	return out
}

// tbound is a symbolic bound on an abstract value v: for ub, v + w <= t;
// for lb, t + w <= v.
type tbound struct {
	t string
	w int64
}

// aval is the abstract value of an int expression: an interval, optionally
// the exact symbolic form sym + off, and further symbolic bounds. src, when
// set, names the callee whose ensures clause justified this value's interval
// (see ensuresResult in verifier.go); it is provenance for explanations
// only -- plain() and every operator drop it, so it never survives a
// variable binding or an operation and can never widen a proof.
type aval struct {
	r   itv
	sym string
	off int64
	ub  []tbound
	lb  []tbound
	src string
}

func avTop() aval             { return aval{r: itvFull} }
func avConst(n int64) aval    { return aval{r: itvConst(n)} }
func avRange(r itv) aval      { return aval{r: r} }
func (a aval) plain() aval    { return aval{r: a.r} }
func (a aval) symbolic() bool { return a.sym != "" || len(a.ub) > 0 || len(a.lb) > 0 }

func (a aval) mentions(t string) bool {
	if a.sym == t {
		return true
	}
	for _, b := range a.ub {
		if b.t == t {
			return true
		}
	}
	for _, b := range a.lb {
		if b.t == t {
			return true
		}
	}
	return false
}

func (a aval) subst(from, to string) aval {
	if a.sym == from {
		a.sym = to
	}
	ub := make([]tbound, len(a.ub))
	for i, b := range a.ub {
		if b.t == from {
			b.t = to
		}
		ub[i] = b
	}
	lb := make([]tbound, len(a.lb))
	for i, b := range a.lb {
		if b.t == from {
			b.t = to
		}
		lb[i] = b
	}
	a.ub, a.lb = ub, lb
	return a
}

// addConst returns a + c, keeping symbolic information when c is exact.
func (a aval) addConst(c int64) aval {
	out := aval{r: itvAdd(a.r, itvConst(c))}
	if a.sym != "" {
		if o, ok := checkedAdd64(a.off, c); ok {
			out.sym, out.off = a.sym, o
		}
	}
	for _, b := range a.ub { // v + w <= t  =>  (v + c) + (w - c) <= t
		if w, ok := checkedSub64(b.w, c); ok {
			out.ub = append(out.ub, tbound{b.t, w})
		}
	}
	for _, b := range a.lb { // t + w <= v  =>  t + (w + c) <= v + c
		if w, ok := checkedAdd64(b.w, c); ok {
			out.lb = append(out.lb, tbound{b.t, w})
		}
	}
	return out
}

func avHull(a, b aval) aval {
	out := aval{r: a.r.hull(b.r)}
	if a.sym != "" && a.sym == b.sym && a.off == b.off {
		out.sym, out.off = a.sym, a.off
	}
	return out
}

// ---- abstract state ----

type vEnv struct {
	dead  bool
	iv    map[string]itv
	ed    map[string]map[string]int64 // ed[a][b] = w : a + w <= b
	ne    map[string]map[string]bool
	fresh map[string]bool // container variables whose storage nothing else shares
	kind  map[string]byte // container variables: 'l' list, 'a' array (reference type)
}

func newVEnv() *vEnv {
	return &vEnv{iv: map[string]itv{}, ed: map[string]map[string]int64{}, ne: map[string]map[string]bool{},
		fresh: map[string]bool{}, kind: map[string]byte{}}
}

func deadVEnv() *vEnv {
	e := newVEnv()
	e.dead = true
	return e
}

func (e *vEnv) clone() *vEnv {
	c := &vEnv{dead: e.dead, iv: make(map[string]itv, len(e.iv)), ed: make(map[string]map[string]int64, len(e.ed)),
		ne: make(map[string]map[string]bool, len(e.ne)), fresh: make(map[string]bool, len(e.fresh)), kind: make(map[string]byte, len(e.kind))}
	for k, v := range e.iv {
		c.iv[k] = v
	}
	for a, m := range e.ed {
		nm := make(map[string]int64, len(m))
		for b, w := range m {
			nm[b] = w
		}
		c.ed[a] = nm
	}
	for a, m := range e.ne {
		nm := make(map[string]bool, len(m))
		for b := range m {
			nm[b] = true
		}
		c.ne[a] = nm
	}
	for k := range e.fresh {
		c.fresh[k] = true
	}
	for k, v := range e.kind {
		c.kind[k] = v
	}
	return c
}

func (e *vEnv) assign(o *vEnv) { *e = *o.clone() }

func lenTerm(name string) string { return "#len:" + name }

func isLenTerm(t string) bool { return strings.HasPrefix(t, "#len:") }

// termOwner is the program variable a term belongs to ("" for pseudo terms).
func termOwner(t string) string {
	if isLenTerm(t) {
		return t[len("#len:"):]
	}
	if strings.HasPrefix(t, "#") {
		return ""
	}
	return t
}

func (e *vEnv) get(t string) itv {
	r, ok := e.iv[t]
	if !ok {
		r = itvFull
	}
	if isLenTerm(t) && r.lo < 0 {
		r.lo = 0
	}
	return r
}

// meetItv narrows term t's interval; an empty result makes the state dead.
func (e *vEnv) meetItv(t string, r itv) {
	if e.dead {
		return
	}
	cur := e.get(t).meet(r)
	if cur.lo > cur.hi {
		e.dead = true
		return
	}
	if cur == itvFull {
		delete(e.iv, t)
		return
	}
	e.iv[t] = cur
}

func (e *vEnv) edge(a, b string) (int64, bool) {
	m := e.ed[a]
	if m == nil {
		return 0, false
	}
	w, ok := m[b]
	return w, ok
}

// addEdge records a + w <= b (keeping the stronger of old and new).
func (e *vEnv) addEdge(a, b string, w int64) {
	if e.dead || a == "" || b == "" {
		return
	}
	if a == b {
		if w > 0 {
			e.dead = true
		}
		return
	}
	if old, ok := e.edge(a, b); ok && old >= w {
		return
	}
	if back, ok := e.edge(b, a); ok {
		if s, ok2 := checkedAdd64(w, back); ok2 && s > 0 {
			e.dead = true // a + w <= b and b + back <= a: infeasible
			return
		}
	}
	if e.ed[a] == nil {
		e.ed[a] = map[string]int64{}
	}
	e.ed[a][b] = w
	// Interval consequences: hi(a) <= hi(b) - w, lo(b) >= lo(a) + w.
	ra, rb := e.get(a), e.get(b)
	if rb.hi != vPosInf {
		if h, ok := checkedSub64(rb.hi, w); ok {
			e.meetItv(a, itv{vNegInf, h})
		}
	}
	if ra.lo != vNegInf {
		if l, ok := checkedAdd64(ra.lo, w); ok {
			e.meetItv(b, itv{l, vPosInf})
		}
	}
}

func (e *vEnv) addNe(a, b string) {
	if e.dead || a == "" || b == "" {
		return
	}
	if a == b {
		e.dead = true
		return
	}
	if e.ne[a] == nil {
		e.ne[a] = map[string]bool{}
	}
	if e.ne[b] == nil {
		e.ne[b] = map[string]bool{}
	}
	e.ne[a][b] = true
	e.ne[b][a] = true
}

// project removes term t, keeping every constraint among the remaining terms
// that t implied (a + w1 <= t, t + w2 <= b  =>  a + (w1+w2) <= b).
func (e *vEnv) project(t string) {
	if e.dead {
		return
	}
	var ins []tbound
	for a, m := range e.ed {
		if w, ok := m[t]; ok && a != t {
			ins = append(ins, tbound{a, w})
		}
	}
	outs := e.ed[t]
	sort.Slice(ins, func(i, j int) bool { return ins[i].t < ins[j].t })
	for _, in := range ins {
		for b, w2 := range outs {
			if b == in.t {
				continue
			}
			if w, ok := checkedAdd64(in.w, w2); ok {
				e.addEdge(in.t, b, w)
			}
		}
	}
	delete(e.iv, t)
	delete(e.ed, t)
	for _, m := range e.ed {
		delete(m, t)
	}
	if m := e.ne[t]; m != nil {
		for b := range m {
			delete(e.ne[b], t)
		}
		delete(e.ne, t)
	}
}

// rename moves every fact about term from onto term to (which must be unused).
func (e *vEnv) rename(from, to string) {
	if r, ok := e.iv[from]; ok {
		e.iv[to] = r
		delete(e.iv, from)
	} else if isLenTerm(from) {
		e.iv[to] = e.get(from)
	}
	if m, ok := e.ed[from]; ok {
		e.ed[to] = m
		delete(e.ed, from)
	}
	for _, m := range e.ed {
		if w, ok := m[from]; ok {
			m[to] = w
			delete(m, from)
		}
	}
	if m, ok := e.ne[from]; ok {
		e.ne[to] = m
		delete(e.ne, from)
		for b := range m {
			delete(e.ne[b], from)
			e.ne[b][to] = true
		}
	}
}

// shift records term_new = term_old + c (an invertible update).
func (e *vEnv) shift(t string, c int64) {
	if e.dead || c == 0 {
		return
	}
	if r, ok := e.iv[t]; ok {
		nr := itv{loAdd(r.lo, c), hiAdd(r.hi, c)}
		if nr == itvFull {
			delete(e.iv, t)
		} else {
			e.iv[t] = nr
		}
	} else if isLenTerm(t) {
		e.iv[t] = itv{loAdd(0, c), vPosInf}
	}
	if m := e.ed[t]; m != nil { // t_old + w <= b  =>  t_new + (w - c) <= b
		for b, w := range m {
			if nw, ok := checkedSub64(w, c); ok {
				m[b] = nw
			} else {
				delete(m, b)
			}
		}
	}
	for a, m := range e.ed { // a + w <= t_old  =>  a + (w + c) <= t_new
		if a == t {
			continue
		}
		if w, ok := m[t]; ok {
			if nw, ok2 := checkedAdd64(w, c); ok2 {
				m[t] = nw
			} else {
				delete(m, t)
			}
		}
	}
	if m := e.ne[t]; m != nil {
		for b := range m {
			delete(e.ne[b], t)
		}
		delete(e.ne, t)
	}
}

// growOnly forgets everything about term t that an increase could break: its
// upper bound and every constraint bounding it from above.
func (e *vEnv) growOnly(t string) {
	if e.dead {
		return
	}
	if r, ok := e.iv[t]; ok {
		r.hi = vPosInf
		e.iv[t] = r
	}
	delete(e.ed, t)
	if m := e.ne[t]; m != nil {
		for b := range m {
			delete(e.ne[b], t)
		}
		delete(e.ne, t)
	}
}

// bindTerm makes term t equal to v, first preserving what v says about
// t's previous value (x = x + 1, x = n - x, ...).
func (e *vEnv) bindTerm(t string, v aval, tmp string) {
	if e.dead {
		return
	}
	renamed := false
	if v.mentions(t) {
		e.rename(t, tmp)
		v = v.subst(t, tmp)
		renamed = true
	} else {
		e.project(t)
	}
	r := v.r
	if isLenTerm(t) && r.lo < 0 {
		r.lo = 0
	}
	if r.lo > r.hi {
		e.dead = true
		return
	}
	if r != itvFull {
		e.iv[t] = r
	}
	if v.sym != "" && v.sym != t {
		// t == sym + off
		if no, ok := checkedSub64(0, v.off); ok {
			e.addEdge(t, v.sym, no)
		}
		e.addEdge(v.sym, t, v.off)
	}
	for _, b := range v.ub {
		if b.t != t {
			e.addEdge(t, b.t, b.w)
		}
	}
	for _, b := range v.lb {
		if b.t != t {
			e.addEdge(b.t, t, b.w)
		}
	}
	if renamed {
		e.project(tmp)
	}
}

// ---- queries ----

// longest returns, for every term reachable from src through difference
// constraints, the largest W with src + W <= term (bounded search).
func (e *vEnv) longest(src string) map[string]int64 {
	dist := map[string]int64{src: 0}
	frontier := []string{src}
	for depth := 0; depth < 6 && len(frontier) > 0; depth++ {
		var next []string
		for _, a := range frontier {
			da := dist[a]
			for b, w := range e.ed[a] {
				nd, ok := checkedAdd64(da, w)
				if !ok {
					continue
				}
				if old, seen := dist[b]; !seen || nd > old {
					dist[b] = nd
					next = append(next, b)
				}
			}
		}
		frontier = next
	}
	return dist
}

// longestTo returns, for every term t that reaches dst, the largest W with
// t + W <= dst.
func (e *vEnv) longestTo(dst string) map[string]int64 {
	dist := map[string]int64{dst: 0}
	frontier := []string{dst}
	for depth := 0; depth < 6 && len(frontier) > 0; depth++ {
		var next []string
		for _, b := range frontier {
			db := dist[b]
			for a, m := range e.ed {
				w, ok := m[b]
				if !ok {
					continue
				}
				nd, ok := checkedAdd64(db, w)
				if !ok {
					continue
				}
				if old, seen := dist[a]; !seen || nd > old {
					dist[a] = nd
					next = append(next, a)
				}
			}
		}
		frontier = next
	}
	return dist
}

// termBounds is t's interval tightened through the constraints around it.
func (e *vEnv) termBounds(t string) itv {
	r := e.get(t)
	for b, w := range e.longest(t) { // t + w <= b <= hi(b)
		if b == t {
			continue
		}
		if hb := e.get(b).hi; hb != vPosInf {
			if h, ok := checkedSub64(hb, w); ok && h < r.hi {
				r.hi = h
			}
		}
	}
	for a, w := range e.longestTo(t) { // lo(a) + w <= a + w <= t
		if a == t {
			continue
		}
		if la := e.get(a).lo; la != vNegInf {
			if l, ok := checkedAdd64(la, w); ok && l > r.lo {
				r.lo = l
			}
		}
	}
	return r
}

// bounds is the interval of an abstract value, tightened symbolically.
func (e *vEnv) bounds(v aval) itv {
	r := v.r
	if v.sym != "" {
		r = r.meet(itvAdd(e.termBounds(v.sym), itvConst(v.off)))
	}
	for _, b := range v.ub { // v <= t - w
		if h := e.termBounds(b.t).hi; h != vPosInf {
			if x, ok := checkedSub64(h, b.w); ok && x < r.hi {
				r.hi = x
			}
		}
	}
	for _, b := range v.lb { // v >= t + w
		if l := e.termBounds(b.t).lo; l != vNegInf {
			if x, ok := checkedAdd64(l, b.w); ok && x > r.lo {
				r.lo = x
			}
		}
	}
	return r
}

// proveLE reports whether x + k <= y holds in every state e describes.
func (e *vEnv) proveLE(x, y aval, k int64) bool {
	if e.dead {
		return true
	}
	bx, by := e.bounds(x), e.bounds(y)
	if bx.hi != vPosInf && by.lo != vNegInf {
		if s, ok := checkedAdd64(bx.hi, k); ok && s <= by.lo {
			return true
		}
	}
	// Symbolic: collect terms T with x + a <= T (a known), and terms U with
	// U + b <= y; then x + k <= y follows from T + (k - a) <= ... <= U + b
	// when some path T ~> U has weight >= k - a - b.
	type src struct {
		t string
		a int64
	}
	var froms []src
	if x.sym != "" { // x = sym + off  =>  x + (-off) <= sym
		if a, ok := checkedSub64(0, x.off); ok {
			froms = append(froms, src{x.sym, a})
		}
	}
	for _, b := range x.ub {
		froms = append(froms, src{b.t, b.w})
	}
	type dst struct {
		t string
		b int64
	}
	var tos []dst
	if y.sym != "" { // y = sym + off  =>  sym + off <= y
		tos = append(tos, dst{y.sym, y.off})
	}
	for _, b := range y.lb {
		tos = append(tos, dst{b.t, b.w})
	}
	for _, f := range froms {
		dist := e.longest(f.t)
		for _, d := range tos {
			w, ok := dist[d.t]
			if !ok {
				continue
			}
			// x + f.a <= f.t ; f.t + w <= d.t ; d.t + d.b <= y
			// => x + (f.a + w + d.b) <= y
			s1, ok1 := checkedAdd64(f.a, w)
			if !ok1 {
				continue
			}
			s2, ok2 := checkedAdd64(s1, d.b)
			if ok2 && s2 >= k {
				return true
			}
		}
		// Through a term's interval: x + f.a + w <= T <= hi(T) and y >= lo(y).
		if by.lo != vNegInf {
			for t, w := range dist {
				ht := e.get(t).hi
				if ht == vPosInf {
					continue
				}
				// x <= hi(T) - w - f.a ; need x + k <= lo(y)
				s1, ok1 := checkedAdd64(f.a, w)
				if !ok1 {
					continue
				}
				xh, ok2 := checkedSub64(ht, s1)
				if !ok2 {
					continue
				}
				if s, ok3 := checkedAdd64(xh, k); ok3 && s <= by.lo {
					return true
				}
			}
		}
	}
	return false
}

// proveNE reports whether x != y in every state e describes.
func (e *vEnv) proveNE(x, y aval) bool {
	if e.dead {
		return true
	}
	if e.proveLE(x, y, 1) || e.proveLE(y, x, 1) {
		return true
	}
	if x.sym != "" && y.sym != "" && x.off == y.off {
		if e.ne[x.sym][y.sym] {
			return true
		}
		// through equalities: x.sym == a, a != y.sym
		for a := range e.ne[y.sym] {
			if e.proveEQ(aval{r: itvFull, sym: x.sym}, aval{r: itvFull, sym: a}) {
				return true
			}
		}
	}
	return false
}

// proveEQ reports whether x == y in every state e describes.
func (e *vEnv) proveEQ(x, y aval) bool {
	if e.dead {
		return true
	}
	bx, by := e.bounds(x), e.bounds(y)
	if bx.isConst() && by.isConst() && bx.lo == by.lo {
		return true
	}
	return e.proveLE(x, y, 0) && e.proveLE(y, x, 0)
}

// ---- lattice operations ----

// implied returns the weight w of a + w <= b that e's intervals alone imply.
func (e *vEnv) implied(a, b string) (int64, bool) {
	ra, rb := e.get(a), e.get(b)
	if ra.hi == vPosInf || rb.lo == vNegInf {
		return 0, false
	}
	return checkedSub64(rb.lo, ra.hi)
}

func vJoin(a, b *vEnv) *vEnv {
	if a.dead {
		return b.clone()
	}
	if b.dead {
		return a.clone()
	}
	out := newVEnv()
	for t, ra := range a.iv {
		if _, ok := b.iv[t]; ok || isLenTerm(t) {
			r := ra.hull(b.get(t))
			if r != itvFull {
				out.iv[t] = r
			}
		}
	}
	for t, rb := range b.iv {
		if _, ok := a.iv[t]; !ok && isLenTerm(t) {
			r := rb.hull(a.get(t))
			if r != itvFull {
				out.iv[t] = r
			}
		}
	}
	joinEdges := func(x, y *vEnv) {
		// y's facts are not kept transitively closed: s + w <= t may hold
		// in y only through a path (hi <= mid, mid + 1 <= len(xs) after
		// hi = mid in one branch of an if). Use the strongest of the
		// direct edge, the longest path, and the interval bound -- each
		// is implied by y, so the joined edge stays sound.
		paths := map[string]map[string]int64{}
		for s, m := range x.ed {
			for t, wx := range m {
				wy, ok := y.edge(s, t)
				if s != t {
					pd, seen := paths[s]
					if !seen {
						pd = y.longest(s)
						paths[s] = pd
					}
					if w, has := pd[t]; has && (!ok || w > wy) {
						wy, ok = w, true
					}
				}
				if w, has := y.implied(s, t); has && (!ok || w > wy) {
					wy, ok = w, true
				}
				if !ok {
					continue
				}
				w := wx
				if wy < w {
					w = wy
				}
				if old, has := out.edge(s, t); has && old >= w {
					continue
				}
				if out.ed[s] == nil {
					out.ed[s] = map[string]int64{}
				}
				out.ed[s][t] = w
			}
		}
	}
	joinEdges(a, b)
	joinEdges(b, a)
	// Two terms that are constants on both sides with the same difference
	// keep that difference (i == len(xs) at a push loop's head: 0 == 0 on
	// entry, 1 == 1 after the first iteration).
	var cs []string
	for t, ra := range a.iv {
		if ra.isConst() {
			if rb, ok := b.iv[t]; ok && rb.isConst() {
				cs = append(cs, t)
			}
		}
	}
	if len(cs) > 1 && len(cs) <= 40 {
		sort.Strings(cs)
		for i, s := range cs {
			for _, t := range cs[i+1:] {
				da, ok1 := checkedSub64(a.iv[t].lo, a.iv[s].lo)
				db, ok2 := checkedSub64(b.iv[t].lo, b.iv[s].lo)
				if !ok1 || !ok2 || da != db || a.iv[s].lo == b.iv[s].lo {
					continue
				}
				nd, ok3 := checkedSub64(0, da)
				if !ok3 {
					continue
				}
				if old, has := out.edge(s, t); !has || old < da {
					if out.ed[s] == nil {
						out.ed[s] = map[string]int64{}
					}
					out.ed[s][t] = da
				}
				if old, has := out.edge(t, s); !has || old < nd {
					if out.ed[t] == nil {
						out.ed[t] = map[string]int64{}
					}
					out.ed[t][s] = nd
				}
			}
		}
	}
	for s, m := range a.ne {
		for t := range m {
			if b.ne[s][t] {
				out.addNe(s, t)
			}
		}
	}
	for k := range a.fresh {
		if b.fresh[k] {
			out.fresh[k] = true
		}
	}
	for k, v := range a.kind {
		if b.kind[k] == v {
			out.kind[k] = v
		}
	}
	return out
}

// vWiden extrapolates old (a loop head) by next (= old joined with a new
// iteration's state): bounds that moved go to infinity, constraints that
// weakened are dropped, so a loop's head reaches a fixpoint in a few steps.
func vWiden(old, next *vEnv) *vEnv {
	if old.dead {
		return next.clone()
	}
	if next.dead {
		return old.clone()
	}
	out := newVEnv()
	for t, rn := range next.iv {
		ro, ok := old.iv[t]
		if !ok {
			if !isLenTerm(t) {
				continue
			}
			ro = old.get(t)
		}
		r := ro
		if rn.lo < ro.lo {
			r.lo = vNegInf
		}
		if rn.hi > ro.hi {
			r.hi = vPosInf
		}
		if r != itvFull {
			out.iv[t] = r
		}
	}
	for s, m := range next.ed {
		for t, wn := range m {
			if wo, ok := old.edge(s, t); ok && wn >= wo {
				if out.ed[s] == nil {
					out.ed[s] = map[string]int64{}
				}
				out.ed[s][t] = wo
			}
		}
	}
	for s, m := range next.ne {
		for t := range m {
			if old.ne[s][t] {
				out.addNe(s, t)
			}
		}
	}
	for k := range next.fresh {
		if old.fresh[k] {
			out.fresh[k] = true
		}
	}
	for k, v := range next.kind {
		if old.kind[k] == v {
			out.kind[k] = v
		}
	}
	return out
}

func vEqual(a, b *vEnv) bool {
	if a.dead != b.dead {
		return false
	}
	if a.dead {
		return true
	}
	if len(a.iv) != len(b.iv) || len(a.fresh) != len(b.fresh) || len(a.kind) != len(b.kind) {
		return false
	}
	for k, v := range a.iv {
		if bv, ok := b.iv[k]; !ok || bv != v {
			return false
		}
	}
	for k := range a.fresh {
		if !b.fresh[k] {
			return false
		}
	}
	for k, v := range a.kind {
		if b.kind[k] != v {
			return false
		}
	}
	count := func(e *vEnv) int {
		n := 0
		for _, m := range e.ed {
			n += len(m)
		}
		return n
	}
	if count(a) != count(b) {
		return false
	}
	for s, m := range a.ed {
		for t, w := range m {
			if bw, ok := b.edge(s, t); !ok || bw != w {
				return false
			}
		}
	}
	countNe := func(e *vEnv) int {
		n := 0
		for _, m := range e.ne {
			n += len(m)
		}
		return n
	}
	if countNe(a) != countNe(b) {
		return false
	}
	for s, m := range a.ne {
		for t := range m {
			if !b.ne[s][t] {
				return false
			}
		}
	}
	return true
}

// size is a rough measure of a state, used to cap runaway analyses.
func (e *vEnv) size() int {
	n := len(e.iv)
	for _, m := range e.ed {
		n += len(m)
	}
	return n
}
