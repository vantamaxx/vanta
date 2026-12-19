// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"io"
	"math"
	"math/big"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ---------- Environment ----------

type Env struct {
	mu           sync.RWMutex
	vars         map[string]Value
	order        []string
	parent       *Env
	isFnBoundary bool
	defers       []func()
	moduleBody   bool // top-level env of a module being loaded (importMu is held)
}

func newEnv(parent *Env) *Env { return &Env{vars: map[string]Value{}, parent: parent} }

func (e *Env) Get(name string) (Value, bool) {
	for c := e; c != nil; c = c.parent {
		c.mu.RLock()
		v, ok := c.vars[name]
		c.mu.RUnlock()
		if ok {
			return v, true
		}
	}
	return nil, false
}

func (e *Env) define(name string, v Value) {
	e.mu.Lock()
	if _, exists := e.vars[name]; !exists {
		e.order = append(e.order, name)
	}
	e.vars[name] = v
	e.mu.Unlock()
}

// set assigns in the nearest scope that already has the name; returns false if none.
func (e *Env) set(name string, v Value) bool {
	for c := e; c != nil; c = c.parent {
		c.mu.Lock()
		if _, ok := c.vars[name]; ok {
			c.vars[name] = v
			c.mu.Unlock()
			return true
		}
		c.mu.Unlock()
	}
	return false
}

func (e *Env) Snapshot() map[string]Value {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make(map[string]Value, len(e.vars))
	for k, v := range e.vars {
		out[k] = v
	}
	return out
}

// ---------- Functions ----------

type IFunc struct {
	Name        string
	Owner       string // impl type name for methods; contract messages say "Owner.Name"
	Params      []string
	Body        []Stmt
	Requires    []Expr
	Ensures     []Expr
	Memo        bool
	MemoLimit   int
	MemoPolicy  string
	MemoCache   *VMemoCache
	Env         *Env
	Span        Span
	IsGenerator bool
}

// fnBody keeps an empty body (`fn f() {}`) distinct from the nil body of
// an extern declaration, which callIFuncInner rejects.
func fnBody(body []Stmt, extern bool) []Stmt {
	if body == nil && !extern {
		return []Stmt{}
	}
	return body
}

// ---------- Interpreter ----------

// maxCallDepth bounds Vanta call nesting in the tree-walking interpreter
// so runaway recursion fails with a clean "stack overflow" error instead
// of exhausting the Go stack (a fatal, uncatchable crash). Each Vanta
// call costs roughly 9 KB of Go stack for a trivial body and over 40 KB
// when the recursive call sits under several nested statements, so the
// cap has to stay proportional to the Go stack limit: 20000 fits the
// default 1 GB limit; on 64-bit targets raiseInterpStackLimit lifts the
// limit to 2 GB and the cap to 40000 with the same safety margin.
var maxCallDepth int64 = 20000

var interpStackOnce sync.Once

func raiseInterpStackLimit() {
	interpStackOnce.Do(func() {
		if strconv.IntSize < 64 {
			return
		}
		const want = 2 << 30
		if prev := debug.SetMaxStack(want); prev > want {
			debug.SetMaxStack(prev) // never lower a larger limit
			return
		}
		maxCallDepth = 40000
	})
}

type Interpreter struct {
	Globals      *Env
	BuiltinEnv   *Env
	Methods      map[string]map[string]*IFunc // typeName -> methodName -> fn
	Structs      map[string]*StructTypeVal
	Modules      map[string]*VModule
	ctx          *CallCtx
	CurDir       string
	depth        atomic.Int64 // shared across fibers; approximate guard
	importMu     sync.Mutex
	loadingEnvs  sync.Map // *Env of each module whose body is executing under importMu
	callMu       sync.Mutex
	callStack    []string
	constFns     map[string]*FnDecl
	droppedMu    sync.Mutex
	dropped      map[*VStruct]bool
	hasDropTypes atomic.Bool
	mu           sync.Mutex
	ProfHook     func(enter bool, name string, span Span)
	stepHook     func(st Stmt, env *Env)
}

func NewInterpreter(out, errOut io.Writer, in io.Reader, args []string) *Interpreter {
	raiseInterpStackLimit()
	ctx := &CallCtx{Out: out, ErrOut: errOut, In: in, Args: args, LineReader: &LineReader{R: in}}
	it := &Interpreter{
		Methods:    map[string]map[string]*IFunc{},
		Structs:    map[string]*StructTypeVal{},
		Modules:    map[string]*VModule{},
		ctx:        ctx,
		BuiltinEnv: newEnv(nil),
		dropped:    map[*VStruct]bool{},
	}
	it.Globals = newEnv(it.BuiltinEnv)
	it.Globals.isFnBoundary = true
	registerBuiltins(it.BuiltinEnv, ctx)
	it.BuiltinEnv.define("args", strList(args))
	ctx.Call = func(fn Value, a []Value) (Value, error) {
		return it.CallValue(fn, a, Span{})
	}
	return it
}

func strList(ss []string) Value {
	l := &VList{}
	for _, s := range ss {
		l.Elems = append(l.Elems, s)
	}
	return l
}

func (it *Interpreter) Ctx() *CallCtx { return it.ctx }

// Run executes a parsed program in the global env. fileDir is the directory
// used to resolve relative imports ("" = cwd).
func (it *Interpreter) Run(prog []Stmt, fileDir string) (err error) {
	// An in-language permissions manifest narrows (or, when no CLI
	// sandbox was set, activates) the sandbox for this run.
	if man := manifestSandboxConfig(prog, ""); man != nil {
		it.ctx.Sandbox = IntersectSandbox(it.ctx.Sandbox, man)
		it.ctx.sandboxSt = nil
		it.ctx.initSandbox()
	}
	// register const functions for compile-time length evaluation
	it.constFns = map[string]*FnDecl{}
	for _, st := range prog {
		if fd, ok := st.(*FnDecl); ok && fd.Const {
			it.constFns[fd.Name] = fd
		}
	}
	oldDir := it.CurDir
	it.CurDir = fileDir
	var deferPanic interface{}
	defer func() {
		it.CurDir = oldDir
		if r := recover(); r != nil {
			switch e := r.(type) {
			case sandboxLimitError:
				err = e
			case *VantaError:
				if e.Trace == nil {
					it.attachTrace(e)
				}
				err = e
			case CtlExit:
				err = &ExitError{Code: e.Code}
			case *ExitError:
				err = e
			case CtlReturn:
				err = RtErr(Span{}, "return outside function")
			default:
				err = fmt.Errorf("%v", r)
			}
		} else if deferPanic != nil {
			switch e := deferPanic.(type) {
			case *VantaError:
				if e.Trace == nil {
					it.attachTrace(e)
				}
				err = e
			case CtlExit:
				err = &ExitError{Code: e.Code}
			case *ExitError:
				err = e
			default:
				err = fmt.Errorf("%v", deferPanic)
			}
		}
	}()
	defer func() {
		deferPanic = runEnvDefers(it.Globals)
		if dp := it.runEnvDrops(it.Globals); dp != nil && deferPanic == nil {
			deferPanic = dp
		}
	}()
	it.ExecStmts(hoistTopLevelFns(prog), it.Globals)
	return nil
}

type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit %d", e.Code) }
func (e *ExitError) ExitCode() int { return e.Code }

func (it *Interpreter) ExecStmts(stmts []Stmt, env *Env) (result Value) {
	result = nil
	for _, st := range stmts {
		result = it.execStmt(st, env)
	}
	return result
}

func (it *Interpreter) execBlock(stmts []Stmt, env *Env) (result Value) {
	if !it.hasDropTypes.Load() {
		return it.ExecStmts(stmts, newEnv(env))
	}
	benv := newEnv(env)
	var panicVal interface{}
	func() {
		defer func() { panicVal = recover() }()
		result = it.ExecStmts(stmts, benv)
	}()
	dp := it.runEnvDrops(benv)
	if panicVal != nil {
		panic(panicVal)
	}
	if dp != nil {
		panic(dp)
	}
	return result
}

// runEnvDrops calls drop() on struct values declared in env (reverse
// declaration order, each object at most once per program). Values still
// reachable from outer scopes (e.g. moved to the caller) are skipped.
func (it *Interpreter) runEnvDrops(env *Env, extraRoots ...Value) (firstPanic interface{}) {
	return it.runEnvDropsExcept(env, "", extraRoots...)
}

// runEnvDropsExcept is runEnvDrops skipping the binding named exclude (the
// for-loop variable: it borrows the iterated element, so dropping it would
// drop a value the container still owns; the VM/native backends agree).
func (it *Interpreter) runEnvDropsExcept(env *Env, exclude string, extraRoots ...Value) (firstPanic interface{}) {
	// fast path: no drop candidates in this env -> no snapshot/roots work
	env.mu.RLock()
	hasCandidate := false
	for name, v := range env.vars {
		if name == exclude {
			continue
		}
		if sv, ok := v.(*VStruct); ok {
			it.mu.Lock()
			has := it.Methods[sv.Type.Name]["drop"] != nil
			it.mu.Unlock()
			if has {
				hasCandidate = true
				break
			}
		}
	}
	env.mu.RUnlock()
	if !hasCandidate {
		return nil
	}
	env.mu.RLock()
	order := append([]string{}, env.order...)
	vars := make(map[string]Value, len(env.vars))
	for k, v := range env.vars {
		vars[k] = v
	}
	env.mu.RUnlock()
	// roots: ancestor env bindings + extras (caller frames / result)
	var roots []Value
	for e := env.parent; e != nil; e = e.parent {
		e.mu.RLock()
		for _, v := range e.vars {
			roots = append(roots, v)
		}
		e.mu.RUnlock()
	}
	roots = append(roots, extraRoots...)
	reachable := func(sv *VStruct) bool {
		for _, r := range roots {
			if valueReferences(r, sv) {
				return true
			}
		}
		return false
	}
	for i := len(order) - 1; i >= 0; i-- {
		if order[i] == exclude {
			continue
		}
		sv, ok := vars[order[i]].(*VStruct)
		if !ok {
			continue
		}
		if reachable(sv) {
			continue
		}
		it.droppedMu.Lock()
		if it.dropped == nil {
			it.dropped = map[*VStruct]bool{}
		}
		if it.dropped[sv] {
			it.droppedMu.Unlock()
			continue
		}
		it.dropped[sv] = true
		it.droppedMu.Unlock()
		it.mu.Lock()
		hasDrop := it.Methods[sv.Type.Name]["drop"] != nil
		it.mu.Unlock()
		if !hasDrop {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil && firstPanic == nil {
					firstPanic = r
				}
			}()
			if _, err := it.CallMethod(sv, "drop", nil, Span{}); err != nil {
				panic(err)
			}
		}()
	}
	return firstPanic
}

