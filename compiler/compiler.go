// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// ---------- Opcodes ----------

type Opcode byte

const (
	OpConstant Opcode = iota
	OpNil
	OpTrue
	OpFalse
	OpPop
	OpDup
	OpSlide // arg=n: remove n values below top, keeping top
	OpGetLocal
	OpSetLocal
	OpGetGlobal
	OpSetGlobal
	OpDefineGlobal
	OpGetUpvalue
	OpSetUpvalue
	OpCloseUpvalue // arg=slot index in current frame
	OpEqual
	OpGreater
	OpLess
	OpGreaterEq
	OpLessEq
	OpAdd
	OpSubtract
	OpMultiply
	OpDivide
	OpModulo
	OpPower
	OpNot
	OpNegate
	OpToBool
	OpJump
	OpJumpIfFalse // pops condition
	OpJumpIfTrue  // pops condition
	OpLoop
	OpCall            // arg=argc
	OpCallMethod      // arg=name const idx; stack: recv, args...
	OpCallStructNames // arg=const idx of []string arg names; stack: callee, args...
	OpClosure         // arg=const idx of *VMFunction; followed by upvalue descriptor instrs
	OpReturn
	OpBuildList // arg=n
	OpBuildMap  // arg=npairs
	OpIndex
	OpSetIndex
	OpGetField    // arg=name const idx
	OpSetField    // arg=name const idx
	OpGetFieldIdx // arg=field index (positional struct pattern)
	OpSlice
	OpLen
	OpIn
	OpSend
	OpRecv
	OpImportStd    // arg=const idx of module name string; pushes module
	OpImportModule // arg=module idx in Program.Modules; pushes nil or runs module frame
	OpFinishImport // arg=module idx in Program.Modules; pops placeholder, pushes *VModule
	OpStructType   // arg=const idx of *StructTypeVal; pushes it
	OpPushHandler  // arg=catch ip (absolute)
	OpPopHandler
	OpThrow
	OpRethrow             // pops value, panics VantaError{Val}
	OpJumpIfNone          // peek: jump if nil or none-option (no pop)
	OpJumpIfNotSome       // peek
	OpJumpIfNotOk         // peek
	OpJumpIfNotErr        // peek
	OpJumpIfNotList       // peek
	OpJumpIfNotStructName // peek; arg=const idx of struct name
	OpUnwrapSome
	OpUnwrapOk
	OpUnwrapErr
	OpUnwrapOpt    // pop: some(v)->v, none-option->nil, other->itself
	OpUpvalLocal   // pseudo: descriptor after OpClosure
	OpUpvalUpvalue // pseudo: descriptor after OpClosure
	OpPick         // arg=distance from top (0=top); pushes copy
	OpSpawn        // pops closure, pushes fiber
	OpCloseKeep    // close upvalues >= slot, no pop (keep-value paths)
	OpJumpIfRet    // peek: jump if *VReturnSignal
	OpUnwrapRet    // pop signal, push payload (else push value unchanged)
	OpSwap         // swap top two stack values
	OpBitAnd
	OpBitOr
	OpBitXor
	OpShl
	OpShr
	OpBitNot
	OpDeferPush      // arg=argc; pops callee+args into current frame's defer stack
	OpMakeIter       // pop collection, push iterator
	OpIterNext       // pop iterator, push option(next)
	OpYield          // pop value, yield to generator consumer
	OpDropPop        // pop; if drop-struct and unreachable, call drop()
	OpClone          // clone fixed-size arrays (value semantics), else identity
	OpToFixedArray   // arg=(len<<2)|kindCode; convert list/array/bytes to fixed array
	OpTailCall       // arg=argc; tail-call replacing current frame
	OpEnumType       // arg=const idx of *EnumTypeVal; pushes it
	OpIsEnum         // peek; arg=const idx of "Enum.Variant"; pushes bool
	OpEnumFieldIdx   // pop *VEnumVal, push Fields[arg]
	OpBuildTuple     // arg=count; pops count elems, pushes *VTuple
	OpTupleElem      // pop *VTuple or *VList, push Elems[arg]
	OpJumpIfNotTuple // peek; jump if not *VTuple
	OpTryProp        // peek/pop Result or Option; unwrap or early return
	OpMakeLocalRef   // arg=(slot<<1)|mut; push *VRef to local slot
	OpMakeUpvalRef   // arg=(idx<<1)|mut; push *VRef to upvalue
	OpMakeGlobalRef  // arg=(gidx<<1)|mut; push *VRef to global slot
	OpMakeCellRef    // arg=mut; pop val, push *VRef cell
	OpDeref          // pop *VRef, push dereferenced value
	OpStoreRef       // pop val, pop *VRef, store val, push val
	OpForRangeInit
	OpForRangeInitIncl
	OpForRangeStep
	OpForRangeStepIncl
	OpAddLocalConst
	OpAddLocal
	OpParFor
	OpSetLocalPop
	OpReturnLocal
	OpLocalAddConst
	OpJumpIfLocalGeConst
	OpJumpIfLocalGtConst
	OpJumpIfLocalGeLocal
	OpJumpIfLocalGtLocal
	OpCallGlobal
	OpCallOptMethod  // like OpCallMethod, for an option method on an option receiver (checker: FieldExpr.OptRecv)
	OpDynCheck       // arg=const idx of *VType; check/convert a dynamically typed value at a typed boundary
	OpJumpIfBreakSig // peek: jump if a `break` signal (*VLoopSignal) left a match wrapper
	OpJumpIfContSig  // peek: jump if a `continue` signal left a match wrapper
	OpTruncStack     // arg=n: drop the temporaries above the frame's first n slots
	OpMakeIndexRef   // arg=mut; pop index, pop container, push *VRef to the element
	OpMatchFail      // pop scrutinee; throw "match is non-exhaustive: no pattern matched <v>"
	OpMakeFieldRef   // arg=(nameConst<<1)|mut; pop obj, push *VRef to the named field
	OpBinLL          // arg=binary op, arg2/arg3=local slots; push local op local (vm_fused.go)
	OpBinLK          // arg=binary op, arg2=local slot, arg3=const idx; push local op const
	OpBinKL          // arg=binary op, arg2=const idx, arg3=local slot; push const op local
	OpBinTL          // arg=binary op, arg2=local slot; top = top op local
	OpBinTK          // arg=binary op, arg2=const idx; top = top op const
	OpIterNextLocal  // arg=iterator slot, arg2=exit offset; push next element or jump when exhausted
	OpCmpJumpTL      // arg=compare op, arg2=local slot, arg3=offset; pop left, jump if !(left op local)
	OpCmpJumpTK      // arg=compare op, arg2=const idx, arg3=offset; pop left, jump if !(left op const)
)

// ---------- Program ----------

type ExportRef struct {
	Name string
	Idx  int
}

type ModuleInfo struct {
	Name    string
	Proto   *VMFunction
	Exports []ExportRef
}

type Program struct {
	HasSpawn       bool
	HasParFor      bool
	HasConcurrency bool
	HasDrops       bool
	HasFixedArrays bool
	// Sandbox is the build-time sandbox config embedded by
	// `vanta build --bytecode --sandbox ...`; nil means unrestricted.
	Sandbox        *SandboxConfig
	MutableGlobals []bool
	Script         *VMFunction
	Globals        []string
	Methods        map[string]map[string]*VMFunction
	Modules        []ModuleInfo
	StructFields   map[string][]string

	GlobalIdx   map[string]int
	moduleCache map[string]int
	mutGlobals  map[int]bool
	defGlobals  map[int]int
	// builtinNames are the unprefixed globals seeded with builtins; modDecls
	// holds each module prefix's own top-level names, which shadow them.
	builtinNames map[string]bool
	modDecls     map[string]map[string]bool
}

func (p *Program) internGlobal(name string) int {
	if p.GlobalIdx == nil {
		p.GlobalIdx = map[string]int{}
		for i, n := range p.Globals {
			p.GlobalIdx[n] = i
		}
	}
	if idx, ok := p.GlobalIdx[name]; ok {
		return idx
	}
	idx := len(p.Globals)
	p.Globals = append(p.Globals, name)
	p.GlobalIdx[name] = idx
	return idx
}

func (p *Program) RebuildIndexes() {
	p.GlobalIdx = map[string]int{}
	for i, n := range p.Globals {
		p.GlobalIdx[n] = i
	}
	p.rebuildConstVals()
}

func (p *Program) rebuildConstVals() {
	seen := map[*Chunk]bool{}
	var walkFn func(fn *VMFunction)
	walkFn = func(fn *VMFunction) {
		if fn == nil || fn.Chunk == nil {
			return
		}
		ch := fn.Chunk
		if seen[ch] {
			return
		}
		seen[ch] = true
		ch.constVals = make([]vmVal, len(ch.Constants))
		for i, c := range ch.Constants {
			ch.constVals[i] = toVMVal(c)
			if sub, ok := c.(*VMFunction); ok {
				walkFn(sub)
			}
		}
	}
	walkFn(p.Script)
	for _, mmap := range p.Methods {
		for _, fn := range mmap {
			walkFn(fn)
		}
	}
	for _, mod := range p.Modules {
		walkFn(mod.Proto)
	}
}

// ---------- Compiler ----------

type Local struct {
	Name     string
	Depth    int // -1 = declared but not yet initialized
	Captured bool
}

type UpvalueDesc struct {
	Index   int
	IsLocal bool
}

// finallyCtx tracks an enclosing try/finally for inlining on exit paths.
type finallyCtx struct {
	stmts      []Stmt // nil for a try without finally (handler-pop only)
	popHandler bool
	localCount int
	scopeDepth int
	loopDepth  int // len(c.loops) when the try was entered
}

type loopCtx struct {
	startIP    int
	entryCount int // len(locals) before loop scope
	bodyCount  int // len(locals) at body start
	breaks     []int
	continues  []int // for-loops: jumps to increment block (patched later)
	isFor      bool
	scopeDepth int
}

type compileError struct{ msg string }

func (e compileError) Error() string { return e.msg }

const (
	fnScript = iota
	fnFunction
)

type Compiler struct {
	program       *Program
	enclosing     *Compiler
	function      *VMFunction
	fnType        int
	locals        []Local
	upvalues      []UpvalueDesc
	scopeDepth    int
	maxLocals     int
	loops         []*loopCtx
	finallyStack  []finallyCtx
	matchDepth    int    // >0 inside compiler-generated match wrappers
	prefix        string // module global-name prefix ("" for main)
	consTInts     map[string]int
	constFns      map[string]*FnDecl
	file          string
	dir           string
	isTop         bool // script compiler (main or module)
	exports       []ExportRef
	curRequires   []Expr
	curEnsures    []Expr
	curFnName     string
	ensResultSlot int
}

func newCompiler(p *Program, enclosing *Compiler, fnType int, name string, span Span, prefix, file, dir string) *Compiler {
	ci := map[string]int{}
	cf := map[string]*FnDecl{}
	if enclosing != nil {
		ci = enclosing.consTInts
		cf = enclosing.constFns
	}
	return &Compiler{
		consTInts: ci,
		constFns:  cf,
		program:   p, enclosing: enclosing, fnType: fnType,
		function: &VMFunction{Name: name, Span: span, Chunk: &Chunk{}},
		prefix:   prefix, file: file, dir: dir,
	}
}

func (c *Compiler) chunk() *Chunk { return c.function.Chunk }
func (c *Compiler) here() int     { return len(c.chunk().Code) }

func (c *Compiler) emit(op Opcode, arg int, span Span) int {
	ip := len(c.chunk().Code)
	c.chunk().Code = append(c.chunk().Code, Instr{Op: op, Arg: int32(arg)})
	line := span.Line
	c.chunk().Lines = append(c.chunk().Lines, line)
	return ip
}

