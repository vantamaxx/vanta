// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"runtime"
	"strings"
	"sync"
)

type Instr struct {
	Op   Opcode
	Arg  int32
	Arg2 int32
	Arg3 int32
}

type Chunk struct {
	Code      []Instr
	Constants []Value
	constVals []vmVal
	Lines     []int
}

type vmTag uint8

const (
	vtObj vmTag = iota
	vTInt
	vTFloat
	vTBool
)

// vmVal stores scalar primitives unboxed to eliminate heap allocations and GC
// write barriers inside hot VM dispatch loops.
type vmVal struct {
	obj Value
	num uint64
	tag vmTag
}

func vmInt(i int64) vmVal     { return vmVal{num: uint64(i), tag: vTInt} }
func vmFloat(f float64) vmVal { return vmVal{num: math.Float64bits(f), tag: vTFloat} }
func vmBool(b bool) vmVal {
	if b {
		return vmVal{num: 1, tag: vTBool}
	}
	return vmVal{tag: vTBool}
}
func VmObj(v Value) vmVal { return vmVal{obj: v, tag: vtObj} }

func toVMVal(v Value) vmVal {
	switch x := v.(type) {
	case int64:
		return vmInt(x)
	case float64:
		return vmFloat(x)
	case bool:
		return vmBool(x)
	default:
		return vmVal{obj: v, tag: vtObj}
	}
}

func (v vmVal) toValue() Value {
	switch v.tag {
	case vTInt:
		return int64(v.num)
	case vTFloat:
		return math.Float64frombits(v.num)
	case vTBool:
		return v.num != 0
	default:
		return v.obj
	}
}

func vmTruthy(v vmVal) bool {
	switch v.tag {
	case vTBool:
		return v.num != 0
	case vTInt:
		return int64(v.num) != 0
	case vTFloat:
		return math.Float64frombits(v.num) != 0
	default:
		return truthy(v.obj)
	}
}

// VMFunction is a compiled function prototype.
type VMFunction struct {
	Name         string
	IsGenerator  bool
	ExternNoBody bool
	Memo         bool
	MemoLimit    int
	MemoPolicy   string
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
	// definingFn is the prototype of the frame that executed OpClosure
	// to create this closure (nil for ad-hoc method closures). Return
	// drop sweeps use it to tell whether the immediate caller frame is
	// the callee's lexical parent.
	definingFn *VMFunction
}

// VMUpvalue references a stack slot by absolute index while "open";
// on close the value is copied into Closed and Index set to -1.
type VMUpvalue struct {
	mu        sync.Mutex
	Index     int
	slot      *vmVal
	Closed    vmVal
	immutable bool
	Next      *VMUpvalue
}

type callFrame struct {
	Closure *VMClosure
	IP      int
	Slots   int // index in vm.stack of slot 0
	Defers  []deferEntry
	// HasSelf reports whether slot 1 holds a borrowed method receiver
	// rather than an owned first parameter.
	HasSelf bool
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
	stack        []vmVal
	Globals      []vmVal
	fastClosures []*VMClosure
	openUpvalues *VMUpvalue
	handlers     []vmHandler
	ctx          *CallCtx
	executedMods map[int]bool
	depth        int
	gen          *VGenerator   // non-nil in a generator's child VM
	mu           *sync.RWMutex // non-nil when program uses spawn or par for
	dropped      map[*VStruct]bool
	hasDrops     bool
	isChild      bool
	droppedMu    *sync.Mutex
	memoMu       *sync.Mutex
	memoCaches   map[*VMFunction]*VMemoCache
}

func vmFastClosure(v vmVal) *VMClosure {
	if v.tag == vtObj {
		if cl, ok := v.obj.(*VMClosure); ok && !cl.Fn.IsGenerator && !cl.Fn.Memo && !cl.Fn.ExternNoBody {
			return cl
		}
	}
	return nil
}

func storeScalar(dst *vmVal, src vmVal) {
	if src.tag != vtObj {
		dst.num = src.num
		if dst.tag != src.tag {
			dst.obj = nil
			dst.tag = src.tag
		}
		return
	}
	*dst = src
}

func (vm *VM) getGlobalVal(i int) vmVal {
	if vm.mu != nil {
		vm.mu.RLock()
		defer vm.mu.RUnlock()
	}
	return vm.Globals[i]
}

func (vm *VM) setGlobalVal(i int, v vmVal) {
	fc := vmFastClosure(v)
	if vm.mu != nil {
		vm.mu.Lock()
		defer vm.mu.Unlock()
	}
	vm.Globals[i] = v
	vm.fastClosures[i] = fc
}

func (vm *VM) GetGlobal(i int) Value {
	return vm.getGlobalVal(i).toValue()
}

func (vm *VM) setGlobal(i int, v Value) {
	vm.setGlobalVal(i, toVMVal(v))
}

// newChildVM creates a VM for a spawned fiber or parallel worker sharing program/globals/ctx.
func (vm *VM) newChildVM() *VM {
	childCtx := *vm.ctx
	child := &VM{
		program:      vm.program,
		dropped:      vm.dropped,
		droppedMu:    vm.droppedMu,
		hasDrops:     vm.hasDrops,
		isChild:      true,
		frames:       make([]callFrame, 0, 32),
		stack:        make([]vmVal, 0, 512),
		Globals:      vm.Globals,
		fastClosures: vm.fastClosures,
		ctx:          &childCtx,
		executedMods: make(map[int]bool, len(vm.executedMods)),
		mu:           vm.mu,
		memoMu:       vm.memoMu,
		memoCaches:   vm.memoCaches,
	}
	for k, v := range vm.executedMods {
		child.executedMods[k] = v
	}
	childCtx.Call = func(fn Value, a []Value) (Value, error) {
		return child.CallValue(fn, a, Span{})
	}
	childCtx.MemoCacheOf = func(fn Value) *VMemoCache {
		return child.memoCacheOf(fn)
	}
	return child
}

func (vm *VM) memoCacheOf(fn Value) *VMemoCache {
	cl, ok := fn.(*VMClosure)
	if !ok || cl.Fn == nil || !cl.Fn.Memo {
		return nil
	}
	vm.memoMu.Lock()
	defer vm.memoMu.Unlock()
	if vm.memoCaches == nil {
		vm.memoCaches = map[*VMFunction]*VMemoCache{}
	}
	c := vm.memoCaches[cl.Fn]
	if c == nil {
		c = NewVMemoCache(cl.Fn.MemoLimit, cl.Fn.MemoPolicy)
		vm.memoCaches[cl.Fn] = c
	}
	return c
}

func NewVM(p *Program, ctx *CallCtx) *VM {
	vm := &VM{
		dropped:      map[*VStruct]bool{},
		droppedMu:    &sync.Mutex{},
		memoMu:       &sync.Mutex{},
		memoCaches:   map[*VMFunction]*VMemoCache{},
		program:      p,
		frames:       make([]callFrame, 0, 64),
		stack:        make([]vmVal, 0, 2048),
		Globals:      make([]vmVal, len(p.Globals)),
		fastClosures: make([]*VMClosure, len(p.Globals)),
		ctx:          ctx,
		executedMods: map[int]bool{},
	}
	if p.HasSpawn || p.HasParFor || p.HasConcurrency {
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
			vm.Globals[i] = toVMVal(v)
		}
	}
	if idx, ok := p.GlobalIdx["args"]; ok {
		if idx < len(vm.Globals) {
			vm.Globals[idx] = VmObj(strList(ctx.Args))
		}
	}
	ctx.Call = func(fn Value, a []Value) (Value, error) {
		return vm.CallValue(fn, a, Span{})
	}
	ctx.MemoCacheOf = func(fn Value) *VMemoCache {
		return vm.memoCacheOf(fn)
	}
	ctx.SpawnCtx = func() *CallCtx {
		return vm.newChildVM().ctx
	}
	return vm
}

func (vm *VM) PushVal(v vmVal) {
	n := len(vm.stack)
	if n < cap(vm.stack) {
		vm.stack = vm.stack[:n+1]
		dst := &vm.stack[n]
		if v.tag != vtObj {
			dst.num = v.num
			if dst.tag != v.tag {
				dst.obj = nil
				dst.tag = v.tag
			}
			return
		}
		*dst = v
		return
	}
	vm.growAndPushVal(v)
}

func (vm *VM) pushInt(i int64) {
	n := len(vm.stack)
	if n < cap(vm.stack) {
		vm.stack = vm.stack[:n+1]
		s := &vm.stack[n]
		s.num = uint64(i)
		if s.tag != vTInt {
			s.obj = nil
			s.tag = vTInt
		}
		return
	}
	vm.growAndPushVal(vmInt(i))
}

func (vm *VM) pushFloat(f float64) {
	n := len(vm.stack)
	if n < cap(vm.stack) {
		vm.stack = vm.stack[:n+1]
		s := &vm.stack[n]
		s.num = math.Float64bits(f)
		if s.tag != vTFloat {
			s.obj = nil
			s.tag = vTFloat
		}
		return
	}
	vm.growAndPushVal(vmFloat(f))
}

func (vm *VM) growAndPushVal(v vmVal) {
	if len(vm.stack) >= 1<<24 {
		panic(RtErr(Span{}, "stack overflow (call depth exceeded)"))
	}
	vm.stack = append(vm.stack, v)
	if vm.openUpvalues != nil {
		for uv := vm.openUpvalues; uv != nil; uv = uv.Next {
			if uv.Index >= 0 && uv.Index < len(vm.stack) {
				uv.mu.Lock()
				uv.slot = &vm.stack[uv.Index]
				uv.mu.Unlock()
			}
		}
	}
}

func (vm *VM) popVal() vmVal {
	v := vm.stack[len(vm.stack)-1]
	vm.stack = vm.stack[:len(vm.stack)-1]
	return v
}

func (vm *VM) peekVal(n int) vmVal { return vm.stack[len(vm.stack)-n-1] }

func (vm *VM) push(v Value) { vm.PushVal(toVMVal(v)) }

func (vm *VM) pop() Value { return vm.popVal().toValue() }

func (vm *VM) peek(n int) Value { return vm.peekVal(n).toValue() }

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
	uv := &VMUpvalue{Index: index, slot: &vm.stack[index]}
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
		uv := vm.openUpvalues
		uv.mu.Lock()
		uv.Closed = vm.stack[uv.Index]
		uv.slot = nil
		uv.Index = -1
		uv.mu.Unlock()
		vm.openUpvalues = uv.Next
	}
}

// RunVMProgram compiles and runs a program on the bytecode VM.
func RunVMProgram(prog []Stmt, file, dir string, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) (code int, err error) {
	return RunVMProgramSandbox(prog, file, dir, stdin, stdout, stderr, progArgs, nil)
}

// RunVMProgramSandbox is RunVMProgram with an explicit sandbox config.
func RunVMProgramSandbox(prog []Stmt, file, dir string, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, sb *SandboxConfig) (code int, err error) {
	p, err := CompileProgram(prog, file, dir)
	if err != nil {
		return 1, err
	}
	if os.Getenv("VANTA_DIS") != "" {
		var db strings.Builder
		DumpChunk(p.Script.Chunk, "", &db)
		fmt.Fprint(stdout, db.String())
	}
	return RunCompiledProgramSandbox(p, stdin, stdout, stderr, progArgs, sb)
}

func RunCompiledProgram(p *Program, stdin io.Reader, stdout, stderr io.Writer, progArgs []string) (code int, err error) {
	return RunCompiledProgramSandbox(p, stdin, stdout, stderr, progArgs, nil)
}