// SetSandbox enables sandbox permission checks and resource limits.
func (it *Interpreter) SetSandbox(cfg *SandboxConfig) {
	it.ctx.Sandbox = cfg
	it.ctx.initSandbox()
}

func (it *Interpreter) sandboxStep() {
	if err := it.ctx.sandboxStep(); err != nil {
		panic(err)
	}
}

func (it *Interpreter) execStmt(st Stmt, env *Env) Value {
	it.sandboxStep()
	if it.stepHook != nil {
		it.stepHook(st, env)
	}
	switch d := st.(type) {
	case *ExprStmt:
		return it.evalExpr(d.Expr, env)
	case *LetStmt:
		var v Value = nil
		if d.Value != nil {
			v = it.evalExpr(d.Value, env)
			if d.Value.DynWant() != nil {
				v = dynCheck(d.Value, v, d.GetSpan())
			}
		}
		if d.Type != nil && d.Type.Kind == TypFixedArray {
			kindName, n := it.fixedTypeInfo(d.Type, env)
			fa, err := toFixedArrayValue(v, kindName, n, d.GetSpan())
			if err != nil {
				panic(err)
			}
			v = fa
		} else {
			v = cloneFixedValue(v)
		}
		env.define(d.Name, v)
		return nil
	case *LetTupleStmt:
		v := it.evalExpr(d.Value, env)
		var elems []Value
		switch tv := v.(type) {
		case *VTuple:
			elems = tv.Elems
		case *VList:
			elems = tv.Elems
		default:
			panic(RtErr(d.GetSpan(), "cannot destructure %s into %d variables", typeNameOf(v), len(d.Names)))
		}
		if len(elems) != len(d.Names) {
			panic(RtErr(d.GetSpan(), "destructuring length mismatch: expected %d, got %d", len(d.Names), len(elems)))
		}
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			env.define(name, cloneFixedValue(elems[i]))
		}
		return nil
	case *FnDecl:
		fn := &IFunc{Name: d.Name, Body: fnBody(VoidBody(d.Body, d.RetType), d.Extern), Requires: d.Requires, Ensures: d.Ensures, Memo: d.Memo, MemoLimit: d.MemoLimit, MemoPolicy: d.MemoPolicy, Env: env, Span: d.GetSpan(), IsGenerator: ContainsYield(d.Body)}
		if d.Memo {
			fn.MemoCache = NewVMemoCache(d.MemoLimit, d.MemoPolicy)
		}
		for _, prm := range d.Params {
			fn.Params = append(fn.Params, prm.Name)
		}
		env.define(d.Name, fn)
		return nil
	case *StructDecl:
		stt := &StructTypeVal{Name: d.Name, FieldIdx: map[string]int{}}
		for i, f := range d.Fields {
			stt.Fields = append(stt.Fields, f.Name)
			stt.FieldIdx[f.Name] = i
		}
		env.define(d.Name, stt)
		it.mu.Lock()
		it.Structs[d.Name] = stt
		it.mu.Unlock()
		return nil
	case *EnumDecl:
		et := &EnumTypeVal{Name: d.Name, VariantArity: map[string]int{}}
		for _, v := range d.Variants {
			et.Variants = append(et.Variants, v.Name)
			et.VariantArity[v.Name] = len(v.Fields)
		}
		env.define(d.Name, et)
		return nil
	case *InterfaceDecl:
		return nil // erased at runtime; conformance is checked statically
	case *ImplDecl:
		it.mu.Lock()
		if it.Methods[d.TypeName] == nil {
			it.Methods[d.TypeName] = map[string]*IFunc{}
		}
		it.mu.Unlock()
		for _, m := range d.Methods {
			if m.Name == "drop" {
				it.hasDropTypes.Store(true)
			}
			fn := &IFunc{Name: m.Name, Owner: d.TypeName, Body: fnBody(VoidBody(m.Body, m.RetType), m.Extern), Requires: m.Requires, Ensures: m.Ensures, Memo: m.Memo, MemoLimit: m.MemoLimit, MemoPolicy: m.MemoPolicy, Env: env, Span: m.GetSpan(), IsGenerator: ContainsYield(m.Body)}
			if m.Memo {
				fn.MemoCache = NewVMemoCache(m.MemoLimit, m.MemoPolicy)
			}
			for _, prm := range m.Params {
				fn.Params = append(fn.Params, prm.Name)
			}
			it.mu.Lock()
			it.Methods[d.TypeName][m.Name] = fn
			it.mu.Unlock()
		}
		return nil
	case *ImportStmt:
		mod, err := it.loadModule(d, env)
		if err != nil {
			panic(err)
		}
		alias := d.Alias
		if alias == "" {
			base := filepath.Base(d.Path)
			alias = strings.TrimSuffix(base, filepath.Ext(base))
		}
		env.define(alias, mod)
		return nil
	case *LinkDirectiveStmt:
		return nil
	case *PermissionsStmt:
		return nil // manifest: applied by Run via manifestSandboxConfig
	case *ReturnStmt:
		if ce, ok := d.Value.(*CallExpr); ok && ce.DynWant() == nil {
			if p, prepared := it.prepareCall(ce, env); prepared {
				if fn, self, hasSelf, isTail := p.tailTarget(it); isTail {
					panic(ctlTailCall{Fn: fn, Args: p.args, Self: self, HasSelf: hasSelf, Span: d.GetSpan()})
				}
				panic(CtlReturn{Val: cloneFixedValue(it.executePrepared(p))})
			}
		}
		var v Value = nil
		if d.Value != nil {
			v = it.evalExpr(d.Value, env)
			if d.Value.DynWant() != nil {
				v = dynCheck(d.Value, v, d.GetSpan())
			}
		}
		panic(CtlReturn{Val: cloneFixedValue(v)})
	case *WhileStmt:
		for truthy(it.evalExpr(d.Cond, env)) {
			if it.execLoopBody(d.Body, env) == loopBreak {
				break
			}
		}
		return nil
	case *ForStmt:
		it.execFor(d, env)
		return nil
	case *BreakStmt:
		panic(ctlBreak{})
	case *ContinueStmt:
		panic(ctlContinue{})
	case *DeferStmt:
		it.execDefer(d, env)
		return nil
	case *UnsafeStmt:
		it.execBlock(d.Body, env)
		return nil
	case *YieldStmt:
		chv, ok := env.Get("__gen_ch")
		if !ok {
			panic(RtErr(d.GetSpan(), "'yield' outside a generator function"))
		}
		ch := chv.(*VChan)
		v := it.evalExpr(d.Value, env)
		if gen := envGen(env); gen != nil {
			gen.yield(v)
		} else {
			ch.Ch <- v
		}
		return nil
	case *ThrowStmt:
		panic(throwErr(d.GetSpan(), it.evalExpr(d.Value, env)))
	case *TryStmt:
		return it.execTry(d, env)
	case *BlockStmt:
		it.execBlock(d.Stmts, env)
		return nil
	}
	return nil
}

type loopOutcome int

const (
	loopNormal loopOutcome = iota
	loopBreak
	loopContinue
)

func (it *Interpreter) execLoopBody(body []Stmt, env *Env) (out loopOutcome) {
	it.sandboxStep() // catches empty-body loops that never reach execStmt
	out = loopNormal
	func() {
		defer func() {
			switch r := recover().(type) {
			case ctlBreak:
				out = loopBreak
			case ctlContinue:
				out = loopContinue
			case nil:
			default:
				panic(r)
			}
		}()
		it.execBlock(body, env)
	}()
	return out
}

