// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Program-wide pre-pass of the static verifier: which variables can change
// behind the back of the code that uses them (through calls, closures,
// references, fibers or parallel loop iterations), plus generic AST walks.

// walkStmts / walkExprs visit every statement and expression under the
// given nodes, in source order. visitE returning false skips an
// expression's children. Function bodies (FnExpr, SpawnExpr, nested
// FnDecl) are entered only when intoFns is set.
type AstWalker struct {
	VisitE  func(Expr) bool
	VisitS  func(Stmt) bool
	IntoFns bool
}

func (w *AstWalker) Stmts(list []Stmt) {
	for _, s := range list {
		w.stmt(s)
	}
}

func (w *AstWalker) stmt(s Stmt) {
	if s == nil {
		return
	}
	if w.VisitS != nil && !w.VisitS(s) {
		return
	}
	switch d := s.(type) {
	case *ExprStmt:
		w.expr(d.Expr)
	case *LetStmt:
		w.expr(d.Value)
	case *LetTupleStmt:
		w.expr(d.Value)
	case *FnDecl:
		if w.IntoFns {
			for _, r := range d.Requires {
				w.expr(r)
			}
			for _, e := range d.Ensures {
				w.expr(e)
			}
			w.Stmts(d.Body)
		}
	case *ImplDecl:
		if w.IntoFns {
			for _, m := range d.Methods {
				w.stmt(m)
			}
		}
	case *ReturnStmt:
		w.expr(d.Value)
	case *WhileStmt:
		w.expr(d.Cond)
		w.Stmts(d.Body)
	case *ForStmt:
		w.expr(d.Iter)
		w.Stmts(d.Body)
	case *UnsafeStmt:
		w.Stmts(d.Body)
	case *YieldStmt:
		w.expr(d.Value)
	case *DeferStmt:
		w.expr(d.Expr)
	case *ThrowStmt:
		w.expr(d.Value)
	case *TryStmt:
		w.Stmts(d.Body)
		w.Stmts(d.CatchBody)
		w.Stmts(d.Finally)
	case *BlockStmt:
		w.Stmts(d.Stmts)
	}
}

func (w *AstWalker) expr(e Expr) {
	if e == nil {
		return
	}
	if w.VisitE != nil && !w.VisitE(e) {
		return
	}
	switch ex := e.(type) {
	case *ListLit:
		for _, x := range ex.Elems {
			w.expr(x)
		}
	case *TupleLit:
		for _, x := range ex.Elems {
			w.expr(x)
		}
	case *DictLit:
		for i := range ex.Keys {
			w.expr(ex.Keys[i])
			w.expr(ex.Values[i])
		}
	case *TryPropExpr:
		w.expr(ex.Expr)
	case *BinaryExpr:
		w.expr(ex.Left)
		w.expr(ex.Right)
	case *UnaryExpr:
		w.expr(ex.Expr)
	case *CallExpr:
		w.expr(ex.Fn)
		for _, a := range ex.Args {
			w.expr(a)
		}
	case *IndexExpr:
		w.expr(ex.Obj)
		w.expr(ex.Index)
	case *SliceExpr:
		w.expr(ex.Obj)
		w.expr(ex.Lo)
		w.expr(ex.Hi)
	case *FieldExpr:
		w.expr(ex.Obj)
	case *AssignExpr:
		w.expr(ex.Target)
		w.expr(ex.Value)
	case *IfExpr:
		w.expr(ex.Cond)
		w.Stmts(ex.Then)
		w.Stmts(ex.Else)
	case *BlockExpr:
		w.Stmts(ex.Stmts)
	case *MatchExpr:
		w.expr(ex.Scr)
		for _, a := range ex.Arms {
			w.expr(a.Guard)
			w.expr(a.Body)
		}
	case *FnExpr:
		if w.IntoFns {
			w.Stmts(ex.Body)
		}
	case *SpawnExpr:
		if w.IntoFns {
			w.Stmts(ex.Body)
		}
	case *RecvExpr:
		w.expr(ex.Ch)
	}
}