// RunCompiledProgramSandbox runs a compiled program; the effective
// sandbox is the intersection of any explicit sb with the sandbox
// embedded in the program (Program.Sandbox: CLI build flags and/or the
// source's permissions manifest, already intersected at build time).
func RunCompiledProgramSandbox(p *Program, stdin io.Reader, stdout, stderr io.Writer, progArgs []string, sb *SandboxConfig) (code int, err error) {
	ctx := &CallCtx{Out: stdout, ErrOut: stderr, In: stdin, Args: progArgs, LineReader: &LineReader{R: stdin}}
	ctx.Sandbox = IntersectSandbox(sb, p.Sandbox)
	ctx.initSandbox()
	vm := NewVM(p, ctx)
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case CtlExit:
				code = e.Code
				err = nil
			case *ExitError: // exit() inside a value called through CallValue (e.g. a module function)
				code = e.Code
				err = nil
			case sandboxLimitError:
				code = 1
				err = e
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
	vm.PushVal(VmObj(&VMClosure{Fn: p.Script}))
	vm.CallFrame(&VMClosure{Fn: p.Script}, 0, nil, false)
	_, err2 := vm.RunUntil(0)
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
			case CtlExit:
				err = &ExitError{Code: e.Code}
			case *ExitError:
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
			return nil, RtErr(span, "function %s expects %d argument(s), got %d", f.Fn.Name, f.Fn.NumParams, len(args))
		}
		vm.push(f)
		for _, a := range args {
			vm.push(a)
		}
		vm.CallFrame(f, len(args), nil, false)
		return vm.RunUntil(stop)
	case *VBuiltin:
		return f.Fn(vm.ctx, DerefBuiltinArgs(f.Name, args))
	case *VBoundMethod:
		if f.VMFn != nil {
			cl := &VMClosure{Fn: f.VMFn}
			if len(args)+1 != f.VMFn.NumParams {
				return nil, RtErr(span, "method %s expects %d argument(s), got %d", f.VMFn.Name, f.VMFn.NumParams-1, len(args))
			}
			vm.push(cl)
			vm.push(f.Recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.CallFrame(cl, len(args)+1, nil, true)
			return vm.RunUntil(stop)
		}
		return vm.callMethodValue(f.Recv, f.Name, args, span)
	case *StructTypeVal:
		return constructStructPositional(f, args, span)
	case *VEnumCtor:
		if len(args) != f.Arity {
			return nil, RtErr(span, "variant %s.%s expects %d argument(s), got %d", f.EnumName, f.Variant, f.Arity, len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VEnumVal{EnumName: f.EnumName, Variant: f.Variant, Fields: cp}, nil
	}
	return nil, RtErr(span, "cannot call %s", typeNameOf(fn))
}

func constructStructPositional(stt *StructTypeVal, args []Value, span Span) (Value, error) {
	if len(args) != len(stt.Fields) {
		return nil, RtErr(span, "struct %s expects %d field(s), got %d", stt.Name, len(stt.Fields), len(args))
	}
	cp := make([]Value, len(args))
	copy(cp, args)
	return &VStruct{Type: stt, Fields: cp}, nil
}

// callFrame pushes a frame for closure cl. Stack layout on entry (top):
// [..., callee, args...] where argc = number of args. For bound methods the
// caller has already inserted receiver at callee+1 and passes argc including self.
func (vm *VM) CallFrame(cl *VMClosure, argc int, self Value, hasSelf bool) {
	_ = self
	if cl.Fn.ExternNoBody {
		// every call path (direct, module member, function value) ends here
		var span Span
		if len(vm.frames) > 0 {
			span = vm.spanAt(vm.frame())
		}
		panic(RtErr(span, "%s", vm.ctx.externError(cl.Fn.Name)))
	}
	slots := len(vm.stack) - argc - 1
	vm.frames = append(vm.frames, callFrame{Closure: cl, IP: 0, Slots: slots, HasSelf: hasSelf})
}

// runUntil runs the dispatch loop until frame count drops to stopFrames,
// resuming into try/catch handlers on VantaError panics.
func (vm *VM) RunUntil(stopFrames int) (Value, error) {
	for {
		result, thrown, completed := vm.dispatch(stopFrames)
		if completed {
			return result, nil
		}
		if thrown != nil {
			if vm.resumeHandler(thrown, stopFrames) {
				continue
			}
			// uncaught: run all unwinding frame defers (innermost first) before failing
			toRun := vm.collectFrameDefers(stopFrames, nil)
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
	out := make([]Value, len(vm.Globals))
	for i, gv := range vm.Globals {
		out[i] = gv.toValue()
	}
	return out
}

// maybeDropTemp runs drop() for a temporary struct value (a call
// receiver or argument) that has just become unreachable, mirroring
// the interpreter's end-of-expression temporary drops. Reports whether
// the drop ran (the caller must then refresh its frame pointers).
func (vm *VM) maybeDropTemp(sv *VStruct, span Span) bool {
	proto := vm.program.Methods[sv.Type.Name]["drop"]
	if proto == nil {
		return false
	}
	vm.droppedMu.Lock()
	if vm.dropped == nil {
		vm.dropped = map[*VStruct]bool{}
	}
	if vm.dropped[sv] {
		vm.droppedMu.Unlock()
		return false
	}
	vm.droppedMu.Unlock()
	if vm.vmReachable(sv, nil, len(vm.frames), -1) {
		return false
	}
	vm.droppedMu.Lock()
	vm.dropped[sv] = true
	vm.droppedMu.Unlock()
	bound := &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}
	if _, err := vm.CallValue(bound, nil, span); err != nil {
		panic(err)
	}
	return true
}

func (vm *VM) vmReachable(sv *VStruct, extraRoots []Value, maxFrame int, topLimit int) bool {
	for _, g := range vm.globalsSnapshot() {
		if valueReferences(g, sv) {
			return true
		}
	}
	for i := 0; i < maxFrame && i < len(vm.frames); i++ {
		fr := &vm.frames[i]
		end := fr.Slots + fr.Closure.Fn.Locals
		// A frame's live stack region ends where the next frame begins;
		// the compile-time Locals count can extend past it into the
		// callee's slots (which hold the call's receiver/argument copies).
		if i+1 < len(vm.frames) {
			if ns := vm.frames[i+1].Slots; ns < end {
				end = ns
			}
		}
		if end > len(vm.stack) {
			end = len(vm.stack)
		}
		if i == maxFrame-1 && topLimit >= 0 && end > topLimit {
			end = topLimit
		}
		for slot := fr.Slots; slot < end; slot++ {
			if slot < 0 {
				continue
			}
			v := vm.stack[slot]
			if v.tag != vtObj {
				continue
			}
			if valueReferences(v.obj, sv) {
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

func (vm *VM) tryAppendDrop(out []deferEntry, v Value, roots []Value, maxFrame, topLimit int) []deferEntry {
	sv, ok := v.(*VStruct)
	if !ok {
		return out
	}
	proto := vm.program.Methods[sv.Type.Name]["drop"]
	if proto == nil {
		return out
	}
	if vm.vmReachable(sv, roots, maxFrame, topLimit) {
		return out
	}
	vm.droppedMu.Lock()
	if vm.dropped == nil {
		vm.dropped = map[*VStruct]bool{}
	}
	if vm.dropped[sv] {
		vm.droppedMu.Unlock()
		return out
	}
	vm.dropped[sv] = true
	vm.droppedMu.Unlock()
	return append(out, deferEntry{callee: &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}})
}

func (vm *VM) dropCandidates(frame callFrame, extraRoots []Value, maxFrame int) []deferEntry {
	return vm.dropCandidatesRes(frame, extraRoots, maxFrame)
}

func (vm *VM) dropCandidatesRes(frame callFrame, roots []Value, maxFrame int) []deferEntry {
	if !vm.hasDrops {
		return nil
	}
	var out []deferEntry
	n := frame.Closure.Fn.Locals
	// Appended in declaration order; runDeferEntries iterates backwards (LIFO).
	for slot := frame.Slots + 1; slot < frame.Slots+n; slot++ {
		if slot < 0 || slot >= len(vm.stack) {
			continue
		}
		// Unwinding sweep: a borrowed self receiver is owned by the
		// caller (or leaked for temporaries when the call throws,
		// matching the interpreter); never drop it here.
		if frame.HasSelf && slot == frame.Slots+1 {
			continue
		}
		v := vm.stack[slot]
		if v.tag != vtObj {
			continue
		}
		out = vm.tryAppendDrop(out, v.obj, roots, maxFrame, -1)
	}
	return out
}

// returnDropCandidates computes the drop entries for the top frame
// exiting by return (or tail-call replacement), mirroring the
// interpreter's callee-exit sweep (runEnvDrops) plus its temporary
// receiver drop (dropTempReceiver):
//
//   - Ownership roots are the result (roots), globals, and outer
//     frames' locals — except the immediate caller frame, whose
//     locals are roots only for the borrowed self receiver and when
//     the callee closure was defined in that caller frame. A plain
//     parameter is owned by the callee: passing a named variable
//     moves it, so it drops here even though the caller's slot still
//     references it (the dropped set prevents a second drop when the
//     caller's own sweep runs).
//   - The self receiver is borrowed: it drops here only when no
//     outer local (or the result) still references it, which drops
//     temporaries (R(...).method()) right after the call while place
//     receivers (vars, fields, elements) stay owned by their scope.
//
// Must be called with the exiting frame still on top of vm.frames.
func (vm *VM) returnDropCandidates(frame callFrame, roots []Value) []deferEntry {
	if !vm.hasDrops {
		return nil
	}
	calleeIdx := len(vm.frames) - 1
	callerIdx := calleeIdx - 1
	includeCaller := false
	if callerIdx >= 0 && frame.Closure != nil && frame.Closure.definingFn != nil &&
		frame.Closure.definingFn == vm.frames[callerIdx].Closure.Fn {
		includeCaller = true
	}
	var out []deferEntry
	n := frame.Closure.Fn.Locals
	// Appended in declaration order; runDeferEntries iterates backwards (LIFO).
	for slot := frame.Slots + 1; slot < frame.Slots+n; slot++ {
		if slot < 0 || slot >= len(vm.stack) {
			continue
		}
		v := vm.stack[slot]
		if v.tag != vtObj {
			continue
		}
		if frame.HasSelf && slot == frame.Slots+1 {
			// An explicit drop() call already ran the drop body; the
			// interpreter exempts it from the temporary-receiver drop.
			if sv, ok := v.obj.(*VStruct); ok && vm.program.Methods[sv.Type.Name]["drop"] == frame.Closure.Fn {
				continue
			}
		}
		maxFrame := callerIdx
		if includeCaller || (frame.HasSelf && slot == frame.Slots+1) {
			maxFrame = calleeIdx
		}
		out = vm.tryAppendDrop(out, v.obj, roots, maxFrame, -1)
	}
	return out
}

func (vm *VM) collectFrameDefers(fromFrame int, extraRoots []Value) []deferEntry {
	// Appended outer-to-inner; runDeferEntries iterates backwards so innermost runs first (LIFO).
	var out []deferEntry
	for i := fromFrame; i < len(vm.frames); i++ {
		out = append(out, vm.dropCandidates(vm.frames[i], extraRoots, fromFrame)...)
		out = append(out, vm.frames[i].Defers...)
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
	roots := []Value{thrown.Val}
	var toRun []deferEntry
	if vm.hasDrops && h.frameCount > 0 && h.frameCount-1 < len(vm.frames) {
		topSlot := len(vm.stack)
		if h.frameCount < len(vm.frames) {
			topSlot = vm.frames[h.frameCount].Slots
		}
		for slot := h.stackTop; slot < topSlot; slot++ {
			if slot < 0 || slot >= len(vm.stack) {
				continue
			}
			v := vm.stack[slot]
			if v.tag != vtObj {
				continue
			}
			toRun = vm.tryAppendDrop(toRun, v.obj, roots, h.frameCount, h.stackTop)
		}
	}
	toRun = append(toRun, vm.collectFrameDefers(h.frameCount, roots)...)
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

// spanAtIP builds an error span for a cached frame and ip.
func (vm *VM) spanAtIP(f *callFrame, ip int) Span {
	line := 0
	idx := ip - 1
	if idx >= 0 && idx < len(f.Closure.Fn.Chunk.Lines) {
		line = f.Closure.Fn.Chunk.Lines[idx]
	}
	return Span{File: f.Closure.Fn.Span.File, Line: line, Col: 1}
}

func chunkHasNoUpvalWrite(code []Instr) bool {
	for _, ins := range code {
		if ins.Op == OpSetUpvalue || ins.Op == OpMakeUpvalRef || ins.Op == OpClosure {
			return false
		}
	}
	return true
}

func (vm *VM) execParFor(cl *VMClosure, lo, hi int64, incl bool, span Span) {
	if (!incl && lo >= hi) || (incl && lo > hi) {
		return
	}
	if incl && hi == math.MaxInt64 {
		panic(RtErr(span, "integer overflow"))
	}
	end := hi
	if incl {
		end = hi + 1
	}
	total := uint64(end) - uint64(lo)
	nworkers := runtime.NumCPU()
	if nworkers < 1 {
		nworkers = 1
	}
	if total < uint64(nworkers) {
		nworkers = int(total)
	}
	workerClosures := make([]*VMClosure, nworkers)
	if len(cl.Upvalues) > 0 && chunkHasNoUpvalWrite(cl.Fn.Chunk.Code) {
		vals := make([]vmVal, len(cl.Upvalues))
		for i, uv := range cl.Upvalues {
			uv.mu.Lock()
			if uv.slot != nil {
				vals[i] = *uv.slot
			} else {
				vals[i] = uv.Closed
			}
			uv.mu.Unlock()
		}
		for w := 0; w < nworkers; w++ {
			uvs := make([]*VMUpvalue, len(vals))
			for i, v := range vals {
				uvs[i] = &VMUpvalue{Index: -1, Closed: v, immutable: true}
			}
			workerClosures[w] = &VMClosure{Fn: cl.Fn, Upvalues: uvs, definingFn: cl.definingFn}
		}
	} else {
		for w := 0; w < nworkers; w++ {
			workerClosures[w] = cl
		}
	}
	children := make([]*VM, nworkers)
	for w := 0; w < nworkers; w++ {
		children[w] = vm.newChildVM()
	}
	baseChunk := total / uint64(nworkers)
	rem := total % uint64(nworkers)
	minU64 := func(a, b uint64) uint64 {
		if a < b {
			return a
		}
		return b
	}
	var firstErr error
	var errMu sync.Mutex
	setErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}
	var wg sync.WaitGroup
	for w := 0; w < nworkers; w++ {
		startOff := baseChunk*uint64(w) + minU64(uint64(w), rem)
		endOff := baseChunk*uint64(w+1) + minU64(uint64(w+1), rem)
		subLo := int64(uint64(lo) + startOff)
		subHi := int64(uint64(lo) + endOff)
		wg.Add(1)
		go func(child *VM, wcl *VMClosure, sLo, sHi int64) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					switch e := r.(type) {
					case *VantaError:
						setErr(e)
					case CtlExit:
						setErr(&ExitError{Code: e.Code})
					case *ExitError:
						setErr(e)
					default:
						setErr(child.internalError(r))
					}
				}
			}()
			child.PushVal(VmObj(wcl))
			child.PushVal(vmInt(sLo))
			child.PushVal(vmInt(sHi))
			child.CallFrame(wcl, 2, nil, false)
			if _, err := child.RunUntil(0); err != nil {
				setErr(err)
			}
		}(children[w], workerClosures[w], subLo, subHi)
	}
	wg.Wait()
	if firstErr != nil {
		panic(firstErr)
	}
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
	noConc := !vm.program.HasConcurrency
	f := &vm.frames[len(vm.frames)-1]
	code := f.Closure.Fn.Chunk.Code
	consts := f.Closure.Fn.Chunk.constVals
	slots := f.Slots
	ip := f.IP
	sbInstr := 0 // sandbox limit checks every 8192 instructions (no-op without a sandbox)
	for {
		if fastOps[code[ip].Op] {
			var ran int
			ip, ran = vm.runFast(code, consts, slots, ip, 4096, noConc)
			sbInstr += ran
		}
		instr := code[ip]
		ip++
		sbInstr++
		if sbInstr >= 8192 {
			sbInstr = 0
			if err := vm.ctx.checkLimitsNow(); err != nil {
				panic(err)
			}
		}
		switch instr.Op {
		case OpConstant:
			vm.PushVal(consts[int(instr.Arg)])
		case OpNil:
			vm.PushVal(vmVal{})
		case OpTrue:
			vm.PushVal(vmBool(true))
		case OpFalse:
			vm.PushVal(vmBool(false))
		case OpPop:
			vm.stack = vm.stack[:len(vm.stack)-1]
		case OpDup:
			vm.PushVal(vm.stack[len(vm.stack)-1])
		case OpPick:
			vm.PushVal(vm.stack[len(vm.stack)-1-int(instr.Arg)])
		case OpSlide:
			n := int(instr.Arg)
			if n > 0 {
				top := vm.stack[len(vm.stack)-1]
				newLen := len(vm.stack) - n
				vm.stack[newLen-1] = top
				vm.stack = vm.stack[:newLen]
			}
		case OpGetLocal:
			vm.PushVal(vm.stack[slots+int(instr.Arg)])
		case OpSetLocal:
			storeScalar(&vm.stack[slots+int(instr.Arg)], vm.stack[len(vm.stack)-1])
		case OpSetLocalPop:
			storeScalar(&vm.stack[slots+int(instr.Arg)], vm.stack[len(vm.stack)-1])
			vm.stack = vm.stack[:len(vm.stack)-1]
		case OpGetGlobal:
			idx := int(instr.Arg)
			if noConc || (!vm.program.HasSpawn && idx < len(vm.program.MutableGlobals) && !vm.program.MutableGlobals[idx]) {
				vm.PushVal(vm.Globals[idx])
			} else {
				vm.PushVal(vm.getGlobalVal(idx))
			}
		case OpSetGlobal:
			idx := int(instr.Arg)
			v := vm.stack[len(vm.stack)-1]
			if noConc {
				vm.Globals[idx] = v
				vm.fastClosures[idx] = vmFastClosure(v)
			} else {
				vm.setGlobalVal(idx, v)
			}
		case OpDefineGlobal:
			idx := int(instr.Arg)
			v := vm.popVal()
			if noConc {
				vm.Globals[idx] = v
				vm.fastClosures[idx] = vmFastClosure(v)
			} else {
				vm.setGlobalVal(idx, v)
			}
		case OpGetUpvalue:
			uv := f.Closure.Upvalues[int(instr.Arg)]
			var uvVal vmVal
			if noConc || uv.immutable {
				if uv.slot != nil {
					uvVal = *uv.slot
				} else {
					uvVal = uv.Closed
				}
			} else {
				uv.mu.Lock()
				if uv.slot != nil {
					uvVal = *uv.slot
				} else {
					uvVal = uv.Closed
				}
				uv.mu.Unlock()
			}
			vm.PushVal(uvVal)
		case OpSetUpvalue:
			uv := f.Closure.Upvalues[int(instr.Arg)]
			v := vm.stack[len(vm.stack)-1]
			if noConc {
				if uv.slot != nil {
					*uv.slot = v
				} else {
					uv.Closed = v
				}
			} else {
				uv.mu.Lock()
				if uv.slot != nil {
					*uv.slot = v
				} else {
					uv.Closed = v
				}
				uv.mu.Unlock()
			}
		case OpCloseUpvalue:
			vm.closeUpvalues(slots + int(instr.Arg))
			vm.stack = vm.stack[:len(vm.stack)-1]
		case OpCloseKeep:
			vm.closeUpvalues(slots + int(instr.Arg))
		case OpJumpIfRet:
			v := vm.stack[len(vm.stack)-1]
			if v.tag == vtObj {
				if _, ok := v.obj.(*VReturnSignal); ok {
					ip += int(instr.Arg)
				}
			}
		case OpTruncStack:
			vm.closeUpvalues(slots + int(instr.Arg))
			vm.stack = vm.stack[:slots+int(instr.Arg)]
		case OpJumpIfBreakSig, OpJumpIfContSig:
			if isLoopSignal(vm.stack[len(vm.stack)-1], instr.Op == OpJumpIfBreakSig) {
				ip += int(instr.Arg)
			}
		case OpUnwrapRet:
			n := len(vm.stack) - 1
			v := vm.stack[n]
			if v.tag == vtObj {
				if sig, ok := v.obj.(*VReturnSignal); ok {
					vm.stack[n] = toVMVal(sig.Val)
				}
			}
		case OpSwap:
			n := len(vm.stack)
			vm.stack[n-1], vm.stack[n-2] = vm.stack[n-2], vm.stack[n-1]
		case OpEqual:
			n := len(vm.stack)
			b := vm.stack[n-1]
			a := vm.stack[n-2]
			vm.stack = vm.stack[:n-1]
			var eq bool
			switch {
			case a.tag == vTInt && b.tag == vTInt:
				eq = int64(a.num) == int64(b.num)
			case a.tag == vTBool && b.tag == vTBool:
				eq = a.num == b.num
			case a.tag == vTFloat && b.tag == vTFloat:
				eq = math.Float64frombits(a.num) == math.Float64frombits(b.num)
			case a.tag == vTInt && b.tag == vTFloat:
				eq = float64(int64(a.num)) == math.Float64frombits(b.num)
			case a.tag == vTFloat && b.tag == vTInt:
				eq = math.Float64frombits(a.num) == float64(int64(b.num))
			default:
				eq = valuesEqual(a.toValue(), b.toValue())
			}
			vm.stack[n-2] = vmBool(eq)
		case OpGreater, OpLess, OpGreaterEq, OpLessEq:
			n := len(vm.stack)
			b := vm.stack[n-1]
			a := vm.stack[n-2]
			vm.stack = vm.stack[:n-1]
			var res bool
			if a.tag == vTInt && b.tag == vTInt {
				ai, bi := int64(a.num), int64(b.num)
				switch instr.Op {
				case OpLess:
					res = ai < bi
				case OpGreater:
					res = ai > bi
				case OpLessEq:
					res = ai <= bi
				case OpGreaterEq:
					res = ai >= bi
				}
			} else if (a.tag == vTFloat || a.tag == vTInt) && (b.tag == vTFloat || b.tag == vTInt) {
				var af, bf float64
				if a.tag == vTFloat {
					af = math.Float64frombits(a.num)
				} else {
					af = float64(int64(a.num))
				}
				if b.tag == vTFloat {
					bf = math.Float64frombits(b.num)
				} else {
					bf = float64(int64(b.num))
				}
				switch instr.Op {
				case OpLess:
					res = af < bf
				case OpGreater:
					res = af > bf
				case OpLessEq:
					res = !(af > bf)
				case OpGreaterEq:
					res = !(af < bf)
				}
			} else {
				av, bv := a.toValue(), b.toValue()
				cmp, ok := compareVals(av, bv)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with %s", typeNameOf(av), typeNameOf(bv)))
				}
				switch instr.Op {
				case OpGreater:
					res = cmp > 0
				case OpLess:
					res = cmp < 0
				case OpGreaterEq:
					res = cmp >= 0
				case OpLessEq:
					res = cmp <= 0
				}
			}
			vm.stack[n-2] = vmBool(res)
		case OpAdd, OpSubtract, OpMultiply, OpDivide, OpModulo, OpPower:
			n := len(vm.stack)
			b := vm.stack[n-1]
			a := vm.stack[n-2]
			vm.stack = vm.stack[:n-1]
			if a.tag == vTInt && b.tag == vTInt {
				ai, bi := int64(a.num), int64(b.num)
				switch instr.Op {
				case OpAdd:
					r, ok := checkedAdd64(ai, bi)
					if !ok {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
					}
					vm.stack[n-2].num = uint64(r)
				case OpSubtract:
					r, ok := checkedSub64(ai, bi)
					if !ok {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
					}
					vm.stack[n-2].num = uint64(r)
				case OpMultiply:
					r, ok := checkedMul64(ai, bi)
					if !ok {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
					}
					vm.stack[n-2].num = uint64(r)
				case OpDivide:
					if bi == 0 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "division by zero"))
					}
					if ai == math.MinInt64 && bi == -1 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
					}
					vm.stack[n-2].num = uint64(ai / bi)
				case OpModulo:
					if bi == 0 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "modulo by zero"))
					}
					if ai == math.MinInt64 && bi == -1 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
					}
					vm.stack[n-2].num = uint64(ai % bi)
				case OpPower:
					if bi < 0 {
						vm.stack[n-2] = vmFloat(math.Pow(float64(ai), float64(bi)))
					} else {
						r, ok := checkedPow64(ai, bi)
						if !ok {
							f.IP = ip
							panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
						}
						vm.stack[n-2].num = uint64(r)
					}
				}
				break
			}
			if (a.tag == vTFloat || a.tag == vTInt) && (b.tag == vTFloat || b.tag == vTInt) {
				var af, bf float64
				if a.tag == vTFloat {
					af = math.Float64frombits(a.num)
				} else {
					af = float64(int64(a.num))
				}
				if b.tag == vTFloat {
					bf = math.Float64frombits(b.num)
				} else {
					bf = float64(int64(b.num))
				}
				var fr float64
				switch instr.Op {
				case OpAdd:
					fr = af + bf
				case OpSubtract:
					fr = af - bf
				case OpMultiply:
					fr = af * bf
				case OpDivide:
					fr = af / bf
				case OpModulo:
					fr = math.Mod(af, bf)
				case OpPower:
					fr = math.Pow(af, bf)
				}
				vm.stack[n-2] = vmFloat(fr)
				break
			}
			f.IP = ip
			vm.stack[n-2] = toVMVal(vm.binaryOp(instr.Op, a.toValue(), b.toValue(), vm.spanAtIP(f, ip)))
		case OpBinLL:
			a := vm.stack[slots+int(instr.Arg2)]
			b := vm.stack[slots+int(instr.Arg3)]
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.PushVal(r)
		case OpBinLK:
			a := vm.stack[slots+int(instr.Arg2)]
			b := consts[int(instr.Arg3)]
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.PushVal(r)
		case OpBinKL:
			a := consts[int(instr.Arg2)]
			b := vm.stack[slots+int(instr.Arg3)]
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.PushVal(r)
		case OpBinTL:
			a := vm.stack[len(vm.stack)-1]
			b := vm.stack[slots+int(instr.Arg2)]
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.stack[len(vm.stack)-1] = r
		case OpBinTK:
			a := vm.stack[len(vm.stack)-1]
			b := consts[int(instr.Arg2)]
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.stack[len(vm.stack)-1] = r
		case OpCmpJumpTL, OpCmpJumpTK:
			a := vm.stack[len(vm.stack)-1]
			var b vmVal
			if instr.Op == OpCmpJumpTL {
				b = vm.stack[slots+int(instr.Arg2)]
			} else {
				b = consts[int(instr.Arg2)]
			}
			r, ok := vmBinFast(Opcode(instr.Arg), a, b)
			if !ok {
				r = vm.vmBinSlow(Opcode(instr.Arg), a, b, f, ip)
			}
			vm.stack = vm.stack[:len(vm.stack)-1]
			if !vmTruthy(r) {
				ip += int(instr.Arg3)
			}
		case OpIterNextLocal:
			it := vm.stack[slots+int(instr.Arg)].obj.(*vmIterator)
			if it.list != nil && it.list.arena == nil && noConc {
				if it.idx < len(it.list.Elems) {
					v := it.list.Elems[it.idx]
					it.idx++
					vm.push(v)
				} else {
					ip += int(instr.Arg2)
				}
				break
			}
			f.IP = ip
			nv := it.next()
			if nv == nil {
				ip += int(instr.Arg2)
				break
			}
			vm.push(nv.(*VOption).Val)
		case OpLocalAddConst:
			cur := vm.stack[slots+int(instr.Arg)]
			delta := int64(instr.Arg2)
			if cur.tag == vTInt {
				r, ok := checkedAdd64(int64(cur.num), delta)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
				}
				vm.pushInt(r)
			} else if cur.tag == vTFloat {
				vm.pushFloat(math.Float64frombits(cur.num) + float64(delta))
			} else {
				f.IP = ip
				if instr.Arg3 != 0 {
					vm.push(vm.binaryOp(OpSubtract, cur.toValue(), -delta, vm.spanAtIP(f, ip)))
				} else {
					vm.push(vm.binaryOp(OpAdd, cur.toValue(), delta, vm.spanAtIP(f, ip)))
				}
			}
		case OpAddLocalConst:
			slot := int(instr.Arg)
			delta := int64(instr.Arg2)
			cur := vm.stack[slots+slot]
			var nextVal vmVal
			if cur.tag == vTInt {
				r, ok := checkedAdd64(int64(cur.num), delta)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
				}
				nextVal = vmInt(r)
			} else {
				f.IP = ip
				nextVal = toVMVal(vm.binaryOp(OpAdd, cur.toValue(), delta, vm.spanAtIP(f, ip)))
			}
			vm.stack[slots+slot] = nextVal
			if instr.Arg3 == 0 {
				vm.PushVal(nextVal)
			}
		case OpAddLocal:
			rhs := vm.popVal()
			slot := int(instr.Arg)
			cur := vm.stack[slots+slot]
			var nextVal vmVal
			if cur.tag == vTInt && rhs.tag == vTInt {
				r, ok := checkedAdd64(int64(cur.num), int64(rhs.num))
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
				}
				nextVal = vmInt(r)
			} else if cur.tag == vTFloat && rhs.tag == vTFloat {
				nextVal = vmFloat(math.Float64frombits(cur.num) + math.Float64frombits(rhs.num))
			} else {
				f.IP = ip
				nextVal = toVMVal(vm.binaryOp(OpAdd, cur.toValue(), rhs.toValue(), vm.spanAtIP(f, ip)))
			}
			vm.stack[slots+slot] = nextVal
			if instr.Arg2 == 0 {
				vm.PushVal(nextVal)
			}
		case OpBitAnd, OpBitOr, OpBitXor, OpShl, OpShr:
			n := len(vm.stack)
			b := vm.stack[n-1]
			a := vm.stack[n-2]
			vm.stack = vm.stack[:n-1]
			if a.tag == vTInt && b.tag == vTInt {
				ai, bi := int64(a.num), int64(b.num)
				switch instr.Op {
				case OpBitAnd:
					vm.stack[n-2].num = uint64(ai & bi)
				case OpBitOr:
					vm.stack[n-2].num = uint64(ai | bi)
				case OpBitXor:
					vm.stack[n-2].num = uint64(ai ^ bi)
				case OpShl:
					if bi < 0 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "negative shift count"))
					}
					if bi >= 64 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "shift count out of range"))
					}
					vm.stack[n-2].num = uint64(ai << uint(bi))
				case OpShr:
					if bi < 0 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "negative shift count"))
					}
					if bi >= 64 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "shift count out of range"))
					}
					vm.stack[n-2].num = uint64(ai >> uint(bi))
				}
				break
			}
			f.IP = ip
			opStr := map[Opcode]string{OpBitAnd: "&", OpBitOr: "|", OpBitXor: "^", OpShl: "<<", OpShr: ">>"}[instr.Op]
			vm.stack[n-2] = toVMVal(must(bitBinary(opStr, a.toValue(), b.toValue(), vm.spanAtIP(f, ip))))
		case OpBitNot:
			n := len(vm.stack) - 1
			v := vm.stack[n]
			if v.tag == vTInt {
				vm.stack[n].num = uint64(^int64(v.num))
			} else {
				f.IP = ip
				vm.stack[n] = toVMVal(must(bitNot(v.toValue(), vm.spanAtIP(f, ip))))
			}
		case OpMakeLocalRef:
			slot := int(instr.Arg >> 1)
			isMut := (instr.Arg & 1) == 1
			absSlot := slots + slot
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value { return vm.stack[absSlot].toValue() },
				Set: func(nv Value) { vm.stack[absSlot] = toVMVal(nv) },
			}))
		case OpMakeUpvalRef:
			idx := int(instr.Arg >> 1)
			isMut := (instr.Arg & 1) == 1
			uv := f.Closure.Upvalues[idx]
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value {
					uv.mu.Lock()
					defer uv.mu.Unlock()
					if uv.slot != nil {
						return uv.slot.toValue()
					}
					return uv.Closed.toValue()
				},
				Set: func(nv Value) {
					v := toVMVal(nv)
					uv.mu.Lock()
					if uv.slot != nil {
						*uv.slot = v
					} else {
						uv.Closed = v
					}
					uv.mu.Unlock()
				},
			}))
		case OpMakeGlobalRef:
			gidx := int(instr.Arg >> 1)
			isMut := (instr.Arg & 1) == 1
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value { return vm.GetGlobal(gidx) },
				Set: func(nv Value) { vm.setGlobal(gidx, nv) },
			}))
		case OpMakeIndexRef:
			isMut := (instr.Arg & 1) == 1
			idx := vm.pop()
			obj := vm.pop()
			f.IP = ip
			if r := ElemRef(obj, idx, isMut, vm.spanAtIP(f, ip)); r != nil {
				vm.PushVal(VmObj(r))
				break
			}
			cell := indexValue(obj, idx, vm.spanAtIP(f, ip))
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value { return cell },
				Set: func(nv Value) { cell = nv },
			}))
		case OpMatchFail:
			scrut := vm.pop()
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "match is non-exhaustive: no pattern matched %s", VantaStr(scrut)))
		case OpMakeFieldRef:
			isMut := (instr.Arg & 1) == 1
			fname := consts[int(instr.Arg>>1)].obj.(string)
			obj := vm.pop()
			f.IP = ip
			span := vm.spanAtIP(f, ip)
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value {
					o := UnwrapRef(obj)
					if st, ok := o.(*VStruct); ok {
						if idx, ok := st.Type.FieldIdx[fname]; ok {
							return st.Fields[idx]
						}
					}
					panic(RtErr(span, "%s has no field '%s'", typeNameOf(o), fname))
				},
				Set: func(nv Value) { setFieldValue(obj, fname, nv, span) },
			}))
		case OpMakeCellRef:
			isMut := (instr.Arg & 1) == 1
			cell := vm.pop()
			vm.PushVal(VmObj(&VRef{
				Mut: isMut,
				Get: func() Value { return cell },
				Set: func(nv Value) { cell = nv },
			}))
		case OpDeref:
			v := vm.popVal()
			if v.tag == vtObj {
				if ref, ok := v.obj.(*VRef); ok {
					vm.push(ref.Get())
					break
				}
			}
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "cannot dereference %s", typeNameOf(v.toValue())))
		case OpStoreRef:
			val := vm.popVal()
			rv := vm.popVal()
			var ref *VRef
			if rv.tag == vtObj {
				ref, _ = rv.obj.(*VRef)
			}
			if ref == nil {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "cannot dereference %s", typeNameOf(rv.toValue())))
			}
			if !ref.Mut {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "cannot assign through immutable reference"))
			}
			ref.Set(val.toValue())
			vm.PushVal(val)
		case OpNot:
			n := len(vm.stack) - 1
			vm.stack[n] = vmBool(!vmTruthy(vm.stack[n]))
		case OpNegate:
			n := len(vm.stack) - 1
			v := vm.stack[n]
			switch v.tag {
			case vTInt:
				iv := int64(v.num)
				if iv == math.MinInt64 {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
				}
				vm.stack[n].num = uint64(-iv)
			case vTFloat:
				vm.stack[n] = vmFloat(-math.Float64frombits(v.num))
			default:
				ov := v.toValue()
				switch nv := ov.(type) {
				case *VBigInt:
					vm.stack[n] = VmObj(&VBigInt{I: new(big.Int).Neg(nv.I)})
				case *VDecimal:
					vm.stack[n] = VmObj(&VDecimal{R: new(big.Rat).Neg(nv.R)})
				default:
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot negate %s", typeNameOf(ov)))
				}
			}
		case OpToBool:
			n := len(vm.stack) - 1
			vm.stack[n] = vmBool(vmTruthy(vm.stack[n]))
		case OpJump:
			ip += int(instr.Arg)
		case OpJumpIfFalse:
			v := vm.popVal()
			if !vmTruthy(v) {
				ip += int(instr.Arg)
			}
		case OpJumpIfTrue:
			v := vm.popVal()
			if vmTruthy(v) {
				ip += int(instr.Arg)
			}
		case OpJumpIfLocalGeConst:
			lv := vm.stack[slots+int(instr.Arg)]
			rhs := int64(instr.Arg2)
			if lv.tag == vTInt {
				if int64(lv.num) >= rhs {
					ip += int(instr.Arg3)
				}
			} else if lv.tag == vTFloat {
				if !(math.Float64frombits(lv.num) < float64(rhs)) {
					ip += int(instr.Arg3)
				}
			} else {
				av := lv.toValue()
				cmp, ok := compareVals(av, rhs)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with int", typeNameOf(av)))
				}
				if cmp >= 0 {
					ip += int(instr.Arg3)
				}
			}
		case OpJumpIfLocalGtConst:
			lv := vm.stack[slots+int(instr.Arg)]
			rhs := int64(instr.Arg2)
			if lv.tag == vTInt {
				if int64(lv.num) > rhs {
					ip += int(instr.Arg3)
				}
			} else if lv.tag == vTFloat {
				if math.Float64frombits(lv.num) > float64(rhs) {
					ip += int(instr.Arg3)
				}
			} else {
				av := lv.toValue()
				cmp, ok := compareVals(av, rhs)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with int", typeNameOf(av)))
				}
				if cmp > 0 {
					ip += int(instr.Arg3)
				}
			}
		case OpJumpIfLocalGeLocal:
			lv := vm.stack[slots+int(instr.Arg)]
			rv := vm.stack[slots+int(instr.Arg2)]
			if lv.tag == vTInt && rv.tag == vTInt {
				if int64(lv.num) >= int64(rv.num) {
					ip += int(instr.Arg3)
				}
			} else if (lv.tag == vTFloat || lv.tag == vTInt) && (rv.tag == vTFloat || rv.tag == vTInt) {
				var af, bf float64
				if lv.tag == vTFloat {
					af = math.Float64frombits(lv.num)
				} else {
					af = float64(int64(lv.num))
				}
				if rv.tag == vTFloat {
					bf = math.Float64frombits(rv.num)
				} else {
					bf = float64(int64(rv.num))
				}
				if !(af < bf) {
					ip += int(instr.Arg3)
				}
			} else {
				av, bv := lv.toValue(), rv.toValue()
				cmp, ok := compareVals(av, bv)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with %s", typeNameOf(av), typeNameOf(bv)))
				}
				if cmp >= 0 {
					ip += int(instr.Arg3)
				}
			}
		case OpJumpIfLocalGtLocal:
			lv := vm.stack[slots+int(instr.Arg)]
			rv := vm.stack[slots+int(instr.Arg2)]
			if lv.tag == vTInt && rv.tag == vTInt {
				if int64(lv.num) > int64(rv.num) {
					ip += int(instr.Arg3)
				}
			} else if (lv.tag == vTFloat || lv.tag == vTInt) && (rv.tag == vTFloat || rv.tag == vTInt) {
				var af, bf float64
				if lv.tag == vTFloat {
					af = math.Float64frombits(lv.num)
				} else {
					af = float64(int64(lv.num))
				}
				if rv.tag == vTFloat {
					bf = math.Float64frombits(rv.num)
				} else {
					bf = float64(int64(rv.num))
				}
				if af > bf {
					ip += int(instr.Arg3)
				}
			} else {
				av, bv := lv.toValue(), rv.toValue()
				cmp, ok := compareVals(av, bv)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "cannot compare %s with %s", typeNameOf(av), typeNameOf(bv)))
				}
				if cmp > 0 {
					ip += int(instr.Arg3)
				}
			}
		case OpLoop:
			ip -= int(instr.Arg)
		case OpForRangeInit:
			loV := vm.stack[slots+int(instr.Arg)]
			hiV := vm.stack[slots+int(instr.Arg2)]
			if loV.tag != vTInt || hiV.tag != vTInt {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "range bounds must be int"))
			}
			if int64(loV.num) >= int64(hiV.num) {
				ip += int(instr.Arg3)
			}
		case OpForRangeInitIncl:
			loV := vm.stack[slots+int(instr.Arg)]
			hiV := vm.stack[slots+int(instr.Arg2)]
			if loV.tag != vTInt || hiV.tag != vTInt {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "range bounds must be int"))
			}
			if int64(loV.num) > int64(hiV.num) {
				ip += int(instr.Arg3)
			}
		case OpForRangeStep:
			curV := vm.stack[slots+int(instr.Arg)]
			hiV := vm.stack[slots+int(instr.Arg2)]
			if curV.tag == vTInt && hiV.tag == vTInt {
				cur := int64(curV.num)
				hi := int64(hiV.num)
				if cur < hi && cur+1 < hi {
					vm.stack[slots+int(instr.Arg)].num = uint64(cur + 1)
					ip -= int(instr.Arg3)
				}
			}
		case OpForRangeStepIncl:
			curV := vm.stack[slots+int(instr.Arg)]
			hiV := vm.stack[slots+int(instr.Arg2)]
			if curV.tag == vTInt && hiV.tag == vTInt {
				cur := int64(curV.num)
				hi := int64(hiV.num)
				if cur < hi {
					vm.stack[slots+int(instr.Arg)].num = uint64(cur + 1)
					ip -= int(instr.Arg3)
				}
			}
		case OpParFor:
			clVal := vm.popVal()
			hiVal := vm.popVal()
			loVal := vm.popVal()
			var cl *VMClosure
			if clVal.tag == vtObj {
				cl, _ = clVal.obj.(*VMClosure)
			}
			if cl == nil {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "internal error: par for worker is not closure"))
			}
			if loVal.tag != vTInt || hiVal.tag != vTInt {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "range bounds must be int"))
			}
			f.IP = ip
			vm.execParFor(cl, int64(loVal.num), int64(hiVal.num), instr.Arg != 0, vm.spanAtIP(f, ip))
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpCallGlobal:
			gidx := int(instr.Arg)
			argc := int(instr.Arg2)
			if noConc || (!vm.program.HasSpawn && gidx < len(vm.program.MutableGlobals) && !vm.program.MutableGlobals[gidx]) {
				if cl := vm.fastClosures[gidx]; cl != nil && cl.Fn.NumParams == argc {
					if len(vm.frames) >= 1<<20 {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "stack overflow (call depth exceeded)"))
					}
					n := len(vm.stack)
					base := n - argc
					if n < cap(vm.stack) {
						vm.stack = vm.stack[:n+1]
					} else {
						vm.growAndPushVal(vmVal{})
					}
					switch argc {
					case 0:
					case 1:
						storeScalar(&vm.stack[base+1], vm.stack[base])
					case 2:
						storeScalar(&vm.stack[base+2], vm.stack[base+1])
						storeScalar(&vm.stack[base+1], vm.stack[base])
					default:
						copy(vm.stack[base+1:n+1], vm.stack[base:n])
					}
					if vm.stack[base].tag == vtObj {
						vm.stack[base] = vmVal{}
					}
					f.IP = ip
					fn := len(vm.frames)
					if fn < cap(vm.frames) {
						vm.frames = vm.frames[:fn+1]
						nf := &vm.frames[fn]
						nf.Closure = cl
						nf.IP = 0
						nf.Slots = base
						nf.Defers = nil
						nf.HasSelf = false
					} else {
						vm.frames = append(vm.frames, callFrame{Closure: cl, IP: 0, Slots: base})
					}
					f = &vm.frames[fn]
					code = cl.Fn.Chunk.Code
					consts = cl.Fn.Chunk.constVals
					slots = base
					ip = 0
					break
				}
				if argc == 1 {
					gv := vm.Globals[gidx]
					if gv.tag == vtObj {
						if b, ok := gv.obj.(*VBuiltin); ok {
							if vm.fastBuiltin1(b, &vm.stack[len(vm.stack)-1], vm.stack[len(vm.stack)-1], f, ip, noConc) {
								break
							}
						}
					}
				}
			}
			callee := vm.getGlobalVal(gidx)
			vm.insertAt(len(vm.stack)-argc, callee)
			f.IP = ip
			vm.doCall(argc, vm.spanAtIP(f, ip))
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpCall:
			argc := int(instr.Arg)
			calleeIdx := len(vm.stack) - argc - 1
			callee := vm.stack[calleeIdx]
			if callee.tag == vtObj {
				if c, ok := callee.obj.(*VMClosure); ok {
					if !c.Fn.IsGenerator && !c.Fn.Memo && !c.Fn.ExternNoBody && argc == c.Fn.NumParams {
						if len(vm.frames) >= 1<<20 {
							f.IP = ip
							panic(RtErr(vm.spanAtIP(f, ip), "stack overflow (call depth exceeded)"))
						}
						f.IP = ip
						fn := len(vm.frames)
						if fn < cap(vm.frames) {
							vm.frames = vm.frames[:fn+1]
							nf := &vm.frames[fn]
							nf.Closure = c
							nf.IP = 0
							nf.Slots = calleeIdx
							nf.Defers = nil
							nf.HasSelf = false
						} else {
							vm.frames = append(vm.frames, callFrame{Closure: c, IP: 0, Slots: calleeIdx})
						}
						f = &vm.frames[fn]
						code = c.Fn.Chunk.Code
						consts = c.Fn.Chunk.constVals
						slots = calleeIdx
						ip = 0
						break
					}
				} else if b, ok := callee.obj.(*VBuiltin); ok && argc == 1 {
					if vm.fastBuiltin1(b, &vm.stack[calleeIdx], vm.stack[calleeIdx+1], f, ip, noConc) {
						vm.stack = vm.stack[:calleeIdx+1]
						break
					}
				}
			}
			f.IP = ip
			callSpan := vm.spanAtIP(f, ip)
			var argVals []Value
			if argc > 0 {
				argVals = make([]Value, argc)
				for i := 0; i < argc; i++ {
					argVals[i] = vm.stack[calleeIdx+1+i].toValue()
				}
			}
			vm.doCall(argc, callSpan)
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
			for _, av := range argVals {
				if sv, ok := av.(*VStruct); ok && vm.maybeDropTemp(sv, callSpan) {
					f = &vm.frames[len(vm.frames)-1]
					code = f.Closure.Fn.Chunk.Code
					consts = f.Closure.Fn.Chunk.constVals
					slots = f.Slots
					ip = f.IP
				}
			}
		case OpCallMethod:
			name := consts[int(instr.Arg>>16)].obj.(string)
			argc := int(instr.Arg & 0xffff)
			recvIdx := len(vm.stack) - argc - 1
			recvV := vm.stack[recvIdx]
			if recvV.tag == vtObj {
				if lst, ok := recvV.obj.(*VList); ok && noConc && lst.arena == nil {
					if argc == 1 && (name == "push" || name == "append") {
						lst.Elems = append(lst.Elems, vm.stack[recvIdx+1].toValue())
						vm.stack = vm.stack[:recvIdx+1]
						break
					}
					if argc == 0 && name == "len" {
						vm.stack[recvIdx] = vmInt(int64(len(lst.Elems)))
						break
					}
				} else if arr, ok := recvV.obj.(*VArray); ok && arr.arena == nil {
					if argc == 0 && name == "len" {
						vm.stack[recvIdx] = vmInt(int64(arr.Len()))
						break
					}
					if argc == 1 && name == "push" && arr.Fixed == 0 {
						argV := vm.stack[recvIdx+1]
						if arr.Kind == "i64" && argV.tag == vTInt {
							arr.I = append(arr.I, int64(argV.num))
							vm.stack = vm.stack[:recvIdx+1]
							break
						}
						if arr.Kind == "f64" {
							if argV.tag == vTFloat {
								arr.F = append(arr.F, math.Float64frombits(argV.num))
								vm.stack = vm.stack[:recvIdx+1]
								break
							}
							if argV.tag == vTInt {
								arr.F = append(arr.F, float64(int64(argV.num)))
								vm.stack = vm.stack[:recvIdx+1]
								break
							}
						}
						if arr.Kind == "u8" && argV.tag == vTInt {
							arr.I = append(arr.I, wrapIntBits(int64(argV.num), 8, true))
							vm.stack = vm.stack[:recvIdx+1]
							break
						}
					}
				}
			}
			f.IP = ip
			vm.doCallMethod(name, argc, vm.spanAtIP(f, ip))
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpCallOptMethod:
			name := consts[int(instr.Arg>>16)].obj.(string)
			argc := int(instr.Arg & 0xffff)
			recvIdx := len(vm.stack) - argc - 1
			recv := UnwrapRef(vm.stack[recvIdx].toValue())
			args := vm.popArgs(recvIdx, argc)
			f.IP = ip
			res, oerr := CallOptionMethod(recv, name, args, vm.ctx)
			if oerr != nil {
				if ve, ok := oerr.(*VantaError); ok && ve.Span.Line == 0 {
					ve.Span = vm.spanAtIP(f, ip)
				}
				panic(oerr)
			}
			vm.push(res)
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpDynCheck:
			want := consts[int(instr.Arg)].obj.(*VType)
			n := len(vm.stack) - 1
			cv, derr := dynConvert(vm.stack[n].toValue(), want)
			if derr != nil {
				f.IP = ip
				if ve, ok := derr.(*VantaError); ok && ve.Span.Line == 0 {
					ve.Span = vm.spanAtIP(f, ip)
				}
				panic(derr)
			}
			vm.stack[n] = toVMVal(cv)
		case OpCallStructNames:
			names := consts[int(instr.Arg)].obj.([]string)
			f.IP = ip
			vm.doCallStructNames(names, vm.spanAtIP(f, ip))
		case OpClosure:
			proto := consts[int(instr.Arg)].obj.(*VMFunction)
			cl := &VMClosure{Fn: proto, Upvalues: make([]*VMUpvalue, proto.UpvalCnt), definingFn: f.Closure.Fn}
			vm.PushVal(VmObj(cl))
			for i := 0; i < proto.UpvalCnt; i++ {
				desc := code[ip]
				ip++
				if desc.Op == OpUpvalLocal {
					cl.Upvalues[i] = vm.captureUpvalue(slots + int(desc.Arg))
				} else {
					cl.Upvalues[i] = f.Closure.Upvalues[int(desc.Arg)]
				}
			}
		case OpSpawn:
			cv := vm.popVal()
			var cl *VMClosure
			if cv.tag == vtObj {
				cl, _ = cv.obj.(*VMClosure)
			}
			if cl == nil {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "internal error: spawn of non-function"))
			}
			fiber := &VFiber{done: make(chan struct{})}
			child := vm.newChildVM()
			go func() {
				defer close(fiber.done)
				defer func() {
					switch r := recover().(type) {
					case CtlExit:
						fiber.err = &ExitError{Code: r.Code}
					case *ExitError:
						fiber.err = r
					case nil:
					default:
						if fiber.err == nil {
							fiber.err = fmt.Errorf("%v", r)
						}
					}
				}()
				child.PushVal(VmObj(cl))
				child.CallFrame(cl, 0, nil, false)
				res, err := child.RunUntil(0)
				if err != nil {
					fiber.err = err
				} else {
					fiber.result = res
				}
			}()
			vm.PushVal(VmObj(fiber))
		case OpMakeIter:
			coll := vm.pop()
			f.IP = ip
			vm.PushVal(VmObj(makeVMIterator(coll, vm.spanAtIP(f, ip))))
		case OpIterNext:
			it := vm.popVal().obj.(*vmIterator)
			f.IP = ip
			vm.push(it.next())
		case OpYield:
			v := vm.pop()
			if vm.gen == nil {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "'yield' outside a generator function"))
			}
			f.IP = ip
			vm.gen.yield(v)
		case OpClone:
			top := &vm.stack[len(vm.stack)-1]
			if top.tag == vtObj {
				if arr, ok := top.obj.(*VArray); ok && arr.Fixed > 0 {
					top.obj = arr.Clone()
				}
			}
		case OpToFixedArray:
			v := vm.pop()
			kindStr := []string{"i64", "f64", "u8"}[int(instr.Arg)&3]
			n := int(instr.Arg >> 2)
			f.IP = ip
			arr, err := toFixedArrayValue(v, kindStr, n, vm.spanAtIP(f, ip))
			if err != nil {
				panic(err)
			}
			vm.PushVal(VmObj(arr))
		case OpDropPop:
			v := vm.popVal()
			if v.tag == vtObj {
				if sv, ok := v.obj.(*VStruct); ok {
					if proto := vm.program.Methods[sv.Type.Name]["drop"]; proto != nil {
						vm.droppedMu.Lock()
						if vm.dropped == nil {
							vm.dropped = map[*VStruct]bool{}
						}
						already := vm.dropped[sv]
						vm.droppedMu.Unlock()
						if !already && !vm.vmReachable(sv, nil, len(vm.frames), -1) {
							vm.droppedMu.Lock()
							vm.dropped[sv] = true
							vm.droppedMu.Unlock()
							f.IP = ip
							bound := &VBoundMethod{Recv: sv, Name: "drop", VMFn: proto}
							if _, err := vm.CallValue(bound, nil, vm.spanAtIP(f, ip)); err != nil {
								panic(err)
							}
							f = &vm.frames[len(vm.frames)-1]
							code = f.Closure.Fn.Chunk.Code
							consts = f.Closure.Fn.Chunk.constVals
							slots = f.Slots
							ip = f.IP
						}
					}
				}
			}
		case OpDeferPush:
			argc := int(instr.Arg)
			calleeIdx := len(vm.stack) - argc - 1
			args := make([]Value, argc)
			for i := 0; i < argc; i++ {
				args[i] = vm.stack[calleeIdx+1+i].toValue()
			}
			entry := deferEntry{callee: vm.stack[calleeIdx].toValue(), args: args}
			vm.stack = vm.stack[:calleeIdx]
			f.Defers = append(f.Defers, entry)
		case OpReturnLocal:
			res := vm.stack[slots+int(instr.Arg)]
			if len(f.Defers) == 0 && !vm.hasDrops && (vm.openUpvalues == nil || vm.openUpvalues.Index < slots) && len(vm.frames)-1 > stopFrames {
				vm.frames = vm.frames[:len(vm.frames)-1]
				vm.stack = vm.stack[:slots+1]
				storeScalar(&vm.stack[slots], res)
				f = &vm.frames[len(vm.frames)-1]
				code = f.Closure.Fn.Chunk.Code
				consts = f.Closure.Fn.Chunk.constVals
				slots = f.Slots
				ip = f.IP
				break
			}
			vm.PushVal(res)
			f.IP = ip
			r2, comp2 := vm.doReturnSequence(stopFrames, vm.spanAtIP(f, ip))
			if comp2 {
				return r2, nil, true
			}
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpReturn:
			if len(f.Defers) == 0 && !vm.hasDrops && (vm.openUpvalues == nil || vm.openUpvalues.Index < slots) && len(vm.frames)-1 > stopFrames {
				res := vm.stack[len(vm.stack)-1]
				vm.frames = vm.frames[:len(vm.frames)-1]
				vm.stack = vm.stack[:slots+1]
				storeScalar(&vm.stack[slots], res)
				f = &vm.frames[len(vm.frames)-1]
				code = f.Closure.Fn.Chunk.Code
				consts = f.Closure.Fn.Chunk.constVals
				slots = f.Slots
				ip = f.IP
				break
			}
			f.IP = ip
			r2, comp2 := vm.doReturnSequence(stopFrames, vm.spanAtIP(f, ip))
			if comp2 {
				return r2, nil, true
			}
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpTailCall:
			f.IP = ip
			if len(f.Defers) > 0 {
				vm.doCall(int(instr.Arg), vm.spanAtIP(f, ip))
				f = &vm.frames[len(vm.frames)-1]
				code = f.Closure.Fn.Chunk.Code
				consts = f.Closure.Fn.Chunk.constVals
				slots = f.Slots
				ip = f.IP
				break
			}
			r2, comp2 := vm.doTailCall(int(instr.Arg), stopFrames, vm.spanAtIP(f, ip))
			if comp2 {
				return r2, nil, true
			}
			f = &vm.frames[len(vm.frames)-1]
			code = f.Closure.Fn.Chunk.Code
			consts = f.Closure.Fn.Chunk.constVals
			slots = f.Slots
			ip = f.IP
		case OpBuildList:
			n := int(instr.Arg)
			l := &VList{}
			if n > 0 {
				base := len(vm.stack) - n
				l.Elems = make([]Value, n)
				for i := 0; i < n; i++ {
					l.Elems[i] = vm.stack[base+i].toValue()
				}
				vm.stack = vm.stack[:base]
			}
			vm.PushVal(VmObj(l))
		case OpBuildTuple:
			n := int(instr.Arg)
			t := &VTuple{}
			if n > 0 {
				base := len(vm.stack) - n
				t.Elems = make([]Value, n)
				for i := 0; i < n; i++ {
					t.Elems[i] = vm.stack[base+i].toValue()
				}
				vm.stack = vm.stack[:base]
			}
			vm.PushVal(VmObj(t))
		case OpTupleElem:
			obj := vm.popVal().toValue()
			idx := int(instr.Arg)
			switch tv := obj.(type) {
			case *VTuple:
				if idx < 0 || idx >= len(tv.Elems) {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "tuple index %d out of range", idx))
				}
				vm.push(tv.Elems[idx])
			case *VList:
				v, _, ok := tv.GetNonNeg(idx)
				if !ok {
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "destructuring index %d out of range", idx))
				}
				vm.push(v)
			default:
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "cannot destructure %s", typeNameOf(obj)))
			}
		case OpJumpIfNotTuple:
			top := vm.stack[len(vm.stack)-1]
			if top.tag != vtObj {
				ip += int(instr.Arg)
			} else if _, ok := top.obj.(*VTuple); !ok {
				ip += int(instr.Arg)
			}
		case OpTryProp:
			v := OptNorm(vm.popVal().toValue())
			if instr.Arg == 1 && v != nil {
				// `?` on an option: a present option is the value it holds
				vm.push(v)
				break
			}
			switch tv := v.(type) {
			case *VResult:
				if tv.Ok {
					vm.push(tv.Val)
				} else {
					vm.PushVal(VmObj(tv))
					f.IP = ip
					r2, comp2 := vm.doReturnSequence(stopFrames, vm.spanAtIP(f, ip))
					if comp2 {
						return r2, nil, true
					}
					f = &vm.frames[len(vm.frames)-1]
					code = f.Closure.Fn.Chunk.Code
					consts = f.Closure.Fn.Chunk.constVals
					slots = f.Slots
					ip = f.IP
				}
			case *VOption:
				if tv.Some {
					vm.push(tv.Val)
				} else {
					vm.PushVal(vmVal{})
					f.IP = ip
					r2, comp2 := vm.doReturnSequence(stopFrames, vm.spanAtIP(f, ip))
					if comp2 {
						return r2, nil, true
					}
					f = &vm.frames[len(vm.frames)-1]
					code = f.Closure.Fn.Chunk.Code
					consts = f.Closure.Fn.Chunk.constVals
					slots = f.Slots
					ip = f.IP
				}
			case nil:
				vm.PushVal(vmVal{})
				f.IP = ip
				r2, comp2 := vm.doReturnSequence(stopFrames, vm.spanAtIP(f, ip))
				if comp2 {
					return r2, nil, true
				}
				f = &vm.frames[len(vm.frames)-1]
				code = f.Closure.Fn.Chunk.Code
				consts = f.Closure.Fn.Chunk.constVals
				slots = f.Slots
				ip = f.IP
			default:
				// a present option is the value it holds
				vm.push(v)
			}
		case OpBuildMap:
			n := int(instr.Arg)
			d := newDict()
			if n > 0 {
				base := len(vm.stack) - 2*n
				for i := 0; i < n; i++ {
					kv := vm.stack[base+2*i].toValue()
					vv := vm.stack[base+2*i+1].toValue()
					hk, ok := hashKey(kv)
					if !ok {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "unhashable dict key type %s", typeNameOf(kv)))
					}
					d.M[hk] = vv
				}
				vm.stack = vm.stack[:base]
			}
			vm.PushVal(VmObj(d))
		case OpIndex:
			n := len(vm.stack)
			idxV := vm.stack[n-1]
			objV := vm.stack[n-2]
			if objV.tag == vtObj && idxV.tag == vTInt {
				if arr, ok := objV.obj.(*VArray); ok {
					if arr.arena != nil && arr.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					i := int64(idxV.num)
					al := int64(arr.Len())
					if i < 0 {
						i += al
					}
					if i < 0 || i >= al {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "array index out of range (len %d)", al))
					}
					vm.stack = vm.stack[:n-1]
					if arr.Kind == "f64" {
						vm.stack[n-2] = vmFloat(arr.F[i])
					} else {
						vm.stack[n-2] = vmInt(arr.I[i])
					}
					break
				}
				if lst, ok := objV.obj.(*VList); ok && noConc && lst.arena == nil {
					i := int64(idxV.num)
					nl := int64(len(lst.Elems))
					if i < 0 {
						i += nl
					}
					if i < 0 || i >= nl {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "list index out of range (len %d)", nl))
					}
					vm.stack = vm.stack[:n-1]
					vm.stack[n-2] = toVMVal(lst.Elems[i])
					break
				}
			}
			if objV.tag == vtObj && noConc {
				// map[k] with a scalar key: one hash lookup, none when missing
				if d, ok := objV.obj.(*VDict); ok && d.arena == nil && (idxV.tag != vtObj || isStringVal(idxV.obj)) {
					v, found := d.M[idxV.toValue()]
					vm.stack = vm.stack[:n-1]
					if found {
						vm.stack[n-2] = toVMVal(v)
					} else {
						vm.stack[n-2] = vmVal{}
					}
					break
				}
			}
			vm.stack = vm.stack[:n-2]
			f.IP = ip
			vm.push(indexValue(objV.toValue(), idxV.toValue(), vm.spanAtIP(f, ip)))
		case OpSetIndex:
			n := len(vm.stack)
			valV := vm.stack[n-1]
			idxV := vm.stack[n-2]
			objV := vm.stack[n-3]
			if objV.tag == vtObj && idxV.tag == vTInt {
				if arr, ok := objV.obj.(*VArray); ok {
					if arr.arena != nil && arr.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					i := int64(idxV.num)
					al := int64(arr.Len())
					if i < 0 {
						i += al
					}
					if i < 0 || i >= al {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "array index out of range (len %d)", al))
					}
					if arr.Kind == "f64" {
						if valV.tag == vTFloat {
							arr.F[i] = math.Float64frombits(valV.num)
							vm.stack = vm.stack[:n-2]
							vm.stack[n-3] = valV
							break
						}
						if valV.tag == vTInt {
							arr.F[i] = float64(int64(valV.num))
							vm.stack = vm.stack[:n-2]
							vm.stack[n-3] = valV
							break
						}
					} else if valV.tag == vTInt {
						iv := int64(valV.num)
						if arr.Kind == "u8" {
							iv = wrapIntBits(iv, 8, true)
						}
						arr.I[i] = iv
						vm.stack = vm.stack[:n-2]
						vm.stack[n-3] = valV
						break
					}
				} else if lst, ok := objV.obj.(*VList); ok && noConc && lst.arena == nil {
					i := int64(idxV.num)
					nl := int64(len(lst.Elems))
					if i < 0 {
						i += nl
					}
					if i < 0 || i >= nl {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "list index out of range (len %d)", nl))
					}
					lst.Elems[i] = valV.toValue()
					vm.stack = vm.stack[:n-2]
					vm.stack[n-3] = valV
					break
				}
			}
			if objV.tag == vtObj && noConc {
				if d, ok := objV.obj.(*VDict); ok && d.arena == nil && (idxV.tag != vtObj || isStringVal(idxV.obj)) {
					d.M[idxV.toValue()] = valV.toValue()
					vm.stack = vm.stack[:n-2]
					vm.stack[n-3] = valV
					break
				}
			}
			vm.stack = vm.stack[:n-3]
			f.IP = ip
			setIndexValue(objV.toValue(), idxV.toValue(), valV.toValue(), vm.spanAtIP(f, ip))
			vm.PushVal(valV)
		case OpGetField:
			name := consts[int(instr.Arg)].obj.(string)
			obj := vm.pop()
			f.IP = ip
			vm.push(vm.getField(obj, name, vm.spanAtIP(f, ip)))
		case OpSetField:
			name := consts[int(instr.Arg)].obj.(string)
			val := vm.pop()
			obj := vm.pop()
			f.IP = ip
			setFieldValue(obj, name, val, vm.spanAtIP(f, ip))
			vm.push(val)
		case OpGetFieldIdx:
			objV := vm.popVal()
			var sv *VStruct
			if objV.tag == vtObj {
				sv, _ = objV.obj.(*VStruct)
			}
			if sv == nil {
				ov := objV.toValue()
				f.IP = ip
				checkArenaOf(ov, vm.spanAtIP(f, ip))
				panic(RtErr(vm.spanAtIP(f, ip), "field access on non-struct %s", typeNameOf(ov)))
			}
			if sv.arena != nil && sv.arena.Freed {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
			}
			idx := int(instr.Arg)
			if idx < 0 || idx >= len(sv.Fields) {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "struct field index out of range"))
			}
			vm.push(sv.Fields[idx])
		case OpSlice:
			hi := vm.pop()
			lo := vm.pop()
			obj := vm.pop()
			f.IP = ip
			vm.push(sliceValue(obj, lo, hi, vm.spanAtIP(f, ip)))
		case OpLen:
			n := len(vm.stack) - 1
			v := vm.stack[n]
			if v.tag == vtObj {
				switch t := v.obj.(type) {
				case string:
					vm.stack[n] = vmInt(int64(len([]rune(t))))
				case *VList:
					if t.arena != nil && t.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					if noConc {
						vm.stack[n] = vmInt(int64(len(t.Elems)))
					} else {
						vm.stack[n] = vmInt(int64(t.Len()))
					}
				case *VTuple:
					vm.stack[n] = vmInt(int64(len(t.Elems)))
				case *VDict:
					if t.arena != nil && t.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					vm.stack[n] = vmInt(int64(t.Len()))
				case *VArray:
					if t.arena != nil && t.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					vm.stack[n] = vmInt(int64(t.Len()))
				case *VRawBuf:
					if t.arena != nil && t.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					vm.stack[n] = vmInt(int64(len(t.B)))
				case *VSet:
					if t.arena != nil && t.arena.Freed {
						f.IP = ip
						panic(RtErr(vm.spanAtIP(f, ip), "use after arena free"))
					}
					vm.stack[n] = vmInt(int64(t.Len()))
				default:
					f.IP = ip
					panic(RtErr(vm.spanAtIP(f, ip), "len expects string, list, map, set, or array, got %s", typeNameOf(v.obj)))
				}
			} else {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "len expects string, list, map, set, or array, got %s", typeNameOf(v.toValue())))
			}
		case OpIn:
			b := vm.pop()
			a := vm.pop()
			f.IP = ip
			vm.push(containsValue(b, a, vm.spanAtIP(f, ip)))
		case OpSend:
			v := vm.pop()
			chv := vm.pop()
			ch, ok := chv.(*VChan)
			if !ok {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "send requires a channel, got %s", typeNameOf(chv)))
			}
			f.IP = ip
			ch.Send(v, vm.spanAtIP(f, ip))
			vm.PushVal(vmVal{})
		case OpRecv:
			chv := vm.pop()
			ch, ok := chv.(*VChan)
			if !ok {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "<- requires a channel, got %s", typeNameOf(chv)))
			}
			f.IP = ip
			vm.push(ch.RecvOrErr(vm.spanAtIP(f, ip)))
		case OpImportStd:
			name := consts[int(instr.Arg)].obj.(string)
			vm.PushVal(VmObj(makeStdlibModule(name, vm.ctx)))
		case OpImportModule:
			modIdx := int(instr.Arg)
			proto := vm.program.Modules[modIdx].Proto
			if vm.executedMods[modIdx] {
				vm.PushVal(vmVal{}) // placeholder consumed by OpFinishImport
			} else {
				vm.executedMods[modIdx] = true
				f.IP = ip
				cl := &VMClosure{Fn: proto}
				vm.PushVal(VmObj(cl))
				vm.CallFrame(cl, 0, nil, false)
				f = &vm.frames[len(vm.frames)-1]
				code = f.Closure.Fn.Chunk.Code
				consts = f.Closure.Fn.Chunk.constVals
				slots = f.Slots
				ip = f.IP
			}
		case OpFinishImport:
			vm.stack = vm.stack[:len(vm.stack)-1] // module script result (nil)
			info := vm.program.Modules[int(instr.Arg)]
			members := map[string]Value{}
			for _, e := range info.Exports {
				members[e.Name] = vm.GetGlobal(e.Idx)
			}
			vm.PushVal(VmObj(&VModule{Name: info.Name, Members: members}))
		case OpStructType:
			vm.PushVal(consts[int(instr.Arg)])
		case OpEnumType:
			vm.PushVal(consts[int(instr.Arg)])
		case OpIsEnum:
			key := consts[int(instr.Arg)].obj.(string)
			top := vm.stack[len(vm.stack)-1]
			ok := false
			if top.tag == vtObj {
				if ev, eok := top.obj.(*VEnumVal); eok && (ev.EnumName+"."+ev.Variant) == key {
					ok = true
				}
			}
			vm.PushVal(vmBool(ok))
		case OpEnumFieldIdx:
			objV := vm.popVal()
			var ev *VEnumVal
			if objV.tag == vtObj {
				ev, _ = objV.obj.(*VEnumVal)
			}
			if ev == nil {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "enum field access on non-enum %s", typeNameOf(objV.toValue())))
			}
			idx := int(instr.Arg)
			if idx < 0 || idx >= len(ev.Fields) {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "enum field index out of range"))
			}
			vm.push(ev.Fields[idx])
		case OpPushHandler:
			vm.handlers = append(vm.handlers, vmHandler{
				frameCount: len(vm.frames),
				stackTop:   len(vm.stack),
				catchIP:    int(instr.Arg),
			})
		case OpPopHandler:
			if len(vm.handlers) == 0 {
				f.IP = ip
				panic("empty handler stack")
			}
			vm.handlers = vm.handlers[:len(vm.handlers)-1]
		case OpThrow:
			v := vm.pop()
			f.IP = ip
			panic(throwErr(vm.spanAtIP(f, ip), v))
		case OpRethrow:
			v := vm.pop()
			f.IP = ip
			panic(throwErr(vm.spanAtIP(f, ip), v))
		case OpJumpIfNone:
			top := vm.stack[len(vm.stack)-1]
			if top.tag == vtObj && isNoneish(top.obj) {
				ip += int(instr.Arg)
			}
		case OpJumpIfNotSome:
			// some(p) matches every present value (options are not wrapped)
			top := vm.stack[len(vm.stack)-1]
			if top.tag == vtObj && isNoneish(top.obj) {
				ip += int(instr.Arg)
			}
		case OpJumpIfNotOk:
			top := vm.stack[len(vm.stack)-1]
			if top.tag != vtObj {
				ip += int(instr.Arg)
			} else if rv, ok := top.obj.(*VResult); !ok || !rv.Ok {
				ip += int(instr.Arg)
			}
		case OpJumpIfNotErr:
			top := vm.stack[len(vm.stack)-1]
			if top.tag != vtObj {
				ip += int(instr.Arg)
			} else if rv, ok := top.obj.(*VResult); !ok || rv.Ok {
				ip += int(instr.Arg)
			}
		case OpJumpIfNotList:
			top := vm.stack[len(vm.stack)-1]
			if top.tag != vtObj {
				ip += int(instr.Arg)
			} else if _, ok := top.obj.(*VList); !ok {
				ip += int(instr.Arg)
			}
		case OpJumpIfNotStructName: // OpIsStructName: peek, push bool (path value remains below)
			name := consts[int(instr.Arg)].obj.(string)
			top := vm.stack[len(vm.stack)-1]
			ok := false
			if top.tag == vtObj {
				if sv, sok := top.obj.(*VStruct); sok && sv.Type.Name == name {
					ok = true
				}
			}
			vm.PushVal(vmBool(ok))
		case OpUnwrapSome:
			v := vm.popVal()
			if v.tag != vtObj {
				vm.PushVal(v)
				break
			}
			if nv := OptNorm(v.obj); nv != nil {
				vm.push(nv)
				break
			}
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "internal error: unwrap some on non-some"))
		case OpUnwrapOk:
			v := vm.popVal()
			if v.tag == vtObj {
				if rv, ok := v.obj.(*VResult); ok && rv.Ok {
					vm.push(rv.Val)
					break
				}
			}
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "internal error: unwrap ok on non-ok"))
		case OpUnwrapErr:
			v := vm.popVal()
			if v.tag == vtObj {
				if rv, ok := v.obj.(*VResult); ok && !rv.Ok {
					vm.push(rv.Val)
					break
				}
			}
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "internal error: unwrap err on non-err"))
		case OpUnwrapOpt:
			n := len(vm.stack) - 1
			v := vm.stack[n]
			if v.tag == vtObj {
				if ov, ok := v.obj.(*VOption); ok {
					if ov.Some {
						vm.stack[n] = toVMVal(ov.Val)
					} else {
						vm.stack[n] = vmVal{}
					}
				}
			}
		default:
			f.IP = ip
			panic(RtErr(vm.spanAtIP(f, ip), "internal error: unknown opcode %d", instr.Op))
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