func (c *Compiler) emit3(op Opcode, arg, arg2, arg3 int, span Span) int {
	ip := len(c.chunk().Code)
	c.chunk().Code = append(c.chunk().Code, Instr{Op: op, Arg: int32(arg), Arg2: int32(arg2), Arg3: int32(arg3)})
	c.chunk().Lines = append(c.chunk().Lines, span.Line)
	return ip
}

func (c *Compiler) emitAt(op Opcode, arg, line int) int {
	ip := len(c.chunk().Code)
	c.chunk().Code = append(c.chunk().Code, Instr{Op: op, Arg: int32(arg)})
	c.chunk().Lines = append(c.chunk().Lines, line)
	return ip
}

func (c *Compiler) makeConstant(v Value) int {
	c.chunk().Constants = append(c.chunk().Constants, v)
	c.chunk().constVals = append(c.chunk().constVals, toVMVal(v))
	return len(c.chunk().Constants) - 1
}

func (c *Compiler) nameConstant(s string) int { return c.makeConstant(s) }
func (c *Compiler) globalIndex(name string) int {
	if c.prefix != "" && c.program.builtinNames[name] && !c.program.modDecls[c.prefix][name] {
		return c.program.internGlobal(name) // a builtin used inside a module
	}
	return c.program.internGlobal(c.prefix + name)
}

func (c *Compiler) fail(span Span, format string, args ...interface{}) {
	panic(compileError{fmt.Sprintf("%s: %s", span.String(), fmt.Sprintf(format, args...))})
}

func (c *Compiler) patchJump(at int) {
	// jump target = current ip; offset relative to instruction after the jump
	c.chunk().Code[at].Arg = int32(c.here() - (at + 1))
}

func (c *Compiler) patchJumpArg3(at int) {
	c.chunk().Code[at].Arg3 = int32(c.here() - (at + 1))
}

func (c *Compiler) emitJump(op Opcode, span Span) int {
	return c.emit(op, 0, span)
}

func (c *Compiler) emitLoop(start int, span Span) {
	// offset back to start: ip after this instr - start
	off := c.here() - start + 1
	c.emit(OpLoop, off, span)
}

// ----- scopes & locals -----

func (c *Compiler) beginScope() { c.scopeDepth++ }

type scopedLocal struct{ idx int }

func (c *Compiler) addLocal(name string) int {
	c.locals = append(c.locals, Local{Name: name, Depth: -1})
	if len(c.locals) > c.maxLocals {
		c.maxLocals = len(c.locals)
	}
	return len(c.locals) - 1
}

func (c *Compiler) markInitialized(slot int) {
	c.locals[slot].Depth = c.scopeDepth
}

// defineVarFromStack completes a declaration whose value is already on the stack.
// For locals: marks slot initialized. For Globals: emits OpDefineGlobal (pops).
func (c *Compiler) defineVarFromStack(name string, slot int, span Span) {
	if c.scopeDepth > 0 {
		c.locals[slot].Depth = c.scopeDepth
		return
	}
	idx := c.globalIndex(name)
	c.program.defGlobals[idx]++
	if c.program.defGlobals[idx] > 1 {
		c.program.mutGlobals[idx] = true
	}
	c.emit(OpDefineGlobal, idx, span)
	if c.isTop && c.prefix != "" {
		c.exports = append(c.exports, ExportRef{Name: name, Idx: idx})
	}
}

// declareVar reserves a slot (locals) or does nothing (globals); returns slot or -1.
func (c *Compiler) declareVar(name string) int {
	if c.scopeDepth == 0 {
		return -1
	}
	return c.addLocal(name)
}

func (c *Compiler) endScope(span Span) {
	c.scopeDepth--
	for len(c.locals) > 0 && c.locals[len(c.locals)-1].Depth > c.scopeDepth {
		top := len(c.locals) - 1
		if c.locals[top].Captured {
			c.emit(OpCloseUpvalue, top, span)
		} else if c.program.HasDrops {
			c.emit(OpDropPop, 0, span)
		} else {
			c.emit(OpPop, 0, span)
		}
		c.locals = c.locals[:top]
	}
}

// endScopeKeepValue pops the current scope's locals but keeps the value on top.
func (c *Compiler) endScopeKeepValue(span Span) {
	n := 0
	for idx := len(c.locals) - 1; idx >= 0; idx-- {
		if c.locals[idx].Depth == c.scopeDepth {
			n++
			if c.locals[idx].Captured {
				c.emit(OpCloseKeep, idx, span)
			}
		} else if c.locals[idx].Depth < c.scopeDepth {
			break
		}
	}
	if n > 0 {
		c.emit(OpSlide, n, span)
	}
	for len(c.locals) > 0 && c.locals[len(c.locals)-1].Depth >= c.scopeDepth {
		c.locals = c.locals[:len(c.locals)-1]
	}
	c.scopeDepth--
}

func (c *Compiler) popLocalsAbove(count int, span Span) {
	for i := len(c.locals) - 1; i >= count; i-- {
		if c.locals[i].Captured {
			c.emit(OpCloseUpvalue, i, span)
		} else if c.program.HasDrops {
			c.emit(OpDropPop, 0, span)
		} else {
			c.emit(OpPop, 0, span)
		}
	}
}

func resolveLocalIn(c *Compiler, name string) (int, bool) {
	for i := len(c.locals) - 1; i >= 0; i-- {
		if c.locals[i].Name == name {
			return i, true
		}
	}
	return -1, false
}

func (c *Compiler) resolveLocal(name string, span Span) (int, bool) {
	slot, ok := resolveLocalIn(c, name)
	if !ok {
		return -1, false
	}
	if c.locals[slot].Depth == -1 {
		c.fail(span, "can't read local variable '%s' in its own initializer", name)
	}
	return slot, true
}

func (c *Compiler) addUpvalue(index int, isLocal bool) int {
	for i, u := range c.upvalues {
		if u.Index == index && u.IsLocal == isLocal {
			return i
		}
	}
	c.upvalues = append(c.upvalues, UpvalueDesc{Index: index, IsLocal: isLocal})
	return len(c.upvalues) - 1
}

func (c *Compiler) resolveUpvalue(name string) (int, bool) {
	if c.enclosing == nil {
		return -1, false
	}
	if slot, ok := resolveLocalIn(c.enclosing, name); ok {
		c.enclosing.locals[slot].Captured = true
		return c.addUpvalue(slot, true), true
	}
	if idx, ok := c.enclosing.resolveUpvalue(name); ok {
		return c.addUpvalue(idx, false), true
	}
	return -1, false
}

// ----- variable access -----

func (c *Compiler) emitGetVar(name string, span Span) {
	if slot, ok := c.resolveLocal(name, span); ok {
		c.emit(OpGetLocal, slot, span)
		return
	}
	if idx, ok := c.resolveUpvalue(name); ok {
		c.emit(OpGetUpvalue, idx, span)
		return
	}
	c.emit(OpGetGlobal, c.globalIndex(name), span)
}

func (c *Compiler) emitSetVar(name string, span Span) {
	if slot, ok := c.resolveLocal(name, span); ok {
		c.emit(OpSetLocal, slot, span)
		return
	}
	if idx, ok := c.resolveUpvalue(name); ok {
		c.emit(OpSetUpvalue, idx, span)
		return
	}
	idx := c.globalIndex(name)
	c.program.mutGlobals[idx] = true
	c.emit(OpSetGlobal, idx, span)
}

// ----- function compilation -----

func (c *Compiler) compileFunction(params []string, body []Stmt, name string, span Span) *VMFunction {
	return c.compileFunctionMode(params, body, name, span, 0)
}

// contractName is the name contract-violation messages use: "Type.method"
// for methods (matching --opt and --native), the plain name otherwise.
func (c *Compiler) compileFunctionContracts(params []string, body []Stmt, name, contractName string, span Span, reqs, enss []Expr) *VMFunction {
	child := newCompiler(c.program, c, fnFunction, name, span, c.prefix, c.file, c.dir)
	child.curRequires = reqs
	child.curEnsures = enss
	child.curFnName = contractName
	child.ensResultSlot = -1
	child.beginScope()
	child.addLocal("") // slot 0
	child.locals[0].Depth = child.scopeDepth
	for _, pn := range params {
		slot := child.addLocal(pn)
		child.locals[slot].Depth = child.scopeDepth
	}
	if len(enss) > 0 {
		slot := child.addLocal("result")
		child.locals[slot].Depth = child.scopeDepth
		child.ensResultSlot = slot
		child.emit(OpNil, 0, span)
	}
	child.function.NumParams = len(params)
	child.function.IsGenerator = ContainsYield(body)
	if child.function.IsGenerator {
		c.program.HasConcurrency = true
	}
	for _, req := range reqs {
		child.emitContractCheck(req, "requires")
	}
	child.compileFnBody(body)
	return child.finish()
}

func (c *Compiler) emitContractCheck(cond Expr, kind string) {
	sp := cond.GetSpan()
	c.compileExpr(cond)
	okJmp := c.emitJump(OpJumpIfTrue, sp)
	msg := fmt.Sprintf("contract violation in %s: %s failed: %s", c.curFnName, kind, ContractExprText(cond))
	c.emit(OpConstant, c.makeConstant(msg), sp)
	c.emit(OpThrow, 0, sp)
	c.patchJump(okJmp)
}

func (c *Compiler) emitEnsuresChecks(span Span) {
	if len(c.curEnsures) == 0 || c.ensResultSlot < 0 {
		return
	}
	c.emit(OpSetLocal, c.ensResultSlot, span)
	c.emit(OpPop, 0, span)
	for _, ens := range c.curEnsures {
		c.emitContractCheck(ens, "ensures")
	}
	c.emit(OpGetLocal, c.ensResultSlot, span)
}

func (c *Compiler) compileFunctionMode(params []string, body []Stmt, name string, span Span, matchDepth int) *VMFunction {
	child := newCompiler(c.program, c, fnFunction, name, span, c.prefix, c.file, c.dir)
	child.matchDepth = matchDepth
	child.beginScope()
	child.addLocal("") // slot 0
	child.locals[0].Depth = child.scopeDepth
	for _, pn := range params {
		slot := child.addLocal(pn)
		child.locals[slot].Depth = child.scopeDepth
	}
	child.function.NumParams = len(params)
	child.function.IsGenerator = ContainsYield(body)
	if child.function.IsGenerator {
		c.program.HasConcurrency = true
	}
	child.compileFnBody(body)
	return child.finish()
}

func (c *Compiler) compileFnBody(stmts []Stmt) {
	if len(stmts) == 0 {
		c.emit(OpNil, 0, Span{File: c.file})
		c.emitEnsuresChecks(Span{File: c.file})
		c.emit(OpReturn, 0, Span{File: c.file})
		return
	}
	for i, st := range stmts {
		last := i == len(stmts)-1
		if last {
			if es, ok := st.(*ExprStmt); ok {
				c.compileExpr(es.Expr)
				c.emitEnsuresChecks(st.GetSpan())
				c.emit(OpReturn, 0, st.GetSpan())
				return
			}
			c.compileStmt(st)
			c.emit(OpNil, 0, st.GetSpan())
			c.emitEnsuresChecks(st.GetSpan())
			c.emit(OpReturn, 0, st.GetSpan())
			return
		}
		c.compileStmt(st)
	}
}

// finish stamps upvalue info and returns the proto. Caller emits OpClosure +
// descriptor pseudo-instructions from proto.UpvalueDescs.
func (c *Compiler) finish() *VMFunction {
	c.function.Locals = c.maxLocals
	c.function.UpvalueDescs = append([]UpvalueDesc{}, c.upvalues...)
	c.function.UpvalCnt = len(c.upvalues)
	return c.function
}

func (c *Compiler) emitClosure(fn *VMFunction, span Span) {
	c.emit(OpClosure, c.makeConstant(fn), span)
	for _, u := range fn.UpvalueDescs {
		if u.IsLocal {
			c.emit(OpUpvalLocal, u.Index, span)
		} else {
			c.emit(OpUpvalUpvalue, u.Index, span)
		}
	}
}

// ----- top-level entry -----