func walkExpr(e Expr, f func(Expr) bool) {
	(&AstWalker{VisitE: f}).expr(e)
}

func walkExprNames(e Expr, f func(string)) {
	walkExpr(e, func(x Expr) bool {
		if ve, ok := x.(*VarExpr); ok {
			f(ve.Name)
		}
		return true
	})
}

// walkDecls reports every name the statements declare (outside nested
// function bodies), and calls onFinally if they contain a finally block.
func walkDecls(list []Stmt, f func(string), onFinally func()) {
	w := &AstWalker{}
	w.VisitS = func(s Stmt) bool {
		switch d := s.(type) {
		case *LetStmt:
			f(d.Name)
		case *LetTupleStmt:
			for _, n := range d.Names {
				f(n)
			}
		case *ForStmt:
			f(d.Var)
		case *FnDecl:
			f(d.Name)
		case *TryStmt:
			f(d.CatchVar)
			if d.HasFinallyClause() && onFinally != nil {
				onFinally()
			}
		}
		return true
	}
	w.VisitE = func(e Expr) bool {
		if m, ok := e.(*MatchExpr); ok {
			for _, a := range m.Arms {
				for _, p := range a.Patterns {
					for _, n := range patternNames(p) {
						f(n)
					}
				}
			}
		}
		return true
	}
	w.Stmts(list)
}

func declNames(list []Stmt) []string {
	var out []string
	walkDecls(list, func(n string) { out = append(out, n) }, nil)
	return out
}

// placeRootName is the variable at the root of a place (x, x.f, x[i], *x).
func placeRootName(e Expr) string {
	for {
		switch p := e.(type) {
		case *VarExpr:
			return p.Name
		case *FieldExpr:
			e = p.Obj
		case *IndexExpr:
			e = p.Obj
		case *UnaryExpr:
			if p.Op != "*" {
				return ""
			}
			e = p.Expr
		default:
			return ""
		}
	}
}

// collectEffects over-approximates what running stmts may change: the
// variables it assigns, declares, takes &mut of or calls methods on, and
// whether it makes any call (which may change anything a call can).
func collectEffects(list []Stmt) ([]string, bool) {
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	calls := false
	w := &AstWalker{}
	w.VisitE = func(e Expr) bool {
		switch ex := e.(type) {
		case *AssignExpr:
			add(placeRootName(ex.Target))
		case *UnaryExpr:
			if ex.Op == "&mut" {
				add(placeRootName(ex.Expr))
			}
		case *CallExpr:
			calls = true
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				add(placeRootName(fe.Obj))
			}
		case *SpawnExpr, *RecvExpr:
			calls = true
		case *BinaryExpr:
			if ex.Op == "<-" {
				calls = true
			}
		}
		return true
	}
	w.Stmts(list)
	walkDecls(list, add, nil)
	return names, calls
}

// ---- free-variable scan ----

const (
	fMut   uint8 = 1 // assigned, &mut-borrowed or receiver of a method that may modify it
	fShare uint8 = 2 // used as a whole (non-scalar) value: its storage may be shared
)

type freeScan struct {
	v      *staticVerifier
	scopes []map[string]bool
	free   map[string]uint8
	// inFn: scanning a function-like body (as opposed to top-level code)
	inFn bool
}

func (s *freeScan) push() { s.scopes = append(s.scopes, map[string]bool{}) }
func (s *freeScan) pop()  { s.scopes = s.scopes[:len(s.scopes)-1] }

func (s *freeScan) bind(n string) {
	if n != "" {
		s.scopes[len(s.scopes)-1][n] = true
	}
}

func (s *freeScan) bound(n string) bool {
	for _, m := range s.scopes {
		if m[n] {
			return true
		}
	}
	return false
}

func (s *freeScan) use(n string, flag uint8) {
	if n == "" || flag == 0 || s.bound(n) {
		return
	}
	s.free[n] |= flag
}

func (s *freeScan) stmts(list []Stmt) {
	s.push()
	for _, st := range list {
		s.stmt(st)
	}
	s.pop()
}

