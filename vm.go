// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"math/big"
	"os"
	"strings"
	"sync"
)

type Instr struct {
	Op  Opcode
	Arg int
}

type Chunk struct {
	Code      []Instr
	Constants []Value
	Lines     []int
}

// VMFunction is a compiled function prototype.
type VMFunction struct {
	Name         string
	IsGenerator  bool
	ExternNoBody bool
	Memo         bool
	NumParams    int
	Chunk        *Chunk
	UpvalCnt     int
	Locals       int
	UpvalueDescs []UpvalueDesc
	Span         Span
}

type VMClosure struct {
	Fn       *VMFunction
	Upvalues []*VMUpvalue
}

// VMUpvalue references a stack slot by absolute index while "open";
// on close the value is copied into Closed and Index set to -1.
type VMUpvalue struct {
	Index  int
	Closed Value
	Next   *VMUpvalue
}

type callFrame struct {
	Closure *VMClosure
	IP      int
	Slots   int // index in vm.stack of slot 0
	Defers  []deferEntry
}

type deferEntry struct {
	callee Value
	args   []Value
}

type vmHandler struct {
	frameCount int
	stackTop   int
	catchIP    int
}

type VM struct {
	program      *Program
	frames       []callFrame
	stack        []Value
	globals      []Value
	openUpvalues *VMUpvalue
	handlers     []vmHandler
	ctx          *CallCtx
	executedMods map[int]bool
	depth        int
	gen          *VGenerator   // non-nil in a generator's child VM
	mu           *sync.RWMutex // non-nil only when the program uses spawn
	dropped      map[*VStruct]bool
	hasDrops     bool
	droppedMu    *sync.Mutex
	memoMu       sync.Mutex
	memoCaches   map[*VMFunction]map[string]Value
}

func (vm *VM) getGlobal(i int) Value {
	if vm.mu != nil {
		vm.mu.RLock()
		defer vm.mu.RUnlock()
	}
	return vm.globals[i]
}

func (vm *VM) setGlobal(i int, v Value) {
	if vm.mu != nil {
		vm.mu.Lock()
		defer vm.mu.Unlock()
	}
	vm.globals[i] = v
}

// newChildVM creates a VM for a spawned fiber sharing program/globals/ctx.
func (vm *VM) newChildVM() *VM {
	childCtx := *vm.ctx
	child := &VM{
		program:      vm.program,
		dropped:      vm.dropped,
		droppedMu:    vm.droppedMu,
		stack:        make([]Value, 0, 1<<14),
		globals:      vm.globals,
		ctx:          &childCtx,
		executedMods: map[int]bool{},
		mu:           vm.mu,
	}
	for k, v := range vm.executedMods {
		child.executedMods[k] = v
	}
	childCtx.Call = func(fn Value, a []Value) (Value, error) {
		return child.CallValue(fn, a, Span{})
	}
	return child
}

func NewVM(p *Program, ctx *CallCtx) *VM {
	vm := &VM{
		dropped:      map[*VStruct]bool{},
		droppedMu:    &sync.Mutex{},
		program:      p,
		stack:        make([]Value, 0, 1<<16),
		globals:      make([]Value, len(p.Globals)),
		ctx:          ctx,
		executedMods: map[int]bool{},
	}
	if p.HasSpawn {
		vm.mu = &sync.RWMutex{}
	}
	for _, ms := range p.Methods {
		if ms["drop"] != nil {
			vm.hasDrops = true
			break
		}
	}
	bvs := builtinValues()
	for i, name := range p.Globals {
		if v, ok := bvs[name]; ok {
			vm.globals[i] = v
		}
	}
	if idx, ok := p.globalIdx["args"]; ok {
		if idx < len(vm.globals) {
			vm.globals[idx] = strList(ctx.Args)
		}
	}
	ctx.Call = func(fn Value, a []Value) (Value, error) {
		return vm.CallValue(fn, a, Span{})
	}
	ctx.SpawnCtx = func() *CallCtx {
		return vm.newChildVM().ctx
	}
	return vm
}

func (vm *VM) push(v Value) {
	if len(vm.stack) >= 1<<24 {
		panic(rtErr(Span{}, "stack overflow"))
	}
	vm.stack = append(vm.stack, v)
}

func (vm *VM) pop() Value {
	// Note: no nil-ing here — slots above len are overwritten by later
	// pushes; avoiding the write barrier keeps the dispatch loop fast.
	v := vm.stack[len(vm.stack)-1]
	vm.stack = vm.stack[:len(vm.stack)-1]
	return v
}

func (vm *VM) peek(n int) Value { return vm.stack[len(vm.stack)-n-1] }

func (vm *VM) frame() *callFrame { return &vm.frames[len(vm.frames)-1] }

// spanAt builds an error span for the current instruction.
func (vm *VM) spanAt(f *callFrame) Span {
	line := 0
	idx := f.IP - 1
	if idx >= 0 && idx < len(f.Closure.Fn.Chunk.Lines) {
		line = f.Closure.Fn.Chunk.Lines[idx]
	}
	return Span{File: f.Closure.Fn.Span.File, Line: line, Col: 1}
}

func (vm *VM) captureUpvalue(index int) *VMUpvalue {
	// open upvalues kept sorted descending by Index
	var prev *VMUpvalue
	cur := vm.openUpvalues
	for cur != nil && cur.Index > index {
		prev = cur
		cur = cur.Next
	}
	if cur != nil && cur.Index == index {
		return cur
	}
	uv := &VMUpvalue{Index: index}
	uv.Next = cur
	if prev == nil {
		vm.openUpvalues = uv
	} else {
		prev.Next = uv
	}
	return uv
}

func (vm *VM) closeUpvalues(lastIndex int) {
	for vm.openUpvalues != nil && vm.openUpvalues.Index >= lastIndex {
		idx := vm.openUpvalues.Index
		vm.openUpvalues.Closed = vm.stack[idx]
		vm.openUpvalues.Index = -1
		vm.openUpvalues = vm.openUpvalues.Next
	}
}

// RunVMProgram compiles and runs a program on the bytecode VM.
func RunVMProgram(prog []Stmt, file, dir string, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) (code int, err error) {
	p, err := CompileProgram(prog, file, dir)
	if err != nil {
		return 1, err
	}
	if os.Getenv("VANTA_DIS") != "" {
		var sb strings.Builder
		DumpChunk(p.Script.Chunk, "", &sb)
		fmt.Fprint(stdout, sb.String())
	}
	return RunCompiledProgram(p, stdin, stdout, stderr, progArgs)
}

func RunCompiledProgram(p *Program, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) (code int, err error) {
	ctx := &CallCtx{Out: stdout, ErrOut: stderr, In: stdin, Args: progArgs, LineReader: &lineReader{r: stdin}}
	vm := NewVM(p, ctx)
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case ctlExit:
				code = e.Code
				err = nil
			case *VantaError:
				code = 1
				err = e
			default:
				// an unexpected Go panic (not a Vanta error) is a VM bug:
				// report it as an internal error with the source position
				// instead of a bare Go runtime message
				code = 1
				err = vm.internalError(r)
			}
		}
	}()
	vm.push(&VMClosure{Fn: p.Script})
	vm.callFrame(&VMClosure{Fn: p.Script}, 0, nil, false)
	_, err2 := vm.runUntil(0)
	if err2 != nil {
		return 1, err2
	}
	return 0, nil
}

