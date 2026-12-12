package compiler

import "fmt"

// Fiber borrows: a `spawn` body shares the variables it captures with its
// spawner (capture is by reference on every backend). A mutable variable the
// body reads is therefore borrowed by the fiber for the fiber's lifetime: the
// spawner may read it, but assigning or mutating it is a data race and is
// rejected, until a `join` the checker can see ends the borrow. A visible join
// is `h.join()` / `h.await()` / `h.wait()` on the handle bound by
// `let h = spawn { ... }`, in the same block as the spawn, or a spawn joined on
// the spot (`spawn { ... }.join()`). Without such a join the borrow lasts until
// the captured variable goes out of scope. A spawn inside a loop that is not
// joined in the same iteration also conflicts with mutations earlier in the
// loop body, since the next iteration runs them while the fiber is alive.
//
// Mutable list/map/set/struct values are already covered by the alias
// analysis (any mutation after the capture is an error); for those, only
// rebinding the variable itself (`xs = ...`) is checked here.

type fiberBorrow struct {
	sy       *sym
	spawn    Span
	Scope    *scope // the scope the spawn expression appears in
	holder   *sym   // the fiber handle, when bound by `let h = spawn ...`
	loops    []*loopFrame
	released bool
	aliasT   bool // alias-typed: only whole-variable assignment is checked here
}

type fiberMut struct {
	sy   *sym
	span Span
	kind mutKind
}

type fiberState struct {
	caps      map[*spawnFrame][]*sym
	capSeen   map[*spawnFrame]map[*sym]bool
	bySpawn   map[*SpawnExpr][]*fiberBorrow
	immediate map[*SpawnExpr]bool
	live      []*fiberBorrow
	muts      []fiberMut
	loopStart map[*loopFrame]int
	reported  map[Span]bool
}

func (c *Checker) fiberSt() *fiberState {
	if c.fibers == nil {
		c.fibers = &fiberState{
			caps:      map[*spawnFrame][]*sym{},
			capSeen:   map[*spawnFrame]map[*sym]bool{},
			bySpawn:   map[*SpawnExpr][]*fiberBorrow{},
			immediate: map[*SpawnExpr]bool{},
			loopStart: map[*loopFrame]int{},
			reported:  map[Span]bool{},
		}
	}
	return c.fibers
}

// noteFiberCapture records that the body of sf reads the outer variable sy.
func (c *Checker) noteFiberCapture(sf *spawnFrame, sy *sym) {
	if !sy.mutable || sy.isConst {
		return
	}
	st := c.fiberSt()
	seen := st.capSeen[sf]
	if seen == nil {
		seen = map[*sym]bool{}
		st.capSeen[sf] = seen
	}
	if !seen[sy] {
		seen[sy] = true
		st.caps[sf] = append(st.caps[sf], sy)
	}
}

// openFiberBorrows starts the borrows of a spawn whose body has been checked.
func (c *Checker) openFiberBorrows(sf *spawnFrame, ex *SpawnExpr, s *scope) {
	if c.fibers == nil {
		return
	}
	st := c.fibers
	caps := st.caps[sf]
	delete(st.caps, sf)
	delete(st.capSeen, sf)
	if len(caps) == 0 || st.immediate[ex] {
		return
	}
	for _, sy := range caps {
		b := &fiberBorrow{
			sy:     sy,
			spawn:  ex.GetSpan(),
			Scope:  s,
			loops:  append([]*loopFrame(nil), c.loops...),
			aliasT: c.aliasType(sy.Typ),
		}
		st.bySpawn[ex] = append(st.bySpawn[ex], b)
		st.live = append(st.live, b)
	}
}

// bindFiberHolder records `let h = spawn { ... }`.
func (c *Checker) bindFiberHolder(value Expr, holder *sym) {
	sp, ok := value.(*SpawnExpr)
	if !ok || c.fibers == nil {
		return
	}
	for _, b := range c.fibers.bySpawn[sp] {
		b.holder = holder
	}
}

