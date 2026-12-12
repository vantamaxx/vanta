// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Compile-time constant evaluator: evaluates scalar/list expressions and
// const function calls without executing user code paths that have effects.
// Used by the checker to resolve const declarations and fixed-array lengths.

type constReturn struct{ v Value }

func EvalConstExpr(e Expr, vars map[string]Value, fns map[string]*FnDecl) (result Value, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			result, ok = nil, false
		}
	}()
	return EvalConstExprDepth(e, vars, fns, 0)
}

func EvalConstExprDepth(e Expr, vars map[string]Value, fns map[string]*FnDecl, depth int) (Value, bool) {
	if depth > 512 {
		return nil, false
	}
	switch ex := e.(type) {
	case *IntLit:
		return ex.Val, true
	case *FloatLit:
		return ex.Val, true
	case *StringLit:
		return ex.Val, true
	case *BoolLit:
		return ex.Val, true
	case *NilLit:
		return nil, true
	case *VarExpr:
		v, ok := vars[ex.Name]
		return v, ok
	case *ListLit:
		out := &VList{}
		for _, el := range ex.Elems {
			v, ok := EvalConstExprDepth(el, vars, fns, depth)
			if !ok {
				return nil, false
			}
			out.Elems = append(out.Elems, v)
		}
		return out, true
	case *UnaryExpr:
		v, ok := EvalConstExprDepth(ex.Expr, vars, fns, depth)
		if !ok {
			return nil, false
		}
		switch ex.Op {
		case "-":
			switch n := v.(type) {
			case int64:
				return -n, true
			case float64:
				return -n, true
			}
			return nil, false
		case "~":
			if iv, ok2 := v.(int64); ok2 {
				return ^iv, true
			}
			return nil, false
		case "!":
			return !truthy(v), true
		}
		return nil, false
	case *BinaryExpr:
		if ex.Op == "&&" {
			l, ok := EvalConstExprDepth(ex.Left, vars, fns, depth)
			if !ok || !truthy(l) {
				return false, ok
			}
			r, ok := EvalConstExprDepth(ex.Right, vars, fns, depth)
			return truthy(r), ok
		}
		if ex.Op == "||" {
			l, ok := EvalConstExprDepth(ex.Left, vars, fns, depth)
			if !ok {
				return nil, false
			}
			if truthy(l) {
				return true, true
			}
			r, ok := EvalConstExprDepth(ex.Right, vars, fns, depth)
			return truthy(r), ok
		}
		l, ok1 := EvalConstExprDepth(ex.Left, vars, fns, depth)
		r, ok2 := EvalConstExprDepth(ex.Right, vars, fns, depth)
		if !ok1 || !ok2 {
			return nil, false
		}
		switch ex.Op {
		case "+":
			if ls, ok := l.(string); ok {
				if rs, ok := r.(string); ok {
					return ls + rs, true
				}
				return nil, false
			}
			if ll, ok := l.(*VList); ok {
				if rl, ok := r.(*VList); ok {
					out := &VList{}
					out.Elems = append(out.Elems, ll.Elems...)
					out.Elems = append(out.Elems, rl.Elems...)
					return out, true
				}
				return nil, false
			}
			v, err := numericBinary("+", l, r, Span{})
			return v, err == nil
		case "-", "*", "/", "%", "**":
			v, err := numericBinary(ex.Op, l, r, Span{})
			return v, err == nil
		case "==":
			return valuesEqual(l, r), true
		case "!=":
			return !valuesEqual(l, r), true
		case "<", "<=", ">", ">=":
			cmp, okc := compareVals(l, r)
			if !okc {
				return nil, false
			}
			switch ex.Op {
			case "<":
				return cmp < 0, true
			case "<=":
				return cmp <= 0, true
			case ">":
				return cmp > 0, true
			default:
				return cmp >= 0, true
			}
		case "&", "|", "^", "<<", ">>":
			v, err := bitBinary(ex.Op, l, r, Span{})
			return v, err == nil
		case "in":
			return containsValue(r, l, Span{}), true
		}
		return nil, false
	case *IndexExpr:
		o, ok1 := EvalConstExprDepth(ex.Obj, vars, fns, depth)
		i, ok2 := EvalConstExprDepth(ex.Index, vars, fns, depth)
		if !ok1 || !ok2 {
			return nil, false
		}
		return indexValue(o, i, Span{}), true
	case *CallExpr:
		ve, ok := ex.Fn.(*VarExpr)
		if !ok {
			return nil, false
		}
		var args []Value
		for _, a := range ex.Args {
			v, ok := EvalConstExprDepth(a, vars, fns, depth)
			if !ok {
				return nil, false
			}
			args = append(args, v)
		}
		if fd, isConstFn := fns[ve.Name]; isConstFn {
			return EvalConstCall(fd, args, vars, fns, depth+1)
		}
		// scalar builtins allowed in const contexts
		switch ve.Name {
		case "abs":
			if len(args) == 1 {
				switch n := args[0].(type) {
				case int64:
					if n < 0 {
						return -n, true
					}
					return n, true
				case float64:
					if n < 0 {
						return -n, true
					}
					return n, true
				}
			}
		case "len":
			if len(args) == 1 {
				switch t := args[0].(type) {
				case string:
					return int64(len([]rune(t))), true
				case *VList:
					return int64(len(t.Elems)), true
				case *VDict:
					return int64(len(t.M)), true
				case *VArray:
					return int64(t.Len()), true
				}
			}
		case "min", "max":
			if len(args) >= 1 {
				best := args[0]
				for _, a := range args[1:] {
					cmp, okc := compareVals(a, best)
					if !okc {
						return nil, false
					}
					if (ve.Name == "min" && cmp < 0) || (ve.Name == "max" && cmp > 0) {
						best = a
					}
				}
				return best, true
			}
		}
		return nil, false
	case *AssignExpr:
		rv, ok := EvalConstExprDepth(ex.Value, vars, fns, depth)
		if !ok {
			return nil, false
		}
		switch tgt := ex.Target.(type) {
		case *VarExpr:
			vars[tgt.Name] = rv
			return rv, true
		case *IndexExpr:
			o, ok1 := EvalConstExprDepth(tgt.Obj, vars, fns, depth)
			i, ok2 := EvalConstExprDepth(tgt.Index, vars, fns, depth)
			if !ok1 || !ok2 {
				return nil, false
			}
			setIndexValue(o, i, rv, Span{})
			return rv, true
		}
		return nil, false
	case *IfExpr:
		c, ok := EvalConstExprDepth(ex.Cond, vars, fns, depth)
		if !ok {
			return nil, false
		}
		branch := ex.Else
		if truthy(c) {
			branch = ex.Then
		}
		if branch == nil {
			return nil, true
		}
		return EvalConstBlockValue(branch, vars, fns, depth+1)
	}
	return nil, false
}