func (vm *VM) fastBuiltin1(b *VBuiltin, dst *vmVal, arg vmVal, f *callFrame, ip int, noConc bool) bool {
	switch b.Name {
	case "float":
		switch arg.tag {
		case vTFloat:
			storeScalar(dst, arg)
			return true
		case vTInt:
			storeScalar(dst, vmFloat(float64(int64(arg.num))))
			return true
		case vTBool:
			if arg.num != 0 {
				storeScalar(dst, vmFloat(1.0))
			} else {
				storeScalar(dst, vmFloat(0.0))
			}
			return true
		}
	case "int":
		switch arg.tag {
		case vTInt:
			storeScalar(dst, arg)
			return true
		case vTFloat:
			iv, err := floatToIntChecked(math.Float64frombits(arg.num), Span{})
			if err != nil {
				f.IP = ip
				panic(err)
			}
			storeScalar(dst, vmInt(iv))
			return true
		case vTBool:
			storeScalar(dst, vmInt(int64(arg.num)))
			return true
		}
	case "abs":
		switch arg.tag {
		case vTInt:
			n := int64(arg.num)
			if n == math.MinInt64 {
				f.IP = ip
				panic(RtErr(vm.spanAtIP(f, ip), "integer overflow"))
			}
			if n < 0 {
				n = -n
			}
			storeScalar(dst, vmInt(n))
			return true
		case vTFloat:
			storeScalar(dst, vmFloat(math.Abs(math.Float64frombits(arg.num))))
			return true
		}
	case "len":
		if arg.tag == vtObj {
			if arr, ok := arg.obj.(*VArray); ok && arr.arena == nil {
				storeScalar(dst, vmInt(int64(arr.Len())))
				return true
			}
			if lst, ok := arg.obj.(*VList); ok && noConc && lst.arena == nil {
				storeScalar(dst, vmInt(int64(len(lst.Elems))))
				return true
			}
			if st, ok := arg.obj.(*VSet); ok && st.arena == nil {
				storeScalar(dst, vmInt(int64(st.Len())))
				return true
			}
		}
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
			panic(RtErr(span, "cannot add string and %s", typeNameOf(b)))
		}
		if al, ok := a.(*VList); ok {
			if bl, ok := b.(*VList); ok {
				out := &VList{}
				out.Elems = append(out.Elems, al.Snapshot()...)
				out.Elems = append(out.Elems, bl.Snapshot()...)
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
	panic(RtErr(span, "internal error: binary op"))
}

// doCall handles OpCall: stack [..., callee, args...], argc args.
func (vm *VM) doCall(argc int, span Span) {
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx].toValue()
	switch c := callee.(type) {
	case *VMClosure:
		if c.Fn.ExternNoBody {
			panic(RtErr(span, "%s", vm.ctx.externError(c.Fn.Name)))
		}
		if argc != c.Fn.NumParams {
			panic(RtErr(span, "function %s expects %d argument(s), got %d", c.Fn.Name, c.Fn.NumParams, argc))
		}
		if c.Fn.IsGenerator {
			args := vm.popArgs(calleeIdx, argc)
			vm.PushVal(VmObj(vm.makeGenerator(c, args)))
			return
		}
		if c.Fn.Memo {
			args := vm.popArgs(calleeIdx, argc)
			mkey := memoArgsKey(args)
			vm.memoMu.Lock()
			if vm.memoCaches == nil {
				vm.memoCaches = map[*VMFunction]*VMemoCache{}
			}
			cache := vm.memoCaches[c.Fn]
			if cache == nil {
				cache = NewVMemoCache(c.Fn.MemoLimit, c.Fn.MemoPolicy)
				vm.memoCaches[c.Fn] = cache
			}
			vm.memoMu.Unlock()
			if val, hit := cache.Get(mkey); hit {
				vm.push(val)
				return
			}
			stop := len(vm.frames)
			vm.PushVal(VmObj(c))
			for _, a := range args {
				vm.push(a)
			}
			vm.CallFrame(c, argc, nil, false)
			res, err := vm.RunUntil(stop)
			if err != nil {
				panic(err)
			}
			cache.Put(mkey, res)
			vm.push(res)
			return
		}
		if len(vm.frames) >= 1<<20 {
			panic(RtErr(span, "stack overflow (call depth exceeded)"))
		}
		vm.CallFrame(c, argc, nil, false)
	case *VBuiltin:
		var args []Value
		if argc > 0 {
			args = vm.popArgs(calleeIdx, argc)
		} else {
			vm.stack = vm.stack[:calleeIdx]
		}
		v, err := c.Fn(vm.ctx, DerefBuiltinArgs(c.Name, args))
		if err != nil {
			panic(err)
		}
		vm.push(v)
	case *VBoundMethod:
		if c.VMFn != nil {
			if argc+1 != c.VMFn.NumParams {
				panic(RtErr(span, "method %s expects %d argument(s), got %d", c.VMFn.Name, c.VMFn.NumParams-1, argc))
			}
			// transform [bound, args...] -> [nil(slot0), recv(self), args...]
			vm.stack[calleeIdx] = vmVal{}
			vm.insertAt(calleeIdx+1, toVMVal(c.Recv))
			if len(vm.frames) >= 1<<20 {
				panic(RtErr(span, "stack overflow (call depth exceeded)"))
			}
			cl := &VMClosure{Fn: c.VMFn}
			vm.CallFrame(cl, argc+1, nil, true)
		} else {
			var args []Value
			if argc > 0 {
				args = vm.popArgs(calleeIdx, argc)
			} else {
				vm.stack = vm.stack[:calleeIdx]
			}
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
		vm.PushVal(VmObj(v))
	case *VEnumCtor:
		args := vm.popArgs(calleeIdx, argc)
		if len(args) != c.Arity {
			panic(RtErr(span, "variant %s.%s expects %d argument(s), got %d", c.EnumName, c.Variant, c.Arity, len(args)))
		}
		vm.PushVal(VmObj(&VEnumVal{EnumName: c.EnumName, Variant: c.Variant, Fields: args}))
	default:
		panic(RtErr(span, "cannot call %s", typeNameOf(callee)))
	}
}

// popArgs removes callee+args starting at calleeIdx, returns args copy.
func (vm *VM) popArgs(calleeIdx, argc int) []Value {
	args := make([]Value, argc)
	for i := 0; i < argc; i++ {
		args[i] = vm.stack[calleeIdx+1+i].toValue()
	}
	vm.stack = vm.stack[:calleeIdx]
	return args
}

func (vm *VM) insertAt(idx int, v vmVal) {
	vm.PushVal(vmVal{})
	copy(vm.stack[idx+1:], vm.stack[idx:len(vm.stack)-1])
	vm.stack[idx] = v
}

// doCallMethod handles OpCallMethod: stack [..., recv, args...].
// The instruction packs (nameConstIdx << 16) | argc.
func (vm *VM) doCallMethod(name string, argc int, span Span) {
	recvIdx := len(vm.stack) - argc - 1
	recv := UnwrapRef(vm.stack[recvIdx].toValue())
	vm.stack[recvIdx] = toVMVal(recv)
	// an option method on a present option (the value itself) or on none
	if OptionMethods[name] && !ownsMethod(recv, name, func(tn string) bool { return vm.program.Methods[tn][name] != nil }) {
		args := vm.popArgs(recvIdx, argc)
		res, oerr := CallOptionMethod(recv, name, args, vm.ctx)
		if oerr != nil {
			if ve, ok := oerr.(*VantaError); ok && ve.Span.Line == 0 {
				ve.Span = span
			}
			panic(oerr)
		}
		vm.push(res)
		return
	}
	if et, ok := recv.(*EnumTypeVal); ok {
		args := vm.popArgs(recvIdx, argc)
		arity, vok := et.VariantArity[name]
		if !vok {
			panic(RtErr(span, "enum %s has no variant '%s'", et.Name, name))
		}
		if len(args) != arity {
			panic(RtErr(span, "variant %s.%s expects %d argument(s), got %d", et.Name, name, arity, len(args)))
		}
		vm.PushVal(VmObj(&VEnumVal{EnumName: et.Name, Variant: name, Fields: args}))
		return
	}
	if ev, ok := recv.(*VEnumVal); ok {
		if proto := vm.program.Methods[ev.EnumName][name]; proto != nil {
			if argc+1 != proto.NumParams {
				panic(RtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, argc))
			}
			vm.insertAt(recvIdx, vmVal{})
			if len(vm.frames) >= 1<<20 {
				panic(RtErr(span, "stack overflow (call depth exceeded)"))
			}
			cl := &VMClosure{Fn: proto}
			vm.CallFrame(cl, argc+1, nil, true)
			return
		}
		panic(RtErr(span, "enum %s has no method '%s'", ev.EnumName, name))
	}
	if sv, ok := recv.(*VStruct); ok {
		if proto := vm.program.Methods[sv.Type.Name][name]; proto != nil {
			if argc+1 != proto.NumParams {
				panic(RtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, argc))
			}
			vm.insertAt(recvIdx, vmVal{})
			if len(vm.frames) >= 1<<20 {
				panic(RtErr(span, "stack overflow (call depth exceeded)"))
			}
			cl := &VMClosure{Fn: proto}
			vm.CallFrame(cl, argc+1, nil, true)
			return
		}
		if idx, ok := sv.Type.FieldIdx[name]; ok {
			var args []Value
			if argc > 0 {
				args = vm.popArgs(recvIdx, argc)
			} else {
				vm.stack = vm.stack[:recvIdx]
			}
			v, err := vm.CallValue(sv.Fields[idx], args, span)
			if err != nil {
				panic(err)
			}
			vm.push(v)
			return
		}
		panic(RtErr(span, "struct %s has no method or field '%s'", sv.Type.Name, name))
	}
	var args []Value
	if argc > 0 {
		args = vm.popArgs(recvIdx, argc)
	} else {
		vm.stack = vm.stack[:recvIdx]
	}
	v, err := vm.callMethodValue(recv, name, args, span)
	if err != nil {
		panic(err)
	}
	vm.push(v)
}

