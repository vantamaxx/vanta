// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// `break` and `continue` inside match arms on the VM.
//
// The VM compiles a match as a call of a compiler-generated wrapper function
// (see the MatchExpr case of compileExpr), so a `break`/`continue` written in
// an arm sits in a different function from its loop. transformMatchArms
// rewrites such a statement into `return __vanta_break()` /
// `return __vanta_continue()`, which return a *VLoopSignal. At the call
// site the compiler tests the result (OpJumpIfBreakSig / OpJumpIfContSig):
// when the loop is in the calling function it pops the signal and performs
// the real break/continue there; when the caller is itself a match wrapper
// it returns the signal unchanged, so it travels outward to the function
// that owns the loop.

// VLoopSignal is the value a match wrapper returns for a `break`/`continue`.
type VLoopSignal struct{ Break bool }

var (
	loopSignalBreak    = &VLoopSignal{Break: true}
	loopSignalContinue = &VLoopSignal{Break: false}
)

// armTransform carries the state of transformMatchArms.
type armTransform struct {
	loopCtl bool // an arm breaks/continues a loop outside the match
}

func addLoopCtlBuiltins(m map[string]Value) {
	m["__vanta_break"] = bi("__vanta_break", func(ctx *CallCtx, args []Value) (Value, error) {
		return loopSignalBreak, nil
	})
	m["__vanta_continue"] = bi("__vanta_continue", func(ctx *CallCtx, args []Value) (Value, error) {
		return loopSignalContinue, nil
	})
}

// makeLoopSignalReturn turns a `break`/`continue` statement into
// `return __vanta_break()` / `return __vanta_continue()`.
func makeLoopSignalReturn(st Stmt) Stmt {
	span := st.GetSpan()
	name := "__vanta_continue"
	if _, isBreak := st.(*BreakStmt); isBreak {
		name = "__vanta_break"
	}
	ve := &VarExpr{Name: name}
	ve.Pos = span
	call := &CallExpr{Fn: ve}
	call.Pos = span
	rs := &ReturnStmt{Value: call}
	rs.Pos = span
	return rs
}

func isLoopSignal(v vmVal, wantBreak bool) bool {
	if v.tag != vtObj {
		return false
	}
	sig, ok := v.obj.(*VLoopSignal)
	return ok && sig.Break == wantBreak
}

// emitLoopSignalExit is the code at a match call site that a loop signal
// jumps to (the signal is on top of the stack).
func (c *Compiler) emitLoopSignalExit(isBreak bool, span Span) {
	switch {
	case len(c.loops) > 0:
		// The match may sit inside a larger expression or a `let` whose
		// slot is reserved but not yet filled: drop the signal and every
		// temporary above the initialised locals, then break/continue as if
		// the statement had been written here, seeing only those locals.
		live := len(c.locals)
		for i, l := range c.locals {
			if l.Depth == -1 {
				live = i
				break
			}
		}
		c.emit(OpTruncStack, live, span)
		saved := c.locals
		c.locals = append([]Local(nil), c.locals[:live]...)
		if isBreak {
			bs := &BreakStmt{}
			bs.Pos = span
			c.compileStmt(bs)
		} else {
			cs := &ContinueStmt{}
			cs.Pos = span
			c.compileStmt(cs)
		}
		c.locals = saved
	case c.matchDepth > 0:
		c.emit(OpReturn, 0, span) // pass the signal to the enclosing match's caller
	default:
		if isBreak {
			c.fail(span, "'break' outside a loop")
		}
		c.fail(span, "'continue' outside a loop")
	}
}

// exprEscapesLoop reports whether evaluating e can execute a `break` or
// `continue` that leaves e for a loop outside it (loops = loops entered
// inside e so far). Function and spawn bodies are boundaries.
func exprEscapesLoop(e Expr, loops int) bool {
	found := false
	var st func(stmts []Stmt, loops int)
	var ex func(e Expr, loops int)
	st = func(stmts []Stmt, loops int) {
		for _, s := range stmts {
			if found {
				return
			}
			switch d := s.(type) {
			case *BreakStmt, *ContinueStmt:
				if loops == 0 {
					found = true
				}
			case *ExprStmt:
				ex(d.Expr, loops)
			case *LetStmt:
				ex(d.Value, loops)
			case *LetTupleStmt:
				ex(d.Value, loops)
			case *ReturnStmt:
				ex(d.Value, loops)
			case *ThrowStmt:
				ex(d.Value, loops)
			case *DeferStmt:
				ex(d.Expr, loops)
			case *YieldStmt:
				ex(d.Value, loops)
			case *BlockStmt:
				st(d.Stmts, loops)
			case *UnsafeStmt:
				st(d.Body, loops)
			case *WhileStmt:
				ex(d.Cond, loops)
				st(d.Body, loops+1)
			case *ForStmt:
				ex(d.Iter, loops)
				st(d.Body, loops+1)
			case *TryStmt:
				st(d.Body, loops)
				st(d.CatchBody, loops)
				st(d.Finally, loops)
			}
		}
	}
	ex = func(e Expr, loops int) {
		if e == nil || found {
			return
		}
		switch x := e.(type) {
		case *BlockExpr:
			st(x.Stmts, loops)
		case *IfExpr:
			ex(x.Cond, loops)
			st(x.Then, loops)
			st(x.Else, loops)
		case *MatchExpr:
			ex(x.Scr, loops)
			for _, a := range x.Arms {
				ex(a.Guard, loops)
				ex(a.Body, loops)
			}
		case *BinaryExpr:
			ex(x.Left, loops)
			ex(x.Right, loops)
		case *UnaryExpr:
			ex(x.Expr, loops)
		case *CallExpr:
			ex(x.Fn, loops)
			for _, a := range x.Args {
				ex(a, loops)
			}
		case *IndexExpr:
			ex(x.Obj, loops)
			ex(x.Index, loops)
		case *SliceExpr:
			ex(x.Obj, loops)
			ex(x.Lo, loops)
			ex(x.Hi, loops)
		case *FieldExpr:
			ex(x.Obj, loops)
		case *AssignExpr:
			ex(x.Target, loops)
			ex(x.Value, loops)
		case *ListLit:
			for _, el := range x.Elems {
				ex(el, loops)
			}
		case *TupleLit:
			for _, el := range x.Elems {
				ex(el, loops)
			}
		case *DictLit:
			for i := range x.Keys {
				ex(x.Keys[i], loops)
				ex(x.Values[i], loops)
			}
		case *TryPropExpr:
			ex(x.Expr, loops)
		case *RecvExpr:
			ex(x.Ch, loops)
		}
	}
	ex(e, loops)
	return found
}
