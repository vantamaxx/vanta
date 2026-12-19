package compiler

import "math"

// Fused binary instructions (OpBinLL/LK/KL/TL/TK) read their operands
// straight from local slots (L), the constant pool (K) or the stack top (T)
// instead of pushing them first, so `zx * zx` or `x + 1.0` is one dispatch
// instead of three. Arg is the underlying binary opcode (OpAdd … OpPower,
// OpLess … OpGreaterEq, OpEqual); the semantics are exactly those of that
// opcode on the same two values (vmBinSlow is the full reference path).

// fusableBinOps maps source operators to the opcode a fused instruction runs.
var fusableBinOps = map[string]Opcode{
	"+": OpAdd, "-": OpSubtract, "*": OpMultiply, "/": OpDivide, "%": OpModulo,
	"<": OpLess, "<=": OpLessEq, ">": OpGreater, ">=": OpGreaterEq,
	"==": OpEqual, "!=": OpEqual,
}

// vmBinFast handles the common numeric cases; ok=false sends the caller to
// vmBinSlow (mixed int/float, overflow or division errors, non-numbers).
func vmBinFast(op Opcode, a, b vmVal) (vmVal, bool) {
	if a.tag == vTFloat && b.tag == vTFloat {
		af, bf := math.Float64frombits(a.num), math.Float64frombits(b.num)
		switch op {
		case OpAdd:
			return vmFloat(af + bf), true
		case OpSubtract:
			return vmFloat(af - bf), true
		case OpMultiply:
			return vmFloat(af * bf), true
		case OpDivide:
			return vmFloat(af / bf), true
		case OpLess:
			return vmBool(af < bf), true
		case OpLessEq:
			return vmBool(!(af > bf)), true
		case OpGreater:
			return vmBool(af > bf), true
		case OpGreaterEq:
			return vmBool(!(af < bf)), true
		case OpEqual:
			return vmBool(af == bf), true
		}
		return vmVal{}, false
	}
	if a.tag == vTInt && b.tag == vTInt {
		ai, bi := int64(a.num), int64(b.num)
		switch op {
		case OpAdd:
			r, ok := checkedAdd64(ai, bi)
			return vmInt(r), ok
		case OpSubtract:
			r, ok := checkedSub64(ai, bi)
			return vmInt(r), ok
		case OpMultiply:
			r, ok := checkedMul64(ai, bi)
			return vmInt(r), ok
		case OpLess:
			return vmBool(ai < bi), true
		case OpLessEq:
			return vmBool(ai <= bi), true
		case OpGreater:
			return vmBool(ai > bi), true
		case OpGreaterEq:
			return vmBool(ai >= bi), true
		case OpEqual:
			return vmBool(ai == bi), true
		}
	}
	return vmVal{}, false
}