func (it *Interpreter) execFor(d *ForStmt, env *Env) {
	// Fast path: counting loop for ranges without materializing a list.
	if call, ok := d.Iter.(*CallExpr); ok {
		if ve, ok := call.Fn.(*VarExpr); ok && len(call.Args) == 2 &&
			(ve.Name == "__range" || ve.Name == "__range_incl" || ve.Name == "range") {
			loV := it.evalExpr(call.Args[0], env)
			hiV := it.evalExpr(call.Args[1], env)
			lo, ok1 := ToInt(loV)
			hi, ok2 := ToInt(hiV)
			if !ok1 || !ok2 {
				panic(RtErr(d.GetSpan(), "range bounds must be int"))
			}
			inclusive := ve.Name == "__range_incl"
			// `..=INT64_MAX` cannot use hi+1 as an exclusive end; run it
			// serially (the serial loop below terminates without wrapping).
			if d.Parallel && !(inclusive && hi == math.MaxInt64) {
				end := hi
				if inclusive {
					end = hi + 1
				}
				total := end - lo
				if total > 0 {
					nw := int64(runtime.NumCPU())
					if nw > total {
						nw = total
					}
					if nw < 1 {
						nw = 1
					}
					var wg sync.WaitGroup
					var firstErr interface{}
					var errMu sync.Mutex
					chunk := (total + nw - 1) / nw
					for w := int64(0); w < nw; w++ {
						wlo := lo + w*chunk
						whi := wlo + chunk
						if whi > end {
							whi = end
						}
						if wlo >= whi {
							continue
						}
						wg.Add(1)
						go func(a, b int64) {
							defer wg.Done()
							defer func() {
								if r := recover(); r != nil {
									errMu.Lock()
									if firstErr == nil {
										firstErr = r
									}
									errMu.Unlock()
								}
							}()
							for cur := a; cur < b; cur++ {
								benv := newEnv(env)
								benv.define(d.Var, cur)
								if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
									break
								}
							}
						}(wlo, whi)
					}
					wg.Wait()
					if firstErr != nil {
						panic(firstErr)
					}
				}
				return
			}
			// Overflow-safe termination: for `lo..=INT64_MAX` a plain
			// `cur <= hi; cur++` wraps cur to INT64_MIN and never ends.
			for cur := lo; ; {
				if inclusive {
					if cur > hi {
						break
					}
				} else if cur >= hi {
					break
				}
				benv := newEnv(env)
				benv.define(d.Var, cur)
				if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
					break
				}
				if inclusive && cur == hi {
					break
				}
				cur++
			}
			return
		}
	}
	iter := UnwrapRef(it.evalExpr(d.Iter, env)) // auto-deref `for x in xs` over a &list
	if gen, isGen := iter.(*VGenerator); isGen {
		for {
			if gen.IsClosed() {
				break
			}
			v, open := gen.Recv()
			if !open {
				if gen.Err != nil {
					panic(gen.Err)
				}
				break
			}
			benv := newEnv(env)
			benv.define(d.Var, v)
			if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
				break
			}
		}
		return
	}
	if ch, isChan := iter.(*VChan); isChan {
		for {
			v, open := ch.Recv()
			if !open {
				return
			}
			benv := newEnv(env)
			benv.define(d.Var, v)
			if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
				return
			}
		}
	}
	var items []Value
	switch t := iter.(type) {
	case *VList:
		// live iteration by index (mutations visible, Python-like)
		for idx := 0; ; idx++ {
			item, _, ok := t.GetNonNeg(idx)
			if !ok {
				break
			}
			benv := newEnv(env)
			benv.define(d.Var, item)
			if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
				return
			}
		}
		return
	case string:
		for _, r := range []rune(t) {
			items = append(items, string(r))
		}
	case *VDict:
		items = append(items, t.sortedKeys()...)
	case *VArray:
		items = t.Elems()
	default:
		if iter == nil {
			return
		}
		panic(RtErr(d.GetSpan(), "cannot iterate over %s", typeNameOf(iter)))
	}
	for _, item := range items {
		benv := newEnv(env)
		benv.define(d.Var, item)
		if it.execLoopBodyEnv(d.Body, benv, d.Var) == loopBreak {
			return
		}
	}
}

func (it *Interpreter) execLoopBodyEnv(body []Stmt, benv *Env, loopVar string) (out loopOutcome) {
	out = loopNormal
	var panicVal interface{}
	func() {
		defer func() {
			switch r := recover().(type) {
			case ctlBreak:
				out = loopBreak
			case ctlContinue:
				out = loopContinue
			case nil:
			default:
				panicVal = r
			}
		}()
		it.ExecStmts(body, benv)
	}()
	// Loop-body lets of drop types are dropped at the end of every iteration
	// (the loop variable itself borrows its element and is excluded), on
	// normal, break, continue and error exits alike — matching execBlock.
	if it.hasDropTypes.Load() {
		if dp := it.runEnvDropsExcept(benv, loopVar); dp != nil && panicVal == nil {
			panicVal = dp
		}
	}
	if panicVal != nil {
		panic(panicVal)
	}
	return out
}

// noTail runs f (a try/catch/finally body). A `return f(x)` inside it
// must not be tail-call-optimised out of the try: the callee has to run
// under the handler and before any finally block. A tail-call request
// escaping f is therefore performed here as an ordinary call and turned
// into a plain return.
func (it *Interpreter) noTail(f func() Value) (result Value) {
	var tail *ctlTailCall
	func() {
		defer func() {
			if r := recover(); r != nil {
				if t, ok := r.(ctlTailCall); ok {
					tail = &t
					return
				}
				panic(r)
			}
		}()
		result = f()
	}()
	if tail != nil {
		panic(CtlReturn{Val: cloneFixedValue(it.callIFunc(tail.Fn, tail.Args, tail.Self, tail.HasSelf, tail.Span))})
	}
	return result
}

func (it *Interpreter) execTry(d *TryStmt, env *Env) (result Value) {
	var pending interface{}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if ve, ok := r.(*VantaError); ok {
					// caught
					cenv := newEnv(env)
					if d.HasCatchClause() {
						cenv.define(d.CatchVar, ve.Val)
						defer func() {
							if r2 := recover(); r2 != nil {
								pending = r2
							}
						}()
						it.noTail(func() Value { return it.ExecStmts(d.CatchBody, cenv) })
					} else {
						pending = ve
					}
				} else {
					pending = r
				}
			}
		}()
		result = it.noTail(func() Value { return it.execBlock(d.Body, env) })
	}()
	if d.HasFinallyClause() {
		it.noTail(func() Value { return it.execBlock(d.Finally, env) })
	}
	if pending != nil {
		panic(pending)
	}
	return result
}

// execDefer evaluates a deferred call's callee and args now, and registers
// the call to run at the enclosing function boundary (LIFO).
func (it *Interpreter) execDefer(d *DeferStmt, env *Env) {
	call, ok := d.Expr.(*CallExpr)
	if !ok {
		panic(RtErr(d.GetSpan(), "defer requires a call expression"))
	}
	// evaluate callee + args immediately (Go-style)
	var callee Value
	var recv Value
	var hasRecv bool
	var methodName string
	if fe, isField := call.Fn.(*FieldExpr); isField && !fe.Optional {
		recv = it.evalExpr(fe.Obj, env)
		hasRecv = true
		methodName = fe.Name
	} else {
		callee = it.evalExpr(call.Fn, env)
	}
	var args []Value
	for _, a := range call.Args {
		args = append(args, it.evalExpr(a, env))
	}
	span := d.GetSpan()
	thunk := func() {
		var v Value
		var err error
		if hasRecv {
			v, err = it.CallMethod(recv, methodName, args, span)
		} else {
			v, err = it.CallValue(callee, args, span)
		}
		_ = v
		if err != nil {
			panic(err)
		}
	}
	// find enclosing function boundary env
	for e := env; e != nil; e = e.parent {
		if e.isFnBoundary {
			e.mu.Lock()
			e.defers = append(e.defers, thunk)
			e.mu.Unlock()
			return
		}
	}
	// no boundary (shouldn't happen: Globals is one): run now
	thunk()
}

func envHasDefers(env *Env) bool {
	env.mu.Lock()
	n := len(env.defers)
	env.mu.Unlock()
	return n > 0
}

// runEnvDefers runs and clears an env's deferred calls (LIFO). Returns the
// first panic value produced, if any (remaining defers still run).
func runEnvDefers(env *Env) (firstPanic interface{}) {
	env.mu.Lock()
	defs := env.defers
	env.defers = nil
	env.mu.Unlock()
	for i := len(defs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil && firstPanic == nil {
					firstPanic = r
				}
			}()
			defs[i]()
		}()
	}
	return firstPanic
}

func (it *Interpreter) loadModule(d *ImportStmt, env *Env) (Value, error) {
	if isStdlib(d.Path) {
		return makeStdlibModule(d.Path, it.ctx), nil
	}
	_, nested := it.loadingEnvs.Load(env)
	if nested || (env != nil && env.moduleBody) {
		// an import at the top level of a module being loaded: this goroutine
		// already holds importMu (taking it again would deadlock)
		return it.loadModuleLocked(d, env)
	}
	it.importMu.Lock()
	defer it.importMu.Unlock()
	return it.loadModuleLocked(d, env)
}

func (it *Interpreter) loadModuleLocked(d *ImportStmt, env *Env) (Value, error) {
	if isStdlib(d.Path) {
		return makeStdlibModule(d.Path, it.ctx), nil
	}
	path := ResolveImportPath(d.Path, it.CurDir)
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	it.mu.Lock()
	if m, ok := it.Modules[abs]; ok {
		it.mu.Unlock()
		return m, nil
	}
	it.mu.Unlock()
	prog, err := ParseFile(path)
	if err != nil {
		return nil, RtErr(d.GetSpan(), "import %q: %v", d.Path, err)
	}
	modEnv := newEnv(it.BuiltinEnv)
	modEnv.moduleBody = true
	savedDir := it.CurDir
	it.CurDir = filepath.Dir(abs)
	savedGlobals := it.Globals
	_ = savedGlobals
	// execute module body in its own env; methods/structs registered globally by name on it
	it.loadingEnvs.Store(modEnv, true)
	it.execStmtsCatching(hoistTopLevelFns(prog), modEnv)
	it.loadingEnvs.Delete(modEnv)
	members := modEnv.Snapshot()
	it.CurDir = savedDir
	mod := &VModule{Name: d.Alias, Members: members}
	it.mu.Lock()
	it.Modules[abs] = mod
	it.mu.Unlock()
	return mod, nil
}

// execStmtsCatching converts panics to error return via re-panic tagging: used only
// for module loading; errors propagate as panics to caller (Run recovers).
func (it *Interpreter) execStmtsCatching(prog []Stmt, env *Env) {
	it.ExecStmts(prog, env)
}

// ---------- Expression evaluation ----------