// internalError describes an unexpected Go panic that escaped the
// dispatch loop, located at the instruction that was executing.
func (vm *VM) internalError(r interface{}) error {
	where := ""
	if n := len(vm.frames); n > 0 {
		f := &vm.frames[n-1]
		if f.Closure != nil && f.Closure.Fn != nil && f.Closure.Fn.Chunk != nil {
			sp := vm.spanAt(f)
			name := f.Closure.Fn.Name
			if name == "" {
				name = "<main>"
			}
			if sp.File != "" {
				where = fmt.Sprintf("%s:%d: ", sp.File, sp.Line)
			} else if sp.Line > 0 {
				where = fmt.Sprintf("line %d: ", sp.Line)
			}
			return fmt.Errorf("%sinternal VM error in %s: %v (this is a bug in Vanta, not in your program)", where, name, r)
		}
	}
	return fmt.Errorf("internal VM error: %v (this is a bug in Vanta, not in your program)", r)
}

// CallValue invokes a callable value from a builtin (nested run).
func (vm *VM) CallValue(fn Value, args []Value, span Span) (result Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case *VantaError:
				err = e
			case ctlExit:
				err = &exitError{code: e.Code}
			case *exitError:
				err = e
			default:
				// leave VM state consistent(?) — propagate
				panic(r)
			}
		}
	}()
	stop := len(vm.frames)
	switch f := fn.(type) {
	case *VMClosure:
		if len(args) != f.Fn.NumParams {
			return nil, rtErr(span, "function %s expects %d argument(s), got %d", f.Fn.Name, f.Fn.NumParams, len(args))
		}
		vm.push(f)
		for _, a := range args {
			vm.push(a)
		}
		vm.callFrame(f, len(args), nil, false)
		return vm.runUntil(stop)
	case *VBuiltin:
		return f.Fn(vm.ctx, args)
	case *VBoundMethod:
		if f.VMFn != nil {
			cl := &VMClosure{Fn: f.VMFn}
			if len(args)+1 != f.VMFn.NumParams {
				return nil, rtErr(span, "method %s expects %d argument(s), got %d", f.VMFn.Name, f.VMFn.NumParams-1, len(args))
			}
			vm.push(cl)
			vm.push(f.Recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.callFrame(cl, len(args)+1, nil, false)
			return vm.runUntil(stop)
		}
		return vm.callMethodValue(f.Recv, f.Name, args, span)
	case *StructTypeVal:
		return constructStructPositional(f, args, span)
	case *VEnumCtor:
		if len(args) != f.Arity {
			return nil, rtErr(span, "variant %s.%s expects %d argument(s), got %d", f.EnumName, f.Variant, f.Arity, len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VEnumVal{EnumName: f.EnumName, Variant: f.Variant, Fields: cp}, nil
	}
	return nil, rtErr(span, "cannot call %s", typeNameOf(fn))
}

func constructStructPositional(stt *StructTypeVal, args []Value, span Span) (Value, error) {
	if len(args) != len(stt.Fields) {
		return nil, rtErr(span, "struct %s expects %d field(s), got %d", stt.Name, len(stt.Fields), len(args))
	}
	cp := make([]Value, len(args))
	copy(cp, args)
	return &VStruct{Type: stt, Fields: cp}, nil
}

// callFrame pushes a frame for closure cl. Stack layout on entry (top):
// [..., callee, args...] where argc = number of args. For bound methods the
// caller has already inserted receiver at callee+1 and passes argc including self.
func (vm *VM) callFrame(cl *VMClosure, argc int, self Value, hasSelf bool) {
	_ = self
	_ = hasSelf
	slots := len(vm.stack) - argc - 1
	vm.frames = append(vm.frames, callFrame{Closure: cl, IP: 0, Slots: slots})
}

// runUntil runs the dispatch loop until frame count drops to stopFrames,
// resuming into try/catch handlers on VantaError panics.
func (vm *VM) runUntil(stopFrames int) (Value, error) {
	for {
		result, thrown, completed := vm.dispatch(stopFrames)
		if completed {
			return result, nil
		}
		if thrown != nil {
			if vm.resumeHandler(thrown, stopFrames) {
				continue
			}
			// uncaught: run all live frame defers (innermost first) before failing
			toRun := vm.collectFrameDefers(0)
			if derr := vm.runDeferEntries(toRun, Span{}); derr != nil {
				if ve, ok := derr.(*VantaError); ok {
					return nil, ve
				}
			}
			return nil, thrown
		}
	}
}

// runDeferEntries runs deferred calls LIFO; first error wins (remaining
// defers still run).
func (vm *VM) runDeferEntries(defs []deferEntry, span Span) error {
	var firstErr error
	for i := len(defs) - 1; i >= 0; i-- {
		if _, err := vm.CallValue(defs[i].callee, defs[i].args, span); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// dropCandidates returns drop() calls for drop-typed structs still live in
// frame's local slots (reverse declaration order), marking each object once.
// vmReachable reports whether sv is referenced from globals or any live
// frame's local slots or extra roots.
func (vm *VM) globalsSnapshot() []Value {
	if vm.mu != nil {
		vm.mu.RLock()
		defer vm.mu.RUnlock()
	}
	out := make([]Value, len(vm.globals))
	copy(out, vm.globals)
	return out
}

func (vm *VM) vmReachable(sv *VStruct, extraRoots []Value) bool {
	for _, g := range vm.globalsSnapshot() {
		if valueReferences(g, sv) {
			return true
		}
	}
	for i := range vm.frames {
		fr := &vm.frames[i]
		n := fr.Closure.Fn.Locals
		for slot := fr.Slots; slot < fr.Slots+n && slot < len(vm.stack); slot++ {
			if slot < 0 {
				continue
			}
			if valueReferences(vm.stack[slot], sv) {
				return true
			}
		}
	}
	for _, r := range extraRoots {
		if valueReferences(r, sv) {
			return true
		}
	}
	return false
}

func (vm *VM) dropCandidates(frame callFrame) []deferEntry {
	return vm.dropCandidatesRes(frame, nil)
}

func (vm *VM) dropCandidatesRes(frame callFrame, res Value) []deferEntry {
	if !vm.hasDrops {
		return nil
	}
	var out []deferEntry
	n := frame.Closure.Fn.Locals
	for slot := frame.Slots + n - 1; slot > frame.Slots; slot-- {
		if slot < 0 || slot >= len(vm.stack) {
			continue
		}
		sv, ok := vm.stack[slot].(*VStruct)
		if !ok {
			continue
		}
		proto := vm.program.Methods[sv.Type.Name]["drop"]
		if proto == nil {
			continue
		}
		roots := []Value{}
		if res != nil {
			roots = append(roots, res)
		}
		if vm.vmReachable(sv, roots) {
			continue
		}
		vm.droppedMu.Lock()
		if vm.dropped == nil {
			vm.dropped = map[*VStruct]bool{}
		}
		if vm.dropped[sv] {
			vm.droppedMu.Unlock()
			continue
		}
		vm.dropped[sv] = true
		vm.droppedMu.Unlock()
		out = append(out, deferEntry{callee: &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}})
	}
	return out
}

func (vm *VM) collectFrameDefers(fromFrame int) []deferEntry {
	var out []deferEntry
	for i := len(vm.frames) - 1; i >= fromFrame; i-- {
		defs := vm.frames[i].Defers
		for j := len(defs) - 1; j >= 0; j-- {
			out = append(out, defs[j])
		}
		out = append(out, vm.dropCandidates(vm.frames[i])...)
	}
	return out
}

func (vm *VM) resumeHandler(thrown *VantaError, stopFrames int) bool {
	if len(vm.handlers) == 0 {
		return false
	}
	h := vm.handlers[len(vm.handlers)-1]
	if h.frameCount <= stopFrames {
		return false // handler belongs to an outer VM loop invocation
	}
	toRun := vm.collectFrameDefers(h.frameCount)
	vm.handlers = vm.handlers[:len(vm.handlers)-1]
	// close upvalues above handler stack top
	vm.closeUpvalues(h.stackTop)
	vm.frames = vm.frames[:h.frameCount]
	vm.stack = vm.stack[:h.stackTop]
	if derr := vm.runDeferEntries(toRun, Span{}); derr != nil {
		if ve, ok := derr.(*VantaError); ok {
			thrown = ve
		}
	}
	vm.frame().IP = h.catchIP
	vm.push(thrown.Val)
	return true
}

// dispatch executes until frames drop to stopFrames (completed) or a
// VantaError panics (returned as thrown).
func (vm *VM) dispatch(stopFrames int) (result Value, thrown *VantaError, completed bool) {
	defer func() {
		if r := recover(); r != nil {
			if ve, ok := r.(*VantaError); ok {
				if ve.Trace == nil {
					ve.Trace = vm.captureTrace()
				}
				thrown = ve
				completed = false
				result = nil
				return
			}
			panic(r)
		}
	}()
	for {
		f := vm.frame()
		instr := f.Closure.Fn.Chunk.Code[f.IP]
		f.IP++
		span := vm.spanAt(f)
		switch instr.Op {
		case OpConstant:
			vm.push(f.Closure.Fn.Chunk.Constants[instr.Arg])
		case OpNil:
			vm.push(nil)
		case OpTrue:
			vm.push(true)
		case OpFalse:
			vm.push(false)
		case OpPop:
			vm.pop()
		case OpDup:
			vm.push(vm.peek(0))
		case OpPick:
			vm.push(vm.stack[len(vm.stack)-1-instr.Arg])
		case OpSlide:
			n := instr.Arg
			if n > 0 {
				top := vm.stack[len(vm.stack)-1]
				newLen := len(vm.stack) - n
				vm.stack[newLen-1] = top
				vm.stack = vm.stack[:newLen]
			}
		case OpGetLocal:
			vm.push(vm.stack[f.Slots+instr.Arg])
		case OpSetLocal:
			vm.stack[f.Slots+instr.Arg] = vm.peek(0)
		case OpGetGlobal:
			vm.push(vm.getGlobal(instr.Arg))
		case OpSetGlobal:
			vm.setGlobal(instr.Arg, vm.peek(0))
		case OpDefineGlobal:
			vm.setGlobal(instr.Arg, vm.pop())
		case OpGetUpvalue:
			uv := f.Closure.Upvalues[instr.Arg]
			if uv.Index >= 0 {
				vm.push(vm.stack[uv.Index])
			} else {
				vm.push(uv.Closed)
			}
		case OpSetUpvalue:
			uv := f.Closure.Upvalues[instr.Arg]
			v := vm.peek(0)
			if uv.Index >= 0 {
				vm.stack[uv.Index] = v
			} else {
				uv.Closed = v
			}
		case OpCloseUpvalue:
			vm.closeUpvalues(f.Slots + instr.Arg)
			vm.pop()
		case OpCloseKeep:
			vm.closeUpvalues(f.Slots + instr.Arg)
		case OpJumpIfRet:
			if _, ok := vm.peek(0).(*VReturnSignal); ok {
				f.IP += instr.Arg
			}
		case OpUnwrapRet:
			v := vm.pop()
			if sig, ok := v.(*VReturnSignal); ok {
				vm.push(sig.Val)
			} else {
				vm.push(v)
			}
		case OpSwap:
			a := vm.pop()
			b := vm.pop()
			vm.push(a)
			vm.push(b)
		case OpEqual:
			b := vm.pop()
			a := vm.pop()
			vm.push(valuesEqual(a, b))
		case OpGreater, OpLess, OpGreaterEq, OpLessEq:
			b := vm.pop()
			a := vm.pop()
			cmp, ok := compareVals(a, b)
			if !ok {
				panic(rtErr(span, "cannot compare %s with %s", typeNameOf(a), typeNameOf(b)))
			}
			switch instr.Op {
			case OpGreater:
				vm.push(cmp > 0)
			case OpLess:
				vm.push(cmp < 0)
			case OpGreaterEq:
				vm.push(cmp >= 0)
			case OpLessEq:
				vm.push(cmp <= 0)
			}
		case OpAdd, OpSubtract, OpMultiply, OpDivide, OpModulo, OpPower:
			b := vm.pop()
			a := vm.pop()
			if ai, aok := a.(int64); aok {
				if bi, bok := b.(int64); bok && instr.Op != OpPower {
					switch instr.Op {
					case OpAdd:
						vm.push(ai + bi)
					case OpSubtract:
						vm.push(ai - bi)
					case OpMultiply:
						vm.push(ai * bi)
					case OpDivide:
						if bi == 0 {
							panic(rtErr(span, "division by zero"))
						}
						vm.push(ai / bi)
					case OpModulo:
						if bi == 0 {
							panic(rtErr(span, "modulo by zero"))
						}
						vm.push(ai % bi)
					}
					break
				}
			}
			vm.push(vm.binaryOp(instr.Op, a, b, span))
		case OpBitAnd, OpBitOr, OpBitXor, OpShl, OpShr:
			b := vm.pop()
			a := vm.pop()
			opStr := map[Opcode]string{OpBitAnd: "&", OpBitOr: "|", OpBitXor: "^", OpShl: "<<", OpShr: ">>"}[instr.Op]
			vm.push(must(bitBinary(opStr, a, b, span)))
		case OpBitNot:
			vm.push(must(bitNot(vm.pop(), span)))
		case OpMakeLocalRef:
			slot := instr.Arg >> 1
			isMut := (instr.Arg & 1) == 1
			absSlot := f.Slots + slot
			vm.push(&VRef{
				Mut: isMut,
				Get: func() Value { return vm.stack[absSlot] },
				Set: func(nv Value) { vm.stack[absSlot] = nv },
			})
		case OpMakeUpvalRef:
			idx := instr.Arg >> 1
			isMut := (instr.Arg & 1) == 1
			uv := f.Closure.Upvalues[idx]
			vm.push(&VRef{
				Mut: isMut,
				Get: func() Value {
					if uv.Index >= 0 {
						return vm.stack[uv.Index]
					}
					return uv.Closed
				},
				Set: func(nv Value) {
					if uv.Index >= 0 {
						vm.stack[uv.Index] = nv
					} else {
						uv.Closed = nv
					}
				},
			})
		case OpMakeGlobalRef:
			gidx := instr.Arg >> 1
			isMut := (instr.Arg & 1) == 1
			vm.push(&VRef{
				Mut: isMut,
				Get: func() Value { return vm.getGlobal(gidx) },
				Set: func(nv Value) { vm.setGlobal(gidx, nv) },
			})
		case OpMakeCellRef:
			isMut := (instr.Arg & 1) == 1
			cell := vm.pop()
			vm.push(&VRef{
				Mut: isMut,
				Get: func() Value { return cell },
				Set: func(nv Value) { cell = nv },
			})
		case OpDeref:
			v := vm.pop()
			ref, ok := v.(*VRef)
			if !ok {
				panic(rtErr(span, "cannot dereference %s", typeNameOf(v)))
			}
			vm.push(ref.Get())
		case OpStoreRef:
			val := vm.pop()
			rv := vm.pop()
			ref, ok := rv.(*VRef)
			if !ok {
				panic(rtErr(span, "cannot dereference %s", typeNameOf(rv)))
			}
			if !ref.Mut {
				panic(rtErr(span, "cannot assign through immutable reference"))
			}
			ref.Set(val)
			vm.push(val)
		case OpNot:
			vm.push(!truthy(vm.pop()))
		case OpNegate:
			v := vm.pop()
			switch n := v.(type) {
			case int64:
				vm.push(-n)
			case float64:
				vm.push(-n)
			case *VBigInt:
				vm.push(&VBigInt{I: new(big.Int).Neg(n.I)})
			case *VDecimal:
				vm.push(&VDecimal{R: new(big.Rat).Neg(n.R)})
			default:
				panic(rtErr(span, "cannot negate %s", typeNameOf(v)))
			}
		case OpToBool:
			vm.push(truthy(vm.pop()))
		case OpJump:
			f.IP += instr.Arg
		case OpJumpIfFalse:
			if !truthy(vm.pop()) {
				f.IP += instr.Arg
			}
		case OpJumpIfTrue:
			if truthy(vm.pop()) {
				f.IP += instr.Arg
			}
		case OpLoop:
			f.IP -= instr.Arg
		case OpCall:
			vm.doCall(instr.Arg, span)
		case OpCallMethod:
			name := f.Closure.Fn.Chunk.Constants[instr.Arg>>16].(string)
			vm.doCallMethod(name, instr.Arg&0xffff, span)
		case OpCallStructNames:
			names := f.Closure.Fn.Chunk.Constants[instr.Arg].([]string)
			vm.doCallStructNames(names, span)
		case OpClosure:
			proto := f.Closure.Fn.Chunk.Constants[instr.Arg].(*VMFunction)
			cl := &VMClosure{Fn: proto, Upvalues: make([]*VMUpvalue, proto.UpvalCnt)}
			vm.push(cl)
			for i := 0; i < proto.UpvalCnt; i++ {
				desc := f.Closure.Fn.Chunk.Code[f.IP]
				f.IP++
				if desc.Op == OpUpvalLocal {
					cl.Upvalues[i] = vm.captureUpvalue(f.Slots + desc.Arg)
				} else {
					cl.Upvalues[i] = f.Closure.Upvalues[desc.Arg]
				}
			}
		case OpSpawn:
			cl, ok := vm.pop().(*VMClosure)
			if !ok {
				panic(rtErr(span, "internal error: spawn of non-function"))
			}
			fiber := &VFiber{done: make(chan struct{})}
			child := vm.newChildVM()
			go func() {
				defer close(fiber.done)
				defer func() {
					switch r := recover().(type) {
					case ctlExit:
						fiber.err = &exitError{code: r.Code}
					case *exitError:
						fiber.err = r
					case nil:
					default:
						if fiber.err == nil {
							fiber.err = fmt.Errorf("%v", r)
						}
					}
				}()
				child.push(cl)
				child.callFrame(cl, 0, nil, false)
				res, err := child.runUntil(0)
				if err != nil {
					fiber.err = err
				} else {
					fiber.result = res
				}
			}()
			vm.push(fiber)
		case OpMakeIter:
			coll := vm.pop()
			vm.push(makeVMIterator(coll, span))
		case OpIterNext:
			it := vm.pop().(*vmIterator)
			vm.push(it.next())
		case OpYield:
			v := vm.pop()
			if vm.gen == nil {
				panic(rtErr(span, "'yield' outside a generator function"))
			}
			vm.gen.yield(v)
		case OpClone:
			v := vm.pop()
			if arr, ok := v.(*VArray); ok && arr.Fixed > 0 {
				vm.push(arr.Clone())
			} else {
				vm.push(v)
			}
		case OpToFixedArray:
			v := vm.pop()
			kindStr := []string{"i64", "f64", "u8"}[instr.Arg&3]
			n := instr.Arg >> 2
			arr, err := toFixedArrayValue(v, kindStr, n, span)
			if err != nil {
				panic(err)
			}
			vm.push(arr)
		case OpDropPop:
			v := vm.pop()
			if sv, ok := v.(*VStruct); ok {
				if proto := vm.program.Methods[sv.Type.Name]["drop"]; proto != nil {
					vm.droppedMu.Lock()
					if vm.dropped == nil {
						vm.dropped = map[*VStruct]bool{}
					}
					already := vm.dropped[sv]
					vm.droppedMu.Unlock()
					if !already && !vm.vmReachable(sv, nil) {
						vm.droppedMu.Lock()
						vm.dropped[sv] = true
						vm.droppedMu.Unlock()
						bound := &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}
						if _, err := vm.CallValue(bound, nil, span); err != nil {
							panic(err)
						}
					}
				}
			}
		case OpDeferPush:
			argc := instr.Arg
			calleeIdx := len(vm.stack) - argc - 1
			args := make([]Value, argc)
			copy(args, vm.stack[calleeIdx+1:calleeIdx+1+argc])
			entry := deferEntry{callee: vm.stack[calleeIdx], args: args}
			vm.stack = vm.stack[:calleeIdx]
			vm.frames[len(vm.frames)-1].Defers = append(vm.frames[len(vm.frames)-1].Defers, entry)
		case OpReturn:
			r2, comp2 := vm.doReturnSequence(stopFrames, span)
			if comp2 {
				return r2, nil, true
			}
		case OpTailCall:
			if len(f.Defers) > 0 {
				// pending defers must run after the callee returns: make an
				// ordinary call and fall through to the OpReturn that the
				// compiler emits right after every OpTailCall
				vm.doCall(instr.Arg, span)
				break
			}
			r2, comp2 := vm.doTailCall(instr.Arg, stopFrames, span)
			if comp2 {
				return r2, nil, true
			}
		case OpBuildList:
			n := instr.Arg
			l := &VList{}
			if n > 0 {
				l.Elems = append(l.Elems, vm.stack[len(vm.stack)-n:]...)
				vm.stack = vm.stack[:len(vm.stack)-n]
			}
			vm.push(l)
		case OpBuildTuple:
			n := instr.Arg
			t := &VTuple{}
			if n > 0 {
				t.Elems = append(t.Elems, vm.stack[len(vm.stack)-n:]...)
				vm.stack = vm.stack[:len(vm.stack)-n]
			}
			vm.push(t)
		case OpTupleElem:
			obj := vm.pop()
			switch tv := obj.(type) {
			case *VTuple:
				if instr.Arg < 0 || instr.Arg >= len(tv.Elems) {
					panic(rtErr(span, "tuple index %d out of range", instr.Arg))
				}
				vm.push(tv.Elems[instr.Arg])
			case *VList:
				if instr.Arg < 0 || instr.Arg >= len(tv.Elems) {
					panic(rtErr(span, "destructuring index %d out of range", instr.Arg))
				}
				vm.push(tv.Elems[instr.Arg])
			default:
				panic(rtErr(span, "cannot destructure %s", typeNameOf(obj)))
			}
		case OpJumpIfNotTuple:
			if _, ok := vm.peek(0).(*VTuple); !ok {
				f.IP += instr.Arg
			}
		case OpTryProp:
			v := vm.pop()
			switch tv := v.(type) {
			case *VResult:
				if tv.Ok {
					vm.push(tv.Val)
				} else {
					vm.push(tv)
					r2, comp2 := vm.doReturnSequence(stopFrames, span)
					if comp2 {
						return r2, nil, true
					}
				}
			case *VOption:
				if tv.Some {
					vm.push(tv.Val)
				} else {
					vm.push(nil)
					r2, comp2 := vm.doReturnSequence(stopFrames, span)
					if comp2 {
						return r2, nil, true
					}
				}
			case nil:
				vm.push(nil)
				r2, comp2 := vm.doReturnSequence(stopFrames, span)
				if comp2 {
					return r2, nil, true
				}
			default:
				panic(rtErr(span, "operator '?' requires Result or Option, got %s", typeNameOf(v)))
			}
		case OpBuildMap:
			n := instr.Arg
			d := newDict()
			if n > 0 {
				base := len(vm.stack) - 2*n
				for i := 0; i < n; i++ {
					kv := vm.stack[base+2*i]
					vv := vm.stack[base+2*i+1]
					hk, ok := hashKey(kv)
					if !ok {
						panic(rtErr(span, "unhashable dict key type %s", typeNameOf(kv)))
					}
					d.M[hk] = vv
				}
				vm.stack = vm.stack[:base]
			}
			vm.push(d)
		case OpIndex:
			idx := vm.pop()
			obj := vm.pop()
			vm.push(indexValue(obj, idx, span))
		case OpSetIndex:
			val := vm.pop()
			idx := vm.pop()
			obj := vm.pop()
			setIndexValue(obj, idx, val, span)
			vm.push(val)
		case OpGetField:
			name := f.Closure.Fn.Chunk.Constants[instr.Arg].(string)
			obj := vm.pop()
			vm.push(vm.getField(obj, name, span))
		case OpSetField:
			name := f.Closure.Fn.Chunk.Constants[instr.Arg].(string)
			val := vm.pop()
			obj := vm.pop()
			setFieldValue(obj, name, val, span)
			vm.push(val)
		case OpGetFieldIdx:
			obj := vm.pop()
			checkArenaOf(obj, span)
			sv, ok := obj.(*VStruct)
			if !ok {
				panic(rtErr(span, "field access on non-struct %s", typeNameOf(obj)))
			}
			if instr.Arg < 0 || instr.Arg >= len(sv.Fields) {
				panic(rtErr(span, "struct field index out of range"))
			}
			vm.push(sv.Fields[instr.Arg])
		case OpSlice:
			hi := vm.pop()
			lo := vm.pop()
			obj := vm.pop()
			vm.push(sliceValue(obj, lo, hi, span))
		case OpLen:
			v := vm.pop()
			switch t := v.(type) {
			case string:
				vm.push(int64(len([]rune(t))))
			case *VList:
				vm.push(int64(len(t.Elems)))
			case *VTuple:
				vm.push(int64(len(t.Elems)))
			case *VDict:
				vm.push(int64(len(t.M)))
			default:
				panic(rtErr(span, "len expects string, list, or map, got %s", typeNameOf(v)))
			}
		case OpIn:
			b := vm.pop()
			a := vm.pop()
			vm.push(containsValue(b, a, span))
		case OpSend:
			v := vm.pop()
			chv := vm.pop()
			ch, ok := chv.(*VChan)
			if !ok {
				panic(rtErr(span, "send requires a channel, got %s", typeNameOf(chv)))
			}
			ch.Ch <- v
			vm.push(nil)
		case OpRecv:
			chv := vm.pop()
			ch, ok := chv.(*VChan)
			if !ok {
				panic(rtErr(span, "<- requires a channel, got %s", typeNameOf(chv)))
			}
			vm.push(<-ch.Ch)
		case OpImportStd:
			name := f.Closure.Fn.Chunk.Constants[instr.Arg].(string)
			vm.push(makeStdlibModule(name, vm.ctx))
		case OpImportModule:
			modIdx := instr.Arg
			proto := vm.program.Modules[modIdx].Proto
			if vm.executedMods[modIdx] {
				vm.push(nil) // placeholder consumed by OpFinishImport
			} else {
				vm.executedMods[modIdx] = true
				cl := &VMClosure{Fn: proto}
				vm.push(cl)
				vm.callFrame(cl, 0, nil, false)
			}
		case OpFinishImport:
			vm.pop() // module script result (nil)
			info := vm.program.Modules[instr.Arg]
			members := map[string]Value{}
			for _, e := range info.Exports {
				members[e.Name] = vm.getGlobal(e.Idx)
			}
			vm.push(&VModule{Name: info.Name, Members: members})
		case OpStructType:
			vm.push(f.Closure.Fn.Chunk.Constants[instr.Arg].(*StructTypeVal))
		case OpEnumType:
			vm.push(f.Closure.Fn.Chunk.Constants[instr.Arg].(*EnumTypeVal))
		case OpIsEnum:
			key := f.Closure.Fn.Chunk.Constants[instr.Arg].(string)
			ev, ok := vm.peek(0).(*VEnumVal)
			vm.push(ok && (ev.EnumName+"."+ev.Variant) == key)
		case OpEnumFieldIdx:
			obj := vm.pop()
			ev, ok := obj.(*VEnumVal)
			if !ok {
				panic(rtErr(span, "enum field access on non-enum %s", typeNameOf(obj)))
			}
			if instr.Arg < 0 || instr.Arg >= len(ev.Fields) {
				panic(rtErr(span, "enum field index out of range"))
			}
			vm.push(ev.Fields[instr.Arg])
		case OpPushHandler:
			vm.handlers = append(vm.handlers, vmHandler{
				frameCount: len(vm.frames),
				stackTop:   len(vm.stack),
				catchIP:    instr.Arg,
			})
		case OpPopHandler:
			vm.handlers = vm.handlers[:len(vm.handlers)-1]
		case OpThrow:
			panic(throwErr(span, vm.pop()))
		case OpRethrow:
			panic(throwErr(span, vm.pop()))
		case OpJumpIfNone:
			if isNoneish(vm.peek(0)) {
				f.IP += instr.Arg
			}
		case OpJumpIfNotSome:
			if ov, ok := vm.peek(0).(*VOption); !ok || !ov.Some {
				f.IP += instr.Arg
			}
		case OpJumpIfNotOk:
			if rv, ok := vm.peek(0).(*VResult); !ok || !rv.Ok {
				f.IP += instr.Arg
			}
		case OpJumpIfNotErr:
			if rv, ok := vm.peek(0).(*VResult); !ok || rv.Ok {
				f.IP += instr.Arg
			}
		case OpJumpIfNotList:
			if _, ok := vm.peek(0).(*VList); !ok {
				f.IP += instr.Arg
			}
		case OpJumpIfNotStructName: // OpIsStructName: peek, push bool (path value remains below)
			name := f.Closure.Fn.Chunk.Constants[instr.Arg].(string)
			sv, ok := vm.peek(0).(*VStruct)
			vm.push(ok && sv.Type.Name == name)
		case OpUnwrapSome:
			v := vm.pop()
			if ov, ok := v.(*VOption); ok && ov.Some {
				vm.push(ov.Val)
			} else {
				panic(rtErr(span, "internal error: unwrap some on non-some"))
			}
		case OpUnwrapOk:
			v := vm.pop()
			if rv, ok := v.(*VResult); ok && rv.Ok {
				vm.push(rv.Val)
			} else {
				panic(rtErr(span, "internal error: unwrap ok on non-ok"))
			}
		case OpUnwrapErr:
			v := vm.pop()
			if rv, ok := v.(*VResult); ok && !rv.Ok {
				vm.push(rv.Val)
			} else {
				panic(rtErr(span, "internal error: unwrap err on non-err"))
			}
		case OpUnwrapOpt:
			v := vm.pop()
			if ov, ok := v.(*VOption); ok {
				if ov.Some {
					vm.push(ov.Val)
				} else {
					vm.push(nil)
				}
			} else {
				vm.push(v)
			}
		default:
			panic(rtErr(span, "internal error: unknown opcode %d", instr.Op))
		}
	}
}

func isNoneish(v Value) bool {
	if v == nil {
		return true
	}
	if ov, ok := v.(*VOption); ok && !ov.Some {
		return true
	}
	return false
}

func (vm *VM) binaryOp(op Opcode, a, b Value, span Span) Value {
	switch op {
	case OpAdd:
		if as, ok := a.(string); ok {
			if bs, ok := b.(string); ok {
				return as + bs
			}
			panic(rtErr(span, "cannot add string and %s", typeNameOf(b)))
		}
		if al, ok := a.(*VList); ok {
			if bl, ok := b.(*VList); ok {
				out := &VList{}
				out.Elems = append(out.Elems, al.Elems...)
				out.Elems = append(out.Elems, bl.Elems...)
				return out
			}
		}
		return must(numericBinary("+", a, b, span))
	case OpSubtract:
		return must(numericBinary("-", a, b, span))
	case OpMultiply:
		return must(numericBinary("*", a, b, span))
	case OpDivide:
		return must(numericBinary("/", a, b, span))
	case OpModulo:
		return must(numericBinary("%", a, b, span))
	case OpPower:
		return must(numericBinary("**", a, b, span))
	}
	panic(rtErr(span, "internal error: binary op"))
}

// doCall handles OpCall: stack [..., callee, args...], argc args.
func (vm *VM) doCall(argc int, span Span) {
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx]
	switch c := callee.(type) {
	case *VMClosure:
		if c.Fn.ExternNoBody {
			panic(rtErr(span, "extern function '%s' has no default implementation (use a native build with ffi.go)", c.Fn.Name))
		}
		if argc != c.Fn.NumParams {
			panic(rtErr(span, "function %s expects %d argument(s), got %d", c.Fn.Name, c.Fn.NumParams, argc))
		}
		if c.Fn.IsGenerator {
			args := vm.popArgs(calleeIdx, argc)
			vm.push(vm.makeGenerator(c, args))
			return
		}
		if c.Fn.Memo {
			args := vm.popArgs(calleeIdx, argc)
			mkey := memoArgsKey(args)
			vm.memoMu.Lock()
			if vm.memoCaches == nil {
				vm.memoCaches = map[*VMFunction]map[string]Value{}
			}
			cache := vm.memoCaches[c.Fn]
			if cache == nil {
				cache = map[string]Value{}
				vm.memoCaches[c.Fn] = cache
			}
			if val, hit := cache[mkey]; hit {
				vm.memoMu.Unlock()
				vm.push(val)
				return
			}
			vm.memoMu.Unlock()
			stop := len(vm.frames)
			vm.push(c)
			for _, a := range args {
				vm.push(a)
			}
			vm.callFrame(c, argc, nil, false)
			res, err := vm.runUntil(stop)
			if err != nil {
				panic(err)
			}
			vm.memoMu.Lock()
			cache[mkey] = res
			vm.memoMu.Unlock()
			vm.push(res)
			return
		}
		vm.callFrame(c, argc, nil, false)
	case *VBuiltin:
		args := vm.popArgs(calleeIdx, argc)
		v, err := c.Fn(vm.ctx, args)
		if err != nil {
			panic(err)
		}
		vm.push(v)
	case *VBoundMethod:
		if c.VMFn != nil {
			if argc+1 != c.VMFn.NumParams {
				panic(rtErr(span, "method %s expects %d argument(s), got %d", c.VMFn.Name, c.VMFn.NumParams-1, argc))
			}
			// transform [bound, args...] -> [nil(slot0), recv(self), args...]
			vm.stack[calleeIdx] = nil
			vm.insertAt(calleeIdx+1, c.Recv)
			cl := &VMClosure{Fn: c.VMFn}
			vm.callFrame(cl, argc+1, nil, false)
		} else {
			args := vm.popArgs(calleeIdx, argc)
			v, err := vm.callMethodValue(c.Recv, c.Name, args, span)
			if err != nil {
				panic(err)
			}
			vm.push(v)
		}
	case *StructTypeVal:
		args := vm.popArgs(calleeIdx, argc)
		v, err := constructStructPositional(c, args, span)
		if err != nil {
			panic(err)
		}
		vm.push(v)
	case *VEnumCtor:
		args := vm.popArgs(calleeIdx, argc)
		if len(args) != c.Arity {
			panic(rtErr(span, "variant %s.%s expects %d argument(s), got %d", c.EnumName, c.Variant, c.Arity, len(args)))
		}
		vm.push(&VEnumVal{EnumName: c.EnumName, Variant: c.Variant, Fields: args})
	default:
		panic(rtErr(span, "cannot call %s", typeNameOf(callee)))
	}
}

// popArgs removes callee+args starting at calleeIdx, returns args copy.
func (vm *VM) popArgs(calleeIdx, argc int) []Value {
	args := make([]Value, argc)
	copy(args, vm.stack[calleeIdx+1:calleeIdx+1+argc])
	vm.stack = vm.stack[:calleeIdx]
	return args
}

func (vm *VM) insertAt(idx int, v Value) {
	vm.stack = append(vm.stack, nil)
	copy(vm.stack[idx+1:], vm.stack[idx:len(vm.stack)-1])
	vm.stack[idx] = v
}

// doCallMethod handles OpCallMethod: stack [..., recv, args...].
// The instruction packs (nameConstIdx << 16) | argc.
func (vm *VM) doCallMethod(name string, argc int, span Span) {
	recvIdx := len(vm.stack) - argc - 1
	recv := unwrapRef(vm.stack[recvIdx])
	vm.stack[recvIdx] = recv
	if et, ok := recv.(*EnumTypeVal); ok {
		args := vm.popArgs(recvIdx, argc)
		arity, vok := et.VariantArity[name]
		if !vok {
			panic(rtErr(span, "enum %s has no variant '%s'", et.Name, name))
		}
		if len(args) != arity {
			panic(rtErr(span, "variant %s.%s expects %d argument(s), got %d", et.Name, name, arity, len(args)))
		}
		vm.push(&VEnumVal{EnumName: et.Name, Variant: name, Fields: args})
		return
	}
	if ev, ok := recv.(*VEnumVal); ok {
		if proto := vm.program.Methods[ev.EnumName][name]; proto != nil {
			if argc+1 != proto.NumParams {
				panic(rtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, argc))
			}
			vm.insertAt(recvIdx, nil)
			cl := &VMClosure{Fn: proto}
			vm.callFrame(cl, argc+1, nil, false)
			return
		}
		panic(rtErr(span, "enum %s has no method '%s'", ev.EnumName, name))
	}
	if sv, ok := recv.(*VStruct); ok {
		if proto := vm.program.Methods[sv.Type.Name][name]; proto != nil {
			if argc+1 != proto.NumParams {
				panic(rtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, argc))
			}
			vm.insertAt(recvIdx, nil)
			cl := &VMClosure{Fn: proto}
			vm.callFrame(cl, argc+1, nil, false)
			return
		}
		if idx, ok := sv.Type.FieldIdx[name]; ok {
			args := vm.popArgs(recvIdx, argc)
			v, err := vm.CallValue(sv.Fields[idx], args, span)
			if err != nil {
				panic(err)
			}
			vm.push(v)
			return
		}
		panic(rtErr(span, "struct %s has no method or field '%s'", sv.Type.Name, name))
	}
	args := make([]Value, argc)
	copy(args, vm.stack[recvIdx+1:recvIdx+1+argc])
	vm.stack = vm.stack[:recvIdx]
	v, err := vm.callMethodValue(recv, name, args, span)
	if err != nil {
		panic(err)
	}
	vm.push(v)
}