func (s *freeScan) stmt(st Stmt) {
	switch d := st.(type) {
	case *ExprStmt:
		s.expr(d.Expr, 0)
	case *LetStmt:
		s.expr(d.Value, 0)
		s.bind(d.Name)
	case *LetTupleStmt:
		s.expr(d.Value, 0)
		for _, n := range d.Names {
			s.bind(n)
		}
	case *FnDecl:
		s.bind(d.Name)
		s.nested(d.Params, d.Body, kindFn)
	case *ImplDecl:
		for _, m := range d.Methods {
			s.nested(m.Params, m.Body, kindFn)
		}
	case *ReturnStmt:
		s.expr(d.Value, 0)
	case *WhileStmt:
		s.expr(d.Cond, 0)
		s.stmts(d.Body)
	case *ForStmt:
		s.iterExpr(d.Iter)
		if d.Parallel {
			s.parBody(d)
		}
		s.push()
		s.bind(d.Var)
		s.stmts(d.Body)
		s.pop()
	case *UnsafeStmt:
		s.stmts(d.Body)
	case *YieldStmt:
		s.expr(d.Value, 0)
	case *DeferStmt:
		s.expr(d.Expr, 0)
	case *ThrowStmt:
		s.expr(d.Value, 0)
	case *TryStmt:
		s.stmts(d.Body)
		s.push()
		s.bind(d.CatchVar)
		s.stmts(d.CatchBody)
		s.pop()
		s.stmts(d.Finally)
	case *BlockStmt:
		s.stmts(d.Stmts)
	}
}

func (s *freeScan) iterExpr(e Expr) {
	if ve, ok := e.(*VarExpr); ok {
		_ = ve // iterating reads the variable; it neither modifies nor shares it
		return
	}
	s.expr(e, 0)
}

const (
	kindFn = iota
	kindSpawn
	kindPar
)

// nested scans a function-like body. Its free variables are free (or
// bound) here too; the ones it modifies or shares are recorded as escaped
// (any call may run that body), and for fibers as never tracked.
func (s *freeScan) nested(params []Param, body []Stmt, kind int) {
	inner := &freeScan{v: s.v, free: map[string]uint8{}, inFn: true}
	inner.push()
	for _, p := range params {
		inner.bind(p.Name)
	}
	inner.stmts(body)
	inner.pop()
	for n, fl := range inner.free {
		s.v.escaped[n] = true
		if kind == kindSpawn {
			s.v.neverTrack[n] = true
		}
		s.use(n, fl)
	}
	s.scanBodyHazards(body)
}

// parBody: a `par for` body runs its iterations concurrently. Variables it
// modifies that live outside it are never tracked; if it makes calls or
// may change a container's length, the whole body is analysed without
// facts about shared state (parUnsafe).
func (s *freeScan) parBody(d *ForStmt) {
	inner := &freeScan{v: s.v, free: map[string]uint8{}, inFn: true}
	inner.push()
	inner.bind(d.Var)
	inner.stmts(d.Body)
	inner.pop()
	for n, fl := range inner.free {
		if fl&fMut != 0 {
			s.v.neverTrack[n] = true
		}
	}
	unsafe := false
	(&AstWalker{IntoFns: true, VisitE: func(e Expr) bool {
		switch ex := e.(type) {
		case *CallExpr:
			if fv, ok := ex.Fn.(*VarExpr); ok && s.v.isBuiltinName(fv.Name) {
				return true
			}
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				if t := s.v.typeOf(fe.Obj); t != nil && t.Kind == "module" {
					return true
				}
				if lenPreserving[fe.Name] {
					return true
				}
			}
			unsafe = true
		case *SpawnExpr, *RecvExpr:
			unsafe = true
		case *BinaryExpr:
			if ex.Op == "<-" {
				unsafe = true
			}
		}
		return true
	}}).Stmts(d.Body)
	if unsafe {
		s.v.parUnsafe[d] = true
	}
}