// callMethodValue calls a method by name on a receiver.
func (vm *VM) callMethodValue(recv Value, name string, args []Value, span Span) (Value, error) {
	checkArenaOf(recv, span)
	if OptionMethods[name] && !ownsMethod(recv, name, func(tn string) bool { return vm.program.Methods[tn][name] != nil }) {
		res, oerr := CallOptionMethod(recv, name, args, vm.ctx)
		if ve, ok := oerr.(*VantaError); ok && ve.Span.Line == 0 {
			ve.Span = span
		}
		if oerr != nil {
			return nil, oerr
		}
		return res, nil
	}
	if et, ok := recv.(*EnumTypeVal); ok {
		arity, vok := et.VariantArity[name]
		if !vok {
			return nil, RtErr(span, "enum %s has no variant '%s'", et.Name, name)
		}
		if len(args) != arity {
			return nil, RtErr(span, "variant %s.%s expects %d argument(s), got %d", et.Name, name, arity, len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VEnumVal{EnumName: et.Name, Variant: name, Fields: cp}, nil
	}
	if ev, ok := recv.(*VEnumVal); ok {
		if proto := vm.program.Methods[ev.EnumName][name]; proto != nil {
			if len(args)+1 != proto.NumParams {
				return nil, RtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, len(args))
			}
			cl := &VMClosure{Fn: proto}
			stop := len(vm.frames)
			vm.push(cl)
			vm.push(recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.CallFrame(cl, len(args)+1, nil, true)
			return vm.RunUntil(stop)
		}
		return nil, RtErr(span, "enum %s has no method '%s'", ev.EnumName, name)
	}
	if sv, ok := recv.(*VStruct); ok {
		if proto := vm.program.Methods[sv.Type.Name][name]; proto != nil {
			if len(args)+1 != proto.NumParams {
				return nil, RtErr(span, "method %s expects %d argument(s), got %d", name, proto.NumParams-1, len(args))
			}
			cl := &VMClosure{Fn: proto}
			stop := len(vm.frames)
			vm.push(cl)
			vm.push(recv)
			for _, a := range args {
				vm.push(a)
			}
			vm.CallFrame(cl, len(args)+1, nil, true)
			return vm.RunUntil(stop)
		}
		if idx, ok := sv.Type.FieldIdx[name]; ok {
			return vm.CallValue(sv.Fields[idx], args, span)
		}
		return nil, RtErr(span, "struct %s has no method or field '%s'", sv.Type.Name, name)
	}
	if mv, ok := recv.(*VModule); ok {
		member, found := mv.Members[name]
		if !found {
			return nil, RtErr(span, "module %s has no member '%s'", mv.Name, name)
		}
		return vm.CallValue(member, args, span)
	}
	if ov, ok := recv.(*VOption); ok && ov.Some && !OptionMethods[name] {
		return vm.callMethodValue(ov.Val, name, args, span)
	}
	if v, handled, berr := callBuiltinMethod(recv, name, args, vm.ctx, nil); handled {
		return v, berr
	}
	return nil, RtErr(span, "%s has no method '%s'", typeNameOf(recv), name)
}

func (vm *VM) getField(obj Value, name string, span Span) Value {
	obj = UnwrapRef(obj)
	checkArenaOf(obj, span)
	if OptionMethods[name] && !ownsMethod(obj, name, func(tn string) bool { return vm.program.Methods[tn][name] != nil }) {
		// an option method on a present option (bound; called via callMethodValue)
		return &VBoundMethod{Recv: obj, Name: name}
	}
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
		panic(RtErr(span, "http-request has no field '%s'", name))
	case *VHTTPResponse:
		switch name {
		case "status":
			return o.Status
		case "body":
			return o.Body
		case "headers":
			return o.Headers
		case "proto":
			return o.Proto
		}
		panic(RtErr(span, "http-response has no field '%s'", name))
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
		panic(RtErr(span, "datetime has no field or method '%s'", name))
	case *VTuple:
		var idx int
		if _, err := fmt.Sscanf(name, "%d", &idx); err == nil && Itoa(idx) == name {
			if idx < 0 || idx >= len(o.Elems) {
				panic(RtErr(span, "tuple index %d out of range", idx))
			}
			return o.Elems[idx]
		}
		panic(RtErr(span, "tuple has no field '%s'", name))
	case *EnumTypeVal:
		arity, ok := o.VariantArity[name]
		if !ok {
			panic(RtErr(span, "enum %s has no variant '%s'", o.Name, name))
		}
		if arity == 0 {
			return &VEnumVal{EnumName: o.Name, Variant: name}
		}
		return &VEnumCtor{EnumName: o.Name, Variant: name, Arity: arity}
	case *VEnumVal:
		if proto := vm.program.Methods[o.EnumName][name]; proto != nil {
			return &VBoundMethod{Recv: o, Name: name, VMFn: proto}
		}
		panic(RtErr(span, "enum %s has no method '%s'", o.EnumName, name))
	case *VStruct:
		if idx, ok := o.Type.FieldIdx[name]; ok {
			return o.Fields[idx]
		}
		if proto := vm.program.Methods[o.Type.Name][name]; proto != nil {
			return &VBoundMethod{Recv: o, Name: name, VMFn: proto}
		}
		panic(RtErr(span, "struct %s has no field or method '%s'", o.Type.Name, name))
	case *VModule:
		if v, ok := o.Members[name]; ok {
			return v
		}
		panic(RtErr(span, "module %s has no member '%s'", o.Name, name))
	default:
		if isBuiltinMethodName(obj, name) {
			return &VBoundMethod{Recv: obj, Name: name}
		}
		panic(RtErr(span, "%s has no field or method '%s'", typeNameOf(obj), name))
	}
}

// doCallStructNames handles OpCallStructNames: stack [..., callee, args...].
func (vm *VM) doCallStructNames(names []string, span Span) {
	argc := len(names)
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx].toValue()
	stt, ok := callee.(*StructTypeVal)
	if !ok {
		panic(RtErr(span, "named arguments require a struct type, got %s", typeNameOf(callee)))
	}
	args := vm.popArgs(calleeIdx, argc)
	fields := make([]Value, len(stt.Fields))
	filled := make([]bool, len(stt.Fields))
	posIdx := 0
	for i, a := range args {
		name := names[i]
		if name != "" {
			idx, ok := stt.FieldIdx[name]
			if !ok {
				panic(RtErr(span, "struct %s has no field '%s'", stt.Name, name))
			}
			if filled[idx] {
				panic(RtErr(span, "duplicate field '%s'", name))
			}
			fields[idx] = a
			filled[idx] = true
		} else {
			for posIdx < len(fields) && filled[posIdx] {
				posIdx++
			}
			if posIdx >= len(fields) {
				panic(RtErr(span, "too many arguments for struct %s", stt.Name))
			}
			fields[posIdx] = a
			filled[posIdx] = true
			posIdx++
		}
	}
	for i, okk := range filled {
		if !okk {
			panic(RtErr(span, "missing field '%s' for struct %s", stt.Fields[i], stt.Name))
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
	ch    *VChan
}

func makeVMIterator(coll Value, span Span) *vmIterator {
	coll = UnwrapRef(coll) // `for x in xs` where xs is a &list / &mut array
	switch c := coll.(type) {
	case *VArray:
		return &vmIterator{keys: c.Elems()}
	case *VList:
		return &vmIterator{list: c}
	case string:
		return &vmIterator{runes: []rune(c)}
	case *VDict:
		return &vmIterator{keys: c.sortedKeys()}
	case *VGenerator:
		return &vmIterator{gen: c}
	case *VChan:
		return &vmIterator{ch: c}
	}
	panic(RtErr(span, "cannot iterate over %s", typeNameOf(coll)))
}

func (it *vmIterator) next() Value {
	if it.ch != nil {
		v, open := it.ch.Recv()
		if !open {
			return nil
		}
		return &VOption{Some: true, Val: v}
	}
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
		v, _, ok := it.list.GetNonNeg(it.idx)
		if ok {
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
			case CtlExit:
				gen.Err = &ExitError{Code: r.Code}
			case *ExitError:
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
		child.CallFrame(cl, len(args), nil, false)
		if _, err := child.RunUntil(0); err != nil {
			gen.Err = err
		}
	}()
	return gen
}

// doReturnSequence executes OpReturn semantics (defers, drops, frame pop).
// Returns (result, completed).
func (vm *VM) doReturnSequence(stopFrames int, span Span) (Value, bool) {
	resVal := vm.popVal()
	frameCopy := vm.frames[len(vm.frames)-1]
	var dropEntries []deferEntry
	if vm.hasDrops {
		var retRoots []Value
		if resVal.tag == vtObj && resVal.obj != nil {
			retRoots = []Value{resVal.obj}
		}
		dropEntries = vm.returnDropCandidates(frameCopy, retRoots)
	}
	vm.closeUpvalues(frameCopy.Slots)
	vm.frames = vm.frames[:len(vm.frames)-1]
	vm.stack = vm.stack[:frameCopy.Slots]
	if len(frameCopy.Defers) > 0 {
		if derr := vm.runDeferEntries(frameCopy.Defers, span); derr != nil {
			panic(derr)
		}
	}
	if len(dropEntries) > 0 {
		if derr := vm.runDeferEntries(dropEntries, span); derr != nil {
			panic(derr)
		}
	}
	if len(vm.frames) == stopFrames {
		if stopFrames == 0 && !vm.isChild && vm.hasDrops {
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
		return resVal.toValue(), true
	}
	vm.PushVal(resVal)
	return nil, false
}

// doTailCall handles OpTailCall: replaces the current frame for closure
// callees (running defers/drops first), else falls back to call+return.
func (vm *VM) doTailCall(argc int, stopFrames int, span Span) (Value, bool) {
	calleeIdx := len(vm.stack) - argc - 1
	callee := vm.stack[calleeIdx].toValue()
	var cl *VMClosure
	var rawArgs []vmVal
	var dropArgs []Value
	var recvObj Value
	hasBound := false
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
			recvObj = c.Recv
			hasBound = true
			eligible = true
		}
	}
	if !eligible {
		vm.doCall(argc, span)
		return vm.doReturnSequence(stopFrames, span)
	}
	rawArgs = make([]vmVal, argc)
	copy(rawArgs, vm.stack[calleeIdx+1:calleeIdx+1+argc])
	frameCopy := vm.frames[len(vm.frames)-1]
	var filtered []deferEntry
	if vm.hasDrops {
		if hasBound {
			dropArgs = make([]Value, argc+1)
			dropArgs[0] = recvObj
			for i, a := range rawArgs {
				dropArgs[i+1] = a.toValue()
			}
		} else {
			dropArgs = make([]Value, argc)
			for i, a := range rawArgs {
				dropArgs[i] = a.toValue()
			}
		}
		dropEntries := vm.returnDropCandidates(frameCopy, nil)
		filtered = dropEntries[:0]
		for _, de := range dropEntries {
			keep := false
			if bm, ok := de.callee.(*VBoundMethod); ok {
				for _, a := range dropArgs {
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
	}
	vm.closeUpvalues(frameCopy.Slots)
	vm.frames = vm.frames[:len(vm.frames)-1]
	vm.stack = vm.stack[:frameCopy.Slots]
	if len(frameCopy.Defers) > 0 {
		if derr := vm.runDeferEntries(frameCopy.Defers, span); derr != nil {
			panic(derr)
		}
	}
	if len(filtered) > 0 {
		if derr := vm.runDeferEntries(filtered, span); derr != nil {
			panic(derr)
		}
	}
	// push callee + args into the vacated frame base and replace the frame
	vm.PushVal(VmObj(cl))
	if hasBound {
		vm.PushVal(toVMVal(recvObj))
	}
	for _, a := range rawArgs {
		vm.PushVal(a)
	}
	vm.frames = append(vm.frames, callFrame{Closure: cl, IP: 0, Slots: frameCopy.Slots, HasSelf: hasBound})
	return nil, false
}