func (it *Interpreter) evalExpr(e Expr, env *Env) Value {
	switch ex := e.(type) {
	case *IntLit:
		return ex.Val
	case *FloatLit:
		return ex.Val
	case *StringLit:
		return ex.Val
	case *BoolLit:
		return ex.Val
	case *NilLit:
		return nil
	case *ListLit:
		l := &VList{}
		for _, el := range ex.Elems {
			l.Elems = append(l.Elems, it.evalExpr(el, env))
		}
		return l
	case *TupleLit:
		elems := make([]Value, len(ex.Elems))
		for i, el := range ex.Elems {
			elems[i] = cloneFixedValue(it.evalExpr(el, env))
		}
		return &VTuple{Elems: elems}
	case *TryPropExpr:
		v := OptNorm(it.evalExpr(ex.Expr, env))
		if ex.OnOption {
			if v == nil {
				panic(CtlReturn{Val: nil})
			}
			return v
		}
		switch tv := v.(type) {
		case *VResult:
			if tv.Ok {
				return tv.Val
			}
			panic(CtlReturn{Val: tv})
		case *VOption:
			if tv.Some {
				return tv.Val
			}
			panic(CtlReturn{Val: nil})
		case nil:
			panic(CtlReturn{Val: nil})
		default:
			// a present option is the value it holds
			return v
		}
	case *DictLit:
		d := newDict()
		for i, k := range ex.Keys {
			kv := it.evalExpr(k, env)
			hk, ok := hashKey(kv)
			if !ok {
				panic(RtErr(ex.GetSpan(), "unhashable dict key type %s", typeNameOf(kv)))
			}
			d.M[hk] = it.evalExpr(ex.Values[i], env)
		}
		return d
	case *VarExpr:
		if v, ok := env.Get(ex.Name); ok {
			return v
		}
		panic(RtErr(ex.GetSpan(), "undefined variable '%s'", ex.Name))
	case *BinaryExpr:
		return it.evalBinary(ex, env)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			isMut := ex.Op == "&mut"
			if ve, ok := ex.Expr.(*VarExpr); ok {
				name := ve.Name
				targetEnv := env
				return &VRef{
					Mut: isMut,
					Get: func() Value {
						v, _ := targetEnv.Get(name)
						return v
					},
					Set: func(nv Value) {
						targetEnv.set(name, nv)
					},
				}
			}
			if fe, ok := ex.Expr.(*FieldExpr); ok {
				// &p.x: a place reference into the struct, so writes
				// through it land on the field (not a detached copy).
				obj := it.evalExpr(fe.Obj, env)
				return &VRef{
					Mut: isMut,
					Get: func() Value {
						o := UnwrapRef(obj)
						if st, ok := o.(*VStruct); ok {
							if idx, ok := st.Type.FieldIdx[fe.Name]; ok {
								return st.Fields[idx]
							}
						}
						return it.evalField(fe, env)
					},
					Set: func(nv Value) { setFieldValue(obj, fe.Name, nv, fe.GetSpan()) },
				}
			}
			var cell Value
			if ix, ok := ex.Expr.(*IndexExpr); ok {
				obj, idx := it.evalExpr(ix.Obj, env), it.evalExpr(ix.Index, env)
				if boundsOracle != nil {
					boundsOracle(ix, obj, idx)
				}
				if r := ElemRef(obj, idx, isMut, ix.GetSpan()); r != nil {
					return r
				}
				cell = indexValue(obj, idx, ix.GetSpan())
			} else {
				cell = it.evalExpr(ex.Expr, env)
			}
			return &VRef{
				Mut: isMut,
				Get: func() Value { return cell },
				Set: func(nv Value) { cell = nv },
			}
		}
		v := it.evalExpr(ex.Expr, env)
		switch ex.Op {
		case "*":
			if r, ok := v.(*VRef); ok {
				return r.Get()
			}
			panic(RtErr(ex.GetSpan(), "cannot dereference %s", typeNameOf(v)))
		case "-":
			switch n := v.(type) {
			case int64:
				if n == math.MinInt64 {
					panic(RtErr(ex.GetSpan(), "integer overflow"))
				}
				return -n
			case float64:
				return -n
			case *VBigInt:
				return &VBigInt{I: new(big.Int).Neg(n.I)}
			case *VDecimal:
				return &VDecimal{R: new(big.Rat).Neg(n.R)}
			}
			panic(RtErr(ex.GetSpan(), "cannot negate %s", typeNameOf(v)))
		case "!":
			return !truthy(v)
		case "~":
			return must(bitNot(v, ex.GetSpan()))
		}
	case *CallExpr:
		return it.evalCall(ex, env)
	case *IndexExpr:
		obj := it.evalExpr(ex.Obj, env)
		idx := it.evalExpr(ex.Index, env)
		if boundsOracle != nil {
			boundsOracle(ex, obj, idx)
		}
		return indexValue(obj, idx, ex.GetSpan())
	case *SliceExpr:
		obj := it.evalExpr(ex.Obj, env)
		var lo, hi Value = nil, nil
		if ex.Lo != nil {
			lo = it.evalExpr(ex.Lo, env)
		}
		if ex.Hi != nil {
			hi = it.evalExpr(ex.Hi, env)
		}
		return sliceValue(obj, lo, hi, ex.GetSpan())
	case *FieldExpr:
		return it.evalField(ex, env)
	case *AssignExpr:
		return it.evalAssign(ex, env)
	case *IfExpr:
		if truthy(it.evalExpr(ex.Cond, env)) {
			return it.execBlock(ex.Then, env)
		}
		if ex.Else != nil {
			return it.execBlock(ex.Else, env)
		}
		return nil
	case *BlockExpr:
		return it.execBlock(ex.Stmts, env)
	case *FnExpr:
		fn := &IFunc{Name: ex.Name, Body: fnBody(VoidBody(ex.Body, ex.RetType), false), Env: env, Span: ex.GetSpan(), IsGenerator: ContainsYield(ex.Body)}
		for _, prm := range ex.Params {
			fn.Params = append(fn.Params, prm.Name)
		}
		if ex.Name != "" {
			env.define(ex.Name, fn)
		}
		return fn
	case *MatchExpr:
		return it.evalMatch(ex, env)
	case *SpawnExpr:
		return it.evalSpawn(ex, env)
	case *RecvExpr:
		chv := it.evalExpr(ex.Ch, env)
		ch, ok := chv.(*VChan)
		if !ok {
			panic(RtErr(ex.GetSpan(), "<- requires a channel, got %s", typeNameOf(chv)))
		}
		return ch.RecvOrErr(ex.GetSpan())
	}
	panic(RtErr(e.GetSpan(), "internal error: unhandled expression %T", e))
}

func (it *Interpreter) evalBinary(ex *BinaryExpr, env *Env) Value {
	op := ex.Op
	switch op {
	case "&&":
		lv := it.evalExpr(ex.Left, env)
		if !truthy(lv) {
			return false
		}
		return truthy(it.evalExpr(ex.Right, env))
	case "||":
		lv := it.evalExpr(ex.Left, env)
		if truthy(lv) {
			return true
		}
		return truthy(it.evalExpr(ex.Right, env))
	case "??":
		lv := OptNorm(it.evalExpr(ex.Left, env))
		if lv == nil {
			return it.evalExpr(ex.Right, env)
		}
		return lv
	case "<-":
		chv := it.evalExpr(ex.Left, env)
		ch, ok := chv.(*VChan)
		if !ok {
			panic(RtErr(ex.GetSpan(), "send requires a channel, got %s", typeNameOf(chv)))
		}
		v := it.evalExpr(ex.Right, env)
		ch.Send(v, ex.GetSpan())
		// Sending a value with a destructor moves it: the receiver owns it
		// now, so the sender's binding must no longer keep it alive (the
		// checker rejects any later use of the moved variable).
		if ve, isVar := ex.Right.(*VarExpr); isVar {
			if sv, isStruct := v.(*VStruct); isStruct {
				it.mu.Lock()
				hasDrop := it.Methods[sv.Type.Name]["drop"] != nil
				it.mu.Unlock()
				if hasDrop {
					env.set(ve.Name, nil)
				}
			}
		}
		return nil
	}
	lv := it.evalExpr(ex.Left, env)
	rv := it.evalExpr(ex.Right, env)
	switch op {
	case "+":
		if ls, ok := lv.(string); ok {
			if rs, ok := rv.(string); ok {
				return ls + rs
			}
			panic(RtErr(ex.GetSpan(), "cannot add string and %s", typeNameOf(rv)))
		}
		if ll, ok := lv.(*VList); ok {
			if rl, ok := rv.(*VList); ok {
				out := &VList{}
				out.Elems = append(out.Elems, ll.Snapshot()...)
				out.Elems = append(out.Elems, rl.Snapshot()...)
				return out
			}
		}
		return must(numericBinary(op, lv, rv, ex.GetSpan()))
	case "-", "*", "/", "%", "**":
		return must(numericBinary(op, lv, rv, ex.GetSpan()))
	case "&", "|", "^", "<<", ">>":
		return must(bitBinary(op, lv, rv, ex.GetSpan()))
	case "==":
		return valuesEqual(lv, rv)
	case "!=":
		return !valuesEqual(lv, rv)
	case "<", "<=", ">", ">=":
		cmp, ok := compareVals(lv, rv)
		if !ok {
			panic(RtErr(ex.GetSpan(), "cannot compare %s with %s", typeNameOf(lv), typeNameOf(rv)))
		}
		switch op {
		case "<":
			return cmp < 0
		case "<=":
			return cmp <= 0
		case ">":
			return cmp > 0
		case ">=":
			return cmp >= 0
		}
	case "in":
		return containsValue(rv, lv, ex.GetSpan())
	}
	panic(RtErr(ex.GetSpan(), "unknown operator %s", op))
}

func must(v Value, err error) Value {
	if err != nil {
		panic(err)
	}
	return v
}

func unwrapOption(v Value) (Value, bool) {
	if ov, ok := v.(*VOption); ok && ov.Some {
		return ov.Val, true
	}
	return nil, false
}

func containsValue(container, item Value, span Span) Value {
	switch t := container.(type) {
	case *VList:
		for _, e := range t.Snapshot() {
			if valuesEqual(e, item) {
				return true
			}
		}
		return false
	case *VDict:
		hk, ok := hashKey(item)
		if !ok {
			return false
		}
		return t.Has(hk)
	case string:
		s, ok := item.(string)
		if !ok {
			panic(RtErr(span, "'in' for strings requires a string"))
		}
		return strings.Contains(t, s)
	case *VSet:
		hk, ok := hashKey(item)
		if !ok {
			return false
		}
		return t.Has(hk)
	case *VArray:
		for _, e := range t.Elems() {
			if valuesEqual(e, item) {
				return true
			}
		}
		return false
	}
	panic(RtErr(span, "'in' requires a list, map, or string, got %s", typeNameOf(container)))
}