func scanProgramFlags(p *Program, prog []Stmt) {
	var scanType func(t *TypeExpr)
	scanType = func(t *TypeExpr) {
		if t == nil {
			return
		}
		if t.Kind == TypFixedArray {
			p.HasFixedArrays = true
		}
		for _, a := range t.Args {
			scanType(a)
		}
	}
	var scanPat func(pat Pattern)
	scanPat = func(pat Pattern) {
		switch pt := pat.(type) {
		case *PatSome:
			scanPat(pt.Inner)
		case *PatOk:
			scanPat(pt.Inner)
		case *PatErr:
			scanPat(pt.Inner)
		case *PatList:
			for _, e := range pt.Elems {
				scanPat(e)
			}
		case *PatTuple:
			for _, e := range pt.Elems {
				scanPat(e)
			}
		case *PatStruct:
			for _, f := range pt.Fields {
				if f.Pat != nil {
					scanPat(f.Pat)
				}
			}
		case *PatEnum:
			for _, a := range pt.Args {
				scanPat(a)
			}
		}
	}
	var scanExpr func(e Expr)
	var scanStmts func(stmts []Stmt)
	scanExpr = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *ListLit:
			for _, el := range ex.Elems {
				scanExpr(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				scanExpr(el)
			}
		case *TryPropExpr:
			scanExpr(ex.Expr)
		case *DictLit:
			for i := range ex.Keys {
				scanExpr(ex.Keys[i])
				scanExpr(ex.Values[i])
			}
		case *BinaryExpr:
			scanExpr(ex.Left)
			scanExpr(ex.Right)
		case *UnaryExpr:
			scanExpr(ex.Expr)
		case *CallExpr:
			scanExpr(ex.Fn)
			for _, a := range ex.Args {
				scanExpr(a)
			}
		case *IndexExpr:
			scanExpr(ex.Obj)
			scanExpr(ex.Index)
		case *SliceExpr:
			scanExpr(ex.Obj)
			scanExpr(ex.Lo)
			scanExpr(ex.Hi)
		case *FieldExpr:
			scanExpr(ex.Obj)
		case *AssignExpr:
			scanExpr(ex.Target)
			scanExpr(ex.Value)
		case *IfExpr:
			scanExpr(ex.Cond)
			scanStmts(ex.Then)
			scanStmts(ex.Else)
		case *BlockExpr:
			scanStmts(ex.Stmts)
		case *FnExpr:
			for _, pr := range ex.Params {
				scanType(pr.Type)
			}
			scanType(ex.RetType)
			scanStmts(ex.Body)
		case *MatchExpr:
			scanExpr(ex.Scr)
			for _, arm := range ex.Arms {
				for _, pat := range arm.Patterns {
					scanPat(pat)
				}
				scanExpr(arm.Guard)
				scanExpr(arm.Body)
			}
		case *SpawnExpr:
			scanStmts(ex.Body)
		case *RecvExpr:
			scanExpr(ex.Ch)
		}
	}
	scanStmts = func(stmts []Stmt) {
		for _, st := range stmts {
			switch d := st.(type) {
			case *ExprStmt:
				scanExpr(d.Expr)
			case *LetStmt:
				scanType(d.Type)
				scanExpr(d.Value)
			case *LetTupleStmt:
				scanExpr(d.Value)
			case *FnDecl:
				for _, pr := range d.Params {
					scanType(pr.Type)
				}
				scanType(d.RetType)
				for _, r := range d.Requires {
					scanExpr(r)
				}
				for _, en := range d.Ensures {
					scanExpr(en)
				}
				scanStmts(d.Body)
			case *StructDecl:
				for _, f := range d.Fields {
					scanType(f.Type)
				}
			case *EnumDecl:
				for _, v := range d.Variants {
					for _, ft := range v.Fields {
						scanType(ft)
					}
				}
			case *InterfaceDecl:
				for _, m := range d.Methods {
					for _, pr := range m.Params {
						scanType(pr.Type)
					}
					scanType(m.RetType)
				}
			case *ImplDecl:
				for _, m := range d.Methods {
					if m.Name == "drop" {
						p.HasDrops = true
					}
					for _, pr := range m.Params {
						scanType(pr.Type)
					}
					scanType(m.RetType)
					for _, r := range m.Requires {
						scanExpr(r)
					}
					for _, en := range m.Ensures {
						scanExpr(en)
					}
					scanStmts(m.Body)
				}
			case *ImportStmt:
				if !StdlibNames[d.Path] {
					p.HasDrops = true
					p.HasFixedArrays = true
				}
			case *LinkDirectiveStmt:
				// metadata directive only
			case *ReturnStmt:
				scanExpr(d.Value)
			case *WhileStmt:
				scanExpr(d.Cond)
				scanStmts(d.Body)
			case *ForStmt:
				scanExpr(d.Iter)
				scanStmts(d.Body)
			case *UnsafeStmt:
				scanStmts(d.Body)
			case *YieldStmt:
				scanExpr(d.Value)
			case *DeferStmt:
				scanExpr(d.Expr)
			case *ThrowStmt:
				scanExpr(d.Value)
			case *TryStmt:
				scanStmts(d.Body)
				scanStmts(d.CatchBody)
				scanStmts(d.Finally)
			case *BlockStmt:
				scanStmts(d.Stmts)
			}
		}
	}
	scanStmts(prog)
}

func CompileProgram(prog []Stmt, file, dir string) (result *Program, err error) {
	defer func() {
		if r := recover(); r != nil {
			if ce, ok := r.(compileError); ok {
				err = ce
				result = nil
				return
			}
			panic(r)
		}
	}()
	p := &Program{
		Methods:      map[string]map[string]*VMFunction{},
		StructFields: map[string][]string{},
		moduleCache:  map[string]int{},
		mutGlobals:   map[int]bool{},
		defGlobals:   map[int]int{},
		// The entry file's permissions manifest (nil when absent);
		// intersected with any CLI/build-time sandbox at run time.
		Sandbox: manifestSandboxConfig(prog, file),
	}
	scanProgramFlags(p, prog)
	p.builtinNames = map[string]bool{"args": true}
	for name := range builtinValues() {
		p.internGlobal(name)
		p.builtinNames[name] = true
	}
	p.internGlobal("args")
	c := newCompiler(p, nil, fnScript, "", Span{File: file}, "", file, dir)
	c.isTop = true
	c.locals = append(c.locals, Local{Name: "", Depth: 0}) // slot 0 = script closure
	for _, st := range c.hoistForCompile(prog) {
		c.compileStmt(st)
	}
	c.emit(OpNil, 0, Span{File: file})
	c.emit(OpReturn, 0, Span{File: file})
	p.Script = c.finish()
	p.MutableGlobals = make([]bool, len(p.Globals))
	for idx := range p.mutGlobals {
		if idx >= 0 && idx < len(p.MutableGlobals) {
			p.MutableGlobals[idx] = true
		}
	}
	return p, nil
}

func AliasForImport(path, alias string) string {
	if alias != "" {
		return alias
	}
	base := filepath.Base(path)
	a := strings.TrimSuffix(base, filepath.Ext(base))
	if a == "" || a == "." {
		return "mod"
	}
	return a
}

// compileModuleFile compiles an imported file as a module; returns module index.
func (p *Program) compileModuleFile(absPath string) (int, error) {
	if idx, ok := p.moduleCache[absPath]; ok {
		return idx, nil
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return -1, err
	}
	prog, err := ParseSource(string(data), absPath)
	if err != nil {
		return -1, err
	}
	id := len(p.Modules)
	prefix := fmt.Sprintf("m%d:", id)
	p.Modules = append(p.Modules, ModuleInfo{Name: filepath.Base(absPath)})
	p.moduleCache[absPath] = id
	decls := map[string]bool{}
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			decls[d.Name] = true
		case *LetStmt:
			decls[d.Name] = true
		case *StructDecl:
			decls[d.Name] = true
		case *EnumDecl:
			decls[d.Name] = true
		case *ImportStmt:
			decls[AliasForImport(d.Path, d.Alias)] = true
		}
	}
	if p.modDecls == nil {
		p.modDecls = map[string]map[string]bool{}
	}
	p.modDecls[prefix] = decls
	c := newCompiler(p, nil, fnScript, "", Span{File: absPath}, prefix, absPath, filepath.Dir(absPath))
	c.isTop = true
	c.locals = append(c.locals, Local{Name: "", Depth: 0}) // slot 0 = script closure
	func() {
		defer func() {
			// compileErrors propagate via panic to CompileProgram's recover
		}()
		for _, st := range c.hoistForCompile(prog) {
			c.compileStmt(st)
		}
		c.emit(OpNil, 0, Span{File: absPath})
		c.emit(OpReturn, 0, Span{File: absPath})
		proto := c.finish()
		p.Modules[id].Proto = proto
		p.Modules[id].Exports = c.exports
	}()
	return id, nil
}

// ---------- Statements ----------

func (c *Compiler) compileStmts(stmts []Stmt) {
	for _, st := range stmts {
		c.compileStmt(st)
	}
}

// compileStmtsValue compiles stmts leaving exactly one value on the stack:
// the trailing expression's value, or nil.
func (c *Compiler) compileStmtsValue(stmts []Stmt, span Span) {
	if len(stmts) == 0 {
		c.emit(OpNil, 0, span)
		return
	}
	for i, st := range stmts {
		last := i == len(stmts)-1
		if last {
			if es, ok := st.(*ExprStmt); ok {
				c.compileExpr(es.Expr)
				return
			}
			c.compileStmt(st)
			c.emit(OpNil, 0, span)
			return
		}
		c.compileStmt(st)
	}
}

// emitFinallyInline emits inline copies of enclosing finally blocks
// (innermost first) for return/break/continue exit paths.
//
// minLoopDepth limits the unwinding to tries entered inside the loop
// being left: return passes 0 (leave every try in the function),
// break/continue pass len(c.loops) so a try that encloses the loop is
// left installed.
func (c *Compiler) emitFinallyInline(span Span, minLoopDepth int) {
	if len(c.finallyStack) == 0 {
		return
	}
	savedStack := append([]finallyCtx{}, c.finallyStack...)
	savedLocals := append([]Local{}, c.locals...)
	savedDepth := c.scopeDepth
	for i := len(savedStack) - 1; i >= 0; i-- {
		fc := savedStack[i]
		if fc.loopDepth < minLoopDepth {
			break
		}
		c.finallyStack = append([]finallyCtx{}, savedStack[:i]...)
		if fc.popHandler {
			c.emit(OpPopHandler, 0, span)
		}
		if fc.stmts == nil {
			continue
		}
		c.locals = append([]Local{}, savedLocals[:fc.localCount]...)
		c.scopeDepth = fc.scopeDepth
		c.compileFinallyBlock(fc.stmts, span)
		c.locals = append([]Local{}, savedLocals...)
		c.scopeDepth = savedDepth
	}
	c.locals = savedLocals
	c.scopeDepth = savedDepth
	c.finallyStack = savedStack
}

func (c *Compiler) emitClone(expr Expr, span Span) {
	if !c.program.HasFixedArrays {
		return
	}
	switch ex := expr.(type) {
	case *IntLit, *FloatLit, *BoolLit, *StringLit, *NilLit, *BinaryExpr:
		return
	case *UnaryExpr:
		if ex.Op == "-" || ex.Op == "!" || ex.Op == "~" {
			return
		}
	}
	c.emit(OpClone, 0, span)
}

type condJump struct {
	idx  int
	arg3 bool
}