// scanBodyHazards notes, for a function-like body, operations that can
// shrink (or grow) a container whose storage a caller may share.
func (s *freeScan) scanBodyHazards(body []Stmt) {
	(&AstWalker{IntoFns: true, VisitE: func(e Expr) bool {
		switch ex := e.(type) {
		case *CallExpr:
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				t := derefT(s.v.typeOf(fe.Obj))
				if t != nil && (t.Kind == "module" || scalarKind(t.Kind) || t.Kind == "map" || t.Kind == "set" ||
					t.Kind == "option" || t.Kind == "result" || t.Kind == "tuple" || t.Kind == "regex") {
					return true
				}
				switch {
				case lenPreserving[fe.Name]:
				case fe.Name == "push" || fe.Name == "append":
					s.v.contGrowFns = true
				default:
					s.v.contMutFns = true
				}
			}
		case *AssignExpr:
			if u, ok := ex.Target.(*UnaryExpr); ok && u.Op == "*" {
				s.v.contMutFns = true
			} else if _, ok := ex.Target.(*VarExpr); ok && ex.Op != "=" {
				if ck := contKind(s.v.typeOf(ex.Target)); ck != 0 {
					s.v.contMutFns = true
				}
			}
		}
		return true
	}}).Stmts(body)
}

func (s *freeScan) expr(e Expr, _ uint8) {
	if e == nil {
		return
	}
	switch ex := e.(type) {
	case *VarExpr:
		t := s.v.typeOf(ex)
		if t == nil || !scalarKind(t.Kind) {
			s.use(ex.Name, fShare)
		}
	case *IntLit, *FloatLit, *StringLit, *BoolLit, *NilLit:
	case *ListLit:
		for _, x := range ex.Elems {
			s.expr(x, 0)
		}
	case *TupleLit:
		for _, x := range ex.Elems {
			s.expr(x, 0)
		}
	case *DictLit:
		for i := range ex.Keys {
			s.expr(ex.Keys[i], 0)
			s.expr(ex.Values[i], 0)
		}
	case *TryPropExpr:
		s.expr(ex.Expr, 0)
	case *BinaryExpr:
		s.expr(ex.Left, 0)
		s.expr(ex.Right, 0)
	case *UnaryExpr:
		switch ex.Op {
		case "&":
			s.place(ex.Expr, 0)
		case "&mut":
			s.place(ex.Expr, fMut)
		default:
			s.expr(ex.Expr, 0)
		}
	case *CallExpr:
		s.call(ex)
	case *IndexExpr:
		s.place(ex, 0)
	case *SliceExpr:
		s.place(ex.Obj, 0)
		s.expr(ex.Lo, 0)
		s.expr(ex.Hi, 0)
	case *FieldExpr:
		s.place(ex.Obj, 0)
	case *AssignExpr:
		s.expr(ex.Value, 0)
		s.place(ex.Target, fMut)
	case *IfExpr:
		s.expr(ex.Cond, 0)
		s.stmts(ex.Then)
		s.stmts(ex.Else)
	case *BlockExpr:
		s.stmts(ex.Stmts)
	case *MatchExpr:
		s.expr(ex.Scr, 0)
		for _, a := range ex.Arms {
			s.push()
			for _, p := range a.Patterns {
				for _, n := range patternNames(p) {
					s.bind(n)
				}
			}
			s.expr(a.Guard, 0)
			s.expr(a.Body, 0)
			s.pop()
		}
	case *FnExpr:
		s.nested(ex.Params, ex.Body, kindFn)
	case *SpawnExpr:
		s.v.hasSpawn = true
		s.nested(nil, ex.Body, kindSpawn)
	case *RecvExpr:
		s.expr(ex.Ch, 0)
	}
}

// place scans an assignable place; flag applies to its root variable.
// Indexes inside it are ordinary reads.
func (s *freeScan) place(e Expr, flag uint8) {
	switch p := e.(type) {
	case *VarExpr:
		s.use(p.Name, flag)
	case *FieldExpr:
		s.place(p.Obj, flag)
	case *IndexExpr:
		// writing an element changes neither the container's length nor
		// any int variable
		s.place(p.Obj, 0)
		s.expr(p.Index, 0)
	case *UnaryExpr:
		if p.Op == "*" {
			s.place(p.Expr, flag)
			return
		}
		s.expr(p, 0)
	default:
		s.expr(p, 0)
	}
}