func (it *Interpreter) evalAssign(ex *AssignExpr, env *Env) Value {
	val := it.evalExpr(ex.Value, env)
	if ex.Op != "=" {
		cur := it.evalTarget(ex.Target, env)
		op := ex.Op[:len(ex.Op)-1] // strip =
		if op == "&" || op == "|" || op == "^" || op == "<<" || op == ">>" {
			val = must(bitBinary(op, cur, val, ex.GetSpan()))
		} else if op == "+" && cur != nil {
			if cs, ok := cur.(string); ok {
				if ns, ok := val.(string); ok {
					val = cs + ns
				} else {
					panic(RtErr(ex.GetSpan(), "cannot add %s to string", typeNameOf(val)))
				}
			} else if cl, ok := cur.(*VList); ok {
				// xs += ys concatenates into a new list, like xs = xs + ys
				rl, ok := val.(*VList)
				if !ok {
					panic(RtErr(ex.GetSpan(), "operator + requires numbers, got list and %s", typeNameOf(val)))
				}
				out := &VList{}
				out.Elems = append(out.Elems, cl.Snapshot()...)
				out.Elems = append(out.Elems, rl.Snapshot()...)
				val = out
			} else {
				val = must(numericBinary(op, cur, val, ex.GetSpan()))
			}
		} else {
			val = must(numericBinary(op, cur, val, ex.GetSpan()))
		}
	}
	val = cloneFixedValue(val)
	switch tgt := ex.Target.(type) {
	case *VarExpr:
		if !env.set(tgt.Name, val) {
			panic(RtErr(ex.GetSpan(), "assignment to undefined variable '%s'", tgt.Name))
		}
		return val
	case *UnaryExpr:
		if tgt.Op == "*" {
			rv := it.evalExpr(tgt.Expr, env)
			ref, ok := rv.(*VRef)
			if !ok {
				panic(RtErr(ex.GetSpan(), "cannot dereference %s", typeNameOf(rv)))
			}
			if !ref.Mut {
				panic(RtErr(ex.GetSpan(), "cannot assign through immutable reference"))
			}
			ref.Set(val)
			return val
		}
	case *IndexExpr:
		obj := it.evalExpr(tgt.Obj, env)
		idx := it.evalExpr(tgt.Index, env)
		if boundsOracle != nil {
			boundsOracle(tgt, obj, idx)
		}
		setIndexValue(obj, idx, val, ex.GetSpan())
		return val
	case *FieldExpr:
		obj := it.evalExpr(tgt.Obj, env)
		setFieldValue(obj, tgt.Name, val, ex.GetSpan())
		return val
	}
	panic(RtErr(ex.GetSpan(), "invalid assignment target"))
}

func (it *Interpreter) evalTarget(e Expr, env *Env) Value {
	switch ex := e.(type) {
	case *VarExpr:
		v, ok := env.Get(ex.Name)
		if !ok {
			panic(RtErr(ex.GetSpan(), "undefined variable '%s'", ex.Name))
		}
		return v
	case *UnaryExpr:
		if ex.Op == "*" {
			rv := it.evalExpr(ex.Expr, env)
			if ref, ok := rv.(*VRef); ok {
				return ref.Get()
			}
			panic(RtErr(ex.GetSpan(), "cannot dereference %s", typeNameOf(rv)))
		}
	case *IndexExpr:
		obj, idx := it.evalExpr(ex.Obj, env), it.evalExpr(ex.Index, env)
		if boundsOracle != nil {
			boundsOracle(ex, obj, idx)
		}
		return indexValue(obj, idx, ex.GetSpan())
	case *FieldExpr:
		return it.evalField(ex, env)
	}
	panic(RtErr(e.GetSpan(), "invalid assignment target"))
}

// boundsOracle, when set (tests only), observes every list/array index the
// interpreter evaluates, before the access is checked. The verifier's
// soundness tests use it to catch an index the static verifier claimed to be
// in range that is not.
var boundsOracle func(ix *IndexExpr, obj, idx Value)

// SetBoundsOracle installs the index-evaluation oracle hook used by
// verifier soundness tests (package main reaches it through the shim).
func SetBoundsOracle(f func(ix *IndexExpr, obj, idx Value)) { boundsOracle = f }

func indexValue(obj, idx Value, span Span) Value {
	obj = UnwrapRef(obj)
	checkArenaOf(obj, span)
	switch o := obj.(type) {
	case *VList:
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "list index must be int, got %s", typeNameOf(idx)))
		}
		v, n, inBounds := o.GetAt(i)
		if !inBounds {
			panic(RtErr(span, "list index out of range (len %d)", n))
		}
		return v
	case string:
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "string index must be int, got %s", typeNameOf(idx)))
		}
		r := []rune(o)
		if i < 0 {
			i += int64(len(r))
		}
		if i < 0 || i >= int64(len(r)) {
			panic(RtErr(span, "string index out of range"))
		}
		return string(r[i])
	case *VDict:
		hk, ok := hashKey(idx)
		if !ok {
			panic(RtErr(span, "unhashable dict key type %s", typeNameOf(idx)))
		}
		if v, found := o.Get(hk); found {
			return v
		}
		return nil
	case *VRawBuf:
		checkArena(o.arena, span)
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "bytes index must be int, got %s", typeNameOf(idx)))
		}
		if i < 0 {
			i += int64(len(o.B))
		}
		if i < 0 || i >= int64(len(o.B)) {
			panic(RtErr(span, "bytes index out of range (len %d)", len(o.B)))
		}
		return int64(o.B[i])
	case *VRawPtr:
		checkArenaOf(o.Buf, span)
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "bytes index must be int, got %s", typeNameOf(idx)))
		}
		pos := o.Off + i
		if pos < 0 || pos >= int64(len(o.Buf.B)) {
			panic(RtErr(span, "raw pointer out of bounds (offset %d, len %d)", pos, len(o.Buf.B)))
		}
		return int64(o.Buf.B[pos])
	case *VArray:
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "array index must be int, got %s", typeNameOf(idx)))
		}
		if i < 0 {
			i += int64(o.Len())
		}
		if i < 0 || i >= int64(o.Len()) {
			panic(RtErr(span, "array index out of range (len %d)", o.Len()))
		}
		return o.Get(int(i))
	}
	panic(RtErr(span, "cannot index %s", typeNameOf(obj)))
}

func sliceValue(obj, lo, hi Value, span Span) Value {
	checkArenaOf(obj, span)
	if o, ok := obj.(*VList); ok {
		loI, hiI := 0, 0
		hasLo, hasHi := lo != nil, hi != nil
		if hasLo {
			v, ok := ToInt(lo)
			if !ok {
				panic(RtErr(span, "slice bounds must be int"))
			}
			loI = int(v)
		}
		if hasHi {
			v, ok := ToInt(hi)
			if !ok {
				panic(RtErr(span, "slice bounds must be int"))
			}
			hiI = int(v)
		}
		return o.SliceBoundsCopy(hasLo, loI, hasHi, hiI)
	}
	n := 0
	switch o := obj.(type) {
	case *VRawBuf:
		checkArena(o.arena, span)
		n = len(o.B)
	case string:
		n = len([]rune(o))
	default:
		panic(RtErr(span, "cannot slice %s", typeNameOf(obj)))
	}
	loI, hiI := 0, n
	if lo != nil {
		v, ok := ToInt(lo)
		if !ok {
			panic(RtErr(span, "slice bounds must be int"))
		}
		loI = int(v)
	}
	if hi != nil {
		v, ok := ToInt(hi)
		if !ok {
			panic(RtErr(span, "slice bounds must be int"))
		}
		hiI = int(v)
	}
	if loI < 0 {
		loI += n
	}
	if hiI < 0 {
		hiI += n
	}
	if loI < 0 {
		loI = 0
	}
	if hiI > n {
		hiI = n
	}
	if loI > hiI {
		loI = hiI
	}
	switch o := obj.(type) {
	case *VRawBuf:
		return &VRawBuf{B: o.B[loI:hiI], arena: o.arena}
	case string:
		return string([]rune(o)[loI:hiI])
	}
	panic("unreachable")
}

func setIndexValue(obj, idx, val Value, span Span) {
	obj = UnwrapRef(obj)
	checkArenaOf(obj, span)
	switch o := obj.(type) {
	case *VList:
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "list index must be int, got %s", typeNameOf(idx)))
		}
		n, inBounds := o.SetAt(i, val)
		if !inBounds {
			panic(RtErr(span, "list index out of range (len %d)", n))
		}
		return
	case *VDict:
		hk, ok := hashKey(idx)
		if !ok {
			panic(RtErr(span, "unhashable dict key type %s", typeNameOf(idx)))
		}
		o.Set(hk, val)
		return
	case *VRawBuf:
		checkArena(o.arena, span)
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "bytes index must be int, got %s", typeNameOf(idx)))
		}
		if i < 0 {
			i += int64(len(o.B))
		}
		if i < 0 || i >= int64(len(o.B)) {
			panic(RtErr(span, "bytes index out of range (len %d)", len(o.B)))
		}
		iv, ok := ToInt(val)
		if !ok {
			panic(RtErr(span, "bytes element must be int, got %s", typeNameOf(val)))
		}
		o.B[i] = byte(iv)
		return
	case *VRawPtr:
		checkArenaOf(o.Buf, span)
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "bytes index must be int, got %s", typeNameOf(idx)))
		}
		iv, ok := ToInt(val)
		if !ok {
			panic(RtErr(span, "bytes element must be int, got %s", typeNameOf(val)))
		}
		pos := o.Off + i
		if pos < 0 || pos >= int64(len(o.Buf.B)) {
			panic(RtErr(span, "raw pointer out of bounds (offset %d, len %d)", pos, len(o.Buf.B)))
		}
		o.Buf.B[pos] = byte(iv)
		return
	case *VArray:
		i, ok := ToInt(idx)
		if !ok {
			panic(RtErr(span, "array index must be int, got %s", typeNameOf(idx)))
		}
		if i < 0 {
			i += int64(o.Len())
		}
		if i < 0 || i >= int64(o.Len()) {
			panic(RtErr(span, "array index out of range (len %d)", o.Len()))
		}
		if _, err := o.Set(int(i), val, span); err != nil {
			panic(err)
		}
		return
	}
	panic(RtErr(span, "cannot assign index on %s", typeNameOf(obj)))
}