func EvalConstBlockValue(stmts []Stmt, vars map[string]Value, fns map[string]*FnDecl, depth int) (Value, bool) {
	child := make(map[string]Value, len(vars))
	for k, v := range vars {
		child[k] = v
	}
	v, _, ok := EvalConstStmts(stmts, child, fns, depth)
	return v, ok
}

// evalConstStmts executes const-eligible statements; returns (value, returned, ok).
func EvalConstStmts(stmts []Stmt, vars map[string]Value, fns map[string]*FnDecl, depth int) (Value, bool, bool) {
	if depth > 512 {
		return nil, false, false
	}
	var last Value
	for _, st := range stmts {
		switch d := st.(type) {
		case *LetStmt:
			if d.Value == nil {
				vars[d.Name] = nil
				last = nil
				continue
			}
			v, ok := EvalConstExprDepth(d.Value, vars, fns, depth)
			if !ok {
				return nil, false, false
			}
			vars[d.Name] = v
			last = nil
		case *ExprStmt:
			// branch forms must propagate `return` to the caller
			if ife, isIf := d.Expr.(*IfExpr); isIf {
				c, okc := EvalConstExprDepth(ife.Cond, vars, fns, depth)
				if !okc {
					return nil, false, false
				}
				branch := ife.Else
				if truthy(c) {
					branch = ife.Then
				}
				if branch == nil {
					last = nil
					continue
				}
				v, ret, ok2 := ScopedConstBlock(branch, vars, fns, depth+1)
				if !ok2 {
					return nil, false, false
				}
				if ret {
					return v, true, true
				}
				last = v
				continue
			}
			if be, isBlock := d.Expr.(*BlockExpr); isBlock {
				v, ret, ok2 := ScopedConstBlock(be.Stmts, vars, fns, depth+1)
				if !ok2 {
					return nil, false, false
				}
				if ret {
					return v, true, true
				}
				last = v
				continue
			}
			v, ok := EvalConstExprDepth(d.Expr, vars, fns, depth)
			if !ok {
				return nil, false, false
			}
			last = v
		case *ReturnStmt:
			if d.Value == nil {
				return nil, true, true
			}
			v, ok := EvalConstExprDepth(d.Value, vars, fns, depth)
			return v, true, ok
		case *BlockStmt:
			v, ret, ok := ScopedConstBlock(d.Stmts, vars, fns, depth+1)
			if !ok {
				return nil, false, false
			}
			if ret {
				return v, true, true
			}
			last = v
		case *WhileStmt:
			for iter := 0; iter < 1000000; iter++ {
				c, ok := EvalConstExprDepth(d.Cond, vars, fns, depth)
				if !ok {
					return nil, false, false
				}
				if !truthy(c) {
					break
				}
				rv, ret, ok := ScopedConstBlock(d.Body, vars, fns, depth+1)
				if !ok {
					return nil, false, false
				}
				if ret {
					return rv, true, true
				}
			}
			last = nil
		default:
			return nil, false, false
		}
	}
	return last, false, true
}