func (s *freeScan) call(ce *CallExpr) {
	switch fn := ce.Fn.(type) {
	case *VarExpr:
		if fn.Name == "len" && len(ce.Args) == 1 {
			s.place(ce.Args[0], 0)
			return
		}
		if fn.Name == "copy" && len(ce.Args) == 1 {
			s.place(ce.Args[0], 0)
			return
		}
		s.use(fn.Name, 0)
	case *FieldExpr:
		t := derefT(s.v.typeOf(fn.Obj))
		flag := uint8(0)
		if t == nil || !(t.Kind == "module" || scalarKind(t.Kind)) {
			if !lenPreserving[fn.Name] {
				flag = fMut
			}
			if fn.Name == "split_at_mut" {
				flag = fMut | fShare
			}
		}
		s.place(fn.Obj, flag)
	default:
		s.expr(ce.Fn, 0)
	}
	for _, a := range ce.Args {
		if u, ok := a.(*UnaryExpr); ok && u.Op == "&mut" {
			s.place(u.Expr, fMut)
			continue
		}
		s.expr(a, 0)
	}
}

func (v *staticVerifier) isBuiltinName(name string) bool {
	if _, ok := BuiltinCheckSigs[name]; !ok {
		return false
	}
	_, user := v.topFns[name]
	return !user && !v.topLets[name]
}

// scanProgram runs the pre-pass over the whole program.
func (v *staticVerifier) scanProgram(prog []Stmt) {
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			if _, dup := v.topFns[d.Name]; dup {
				v.topFns[d.Name] = nil
			} else {
				v.topFns[d.Name] = d
			}
		case *LetStmt:
			v.topLets[d.Name] = true
		case *LetTupleStmt:
			for _, n := range d.Names {
				v.topLets[n] = true
			}
		}
	}
	top := &freeScan{v: v, free: map[string]uint8{}}
	top.stmts(prog)

	// &mut of a variable anywhere but directly as a call argument creates a
	// reference the verifier does not follow: never track that variable.
	directArgs := map[*UnaryExpr]bool{}
	w := &AstWalker{IntoFns: true}
	w.VisitE = func(e Expr) bool {
		switch ex := e.(type) {
		case *CallExpr:
			for _, a := range ex.Args {
				if u, ok := a.(*UnaryExpr); ok {
					directArgs[u] = true
				}
			}
		case *UnaryExpr:
			if ex.Op == "&mut" && !directArgs[ex] {
				if ve, ok := ex.Expr.(*VarExpr); ok {
					v.neverTrack[ve.Name] = true
				}
				if u2, ok := ex.Expr.(*UnaryExpr); ok && u2.Op == "*" {
					if n := placeRootName(u2); n != "" {
						v.neverTrack[n] = true
					}
				}
			}
			if ex.Op == "&" || ex.Op == "&mut" {
				v.markSnap(ex.Expr)
			}
		case *AssignExpr:
			if ix, ok := ex.Target.(*IndexExpr); ok {
				v.markSnap(ix)
			}
			if ix, ok := ex.Value.(*IndexExpr); ok {
				v.markSnap(ix)
			}
		}
		return true
	}
	w.VisitS = func(s Stmt) bool {
		if l, ok := s.(*LetStmt); ok {
			if ix, ok2 := l.Value.(*IndexExpr); ok2 {
				v.markSnap(ix)
			}
		}
		return true
	}
	w.Stmts(prog)
}

// markSnap asks the verifier to relate the index of e (an index place, or
// a field path over one) to other index expressions on the same variable.
func (v *staticVerifier) markSnap(e Expr) {
	for {
		switch p := e.(type) {
		case *FieldExpr:
			e = p.Obj
			continue
		case *IndexExpr:
			if ve, ok := p.Obj.(*VarExpr); ok && !v.snapIdx[p] {
				v.snapIdx[p] = true
				v.snapRoots[ve.Name] = append(v.snapRoots[ve.Name], p)
			}
		}
		return
	}
}