func setFieldValue(obj Value, name string, val Value, span Span) {
	obj = UnwrapRef(obj)
	checkArenaOf(obj, span)
	if st, ok := obj.(*VStruct); ok {
		if idx, ok := st.Type.FieldIdx[name]; ok {
			st.Fields[idx] = cloneFixedValue(val)
			return
		}
	}
	panic(RtErr(span, "%s has no field '%s'", typeNameOf(obj), name))
}

func (it *Interpreter) evalField(ex *FieldExpr, env *Env) Value {
	obj := UnwrapRef(it.evalExpr(ex.Obj, env))
	if ex.Optional {
		if obj == nil {
			return nil
		}
		if ov, ok := obj.(*VOption); ok {
			if !ov.Some {
				return nil
			}
			obj = ov.Val
		}
	}
	checkArenaOf(obj, ex.GetSpan())
	if OptionMethods[ex.Name] && !ex.Optional && !ownsMethod(obj, ex.Name, func(tn string) bool {
		it.mu.Lock()
		m := it.Methods[tn][ex.Name]
		it.mu.Unlock()
		return m != nil
	}) {
		// an option method on a present option (bound; called via CallMethod)
		return &VBoundMethod{Recv: obj, Name: ex.Name}
	}
	switch o := obj.(type) {
	case *VHTTPRequest:
		switch ex.Name {
		case "method":
			return o.Method
		case "path":
			return o.Path
		case "headers":
			return o.Headers
		case "body":
			return o.Body
		}
		panic(RtErr(ex.GetSpan(), "http-request has no field '%s'", ex.Name))
	case *VHTTPResponse:
		switch ex.Name {
		case "status":
			return o.Status
		case "body":
			return o.Body
		case "headers":
			return o.Headers
		case "proto":
			return o.Proto
		}
		panic(RtErr(ex.GetSpan(), "http-response has no field '%s'", ex.Name))
	case *VDatetime:
		switch ex.Name {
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
		if datetimeMethods[ex.Name] {
			return &VBoundMethod{Recv: o, Name: ex.Name}
		}
		panic(RtErr(ex.GetSpan(), "datetime has no field or method '%s'", ex.Name))
	case *VTuple:
		var idx int
		if _, err := fmt.Sscanf(ex.Name, "%d", &idx); err == nil && Itoa(idx) == ex.Name {
			if idx < 0 || idx >= len(o.Elems) {
				panic(RtErr(ex.GetSpan(), "tuple index %d out of range", idx))
			}
			return o.Elems[idx]
		}
		panic(RtErr(ex.GetSpan(), "tuple has no field '%s'", ex.Name))
	case *EnumTypeVal:
		arity, ok := o.VariantArity[ex.Name]
		if !ok {
			panic(RtErr(ex.GetSpan(), "enum %s has no variant '%s'", o.Name, ex.Name))
		}
		if arity == 0 {
			return &VEnumVal{EnumName: o.Name, Variant: ex.Name}
		}
		return &VEnumCtor{EnumName: o.Name, Variant: ex.Name, Arity: arity}
	case *VEnumVal:
		it.mu.Lock()
		m := it.Methods[o.EnumName][ex.Name]
		it.mu.Unlock()
		if m != nil {
			return &VBoundMethod{Recv: o, Name: ex.Name, IFn: m}
		}
		panic(RtErr(ex.GetSpan(), "enum %s has no method '%s'", o.EnumName, ex.Name))
	case *VStruct:
		if idx, ok := o.Type.FieldIdx[ex.Name]; ok {
			return o.Fields[idx]
		}
		// method as value?
		it.mu.Lock()
		m := it.Methods[o.Type.Name][ex.Name]
		it.mu.Unlock()
		if m != nil {
			return &VBoundMethod{Recv: o, Name: ex.Name, IFn: m}
		}
		panic(RtErr(ex.GetSpan(), "struct %s has no field or method '%s'", o.Type.Name, ex.Name))
	case *VModule:
		if v, ok := o.Members[ex.Name]; ok {
			return v
		}
		panic(RtErr(ex.GetSpan(), "module %s has no member '%s'", o.Name, ex.Name))
	default:
		// builtin method as bound value (list/string/map/option/result/fiber)
		if isBuiltinMethodName(obj, ex.Name) {
			return &VBoundMethod{Recv: obj, Name: ex.Name}
		}
		panic(RtErr(ex.GetSpan(), "%s has no field or method '%s'", typeNameOf(obj), ex.Name))
	}
}

type preparedCall struct {
	callee      Value
	recv        Value
	method      string
	hasMethod   bool
	optRecv     bool // checker: an option method on an option receiver
	constructed bool // callee already holds the constructed struct value
	args        []Value
	span        Span
	call        *CallExpr
}

func (it *Interpreter) prepareCall(ex *CallExpr, env *Env) (*preparedCall, bool) {
	// optional method call: handled inline (short-circuit), not prepared
	if fe, ok := ex.Fn.(*FieldExpr); ok && fe.Optional {
		return nil, false
	}
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		recv := UnwrapRef(it.evalExpr(fe.Obj, env))
		hasNamed := false
		for _, n := range ex.ArgNames {
			if n != "" {
				hasNamed = true
			}
		}
		if hasNamed {
			var member Value
			if mv, isMod := recv.(*VModule); isMod {
				member = mv.Members[fe.Name]
			}
			stt, isStruct := member.(*StructTypeVal)
			if !isStruct {
				panic(RtErr(ex.GetSpan(), "named arguments are only allowed for struct construction"))
			}
			var sargs []Value
			for _, a := range ex.Args {
				sargs = append(sargs, cloneFixedValue(it.evalArg(a, env)))
			}
			return &preparedCall{callee: constructStruct(stt, ex, sargs, ex.GetSpan()), constructed: true, args: sargs, span: ex.GetSpan(), call: ex}, true
		}
		var args []Value
		for _, a := range ex.Args {
			args = append(args, cloneFixedValue(it.evalArg(a, env)))
		}
		return &preparedCall{recv: recv, method: fe.Name, hasMethod: true, optRecv: fe.OptRecv, args: args, span: ex.GetSpan(), call: ex}, true
	}
	callee := it.evalExpr(ex.Fn, env)
	var args []Value
	for _, a := range ex.Args {
		args = append(args, cloneFixedValue(it.evalArg(a, env)))
	}
	if stt, ok := callee.(*StructTypeVal); ok {
		return &preparedCall{callee: constructStruct(stt, ex, args, ex.GetSpan()), constructed: true, args: args, span: ex.GetSpan(), call: ex}, true
	}
	if len(ex.ArgNames) > 0 {
		for _, n := range ex.ArgNames {
			if n != "" {
				panic(RtErr(ex.GetSpan(), "named arguments are only allowed for struct construction"))
			}
		}
	}
	return &preparedCall{callee: callee, args: args, span: ex.GetSpan(), call: ex}, true
}

func (it *Interpreter) executePrepared(p *preparedCall) Value {
	if p.optRecv {
		v, err := CallOptionMethod(p.recv, p.method, p.args, it.ctx)
		if err != nil {
			if ve, ok := err.(*VantaError); ok && ve.Span.Line == 0 {
				ve.Span = p.span
			}
			panic(err)
		}
		return v
	}
	if p.hasMethod {
		v, err := it.CallMethod(p.recv, p.method, p.args, p.span)
		if err != nil {
			panic(err)
		}
		return v
	}
	if p.constructed {
		return p.callee
	}
	v, err := it.CallValue(p.callee, p.args, p.span)
	if err != nil {
		panic(err)
	}
	return v
}

func (it *Interpreter) evalCall(ex *CallExpr, env *Env) Value {
	if fe, ok := ex.Fn.(*FieldExpr); ok && fe.Optional {
		recv := it.evalExpr(fe.Obj, env)
		if recv == nil {
			return nil
		}
		if ov, isOpt := recv.(*VOption); isOpt {
			if !ov.Some {
				return nil
			}
			recv = ov.Val
		}
		var args []Value
		for _, a := range ex.Args {
			args = append(args, cloneFixedValue(it.evalExpr(a, env)))
		}
		v, err := it.CallMethod(recv, fe.Name, args, ex.GetSpan())
		if err != nil {
			panic(err)
		}
		return v
	}
	p, _ := it.prepareCall(ex, env)
	v := it.executePrepared(p)
	if p.hasMethod {
		it.dropTempReceiver(ex, p.recv, v, env)
	}
	return v
}