func (c *Compiler) compileCondJumpFalse(cond Expr, span Span) []condJump {
	if be, ok := cond.(*BinaryExpr); ok {
		switch be.Op {
		case "&&":
			left := c.compileCondJumpFalse(be.Left, span)
			right := c.compileCondJumpFalse(be.Right, span)
			return append(left, right...)
		case "<", "<=":
			if ve, okL := be.Left.(*VarExpr); okL {
				if slot, okS := c.resolveLocal(ve.Name, span); okS && !c.locals[slot].Captured {
					opConst := OpJumpIfLocalGeConst
					opLocal := OpJumpIfLocalGeLocal
					if be.Op == "<=" {
						opConst = OpJumpIfLocalGtConst
						opLocal = OpJumpIfLocalGtLocal
					}
					if il, okR := be.Right.(*IntLit); okR && il.Val >= -1<<31 && il.Val <= (1<<31)-1 {
						idx := c.emit3(opConst, slot, int(il.Val), 0, span)
						return []condJump{{idx: idx, arg3: true}}
					}
					if vr, okR := be.Right.(*VarExpr); okR {
						if slotB, okSB := c.resolveLocal(vr.Name, span); okSB && !c.locals[slotB].Captured {
							idx := c.emit3(opLocal, slot, slotB, 0, span)
							return []condJump{{idx: idx, arg3: true}}
						}
					}
				}
			}
		}
	}
	if j, ok := c.tryFusedCmpJump(cond, span); ok {
		return []condJump{j}
	}
	c.compileExpr(cond)
	return []condJump{{idx: c.emitJump(OpJumpIfFalse, span)}}
}

func (c *Compiler) patchCondJumps(jumps []condJump) {
	for _, j := range jumps {
		if j.arg3 {
			c.patchJumpArg3(j.idx)
		} else {
			c.patchJump(j.idx)
		}
	}
}

func (c *Compiler) compileStmt(st Stmt) {
	span := st.GetSpan()
	switch d := st.(type) {
	case *ExprStmt:
		if ae, ok := d.Expr.(*AssignExpr); ok {
			if c.tryCompileFastLocalAssign(ae, true, span) {
				return
			}
			if ae.Op == "=" {
				if ve, ok2 := ae.Target.(*VarExpr); ok2 {
					if slot, ok3 := c.resolveLocal(ve.Name, span); ok3 {
						c.compileExpr(ae.Value)
						c.emitClone(ae.Value, span)
						c.emit(OpSetLocalPop, slot, span)
						return
					}
				}
			}
		}
		c.compileExpr(d.Expr)
		c.emit(OpPop, 0, span)
	case *LetStmt:
		if d.Value != nil {
			c.compileExpr(d.Value)
		} else {
			c.emit(OpNil, 0, span)
		}
		if d.Type != nil && d.Type.Kind == TypFixedArray {
			c.emit(OpToFixedArray, c.fixedArrayArg(d.Type), span)
		} else {
			c.emitClone(d.Value, span)
		}
		slot := c.declareVar(d.Name)
		if d.Const {
			if il, ok := d.Value.(*IntLit); ok {
				c.consTInts[d.Name] = int(il.Val)
			}
			if ue, ok := d.Value.(*UnaryExpr); ok && ue.Op == "-" {
				if il, ok2 := ue.Expr.(*IntLit); ok2 {
					c.consTInts[d.Name] = -int(il.Val)
				}
			}
		}
		c.defineVarFromStack(d.Name, slot, span)
	case *LetTupleStmt:
		tmpName := fmt.Sprintf("__tup_%d_%d", span.Line, span.Col)
		c.compileExpr(d.Value)
		tmpSlot := c.declareVar(tmpName)
		c.defineVarFromStack(tmpName, tmpSlot, span)
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			slot := c.declareVar(name)
			c.emitGetVar(tmpName, span)
			c.emit(OpTupleElem, i, span)
			c.emitClone(nil, span)
			c.defineVarFromStack(name, slot, span)
		}
	case *FnDecl:
		if d.Const {
			if c.constFns == nil {
				c.constFns = map[string]*FnDecl{}
			}
			c.constFns[d.Name] = d
		}
		params := make([]string, len(d.Params))
		for i, p := range d.Params {
			params[i] = p.Name
		}
		slot := c.declareVar(d.Name)
		fn := c.compileFunctionContracts(params, VoidBody(d.Body, d.RetType), d.Name, d.Name, span, d.Requires, d.Ensures)
		fn.Memo = d.Memo
		fn.MemoLimit = d.MemoLimit
		fn.MemoPolicy = d.MemoPolicy
		if d.Extern && d.Body == nil {
			fn.ExternNoBody = true
		}
		c.emitClosure(fn, span)
		c.defineVarFromStack(d.Name, slot, span)
	case *StructDecl:
		fields := make([]string, len(d.Fields))
		for i, f := range d.Fields {
			fields[i] = f.Name
		}
		c.program.StructFields[d.Name] = fields
		proto := &StructTypeVal{Name: d.Name, Fields: fields, FieldIdx: map[string]int{}}
		for i, fn := range fields {
			proto.FieldIdx[fn] = i
		}
		slot := c.declareVar(d.Name)
		c.emit(OpStructType, c.makeConstant(proto), span)
		c.defineVarFromStack(d.Name, slot, span)
	case *EnumDecl:
		et := &EnumTypeVal{Name: d.Name, VariantArity: map[string]int{}}
		for _, v := range d.Variants {
			et.Variants = append(et.Variants, v.Name)
			et.VariantArity[v.Name] = len(v.Fields)
		}
		slot := c.declareVar(d.Name)
		c.emit(OpEnumType, c.makeConstant(et), span)
		c.defineVarFromStack(d.Name, slot, span)
	case *InterfaceDecl:
		// erased at runtime; conformance is checked statically
	case *ImplDecl:
		if c.program.Methods[d.TypeName] == nil {
			c.program.Methods[d.TypeName] = map[string]*VMFunction{}
		}
		for _, m := range d.Methods {
			params := make([]string, len(m.Params))
			for i, p := range m.Params {
				params[i] = p.Name
			}
			fn := c.compileFunctionContracts(params, VoidBody(m.Body, m.RetType), m.Name, d.TypeName+"."+m.Name, m.GetSpan(), m.Requires, m.Ensures)
			c.program.Methods[d.TypeName][m.Name] = fn
		}
	case *ImportStmt:
		c.compileImport(d, span)
	case *LinkDirectiveStmt:
		// C linking directive handled by --opt build
	case *PermissionsStmt:
		// capability manifest: recorded in Program.Sandbox by CompileProgram
	case *ReturnStmt:
		if c.fnType == fnScript {
			c.fail(span, "'return' outside a function")
		}
		// tail-call optimization: plain-callee calls in tail position
		// replace the current frame instead of growing the stack
		if ce, ok := d.Value.(*CallExpr); ok && ce.DynWant() == nil {
			_, isField := ce.Fn.(*FieldExpr)
			hasNamed := false
			for _, n := range ce.ArgNames {
				if n != "" {
					hasNamed = true
				}
			}
			// never inside a try: the callee must run under the handler
			// and before any finally. (Pending defers are checked by the
			// VM at run time, see OpTailCall.)
			if !isField && !hasNamed && len(c.curEnsures) == 0 && !c.function.Memo &&
				len(c.finallyStack) == 0 {
				c.compileExpr(ce.Fn)
				for _, a := range ce.Args {
					c.compileExpr(a)
					c.emitClone(a, span)
				}
				c.emit(OpTailCall, len(ce.Args), span)
				// reached only when the VM declines the tail call because
				// the frame has pending defers (it then makes a plain call)
				c.emit(OpReturn, 0, span)
				return
			}
		}
		if d.Value != nil && len(c.curEnsures) == 0 && len(c.finallyStack) == 0 && !c.program.HasFixedArrays {
			if ve, ok := d.Value.(*VarExpr); ok && ve.DynWant() == nil {
				if slot, ok2 := c.resolveLocal(ve.Name, span); ok2 {
					c.emit(OpReturnLocal, slot, span)
					return
				}
			}
		}
		if d.Value != nil {
			c.compileExpr(d.Value)
		} else {
			c.emit(OpNil, 0, span)
		}
		c.emitClone(d.Value, span)
		c.emitEnsuresChecks(span)
		c.emitFinallyInline(span, 0)
		c.emit(OpReturn, 0, span)
	case *WhileStmt:
		c.compileWhile(d, span)
	case *ForStmt:
		c.compileFor(d, span)
	case *BreakStmt:
		if len(c.loops) == 0 {
			c.fail(span, "'break' outside a loop")
		}
		ctx := c.loops[len(c.loops)-1]
		c.emitFinallyInline(span, len(c.loops))
		// a closure compiled later in the body may capture a local this
		// break pops (it is not yet marked Captured): close them all here
		c.emit(OpCloseKeep, ctx.entryCount, span)
		c.popLocalsAbove(ctx.entryCount, span)
		j := c.emitJump(OpJump, span)
		ctx.breaks = append(ctx.breaks, j)
	case *ContinueStmt:
		if len(c.loops) == 0 {
			c.fail(span, "'continue' outside a loop")
		}
		ctx := c.loops[len(c.loops)-1]
		c.emitFinallyInline(span, len(c.loops))
		c.emit(OpCloseKeep, ctx.bodyCount, span) // see BreakStmt
		c.popLocalsAbove(ctx.bodyCount, span)
		if ctx.isFor {
			j := c.emitJump(OpJump, span)
			ctx.continues = append(ctx.continues, j)
		} else {
			c.emitLoop(ctx.startIP, span)
		}
	case *UnsafeStmt:
		c.beginScope()
		c.compileStmts(d.Body)
		c.endScope(span)
	case *YieldStmt:
		c.compileExpr(d.Value)
		c.emit(OpYield, 0, span)
	case *DeferStmt:
		c.compileDefer(d, span)
	case *ThrowStmt:
		c.compileExpr(d.Value)
		c.emit(OpThrow, 0, span)
	case *TryStmt:
		c.compileTry(d, span)
	case *BlockStmt:
		c.beginScope()
		c.compileStmts(d.Stmts)
		c.endScope(span)
	default:
		c.fail(span, "internal error: unhandled statement %T", st)
	}
}

func (c *Compiler) compileWhile(d *WhileStmt, span Span) {
	start := c.here()
	exits := c.compileCondJumpFalse(d.Cond, span)
	entryCount := len(c.locals)
	c.beginScope()
	ctx := &loopCtx{startIP: start, entryCount: entryCount, bodyCount: len(c.locals), scopeDepth: c.scopeDepth}
	c.loops = append(c.loops, ctx)
	c.compileStmts(d.Body)
	c.loops = c.loops[:len(c.loops)-1]
	c.endScope(span)
	c.emitLoop(start, span)
	c.patchCondJumps(exits)
	for _, b := range ctx.breaks {
		c.patchJump(b)
	}
}

func (c *Compiler) compileFor(d *ForStmt, span Span) {
	// Fast path: counting loop for  a..b / a..=b / range(a, b) — no list built.
	if call, ok := d.Iter.(*CallExpr); ok {
		if ve, ok := call.Fn.(*VarExpr); ok && len(call.Args) == 2 {
			if ve.Name == "__range" || ve.Name == "range" {
				c.compileRangeFor(d, call, false, span)
				return
			}
			if ve.Name == "__range_incl" {
				c.compileRangeFor(d, call, true, span)
				return
			}
		}
	}
	entryCount := len(c.locals)
	c.beginScope()
	c.compileExpr(d.Iter)
	collSlot := c.addLocal("__coll")
	c.locals[collSlot].Depth = c.scopeDepth
	iterSlot := c.addLocal("__it")
	c.emit(OpGetLocal, collSlot, span)
	c.emit(OpMakeIter, 0, span)
	c.locals[iterSlot].Depth = c.scopeDepth

	start := c.here()
	// OpIterNextLocal pushes the next element (it lands directly in the var
	// slot) or jumps to the exit when the iterator is exhausted.
	exitJump := c.emit3(OpIterNextLocal, iterSlot, 0, 0, span)
	// loop var lives in the per-iteration body scope so closures capture a
	// fresh binding each iteration (closed by endScope below).
	bodyCount := len(c.locals)
	c.beginScope()
	varSlot := c.addLocal(d.Var)
	c.locals[varSlot].Depth = c.scopeDepth
	ctx := &loopCtx{startIP: start, entryCount: entryCount, bodyCount: bodyCount, scopeDepth: c.scopeDepth, isFor: false}
	c.loops = append(c.loops, ctx)
	c.compileStmts(d.Body)
	c.loops = c.loops[:len(c.loops)-1]
	c.endScope(span)
	c.emitLoop(start, span)
	c.chunk().Code[exitJump].Arg2 = int32(c.here() - (exitJump + 1))
	c.endScope(span)
	for _, b := range ctx.breaks {
		c.patchJump(b)
	}
}