// callMethodValue calls a method by name on a receiver.
func (vm *VM) callMethodValue(recv Value, name string, args []Value, span Span) (Value, error) {
	checkArenaOf(recv, span)
	if et, ok := recv.(*EnumTypeVal); ok {
		arity, vok := et.VariantArity[name]
		if !vok {
			return nil, rtErr(span, "enum %s has no variant '%s'", et.Name, name)
		}
		if len(args) != arity {
			return nil, rtErr(span, "variant %s.%s expects %d argument(s), got %d", et.Name, name, arity, len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VEnumVal{EnumName: et.Name, Variant: name, Fields: cp}, nil
	}
	if ev, ok := recv.(*VEnumVal); ok {
		if proto := vm.program.Methods[ev.EnumName][name]; proto != nil {
			if len(args)+1 != proto.NumParams {
				return nil, rtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, len(args))
			}
			cl := &VMClosure{Fn: proto}
			stop := len(vm.frames)
			vm.push(cl)
			vm.push(recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.callFrame(cl, len(args)+1, nil, false)
			return vm.runUntil(stop)
		}
		return nil, rtErr(span, "enum %s has no method '%s'", ev.EnumName, name)
	}
	if sv, ok := recv.(*VStruct); ok {
		if proto := vm.program.Methods[sv.Type.Name][name]; proto != nil {
			if len(args)+1 != proto.NumParams {
				return nil, rtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, len(args))
			}
			cl := &VMClosure{Fn: proto}
			stop := len(vm.frames)
			vm.push(cl)
			vm.push(recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.callFrame(cl, len(args)+1, nil, false)
			return vm.runUntil(stop)
		}
		if idx, ok := sv.Type.FieldIdx[name]; ok {
			return vm.CallValue(sv.Fields[idx], args, span)
		}
		return nil, rtErr(span, "struct %s has no method or field '%s'", sv.Type.Name, name)
	}
	if mv, ok := recv.(*VModule); ok {
		member, found := mv.Members[name]
		if !found {
			return nil, rtErr(span, "module %s has no member '%s'", mv.Name, name)
		}
		return vm.CallValue(member, args, span)
	}
	if ov, ok := recv.(*VOption); ok && ov.Some && !optionMethods[name] {
		return vm.callMethodValue(ov.Val, name, args, span)
	}
	if v, handled, berr := callBuiltinMethod(recv, name, args, vm.ctx, nil); handled {
		return v, berr
	}
	return nil, rtErr(span, "%s has no method '%s'", typeNameOf(recv), name)
}

func (vm *VM) getField(obj Value, name string, span Span) Value {
	obj = unwrapRef(obj)
	checkArenaOf(obj, span)
	switch o := obj.(type) {
	case *VHTTPRequest:
		switch name {
		case "method":
			return o.Method
		case "path":
			return o.Path
		case "headers":
			return o.Headers
		case "body":
			return o.Body
		}
		panic(rtErr(span, "http-request has no field '%s'", name))
	case *VHTTPResponse:
		switch name {
		case "status":
			return o.Status
		case "body":
			return o.Body
		case "headers":
			return o.Headers
		}
		panic(rtErr(span, "http-response has no field '%s'", name))
	case *VDatetime:
		switch name {
		case "year":
			return int64(o.T.Year())
		case "month":
			return int64(o.T.Month())
		case "day":
			return int64(o.T.Day())
		case "hour":
			return int64(o.T.Hour())
		case "minute":
			return int64(o.T.Minute())
		case "second":
			return int64(o.T.Second())
		}
		if datetimeMethods[name] {
			return &VBoundMethod{Recv: o, Name: name}
		}
		panic(rtErr(span, "datetime has no field or method '%s'", name))
	case *VTuple:
		var idx int
		if _, err := fmt.Sscanf(name, "%d", &idx); err == nil && itoa(idx) == name {
			if idx < 0 || idx >= len(o.Elems) {
				panic(rtErr(span, "tuple index %d out of range", idx))
			}
			return o.Elems[idx]
		}
		panic(rtErr(span, "tuple has no field '%s'", name))
	case *EnumTypeVal:
		arity, ok := o.VariantArity[name]
		if !ok {
			panic(rtErr(span, "enum %s has no variant '%s'", o.Name, name))
		}
		if arity == 0 {
			return &VEnumVal{EnumName: o.Name, Variant: name}
		}
		return &VEnumCtor{EnumName: o.Name, Variant: name, Arity: arity}
	case *VEnumVal:
		if proto := vm.program.Methods[o.EnumName][name]; proto != nil {
			return &VBoundMethod{Recv: o, Name: name, VMFn: proto}
		}
		panic(rtErr(span, "enum %s has no method '%s'", o.EnumName, name))
	case *VStruct:
		if idx, ok := o.Type.FieldIdx[name]; ok {
			return o.Fields[idx]
		}
		if proto := vm.program.Methods[o.Type.Name][name]; proto != nil {
			return &VBoundMethod{Recv: o, Name: name, VMFn: proto}
		}
		panic(rtErr(span, "struct %s has no field or method '%s'", o.Type.Name, name))
	case *VModule:
		if v, ok := o.Members[name]; ok {
			return v
		}
		panic(rtErr(span, "module %s has no member '%s'", o.Name, name))
	default:
		if isBuiltinMethodName(obj, name) {
			return &VBoundMethod{Recv: obj, Name: name}
		}
		panic(rtErr(span, "%s has no field or method '%s'", typeNameOf(obj), name))
	}
}

// doCallStructNames handles OpCallStructNames: stack [..., callee, args...].
func (vm *VM) doCallStructNames(names []string, span Span) {
	argc := len(names)
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx]
	stt, ok := callee.(*StructTypeVal)
	if !ok {
		panic(rtErr(span, "named arguments require a struct type, got %s", typeNameOf(callee)))
	}
	args := make([]Value, argc)
	copy(args, vm.stack[calleeIdx+1:calleeIdx+1+argc])
	vm.stack = vm.stack[:calleeIdx]
	fields := make([]Value, len(stt.Fields))
	filled := make([]bool, len(stt.Fields))
	posIdx := 0
	for i, a := range args {
		name := names[i]
		if name != "" {
			idx, ok := stt.FieldIdx[name]
			if !ok {
				panic(rtErr(span, "struct %s has no field '%s'", stt.Name, name))
			}
			if filled[idx] {
				panic(rtErr(span, "duplicate field '%s'", name))
			}
			fields[idx] = a
			filled[idx] = true
		} else {
			for posIdx < len(fields) && filled[posIdx] {
				posIdx++
			}
			if posIdx >= len(fields) {
				panic(rtErr(span, "too many arguments for struct %s", stt.Name))
			}
			fields[posIdx] = a
			filled[posIdx] = true
			posIdx++
		}
	}
	for i, okk := range filled {
		if !okk {
			panic(rtErr(span, "missing field '%s' for struct %s", stt.Fields[i], stt.Name))
		}
	}
	vm.push(&VStruct{Type: stt, Fields: fields})
}

// captureTrace renders the current VM frames (innermost first).
func (vm *VM) captureTrace() []string {
	var trace []string
	for i := len(vm.frames) - 1; i >= 0; i-- {
		f := &vm.frames[i]
		name := f.Closure.Fn.Name
		if name == "" {
			name = "<main>"
		}
		line := 0
		idx := f.IP - 1
		if idx >= 0 && idx < len(f.Closure.Fn.Chunk.Lines) {
			line = f.Closure.Fn.Chunk.Lines[idx]
		}
		loc := f.Closure.Fn.Span.File
		if loc == "" {
			loc = "?"
		}
		trace = append(trace, fmt.Sprintf("at %s (%s:%d)", name, loc, line))
	}
	return trace
}

// vmIterator is the runtime state for VM for-loops over collections and
// generators.
type vmIterator struct {
	list  *VList
	idx   int
	runes []rune
	keys  []interface{}
	gen   *VGenerator
}

func makeVMIterator(coll Value, span Span) *vmIterator {
	switch c := coll.(type) {
	case *VList:
		return &vmIterator{list: c}
	case string:
		return &vmIterator{runes: []rune(c)}
	case *VDict:
		keys := make([]interface{}, 0, len(c.M))
		for k := range c.M {
			keys = append(keys, k)
		}
		return &vmIterator{keys: keys}
	case *VGenerator:
		return &vmIterator{gen: c}
	}
	panic(rtErr(span, "cannot iterate over %s", typeNameOf(coll)))
}

func (it *vmIterator) next() Value {
	if it.gen != nil {
		if it.gen.IsClosed() {
			return nil
		}
		v, open := it.gen.Recv()
		if !open {
			if it.gen.Err != nil {
				panic(it.gen.Err)
			}
			return nil
		}
		return &VOption{Some: true, Val: v}
	}
	if it.list != nil {
		if it.idx < len(it.list.Elems) {
			v := it.list.Elems[it.idx]
			it.idx++
			return &VOption{Some: true, Val: v}
		}
		return nil
	}
	if it.runes != nil {
		if it.idx < len(it.runes) {
			v := string(it.runes[it.idx])
			it.idx++
			return &VOption{Some: true, Val: v}
		}
		return nil
	}
	if it.keys != nil {
		if it.idx < len(it.keys) {
			v := it.keys[it.idx]
			it.idx++
			return &VOption{Some: true, Val: v}
		}
		return nil
	}
	return nil
}

// makeGenerator starts a generator child VM running cl with args.
func (vm *VM) makeGenerator(cl *VMClosure, args []Value) Value {
	child := vm.newChildVM()
	ch := make(chan Value)
	gen := &VGenerator{Ch: ch, Stop: make(chan struct{}), Resume: make(chan struct{})}
	child.gen = gen
	go func() {
		defer close(ch)
		defer func() {
			switch r := recover().(type) {
			case ctlGenDone:
			case nil:
			case *VantaError:
				gen.Err = r
			case ctlExit:
				gen.Err = &exitError{code: r.Code}
			case *exitError:
				gen.Err = r
			default:
				gen.Err = fmt.Errorf("%v", r)
			}
		}()
		// lazy start: the body does not run until the first value is requested
		gen.awaitResume()
		child.push(cl)
		for _, a := range args {
			child.push(a)
		}
		child.callFrame(cl, len(args), nil, false)
		if _, err := child.runUntil(0); err != nil {
			gen.Err = err
		}
	}()
	return gen
}

// doReturnSequence executes OpReturn semantics (defers, drops, frame pop).
// Returns (result, completed).
func (vm *VM) doReturnSequence(stopFrames int, span Span) (Value, bool) {
	res := vm.pop()
	frameCopy := vm.frames[len(vm.frames)-1]
	dropEntries := vm.dropCandidatesRes(frameCopy, res)
	vm.closeUpvalues(frameCopy.Slots)
	vm.frames = vm.frames[:len(vm.frames)-1]
	vm.stack = vm.stack[:frameCopy.Slots]
	if derr := vm.runDeferEntries(frameCopy.Defers, span); derr != nil {
		panic(derr)
	}
	if derr := vm.runDeferEntries(dropEntries, span); derr != nil {
		panic(derr)
	}
	if len(vm.frames) == stopFrames {
		if stopFrames == 0 {
			var gentries []deferEntry
			for _, g := range vm.globalsSnapshot() {
				if sv, ok := g.(*VStruct); ok {
					if proto := vm.program.Methods[sv.Type.Name]["drop"]; proto != nil {
						vm.droppedMu.Lock()
						if vm.dropped == nil {
							vm.dropped = map[*VStruct]bool{}
						}
						if !vm.dropped[sv] {
							vm.dropped[sv] = true
							gentries = append(gentries, deferEntry{callee: &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}})
						}
						vm.droppedMu.Unlock()
					}
				}
			}
			if derr := vm.runDeferEntries(gentries, span); derr != nil {
				panic(derr)
			}
		}
		return res, true
	}
	vm.push(res)
	return nil, false
}