// scopedConstBlock evaluates stmts in a child scope: mutations to existing
// outer variables persist; new locals do not leak.
func ScopedConstBlock(stmts []Stmt, vars map[string]Value, fns map[string]*FnDecl, depth int) (Value, bool, bool) {
	child := make(map[string]Value, len(vars))
	for k, v := range vars {
		child[k] = v
	}
	v, ret, ok := EvalConstStmts(stmts, child, fns, depth)
	if !ok {
		return nil, false, false
	}
	for k := range vars {
		vars[k] = child[k]
	}
	return v, ret, true
}

func EvalConstCall(fd *FnDecl, args []Value, vars map[string]Value, fns map[string]*FnDecl, depth int) (Value, bool) {
	if depth > 512 {
		return nil, false
	}
	child := make(map[string]Value, len(vars))
	for k, v := range vars {
		child[k] = v
	}
	if len(args) != len(fd.Params) {
		return nil, false
	}
	for i, p := range fd.Params {
		child[p.Name] = args[i]
	}
	v, _, ok := EvalConstStmts(fd.Body, child, fns, depth+1)
	if !ok {
		return nil, false
	}
	return v, true
}

// ValidateConstBody reports the first unsupported construct in a const fn body.
func ValidateConstBody(stmts []Stmt, constFns map[string]bool) string {
	var walkE func(e Expr) string
	var walkS func(stmts []Stmt) string
	walkE = func(e Expr) string {
		if e == nil {
			return ""
		}
		switch ex := e.(type) {
		case *FnExpr, *SpawnExpr, *MatchExpr, *FieldExpr, *SliceExpr, *AssignExpr:
			return "unsupported expression in const function"
		case *CallExpr:
			if ve, ok := ex.Fn.(*VarExpr); ok {
				if !constFns[ve.Name] {
					switch ve.Name {
					case "abs", "len", "min", "max", "int", "float", "str":
					default:
						return "call to non-const function '" + ve.Name + "' in const function"
					}
				}
			} else {
				return "only direct const function calls are allowed in const functions"
			}
			for _, a := range ex.Args {
				if msg := walkE(a); msg != "" {
					return msg
				}
			}
		case *BinaryExpr:
			if msg := walkE(ex.Left); msg != "" {
				return msg
			}
			return walkE(ex.Right)
		case *UnaryExpr:
			return walkE(ex.Expr)
		case *IndexExpr:
			if msg := walkE(ex.Obj); msg != "" {
				return msg
			}
			return walkE(ex.Index)
		case *IfExpr:
			if msg := walkE(ex.Cond); msg != "" {
				return msg
			}
			if msg := walkS(ex.Then); msg != "" {
				return msg
			}
			return walkS(ex.Else)
		case *ListLit:
			for _, el := range ex.Elems {
				if msg := walkE(el); msg != "" {
					return msg
				}
			}
		case *DictLit:
			for i := range ex.Keys {
				if msg := walkE(ex.Keys[i]); msg != "" {
					return msg
				}
				if msg := walkE(ex.Values[i]); msg != "" {
					return msg
				}
			}
		}
		return ""
	}
	walkS = func(stmts []Stmt) string {
		for _, st := range stmts {
			switch d := st.(type) {
			case *LetStmt:
				if msg := walkE(d.Value); msg != "" {
					return msg
				}
			case *ExprStmt:
				if msg := walkE(d.Expr); msg != "" {
					return msg
				}
			case *ReturnStmt:
				if msg := walkE(d.Value); msg != "" {
					return msg
				}
			case *BlockStmt:
				if msg := walkS(d.Stmts); msg != "" {
					return msg
				}
			case *WhileStmt:
				if msg := walkE(d.Cond); msg != "" {
					return msg
				}
				if msg := walkS(d.Body); msg != "" {
					return msg
				}
			case *ForStmt:
				if msg := walkE(d.Iter); msg != "" {
					return msg
				}
				if msg := walkS(d.Body); msg != "" {
					return msg
				}
			default:
				return "unsupported statement in const function"
			}
		}
		return ""
	}
	return walkS(stmts)
}