// noteFiberJoin is called for every call expression before it is checked:
// `h.join()` in the spawn's own block ends the borrows of h's fiber, and
// `spawn { ... }.join()` never opens any.
func (c *Checker) noteFiberJoin(ex *CallExpr, s *scope) {
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok || len(ex.Args) != 0 {
		return
	}
	switch fe.Name {
	case "join", "await", "wait":
	default:
		return
	}
	if sp, isSpawn := fe.Obj.(*SpawnExpr); isSpawn {
		c.fiberSt().immediate[sp] = true
		return
	}
	ve, isVar := fe.Obj.(*VarExpr)
	if !isVar || c.fibers == nil {
		return
	}
	hy, found := s.lookup(ve.Name)
	if !found {
		return
	}
	for _, b := range c.fibers.live {
		if !b.released && b.holder == hy && b.Scope == s {
			b.released = true
		}
	}
}

// checkFiberBorrow rejects a mutation of a variable a live fiber reads.
func (c *Checker) checkFiberBorrow(sy *sym, span Span, kind mutKind, name string) {
	if c.fibers == nil && len(c.loops) == 0 {
		return
	}
	for _, sf := range c.spawnFrames {
		if sy.Scope != nil && sf.capturesScope(sy.Scope) {
			return // reported by the in-spawn mutation rule
		}
	}
	st := c.fiberSt()
	if len(c.loops) > 0 && sy.mutable {
		st.muts = append(st.muts, fiberMut{sy: sy, span: span, kind: kind})
	}
	for _, b := range st.live {
		if b.released || b.sy != sy || (b.aliasT && kind != mutAssignVar) {
			continue
		}
		c.fiberBorrowErr(b, span, kind, name, false)
		return
	}
}

func (c *Checker) fiberBorrowErr(b *fiberBorrow, span Span, kind mutKind, name string, loop bool) {
	st := c.fibers
	if st.reported[span] {
		return
	}
	st.reported[span] = true
	act := "mutate"
	if kind == mutAssignVar {
		act = "assign to"
	}
	join := "join the fiber first"
	if b.holder != nil {
		join = fmt.Sprintf("join the fiber first (`%s.join()` in the same block as the spawn)", b.holder.Name)
	}
	if loop {
		c.errAt(span, "cannot %s '%s' in this loop: the fiber spawned at line %d in a previous iteration may still read it (spawn captures variables by reference); %s, or copy the value into a new binding (`let snapshot = %s`) and capture that", act, name, b.spawn.Line, join, name)
		return
	}
	c.errAt(span, "cannot %s '%s' while the fiber spawned at line %d may still read it (spawn captures variables by reference); %s, or copy the value into a new binding before the spawn (`let snapshot = %s`) and capture that", act, name, b.spawn.Line, join, name)
}

func (c *Checker) fiberLoopStart(f *loopFrame) {
	st := c.fiberSt()
	st.loopStart[f] = len(st.muts)
}

// fiberLoopEnd: a fiber spawned in this loop body and still running at the
// end of the body overlaps the next iteration's mutations of the variables it
// reads (the ones declared outside the loop).
func (c *Checker) fiberLoopEnd(f *loopFrame) {
	if c.fibers == nil {
		return
	}
	st := c.fibers
	start, ok := st.loopStart[f]
	delete(st.loopStart, f)
	if !ok || start > len(st.muts) {
		start = len(st.muts)
	}
	if len(c.loops) == 1 {
		defer func() { st.muts = st.muts[:0] }() // outermost loop done: no one looks back further
	}
	for _, b := range st.live {
		if b.released || !inLoopChain(b.loops, f) {
			continue
		}
		if b.sy.Scope == nil || !b.sy.Scope.encloses(f.outer) {
			continue // declared inside the loop: a fresh variable per iteration
		}
		for _, m := range st.muts[start:] {
			if m.sy != b.sy || (b.aliasT && m.kind != mutAssignVar) {
				continue
			}
			if m.span.Line > b.spawn.Line || (m.span.Line == b.spawn.Line && m.span.Col > b.spawn.Col) {
				continue // after the spawn: already reported directly
			}
			c.fiberBorrowErr(b, m.span, m.kind, b.sy.Name, true)
		}
	}
}

func inLoopChain(loops []*loopFrame, f *loopFrame) bool {
	for _, l := range loops {
		if l == f {
			return true
		}
	}
	return false
}