// doTailCall handles OpTailCall: replaces the current frame for closure
// callees (running defers/drops first), else falls back to call+return.
func (vm *VM) doTailCall(argc int, stopFrames int, span Span) (Value, bool) {
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx]
	var cl *VMClosure
	var args []Value
	eligible := false
	switch c := callee.(type) {
	case *VMClosure:
		if !c.Fn.IsGenerator && !c.Fn.ExternNoBody && argc == c.Fn.NumParams {
			cl = c
			eligible = true
		}
	case *VBoundMethod:
		if c.VMFn != nil && !c.VMFn.IsGenerator && argc+1 == c.VMFn.NumParams {
			cl = &VMClosure{Fn: c.VMFn}
			eligible = true
		}
	}
	if !eligible {
		vm.doCall(argc, span)
		return vm.doReturnSequence(stopFrames, span)
	}
	// eligible: save args (+recv for bound methods)
	rawArgs := make([]Value, argc)
	copy(rawArgs, vm.stack[calleeIdx+1:calleeIdx+1+argc])
	if bm, isBound := callee.(*VBoundMethod); isBound {
		args = append([]Value{bm.Recv}, rawArgs...)
	} else {
		args = rawArgs
	}
	frameCopy := vm.frames[len(vm.frames)-1]
	roots := append([]Value{}, args...)
	dropEntries := vm.dropCandidatesRes(frameCopy, nil)
	_ = roots
	// collect drops excluding values passed along (args are roots)
	filtered := dropEntries[:0]
	for _, de := range dropEntries {
		keep := false
		if bm, ok := de.callee.(*VBoundMethod); ok {
			for _, a := range args {
				if valueReferences(a, bm.Recv) {
					keep = true
					break
				}
			}
			if keep {
				// passed along to the tail call: unmark so it drops later
				vm.droppedMu.Lock()
				delete(vm.dropped, bm.Recv.(*VStruct))
				vm.droppedMu.Unlock()
			}
		}
		if !keep {
			filtered = append(filtered, de)
		}
	}
	vm.closeUpvalues(frameCopy.Slots)
	vm.frames = vm.frames[:len(vm.frames)-1]
	vm.stack = vm.stack[:frameCopy.Slots]
	if derr := vm.runDeferEntries(frameCopy.Defers, span); derr != nil {
		panic(derr)
	}
	if derr := vm.runDeferEntries(filtered, span); derr != nil {
		panic(derr)
	}
	// push callee + args into the vacated frame base and replace the frame
	vm.push(cl)
	for _, a := range args {
		vm.push(a)
	}
	vm.frames = append(vm.frames, callFrame{Closure: cl, IP: 0, Slots: frameCopy.Slots})
	return nil, false
}