// compileRangeFor compiles `for x in lo..hi` (or ..=) as a counting loop,
// or as parallel chunks when d.Parallel is set.
func (c *Compiler) compileRangeFor(d *ForStmt, call *CallExpr, inclusive bool, span Span) {
	if d.Parallel && !bodyHasReturn(d.Body) {
		c.program.HasParFor = true
		c.program.HasConcurrency = true
		c.compileExpr(call.Args[0])
		c.compileExpr(call.Args[1])
		child := newCompiler(c.program, c, fnFunction, "<par>", span, c.prefix, c.file, c.dir)
		child.beginScope()
		child.addLocal("") // slot 0
		child.locals[0].Depth = child.scopeDepth
		loSlot := child.addLocal("__par_lo")
		child.locals[loSlot].Depth = child.scopeDepth
		hiSlot := child.addLocal("__par_hi")
		child.locals[hiSlot].Depth = child.scopeDepth
		child.function.NumParams = 2
		synthCall := &CallExpr{
			Fn:   &VarExpr{Name: "__range"},
			Args: []Expr{&VarExpr{Name: "__par_lo"}, &VarExpr{Name: "__par_hi"}},
		}
		synthFor := &ForStmt{
			Var:      d.Var,
			Iter:     synthCall,
			Body:     d.Body,
			Parallel: false,
		}
		synthFor.Pos = span
		child.compileRangeFor(synthFor, synthCall, false, span)
		child.emit(OpNil, 0, span)
		child.emit(OpReturn, 0, span)
		workerFn := child.finish()
		c.emitClosure(workerFn, span)
		inclArg := 0
		if inclusive {
			inclArg = 1
		}
		c.emit(OpParFor, inclArg, span)
		return
	}
	if !bodyMayCapture(d.Body, d.Var) {
		entryCount := len(c.locals)
		c.beginScope()
		varName := d.Var
		if varName == "_" {
			varName = "__for_idx"
		}
		c.compileExpr(call.Args[0])
		varSlot := c.addLocal(varName)
		c.locals[varSlot].Depth = c.scopeDepth
		c.compileExpr(call.Args[1])
		hiSlot := c.addLocal("__hi")
		c.locals[hiSlot].Depth = c.scopeDepth

		initOp := OpForRangeInit
		stepOp := OpForRangeStep
		if inclusive {
			initOp = OpForRangeInitIncl
			stepOp = OpForRangeStepIncl
		}
		initIdx := c.emit3(initOp, varSlot, hiSlot, 0, span)
		loopStart := c.here()
		bodyCount := len(c.locals)
		c.beginScope()
		ctx := &loopCtx{startIP: loopStart, entryCount: entryCount, bodyCount: bodyCount, scopeDepth: c.scopeDepth, isFor: true}
		c.loops = append(c.loops, ctx)
		c.compileStmts(d.Body)
		c.loops = c.loops[:len(c.loops)-1]
		c.endScope(span)
		for _, cj := range ctx.continues {
			c.patchJump(cj)
		}
		backOff := (c.here() + 1) - loopStart
		c.emit3(stepOp, varSlot, hiSlot, backOff, span)
		c.patchJumpArg3(initIdx)
		c.endScope(span)
		for _, b := range ctx.breaks {
			c.patchJump(b)
		}
		return
	}
	entryCount := len(c.locals)
	c.beginScope()
	c.compileExpr(call.Args[0])
	loSlot := c.addLocal("__lo")
	c.locals[loSlot].Depth = c.scopeDepth
	c.compileExpr(call.Args[1])
	hiSlot := c.addLocal("__hi")
	c.locals[hiSlot].Depth = c.scopeDepth
	c.emit(OpGetLocal, loSlot, span)
	curSlot := c.addLocal("__cur")
	c.locals[curSlot].Depth = c.scopeDepth

	start := c.here()
	c.emit(OpGetLocal, curSlot, span)
	c.emit(OpGetLocal, hiSlot, span)
	if inclusive {
		c.emit(OpLessEq, 0, span)
	} else {
		c.emit(OpLess, 0, span)
	}
	exitJump := c.emitJump(OpJumpIfFalse, span)
	// loop var in the per-iteration body scope (fresh capture each iteration)
	bodyCount := len(c.locals)
	c.beginScope()
	varSlot := c.addLocal(d.Var)
	c.locals[varSlot].Depth = c.scopeDepth
	// the counter value lands directly in the var slot
	c.emit(OpGetLocal, curSlot, span)
	ctx := &loopCtx{startIP: start, entryCount: entryCount, bodyCount: bodyCount, scopeDepth: c.scopeDepth, isFor: true}
	c.loops = append(c.loops, ctx)
	c.compileStmts(d.Body)
	c.loops = c.loops[:len(c.loops)-1]
	c.endScope(span)
	for _, cj := range ctx.continues {
		c.patchJump(cj)
	}
	c.emit(OpGetLocal, curSlot, span)
	c.emit(OpConstant, c.makeConstant(int64(1)), span)
	c.emit(OpAdd, 0, span)
	c.emit(OpSetLocal, curSlot, span)
	c.emit(OpPop, 0, span)
	c.emitLoop(start, span)
	c.patchJump(exitJump)
	c.endScope(span)
	for _, b := range ctx.breaks {
		c.patchJump(b)
	}
}