func constructStruct(stt *StructTypeVal, call *CallExpr, args []Value, span Span) Value {
	fields := make([]Value, len(stt.Fields))
	filled := make([]bool, len(stt.Fields))
	hasNamed := false
	for _, n := range call.ArgNames {
		if n != "" {
			hasNamed = true
		}
	}
	if hasNamed {
		// named fill; positional fill rest in order
		posIdx := 0
		for i, a := range args {
			name := ""
			if i < len(call.ArgNames) {
				name = call.ArgNames[i]
			}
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
	} else {
		if len(args) != len(fields) {
			panic(RtErr(span, "struct %s expects %d field(s), got %d", stt.Name, len(fields), len(args)))
		}
		copy(fields, args)
		for i := range filled {
			filled[i] = true
		}
	}
	for i, ok := range filled {
		if !ok {
			panic(RtErr(span, "missing field '%s' for struct %s", stt.Fields[i], stt.Name))
		}
	}
	return &VStruct{Type: stt, Fields: fields}
}

// CallValue invokes any callable value.
func (it *Interpreter) CallValue(fn Value, args []Value, span Span) (result Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case *VantaError:
				err = e
			case CtlReturn:
				result = e.Val
			case CtlExit:
				err = &ExitError{Code: e.Code}
			case *ExitError:
				err = e
			default:
				panic(r)
			}
		}
	}()
	switch f := fn.(type) {
	case *IFunc:
		return it.callIFunc(f, args, nil, false, span), nil
	case *VBuiltin:
		return f.Fn(it.ctx, DerefBuiltinArgs(f.Name, args))
	case *VBoundMethod:
		if f.IFn != nil {
			return it.callIFunc(f.IFn, args, f.Recv, true, span), nil
		}
		return it.CallMethod(f.Recv, f.Name, args, span)
	case *VEnumCtor:
		if len(args) != f.Arity {
			return nil, RtErr(span, "variant %s.%s expects %d argument(s), got %d", f.EnumName, f.Variant, f.Arity, len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VEnumVal{EnumName: f.EnumName, Variant: f.Variant, Fields: cp}, nil
	case *StructTypeVal:
		// positional construction without names (ctx path)
		if len(args) != len(f.Fields) {
			return nil, RtErr(span, "struct %s expects %d field(s), got %d", f.Name, len(f.Fields), len(args))
		}
		cp := make([]Value, len(args))
		copy(cp, args)
		return &VStruct{Type: f, Fields: cp}, nil
	case *VMClosure:
		return nil, RtErr(span, "internal error: VM closure in interpreter")
	}
	return nil, RtErr(span, "cannot call %s", typeNameOf(fn))
}

func envGen(env *Env) *VGenerator {
	if v, ok := env.Get("__gen"); ok {
		if g, ok := v.(*VGenerator); ok {
			return g
		}
	}
	return nil
}

func (it *Interpreter) callIFunc(f *IFunc, args []Value, self Value, hasSelf bool, span Span) Value {
	if f.IsGenerator {
		// arity check up front (before spawning)
		ai := 0
		if hasSelf && len(f.Params) > 0 && f.Params[0] == "self" {
			ai = 1
		}
		if len(args) != len(f.Params)-ai {
			panic(RtErr(span, "function %s expects %d argument(s), got %d", fnDisplayName(f), len(f.Params)-ai, len(args)))
		}
		ch := &VChan{Ch: make(chan Value)}
		gen := &VGenerator{Ch: ch.Ch, Stop: make(chan struct{}), Resume: make(chan struct{})}
		go func() {
			defer close(ch.Ch)
			defer func() {
				switch r := recover().(type) {
				case ctlGenDone:
					// stopped via close(): normal completion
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
			it.callIFuncInner(f, args, self, hasSelf, span, ch, gen)
		}()
		return gen
	}
	return it.callIFuncInner(f, args, self, hasSelf, span, nil, nil)
}

func memoArgsKey(args []Value) string {
	var sb strings.Builder
	for i, a := range args {
		if i > 0 {
			sb.WriteByte('\x1f')
		}
		sb.WriteString(typeNameOf(a))
		sb.WriteByte(':')
		writeValueStr(&sb, a, true)
	}
	return sb.String()
}

func (it *Interpreter) callIFuncInner(f *IFunc, args []Value, self Value, hasSelf bool, span Span, genCh *VChan, gen *VGenerator) Value {
	if f.Body == nil {
		panic(RtErr(span, "%s", it.ctx.externError(fnDisplayName(f))))
	}
	if it.depth.Add(1) > maxCallDepth {
		it.depth.Add(-1)
		panic(RtErr(span, "stack overflow (call depth exceeded)"))
	}
	defer func() { it.depth.Add(-1) }()
	it.callMu.Lock()
	it.callStack = append(it.callStack, fmt.Sprintf("at %s (%s)", fnDisplayName(f), f.Span.String()))
	it.callMu.Unlock()
	if it.ProfHook != nil {
		fnName := fnDisplayName(f)
		it.ProfHook(true, fnName, f.Span)
		defer it.ProfHook(false, fnName, f.Span)
	}
	defer func() {
		it.callMu.Lock()
		if len(it.callStack) > 0 {
			it.callStack = it.callStack[:len(it.callStack)-1]
		}
		it.callMu.Unlock()
	}()
	curFn, curArgs, curSelf, curHasSelf := f, args, self, hasSelf
	var memoFn *IFunc
	var memoKey string
	if curFn.Memo && curFn.MemoCache != nil {
		memoKey = memoArgsKey(curArgs)
		if cached, hit := curFn.MemoCache.Get(memoKey); hit {
			return cached
		}
		memoFn = curFn
	}
	var result Value
	for {
		it.callMu.Lock()
		if len(it.callStack) > 0 {
			it.callStack[len(it.callStack)-1] = fmt.Sprintf("at %s (%s)", fnDisplayName(curFn), curFn.Span.String())
		}
		it.callMu.Unlock()
		callEnv := newEnv(curFn.Env)
		callEnv.isFnBoundary = true
		if genCh != nil {
			callEnv.define("__gen_ch", genCh)
			callEnv.define("__gen", gen)
		}
		ai := 0
		if curHasSelf && len(curFn.Params) > 0 && curFn.Params[0] == "self" {
			callEnv.define("self", curSelf)
			ai = 1
		} else if curHasSelf {
			callEnv.define("self", curSelf)
		}
		rest := curArgs
		need := len(curFn.Params) - ai
		if len(rest) != need {
			panic(RtErr(span, "function %s expects %d argument(s), got %d", fnDisplayName(curFn), need, len(rest)))
		}
		for i := 0; i < len(curFn.Params); i++ {
			if i == 0 && curHasSelf && curFn.Params[0] == "self" {
				continue
			}
			callEnv.define(curFn.Params[i], rest[i-ai])
		}
		for _, req := range curFn.Requires {
			if !truthy(it.evalExpr(req, callEnv)) {
				panic(RtErr(req.GetSpan(), "contract violation in %s: requires failed: %s", contractFnName(curFn), ContractExprText(req)))
			}
		}
		var panicVal interface{}
		var tail *ctlTailCall
		func() {
			defer func() {
				switch r := recover().(type) {
				case CtlReturn:
					result = r.Val
				case ctlTailCall:
					tail = &r
				case *VantaError:
					if r.Trace == nil {
						r.Trace = it.traceSnapshot()
					}
					panicVal = r
				case nil:
				default:
					panicVal = r
				}
			}()
			result = it.ExecStmts(curFn.Body, callEnv)
		}()
		// A tail call is not optimised when this frame still has work to do
		// after the callee returns: pending defers, or `ensures` contracts
		// to check against the result. The callee then runs here as an
		// ordinary call. (A memoised callee also takes the ordinary path so
		// its cache is consulted.)
		if tail != nil && panicVal == nil && (len(curFn.Ensures) > 0 || tail.Fn.Memo || envHasDefers(callEnv)) {
			t := tail
			tail = nil
			func() {
				defer func() {
					if r := recover(); r != nil {
						if ve, ok := r.(*VantaError); ok && ve.Trace == nil {
							ve.Trace = it.traceSnapshot()
						}
						panicVal = r
					}
				}()
				result = cloneFixedValue(it.callIFunc(t.Fn, t.Args, t.Self, t.HasSelf, t.Span))
			}()
		}
		if panicVal == nil && tail == nil && len(curFn.Ensures) > 0 {
			ensEnv := newEnv(callEnv)
			ensEnv.define("result", result)
			for _, ens := range curFn.Ensures {
				if !truthy(it.evalExpr(ens, ensEnv)) {
					panicVal = RtErr(ens.GetSpan(), "contract violation in %s: ensures failed: %s", contractFnName(curFn), ContractExprText(ens))
					break
				}
			}
		}
		// deferred calls run LIFO on every exit path (return, error, throw),
		// then drop() of remaining locals in reverse declaration order.
		// On a tail call, the outgoing frame's drops run before the replaced
		// frame starts (matching VM frame-exit order).
		if dp := runEnvDefers(callEnv); dp != nil && panicVal == nil {
			panicVal = dp
		}
		dropRoots := []Value{result}
		if curHasSelf {
			// a by-value self receiver is borrowed from the caller, which
			// keeps owning (and eventually drops) it; a temporary receiver
			// is dropped by the caller after the call (see evalCall)
			dropRoots = append(dropRoots, curSelf)
		}
		if tail != nil {
			dropRoots = append(dropRoots, tail.Args...)
			if tail.HasSelf {
				dropRoots = append(dropRoots, tail.Self)
			}
		}
		if dp := it.runEnvDrops(callEnv, dropRoots...); dp != nil && panicVal == nil {
			panicVal = dp
		}
		if tail != nil && panicVal == nil {
			if tail.Fn.Body == nil {
				panic(RtErr(tail.Span, "%s", ExternNeedsCompiledBackend(fnDisplayName(tail.Fn))))
			}
			curFn, curArgs, curSelf, curHasSelf = tail.Fn, tail.Args, tail.Self, tail.HasSelf
			continue
		}
		if panicVal != nil {
			panic(panicVal)
		}
		if memoFn != nil {
			memoFn.MemoCache.Put(memoKey, result)
		}
		return result
	}
}

func fnDisplayName(f *IFunc) string {
	if f.Name != "" {
		return f.Name
	}
	return "<anonymous>"
}

// contractFnName names f in contract-violation messages: "Type.method"
// for methods, as the --opt and --native backends do.
func contractFnName(f *IFunc) string {
	if f.Owner != "" && f.Name != "" {
		return f.Owner + "." + f.Name
	}
	return fnDisplayName(f)
}

// ---------- Match ----------

func (it *Interpreter) evalMatch(ex *MatchExpr, env *Env) Value {
	scrut := it.evalExpr(ex.Scr, env)
	for _, arm := range ex.Arms {
		for _, pat := range arm.Patterns {
			binds := map[string]Value{}
			if matchPattern(pat, scrut, binds) {
				armEnv := newEnv(env)
				for k, v := range binds {
					armEnv.define(k, v)
				}
				if arm.Guard != nil && !truthy(it.evalExpr(arm.Guard, armEnv)) {
					continue
				}
				return it.evalExpr(arm.Body, armEnv)
			}
		}
	}
	panic(RtErr(ex.GetSpan(), "match is non-exhaustive: no pattern matched %s", VantaStr(scrut)))
}

// matchPattern returns true and fills binds on success.
func matchPattern(pat Pattern, v Value, binds map[string]Value) bool {
	switch pp := pat.(type) {
	case *PatWildcard:
		return true
	case *PatVar:
		binds[pp.Name] = v
		return true
	case *PatLiteral:
		lit := literalValue(pp.Value)
		return valuesEqual(lit, v)
	case *PatSome:
		// some(p) matches every present value (options are not wrapped)
		v = OptNorm(v)
		if v == nil {
			return false
		}
		return matchPattern(pp.Inner, v, binds)
	case *PatOk:
		if rv, ok := v.(*VResult); ok && rv.Ok {
			return matchPattern(pp.Inner, rv.Val, binds)
		}
		return false
	case *PatErr:
		if rv, ok := v.(*VResult); ok && !rv.Ok {
			return matchPattern(pp.Inner, rv.Val, binds)
		}
		return false
	case *PatTuple:
		tv, ok := v.(*VTuple)
		if !ok || len(tv.Elems) != len(pp.Elems) {
			return false
		}
		saved := map[string]Value{}
		for k, val := range binds {
			saved[k] = val
		}
		for i, ep := range pp.Elems {
			if !matchPattern(ep, tv.Elems[i], binds) {
				for k := range binds {
					delete(binds, k)
				}
				for k, val := range saved {
					binds[k] = val
				}
				return false
			}
		}
		return true
	case *PatList:
		lv, ok := v.(*VList)
		if !ok {
			return false
		}
		elems := lv.Snapshot()
		if len(elems) != len(pp.Elems) {
			return false
		}
		// snapshot binds in case of partial failure
		saved := map[string]Value{}
		for k, val := range binds {
			saved[k] = val
		}
		for i, ep := range pp.Elems {
			if !matchPattern(ep, elems[i], binds) {
				for k := range binds {
					delete(binds, k)
				}
				for k, val := range saved {
					binds[k] = val
				}
				return false
			}
		}
		return true
	case *PatEnum:
		ev, ok := v.(*VEnumVal)
		if !ok || ev.EnumName != pp.EnumName || ev.Variant != pp.Variant || len(ev.Fields) != len(pp.Args) {
			return false
		}
		saved := map[string]Value{}
		for k, val := range binds {
			saved[k] = val
		}
		for i, ap := range pp.Args {
			if !matchPattern(ap, ev.Fields[i], binds) {
				for k := range binds {
					delete(binds, k)
				}
				for k, val := range saved {
					binds[k] = val
				}
				return false
			}
		}
		return true
	case *PatStruct:
		sv, ok := v.(*VStruct)
		if !ok || sv.Type.Name != pp.Name {
			return false
		}
		saved := map[string]Value{}
		for k, val := range binds {
			saved[k] = val
		}
		for _, f := range pp.Fields {
			var fv Value
			if strings.HasPrefix(f.Name, "__") {
				var idx int
				fmt.Sscanf(f.Name[2:], "%d", &idx)
				if idx < 0 || idx >= len(sv.Fields) {
					return false
				}
				fv = sv.Fields[idx]
			} else {
				idx, ok := sv.Type.FieldIdx[f.Name]
				if !ok {
					for k := range binds {
						delete(binds, k)
					}
					for k, val := range saved {
						binds[k] = val
					}
					return false
				}
				fv = sv.Fields[idx]
			}
			if f.Pat != nil && !matchPattern(f.Pat, fv, binds) {
				for k := range binds {
					delete(binds, k)
				}
				for k, val := range saved {
					binds[k] = val
				}
				return false
			}
		}
		return true
	}
	return false
}

func literalValue(e Expr) Value {
	switch ex := e.(type) {
	case *IntLit:
		return ex.Val
	case *FloatLit:
		return ex.Val
	case *StringLit:
		return ex.Val
	case *BoolLit:
		return ex.Val
	case *NilLit:
		return nil
	}
	return nil
}

// ---------- Spawn (fibers) ----------

func (it *Interpreter) evalSpawn(ex *SpawnExpr, env *Env) Value {
	f := &VFiber{done: make(chan struct{})}
	bodyEnv := newEnv(env)
	go func() {
		defer close(f.done)
		var panicVal interface{}
		func() {
			defer func() { panicVal = recover() }()
			// `return g(x)` in the body must not escape as a tail-call request.
			f.result = it.noTail(func() Value { return it.ExecStmts(ex.Body, bodyEnv) })
		}()
		dp := it.runEnvDrops(bodyEnv)
		switch r := panicVal.(type) {
		case CtlReturn:
			f.result = r.Val
		case *VantaError:
			f.err = r
		case CtlExit:
			f.err = &ExitError{Code: r.Code}
		case nil:
			if dp != nil {
				if ve, ok := dp.(*VantaError); ok {
					f.err = ve
				} else {
					f.err = fmt.Errorf("%v", dp)
				}
			}
		default:
			f.err = fmt.Errorf("%v", r)
		}
	}()
	return f
}

// ---------- Method calls ----------

func (it *Interpreter) CallMethod(recv Value, name string, args []Value, span Span) (result Value, err error) {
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
				panic(r)
			}
		}
	}()
	checkArenaOf(recv, span)
	// an option method on a present option (the value itself) or on none
	if OptionMethods[name] && !ownsMethod(recv, name, func(tn string) bool {
		it.mu.Lock()
		m := it.Methods[tn][name]
		it.mu.Unlock()
		return m != nil
	}) {
		v, oerr := CallOptionMethod(recv, name, args, it.ctx)
		if ve, ok := oerr.(*VantaError); ok && ve.Span.Line == 0 {
			ve.Span = span
		}
		if oerr != nil {
			return nil, oerr
		}
		return v, nil
	}
	// enum variant constructor via Enum.Variant(args...)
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
	// enum impl method?
	if ev, ok := recv.(*VEnumVal); ok {
		it.mu.Lock()
		m := it.Methods[ev.EnumName][name]
		it.mu.Unlock()
		if m != nil {
			return it.callIFunc(m, args, recv, true, span), nil
		}
		return nil, RtErr(span, "enum %s has no method '%s'", ev.EnumName, name)
	}
	// struct impl method?
	if sv, ok := recv.(*VStruct); ok {
		it.mu.Lock()
		m := it.Methods[sv.Type.Name][name]
		it.mu.Unlock()
		if m != nil {
			return it.callIFunc(m, args, recv, true, span), nil
		}
		// field holding a callable?
		if idx, ok := sv.Type.FieldIdx[name]; ok {
			fv := sv.Fields[idx]
			switch fv.(type) {
			case *IFunc, *VBuiltin, *VBoundMethod, *VMClosure:
				return it.CallValue(fv, args, span)
			}
			return nil, RtErr(span, "field '%s' of %s is not callable", name, sv.Type.Name)
		}
		return nil, RtErr(span, "struct %s has no method or field '%s'", sv.Type.Name, name)
	}
	if mv, ok := recv.(*VModule); ok {
		member, found := mv.Members[name]
		if !found {
			return nil, RtErr(span, "module %s has no member '%s'", mv.Name, name)
		}
		return it.CallValue(member, args, span)
	}
	// builtin methods (list/string/map/option/result/fiber)
	if v, handled, berr := callBuiltinMethod(recv, name, args, it.ctx, it); handled {
		return v, berr
	}
	return nil, RtErr(span, "%s has no method '%s'", typeNameOf(recv), name)
}