// vmBinSlow is the complete semantics of the stack opcodes OpAdd … OpEqual
// for one pair of operands (kept in step with their handlers in dispatch).
func (vm *VM) vmBinSlow(op Opcode, a, b vmVal, f *callFrame, ip int) vmVal {
	f.IP = ip
	switch op {
	case OpEqual:
		switch {
		case a.tag == vTInt && b.tag == vTInt:
			return vmBool(int64(a.num) == int64(b.num))
		case a.tag == vTBool && b.tag == vTBool:
			return vmBool(a.num == b.num)
		case a.tag == vTFloat && b.tag == vTFloat:
			return vmBool(math.Float64frombits(a.num) == math.Float64frombits(b.num))
		case a.tag == vTInt && b.tag == vTFloat:
			return vmBool(float64(int64(a.num)) == math.Float64frombits(b.num))
		case a.tag == vTFloat && b.tag == vTInt:
			return vmBool(math.Float64frombits(a.num) == float64(int64(b.num)))
		}
		return vmBool(valuesEqual(a.toValue(), b.toValue()))
	case OpLess, OpLessEq, OpGreater, OpGreaterEq:
		if a.tag == vTInt && b.tag == vTInt {
			ai, bi := int64(a.num), int64(b.num)
			switch op {
			case OpLess:
				return vmBool(ai < bi)
			case OpGreater:
				return vmBool(ai > bi)
			case OpLessEq:
				return vmBool(ai <= bi)
			}
			return vmBool(ai >= bi)
		}
		if (a.tag == vTFloat || a.tag == vTInt) && (b.tag == vTFloat || b.tag == vTInt) {
			af, bf := vmNumAsFloat(a), vmNumAsFloat(b)
			switch op {
			case OpLess:
				return vmBool(af < bf)
			case OpGreater:
				return vmBool(af > bf)
			case OpLessEq:
				return vmBool(!(af > bf))
			}
			return vmBool(!(af < bf))
		}
		av, bv := a.toValue(), b.toValue()
		cmp, ok := compareVals(av, bv)
		if !ok {
			panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with %s", typeNameOf(av), typeNameOf(bv)))
		}
		switch op {
		case OpGreater:
			return vmBool(cmp > 0)
		case OpLess:
			return vmBool(cmp < 0)
		case OpGreaterEq:
			return vmBool(cmp >= 0)
		}
		return vmBool(cmp <= 0)
	}
	if a.tag == vTInt && b.tag == vTInt {
		ai, bi := int64(a.num), int64(b.num)
		switch op {
		case OpAdd:
			r, ok := checkedAdd64(ai, bi)
			if !ok {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(r)
		case OpSubtract:
			r, ok := checkedSub64(ai, bi)
			if !ok {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(r)
		case OpMultiply:
			r, ok := checkedMul64(ai, bi)
			if !ok {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(r)
		case OpDivide:
			if bi == 0 {
				panic(RtErr(vm.spanAtIP(f, ip), "division by zero"))
			}
			if ai == math.MinInt64 && bi == -1 {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(ai / bi)
		case OpModulo:
			if bi == 0 {
				panic(RtErr(vm.spanAtIP(f, ip), "modulo by zero"))
			}
			if ai == math.MinInt64 && bi == -1 {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(ai % bi)
		case OpPower:
			if bi < 0 {
				return vmFloat(math.Pow(float64(ai), float64(bi)))
			}
			r, ok := checkedPow64(ai, bi)
			if !ok {
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			return vmInt(r)
		}
	}
	if (a.tag == vTFloat || a.tag == vTInt) && (b.tag == vTFloat || b.tag == vTInt) {
		af, bf := vmNumAsFloat(a), vmNumAsFloat(b)
		switch op {
		case OpAdd:
			return vmFloat(af + bf)
		case OpSubtract:
			return vmFloat(af - bf)
		case OpMultiply:
			return vmFloat(af * bf)
		case OpDivide:
			return vmFloat(af / bf)
		case OpModulo:
			return vmFloat(math.Mod(af, bf))
		case OpPower:
			return vmFloat(math.Pow(af, bf))
		}
	}
	return toVMVal(vm.binaryOp(op, a.toValue(), b.toValue(), vm.spanAtIP(f, ip)))
}

func vmNumAsFloat(v vmVal) float64 {
	if v.tag == vTFloat {
		return math.Float64frombits(v.num)
	}
	return float64(int64(v.num))
}

// fusedOperand classifies a binary operand for fusion: a plain local read
// (kind 1, idx = slot) or a numeric literal (kind 2, idx = constant index).
// Anything else (or a value with a dynamic type check) is kind 0.
func (c *Compiler) fusedOperand(e Expr, span Span) (kind, idx int) {
	if e.DynWant() != nil {
		return 0, 0
	}
	switch x := e.(type) {
	case *VarExpr:
		if slot, ok := c.resolveLocal(x.Name, span); ok {
			return 1, slot
		}
	case *IntLit:
		return 2, -1
	case *FloatLit:
		return 2, -1
	}
	return 0, 0
}

func (c *Compiler) fusedConst(e Expr) int {
	switch x := e.(type) {
	case *IntLit:
		return c.makeConstant(x.Val)
	case *FloatLit:
		return c.makeConstant(x.Val)
	}
	panic("fusedConst: not a literal")
}

// tryFusedBinary emits one fused instruction for `l op r` when at least one
// side is a local or literal. Evaluation order is unchanged: a stack-top (T)
// operand is always the left one, compiled before the right side is read.
func (c *Compiler) tryFusedBinary(ex *BinaryExpr, span Span) bool {
	op, ok := fusableBinOps[ex.Op]
	if !ok {
		return false
	}
	lk, lslot := c.fusedOperand(ex.Left, span)
	rk, rslot := c.fusedOperand(ex.Right, span)
	switch {
	case rk == 0:
		return false
	case lk == 1 && rk == 1:
		c.emit3(OpBinLL, int(op), lslot, rslot, span)
	case lk == 1 && rk == 2:
		c.emit3(OpBinLK, int(op), lslot, c.fusedConst(ex.Right), span)
	case lk == 2 && rk == 1:
		c.emit3(OpBinKL, int(op), c.fusedConst(ex.Left), rslot, span)
	case lk == 2 && rk == 2:
		return false
	case rk == 1:
		c.compileExpr(ex.Left)
		c.emit3(OpBinTL, int(op), rslot, 0, span)
	default:
		c.compileExpr(ex.Left)
		c.emit3(OpBinTK, int(op), c.fusedConst(ex.Right), 0, span)
	}
	if ex.Op == "!=" {
		c.emit(OpNot, 0, span)
	}
	return true
}

func isStringVal(v Value) bool {
	_, ok := v.(string)
	return ok
}

// tryFusedCmpJump compiles a loop/if condition `expr cmp local` or
// `expr cmp literal` as the left expression plus one OpCmpJumpTL/TK, which
// does what OpBinTL/TK followed by OpJumpIfFalse would do.
func (c *Compiler) tryFusedCmpJump(cond Expr, span Span) (condJump, bool) {
	be, ok := cond.(*BinaryExpr)
	if !ok || cond.DynWant() != nil {
		return condJump{}, false
	}
	switch be.Op {
	case "<", "<=", ">", ">=", "==":
	default:
		return condJump{}, false
	}
	op := fusableBinOps[be.Op]
	lk, _ := c.fusedOperand(be.Left, span)
	rk, rslot := c.fusedOperand(be.Right, span)
	if lk != 0 || rk == 0 {
		return condJump{}, false
	}
	c.compileExpr(be.Left)
	if rk == 1 {
		return condJump{idx: c.emit3(OpCmpJumpTL, int(op), rslot, 0, span), arg3: true}, true
	}
	return condJump{idx: c.emit3(OpCmpJumpTK, int(op), c.fusedConst(be.Right), 0, span), arg3: true}, true
}