func bodyHasReturn(stmts []Stmt) bool {
	found := false
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil || found {
			return
		}
		switch ex := e.(type) {
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, a := range ex.Arms {
				walkE(a.Guard)
				walkE(a.Body)
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			if found {
				return
			}
			switch d := st.(type) {
			case *ReturnStmt:
				found = true
			case *ExprStmt:
				walkE(d.Expr)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
	return found
}

func bodyMayCapture(stmts []Stmt, _ string) bool {
	found := false
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil || found {
			return
		}
		switch ex := e.(type) {
		case *FnExpr, *SpawnExpr:
			found = true
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			if ex.Op == "&" || ex.Op == "&mut" {
				found = true
				return
			}
			walkE(ex.Expr)
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, a := range ex.Arms {
				walkE(a.Guard)
				walkE(a.Body)
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			if found {
				return
			}
			switch d := st.(type) {
			case *FnDecl:
				found = true
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *DeferStmt:
				found = true
			case *YieldStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				if d.Parallel {
					found = true
					return
				}
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
	return found
}

func (c *Compiler) compileFinallyBlock(stmts []Stmt, span Span) {
	c.beginScope()
	c.compileStmts(stmts)
	c.endScope(span)
}

func (c *Compiler) compileTry(d *TryStmt, span Span) {
	hasCatch := d.HasCatchClause()
	hasFinally := d.HasFinallyClause()
	if !hasCatch && !hasFinally {
		c.beginScope()
		c.compileStmts(d.Body)
		c.endScope(span)
		return
	}
	entryLocals := len(c.locals)
	entryDepth := c.scopeDepth
	handlerPos := c.emit(OpPushHandler, 0, span)
	c.beginScope()
	// always tracked, finally or not: every early exit (return/break/
	// continue) out of the body must pop this try's handler
	c.finallyStack = append(c.finallyStack, finallyCtx{stmts: d.Finally, popHandler: true, localCount: entryLocals, scopeDepth: entryDepth, loopDepth: len(c.loops)})
	c.compileStmts(d.Body)
	c.finallyStack = c.finallyStack[:len(c.finallyStack)-1]
	c.endScope(span)
	c.emit(OpPopHandler, 0, span)
	if hasFinally {
		c.compileFinallyBlock(d.Finally, span)
	}
	endJump := c.emitJump(OpJump, span)
	catchIP := c.here()
	c.chunk().Code[handlerPos].Arg = int32(catchIP)
	if hasCatch {
		c.beginScope()
		catchName := d.CatchVar
		if catchName == "" {
			catchName = "\x00err"
		}
		slot := c.addLocal(catchName)
		c.locals[slot].Depth = c.scopeDepth
		// tracked even without finally so `return f()` in a catch body is
		// not tail-called (keeps "inside a try" uniform across backends)
		c.finallyStack = append(c.finallyStack, finallyCtx{stmts: d.Finally, popHandler: false, localCount: entryLocals, scopeDepth: entryDepth, loopDepth: len(c.loops)})
		c.compileStmts(d.CatchBody)
		c.finallyStack = c.finallyStack[:len(c.finallyStack)-1]
		c.endScope(span)
		if hasFinally {
			c.compileFinallyBlock(d.Finally, span)
		}
	} else {
		// finally-only: run finally, then rethrow the caught value
		c.beginScope()
		slot := c.addLocal("\x00err")
		c.locals[slot].Depth = c.scopeDepth
		c.compileFinallyBlock(d.Finally, span)
		c.emit(OpGetLocal, slot, span)
		c.emit(OpRethrow, 0, span)
		c.endScope(span)
	}
	c.patchJump(endJump)
}

func (c *Compiler) compileImport(d *ImportStmt, span Span) {
	alias := AliasForImport(d.Path, d.Alias)
	slot := c.declareVar(alias)
	if d.Path == "net" || d.Path == "http" {
		c.program.HasSpawn = true
		c.program.HasConcurrency = true
	}
	if StdlibNames[d.Path] {
		c.emit(OpImportStd, c.makeConstant(d.Path), span)
	} else {
		path := ResolveImportPath(d.Path, c.dir)
		abs, err := filepath.Abs(path)
		if err != nil {
			abs = path
		}
		idx, err := c.program.compileModuleFile(abs)
		if err != nil {
			c.fail(span, "import %q: %v", d.Path, err)
		}
		c.emit(OpImportModule, idx, span)
		c.emit(OpFinishImport, idx, span)
	}
	c.defineVarFromStack(alias, slot, span)
}

// ---------- Expressions ----------

func (c *Compiler) compileExpr(e Expr) {
	c.compileExprInner(e)
	if t := e.DynWant(); t != nil {
		c.emit(OpDynCheck, c.makeConstant(t), e.GetSpan())
	}
}

func (c *Compiler) compileExprInner(e Expr) {
	span := e.GetSpan()
	switch ex := e.(type) {
	case *IntLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *FloatLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *StringLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *BoolLit:
		if ex.Val {
			c.emit(OpTrue, 0, span)
		} else {
			c.emit(OpFalse, 0, span)
		}
	case *NilLit:
		c.emit(OpNil, 0, span)
	case *ListLit:
		for _, el := range ex.Elems {
			c.compileExpr(el)
		}
		c.emit(OpBuildList, len(ex.Elems), span)
	case *TupleLit:
		for _, el := range ex.Elems {
			c.compileExpr(el)
			c.emitClone(el, span)
		}
		c.emit(OpBuildTuple, len(ex.Elems), span)
	case *TryPropExpr:
		c.compileExpr(ex.Expr)
		onOpt := 0
		if ex.OnOption {
			onOpt = 1
		}
		c.emit(OpTryProp, onOpt, span)
	case *DictLit:
		for i, k := range ex.Keys {
			c.compileExpr(k)
			c.compileExpr(ex.Values[i])
		}
		c.emit(OpBuildMap, len(ex.Keys), span)
	case *VarExpr:
		c.emitGetVar(ex.Name, span)
	case *BinaryExpr:
		c.compileBinary(ex, span)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			mutBit := 0
			if ex.Op == "&mut" {
				mutBit = 1
			}
			if ve, ok := ex.Expr.(*VarExpr); ok {
				if slot, ok2 := c.resolveLocal(ve.Name, span); ok2 {
					c.emit(OpMakeLocalRef, (slot<<1)|mutBit, span)
					return
				}
				if idx, ok2 := c.resolveUpvalue(ve.Name); ok2 {
					c.emit(OpMakeUpvalRef, (idx<<1)|mutBit, span)
					return
				}
				idx := c.globalIndex(ve.Name)
				if mutBit == 1 {
					c.program.mutGlobals[idx] = true
				}
				c.emit(OpMakeGlobalRef, (idx<<1)|mutBit, span)
				return
			}
			if ix, ok := ex.Expr.(*IndexExpr); ok {
				// a reference to a list/array element reads and writes the
				// element in place (see ElemRef)
				c.compileExpr(ix.Obj)
				c.compileExpr(ix.Index)
				c.emit(OpMakeIndexRef, mutBit, span)
				return
			}
			if fe, ok := ex.Expr.(*FieldExpr); ok {
				// a reference to a struct field reads/writes the field
				// in place on the struct value
				c.compileExpr(fe.Obj)
				c.emit(OpMakeFieldRef, c.nameConstant(fe.Name)<<1|mutBit, span)
				return
			}
			c.compileExpr(ex.Expr)
			c.emit(OpMakeCellRef, mutBit, span)
			return
		}
		c.compileExpr(ex.Expr)
		if ex.Op == "*" {
			c.emit(OpDeref, 0, span)
		} else if ex.Op == "-" {
			c.emit(OpNegate, 0, span)
		} else if ex.Op == "~" {
			c.emit(OpBitNot, 0, span)
		} else {
			c.emit(OpNot, 0, span)
		}
	case *CallExpr:
		c.compileCall(ex, span)
	case *IndexExpr:
		c.compileExpr(ex.Obj)
		c.compileExpr(ex.Index)
		c.emit(OpIndex, 0, span)
	case *SliceExpr:
		c.compileExpr(ex.Obj)
		if ex.Lo != nil {
			c.compileExpr(ex.Lo)
		} else {
			c.emit(OpNil, 0, span)
		}
		if ex.Hi != nil {
			c.compileExpr(ex.Hi)
		} else {
			c.emit(OpNil, 0, span)
		}
		c.emit(OpSlice, 0, span)
	case *FieldExpr:
		c.compileField(ex, span)
	case *AssignExpr:
		c.compileAssign(ex, span)
	case *IfExpr:
		jfs := c.compileCondJumpFalse(ex.Cond, span)
		c.beginScope()
		c.compileStmtsValue(ex.Then, span)
		c.endScopeKeepValue(span)
		jend := c.emitJump(OpJump, span)
		c.patchCondJumps(jfs)
		if ex.Else != nil {
			c.beginScope()
			c.compileStmtsValue(ex.Else, span)
			c.endScopeKeepValue(span)
		} else {
			c.emit(OpNil, 0, span)
		}
		c.patchJump(jend)
	case *BlockExpr:
		c.beginScope()
		c.compileStmtsValue(ex.Stmts, span)
		c.endScopeKeepValue(span)
	case *FnExpr:
		params := make([]string, len(ex.Params))
		for i, p := range ex.Params {
			params[i] = p.Name
		}
		fnDepth := 0
		if ex.MatchWrapper {
			fnDepth = c.matchDepth + 1
		}
		if ex.Name != "" {
			slot := c.declareVar(ex.Name)
			fn := c.compileFunctionMode(params, VoidBody(ex.Body, ex.RetType), ex.Name, span, fnDepth)
			c.emitClosure(fn, span)
			wasGlobal := c.scopeDepth == 0
			c.defineVarFromStack(ex.Name, slot, span)
			if wasGlobal {
				c.emitGetVar(ex.Name, span)
			}
			return
		}
		fn := c.compileFunctionMode(params, VoidBody(ex.Body, ex.RetType), "", span, fnDepth)
		c.emitClosure(fn, span)
	case *MatchExpr:
		if ex.Desugared {
			c.compileMatch(ex, span)
			return
		}
		// Desugar to an IIFE so the scrutinee lives in a fresh frame where
		// the locals/stack invariant holds regardless of where the match
		// appears (the parser-level checker still sees the MatchExpr).
		// `return` statements inside arms target the enclosing function:
		// they are rewritten to return a sentinel, unwrapped at this site.
		arms, loopCtl := transformMatchArms(ex.Arms)
		inner := &MatchExpr{Scr: &VarExpr{Name: "__m_scrut"}, Arms: arms, Desugared: true}
		inner.Pos = span
		if ve, ok := inner.Scr.(*VarExpr); ok {
			ve.Pos = span
		}
		ret := &ReturnStmt{Value: inner}
		ret.Pos = span
		fn := &FnExpr{
			MatchWrapper: true,
			Params:       []Param{{Name: "__m_scrut", Pos: span}},
			Body:         []Stmt{ret},
		}
		fn.Pos = span
		call := &CallExpr{Fn: fn, Args: []Expr{ex.Scr}}
		call.Pos = span
		inMatch := c.matchDepth > 0
		c.compileExpr(call)
		// sentinel check: result is on the stack
		j1 := c.emitJump(OpJumpIfRet, span)
		jb, jc := -1, -1
		if loopCtl {
			// `break` / `continue` in an arm, for a loop outside the match
			jb = c.emitJump(OpJumpIfBreakSig, span)
			jc = c.emitJump(OpJumpIfContSig, span)
		}
		jend := c.emitJump(OpJump, span)
		c.patchJump(j1)
		c.emit(OpUnwrapRet, 0, span)
		if inMatch {
			// inside another match wrapper: re-wrap and return sentinel
			c.emit(OpGetGlobal, c.globalIndex("__vanta_ret"), span)
			c.emit(OpSwap, 0, span)
			c.emit(OpCall, 1, span)
		}
		c.emit(OpReturn, 0, span)
		if loopCtl {
			c.patchJump(jb)
			c.emitLoopSignalExit(true, span)
			c.patchJump(jc)
			c.emitLoopSignalExit(false, span)
		}
		c.patchJump(jend)
	case *SpawnExpr:
		c.program.HasSpawn = true
		c.program.HasConcurrency = true
		fn := c.compileFunction(nil, ex.Body, "", span)
		c.emitClosure(fn, span)
		c.emit(OpSpawn, 0, span)
	case *RecvExpr:
		c.compileExpr(ex.Ch)
		c.emit(OpRecv, 0, span)
	default:
		c.fail(span, "internal error: unhandled expression %T", e)
	}
}

func (c *Compiler) compileField(ex *FieldExpr, span Span) {
	c.compileExpr(ex.Obj)
	if ex.Optional {
		jn := c.emitJump(OpJumpIfNone, span)
		c.emit(OpUnwrapOpt, 0, span)
		c.emit(OpGetField, c.nameConstant(ex.Name), span)
		jend := c.emitJump(OpJump, span)
		c.patchJump(jn)
		c.patchJump(jend)
		return
	}
	c.emit(OpGetField, c.nameConstant(ex.Name), span)
}

func (c *Compiler) compileBinary(ex *BinaryExpr, span Span) {
	switch ex.Op {
	case "&&":
		c.compileExpr(ex.Left)
		c.emit(OpDup, 0, span)
		jf := c.emitJump(OpJumpIfFalse, span)
		c.emit(OpPop, 0, span)
		c.compileExpr(ex.Right)
		c.emit(OpToBool, 0, span)
		jend := c.emitJump(OpJump, span)
		c.patchJump(jf)
		c.emit(OpPop, 0, span)
		c.emit(OpFalse, 0, span)
		c.patchJump(jend)
		return
	case "||":
		c.compileExpr(ex.Left)
		c.emit(OpDup, 0, span)
		jt := c.emitJump(OpJumpIfTrue, span)
		c.emit(OpPop, 0, span)
		c.compileExpr(ex.Right)
		c.emit(OpToBool, 0, span)
		jend := c.emitJump(OpJump, span)
		c.patchJump(jt)
		c.emit(OpPop, 0, span)
		c.emit(OpTrue, 0, span)
		c.patchJump(jend)
		return
	case "??":
		c.compileExpr(ex.Left)
		jn := c.emitJump(OpJumpIfNone, span)
		c.emit(OpUnwrapOpt, 0, span)
		jend := c.emitJump(OpJump, span)
		c.patchJump(jn)
		c.emit(OpPop, 0, span)
		c.compileExpr(ex.Right)
		c.patchJump(jend)
		return
	case "<-":
		c.compileExpr(ex.Left)
		c.compileExpr(ex.Right)
		c.emit(OpSend, 0, span)
		return
	}
	if ex.Op == "+" || ex.Op == "-" {
		if ve, ok := ex.Left.(*VarExpr); ok {
			if slot, ok2 := c.resolveLocal(ve.Name, span); ok2 && !c.locals[slot].Captured {
				if il, ok3 := ex.Right.(*IntLit); ok3 && !(ex.Op == "-" && il.Val == math.MinInt64) {
					delta := il.Val
					subFlag := 0
					if ex.Op == "-" {
						delta = -delta
						subFlag = 1
					}
					if delta >= -1<<31 && delta <= (1<<31)-1 {
						c.emit3(OpLocalAddConst, slot, int(delta), subFlag, span)
						return
					}
				}
			}
		}
	}
	if c.tryFusedBinary(ex, span) {
		return
	}
	c.compileExpr(ex.Left)
	c.compileExpr(ex.Right)
	switch ex.Op {
	case "+":
		c.emit(OpAdd, 0, span)
	case "-":
		c.emit(OpSubtract, 0, span)
	case "*":
		c.emit(OpMultiply, 0, span)
	case "/":
		c.emit(OpDivide, 0, span)
	case "%":
		c.emit(OpModulo, 0, span)
	case "**":
		c.emit(OpPower, 0, span)
	case "==":
		c.emit(OpEqual, 0, span)
	case "!=":
		c.emit(OpEqual, 0, span)
		c.emit(OpNot, 0, span)
	case "<":
		c.emit(OpLess, 0, span)
	case "<=":
		c.emit(OpLessEq, 0, span)
	case ">":
		c.emit(OpGreater, 0, span)
	case ">=":
		c.emit(OpGreaterEq, 0, span)
	case "in":
		c.emit(OpIn, 0, span)
	case "&":
		c.emit(OpBitAnd, 0, span)
	case "|":
		c.emit(OpBitOr, 0, span)
	case "^":
		c.emit(OpBitXor, 0, span)
	case "<<":
		c.emit(OpShl, 0, span)
	case ">>":
		c.emit(OpShr, 0, span)
	default:
		c.fail(span, "unknown operator %s", ex.Op)
	}
}

func (c *Compiler) compileCall(ex *CallExpr, span Span) {
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		c.compileExpr(fe.Obj)
		if fe.Optional {
			jn := c.emitJump(OpJumpIfNone, span)
			c.emit(OpUnwrapOpt, 0, span)
			for _, a := range ex.Args {
				c.compileExpr(a)
				c.emitClone(a, span)
			}
			c.emit(OpCallMethod, c.nameConstant(fe.Name)<<16|len(ex.Args), span)
			jend := c.emitJump(OpJump, span)
			c.patchJump(jn)
			c.patchJump(jend)
			return
		}
		hasNamed := false
		for _, n := range ex.ArgNames {
			if n != "" {
				hasNamed = true
			}
		}
		if hasNamed {
			// struct construction via field: replace recv with member value
			c.emit(OpGetField, c.nameConstant(fe.Name), span)
			for _, a := range ex.Args {
				c.compileExpr(a)
				c.emitClone(a, span)
			}
			names := make([]string, len(ex.ArgNames))
			copy(names, ex.ArgNames)
			c.emit(OpCallStructNames, c.makeConstant(names), span)
			return
		}
		for _, a := range ex.Args {
			c.compileExpr(a)
			c.emitClone(a, span)
		}
		if fe.OptRecv {
			c.emit(OpCallOptMethod, c.nameConstant(fe.Name)<<16|len(ex.Args), span)
			return
		}
		c.emit(OpCallMethod, c.nameConstant(fe.Name)<<16|len(ex.Args), span)
		return
	}
	hasNamed := false
	for _, n := range ex.ArgNames {
		if n != "" {
			hasNamed = true
		}
	}
	if !hasNamed {
		if ve, ok := ex.Fn.(*VarExpr); ok {
			if _, isLocal := c.resolveLocal(ve.Name, span); !isLocal {
				if _, isUpval := c.resolveUpvalue(ve.Name); !isUpval {
					for _, a := range ex.Args {
						c.compileExpr(a)
						c.emitClone(a, span)
					}
					c.emit3(OpCallGlobal, c.globalIndex(ve.Name), len(ex.Args), 0, span)
					return
				}
			}
		}
	}
	c.compileExpr(ex.Fn)
	for _, a := range ex.Args {
		c.compileExpr(a)
		c.emitClone(a, span)
	}
	if hasNamed {
		names := make([]string, len(ex.ArgNames))
		copy(names, ex.ArgNames)
		c.emit(OpCallStructNames, c.makeConstant(names), span)
		return
	}
	c.emit(OpCall, len(ex.Args), span)
}

// DumpChunk renders a chunk for debugging (VANTA_DIS=1).
func DumpChunk(ch *Chunk, indent string, sb *strings.Builder) {
	for i, ins := range ch.Code {
		arg := ""
		if ins.Op == OpCallMethod {
			if idx := int(ins.Arg >> 16); idx >= 0 && idx < len(ch.Constants) {
				arg = fmt.Sprintf(" ; %v argc=%d", ch.Constants[idx], ins.Arg&0xffff)
			}
		} else if int(ins.Arg) >= 0 && int(ins.Arg) < len(ch.Constants) {
			switch ins.Op {
			case OpConstant, OpGetField, OpSetField, OpCallStructNames, OpJumpIfNotStructName, OpImportStd:
				arg = fmt.Sprintf(" ; %v", ch.Constants[ins.Arg])
			}
		}
		fmt.Fprintf(sb, "%s%4d op=%d arg=%d%s\n", indent, i, ins.Op, ins.Arg, arg)
	}
	seen := map[*VMFunction]bool{}
	for _, cnst := range ch.Constants {
		if fn, ok := cnst.(*VMFunction); ok && !seen[fn] {
			seen[fn] = true
			fmt.Fprintf(sb, "%s-- fn %s (params=%d) --\n", indent, fn.Name, fn.NumParams)
			DumpChunk(fn.Chunk, indent+"  ", sb)
		}
	}
}

func (c *Compiler) tryCompileFastLocalAssign(ex *AssignExpr, isStmt bool, span Span) bool {
	if ex.Op != "+=" && ex.Op != "-=" {
		return false
	}
	ve, ok := ex.Target.(*VarExpr)
	if !ok {
		return false
	}
	slot, ok2 := c.resolveLocal(ve.Name, span)
	if !ok2 || c.locals[slot].Captured {
		return false
	}
	stmtFlag := 0
	if isStmt {
		stmtFlag = 1
	}
	if il, ok3 := ex.Value.(*IntLit); ok3 {
		delta := il.Val
		if ex.Op == "-=" {
			delta = -delta
		}
		if delta >= -1<<31 && delta <= (1<<31)-1 {
			c.emit3(OpAddLocalConst, slot, int(delta), stmtFlag, span)
			return true
		}
	}
	if ex.Op == "+=" {
		c.compileExpr(ex.Value)
		c.emit3(OpAddLocal, slot, stmtFlag, 0, span)
		return true
	}
	return false
}

func (c *Compiler) compileAssign(ex *AssignExpr, span Span) {
	if c.tryCompileFastLocalAssign(ex, false, span) {
		return
	}
	compound := ex.Op != "="
	binaryOp := func() Opcode {
		switch ex.Op {
		case "+=":
			return OpAdd
		case "-=":
			return OpSubtract
		case "*=":
			return OpMultiply
		case "/=":
			return OpDivide
		case "%=":
			return OpModulo
		case "**=":
			return OpPower
		case "&=":
			return OpBitAnd
		case "|=":
			return OpBitOr
		case "^=":
			return OpBitXor
		case "<<=":
			return OpShl
		case ">>=":
			return OpShr
		}
		return OpAdd
	}
	switch tgt := ex.Target.(type) {
	case *VarExpr:
		if compound {
			c.emitGetVar(tgt.Name, span)
			c.compileExpr(ex.Value)
			c.emit(binaryOp(), 0, span)
			c.emitSetVar(tgt.Name, span)
			return
		}
		c.compileExpr(ex.Value)
		c.emitClone(ex.Value, span)
		c.emitSetVar(tgt.Name, span)
	case *UnaryExpr:
		if tgt.Op == "*" {
			c.compileExpr(tgt.Expr)
			if compound {
				c.emit(OpDup, 0, span)
				c.emit(OpDeref, 0, span)
				c.compileExpr(ex.Value)
				c.emit(binaryOp(), 0, span)
				c.emit(OpStoreRef, 0, span)
				return
			}
			c.compileExpr(ex.Value)
			c.emitClone(ex.Value, span)
			c.emit(OpStoreRef, 0, span)
			return
		}
		c.fail(span, "invalid assignment target")
	case *IndexExpr:
		c.compileExpr(tgt.Obj)
		if compound {
			c.compileExpr(tgt.Index)
			c.emit(OpPick, 1, span)
			c.emit(OpPick, 1, span)
			c.emit(OpIndex, 0, span)
			c.compileExpr(ex.Value)
			c.emit(binaryOp(), 0, span)
			c.emit(OpSetIndex, 0, span)
			return
		}
		c.compileExpr(tgt.Index)
		c.compileExpr(ex.Value)
		c.emitClone(ex.Value, span)
		c.emit(OpSetIndex, 0, span)
	case *FieldExpr:
		c.compileExpr(tgt.Obj)
		if compound {
			c.emit(OpDup, 0, span)
			c.emit(OpGetField, c.nameConstant(tgt.Name), span)
			c.compileExpr(ex.Value)
			c.emit(binaryOp(), 0, span)
			c.emit(OpSetField, c.nameConstant(tgt.Name), span)
			return
		}
		c.compileExpr(ex.Value)
		c.emitClone(ex.Value, span)
		c.emit(OpSetField, c.nameConstant(tgt.Name), span)
	default:
		c.fail(span, "invalid assignment target")
	}
}

// transformMatchArms rewrites `return` statements in arm bodies to return a
// VReturnSignal sentinel from the match wrapper IIFE (stopping at nested
// function/match/spawn boundaries, which handle their own returns).
// transformMatchArms rewrites the arms of a match compiled as a wrapper
// function: `return v` becomes `return __vanta_ret(v)`, and a `break` or
// `continue` that targets a loop outside the match becomes a return of a
// loop signal (see vm_matchctl.go). loopCtl reports whether any arm has one.
// transformMatchArms rewrites the arms of a match compiled as a wrapper
// function: `return v` becomes `return __vanta_ret(v)`, and a `break` or
// `continue` that targets a loop outside the match becomes a return of a
// loop signal (see vm_matchctl.go). loopCtl reports whether any arm has one.
func transformMatchArms(arms []MatchArm) (out []MatchArm, loopCtl bool) {
	t := &armTransform{}
	out = make([]MatchArm, len(arms))
	for i, a := range arms {
		out[i] = a
		out[i].Body = t.expr(a.Body, 0)
		if exprEscapesLoop(a.Body, 0) {
			t.loopCtl = true
		}
	}
	return out, t.loopCtl
}

func makeRetSignalCall(val Expr, span Span) Expr {
	if val == nil {
		nl := &NilLit{}
		nl.Pos = span
		val = nl
	}
	ve := &VarExpr{Name: "__vanta_ret"}
	ve.Pos = span
	call := &CallExpr{Fn: ve, Args: []Expr{val}}
	call.Pos = span
	return call
}

func (t *armTransform) stmts(stmts []Stmt, loops int) []Stmt {
	out := make([]Stmt, len(stmts))
	for i, st := range stmts {
		out[i] = t.stmt(st, loops)
	}
	return out
}

func (t *armTransform) stmt(st Stmt, loops int) Stmt {
	span := st.GetSpan()
	switch d := st.(type) {
	case *ReturnStmt:
		cp := *d
		cp.Value = makeRetSignalCall(d.Value, span)
		return &cp
	case *BreakStmt, *ContinueStmt:
		if loops > 0 {
			return st // targets a loop inside the arm
		}
		t.loopCtl = true
		return makeLoopSignalReturn(st)
	case *ExprStmt:
		cp := *d
		cp.Expr = t.expr(d.Expr, loops)
		if loops == 0 && exprEscapesLoop(d.Expr, 0) {
			t.loopCtl = true // a nested match passes a loop signal through
		}
		return &cp
	case *LetStmt:
		cp := *d
		if d.Value != nil {
			cp.Value = t.expr(d.Value, loops)
			if loops == 0 && exprEscapesLoop(d.Value, 0) {
				t.loopCtl = true
			}
		}
		return &cp
	case *BlockStmt:
		cp := *d
		cp.Stmts = t.stmts(d.Stmts, loops)
		return &cp
	case *WhileStmt:
		cp := *d
		cp.Cond = t.expr(d.Cond, loops)
		cp.Body = t.stmts(d.Body, loops+1)
		return &cp
	case *ForStmt:
		cp := *d
		cp.Iter = t.expr(d.Iter, loops)
		cp.Body = t.stmts(d.Body, loops+1)
		return &cp
	case *TryStmt:
		cp := *d
		cp.Body = t.stmts(d.Body, loops)
		if d.HasCatchClause() {
			cp.CatchBody = t.stmts(d.CatchBody, loops)
		}
		if d.HasFinallyClause() {
			cp.Finally = t.stmts(d.Finally, loops)
		}
		return &cp
	case *ThrowStmt:
		cp := *d
		cp.Value = t.expr(d.Value, loops)
		return &cp
	case *UnsafeStmt:
		cp := *d
		cp.Body = t.stmts(d.Body, loops)
		return &cp
	}
	return st // FnDecl and others: boundary, unchanged
}

func (t *armTransform) expr(e Expr, loops int) Expr {
	switch ex := e.(type) {
	case *BlockExpr:
		cp := *ex
		cp.Stmts = t.stmts(ex.Stmts, loops)
		return &cp
	case *IfExpr:
		cp := *ex
		cp.Cond = t.expr(ex.Cond, loops)
		cp.Then = t.stmts(ex.Then, loops)
		if ex.Else != nil {
			cp.Else = t.stmts(ex.Else, loops)
		}
		return &cp
	}
	return e // FnExpr / MatchExpr / SpawnExpr / leaves: boundaries or no stmts
}

// ---------- Match compilation ----------

type patStep struct {
	Kind  string // "some" | "ok" | "err" | "index" | "field" | "fieldIdx"
	Index int
	Field string
}

type armCtx struct {
	failPop   []int // jumps that land with one leftover value on the stack
	failPlain []int // jumps with balanced stack
	binds     map[string]int
	scrutSlot int
}

func CollectPatBinds(p Pattern, out *[]string, seen map[string]bool) {
	switch pp := p.(type) {
	case *PatVar:
		if !seen[pp.Name] {
			seen[pp.Name] = true
			*out = append(*out, pp.Name)
		}
	case *PatSome:
		CollectPatBinds(pp.Inner, out, seen)
	case *PatOk:
		CollectPatBinds(pp.Inner, out, seen)
	case *PatErr:
		CollectPatBinds(pp.Inner, out, seen)
	case *PatList:
		for _, e := range pp.Elems {
			CollectPatBinds(e, out, seen)
		}
	case *PatTuple:
		for _, e := range pp.Elems {
			CollectPatBinds(e, out, seen)
		}
	case *PatStruct:
		for _, f := range pp.Fields {
			if f.Pat != nil {
				CollectPatBinds(f.Pat, out, seen)
			}
		}
	case *PatEnum:
		for _, a := range pp.Args {
			CollectPatBinds(a, out, seen)
		}
	}
}

func (c *Compiler) emitPathLoad(steps []patStep, scrutSlot int, span Span) {
	c.emit(OpGetLocal, scrutSlot, span)
	for _, s := range steps {
		switch s.Kind {
		case "some":
			c.emit(OpUnwrapSome, 0, span)
		case "ok":
			c.emit(OpUnwrapOk, 0, span)
		case "err":
			c.emit(OpUnwrapErr, 0, span)
		case "index":
			c.emit(OpConstant, c.makeConstant(int64(s.Index)), span)
			c.emit(OpIndex, 0, span)
		case "field":
			c.emit(OpGetField, c.nameConstant(s.Field), span)
		case "fieldIdx":
			c.emit(OpGetFieldIdx, s.Index, span)
		case "enumFieldIdx":
			c.emit(OpEnumFieldIdx, s.Index, span)
		case "tupleElem":
			c.emit(OpTupleElem, s.Index, span)
		}
	}
}

func (c *Compiler) emitPatternTest(p Pattern, steps []patStep, arm *armCtx, span Span) {
	switch pp := p.(type) {
	case *PatWildcard:
		// always matches
	case *PatVar:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emit(OpSetLocal, arm.binds[pp.Name], span)
		c.emit(OpPop, 0, span)
	case *PatLiteral:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emitLiteral(pp.Value, span)
		c.emit(OpEqual, 0, span)
		j := c.emitJump(OpJumpIfFalse, span)
		arm.failPlain = append(arm.failPlain, j)
	case *PatSome:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		j := c.emitJump(OpJumpIfNotSome, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		c.emitPatternTest(pp.Inner, append(append([]patStep{}, steps...), patStep{Kind: "some"}), arm, span)
	case *PatOk:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		j := c.emitJump(OpJumpIfNotOk, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		c.emitPatternTest(pp.Inner, append(append([]patStep{}, steps...), patStep{Kind: "ok"}), arm, span)
	case *PatErr:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		j := c.emitJump(OpJumpIfNotErr, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		c.emitPatternTest(pp.Inner, append(append([]patStep{}, steps...), patStep{Kind: "err"}), arm, span)
	case *PatList:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		j := c.emitJump(OpJumpIfNotList, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emit(OpLen, 0, span)
		c.emit(OpConstant, c.makeConstant(int64(len(pp.Elems))), span)
		c.emit(OpEqual, 0, span)
		jf := c.emitJump(OpJumpIfFalse, span)
		arm.failPlain = append(arm.failPlain, jf)
		for i, el := range pp.Elems {
			c.emitPatternTest(el, append(append([]patStep{}, steps...), patStep{Kind: "index", Index: i}), arm, span)
		}
	case *PatTuple:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		j := c.emitJump(OpJumpIfNotTuple, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emit(OpLen, 0, span)
		c.emit(OpConstant, c.makeConstant(int64(len(pp.Elems))), span)
		c.emit(OpEqual, 0, span)
		jf := c.emitJump(OpJumpIfFalse, span)
		arm.failPlain = append(arm.failPlain, jf)
		for i, el := range pp.Elems {
			c.emitPatternTest(el, append(append([]patStep{}, steps...), patStep{Kind: "tupleElem", Index: i}), arm, span)
		}
	case *PatEnum:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emit(OpIsEnum, c.makeConstant(pp.EnumName+"."+pp.Variant), span)
		j := c.emitJump(OpJumpIfFalse, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		for i, a := range pp.Args {
			c.emitPatternTest(a, append(append([]patStep{}, steps...), patStep{Kind: "enumFieldIdx", Index: i}), arm, span)
		}
	case *PatStruct:
		c.emitPathLoad(steps, arm.scrutSlot, span)
		c.emit(OpJumpIfNotStructName, c.makeConstant(pp.Name), span) // OpIsStructName: peek struct, push bool
		j := c.emitJump(OpJumpIfFalse, span)
		arm.failPop = append(arm.failPop, j)
		c.emit(OpPop, 0, span)
		for _, f := range pp.Fields {
			var step patStep
			if len(f.Name) > 2 && f.Name[:2] == "__" {
				var idx int
				fmt.Sscanf(f.Name[2:], "%d", &idx)
				step = patStep{Kind: "fieldIdx", Index: idx}
			} else {
				step = patStep{Kind: "field", Field: f.Name}
			}
			if f.Pat != nil {
				c.emitPatternTest(f.Pat, append(append([]patStep{}, steps...), step), arm, span)
			}
		}
	}
}

func (c *Compiler) emitLiteral(e Expr, span Span) {
	switch ex := e.(type) {
	case *IntLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *FloatLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *StringLit:
		c.emit(OpConstant, c.makeConstant(ex.Val), span)
	case *BoolLit:
		if ex.Val {
			c.emit(OpTrue, 0, span)
		} else {
			c.emit(OpFalse, 0, span)
		}
	case *NilLit:
		c.emit(OpNil, 0, span)
	default:
		c.fail(span, "unsupported pattern literal")
	}
}

func (c *Compiler) compileMatch(ex *MatchExpr, span Span) {
	c.beginScope()
	c.compileExpr(ex.Scr)
	scrutSlot := c.addLocal("__match_scrut")
	c.locals[scrutSlot].Depth = c.scopeDepth
	matchBase := len(c.locals) // locals count including scrut

	var endJumps []int
	var failEndJumps []int
	var nextArmJumps []int
	for armIdx, arm := range ex.Arms {
		for _, j := range nextArmJumps {
			c.patchJumpTo(j, c.here())
		}
		nextArmJumps = nil
		c.beginScope()
		// preallocate union of bind names across alternatives
		var bindNames []string
		seen := map[string]bool{}
		for _, pat := range arm.Patterns {
			CollectPatBinds(pat, &bindNames, seen)
		}
		binds := map[string]int{}
		for _, bn := range bindNames {
			slot := c.addLocal(bn)
			c.locals[slot].Depth = c.scopeDepth
			c.emit(OpNil, 0, span)
			binds[bn] = slot
		}
		bindsCount := len(bindNames)
		var bodyJumps []int
		for altIdx, pat := range arm.Patterns {
			actx := &armCtx{binds: binds, scrutSlot: scrutSlot}
			c.emitPatternTest(pat, nil, actx, span)
			if arm.Guard != nil {
				c.compileExpr(arm.Guard)
				jf := c.emitJump(OpJumpIfFalse, span)
				actx.failPlain = append(actx.failPlain, jf)
			}
			bj := c.emitJump(OpJump, span)
			bodyJumps = append(bodyJumps, bj)
			// failure stubs for this alternative
			lastAlt := altIdx == len(arm.Patterns)-1
			lastArm := armIdx == len(ex.Arms)-1
			recordFail := func(jj int) {
				if !lastAlt {
					return // patched below to nextAltIP
				}
				if lastArm {
					failEndJumps = append(failEndJumps, jj)
				} else {
					nextArmJumps = append(nextArmJumps, jj)
				}
			}
			stubBase := c.here()
			nextAltIP := stubBase + 2*len(actx.failPop) + len(actx.failPlain)
			// On the last alternative's failure path the arm's preallocated
			// bind slots (below the pattern temporaries) must be popped too:
			// the next arm (or OpMatchFail) expects the stack back at
			// [scrutinee], and the compiler's slot bookkeeping already
			// assumes the binds are gone. Leaving them shifts every later
			// arm's locals (friction item 43).
			popBinds := func() {
				if lastAlt {
					for i := bindsCount - 1; i >= 0; i-- {
						if c.locals[matchBase+i].Captured {
							c.emit(OpCloseUpvalue, matchBase+i, span)
						} else {
							c.emit(OpPop, 0, span)
						}
					}
				}
			}
			for _, jf := range actx.failPop {
				c.patchJumpTo(jf, c.here())
				c.emit(OpPop, 0, span)
				popBinds()
				jj := c.emitJump(OpJump, span)
				if lastAlt {
					recordFail(jj)
				} else {
					c.patchJumpTo(jj, nextAltIP)
				}
			}
			for _, jf := range actx.failPlain {
				c.patchJumpTo(jf, c.here())
				popBinds()
				jj := c.emitJump(OpJump, span)
				if lastAlt {
					recordFail(jj)
				} else {
					c.patchJumpTo(jj, nextAltIP)
				}
			}
		}
		// arm body (shared by alternatives)
		for _, bj := range bodyJumps {
			c.patchJumpTo(bj, c.here())
		}
		c.compileExpr(arm.Body)
		// close any captured bind locals before sliding them away
		for i := len(c.locals) - 1; i >= matchBase; i-- {
			if c.locals[i].Captured {
				c.emit(OpCloseKeep, i, span)
			}
		}
		if bindsCount > 0 {
			c.emit(OpSlide, bindsCount, span)
		}
		ej := c.emitJump(OpJump, span)
		endJumps = append(endJumps, ej)
		// exit arm scope (bookkeeping only; runtime handled by OpSlide)
		for len(c.locals) > matchBase {
			c.locals = c.locals[:len(c.locals)-1]
		}
		c.scopeDepth--
	}
	// failEnd: reached when no arm matched; stack: [scrut]
	for _, jf := range failEndJumps {
		c.patchJumpTo(jf, c.here())
	}
	c.emit(OpMatchFail, 0, span)
	// success landings: [scrut, value]
	for _, ej := range endJumps {
		c.patchJumpTo(ej, c.here())
	}
	if c.locals[scrutSlot].Captured {
		c.emit(OpCloseKeep, scrutSlot, span)
	}
	c.emit(OpSlide, 1, span)
	// exit match scope bookkeeping
	for len(c.locals) > 0 && c.locals[len(c.locals)-1].Depth >= c.scopeDepth {
		c.locals = c.locals[:len(c.locals)-1]
	}
	c.scopeDepth--
}

// patchJumpTo patches a jump at `at` to absolute target `target`.
func (c *Compiler) patchJumpTo(at, target int) {
	c.chunk().Code[at].Arg = int32(target - (at + 1))
}

// compileDefer evaluates callee and args now, registers the call to run
// when the enclosing function returns (LIFO).
func (c *Compiler) compileDefer(d *DeferStmt, span Span) {
	call, ok := d.Expr.(*CallExpr)
	if !ok {
		c.fail(span, "defer requires a call expression")
	}
	if len(call.ArgNames) > 0 {
		for _, n := range call.ArgNames {
			if n != "" {
				c.fail(span, "named arguments are not allowed in defer")
			}
		}
	}
	if fe, isField := call.Fn.(*FieldExpr); isField && !fe.Optional {
		c.compileExpr(fe.Obj)
		c.emit(OpGetField, c.nameConstant(fe.Name), span)
	} else {
		c.compileExpr(call.Fn)
	}
	for _, a := range call.Args {
		c.compileExpr(a)
		c.emitClone(a, span)
	}
	c.emit(OpDeferPush, len(call.Args), span)
}

// fixedArrayArg packs (len<<2)|kindCode for OpToFixedArray.
func (c *Compiler) fixedArrayArg(te *TypeExpr) int {
	kindCode := 0
	if len(te.Args) > 0 && te.Args[0].Kind == TypNamed {
		switch te.Args[0].Name {
		case "float", "f64":
			kindCode = 1
		case "u8":
			kindCode = 2
		}
	}
	n := te.Len
	if te.LenName != "" {
		if v, ok := c.consTInts[te.LenName]; ok {
			n = v
		}
	}
	if te.LenExpr != nil && n == 0 {
		vars := map[string]Value{}
		for k, v := range c.consTInts {
			vars[k] = int64(v)
		}
		if v, ok := EvalConstExpr(te.LenExpr, vars, c.constFns); ok {
			if iv, ok2 := ToInt(v); ok2 {
				n = int(iv)
				te.Len = n
			}
		}
	}
	return (n << 2) | kindCode
}
