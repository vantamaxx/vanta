package compiler

import "math"

// runFast is the VM's inner loop for simple instructions: locals, constants,
// numeric arithmetic and comparisons, jumps and counting loops. It lives in
// its own small function so the Go register allocator can keep the stack
// pointer, ip and frame state in registers; inside the big dispatch switch
// they are spilled to memory on every instruction.
//
// Contract: runFast executes whole instructions only. At the first
// instruction it does not handle, or that needs anything beyond the fast
// path (a non-numeric operand, an overflow or other error, stack growth,
// a list index out of range), it stops *before* that instruction and
// returns its ip (every bail is a plain `break loop`: ip only advances,
// to next, after an instruction completes), so dispatch runs it with the full semantics and error
// reporting. It never panics, calls out, or changes frames. It returns
// the next ip and the number of instructions executed (at most budget).

var fastOps [256]bool

func init() {
	for _, op := range []Opcode{
		OpConstant, OpNil, OpTrue, OpFalse, OpPop, OpDup,
		OpGetLocal, OpSetLocal, OpSetLocalPop, OpGetGlobal,
		OpBinLL, OpBinLK, OpBinKL, OpBinTL, OpBinTK,
		OpAdd, OpSubtract, OpMultiply, OpDivide,
		OpLess, OpLessEq, OpGreater, OpGreaterEq, OpEqual,
		OpNot, OpJump, OpJumpIfFalse, OpJumpIfTrue, OpLoop,
		OpLocalAddConst, OpAddLocalConst, OpAddLocal,
		OpJumpIfLocalGeConst, OpJumpIfLocalGtConst, OpJumpIfLocalGeLocal, OpJumpIfLocalGtLocal,
		OpForRangeStep, OpForRangeStepIncl, OpIndex, OpSetIndex,
		OpCmpJumpTL, OpCmpJumpTK, OpJumpIfNone, OpUnwrapOpt, OpIterNextLocal,
	} {
		fastOps[op] = true
	}
}

// fastSet stores a value into a stack slot the way PushVal/storeScalar do:
// scalars rewrite only num (and tag/obj when the kind changes).
func fastSet(dst *vmVal, v vmVal) {
	if v.tag != vtObj {
		dst.num = v.num
		if dst.tag != v.tag {
			dst.obj = nil
			dst.tag = v.tag
		}
		return
	}
	*dst = v
}