// attachTrace snapshots the interpreter call stack into the error.
func (it *Interpreter) attachTrace(ve *VantaError) {
	it.callMu.Lock()
	defer it.callMu.Unlock()
	if len(it.callStack) == 0 {
		return
	}
	trace := make([]string, len(it.callStack))
	for i, s := range it.callStack {
		trace[len(it.callStack)-1-i] = s
	}
	ve.Trace = trace
}

// traceSnapshot returns a copy of the call stack (innermost first).
func (it *Interpreter) traceSnapshot() []string {
	it.callMu.Lock()
	defer it.callMu.Unlock()
	trace := make([]string, len(it.callStack))
	for i, s := range it.callStack {
		trace[len(it.callStack)-1-i] = s
	}
	return trace
}

// cloneFixedValue copies fixed-size arrays (value semantics); identity else.
func cloneFixedValue(v Value) Value {
	if arr, ok := v.(*VArray); ok && arr.Fixed > 0 {
		return arr.Clone()
	}
	return v
}

// fixedTypeInfo resolves element kind + length for a TypFixedArray type.
func (it *Interpreter) fixedTypeInfo(te *TypeExpr, env *Env) (string, int) {
	kind := "i64"
	if len(te.Args) > 0 && te.Args[0].Kind == TypNamed {
		switch te.Args[0].Name {
		case "float", "f64":
			kind = "f64"
		case "u8":
			kind = "u8"
		}
	}
	n := te.Len
	if te.LenExpr != nil && n == 0 {
		vars := map[string]Value{}
		for e := env; e != nil; e = e.parent {
			for k, v := range e.Snapshot() {
				if _, exists := vars[k]; !exists {
					vars[k] = v
				}
			}
		}
		if v, ok := EvalConstExpr(te.LenExpr, vars, it.constFns); ok {
			if iv, ok2 := ToInt(v); ok2 {
				n = int(iv)
			}
		}
	}
	if te.LenName != "" {
		if v, ok := env.Get(te.LenName); ok {
			if iv, ok2 := ToInt(v); ok2 {
				n = int(iv)
			}
		}
	}
	return kind, n
}

// tailTarget resolves a prepared call to a tail-callable *IFunc, if any.
func (p *preparedCall) tailTarget(it *Interpreter) (*IFunc, Value, bool, bool) {
	if p.constructed {
		return nil, nil, false, false
	}
	if p.hasMethod {
		if sv, ok := p.recv.(*VStruct); ok {
			it.mu.Lock()
			m := it.Methods[sv.Type.Name][p.method]
			it.mu.Unlock()
			if m != nil {
				return m, p.recv, true, true
			}
		}
		if mv, ok := p.recv.(*VModule); ok {
			if m, ok2 := mv.Members[p.method].(*IFunc); ok2 {
				return m, nil, false, true
			}
		}
		return nil, nil, false, false
	}
	switch c := p.callee.(type) {
	case *IFunc:
		return c, nil, false, true
	case *VBoundMethod:
		if c.IFn != nil {
			return c.IFn, c.Recv, true, true
		}
	}
	return nil, nil, false, false
}

// evalArg evaluates a call argument, applying the checker's run-time boundary
// check for a dynamically typed argument to a typed parameter.
func (it *Interpreter) evalArg(a Expr, env *Env) Value {
	v := it.evalExpr(a, env)
	if a.DynWant() != nil {
		v = dynCheck(a, v, a.GetSpan())
	}
	return v
}