func (vm *VM) runFast(code []Instr, consts []vmVal, slots, ip, budget int, noConc bool) (int, int) {
	st := vm.stack[:cap(vm.stack)]
	sp := len(vm.stack)
	n := 0
loop:
	for ; n < budget; n++ {
		in := &code[ip]
		next := ip + 1 // jump offsets are relative to the following instruction
		switch in.Op {
		case OpConstant:
			if sp == len(st) {
				break loop
			}
			fastSet(&st[sp], consts[in.Arg])
			sp++
		case OpNil:
			if sp == len(st) {
				break loop
			}
			st[sp] = vmVal{}
			sp++
		case OpTrue, OpFalse:
			if sp == len(st) {
				break loop
			}
			fastSet(&st[sp], vmBool(in.Op == OpTrue))
			sp++
		case OpPop:
			sp--
		case OpDup:
			if sp == len(st) {
				break loop
			}
			fastSet(&st[sp], st[sp-1])
			sp++
		case OpGetLocal:
			if sp == len(st) {
				break loop
			}
			fastSet(&st[sp], st[slots+int(in.Arg)])
			sp++
		case OpSetLocal:
			fastSet(&st[slots+int(in.Arg)], st[sp-1])
		case OpSetLocalPop:
			sp--
			fastSet(&st[slots+int(in.Arg)], st[sp])
		case OpGetGlobal:
			if !noConc || sp == len(st) {
				break loop
			}
			fastSet(&st[sp], vm.Globals[in.Arg])
			sp++

		case OpBinLL, OpBinLK, OpBinKL, OpBinTL, OpBinTK, OpCmpJumpTL, OpCmpJumpTK,
			OpAdd, OpSubtract, OpMultiply, OpDivide,
			OpLess, OpLessEq, OpGreater, OpGreaterEq, OpEqual:
			var a, b vmVal
			op := in.Op
			switch in.Op {
			case OpBinLL:
				a, b, op = st[slots+int(in.Arg2)], st[slots+int(in.Arg3)], Opcode(in.Arg)
			case OpBinLK:
				a, b, op = st[slots+int(in.Arg2)], consts[in.Arg3], Opcode(in.Arg)
			case OpBinKL:
				a, b, op = consts[in.Arg2], st[slots+int(in.Arg3)], Opcode(in.Arg)
			case OpBinTL:
				a, b, op = st[sp-1], st[slots+int(in.Arg2)], Opcode(in.Arg)
			case OpBinTK, OpCmpJumpTK:
				a, b, op = st[sp-1], consts[in.Arg2], Opcode(in.Arg)
			case OpCmpJumpTL:
				a, b, op = st[sp-1], st[slots+int(in.Arg2)], Opcode(in.Arg)
			default:
				a, b = st[sp-2], st[sp-1]
			}
			var r vmVal
			if a.tag == vTFloat && b.tag == vTFloat {
				af, bf := math.Float64frombits(a.num), math.Float64frombits(b.num)
				switch op {
				case OpAdd:
					r = vmFloat(af + bf)
				case OpSubtract:
					r = vmFloat(af - bf)
				case OpMultiply:
					r = vmFloat(af * bf)
				case OpDivide:
					r = vmFloat(af / bf)
				case OpLess:
					r = vmBool(af < bf)
				case OpLessEq:
					r = vmBool(!(af > bf))
				case OpGreater:
					r = vmBool(af > bf)
				case OpGreaterEq:
					r = vmBool(!(af < bf))
				case OpEqual:
					r = vmBool(af == bf)
				default:
					break loop
				}
			} else if a.tag == vTInt && b.tag == vTInt {
				ai, bi := int64(a.num), int64(b.num)
				switch op {
				case OpAdd:
					s, ok := checkedAdd64(ai, bi)
					if !ok {
						break loop
					}
					r = vmInt(s)
				case OpSubtract:
					s, ok := checkedSub64(ai, bi)
					if !ok {
						break loop
					}
					r = vmInt(s)
				case OpMultiply:
					s, ok := checkedMul64(ai, bi)
					if !ok {
						break loop
					}
					r = vmInt(s)
				case OpLess:
					r = vmBool(ai < bi)
				case OpLessEq:
					r = vmBool(ai <= bi)
				case OpGreater:
					r = vmBool(ai > bi)
				case OpGreaterEq:
					r = vmBool(ai >= bi)
				case OpEqual:
					r = vmBool(ai == bi)
				default:
					break loop
				}
			} else {
				break loop
			}
			switch in.Op {
			case OpBinLL, OpBinLK, OpBinKL:
				if sp == len(st) {
					break loop
				}
				fastSet(&st[sp], r)
				sp++
			case OpBinTL, OpBinTK:
				fastSet(&st[sp-1], r)
			case OpCmpJumpTL, OpCmpJumpTK:
				sp--
				if r.num == 0 {
					next += int(in.Arg3)
				}
			default:
				sp--
				fastSet(&st[sp-1], r)
			}

		case OpNot:
			v := st[sp-1]
			if v.tag != vTBool {
				break loop
			}
			st[sp-1].num = v.num ^ 1
		case OpJump:
			next += int(in.Arg)
		case OpLoop:
			next -= int(in.Arg)
		case OpJumpIfFalse, OpJumpIfTrue:
			v := st[sp-1]
			if v.tag != vTBool {
				break loop
			}
			sp--
			if (v.num != 0) == (in.Op == OpJumpIfTrue) {
				next += int(in.Arg)
			}

		case OpLocalAddConst:
			cur := st[slots+int(in.Arg)]
			if sp == len(st) {
				break loop
			}
			if cur.tag == vTInt {
				r, ok := checkedAdd64(int64(cur.num), int64(in.Arg2))
				if !ok {
					break loop
				}
				fastSet(&st[sp], vmInt(r))
			} else if cur.tag == vTFloat {
				fastSet(&st[sp], vmFloat(math.Float64frombits(cur.num)+float64(int64(in.Arg2))))
			} else {
				break loop
			}
			sp++
		case OpAddLocalConst:
			slot := slots + int(in.Arg)
			cur := st[slot]
			if cur.tag != vTInt || (in.Arg3 == 0 && sp == len(st)) {
				break loop
			}
			r, ok := checkedAdd64(int64(cur.num), int64(in.Arg2))
			if !ok {
				break loop
			}
			st[slot] = vmInt(r)
			if in.Arg3 == 0 {
				fastSet(&st[sp], vmInt(r))
				sp++
			}
		case OpAddLocal:
			rhs := st[sp-1]
			slot := slots + int(in.Arg)
			cur := st[slot]
			var nv vmVal
			if cur.tag == vTInt && rhs.tag == vTInt {
				r, ok := checkedAdd64(int64(cur.num), int64(rhs.num))
				if !ok {
					break loop
				}
				nv = vmInt(r)
			} else if cur.tag == vTFloat && rhs.tag == vTFloat {
				nv = vmFloat(math.Float64frombits(cur.num) + math.Float64frombits(rhs.num))
			} else {
				break loop
			}
			sp--
			st[slot] = nv
			if in.Arg2 == 0 {
				fastSet(&st[sp], nv)
				sp++
			}

		case OpJumpIfLocalGeConst, OpJumpIfLocalGtConst:
			lv := st[slots+int(in.Arg)]
			if lv.tag != vTInt {
				break loop
			}
			x, c := int64(lv.num), int64(in.Arg2)
			if x > c || (x == c && in.Op == OpJumpIfLocalGeConst) {
				next += int(in.Arg3)
			}
		case OpJumpIfLocalGeLocal, OpJumpIfLocalGtLocal:
			lv := st[slots+int(in.Arg)]
			rv := st[slots+int(in.Arg2)]
			if lv.tag != vTInt || rv.tag != vTInt {
				break loop
			}
			x, y := int64(lv.num), int64(rv.num)
			if x > y || (x == y && in.Op == OpJumpIfLocalGeLocal) {
				next += int(in.Arg3)
			}
		case OpForRangeStep, OpForRangeStepIncl:
			cs := slots + int(in.Arg)
			curV := st[cs]
			hiV := st[slots+int(in.Arg2)]
			if curV.tag == vTInt && hiV.tag == vTInt {
				cur, hi := int64(curV.num), int64(hiV.num)
				if cur < hi && (in.Op == OpForRangeStepIncl || cur+1 < hi) {
					st[cs].num = uint64(cur + 1)
					next -= int(in.Arg3)
				}
			}

		case OpIndex:
			idxV := st[sp-1]
			objV := st[sp-2]
			if !noConc || objV.tag != vtObj || idxV.tag != vTInt {
				break loop
			}
			lst, ok := objV.obj.(*VList)
			if !ok || lst.arena != nil {
				break loop
			}
			i := int64(idxV.num)
			nl := int64(len(lst.Elems))
			if i < 0 {
				i += nl
			}
			if i < 0 || i >= nl {
				break loop
			}
			sp--
			switch x := lst.Elems[i].(type) {
			case int64:
				fastSet(&st[sp-1], vmInt(x))
			case float64:
				fastSet(&st[sp-1], vmFloat(x))
			case bool:
				fastSet(&st[sp-1], vmBool(x))
			default:
				st[sp-1] = vmVal{obj: x, tag: vtObj}
			}

		case OpSetIndex:
			// list[i] = v for bool/object values (int/float need boxing,
			// which allocates: dispatch handles those)
			valV, idxV, objV := st[sp-1], st[sp-2], st[sp-3]
			if !noConc || objV.tag != vtObj || idxV.tag != vTInt || (valV.tag != vTBool && valV.tag != vtObj) {
				break loop
			}
			lst, ok := objV.obj.(*VList)
			if !ok || lst.arena != nil {
				break loop
			}
			i := int64(idxV.num)
			nl := int64(len(lst.Elems))
			if i < 0 {
				i += nl
			}
			if i < 0 || i >= nl {
				break loop
			}
			if valV.tag == vTBool {
				lst.Elems[i] = valV.num != 0
			} else {
				lst.Elems[i] = valV.obj
			}
			sp -= 2
			st[sp-1] = valV

		case OpJumpIfNone:
			top := st[sp-1]
			if top.tag == vtObj {
				if top.obj == nil {
					next += int(in.Arg)
				} else if _, isOpt := top.obj.(*VOption); isOpt {
					break loop
				}
			}
		case OpUnwrapOpt:
			if top := st[sp-1]; top.tag == vtObj {
				if _, isOpt := top.obj.(*VOption); isOpt {
					break loop
				}
			}
		case OpIterNextLocal:
			it, ok := st[slots+int(in.Arg)].obj.(*vmIterator)
			if !ok || it.list == nil || it.list.arena != nil || !noConc || sp == len(st) {
				break loop
			}
			if it.idx >= len(it.list.Elems) {
				next += int(in.Arg2)
				break
			}
			v := it.list.Elems[it.idx]
			it.idx++
			switch x := v.(type) {
			case int64:
				fastSet(&st[sp], vmInt(x))
			case float64:
				fastSet(&st[sp], vmFloat(x))
			case bool:
				fastSet(&st[sp], vmBool(x))
			default:
				st[sp] = vmVal{obj: x, tag: vtObj}
			}
			sp++

		default:
			break loop
		}
		ip = next
	}
	vm.stack = st[:sp]
	return ip, n
}
