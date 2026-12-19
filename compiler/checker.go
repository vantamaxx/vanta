// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ---------- Resolved types ----------

// VType and its constructors live in compiler/vtype.go (aliased in
// compiler_shim.go).

type ifaceInfo struct {
	Methods map[string]*VType // name -> fn type (including self param)
}

// compatibleT is Compatible() plus interface conformance (needs checker state).
func (c *Checker) compatibleT(expected, actual *VType) bool {
	if expected == nil || actual == nil {
		return true
	}
	if expected.Kind == "iface" {
		if actual.Kind == "iface" {
			return expected.Name == actual.Name
		}
		if actual.Kind == "struct" {
			return c.ConformsTo(actual, expected.Name)
		}
		if actual.Kind == "any" || actual.Kind == "typevar" {
			return true
		}
		return false
	}
	return Compatible(expected, actual)
}

func (c *Checker) ConformsTo(actual *VType, ifaceName string) bool {
	iface, ok := c.Ifaces[ifaceName]
	if !ok {
		return true
	}
	if actual.StructAny {
		return true
	}
	info := c.Structs[actual.Name]
	if info == nil {
		return true
	}
	for name, isig := range iface.Methods {
		msig, ok := info.Methods[name]
		if !ok {
			return false
		}
		if len(msig.Params) != len(isig.Params) {
			return false
		}
	}
	return true
}

// ---------- Checker ----------

type activeBorrow struct {
	target  *sym // borrowed variable (resolved symbol, not its name)
	holder  *sym // variable holding the reference (nil if anonymous)
	mutable bool
	field   string // non-empty for a direct field borrow (`&p.x` / `&mut p.x`)
	pos     Span
}

// refRoot is one variable that a value may hold a reference into.
type refRoot struct {
	sym      *sym
	Name     string
	mutable  bool
	field    string // non-empty for a direct field borrow (`&p.x` / `&mut p.x`)
	reborrow bool   // reference derived through a reference-typed variable (not into its own storage)
	capture  bool   // an owned value captured by a closure (pins it; not a real reference)
}

type spawnFrame struct {
	outer  *scope
	body   *scope
	span   Span
	seen   map[*sym]bool
	moved  map[*sym]bool
	shared map[*sym]bool
}

// capturesScope reports whether a binding declared in sc is outside the spawn
// body (so the fiber shares it with its spawner): declared in the scope the
// spawn appears in, a scope enclosing it, or a scope nested in it, but not
// inside the body itself.
func (sf *spawnFrame) capturesScope(sc *scope) bool {
	if sc == nil || sf.body.encloses(sc) {
		return false
	}
	// also every enclosing block: a variable declared further out is just as
	// shared with the fiber as one declared next to the spawn
	return sf.outer.encloses(sc) || sc.encloses(sf.outer)
}

type sym struct {
	Typ           *VType
	mutable       bool
	isConst       bool
	Builtin       bool
	isParam       bool
	FnDepth       int
	arenaID       int         // >0: value derived from arena with this id
	isArena       bool        // this variable IS an arena handle
	isChan        bool        // used as a channel operand (`ch <- v` or `<-ch`)
	inferredEmpty bool        // unannotated `let x = []` whose elem type may be refined by .push()
	inferredList  bool        // unannotated `let x = []` refined via .push() (widen on mixed push)
	initExpr      Expr        // initializer expression for an unannotated `let x = []`
	Name          string      // declared name
	DeclPos       Span        // span of the declaring name token (0 when untracked; semantic edits)
	Scope         *scope      // declaring scope
	refs          []refRoot   // variables this value may hold references into
	bind          string      // "" for let/param bindings; "for", "pattern" or "catch" otherwise
	noMove        bool        // loop variable standing for an element of the iterated collection
	decl          *FnDecl     // named function this symbol denotes (if any)
	fnExpr        *FnExpr     // closure literal this variable was initialised with (if any)
	rangeHi       *sym        // loop variable of `for v in 0..hi`: the symbol of `hi`
	fnScope       *scope      // scope the function denoted by decl/fnExpr was declared in
	fnTargets     []*sbTarget // candidate targets when a local holds a runtime-chosen function
	identKnown    bool        // parameter standing for a known function (sandboxed call-site check)
	id            int         // stable ordering key (see alias.go)
	link          *aliasLink  // synthetic flow fact: two variables share storage
	poisonOf      *sym        // synthetic flow fact: this variable's shared value was modified
}

type scope struct {
	vars    map[string]*sym
	borrows map[*sym][]activeBorrow
	parent  *scope
	FnDepth int      // function nesting depth of the scope
	owner   *Checker // checker that created the root scope (semantic-edit registries)
}

func newScope(parent *scope) *scope {
	s := &scope{vars: map[string]*sym{}, parent: parent}
	if parent != nil {
		s.FnDepth = parent.FnDepth
		s.owner = parent.owner
	}
	return s
}

// addBorrow records that `holder` borrows `target` until this scope ends.
// Borrows are keyed by resolved symbol, so an unrelated variable that merely
// shares the name is never considered borrowed.
func (s *scope) addBorrow(target, holder *sym, mutable bool, pos Span) {
	s.addBorrowField(target, holder, mutable, "", pos)
}

func (s *scope) addBorrowField(target, holder *sym, mutable bool, field string, pos Span) {
	if target == nil || target == holder {
		return
	}
	if s.borrows == nil {
		s.borrows = map[*sym][]activeBorrow{}
	}
	for _, b := range s.borrows[target] {
		if b.holder == holder && b.mutable == mutable && b.field == field {
			return
		}
	}
	s.borrows[target] = append(s.borrows[target], activeBorrow{target: target, holder: holder, mutable: mutable, field: field, pos: pos})
}

func fieldsOverlap(a, b string) bool {
	if a == "" || b == "" || a == b || isElemTok(a) || isElemTok(b) {
		return true
	}
	return strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".")
}

// releaseBorrows drops the borrows held by `holder` that were registered in
// this scope (used when a reference variable is unconditionally rebound).
func (s *scope) releaseBorrows(holder *sym) {
	for t, bs := range s.borrows {
		kept := bs[:0]
		for _, b := range bs {
			if b.holder != holder {
				kept = append(kept, b)
			}
		}
		if len(kept) == 0 {
			delete(s.borrows, t)
		} else {
			s.borrows[t] = kept
		}
	}
}

func (s *scope) activeBorrows(target *sym) (hasShared bool, hasMut bool) {
	return s.activeBorrowsForField(target, "")
}

func (s *scope) activeBorrowsForField(target *sym, field string) (hasShared bool, hasMut bool) {
	if target == nil {
		return
	}
	for sc := s; sc != nil; sc = sc.parent {
		if sc.borrows == nil {
			continue
		}
		for _, b := range sc.borrows[target] {
			if !fieldsOverlap(b.field, field) {
				continue
			}
			if b.mutable {
				hasMut = true
			} else {
				hasShared = true
			}
		}
	}
	return
}

// encloses reports whether scope s is `inner` or one of its ancestors.
func (s *scope) encloses(inner *scope) bool {
	for sc := inner; sc != nil; sc = sc.parent {
		if sc == s {
			return true
		}
	}
	return false
}

func (s *scope) lookup(name string) (*sym, bool) {
	for sc := s; sc != nil; sc = sc.parent {
		if v, ok := sc.vars[name]; ok {
			return v, true
		}
	}
	return nil, false
}
func (s *scope) define(name string, sy *sym) {
	sy.Name = name
	sy.Scope = s
	if sy.FnDepth == 0 {
		sy.FnDepth = s.FnDepth
	}
	s.vars[name] = sy
	if s.owner != nil {
		s.owner.AllSyms = append(s.owner.AllSyms, sy)
	}
}

type structInfo struct {
	Name       string
	Generics   []string
	Fields     map[string]*VType
	FieldOrder []string
	Methods    map[string]*VType // name -> fn type (including self param)
}

type enumInfo struct {
	Name         string
	Generics     []string
	Variants     map[string][]*VType
	VariantOrder []string
	Methods      map[string]*VType
}

// Exported aliases for driver/semantic-edit access (see compiler_shim.go).
type Sym = sym
type Scope = scope
type StructInfo = structInfo
type EnumInfo = enumInfo

type Checker struct {
	errors     []string
	Structs    map[string]*structInfo
	Enums      map[string]*enumInfo
	Ifaces     map[string]*ifaceInfo
	fileDir    string
	file       string
	visited    map[string]bool // module files already checked (cycle guard)
	loopDepth  int
	FnDepth    int
	retStack   []*VType   // declared/expect return types; nil entry = infer
	retInfer   [][]*VType // explicit return types seen, parallel to retStack
	yieldInfer [][]*VType // yielded element types seen, parallel to retStack
	Generics   []string   // current generic params in scope (fn-local)
	// module exports collected when checking an imported file
	lastExports map[string]*VType
	// recorded types (filled when non-nil; used by the native transpiler)
	types    map[Expr]*VType
	patTypes map[Pattern]*VType
	// arena lifetime analysis
	taints        map[Expr]int
	taintsEnabled bool
	unsafeDepth   int
	arenaSeq      int
	freedArenas   map[int]bool
	Drops         map[string]bool // struct name -> has drop method
	consTInts     map[string]int64
	constVals     map[string]Value
	constFns      map[string]*FnDecl
	// reference-escape analysis: variables each expression may reference
	refs     map[Expr][]refRoot
	patRefs  []refRoot   // roots of the current match scrutinee (bound by patterns)
	capStack []*capFrame // enclosing closures collecting captured references
	// move analysis (flow-sensitive): moved drop-typed variables -> move site
	moved map[*sym]Span
	loops []*loopFrame
	// trailing expression statements whose value is void (missing-return analysis)
	voidStmts map[*ExprStmt]bool
	// expressions whose alternatives had incompatible concrete types (type collapsed to any)
	mixed map[Expr][]*VType
	// more precise types of some calls, used only for checking (the recorded
	// expression types that code generators consume are left unchanged):
	// generic calls with their type parameters substituted, and calls of
	// functions that produce no value (void)
	refined map[Expr]*VType
	// ownership rules (see "Ownership rules" at the end of this file)
	exprT       map[Expr]*VType               // checked type of every expression (always recorded)
	parFrames   []*parFrame                   // enclosing `par for` bodies
	fnBounds    []int                         // fnDepth of each enclosing function/closure body (not spawn)
	fxStack     []*fxFrame                    // enclosing function/closure bodies collecting effects
	fx          map[interface{}]*fnFx         // *FnDecl / *FnExpr -> effects of its body
	pendingFx   interface{}                   // key for the function body about to be checked
	deferred    []func()                      // checks that need whole-program effects
	callMoves   map[*CallExpr]bool            // calls that take ownership of their arguments (no reborrow)
	fnInfos     map[*FnDecl]*fnInfo           // every declared function/method
	fnByName    map[string]*FnDecl            // declared functions by name
	MethodDecls map[string]map[string]*FnDecl // struct name -> method name -> declaration
	mutParams   map[*FnDecl][]bool            // per declaration: which parameters it mutates in place
	keptParams  map[*FnDecl][]bool            // per declaration: which parameters it keeps (stores) beyond the call
	mutDirty    bool
	patNoMove   bool // pattern bindings of the current match cannot be moved out
	// value semantics of aggregates and call summaries (see alias.go)
	linkSyms     map[aliasLink]*sym
	poisonSyms   map[*sym]*sym
	poisonWhy    map[*sym]string
	extShareSyms map[*sym]*sym
	extShareWhy  map[*sym]string
	symSeq       int
	aliasR       map[Expr][]aliasRoot // what each expression's value shares storage with
	aliasSeen    map[Expr]int
	aliasGen     int
	patAlias     []aliasRoot // roots of the current match scrutinee
	frames       []*aliasFrame
	sbNext       *sbRequest
	summaries    map[sumKey]*fnSummary
	inlineSums   map[*FnExpr]*fnSummary
	specCount    map[interface{}]int
	sbDepth      int
	sbCount      int
	repassDepth  int
	repassed     bool
	// option flow narrowing (option_sema.go): variables currently known to
	// be present, uses of narrowed variables (-> the variable's option type),
	// and names some function or closure assigns from outside its body
	narrowed       map[*sym]*VType
	NarrowUses     map[Expr]*VType
	capAssigned    map[string]bool
	keepOption     Expr               // receiver of an option method: not narrowed
	optCalls       map[*CallExpr]bool // o?.m() calls on an option receiver
	fnScope        map[*FnDecl]*scope
	modScope       map[*VType]*scope // imported file module -> its top-level scope
	callResolved   bool              // the call being processed resolved to a checked body
	patMoveBinds   int               // move-only pattern bindings created by the current match
	spawnFrames    []*spawnFrame
	fieldReadSym   *sym
	fieldReadPath  string
	exprFnTargets  map[Expr][]*sbTarget
	stmtPos        map[Expr]bool
	allowAnyIf     bool
	fnParamHints   []*VType
	LinkLibs       []string
	Headers        []string
	IncludeDirs    []string
	Verify         *VerifyInfo
	stdMods        map[*VType]bool // module types of imported stdlib modules (members are exact)
	shadowDone     map[*ImportStmt]bool
	patNameDone    map[*PatVar]bool
	modTypes       map[string]*importedTypes // import alias -> the types it exports (qualified type names)
	qualDone       map[*TypeExpr]bool
	fibers         *fiberState     // spawn captures borrowed by live fibers (spawn_borrow.go)
	externTypes    map[string]bool // opaque C handle types from `extern type Name`
	externSig      int             // > 0 while resolving an extern fn signature
	elem           elemState       // disjoint element borrows and swaps (disjoint.go)
	aliasSlotStore bool            // aliasMutate: list element store, partners stay valid (alias.go)
	// Semantic-edit registries (semantic_edit.go): every symbol defined in a
	// scope owned by this checker, and the symbol each checked VarExpr
	// resolved to. Speculative re-checks may overwrite resolved entries
	// with a same-declaration symbol from a later pass; consumers group by
	// declPos, which is stable across passes.
	Resolved map[Expr]*sym
	AllSyms  []*sym
}

// recordResolved notes that expression e resolved to symbol sy.
func (c *Checker) recordResolved(e Expr, sy *sym) {
	if c.Resolved == nil {
		c.Resolved = map[Expr]*sym{}
	}
	c.Resolved[e] = sy
}

func appendUniqueStr(dst []string, v string) []string {
	for _, s := range dst {
		if s == v {
			return dst
		}
	}
	return append(dst, v)
}

func (c *Checker) recordLinkDirective(d *LinkDirectiveStmt) {
	if d == nil {
		return
	}
	switch d.Kind {
	case "link":
		c.LinkLibs = appendUniqueStr(c.LinkLibs, d.Value)
	case "header":
		c.Headers = appendUniqueStr(c.Headers, d.Value)
	case "include":
		c.IncludeDirs = appendUniqueStr(c.IncludeDirs, d.Value)
	case "type":
		c.recordExternType(d)
	}
}

// capFrame collects the references captured by one closure being checked.
type capFrame struct {
	depth int // fnDepth of the closure body
	refs  []refRoot
}

// loopFrame tracks move state for one enclosing loop.
type loopFrame struct {
	outer      *scope        // scope containing the loop statement
	before     map[*sym]Span // moved set on loop entry
	breakMoved map[*sym]Span // moved state reaching `break`
	contMoved  map[*sym]Span // moved state reaching `continue`
}

// CheckAndCollect checks a program and returns recorded expression types
// plus the checker itself (for struct/method registries and resolveType).
func CheckAndCollect(prog []Stmt, file string) ([]string, map[Expr]*VType, map[Pattern]*VType, map[Expr]int, *Checker) {
	c := &Checker{
		Structs: map[string]*structInfo{}, Enums: map[string]*enumInfo{}, Ifaces: map[string]*ifaceInfo{},
		file:        file,
		visited:     map[string]bool{},
		types:       map[Expr]*VType{},
		patTypes:    map[Pattern]*VType{},
		taints:      map[Expr]int{},
		freedArenas: map[int]bool{},
		Drops:       map[string]bool{},
	}
	c.taintsEnabled = true
	if file != "" && file != "<repl>" && file != "<stdin>" {
		abs, err := filepath.Abs(file)
		if err == nil {
			c.fileDir = filepath.Dir(abs)
			c.visited[abs] = true
		}
	}
	global := c.builtinScope()
	global.owner = c // registries below must not see builtin defines above
	c.checkStmts(prog, global, true)
	c.finishOwnership()
	if len(c.errors) == 0 {
		c.Verify = runStaticVerifier(prog, c)
		c.enforceVerified(prog)
	}
	c.resolveElemConds(prog)
	return c.errors, c.types, c.patTypes, c.taints, c
}

func CheckProgram(prog []Stmt, file string) []string {
	return CheckProgramSeeded(prog, file, nil)
}

// CheckProgramSeeded checks with extra pre-declared names (used by the REPL,
// where earlier chunks already defined names in the environment).
func CheckProgramSeeded(prog []Stmt, file string, seeds map[string]*VType) []string {
	c := &Checker{
		Structs: map[string]*structInfo{}, Enums: map[string]*enumInfo{}, Ifaces: map[string]*ifaceInfo{},
		file:        file,
		visited:     map[string]bool{},
		taints:      map[Expr]int{},
		freedArenas: map[int]bool{},
		Drops:       map[string]bool{},
	}
	if file != "" && file != "<repl>" && file != "<stdin>" {
		abs, err := filepath.Abs(file)
		if err == nil {
			c.fileDir = filepath.Dir(abs)
			c.visited[abs] = true
		}
	}
	global := c.builtinScope()
	for name, t := range seeds {
		if _, isBuiltin := BuiltinCheckSigs[name]; isBuiltin {
			continue
		}
		global.define(name, &sym{Typ: t, mutable: true})
	}
	global.owner = c
	c.checkStmts(prog, global, true)
	c.finishOwnership()
	if hasVerifiedFns(prog) {
		c.enforceVerified(prog)
	}
	c.resolveElemConds(prog)
	return c.errors
}

func (c *Checker) errAt(span Span, format string, args ...interface{}) {
	c.errors = append(c.errors, fmt.Sprintf("%s: %s", span.String(), fmt.Sprintf(format, args...)))
}

func (c *Checker) builtinScope() *scope {
	s := newScope(nil)
	for name, ft := range BuiltinCheckSigs {
		s.define(name, &sym{Typ: ft, Builtin: true})
	}
	for _, n := range []string{"__range", "__range_incl", "__vanta_str", "__make_chan", "some", "Some", "ok", "Ok", "err", "Err"} {
		if _, ok := s.vars[n]; !ok {
			// filled below if absent
		}
	}
	// range helpers precise
	s.define("__range", &sym{Typ: FnType([]*VType{TInt, TInt}, ListOf(TInt)), Builtin: true})
	s.define("__range_incl", &sym{Typ: FnType([]*VType{TInt, TInt}, ListOf(TInt)), Builtin: true})
	s.define("__vanta_str", &sym{Typ: FnType([]*VType{TAny}, TString), Builtin: true})
	s.define("__make_chan", &sym{Typ: FnType([]*VType{TInt}, ChanOf(TAny)), Builtin: true})
	return s
}

var BuiltinCheckSigs map[string]*VType

func init() {
	BuiltinCheckSigs = map[string]*VType{
		"print":        {Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: TVoid},
		"eprint":       {Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: TVoid},
		"dbg":          FnType([]*VType{TAny}, TAny),
		"copy":         FnType([]*VType{TAny}, TAny),
		"len":          FnType([]*VType{TAny}, TInt),
		"str":          FnType([]*VType{TAny}, TString),
		"int":          FnType([]*VType{TAny}, TInt),
		"bigint":       FnType([]*VType{TAny}, &VType{Kind: "bigint"}),
		"decimal":      FnType([]*VType{TAny}, &VType{Kind: "decimal"}),
		"int8":         FnType([]*VType{TAny}, TInt),
		"int16":        FnType([]*VType{TAny}, TInt),
		"int32":        FnType([]*VType{TAny}, TInt),
		"int64":        FnType([]*VType{TAny}, TInt),
		"uint8":        FnType([]*VType{TAny}, TInt),
		"uint16":       FnType([]*VType{TAny}, TInt),
		"uint32":       FnType([]*VType{TAny}, TInt),
		"uint64":       FnType([]*VType{TAny}, TInt),
		"wrapping_add": FnType([]*VType{TInt, TInt}, TInt),
		"wrapping_sub": FnType([]*VType{TInt, TInt}, TInt),
		"wrapping_mul": FnType([]*VType{TInt, TInt}, TInt),
		"float":        FnType([]*VType{TAny}, TFloat),
		"cptr":         FnType([]*VType{TInt}, &VType{Kind: "cptr"}),
		"bool":         FnType([]*VType{TAny}, TBool),
		"type":         FnType([]*VType{TAny}, TString),
		"abs":          FnType([]*VType{TAny}, TAny),
		"min":          {Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: TAny},
		"max":          {Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: TAny},
		"sum":          FnType([]*VType{ListOf(TAny)}, TAny),
		"set":          {Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: &VType{Kind: "set", Elem: TAny}},
		"range":        FnType([]*VType{TInt, TInt}, ListOf(TInt)),
		"map":          FnType([]*VType{TAny, TAny}, ListOf(TAny)),
		"filter":       FnType([]*VType{TAny, TAny}, TAny),
		"reduce":       FnType([]*VType{TAny, TAny, TAny}, TAny),
		"sorted":       FnType([]*VType{TAny}, TAny),
		"keys":         FnType([]*VType{TAny}, ListOf(TAny)),
		"values":       FnType([]*VType{TAny}, ListOf(TAny)),
		"enumerate":    FnType([]*VType{TAny}, ListOf(TupleOf([]*VType{TInt, TAny}))),
		"zip":          FnType([]*VType{TAny, TAny}, ListOf(TupleOf([]*VType{TAny, TAny}))),
		"contains":     FnType([]*VType{TAny, TAny}, TBool),
		"push":         FnType([]*VType{TAny, TAny}, TAny),
		"pop":          FnType([]*VType{TAny}, TAny),
		"join":         FnType([]*VType{TAny, TAny}, TString),
		"split":        FnType([]*VType{TAny, TAny}, ListOf(TString)),
		"exit":         FnType([]*VType{TInt}, TVoid),
		"assert":       {Kind: "fn", Params: []*VType{TAny, TAny}, Variadic: true, Ret: TVoid},
		"assert_eq":    {Kind: "fn", Params: []*VType{TAny, TAny, TAny}, Variadic: true, Ret: TVoid},
		"assert_ne":    {Kind: "fn", Params: []*VType{TAny, TAny, TAny}, Variadic: true, Ret: TVoid},
		"input":        FnType([]*VType{TString}, TString),
		"args":         &VType{Kind: "list", Elem: TString},
		"memo_stats":   FnType([]*VType{TAny}, MapOf(TString, TInt)),
		"memo_clear":   FnType([]*VType{TAny}, TVoid),
	}
}

// stdlib module member signatures for the checker
func StdlibModuleType(name string) *VType {
	anyFn := func(ret *VType) *VType {
		return &VType{Kind: "fn", Params: []*VType{TAny, TAny, TAny}, Variadic: true, Ret: ret}
	}
	m := &VType{Kind: "module", Name: name, Members: map[string]*VType{}}
	switch name {
	case "re":
		m.Members["compile"] = FnType([]*VType{TString}, &VType{Kind: "regex"})
		m.Members["match"] = FnType([]*VType{TString, TString}, TBool)
		m.Members["find"] = FnType([]*VType{TString, TString}, OptionOf(TString))
		m.Members["find_all"] = FnType([]*VType{TString, TString}, ListOf(TString))
		m.Members["replace"] = FnType([]*VType{TString, TString, TString}, TString)
	case "datetime":
		dt := &VType{Kind: "datetime"}
		m.Members["now"] = FnType(nil, dt)
		m.Members["from_timestamp"] = FnType([]*VType{TAny}, dt)
		m.Members["parse"] = FnType([]*VType{TString, TString}, dt)
		m.Members["parse_rfc3339"] = FnType([]*VType{TString}, dt)
		// diff_seconds is a method (a.diff_seconds(b)); a module-level
		// twin would collide with it in docs/stdlib.json.
	case "array":
		arrOf := func(kind string) *VType { return &VType{Kind: "array", Name: kind} }
		m.Members["i64"] = FnType([]*VType{ListOf(TAny)}, arrOf("i64"))
		m.Members["f64"] = FnType([]*VType{ListOf(TAny)}, arrOf("f64"))
		m.Members["u8"] = FnType([]*VType{ListOf(TAny)}, arrOf("u8"))
		m.Members["zeros"] = FnType([]*VType{TInt}, arrOf("i64"))
	case "arena":
		m.Members["new"] = FnType(nil, &VType{Kind: "arena"})
	case "raw":
		rawbuf := &VType{Kind: "rawbuf"}
		m.Members["alloc"] = FnType([]*VType{TInt}, rawbuf)
		m.Members["from_string"] = FnType([]*VType{TString}, rawbuf)
		m.Members["ptr"] = FnType([]*VType{rawbuf, TInt}, &VType{Kind: "rawptr"})
	case "net":
		m.Members["listen"] = FnType([]*VType{TString}, &VType{Kind: "listener"})
		m.Members["dial"] = FnType([]*VType{TString}, &VType{Kind: "conn"})
	case "http":
		m.Members["listen"] = FnType([]*VType{TString, TAny}, &VType{Kind: "http-server"})
		m.Members["get"] = FnType([]*VType{TString}, &VType{Kind: "http-response"})
		m.Members["post"] = &VType{Kind: "fn", Params: []*VType{TString, TString, TAny}, Variadic: true, Ret: &VType{Kind: "http-response"}}
		m.Members["response"] = &VType{Kind: "fn", Params: []*VType{TAny, TAny, TAny}, Variadic: true, Ret: &VType{Kind: "http-response"}}
	case "math":
		m.Members["sqrt"] = FnType([]*VType{TAny}, TFloat)
		m.Members["floor"] = FnType([]*VType{TAny}, TInt)
		m.Members["ceil"] = FnType([]*VType{TAny}, TInt)
		m.Members["round"] = FnType([]*VType{TAny}, TInt)
		m.Members["abs"] = FnType([]*VType{TAny}, TAny)
		m.Members["pow"] = FnType([]*VType{TAny, TAny}, TFloat)
		m.Members["sin"] = FnType([]*VType{TAny}, TFloat)
		m.Members["cos"] = FnType([]*VType{TAny}, TFloat)
		m.Members["tan"] = FnType([]*VType{TAny}, TFloat)
		m.Members["exp"] = FnType([]*VType{TAny}, TFloat)
		m.Members["log"] = FnType([]*VType{TAny}, TFloat)
		m.Members["log10"] = FnType([]*VType{TAny}, TFloat)
		m.Members["pi"] = TFloat
		m.Members["e"] = TFloat
		m.Members["tau"] = TFloat
		m.Members["max"] = anyFn(TAny)
		m.Members["min"] = anyFn(TAny)
		m.Members["atan2"] = FnType([]*VType{TAny, TAny}, TFloat)
		m.Members["tanh"] = FnType([]*VType{TAny}, TFloat)
		m.Members["sinh"] = FnType([]*VType{TAny}, TFloat)
		m.Members["cosh"] = FnType([]*VType{TAny}, TFloat)
	case "strings":
		for _, n := range []string{"upper", "lower", "trim", "trim_left", "trim_right", "reverse", "repeat", "replace"} {
			m.Members[n] = anyFn(TString)
		}
		m.Members["split"] = anyFn(ListOf(TString))
		m.Members["join"] = anyFn(TString)
		m.Members["contains"] = anyFn(TBool)
		m.Members["starts_with"] = anyFn(TBool)
		m.Members["ends_with"] = anyFn(TBool)
		m.Members["find"] = anyFn(TInt)
		m.Members["rfind"] = anyFn(TInt)
		m.Members["count"] = anyFn(TInt)
		m.Members["len"] = FnType([]*VType{TAny}, TInt)
	case "json":
		m.Members["parse"] = FnType([]*VType{TString}, TAny)
		m.Members["stringify"] = FnType([]*VType{TAny}, TString)
	case "crypto":
		m.Members["sha256_hex"] = FnType([]*VType{TAny}, TString)
		m.Members["sha1_hex"] = FnType([]*VType{TAny}, TString)
		m.Members["md5_hex"] = FnType([]*VType{TAny}, TString)
		m.Members["sha512_hex"] = FnType([]*VType{TAny}, TString)
		m.Members["sha256"] = FnType([]*VType{TAny}, &VType{Kind: "rawbuf"})
		m.Members["sha512"] = FnType([]*VType{TAny}, &VType{Kind: "rawbuf"})
		m.Members["hmac_sha256_hex"] = FnType([]*VType{TAny, TAny}, TString)
		m.Members["pbkdf2"] = FnType([]*VType{TAny, TAny, TInt, TInt}, &VType{Kind: "rawbuf"})
		m.Members["random_bytes"] = FnType([]*VType{TInt}, &VType{Kind: "rawbuf"})
	case "encoding":
		m.Members["base64_encode"] = FnType([]*VType{TAny}, TString)
		m.Members["base64_decode"] = FnType([]*VType{TString}, &VType{Kind: "rawbuf"})
		m.Members["base64_url_encode"] = FnType([]*VType{TAny}, TString)
		m.Members["base64_url_decode"] = FnType([]*VType{TString}, &VType{Kind: "rawbuf"})
		m.Members["hex_encode"] = FnType([]*VType{TAny}, TString)
		m.Members["hex_decode"] = FnType([]*VType{TString}, &VType{Kind: "rawbuf"})
	case "url":
		m.Members["parse"] = FnType([]*VType{TString}, MapOf(TString, TAny))
		m.Members["encode_query"] = FnType([]*VType{MapOf(TString, TAny)}, TString)
		m.Members["decode_query"] = FnType([]*VType{TString}, MapOf(TString, TAny))
	case "proc":
		m.Members["run"] = FnType([]*VType{ListOf(TString)}, MapOf(TString, TAny))
		m.Members["run_shell"] = FnType([]*VType{TString}, MapOf(TString, TAny))
	case "simd":
		f64Arr := &VType{Kind: "array", Name: "f64"}
		i64Arr := &VType{Kind: "array", Name: "i64"}
		m.Members["f64x4"] = FnType([]*VType{TFloat, TFloat, TFloat, TFloat}, f64Arr)
		m.Members["i64x4"] = FnType([]*VType{TInt, TInt, TInt, TInt}, i64Arr)
		m.Members["dot"] = FnType([]*VType{TAny, TAny}, TFloat)
		m.Members["sum"] = FnType([]*VType{TAny}, TFloat)
		m.Members["add"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["sub"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["mul"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["scale"] = FnType([]*VType{TAny, TFloat}, f64Arr)
		m.Members["fma"] = FnType([]*VType{TAny, TAny, TAny}, f64Arr)
		m.Members["dot_i64"] = FnType([]*VType{TAny, TAny}, TInt)
		m.Members["add_i64"] = FnType([]*VType{TAny, TAny}, i64Arr)
		m.Members["div"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["sqrt"] = FnType([]*VType{TAny}, f64Arr)
		m.Members["relu"] = FnType([]*VType{TAny}, f64Arr)
		m.Members["exp"] = FnType([]*VType{TAny}, f64Arr)
		m.Members["min"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["max"] = FnType([]*VType{TAny, TAny}, f64Arr)
		m.Members["matmul"] = FnType([]*VType{TAny, TAny, TInt, TInt, TInt}, f64Arr)
		m.Members["backend"] = FnType(nil, TString)
		m.Members["gpu_available"] = FnType(nil, TBool)
	case "os":
		m.Members["getenv"] = FnType([]*VType{TString}, TString)
		m.Members["join"] = &VType{Kind: "fn", Params: []*VType{TString}, Variadic: true, Ret: TString}
		m.Members["dirname"] = FnType([]*VType{TString}, TString)
		m.Members["basename"] = FnType([]*VType{TString}, TString)
		m.Members["extname"] = FnType([]*VType{TString}, TString)
		m.Members["exists"] = FnType([]*VType{TString}, TBool)
		m.Members["is_dir"] = FnType([]*VType{TString}, TBool)
		m.Members["list_dir"] = FnType([]*VType{TString}, ListOf(TString))
		m.Members["mkdir_all"] = FnType([]*VType{TString}, TBool)
		m.Members["remove"] = FnType([]*VType{TString}, TBool)
		m.Members["stat"] = FnType([]*VType{TString}, MapOf(TString, TAny))
		m.Members["rename"] = FnType([]*VType{TString, TString}, TBool)
		m.Members["walk"] = FnType([]*VType{TString}, ListOf(TString))
		m.Members["args"] = ListOf(TString)
		m.Members["cwd"] = FnType(nil, TString)
		m.Members["exit"] = FnType([]*VType{TInt}, TVoid)
		m.Members["env"] = FnType(nil, MapOf(TString, TString))
	case "io":
		m.Members["readline"] = FnType(nil, TString)
		m.Members["read_file"] = FnType([]*VType{TString}, TString)
		m.Members["write_file"] = FnType([]*VType{TString, TString}, TVoid)
		m.Members["print"] = &VType{Kind: "fn", Params: []*VType{TAny}, Variadic: true, Ret: TVoid}
		m.Members["eprint"] = m.Members["print"]
	case "time":
		m.Members["now"] = FnType(nil, TFloat)
		m.Members["sleep"] = FnType([]*VType{TFloat}, TVoid)
		m.Members["time"] = FnType(nil, TFloat)
	case "random":
		m.Members["rand"] = FnType(nil, TFloat)
		m.Members["randint"] = FnType([]*VType{TInt, TInt}, TInt)
		m.Members["seed"] = FnType([]*VType{TInt}, TVoid)
		m.Members["choice"] = FnType([]*VType{TAny}, TAny)
		m.Members["shuffle"] = FnType([]*VType{TAny}, TVoid)
	}
	return m
}

func (c *Checker) ResolveType(te *TypeExpr) *VType {
	if te == nil {
		return TAny
	}
	if te.Qual != "" {
		c.checkQualifiedType(te)
	}
	switch te.Kind {
	case TypList:
		return ListOf(c.ResolveType(te.Args[0]))
	case TypMap:
		return MapOf(c.ResolveType(te.Args[0]), c.ResolveType(te.Args[1]))
	case TypOption:
		return OptionOf(c.ResolveType(te.Args[0]))
	case TypChan:
		return ChanOf(c.ResolveType(te.Args[0]))
	case TypTuple:
		var ps []*VType
		for _, a := range te.Args {
			ps = append(ps, c.ResolveType(a))
		}
		return TupleOf(ps)
	case TypRef:
		return RefOf(c.ResolveType(te.Args[0]), te.Mutable)
	case TypFn:
		var ret *VType = TVoid
		if len(te.Args) > 0 && te.Args[0] != nil {
			ret = c.ResolveType(te.Args[0])
		}
		var ps []*VType
		for i := 1; i < len(te.Args); i++ {
			ps = append(ps, c.ResolveType(te.Args[i]))
		}
		return FnType(ps, ret)
	case TypFixedArray:
		n := te.Len
		if te.LenExpr != nil {
			if c.constVals == nil {
				c.constVals = map[string]Value{}
			}
			if c.constFns == nil {
				c.constFns = map[string]*FnDecl{}
			}
			if v, ok := EvalConstExpr(te.LenExpr, c.constVals, c.constFns); ok {
				if iv, ok2 := ToInt(v); ok2 {
					n = int(iv)
					te.Len = n
				} else {
					c.errAt(te.Pos, "fixed array length must be an integer")
				}
			} else {
				c.errAt(te.Pos, "fixed array length is not a compile-time constant")
			}
		}
		if te.LenName != "" {
			if c.consTInts == nil {
				c.consTInts = map[string]int64{}
			}
			if v, ok := c.consTInts[te.LenName]; ok {
				n = int(v)
			} else {
				c.errAt(te.Pos, "unknown fixed array length '%s'", te.LenName)
				n = 0
			}
		}
		if n < 0 {
			c.errAt(te.Pos, "fixed array length cannot be negative")
			n = 0
		}
		kind := "i64"
		if len(te.Args) > 0 {
			if te.Args[0].Kind == TypNamed {
				switch te.Args[0].Name {
				case "float", "f64":
					kind = "f64"
				case "u8":
					kind = "u8"
				}
			}
		}
		return &VType{Kind: "fixedarray", Elem: c.ResolveType(te.Args[0]), Name: kind, Len: n}
	case TypNamed:
		if vt := c.resolveFFIType(te); vt != nil {
			return vt
		}
		switch te.Name {
		case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
			return TInt
		case "float":
			return TFloat
		case "bool":
			return TBool
		case "string":
			return TString
		case "void":
			return TVoid
		case "any":
			return TAny
		case "error":
			return TError
		case "fiber":
			if len(te.Args) == 1 {
				return &VType{Kind: "fiber", Elem: c.ResolveType(te.Args[0])}
			}
			return &VType{Kind: "fiber"}
		case "bigint":
			return &VType{Kind: "bigint"}
		case "rawptr":
			return &VType{Kind: "rawptr"}
		case "rawbuf":
			return &VType{Kind: "rawbuf"}
		case "arena":
			return &VType{Kind: "arena"}
		case "decimal":
			return &VType{Kind: "decimal"}
		case "array":
			kind := "i64"
			if len(te.Args) == 1 && te.Args[0].Kind == TypNamed {
				kind = te.Args[0].Name
			}
			return &VType{Kind: "array", Name: kind}
		case "set":
			if len(te.Args) == 1 {
				return &VType{Kind: "set", Elem: c.ResolveType(te.Args[0])}
			}
			return &VType{Kind: "set", Elem: TAny}
		case "Result":
			if len(te.Args) == 2 {
				return ResultOf(c.ResolveType(te.Args[0]), c.ResolveType(te.Args[1]))
			}
			return &VType{Kind: "result", Elem: TAny, Val: TAny}
		case "List":
			if len(te.Args) == 1 {
				return ListOf(c.ResolveType(te.Args[0]))
			}
			return ListOf(TAny)
		case "Map":
			if len(te.Args) == 2 {
				return MapOf(c.ResolveType(te.Args[0]), c.ResolveType(te.Args[1]))
			}
			return MapOf(TAny, TAny)
		case "Option":
			if len(te.Args) == 1 {
				return OptionOf(c.ResolveType(te.Args[0]))
			}
			return OptionOf(TAny)
		case "generator", "Generator":
			if len(te.Args) == 1 {
				return &VType{Kind: "generator", Elem: c.ResolveType(te.Args[0])}
			}
			return &VType{Kind: "generator", Elem: TAny}
		}
		for _, g := range c.Generics {
			if g == te.Name {
				return &VType{Kind: "typevar", Name: te.Name}
			}
		}
		if info, ok := c.Structs[te.Name]; ok {
			vt := &VType{Kind: "struct", Name: te.Name, FieldOrder: info.FieldOrder}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.ResolveType(a))
			}
			if len(info.Generics) > 0 && len(vt.TypeArgs) > 0 {
				m := map[string]*VType{}
				for i, g := range info.Generics {
					if i < len(vt.TypeArgs) {
						m[g] = vt.TypeArgs[i]
					}
				}
				sf := make(map[string]*VType, len(info.Fields))
				for k, ft := range info.Fields {
					sf[k] = SubstTypeVars(ft, m)
				}
				vt.StructFields = sf
			} else {
				vt.StructFields = info.Fields
			}
			return vt
		}
		if _, ok := c.Enums[te.Name]; ok {
			vt := &VType{Kind: "enum", Name: te.Name}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.ResolveType(a))
			}
			return vt
		}
		if _, isIface := c.Ifaces[te.Name]; isIface {
			return &VType{Kind: "iface", Name: te.Name}
		}
		if len(te.Name) > 0 && te.Name[0] >= 'A' && te.Name[0] <= 'Z' {
			// unknown struct type: be permissive structurally, flag once
			vt := &VType{Kind: "struct", Name: te.Name, StructAny: true}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.ResolveType(a))
			}
			return vt
		}
		c.errAt(te.Pos, "unknown type '%s'", te.Name)
		return TAny
	}
	return TAny
}

// substTypeVars replaces typevar T with m[T] if present.
func SubstTypeVars(t *VType, m map[string]*VType) *VType {
	if t == nil {
		return TAny
	}
	if t.Kind == "typevar" {
		if r, ok := m[t.Name]; ok {
			return r
		}
		return TAny
	}
	return SubstTypeVarsDeep(t, m)
}

// preRegisterstructs/fns in a stmt list into scope s (for forward refs)
func (c *Checker) preRegister(stmts []Stmt, s *scope) {
	c.checkModuleShadowing(stmts)
	for _, st := range stmts {
		if d, ok := st.(*LinkDirectiveStmt); ok && d.Kind == "type" {
			c.recordExternType(d)
		}
	}
	for _, st := range stmts {
		switch d := st.(type) {
		case *ImportStmt:
			c.checkImport(d, s)
		case *LinkDirectiveStmt:
			c.recordLinkDirective(d)
		case *StructDecl:
			info := &structInfo{Name: d.Name, Generics: d.Generics, Fields: map[string]*VType{}, Methods: map[string]*VType{}}
			// registered before its fields are resolved, so a recursive
			// field (kids: list<Node>) refers to this struct instead of
			// degrading to any (mirrors EnumDecl below)
			c.Structs[d.Name] = info
			saved := c.Generics
			c.Generics = append([]string{}, d.Generics...)
			for _, f := range d.Fields {
				info.Fields[f.Name] = c.ResolveType(f.Type)
				info.FieldOrder = append(info.FieldOrder, f.Name)
			}
			c.Generics = saved
			c.Structs[d.Name] = info
			s.define(d.Name, &sym{Typ: &VType{Kind: "structtype", Name: d.Name}, DeclPos: d.NamePos})
		case *EnumDecl:
			if c.Enums == nil {
				c.Enums = map[string]*enumInfo{}
			}
			info := &enumInfo{Name: d.Name, Generics: d.Generics, Variants: map[string][]*VType{}, Methods: map[string]*VType{}}
			// registered before its variants are resolved, so a recursive
			// variant (Node(list<Tree<T>>)) refers to this enum
			c.Enums[d.Name] = info
			saved := c.Generics
			c.Generics = append([]string{}, d.Generics...)
			for _, v := range d.Variants {
				var fts []*VType
				for _, ft := range v.Fields {
					fts = append(fts, c.ResolveType(ft))
				}
				info.Variants[v.Name] = fts
				info.VariantOrder = append(info.VariantOrder, v.Name)
			}
			c.Generics = saved
			c.Enums[d.Name] = info
			s.define(d.Name, &sym{Typ: &VType{Kind: "enumtype", Name: d.Name}, DeclPos: d.NamePos})
		case *InterfaceDecl:
			info := &ifaceInfo{Methods: map[string]*VType{}}
			for _, m := range d.Methods {
				info.Methods[m.Name] = c.FnSigOfDecl(m, "")
			}
			if c.Ifaces == nil {
				c.Ifaces = map[string]*ifaceInfo{}
			}
			c.Ifaces[d.Name] = info
			s.define(d.Name, &sym{Typ: &VType{Kind: "iface", Name: d.Name}, DeclPos: d.NamePos})
		case *ImplDecl:
			if einfo, isEnum := c.Enums[d.TypeName]; isEnum {
				savedG := c.Generics
				c.Generics = append(append([]string{}, d.Generics...), savedG...)
				for _, m := range d.Methods {
					einfo.Methods[m.Name] = c.FnSigOfDecl(m, d.TypeName)
				}
				c.Generics = savedG
				continue
			}
			info := c.Structs[d.TypeName]
			if info == nil {
				info = &structInfo{Name: d.TypeName, Fields: map[string]*VType{}, Methods: map[string]*VType{}}
				c.Structs[d.TypeName] = info
			}
			savedG := c.Generics
			c.Generics = append(append([]string{}, d.Generics...), savedG...)
			for _, m := range d.Methods {
				info.Methods[m.Name] = c.FnSigOfDecl(m, d.TypeName)
				c.registerFn(m, info.Methods[m.Name], d.TypeName)
				c.noteFnScope(m, s)
				if m.Name == "drop" {
					if c.Drops == nil {
						c.Drops = map[string]bool{}
					}
					c.Drops[d.TypeName] = true
				}
			}
			c.Generics = savedG
		case *FnDecl:
			sig := c.FnSigOfDecl(d, "")
			if d.RetType == nil && !d.Extern && !ContainsYield(d.Body) && !bodyProducesValue(d.Body) {
				sig.NoValue = true // no `return <value>` and no trailing expression
			}
			s.define(d.Name, &sym{Typ: sig, decl: d, fnScope: s, DeclPos: d.NamePos})
			c.registerFn(d, sig, "")
			c.noteFnScope(d, s)
			if d.Const {
				if c.constFns == nil {
					c.constFns = map[string]*FnDecl{}
				}
				c.constFns[d.Name] = d
			}
		}
	}
}

func (c *Checker) FnSigOfDecl(d *FnDecl, recvType string) *VType {
	saved := c.Generics
	c.Generics = append(append([]string{}, saved...), d.Generics...)
	if d.Extern {
		c.externSig++
		defer func() { c.externSig-- }()
	}
	var params []*VType
	for _, prm := range d.Params {
		if prm.Type != nil {
			params = append(params, c.ResolveType(prm.Type))
		} else {
			params = append(params, TAny)
		}
	}
	ret := TVoid
	if d.RetType != nil {
		ret = c.ResolveType(d.RetType)
	} else if ContainsYield(d.Body) {
		ret = &VType{Kind: "generator", Elem: TAny}
	} else {
		ret = TAny // unknown until body checked; refined by caller if needed
	}
	c.Generics = saved
	return &VType{Kind: "fn", Params: params, Ret: ret, UserFn: true}
}

// computeBlockLastUses computes, for each LetStmt directly in stmts, the last
// statement index i in stmts that mentions the bound variable (excluding inner
// shadowings) and whether that binding must remain pinned until block exit.
func computeBlockLastUses(stmts []Stmt) (map[*LetStmt]int, map[*LetStmt]bool) {
	declIdx := map[*LetStmt]int{}
	lastIdx := map[*LetStmt]int{}
	pinned := map[*LetStmt]bool{}
	active := map[string]*LetStmt{}

	var walkS func(list []Stmt, stmtIdx int, shadow map[string]bool, inEscape bool)
	var walkE func(e Expr, stmtIdx int, shadow map[string]bool, inEscape bool)

	useName := func(name string, stmtIdx int, shadow map[string]bool, inEscape bool) {
		if shadow[name] {
			return
		}
		d := active[name]
		if d == nil {
			return
		}
		if stmtIdx > lastIdx[d] {
			lastIdx[d] = stmtIdx
		}
		if inEscape {
			pinned[d] = true
		}
	}

	copyShadow := func(m map[string]bool) map[string]bool {
		out := make(map[string]bool, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}

	walkE = func(e Expr, stmtIdx int, shadow map[string]bool, inEscape bool) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *VarExpr:
			useName(ex.Name, stmtIdx, shadow, inEscape)
		case *BinaryExpr:
			walkE(ex.Left, stmtIdx, shadow, inEscape)
			walkE(ex.Right, stmtIdx, shadow, inEscape)
		case *UnaryExpr:
			walkE(ex.Expr, stmtIdx, shadow, inEscape)
		case *TryPropExpr:
			walkE(ex.Expr, stmtIdx, shadow, inEscape)
		case *RecvExpr:
			walkE(ex.Ch, stmtIdx, shadow, inEscape)
		case *CallExpr:
			walkE(ex.Fn, stmtIdx, shadow, inEscape)
			for _, a := range ex.Args {
				walkE(a, stmtIdx, shadow, inEscape)
			}
		case *IndexExpr:
			walkE(ex.Obj, stmtIdx, shadow, inEscape)
			walkE(ex.Index, stmtIdx, shadow, inEscape)
		case *SliceExpr:
			walkE(ex.Obj, stmtIdx, shadow, inEscape)
			walkE(ex.Lo, stmtIdx, shadow, inEscape)
			walkE(ex.Hi, stmtIdx, shadow, inEscape)
		case *FieldExpr:
			walkE(ex.Obj, stmtIdx, shadow, inEscape)
		case *AssignExpr:
			walkE(ex.Target, stmtIdx, shadow, inEscape)
			walkE(ex.Value, stmtIdx, shadow, inEscape)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el, stmtIdx, shadow, inEscape)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el, stmtIdx, shadow, inEscape)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i], stmtIdx, shadow, inEscape)
				walkE(ex.Values[i], stmtIdx, shadow, inEscape)
			}
		case *IfExpr:
			walkE(ex.Cond, stmtIdx, shadow, inEscape)
			walkS(ex.Then, stmtIdx, copyShadow(shadow), inEscape)
			walkS(ex.Else, stmtIdx, copyShadow(shadow), inEscape)
		case *BlockExpr:
			walkS(ex.Stmts, stmtIdx, copyShadow(shadow), inEscape)
		case *MatchExpr:
			walkE(ex.Scr, stmtIdx, shadow, inEscape)
			for _, arm := range ex.Arms {
				sh := copyShadow(shadow)
				for _, p := range arm.Patterns {
					var collectP func(Pattern)
					collectP = func(pat Pattern) {
						switch pp := pat.(type) {
						case *PatVar:
							sh[pp.Name] = true
						case *PatSome:
							collectP(pp.Inner)
						case *PatOk:
							collectP(pp.Inner)
						case *PatErr:
							collectP(pp.Inner)
						case *PatList:
							for _, el := range pp.Elems {
								collectP(el)
							}
						case *PatTuple:
							for _, el := range pp.Elems {
								collectP(el)
							}
						case *PatStruct:
							for _, f := range pp.Fields {
								collectP(f.Pat)
							}
						case *PatEnum:
							for _, el := range pp.Args {
								collectP(el)
							}
						}
					}
					collectP(p)
				}
				walkE(arm.Guard, stmtIdx, sh, inEscape)
				walkE(arm.Body, stmtIdx, sh, inEscape)
			}
		case *FnExpr:
			sh := copyShadow(shadow)
			for _, prm := range ex.Params {
				sh[prm.Name] = true
			}
			walkS(ex.Body, stmtIdx, sh, inEscape)
		case *SpawnExpr:
			walkS(ex.Body, stmtIdx, copyShadow(shadow), true)
		}
	}

	walkS = func(list []Stmt, stmtIdx int, shadow map[string]bool, inEscape bool) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr, stmtIdx, shadow, inEscape)
			case *LetStmt:
				walkE(d.Value, stmtIdx, shadow, inEscape)
				shadow[d.Name] = true
			case *LetTupleStmt:
				walkE(d.Value, stmtIdx, shadow, inEscape)
				for _, n := range d.Names {
					if n != "_" {
						shadow[n] = true
					}
				}
			case *FnDecl:
				sh := copyShadow(shadow)
				sh[d.Name] = true
				for _, prm := range d.Params {
					sh[prm.Name] = true
				}
				walkS(d.Body, stmtIdx, sh, true)
			case *ReturnStmt:
				walkE(d.Value, stmtIdx, shadow, true)
			case *ThrowStmt:
				walkE(d.Value, stmtIdx, shadow, true)
			case *YieldStmt:
				walkE(d.Value, stmtIdx, shadow, true)
			case *DeferStmt:
				walkE(d.Expr, stmtIdx, shadow, true)
			case *WhileStmt:
				walkE(d.Cond, stmtIdx, shadow, inEscape)
				walkS(d.Body, stmtIdx, copyShadow(shadow), inEscape)
			case *ForStmt:
				walkE(d.Iter, stmtIdx, shadow, inEscape)
				sh := copyShadow(shadow)
				sh[d.Var] = true
				walkS(d.Body, stmtIdx, sh, inEscape)
			case *TryStmt:
				walkS(d.Body, stmtIdx, copyShadow(shadow), inEscape)
				sh := copyShadow(shadow)
				if d.CatchVar != "" {
					sh[d.CatchVar] = true
				}
				walkS(d.CatchBody, stmtIdx, sh, inEscape)
				walkS(d.Finally, stmtIdx, copyShadow(shadow), inEscape)
			case *UnsafeStmt:
				walkS(d.Body, stmtIdx, copyShadow(shadow), inEscape)
			case *BlockStmt:
				walkS(d.Stmts, stmtIdx, copyShadow(shadow), inEscape)
			}
		}
	}

	empty := map[string]bool{}
	for i, st := range stmts {
		tailEsc := i == len(stmts)-1
		if _, isExpr := st.(*ExprStmt); tailEsc && !isExpr {
			tailEsc = false
		}
		switch d := st.(type) {
		case *LetStmt:
			walkE(d.Value, i, empty, false)
			declIdx[d] = i
			lastIdx[d] = i
			active[d.Name] = d
		case *LetTupleStmt:
			walkE(d.Value, i, empty, false)
			for _, n := range d.Names {
				if n != "_" {
					delete(active, n)
				}
			}
		case *FnDecl:
			sh := map[string]bool{d.Name: true}
			for _, prm := range d.Params {
				sh[prm.Name] = true
			}
			walkS(d.Body, i, sh, true)
			delete(active, d.Name)
		default:
			walkS([]Stmt{st}, i, copyShadow(empty), tailEsc)
		}
	}
	for d, di := range declIdx {
		if lastIdx[d] <= di {
			pinned[d] = true
		}
	}
	return lastIdx, pinned
}

func (c *Checker) checkStmtSeq(stmts []Stmt, s *scope, allowNLL bool, wantVal bool) *VType {
	var lastIdx map[*LetStmt]int
	var pinned map[*LetStmt]bool
	var releaseAt map[int][]*sym
	if allowNLL && len(stmts) > 1 {
		lastIdx, pinned = computeBlockLastUses(stmts)
	}
	var last *VType = TVoid
	var restores []func()
	defer func() {
		for j := len(restores) - 1; j >= 0; j-- {
			restores[j]()
		}
	}()
	c.markSwaps(stmts)
	for i, st := range stmts {
		if !wantVal || i < len(stmts)-1 {
			if es, ok := st.(*ExprStmt); ok {
				if c.stmtPos == nil {
					c.stmtPos = map[Expr]bool{}
				}
				c.stmtPos[es.Expr] = true
			}
		}
		last = c.checkStmt(st, s)
		if facts := c.guardFacts(st, s); len(facts) > 0 && i+1 < len(stmts) {
			restores = append(restores, c.narrowIn(facts, stmts[i+1:]))
		}
		if allowNLL {
			if ls, ok := st.(*LetStmt); ok && !pinned[ls] {
				if li, has := lastIdx[ls]; has && li > i {
					if sy, found := s.vars[ls.Name]; found && len(sy.refs) > 0 {
						if releaseAt == nil {
							releaseAt = map[int][]*sym{}
						}
						releaseAt[li] = append(releaseAt[li], sy)
					}
				}
			}
			if syms := releaseAt[i]; len(syms) > 0 {
				for _, sy := range syms {
					s.releaseBorrows(sy)
				}
			}
		}
	}
	return last
}

func (c *Checker) checkStmts(stmts []Stmt, s *scope, top bool) *VType {
	if top {
		c.collectCapturedAssigns(stmts)
		c.preRegister(stmts, s)
		c.checkTopLevelInitOrder(stmts)
		// A permissions block is only meaningful (and only parsed) as
		// the first statement; a programmatically built AST that puts
		// it elsewhere, or repeats it, is rejected here too.
		for i, st := range stmts {
			if ps, ok := st.(*PermissionsStmt); ok && i != 0 {
				c.errAt(ps.GetSpan(), "permissions: block must be the first statement in the file")
			}
		}
	}
	return c.checkStmtSeq(stmts, s, true, false)
}

// checkPermissions re-validates a manifest block's directives (the
// parser already does, but ASTs can be built programmatically, and
// --no-check runs still get parse-time validation). Errors carry the
// "permissions:" prefix so --json maps them to VANTA092.
func (c *Checker) checkPermissions(d *PermissionsStmt) {
	seenScalar := map[string]bool{}
	for _, dir := range d.Directives {
		switch dir.Capability {
		case "fs.read", "fs.write":
			if dir.Mode != "paths" {
				c.errAt(dir.Pos, "permissions: %s expects a parenthesized path list, e.g. %s(\"./data\")", dir.Capability, dir.Capability)
			}
			if len(dir.Paths) == 0 {
				c.errAt(dir.Pos, "permissions: %s requires at least one path string", dir.Capability)
			}
			for _, p := range dir.Paths {
				if msg := ValidatePermissionPath(dir.Capability, p); msg != "" {
					c.errAt(dir.Pos, "%s", msg)
				}
			}
		case "network", "subprocess", "ffi":
			if dir.Mode != "none" && dir.Mode != "all" {
				c.errAt(dir.Pos, "permissions: %s expects 'none' or 'all', got %q", dir.Capability, dir.Mode)
			}
			if seenScalar[dir.Capability] {
				c.errAt(dir.Pos, "permissions: duplicate directive %q (declare %s once)", dir.Capability, dir.Capability)
			}
			seenScalar[dir.Capability] = true
		default:
			c.errAt(dir.Pos, "permissions: unknown directive %q (expected fs.read, fs.write, network, subprocess, or ffi)", dir.Capability)
		}
	}
}

// checkBlockBody checks a block's statements; registers decls first for forward refs.
func (c *Checker) checkBlockBody(stmts []Stmt, parent *scope) *VType {
	return c.checkBlockBodyWantVal(stmts, parent, true)
}

func (c *Checker) checkBlockBodyVoid(stmts []Stmt, parent *scope) *VType {
	return c.checkBlockBodyWantVal(stmts, parent, false)
}

func (c *Checker) checkBlockBodyWantVal(stmts []Stmt, parent *scope, wantVal bool) *VType {
	s := newScope(parent)
	c.preRegister(stmts, s)
	return c.checkStmtSeq(stmts, s, true, wantVal)
}

func (c *Checker) checkStmt(st Stmt, s *scope) *VType {
	switch d := st.(type) {
	case *ExprStmt:
		et := c.checkExpr(d.Expr, s)
		if et != nil && et.Kind == "void" {
			if c.voidStmts == nil {
				c.voidStmts = map[*ExprStmt]bool{}
			}
			c.voidStmts[d] = true
		}
		return et
	case *LetStmt:
		var vt *VType = TAny
		if d.Type != nil {
			vt = c.ResolveType(d.Type)
		}
		if d.Value != nil {
			prevAllow := c.allowAnyIf
			c.allowAnyIf = d.Type != nil && vt.Kind == "any"
			et := c.checkExpr(d.Value, s)
			c.allowAnyIf = prevAllow
			if d.Type != nil && vt.Kind == "fixedarray" {
				if ll, ok := d.Value.(*ListLit); ok && len(ll.Elems) != vt.Len {
					c.errAt(d.GetSpan(), "fixed array length mismatch: expected %d, got %d", vt.Len, len(ll.Elems))
				}
			}
			if d.Type != nil {
				if rt := c.refinedType(d.Value, et); !c.compatibleT(vt, rt) {
					c.errAt(d.GetSpan(), "type mismatch: cannot assign %s to '%s' of type %s", rt, d.Name, vt)
				} else {
					c.checkMixedAgainst(vt, d.Value, d.GetSpan(), "'"+d.Name+"'")
					c.noteDynBoundary(d.Value, rt, vt)
				}
			} else {
				vt = et
			}
		} else if d.Type == nil {
			c.errAt(d.GetSpan(), "'let %s' needs an initializer or a type annotation", d.Name)
		}
		if d.Const && d.Value != nil {
			if c.constVals == nil {
				c.constVals = map[string]Value{}
			}
			if c.constFns == nil {
				c.constFns = map[string]*FnDecl{}
			}
			if cv, ok := EvalConstExpr(d.Value, c.constVals, c.constFns); ok {
				c.constVals[d.Name] = cv
			}
			if il, ok := d.Value.(*IntLit); ok {
				if c.consTInts == nil {
					c.consTInts = map[string]int64{}
				}
				c.consTInts[d.Name] = il.Val
			}
			if ue, ok := d.Value.(*UnaryExpr); ok && ue.Op == "-" {
				if il, ok2 := ue.Expr.(*IntLit); ok2 {
					if c.consTInts == nil {
						c.consTInts = map[string]int64{}
					}
					c.consTInts[d.Name] = -il.Val
				}
			}
		}
		sy := &sym{Typ: vt, mutable: d.Mutable, isConst: d.Const, FnDepth: c.FnDepth, DeclPos: d.NamePos}
		if fe, isFn := d.Value.(*FnExpr); isFn {
			sy.fnExpr = fe
			sy.fnScope = s
		}
		if d.Value != nil {
			// the new variable borrows every variable its initializer may
			// reference (through &place, containers, calls, closures, ...)
			roots := c.refsOf(d.Value)
			sy.refs = roots
			for _, r := range roots {
				s.addBorrowField(r.sym, sy, r.mutable, r.field, d.GetSpan())
			}
		}
		if d.Type == nil && d.Value != nil {
			if ll, isLL := d.Value.(*ListLit); isLL && len(ll.Elems) == 0 && vt.Kind == "list" && vt.Elem != nil && vt.Elem.Kind == "any" {
				sy.inferredEmpty = true
				sy.inferredList = true
				sy.initExpr = d.Value
			}
		}
		if d.Value != nil {
			c.assignLetArena(sy, d, s)
		}
		s.define(d.Name, sy)
		if d.Value != nil {
			c.bindFiberHolder(d.Value, sy)
			c.markMovedExpr(d.Value, s)
			c.aliasLet(sy, d.Value, d.GetSpan())
			sy.fnTargets = c.fnTargetsOf(d.Value, s)
			if ve, isVar := d.Value.(*VarExpr); isVar && !d.Mutable {
				// `let g = f`: g denotes the same function
				if src, found := s.lookup(ve.Name); found && src != sy && (src.decl != nil || src.fnExpr != nil) {
					sy.decl, sy.fnExpr, sy.fnScope = src.decl, src.fnExpr, src.fnScope
				}
			}
		}
		return TVoid
	case *LetTupleStmt:
		vt := c.checkExpr(d.Value, s)
		if vt.Kind == "tuple" && len(vt.Params) != len(d.Names) {
			c.errAt(d.GetSpan(), "tuple destructuring expects %d element(s), got %d", len(d.Names), len(vt.Params))
		}
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			var et *VType = TAny
			if vt.Kind == "tuple" && i < len(vt.Params) {
				et = vt.Params[i]
			} else if vt.Kind == "list" && vt.Elem != nil {
				et = vt.Elem
			}
			nsy := &sym{Typ: et, mutable: d.Mutable, FnDepth: c.FnDepth}
			if i < len(d.NamePos) {
				nsy.DeclPos = d.NamePos[i]
			}
			if c.mayHoldRef(et, true) {
				nsy.refs = c.refsOf(d.Value)
				for _, r := range nsy.refs {
					s.addBorrowField(r.sym, nsy, r.mutable, r.field, d.GetSpan())
				}
			}
			s.define(name, nsy)
			c.bindRoots(nsy, shiftDown(c.aliasOf(d.Value)), d.GetSpan())
		}
		c.markMovedExpr(d.Value, s)
		return TVoid
	case *FnDecl:
		// signature already pre-registered (top) or register now
		if _, ok := s.lookup(d.Name); !ok {
			sig := c.FnSigOfDecl(d, "")
			s.define(d.Name, &sym{Typ: sig, decl: d, fnScope: s, DeclPos: d.NamePos})
			c.registerFn(d, sig, "")
			c.noteFnScope(d, s)
		}
		if d.Const {
			names := map[string]bool{}
			for n := range c.constFns {
				names[n] = true
			}
			if msg := ValidateConstBody(d.Body, names); msg != "" {
				c.errAt(d.GetSpan(), "%s", msg)
			}
		}
		if d.Body != nil || !d.Extern {
			c.pendingFx = d
			if d.Extern {
				c.externSig++
			}
			retT := c.checkFnBody(d.Params, d.RetType, d.Generics, d.Body, s, d.GetSpan())
			if d.Extern {
				c.externSig--
			}
			if d.RetType == nil && ContainsYield(d.Body) {
				if sy, ok := s.lookup(d.Name); ok && sy.Typ != nil && sy.Typ.Kind == "fn" {
					sy.Typ = &VType{Kind: "fn", Params: sy.Typ.Params, Ret: retT, UserFn: sy.Typ.UserFn}
					c.registerFn(d, sy.Typ, "")
				}
			}
			c.checkFnContracts(d, d.Params, retT, s)
		}
		return TVoid
	case *StructDecl:
		return TVoid // handled in preRegister
	case *EnumDecl:
		return TVoid // handled in preRegister
	case *InterfaceDecl:
		return TVoid // handled in preRegister
	case *ImplDecl:
		// methods checked in preRegister types; bodies here
		for _, m := range d.Methods {
			if _, isEnum := c.Enums[d.TypeName]; isEnum && len(m.Params) > 0 && m.Params[0].Name == "self" && m.Params[0].Type == nil {
				m.Params[0].Type = &TypeExpr{Kind: TypNamed, Name: d.TypeName, Pos: m.Params[0].Pos}
			}
			c.pendingFx = m
			// the impl's type parameters (impl Box<T>) are in scope in the
			// method bodies, as they are in the method signatures
			gens := m.Generics
			if implGens := c.implGenerics(d); len(implGens) > 0 {
				gens = append(append([]string{}, implGens...), m.Generics...)
			}
			retT := c.checkFnBody(c.typedSelfParams(d, m), m.RetType, gens, m.Body, s, m.GetSpan())
			if m.RetType == nil && ContainsYield(m.Body) {
				if einfo, isEnum := c.Enums[d.TypeName]; isEnum {
					if sig := einfo.Methods[m.Name]; sig != nil {
						sig.Ret = retT
					}
				} else if sinfo := c.Structs[d.TypeName]; sinfo != nil {
					if sig := sinfo.Methods[m.Name]; sig != nil {
						sig.Ret = retT
					}
				}
			}
			// typed self, as for the body: requires len(self.items) > i
			c.checkFnContracts(m, c.typedSelfParams(d, m), retT, s)
		}
		return TVoid
	case *ImportStmt:
		alias := d.Alias
		if alias == "" {
			base := filepath.Base(d.Path)
			alias = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if _, already := s.vars[alias]; !already {
			c.checkImport(d, s)
		}
		return TVoid
	case *LinkDirectiveStmt:
		c.recordLinkDirective(d)
		return TVoid
	case *PermissionsStmt:
		c.checkPermissions(d)
		return TVoid
	case *ReturnStmt:
		if c.FnDepth == 0 {
			c.errAt(d.GetSpan(), "'return' outside a function")
			return TVoid
		}
		var vt *VType = TVoid
		if d.Value != nil {
			vt = c.checkExpr(d.Value, s)
		}
		if len(c.retInfer) > 0 {
			top := len(c.retInfer) - 1
			c.retInfer[top] = append(c.retInfer[top], vt)
		}
		if d.Value != nil && c.taints[d.Value] != 0 {
			c.errAt(d.GetSpan(), "arena value returned from function")
		}
		if d.Value != nil {
			// Dangling reference check: the returned value must not hold a
			// reference into a local variable of this function
			declRet := (*VType)(nil)
			if len(c.retStack) > 0 {
				declRet = c.retStack[len(c.retStack)-1]
			}
			if declRet == nil || c.mayHoldRef(declRet, true) {
				c.checkDanglingReturn(d.Value, d.GetSpan())
			}
			c.markMovedExpr(d.Value, s)
		}
		c.aliasReturn(d.Value, s)
		if len(c.retStack) > 0 {
			exp := c.retStack[len(c.retStack)-1]
			if d.Value != nil {
				vt = c.refinedType(d.Value, vt)
			}
			if exp != nil && exp.Kind != "any" && !c.compatibleT(exp, vt) {
				c.errAt(d.GetSpan(), "return type mismatch: expected %s, got %s", exp, vt)
			} else if exp != nil && d.Value != nil {
				c.noteDynBoundary(d.Value, vt, exp)
			}
		}
		return TVoid
	case *WhileStmt:
		ct := c.checkExpr(d.Cond, s)
		if ct.Kind != "bool" && ct.Kind != "any" && ct.Kind != "typevar" {
			c.errAt(d.GetSpan(), "while condition must be bool, got %s", ct)
		}
		c.loopDepth++
		snapW := c.snapFreed()
		lf := c.enterLoop(s)
		wFacts, _ := c.condFacts(d.Cond, s)
		restoreW := c.narrowIn(wFacts, d.Body, d.Cond)
		c.checkBlockBodyVoid(d.Body, s)
		c.aliasLoopRepass(lf, func() { c.checkBlockBodyVoid(d.Body, s) })
		restoreW()
		c.exitLoop(lf)
		c.freedArenas = unionFreed(snapW, c.freedArenas)
		c.loopDepth--
		return TVoid
	case *ForStmt:
		it := c.checkExpr(d.Iter, s)
		var elemT *VType = TAny
		switch it.Kind {
		case "list":
			elemT = it.Elem
		case "map":
			elemT = it.Key
		case "string":
			elemT = TString
		case "generator", "chan":
			elemT = it.Elem
		case "any", "typevar":
			elemT = TAny
		default:
			if et, ok := iterElemExtra(it); ok {
				elemT = et
			} else {
				c.errAt(d.GetSpan(), "cannot iterate over %s", it)
			}
		}
		bs := newScope(s)
		lv := &sym{Typ: elemT, FnDepth: c.FnDepth, bind: "for", DeclPos: d.VarPos}
		if c.mayHoldRef(elemT, true) {
			lv.refs = c.refsOf(d.Iter)
		}
		isRange := false
		if rc, ok := d.Iter.(*CallExpr); ok && len(rc.Args) == 2 {
			if rv, ok2 := rc.Fn.(*VarExpr); ok2 && (rv.Name == "__range" || rv.Name == "__range_incl") {
				isRange = true
				if lo, isLit := rc.Args[0].(*IntLit); isLit && lo.Val == 0 && rv.Name == "__range" {
					if hv, isVar := rc.Args[1].(*VarExpr); isVar {
						if hsy, found := s.lookup(hv.Name); found && isValueSym(hsy) {
							lv.rangeHi = hsy
						}
					}
				}
			}
		}
		if !isRange && c.movePlaceType(elemT) {
			lv.noMove = true
		}
		bs.define(d.Var, lv)
		c.loopDepth++
		snapFor := c.snapFreed()
		lf := c.enterLoop(s)
		if d.Parallel {
			c.parFrames = append(c.parFrames, &parFrame{Scope: bs, loopVar: lv, isRange: isRange})
		}
		c.aliasFor(lv, d.Iter, d.GetSpan())
		c.checkBlockBodyVoid(d.Body, bs)
		c.aliasLoopRepass(lf, func() {
			c.aliasFor(lv, d.Iter, d.GetSpan())
			c.checkBlockBodyVoid(d.Body, bs)
		})
		if d.Parallel {
			pf := c.parFrames[len(c.parFrames)-1]
			c.parFrames = c.parFrames[:len(c.parFrames)-1]
			c.checkParReads(d, s, pf)
		}
		c.exitLoop(lf)
		c.freedArenas = unionFreed(snapFor, c.freedArenas)
		c.loopDepth--
		return TVoid
	case *BreakStmt:
		if c.loopDepth == 0 {
			c.errAt(d.GetSpan(), "'break' outside a loop")
		}
		if n := len(c.loops); n > 0 {
			c.loops[n-1].breakMoved = unionMoved(c.loops[n-1].breakMoved, c.moved)
		}
		return TVoid
	case *ContinueStmt:
		if c.loopDepth == 0 {
			c.errAt(d.GetSpan(), "'continue' outside a loop")
		}
		if n := len(c.loops); n > 0 {
			c.loops[n-1].contMoved = unionMoved(c.loops[n-1].contMoved, c.moved)
		}
		return TVoid
	case *UnsafeStmt:
		c.unsafeDepth++
		c.checkBlockBodyVoid(d.Body, s)
		c.unsafeDepth--
		return TVoid
	case *YieldStmt:
		if c.FnDepth == 0 {
			c.errAt(d.GetSpan(), "'yield' outside a function")
		}
		yt := c.checkExpr(d.Value, s)
		if len(c.yieldInfer) > 0 {
			top := len(c.yieldInfer) - 1
			c.yieldInfer[top] = append(c.yieldInfer[top], yt)
		}
		c.markMovedExpr(d.Value, s)
		return TVoid
	case *DeferStmt:
		if _, isCall := d.Expr.(*CallExpr); !isCall {
			c.errAt(d.GetSpan(), "defer requires a call expression")
		}
		c.checkExpr(d.Expr, s)
		return TVoid
	case *ThrowStmt:
		c.checkExpr(d.Value, s)
		return TVoid
	case *TryStmt:
		c.checkBlockBodyVoid(d.Body, s)
		if d.HasCatchClause() {
			cs := newScope(s)
			cs.define(d.CatchVar, &sym{Typ: TAny, bind: "catch", DeclPos: d.CatchPos})
			c.checkBlockBodyVoid(d.CatchBody, cs)
		}
		if d.HasFinallyClause() {
			c.checkBlockBodyVoid(d.Finally, s)
		}
		return TVoid
	case *BlockStmt:
		c.checkBlockBodyVoid(d.Stmts, s)
		return TVoid
	}
	return TAny
}

func (c *Checker) checkImport(d *ImportStmt, s *scope) {
	alias := d.Alias
	if alias == "" {
		base := filepath.Base(d.Path)
		alias = strings.TrimSuffix(base, filepath.Ext(base))
		if alias == "" || alias == "." {
			alias = "mod"
		}
	}
	if StdlibNames[d.Path] {
		s.define(alias, &sym{Typ: c.stdlibModule(d.Path), DeclPos: d.AliasPos})
		c.noteModuleTypes(alias, d.Path, nil)
		return
	}
	// file module
	fpath := ResolveImportPath(d.Path, c.fileDir)
	abs, _ := filepath.Abs(fpath)
	if abs != "" && !c.visited[abs] {
		data, err := os.ReadFile(fpath)
		if err == nil {
			if prog, perr := ParseSource(string(data), fpath); perr == nil {
				// check in isolated checker; collect exports
				sub := &Checker{Structs: map[string]*structInfo{}, Enums: map[string]*enumInfo{}, Ifaces: map[string]*ifaceInfo{}, file: fpath, visited: c.visited, taints: map[Expr]int{}, freedArenas: map[int]bool{}, Drops: map[string]bool{}}
				sub.fileDir = filepath.Dir(abs)
				sub.visited[abs] = true
				// share struct/enum registry so cross-module types resolve
				for k, v := range c.Structs {
					sub.Structs[k] = v
				}
				for k, v := range c.Enums {
					sub.Enums[k] = v
				}
				c.ensureFnTables()
				sub.fnInfos, sub.MethodDecls = c.fnInfos, c.MethodDecls
				sub.fnScope = c.fnScope
				sub.mergeExternTypes(c)
				scope := sub.builtinScope()
				sub.preRegister(prog, scope)
				exports := map[string]*VType{}
				for _, st := range prog {
					switch dd := st.(type) {
					case *FnDecl:
						if sig, ok2 := scope.vars[dd.Name]; ok2 {
							exports[dd.Name] = sig.Typ
						}
					case *LetStmt:
						exports[dd.Name] = TAny
					case *StructDecl:
						exports[dd.Name] = &VType{Kind: "structtype", Name: dd.Name}
					case *EnumDecl:
						exports[dd.Name] = &VType{Kind: "enumtype", Name: dd.Name}
					}
					sub.checkStmt(st, scope)
				}
				// merge module struct/enum definitions back so the importing
				// file resolves field/method types precisely
				for k, v := range sub.Structs {
					c.Structs[k] = v
				}
				for k, v := range sub.Enums {
					if c.Enums == nil {
						c.Enums = map[string]*enumInfo{}
					}
					c.Enums[k] = v
				}
				for k, v := range sub.Drops {
					if c.Drops == nil {
						c.Drops = map[string]bool{}
					}
					c.Drops[k] = v
				}
				c.mergeExternTypes(sub)
				sub.checkTopLevelInitOrder(prog)
				sub.finishOwnership()
				sub.enforceVerified(prog)
				sub.resolveElemConds(prog)
				c.mutDirty = true
				c.errors = append(c.errors, sub.errors...)
				mt := &VType{Kind: "module", Name: alias, Members: exports}
				s.define(alias, &sym{Typ: mt, DeclPos: d.AliasPos})
				c.noteModuleTypes(alias, d.Path, exports)
				c.noteModScope(mt, scope)
				return
			} else {
				c.errAt(d.GetSpan(), "import %s: %v", d.Path, perr)
				s.define(alias, &sym{Typ: TAny, DeclPos: d.AliasPos})
				return
			}
		}
	}
	// already visited (cycle) or unreadable: permissive module
	s.define(alias, &sym{Typ: &VType{Kind: "module", Name: alias, Members: map[string]*VType{}}, DeclPos: d.AliasPos})
}

func (c *Checker) checkFnContracts(d *FnDecl, params []Param, retT *VType, outer *scope) {
	if len(d.Requires) == 0 && len(d.Ensures) == 0 {
		return
	}
	savedGen := c.Generics
	if len(d.Generics) > 0 {
		c.Generics = append([]string{}, d.Generics...)
	}
	defer func() { c.Generics = savedGen }()
	ps := newScope(outer)
	for _, g := range d.Generics {
		ps.define(g, &sym{Typ: &VType{Kind: "typevar", Name: g}})
	}
	for _, prm := range params {
		var pt *VType = TAny
		if prm.Type != nil {
			pt = c.ResolveType(prm.Type)
		}
		ps.define(prm.Name, &sym{Typ: pt, DeclPos: prm.Pos})
	}
	for _, req := range d.Requires {
		rt := c.checkExpr(req, ps)
		if rt.Kind != "bool" && rt.Kind != "any" && rt.Kind != "typevar" {
			c.errAt(req.GetSpan(), "requires contract must be bool, got %s", rt)
		}
	}
	if len(d.Ensures) > 0 {
		es := newScope(ps)
		rt := retT
		if rt == nil {
			rt = TAny
		}
		es.define("result", &sym{Typ: rt})
		for _, ens := range d.Ensures {
			et := c.checkExpr(ens, es)
			if et.Kind != "bool" && et.Kind != "any" && et.Kind != "typevar" {
				c.errAt(ens.GetSpan(), "ensures contract must be bool, got %s", et)
			}
		}
	}
}

func (c *Checker) checkFnBody(params []Param, retType *TypeExpr, generics []string, body []Stmt, outer *scope, span Span) *VType {
	savedGenerics := c.Generics
	if len(generics) > 0 {
		c.Generics = append([]string{}, generics...)
	}
	s := newScope(outer)
	s.FnDepth = c.FnDepth + 1
	for _, g := range generics {
		s.define(g, &sym{Typ: &VType{Kind: "typevar", Name: g}})
	}
	for _, prm := range params {
		var pt *VType = TAny
		if prm.Type != nil {
			pt = c.ResolveType(prm.Type)
		}
		psy := &sym{Typ: pt, mutable: true, isParam: true, FnDepth: c.FnDepth + 1, DeclPos: prm.Pos}
		if pt.Kind == "arena" {
			c.arenaSeq++
			psy.isArena = true
			psy.arenaID = c.arenaSeq
		}
		s.define(prm.Name, psy)
	}
	aframe := c.aliasEnterBody(s, params, retType != nil)
	var declared *VType
	if retType != nil {
		declared = c.ResolveType(retType)
	}
	c.FnDepth++
	popFx := c.enterFnBody(c.pendingFx)
	defer popFx()
	savedLoop := c.loopDepth
	c.loopDepth = 0
	savedFreed := c.freedArenas
	c.freedArenas = map[int]bool{}
	defer func() { c.freedArenas = savedFreed }()
	savedLoops := c.loops
	c.loops = nil
	c.retStack = append(c.retStack, declared)
	c.retInfer = append(c.retInfer, nil)
	c.yieldInfer = append(c.yieldInfer, nil)
	// body statements (not new scope beyond params scope is fine: use checkBlockBody-like on same s)
	c.preRegister(body, s)
	wantVal := declared == nil || declared.Kind != "void"
	last := c.checkStmtSeq(body, s, true, wantVal)
	c.checkImplicitReturnRefs(body, declared, last, span)
	c.aliasExitBody(aframe, body, s)
	c.loops = savedLoops
	inferred := c.retInfer[len(c.retInfer)-1]
	c.retInfer = c.retInfer[:len(c.retInfer)-1]
	yields := c.yieldInfer[len(c.yieldInfer)-1]
	c.yieldInfer = c.yieldInfer[:len(c.yieldInfer)-1]
	c.retStack = c.retStack[:len(c.retStack)-1]
	c.loopDepth = savedLoop
	c.FnDepth--
	c.Generics = savedGenerics
	if declared == nil && ContainsYield(body) {
		var elem *VType = TAny
		if len(yields) > 0 {
			elem = yields[0]
			for _, yt := range yields[1:] {
				elem = Unify(elem, yt)
			}
		}
		return &VType{Kind: "generator", Elem: elem}
	}
	// implicit return: last expr statement value
	if declared != nil {
		if needsReturnValue(declared) && !ContainsYield(body) && !c.blockReturns(body) {
			c.errAt(span, "missing return: function is declared to return %s but not every path returns a value", declared)
		}
		if len(body) > 0 {
			if _, isExpr := body[len(body)-1].(*ExprStmt); isExpr {
				// in a `-> void` function a trailing expression is just a statement
				if declared.Kind != "void" && !c.compatibleT(declared, last) && last.Kind != "void" {
					c.errAt(span, "function should return %s, last expression has type %s", declared, last)
				}
			}
		}
		return declared
	}
	// infer: explicit returns already checked against nil; use last-expr type if present
	if len(inferred) > 0 {
		r := inferred[0]
		for _, t := range inferred[1:] {
			r = Unify(r, t)
		}
		return r
	}
	if len(body) > 0 {
		if _, isExpr := body[len(body)-1].(*ExprStmt); isExpr {
			return last
		}
	}
	return TVoid
}

// ---------- Expressions ----------

func (c *Checker) checkExpr(e Expr, s *scope) *VType {
	t := c.checkExprInner(e, s)
	if c.types != nil {
		c.types[e] = t
	}
	if c.exprT == nil {
		c.exprT = map[Expr]*VType{}
	}
	c.exprT[e] = t
	if c.taints != nil {
		c.taints[e] = c.computeTaint(e, t, s)
	}
	c.setRefs(e, c.computeRefs(e, t, s))
	if ce, ok := e.(*CallExpr); ok {
		c.checkArenaCall(ce, s)
	}
	c.aliasExpr(e, t, s)
	return t
}

// ensureFreed lazily initializes the freed-arena set.
func (c *Checker) ensureFreed() {
	if c.freedArenas == nil {
		c.freedArenas = map[int]bool{}
	}
}

func (c *Checker) snapFreed() map[int]bool {
	c.ensureFreed()
	out := make(map[int]bool, len(c.freedArenas))
	for k, v := range c.freedArenas {
		out[k] = v
	}
	return out
}

func unionFreed(a, b map[int]bool) map[int]bool {
	out := make(map[int]bool, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// computeTaint returns the arena id an expression's value derives from
// (0 = none), based on already-recorded child taints.
func (c *Checker) computeTaint(e Expr, rt *VType, s *scope) int {
	scalar := rt != nil && (rt.Kind == "int" || rt.Kind == "float" || rt.Kind == "bool" || rt.Kind == "string")
	first := func(ids ...int) int {
		for _, id := range ids {
			if id != 0 {
				return id
			}
		}
		return 0
	}
	switch ex := e.(type) {
	case *VarExpr:
		if sy, ok := s.lookup(ex.Name); ok {
			return sy.arenaID
		}
		return 0
	case *FieldExpr:
		if scalar {
			return 0
		}
		return c.taints[ex.Obj]
	case *IndexExpr:
		if scalar {
			return 0
		}
		return c.taints[ex.Obj]
	case *SliceExpr:
		return c.taints[ex.Obj]
	case *ListLit:
		for _, el := range ex.Elems {
			if id := c.taints[el]; id != 0 {
				return id
			}
		}
		return 0
	case *DictLit:
		for i := range ex.Keys {
			if id := c.taints[ex.Keys[i]]; id != 0 {
				return id
			}
			if id := c.taints[ex.Values[i]]; id != 0 {
				return id
			}
		}
		return 0
	case *CallExpr:
		if scalar {
			return 0
		}
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			if fe.Name == "alloc" {
				if ve, ok := fe.Obj.(*VarExpr); ok {
					if sy, ok2 := s.lookup(ve.Name); ok2 && sy.isArena {
						return sy.arenaID
					}
				}
			}
			return c.taints[fe.Obj]
		}
		if ve, ok := ex.Fn.(*VarExpr); ok {
			switch ve.Name {
			case "some", "Some", "ok", "Ok", "err", "Err":
				if len(ex.Args) > 0 {
					return c.taints[ex.Args[0]]
				}
			}
		}
		return 0
	case *BinaryExpr:
		if scalar {
			return 0
		}
		return first(c.taints[ex.Left], c.taints[ex.Right])
	case *AssignExpr:
		return c.taints[ex.Value]
	case *IfExpr:
		if scalar {
			return 0
		}
		return first(c.stmtsTailTaint(ex.Then), c.stmtsTailTaint(ex.Else))
	case *BlockExpr:
		if scalar {
			return 0
		}
		return c.stmtsTailTaint(ex.Stmts)
	case *MatchExpr:
		if scalar {
			return 0
		}
		for _, a := range ex.Arms {
			if id := c.taints[a.Body]; id != 0 {
				return id
			}
		}
		return 0
	case *FnExpr:
		return c.freeVarTaint(ex.Body, s)
	}
	return 0
}

func (c *Checker) stmtsTailTaint(stmts []Stmt) int {
	if len(stmts) == 0 {
		return 0
	}
	if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
		return c.taints[es.Expr]
	}
	return 0
}

// freeVarTaint finds the first arena id referenced by free variables in stmts.
func (c *Checker) freeVarTaint(stmts []Stmt, s *scope) int {
	found := 0
	var walkE func(e Expr)
	var walkS func(stmts []Stmt)
	walkE = func(e Expr) {
		if e == nil || found != 0 {
			return
		}
		switch ex := e.(type) {
		case *VarExpr:
			if sy, ok := s.lookup(ex.Name); ok && sy.arenaID != 0 && !sy.isArena {
				found = sy.arenaID
			}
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
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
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
		case *RecvExpr:
			walkE(ex.Ch)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			if found != 0 {
				return
			}
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *DeferStmt:
				walkE(d.Expr)
			case *YieldStmt:
				walkE(d.Value)
			case *BlockStmt:
				walkS(d.Stmts)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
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

// assignLetArena sets a fresh let's arena identity from its initializer.
func (c *Checker) assignLetArena(sy *sym, d *LetStmt, s *scope) {
	// alias of an arena handle: let b = arenaVar
	if ve, ok := d.Value.(*VarExpr); ok {
		if vs, ok2 := s.lookup(ve.Name); ok2 && vs.isArena {
			sy.isArena = true
			sy.arenaID = vs.arenaID
			return
		}
	}
	// arena.new() call -> fresh arena
	if ce, ok := d.Value.(*CallExpr); ok {
		if fe, ok2 := ce.Fn.(*FieldExpr); ok2 && fe.Name == "new" {
			if ve, ok3 := fe.Obj.(*VarExpr); ok3 {
				if vs, ok4 := s.lookup(ve.Name); ok4 && vs.Typ != nil && vs.Typ.Kind == "module" && vs.Typ.Name == "arena" {
					c.arenaSeq++
					sy.isArena = true
					sy.arenaID = c.arenaSeq
					return
				}
			}
		}
	}
	sy.arenaID = c.taints[d.Value]
}

func (c *Checker) isDropType(t *VType) bool {
	return t != nil && t.Kind == "struct" && c.Drops[t.Name]
}

// markMovedExpr marks drop-typed variables moved out by an expression in a
// move position (let-init, assignment RHS, return, call args, containers).
func (c *Checker) markMovedExpr(e Expr, s *scope) {
	if e == nil {
		return
	}
	c.markMoved([]Expr{e}, s)
}

func RootVarOf(e Expr) *VarExpr {
	switch ex := e.(type) {
	case *VarExpr:
		return ex
	case *FieldExpr:
		return RootVarOf(ex.Obj)
	case *IndexExpr:
		return RootVarOf(ex.Obj)
	case *SliceExpr:
		return RootVarOf(ex.Obj)
	}
	return nil
}

// checkArenaCall enforces arena escape/lifecycle rules for a call site.
// Runs after argument types/taints are recorded.
func (c *Checker) checkArenaCall(ex *CallExpr, s *scope) {
	if c.unsafeDepth == 0 {
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
				if sy, ok3 := s.lookup(ve.Name); ok3 && sy.Typ != nil && sy.Typ.Kind == "module" && sy.Typ.Name == "raw" && fe.Name == "ptr" {
					c.errAt(ex.GetSpan(), "'raw.ptr' requires an unsafe block")
				}
			}
			if vt := c.types[fe.Obj]; vt != nil && vt.Kind == "rawptr" {
				switch fe.Name {
				case "get_u8", "set_u8", "get_u32", "set_u32", "get_f64", "set_f64", "add":
					c.errAt(ex.GetSpan(), "raw pointer access requires an unsafe block")
				}
			}
		}
	}
	fe, isField := ex.Fn.(*FieldExpr)
	var recvSym *sym
	recvTaint := 0
	isAlloc, isFree := false, false
	if isField {
		recvTaint = c.taints[fe.Obj]
		if ve, ok := fe.Obj.(*VarExpr); ok {
			if sy, ok2 := s.lookup(ve.Name); ok2 {
				recvSym = sy
				if sy.isArena && fe.Name == "alloc" {
					isAlloc = true
				}
				if sy.isArena && fe.Name == "free" {
					isFree = true
				}
			}
		}
	}
	if isAlloc && c.freedArenas[recvSym.arenaID] {
		c.errAt(ex.GetSpan(), "allocation from freed arena")
	}
	for _, a := range ex.Args {
		at := c.taints[a]
		if at == 0 {
			continue
		}
		if c.freedArenas[at] {
			c.errAt(a.GetSpan(), "use of arena value after free")
		}
		// Passing a live arena value for the duration of the call is safe;
		// the runtime poison check catches callees that retain it past the
		// arena's free (documented contract, like C arena APIs).
		_ = isAlloc
		_ = recvTaint
	}
	if isFree {
		c.ensureFreed()
		c.freedArenas[recvSym.arenaID] = true
	}
	// borrow-only builtins do not move their arguments
	if ve, ok := ex.Fn.(*VarExpr); ok {
		switch ve.Name {
		case "print", "eprint", "str", "__vanta_str", "len", "type":
			return
		}
		if sy, found := s.lookup(ve.Name); found && !sy.Builtin {
			// user function: arguments move
		} else if found {
			// other builtins (map/filter/...) consume callbacks, not
			// drop structs typically; fall through to marking
		}
	}
	var keeps func(i int) bool
	if decl, off := c.calleeDecl(ex, s); decl != nil {
		keeps = func(i int) bool { return c.paramKept(decl, i+off) }
	}
	c.markMovedMode(ex.Args, s, !c.callMoves[ex], keeps)
}

func (c *Checker) checkExprInner(e Expr, s *scope) *VType {
	switch ex := e.(type) {
	case *IntLit:
		return TInt
	case *FloatLit:
		return TFloat
	case *StringLit:
		return TString
	case *BoolLit:
		return TBool
	case *NilLit:
		return TNone
	case *ListLit:
		var elem *VType = TAny
		ets := make([]*VType, len(ex.Elems))
		for i, el := range ex.Elems {
			ets[i] = c.checkExpr(el, s)
			if i == 0 {
				elem = ets[0]
			} else {
				elem = Unify(elem, ets[i])
			}
		}
		c.checkArgAliasing(ex.Elems, false, "list", s)
		if elem.Kind == "any" && len(ex.Elems) > 1 {
			// heterogeneous literal: remember the element types so an annotated
			// destination (`let xs: list<int> = [1, "a"]`) can still be checked
			c.noteMixed(ex, ets)
		}
		return ListOf(elem)
	case *TupleLit:
		elems := make([]*VType, len(ex.Elems))
		for i, el := range ex.Elems {
			elems[i] = c.checkExpr(el, s)
		}
		c.checkArgAliasing(ex.Elems, false, "tuple", s)
		return TupleOf(elems)
	case *TryPropExpr:
		et := c.checkExpr(ex.Expr, s)
		if c.FnDepth == 0 {
			c.errAt(ex.GetSpan(), "operator '?' can only be used inside a function")
			return TAny
		}
		switch et.Kind {
		case "result":
			if et.Elem != nil {
				return et.Elem
			}
			return TAny
		case "option":
			ex.OnOption = true
			if et.Elem != nil {
				return et.Elem
			}
			return TAny
		case "any", "typevar":
			return TAny
		default:
			c.errAt(ex.GetSpan(), "operator '?' requires Result or Option, got %s", et)
			return TAny
		}
	case *DictLit:
		var kt, vt *VType = TAny, TAny
		for i, k := range ex.Keys {
			kty := c.checkExpr(k, s)
			vty := c.checkExpr(ex.Values[i], s)
			if i == 0 {
				kt, vt = kty, vty
			} else {
				kt = Unify(kt, kty)
				vt = Unify(vt, vty)
			}
		}
		return MapOf(kt, vt)
	case *VarExpr:
		if sy, ok := s.lookup(ex.Name); ok {
			c.recordResolved(ex, sy)
			if c.isMoved(sy) {
				c.errAt(ex.GetSpan(), "use of moved value '%s'", ex.Name)
			}
			_, hasMut := s.activeBorrows(sy)
			if c.fieldReadSym == sy {
				if isElemTok(c.fieldReadPath) {
					_, hasMut = c.elemBorrowConflicts(s, sy, c.fieldReadPath, ex.GetSpan(), false)
				} else {
					_, hasMut = s.activeBorrowsForField(sy, c.fieldReadPath)
				}
			}
			if hasMut {
				c.errAt(ex.GetSpan(), "cannot use '%s' because it is mutably borrowed", ex.Name)
			}
			// a closure that reads a reference-holding outer variable captures those references
			if len(sy.refs) > 0 {
				for _, f := range c.capStack {
					if sy.FnDepth < f.depth {
						f.refs = mergeRefs(f.refs, sy.refs)
					}
				}
			}
			if sy.arenaID != 0 && !sy.isArena && c.freedArenas[sy.arenaID] {
				c.errAt(ex.GetSpan(), "use of arena value after free")
			}
			c.noteVarUse(ex, sy, s)
			c.aliasUse(ex, sy)
			c.recordExprFnTargets(ex, c.targetsOfSym(sy))
			// generic type param referenced as value: treat as any
			if sy.Typ.Kind == "typevar" {
				return TAny
			}
			if nt := c.narrowedType(ex, sy); nt != nil {
				return nt
			}
			return sy.Typ
		}
		// struct/enum type names pre-registered too; check registries
		if _, ok := c.Structs[ex.Name]; ok {
			return &VType{Kind: "structtype", Name: ex.Name}
		}
		if _, ok := c.Enums[ex.Name]; ok {
			return &VType{Kind: "enumtype", Name: ex.Name}
		}
		if hint := DidYouMeanScope(ex.Name, s); hint != "" {
			c.errAt(ex.GetSpan(), "undefined variable '%s' (did you mean '%s'?)", ex.Name, hint)
		} else {
			c.errAt(ex.GetSpan(), "undefined variable '%s'", ex.Name)
		}
		return TAny
	case *BinaryExpr:
		return c.checkBinary(ex, s)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			isMut := ex.Op == "&mut"
			if ve, ok := ex.Expr.(*VarExpr); ok {
				sy, found := s.lookup(ve.Name)
				if !found {
					if hint := DidYouMeanScope(ve.Name, s); hint != "" {
						c.errAt(ex.GetSpan(), "undefined variable '%s' (did you mean '%s'?)", ve.Name, hint)
					} else {
						c.errAt(ex.GetSpan(), "undefined variable '%s'", ve.Name)
					}
					return RefOf(TAny, isMut)
				}
				if c.isMoved(sy) {
					c.errAt(ex.GetSpan(), "cannot borrow moved value '%s'", ve.Name)
				}
				if isMut && !sy.mutable && !(sy.Typ != nil && sy.Typ.Kind == "ref" && sy.Typ.Mutable) {
					c.errAt(ex.GetSpan(), "cannot borrow immutable variable '%s' as mutable (declare with 'let mut %s')", ve.Name, ve.Name)
				}
				hasShared, hasMut := s.activeBorrows(sy)
				if isMut && (hasShared || hasMut) {
					c.errAt(ex.GetSpan(), "cannot borrow '%s' as mutable because it is already borrowed", ve.Name)
				} else if !isMut && hasMut {
					c.errAt(ex.GetSpan(), "cannot borrow '%s' as immutable because it is already mutably borrowed", ve.Name)
				}
				c.recordResolved(ve, sy)
				if c.types != nil {
					c.types[ve] = sy.Typ
				}
				if c.exprT == nil {
					c.exprT = map[Expr]*VType{}
				}
				c.exprT[ve] = sy.Typ
				if isMut {
					c.noteMutation(ve, s, ex.GetSpan(), mutBorrowVar, "")
				}
				return RefOf(sy.Typ, isMut)
			}
			// borrow of a field/element place: the conflict is on the root variable
			if root, _, deref := placeRoot(ex.Expr); root != nil && isMut {
				if rsy, found := s.lookup(root.Name); found && isValueSym(rsy) {
					// (an existing &mut borrow is reported when the place is evaluated below)
					bf := ""
					if !deref && (rsy.Typ == nil || rsy.Typ.Kind != "ref") {
						bf = placeFieldPath(ex.Expr)
					}
					if tok := c.elemTokFor(ex.Expr, rsy); tok != "" {
						if hasShared, hasMut := c.elemBorrowConflicts(s, rsy, tok, ex.GetSpan(), true); hasShared && !hasMut {
							c.errAt(ex.GetSpan(), "cannot borrow '%s' as mutable because it is already borrowed", root.Name)
						}
					} else if hasShared, hasMut := s.activeBorrowsForField(rsy, bf); hasShared && !hasMut {
						c.errAt(ex.GetSpan(), "cannot borrow '%s' as mutable because it is already borrowed", root.Name)
					}
				}
			}
			c.elem.place = c.elemPlaceOf(ex.Expr, s)
			et := c.checkExpr(ex.Expr, s)
			c.elem.place = nil
			if isMut {
				c.noteMutation(ex.Expr, s, ex.GetSpan(), mutBorrow, "")
			}
			return RefOf(et, isMut)
		}
		et := c.checkExpr(ex.Expr, s)
		switch ex.Op {
		case "*":
			if et.Kind == "ref" {
				return et.Elem
			}
			if et.Kind == "any" || et.Kind == "typevar" {
				return TAny
			}
			c.errAt(ex.GetSpan(), "cannot dereference non-reference type %s", et)
			return TAny
		case "-":
			if et.Kind == "int" || et.Kind == "float" || et.Kind == "bigint" || et.Kind == "decimal" {
				return et
			}
			if nonNumericKind(et) {
				c.errAt(ex.GetSpan(), "cannot negate %s", et)
			}
			return TAny
		case "!":
			return TBool
		case "~":
			if et.Kind == "int" || et.Kind == "any" || et.Kind == "typevar" {
				return TInt
			}
			c.errAt(ex.GetSpan(), "operator ~ requires an int operand, got %s", et)
			return TInt
		}
		return TAny
	case *CallExpr:
		t := c.checkCall(ex, s)
		if fe, ok := ex.Fn.(*FieldExpr); ok && fe.Optional && c.optCalls[ex] {
			// o?.m(): none when o is none
			if t != nil && t.Kind != "any" && t.Kind != "typevar" && t.Kind != "void" {
				return OptionOf(t)
			}
		}
		return t
	case *IndexExpr:
		ot := c.checkIndexObj(ex, s)
		if ot.Kind == "ref" {
			ot = ot.Elem
		}
		it := c.checkExpr(ex.Index, s)
		_ = it
		switch ot.Kind {
		case "fixedarray":
			return ot.Elem
		case "array":
			switch ot.Name {
			case "f64":
				return TFloat
			default:
				return TInt
			}
		case "rawptr":
			return TInt
		case "rawbuf":
			return TInt
		case "list":
			return ot.Elem
		case "map":
			return ot.Val
		case "string":
			return TString
		case "any", "typevar":
			return TAny
		case "option":
			return ot.Elem
		}
		return TAny
	case *SliceExpr:
		ot := c.checkExpr(ex.Obj, s)
		if ex.Lo != nil {
			c.checkExpr(ex.Lo, s)
		}
		if ex.Hi != nil {
			c.checkExpr(ex.Hi, s)
		}
		if ot.Kind == "list" || ot.Kind == "string" {
			return ot
		}
		return TAny
	case *FieldExpr:
		return c.checkField(ex, s)
	case *AssignExpr:
		return c.checkAssign(ex, s)
	case *IfExpr:
		wantVal := !c.stmtPos[ex]
		ct := c.checkExpr(ex.Cond, s)
		if ct.Kind != "bool" && ct.Kind != "any" && ct.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "if condition must be bool, got %s", ct)
		}
		snapF := c.snapFreed()
		movedBefore := c.snapMoved()
		factsT, factsF := c.condFacts(ex.Cond, s)
		restoreT := c.narrowIn(factsT, ex.Then)
		tt := c.checkBlockBodyWantVal(ex.Then, s, wantVal)
		restoreT()
		thenFreed := c.snapFreed()
		thenMoved := c.moved
		c.freedArenas = snapF
		c.moved = movedBefore
		var et *VType = TVoid
		hasElse := ex.Else != nil
		if hasElse {
			c.moved = unionMoved(movedBefore, nil)
			restoreF := c.narrowIn(factsF, ex.Else)
			et = c.checkBlockBodyWantVal(ex.Else, s, wantVal)
			restoreF()
		}
		// merge move state: a branch that never falls through contributes nothing
		thenDiv, elseDiv := stmtsDiverge(ex.Then), hasElse && stmtsDiverge(ex.Else)
		switch {
		case thenDiv && !elseDiv:
			// keep the else (or fall-through) state
		case elseDiv && !thenDiv:
			c.moved = thenMoved
		default:
			c.moved = unionMoved(thenMoved, c.moved)
		}
		c.freedArenas = unionFreed(unionFreed(snapF, thenFreed), c.freedArenas)
		c.recordExprFnTargets(ex, mergeFnTargets(c.tailFnTargets(ex.Then, s), c.tailFnTargets(ex.Else, s)))
		if hasElse {
			if thenDiv && !elseDiv {
				return et
			}
			if elseDiv && !thenDiv {
				return tt
			}
			u := Unify(tt, et)
			if u.Kind == "any" {
				u = WidenIfNone(tt, et)
			}
			if wantVal && !c.allowAnyIf && !thenDiv && !elseDiv &&
				tt.Kind != "any" && et.Kind != "any" && tt.Kind != "void" && et.Kind != "void" &&
				tt.Kind != "typevar" && et.Kind != "typevar" && u.Kind == "any" {
				c.errAt(ex.GetSpan(), "if branches have incompatible types: %s and %s", tt, et)
			}
			return u
		}
		return tt
	case *BlockExpr:
		bt := c.checkBlockBodyWantVal(ex.Stmts, s, !c.stmtPos[ex])
		c.recordExprFnTargets(ex, c.tailFnTargets(ex.Stmts, s))
		return bt
	case *FnExpr:
		return c.checkFnExpr(ex, s)
	case *MatchExpr:
		return c.checkMatch(ex, s)
	case *SpawnExpr:
		if c.freeVarTaint(ex.Body, s) != 0 {
			c.errAt(ex.GetSpan(), "arena value captured by spawn")
		}
		// a spawn body is function-like: return is allowed, loops reset
		spScope := newScope(s)
		sf := &spawnFrame{
			outer:  s,
			body:   spScope,
			span:   ex.GetSpan(),
			seen:   map[*sym]bool{},
			moved:  map[*sym]bool{},
			shared: map[*sym]bool{},
		}
		c.spawnFrames = append(c.spawnFrames, sf)
		c.FnDepth++
		savedLoop := c.loopDepth
		c.loopDepth = 0
		savedLoops := c.loops
		c.loops = nil
		c.retStack = append(c.retStack, nil)
		c.retInfer = append(c.retInfer, nil)
		c.yieldInfer = append(c.yieldInfer, nil)
		c.preRegister(ex.Body, spScope)
		last := c.checkStmtSeq(ex.Body, spScope, true, false)
		spawnRets := c.retInfer[len(c.retInfer)-1]
		c.retInfer = c.retInfer[:len(c.retInfer)-1]
		c.yieldInfer = c.yieldInfer[:len(c.yieldInfer)-1]
		c.retStack = c.retStack[:len(c.retStack)-1]
		c.loops = savedLoops
		c.loopDepth = savedLoop
		c.FnDepth--
		c.spawnFrames = c.spawnFrames[:len(c.spawnFrames)-1]
		for sy := range sf.moved {
			c.setMoved(sy, ex.GetSpan())
		}
		c.openFiberBorrows(sf, ex, s)
		return &VType{Kind: "fiber", Elem: SpawnResultType(ex.Body, spawnRets, last)}
	case *RecvExpr:
		if root, _, _ := placeRoot(ex.Ch); root != nil {
			if csy, found := s.lookup(root.Name); found && isValueSym(csy) {
				csy.isChan = true
			}
		}
		ct := c.checkExpr(ex.Ch, s)
		if ct.Kind == "chan" {
			return ct.Elem
		}
		return TAny
	}
	return TAny
}

func (c *Checker) checkFnExpr(ex *FnExpr, s *scope) *VType {
	hints := c.fnParamHints
	c.fnParamHints = nil
	inner := newScope(s)
	inner.FnDepth = c.FnDepth + 1
	var paramTypes []*VType
	for _, g := range ex.Generics {
		inner.define(g, &sym{Typ: &VType{Kind: "typevar", Name: g}})
	}
	savedGen := c.Generics
	if len(ex.Generics) > 0 {
		c.Generics = append([]string{}, ex.Generics...)
	}
	for i, prm := range ex.Params {
		var pt *VType = TAny
		if prm.Type != nil {
			pt = c.ResolveType(prm.Type)
		} else if i < len(hints) && hints[i] != nil && hints[i].Kind != "any" && hints[i].Kind != "typevar" {
			pt = hints[i]
		}
		paramTypes = append(paramTypes, pt)
		psy := &sym{Typ: pt, mutable: true, isParam: true, FnDepth: c.FnDepth + 1, DeclPos: prm.Pos}
		if pt.Kind == "arena" {
			c.arenaSeq++
			psy.isArena = true
			psy.arenaID = c.arenaSeq
		}
		inner.define(prm.Name, psy)
	}
	aframe := c.aliasEnterBody(inner, ex.Params, ex.RetType != nil)
	var declared *VType
	if ex.RetType != nil {
		declared = c.ResolveType(ex.RetType)
	}
	c.Generics = savedGen
	c.FnDepth++
	savedLoop := c.loopDepth
	c.loopDepth = 0
	savedFreedFn := c.freedArenas
	c.freedArenas = map[int]bool{}
	defer func() { c.freedArenas = savedFreedFn }()
	savedLoops := c.loops
	c.loops = nil
	popFx := c.enterFnBody(ex)
	frame := &capFrame{depth: c.FnDepth}
	c.capStack = append(c.capStack, frame)
	c.retStack = append(c.retStack, declared)
	c.retInfer = append(c.retInfer, nil)
	c.yieldInfer = append(c.yieldInfer, nil)
	c.preRegister(ex.Body, inner)
	last := c.checkStmtSeq(ex.Body, inner, true, declared == nil || declared.Kind != "void")
	c.checkImplicitReturnRefs(ex.Body, declared, last, ex.GetSpan())
	c.aliasExitBody(aframe, ex.Body, inner)
	c.capStack = c.capStack[:len(c.capStack)-1]
	popFx()
	c.loops = savedLoops
	// the closure value holds every reference it captured
	c.setRefs(ex, frame.refs)
	if declared != nil && needsReturnValue(declared) && !ContainsYield(ex.Body) && !c.blockReturns(ex.Body) {
		c.errAt(ex.GetSpan(), "missing return: function is declared to return %s but not every path returns a value", declared)
	}
	inferred := c.retInfer[len(c.retInfer)-1]
	c.retInfer = c.retInfer[:len(c.retInfer)-1]
	yields := c.yieldInfer[len(c.yieldInfer)-1]
	c.yieldInfer = c.yieldInfer[:len(c.yieldInfer)-1]
	c.retStack = c.retStack[:len(c.retStack)-1]
	c.loopDepth = savedLoop
	c.FnDepth--
	ret := declared
	if ret == nil {
		if ContainsYield(ex.Body) {
			var elem *VType = TAny
			if len(yields) > 0 {
				elem = yields[0]
				for _, yt := range yields[1:] {
					elem = Unify(elem, yt)
				}
			}
			ret = &VType{Kind: "generator", Elem: elem}
		} else if len(inferred) > 0 {
			ret = inferred[0]
			for _, t := range inferred[1:] {
				ret = Unify(ret, t)
			}
		} else if len(ex.Body) > 0 {
			if _, isExpr := ex.Body[len(ex.Body)-1].(*ExprStmt); isExpr {
				ret = last
			} else {
				ret = TVoid
			}
		} else {
			ret = TVoid
		}
	}
	ft := FnType(paramTypes, ret)
	ft.UserFn = true
	c.recordExprFnTargets(ex, []*sbTarget{c.targetOfFnExpr(ex, s)})
	if ex.Name != "" {
		s.define(ex.Name, &sym{Typ: ft, fnExpr: ex, fnScope: s, DeclPos: ex.NamePos})
	}
	return ft
}

func (c *Checker) checkBinary(ex *BinaryExpr, s *scope) *VType {
	if ex.Op == "<-" {
		if root, _, _ := placeRoot(ex.Left); root != nil {
			if csy, found := s.lookup(root.Name); found && isValueSym(csy) {
				csy.isChan = true
			}
		}
		ct := c.checkExpr(ex.Left, s)
		vt := c.checkExpr(ex.Right, s)
		if vt.Kind == "ref" || len(c.refsOf(ex.Right)) > 0 || c.containsRefType(vt) {
			c.errAt(ex.GetSpan(), "cannot send reference over channel (references cannot cross fiber boundaries)")
		}
		if ct.Kind == "chan" && !c.compatibleT(ct.Elem, vt) {
			c.errAt(ex.GetSpan(), "cannot send %s on chan<%s>", vt, ct.Elem)
		}
		c.markMovedExpr(ex.Right, s)
		return TVoid
	}
	if ex.Op == "??" {
		lt := c.checkExpr(ex.Left, s)
		rt := c.checkExpr(ex.Right, s)
		if lt.Kind == "option" {
			if c.compatibleT(lt.Elem, rt) {
				return lt.Elem
			}
			u := Unify(lt.Elem, rt)
			if u.Kind == "any" && IsConcrete(lt.Elem) && IsConcrete(rt) {
				c.noteMixed(ex, []*VType{lt.Elem, rt})
			}
			return u
		}
		if lt.Kind == "none" {
			return rt
		}
		return Unify(lt, rt)
	}
	lt := c.checkExpr(ex.Left, s)
	var rt *VType
	if ex.Op == "&&" || ex.Op == "||" {
		ft, ff := c.condFacts(ex.Left, s)
		facts := ft
		if ex.Op == "||" {
			facts = ff
		}
		restore := c.narrowIn(facts, nil, ex.Right)
		rt = c.checkExpr(ex.Right, s)
		restore()
	} else {
		rt = c.checkExpr(ex.Right, s)
	}
	if c.refinedType(ex.Left, lt).Kind == "void" || c.refinedType(ex.Right, rt).Kind == "void" {
		switch ex.Op {
		case "+", "-", "*", "/", "%", "**", "<", "<=", ">", ">=":
			c.errAt(ex.GetSpan(), "operator %s used on the result of a function that returns no value", ex.Op)
		}
	}
	if msg := binaryMismatch(ex.Op, lt, rt); msg != "" {
		c.errAt(ex.GetSpan(), "%s", msg)
		switch ex.Op {
		case "<", "<=", ">", ">=":
			return TBool
		}
		return TAny
	}
	if lt.Kind == "bigint" || rt.Kind == "bigint" || lt.Kind == "decimal" || rt.Kind == "decimal" {
		switch ex.Op {
		case "+", "-", "*", "/", "%", "**":
			if lt.Kind == "float" || rt.Kind == "float" {
				return TFloat
			}
			if lt.Kind == "decimal" || rt.Kind == "decimal" {
				return &VType{Kind: "decimal"}
			}
			return &VType{Kind: "bigint"}
		case "==", "!=", "<", "<=", ">", ">=":
			return TBool
		}
	}
	switch ex.Op {
	case "+":
		if lt.Kind == "string" && rt.Kind == "string" {
			return TString
		}
		if lt.Kind == "list" && rt.Kind == "list" {
			return ListOf(Unify(lt.Elem, rt.Elem))
		}
		if IsNumKind(lt.Kind) && IsNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return TFloat
			}
			return TInt
		}
		if lt.Kind == "string" || rt.Kind == "string" {
			c.errAt(ex.GetSpan(), "operator + requires two numbers or two strings, got %s and %s", lt, rt)
			return TAny
		}
		return TAny
	case "-", "*":
		if IsNumKind(lt.Kind) && IsNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return TFloat
			}
			return TInt
		}
		if lt.Kind == "any" || rt.Kind == "any" || lt.Kind == "typevar" || rt.Kind == "typevar" {
			return TAny
		}
		return TAny
	case "/":
		if IsNumKind(lt.Kind) && IsNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return TFloat
			}
			return TInt
		}
		return TAny
	case "%":
		if lt.Kind == "int" && rt.Kind == "int" {
			return TInt
		}
		if IsNumKind(lt.Kind) && IsNumKind(rt.Kind) {
			return TFloat
		}
		return TAny
	case "**":
		if lt.Kind == "float" || rt.Kind == "float" {
			return TFloat
		}
		if lt.Kind == "int" && rt.Kind == "int" {
			return TInt
		}
		return TAny
	case "==", "!=", "<", "<=", ">", ">=":
		return TBool
	case "&&", "||":
		if lt.Kind != "bool" && lt.Kind != "any" && lt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires bool operands, got %s", ex.Op, lt)
		}
		if rt.Kind != "bool" && rt.Kind != "any" && rt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires bool operands, got %s", ex.Op, rt)
		}
		return TBool
	case "in":
		return TBool
	case "&", "|", "^", "<<", ">>":
		if lt.Kind != "int" && lt.Kind != "any" && lt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires int operands, got %s", ex.Op, lt)
		}
		if rt.Kind != "int" && rt.Kind != "any" && rt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires int operands, got %s", ex.Op, rt)
		}
		return TInt
	}
	return TAny
}

func (c *Checker) checkAssign(ex *AssignExpr, s *scope) *VType {
	vt := c.checkExpr(ex.Value, s)
	defer func() {
		if ve, ok := ex.Target.(*VarExpr); ok {
			if sy, ok2 := s.lookup(ve.Name); ok2 {
				delete(c.moved, sy)
			}
		}
		c.markMovedExpr(ex.Value, s)
		c.aliasAssign(ex, s)
	}()
	if rt := c.taints[ex.Value]; rt != 0 {
		switch tgt := ex.Target.(type) {
		case *VarExpr:
			if sy, ok := s.lookup(tgt.Name); ok && sy.arenaID != rt {
				c.errAt(ex.GetSpan(), "arena value assigned to non-arena variable")
			}
		case *FieldExpr:
			if rv := RootVarOf(tgt); rv != nil {
				if sy, ok := s.lookup(rv.Name); !ok || sy.arenaID != rt {
					c.errAt(ex.GetSpan(), "arena value stored into non-arena container")
				}
			}
		case *IndexExpr:
			if rv := RootVarOf(tgt); rv != nil {
				if sy, ok := s.lookup(rv.Name); !ok || sy.arenaID != rt {
					c.errAt(ex.GetSpan(), "arena value stored into non-arena container")
				}
			}
		}
	}
	switch tgt := ex.Target.(type) {
	case *VarExpr:
		sy, ok := s.lookup(tgt.Name)
		if !ok {
			if hint := DidYouMeanScope(tgt.Name, s); hint != "" {
				c.errAt(ex.GetSpan(), "assignment to undefined variable '%s' (did you mean '%s'?)", tgt.Name, hint)
			} else {
				c.errAt(ex.GetSpan(), "assignment to undefined variable '%s'", tgt.Name)
			}
			return vt
		}
		c.recordResolved(tgt, sy)
		if sy.Builtin {
			c.errAt(ex.GetSpan(), "cannot assign to builtin '%s'", tgt.Name)
			return vt
		}
		c.dropNarrowing(sy)
		if !sy.mutable {
			c.errAt(ex.GetSpan(), "cannot assign to immutable '%s' (declare it with 'let mut')", tgt.Name)
			return vt
		}
		if hasShared, hasMut := s.activeBorrows(sy); hasShared || hasMut {
			c.errAt(ex.GetSpan(), "cannot assign to '%s' because it is borrowed", tgt.Name)
		}
		c.noteMutation(tgt, s, ex.GetSpan(), mutAssignVar, "")
		if fts := c.fnTargetsOf(ex.Value, s); len(fts) > 0 || len(sy.fnTargets) > 0 {
			if sy.Scope == s {
				sy.fnTargets = fts
			} else {
				sy.fnTargets = mergeFnTargets(sy.fnTargets, fts)
			}
		}
		if ex.Op != "=" {
			if sy.Typ != nil && sy.Typ.Kind == "fixedarray" {
				c.errAt(ex.GetSpan(), "compound assignment on a fixed-size array variable is not supported")
			}
			c.checkCompoundAssign(ex, sy.Typ, vt, "'"+tgt.Name+"'")
			return sy.Typ
		}
		if rt := c.refinedType(ex.Value, vt); !c.compatibleT(sy.Typ, rt) {
			c.errAt(ex.GetSpan(), "type mismatch: cannot assign %s to '%s' (%s)", rt, tgt.Name, sy.Typ)
		}
		// reference tracking: the variable now holds what the value references
		if roots := c.refsOf(ex.Value); len(roots) > 0 || len(sy.refs) > 0 {
			c.checkRefEscape(sy, roots, ex.GetSpan())
			if sy.Scope != nil {
				// an unconditional rebind in the declaring scope ends the old borrows
				replace := sy.Scope == s
				if replace {
					sy.Scope.releaseBorrows(sy)
				}
				c.bindRefs(sy, roots, sy.Scope, ex.GetSpan(), replace)
			}
		}
		return sy.Typ
	case *UnaryExpr:
		if tgt.Op == "*" {
			rt := c.checkExpr(tgt.Expr, s)
			c.noteMutation(tgt, s, ex.GetSpan(), mutPlace, "")
			if rt.Kind == "ref" {
				if !rt.Mutable {
					c.errAt(ex.GetSpan(), "cannot assign through immutable reference '%s' (use '&mut')", rt)
				}
				if ex.Op == "=" && !c.compatibleT(rt.Elem, vt) {
					c.errAt(ex.GetSpan(), "type mismatch: cannot assign %s through %s", vt, rt)
				}
				return rt.Elem
			}
			if rt.Kind != "any" && rt.Kind != "typevar" {
				c.errAt(ex.GetSpan(), "cannot dereference non-reference type %s", rt)
			}
			return vt
		}
	case *IndexExpr:
		ot := c.checkExpr(tgt.Obj, s)
		if ot.Kind == "ref" {
			if !ot.Mutable {
				c.errAt(ex.GetSpan(), "cannot mutate through immutable reference '%s'", ot)
			}
			ot = ot.Elem
		}
		it := c.checkExpr(tgt.Index, s)
		c.noteMutation(tgt, s, ex.GetSpan(), mutPlace, "")
		c.checkPlaceMutation(tgt, s, ex.GetSpan(), "assign to")
		c.storeRefsInto(tgt, ex.Value, s, ex.GetSpan())
		if ot.Kind == "list" {
			if ex.Op == "=" && ot.Elem != nil && !c.compatibleT(ot.Elem, vt) {
				c.errAt(ex.GetSpan(), "type mismatch: cannot assign %s to an element of %s", vt, ot)
			} else if ex.Op != "=" {
				c.checkCompoundAssign(ex, ot.Elem, vt, "the element")
			}
			if (ot.Elem == nil || ot.Elem.Kind == "any") && c.untrackable(vt) {
				c.errAt(ex.GetSpan(), "cannot store a value of type %s in a container whose element type is not known (%s): the checker would lose track of it; add a type annotation to the container", vt, ot)
			}
			return ot.Elem
		}
		if ot.Kind == "map" {
			if ot.Key != nil && !c.compatibleT(ot.Key, it) {
				c.errAt(ex.GetSpan(), "type mismatch: cannot index %s with a key of type %s", ot, it)
			}
			if ex.Op == "=" && ot.Val != nil && !c.compatibleT(ot.Val, vt) {
				c.errAt(ex.GetSpan(), "type mismatch: cannot assign %s to a value of %s", vt, ot)
			} else if ex.Op != "=" {
				c.checkCompoundAssign(ex, ot.Val, vt, "the value")
			}
			if (ot.Val == nil || ot.Val.Kind == "any") && c.untrackable(vt) {
				c.errAt(ex.GetSpan(), "cannot store a value of type %s in a container whose element type is not known (%s): the checker would lose track of it; add a type annotation to the container", vt, ot)
			}
			return ot.Val
		}
		return TAny
	case *FieldExpr:
		prevSym, prevPath := c.fieldReadSym, c.fieldReadPath
		if c.fieldReadSym == nil {
			if fp := placeFieldPath(tgt); fp != "" {
				if root, _, deref := placeRoot(tgt); root != nil && !deref {
					if rsy, ok := s.lookup(root.Name); ok && (rsy.Typ == nil || rsy.Typ.Kind != "ref") && rsy.Typ != nil && rsy.Typ.Kind == "struct" {
						topField := fp
						if dot := strings.IndexByte(fp, '.'); dot >= 0 {
							topField = fp[:dot]
						}
						if rsy.Typ.StructFields != nil && rsy.Typ.StructFields[topField] != nil {
							c.fieldReadSym, c.fieldReadPath = rsy, fp
						}
					}
				}
			}
		}
		ot := c.checkExpr(tgt.Obj, s)
		c.fieldReadSym, c.fieldReadPath = prevSym, prevPath
		if ot.Kind == "ref" {
			if !ot.Mutable {
				c.errAt(ex.GetSpan(), "cannot mutate field '%s' through immutable reference '%s'", tgt.Name, ot)
			}
			ot = ot.Elem
		}
		c.noteMutation(tgt, s, ex.GetSpan(), mutPlace, "")
		c.checkPlaceMutation(tgt, s, ex.GetSpan(), "assign to")
		c.storeRefsInto(tgt, ex.Value, s, ex.GetSpan())
		if ot.Kind == "struct" && ot.StructFields != nil {
			if ft, ok := ot.StructFields[tgt.Name]; ok {
				if ex.Op == "=" && !c.compatibleT(ft, vt) {
					c.errAt(ex.GetSpan(), "type mismatch for field '%s': expected %s, got %s", tgt.Name, ft, vt)
				} else if ex.Op != "=" && len(ot.TypeArgs) == 0 {
					c.checkCompoundAssign(ex, ft, vt, "field '"+tgt.Name+"'")
				}
				return ft
			}
		}
		return TAny
	}
	c.errAt(ex.GetSpan(), "invalid assignment target")
	return vt
}

// MethodTypeOn returns the fn type for a method/builtin field on receiver type rt, or nil.
func (c *Checker) MethodTypeOn(rt *VType, name string) *VType {
	switch rt.Kind {
	case "struct":
		if info := c.Structs[rt.Name]; info != nil {
			if mt, ok := info.Methods[name]; ok {
				// substitute type args from receiver
				m := map[string]*VType{}
				for i, g := range info.Generics {
					if i < len(rt.TypeArgs) {
						m[g] = rt.TypeArgs[i]
					}
				}
				nt := FnType(append([]*VType{}, mt.Params...), SubstTypeVars(mt.Ret, m))
				nt.UserFn = mt.UserFn
				for i, p := range nt.Params {
					nt.Params[i] = SubstTypeVars(p, m)
				}
				return nt
			}
		}
		return nil
	case "list":
		elem := rt.Elem
		switch name {
		case "push", "append":
			return FnType([]*VType{elem}, rt)
		case "pop":
			return FnType(nil, elem)
		case "len":
			return FnType(nil, TInt)
		case "map":
			return FnType([]*VType{TAny}, ListOf(TAny))
		case "filter":
			return FnType([]*VType{TAny}, rt)
		case "reduce":
			return FnType([]*VType{TAny, TAny}, TAny)
		case "sum":
			return FnType(nil, elem)
		case "join":
			return FnType([]*VType{TString}, TString)
		case "contains":
			return FnType([]*VType{elem}, TBool)
		case "index":
			return FnType([]*VType{elem}, TInt)
		case "slice":
			return FnType([]*VType{TInt, TInt}, rt)
		case "split_at_mut":
			return FnType([]*VType{TInt}, TupleOf([]*VType{rt, rt}))
		case "reverse":
			return FnType(nil, rt)
		case "sort", "sorted":
			return FnType(nil, rt)
		case "first":
			return FnType(nil, elem)
		case "last":
			return FnType(nil, elem)
		case "tally":
			return FnType(nil, MapOf(elem, TInt))
		}
	case "string":
		switch name {
		case "upper":
			return FnType(nil, TString)
		case "lower":
			return FnType(nil, TString)
		case "trim", "trim_left", "ltrim", "trim_right", "rtrim":
			return FnType(nil, TString)
		case "split":
			return FnType([]*VType{TString}, ListOf(TString))
		case "join":
			return FnType([]*VType{TAny}, TString)
		case "contains":
			return FnType([]*VType{TString}, TBool)
		case "starts_with":
			return FnType([]*VType{TString}, TBool)
		case "ends_with":
			return FnType([]*VType{TString}, TBool)
		case "find":
			return FnType([]*VType{TString}, TInt)
		case "rfind":
			return FnType([]*VType{TString}, TInt)
		case "count":
			return FnType([]*VType{TString}, TInt)
		case "replace":
			return FnType([]*VType{TString, TString}, TString)
		case "len":
			return FnType(nil, TInt)
		case "chars":
			return FnType(nil, ListOf(TString))
		case "words":
			return FnType(nil, ListOf(TString))
		case "repeat":
			return FnType([]*VType{TInt}, TString)
		}
	case "map":
		switch name {
		case "len":
			return FnType(nil, TInt)
		case "keys":
			return FnType(nil, ListOf(rt.Key))
		case "values":
			return FnType(nil, ListOf(rt.Val))
		case "entries":
			return FnType(nil, ListOf(TupleOf([]*VType{rt.Key, rt.Val})))
		case "get":
			return FnType([]*VType{rt.Key}, OptionOf(rt.Val))
		case "has":
			return FnType([]*VType{rt.Key}, TBool)
		case "delete", "remove":
			return FnType([]*VType{rt.Key}, TBool)
		}
	case "fiber":
		switch name {
		case "join", "await", "wait":
			if rt.Elem != nil && rt.Elem.Kind == "void" {
				return FnType(nil, TNone) // the body produces no value
			}
			if rt.Elem != nil {
				return FnType(nil, rt.Elem)
			}
			return FnType(nil, TAny)
		case "done":
			return FnType(nil, TBool)
		}
	case "chan":
		switch name {
		case "close":
			return FnType(nil, TVoid)
		}
	case "listener":
		switch name {
		case "accept":
			return FnType(nil, &VType{Kind: "conn"})
		case "addr":
			return FnType(nil, TString)
		case "close":
			return FnType(nil, TVoid)
		}
	case "conn":
		switch name {
		case "read":
			return FnType([]*VType{TInt}, TString)
		case "read_line":
			return FnType(nil, TString)
		case "write":
			return FnType([]*VType{TString}, TInt)
		case "close":
			return FnType(nil, TVoid)
		}
	case "http-server":
		switch name {
		case "addr":
			return FnType(nil, TString)
		case "close":
			return FnType(nil, TVoid)
		}
	case "generator":
		switch name {
		case "next":
			return FnType(nil, OptionOf(rt.Elem))
		case "close":
			return FnType(nil, TVoid)
		}
	case "bigint":
		switch name {
		case "to_int":
			return FnType(nil, TInt)
		case "abs":
			return FnType(nil, rt)
		}
	case "decimal":
		switch name {
		case "to_int":
			return FnType(nil, TInt)
		case "abs":
			return FnType(nil, rt)
		}
	case "arena":
		switch name {
		case "alloc":
			return FnType([]*VType{TAny}, TAny)
		case "free":
			return FnType(nil, TVoid)
		}
	case "rawptr":
		switch name {
		case "get_u8", "get_u32":
			return FnType(nil, TInt)
		case "get_f64":
			return FnType(nil, TFloat)
		case "set_u8", "set_u32":
			return FnType([]*VType{TInt}, TInt)
		case "set_f64":
			return FnType([]*VType{TFloat}, TFloat)
		case "add":
			return FnType([]*VType{TInt}, rt)
		case "offset":
			return FnType(nil, TInt)
		case "base":
			return FnType(nil, &VType{Kind: "rawbuf"})
		case "remaining":
			return FnType(nil, TInt)
		}
	case "rawbuf":
		switch name {
		case "len":
			return FnType(nil, TInt)
		case "get":
			return FnType([]*VType{TInt}, TInt)
		case "set":
			return FnType([]*VType{TInt, TInt}, TInt)
		case "u16_at", "u32_at", "u64_at":
			return FnType([]*VType{TInt}, TInt)
		case "f64_at":
			return FnType([]*VType{TInt}, TFloat)
		case "put_u16", "put_u32", "put_u64":
			return FnType([]*VType{TInt, TInt}, TInt)
		case "put_f64":
			return FnType([]*VType{TInt, TFloat}, TFloat)
		case "slice":
			return FnType([]*VType{TInt, TInt}, rt)
		case "split_at_mut":
			return FnType([]*VType{TInt}, TupleOf([]*VType{rt, rt}))
		case "to_string":
			return FnType(nil, TString)
		case "append_str":
			return FnType([]*VType{TString}, rt)
		}
	case "fixedarray":
		switch name {
		case "len":
			return FnType(nil, TInt)
		case "get":
			return FnType([]*VType{TInt}, rt.Elem)
		case "set":
			return FnType([]*VType{TInt, rt.Elem}, rt.Elem)
		case "sum", "min", "max":
			return FnType(nil, rt.Elem)
		case "to_list":
			return FnType(nil, ListOf(rt.Elem))
		}
	case "array":
		var elemT *VType = TInt
		if rt.Name == "f64" {
			elemT = TFloat
		}
		switch name {
		case "len":
			return FnType(nil, TInt)
		case "get":
			return FnType([]*VType{TInt}, elemT)
		case "set":
			return FnType([]*VType{TInt, elemT}, elemT)
		case "push":
			return FnType([]*VType{elemT}, rt)
		case "sum", "min", "max":
			return FnType(nil, elemT)
		case "to_list":
			return FnType(nil, ListOf(elemT))
		case "split_at_mut":
			return FnType([]*VType{TInt}, TupleOf([]*VType{rt, rt}))
		}
	case "set":
		switch name {
		case "add":
			return FnType([]*VType{rt.Elem}, rt)
		case "remove", "has", "contains":
			return FnType([]*VType{rt.Elem}, TBool)
		case "len":
			return FnType(nil, TInt)
		case "is_empty":
			return FnType(nil, TBool)
		case "clear":
			return FnType(nil, rt)
		case "union", "intersect", "difference":
			return FnType([]*VType{rt}, rt)
		case "to_list":
			return FnType(nil, ListOf(rt.Elem))
		}
	case "regex":
		switch name {
		case "match":
			return FnType([]*VType{TString}, TBool)
		case "find":
			return FnType([]*VType{TString}, OptionOf(TString))
		case "find_all":
			return FnType([]*VType{TString}, ListOf(TString))
		case "groups":
			return FnType([]*VType{TString}, OptionOf(ListOf(TString)))
		case "replace":
			return FnType([]*VType{TString, TString}, TString)
		case "split":
			return FnType([]*VType{TString}, ListOf(TString))
		}
	case "datetime":
		switch name {
		case "format":
			return FnType([]*VType{TString}, TString)
		case "timestamp":
			return FnType(nil, TFloat)
		case "weekday":
			return FnType(nil, TInt)
		case "add_seconds":
			return FnType([]*VType{TAny}, rt)
		case "add_days":
			return FnType([]*VType{TInt}, rt)
		case "add_minutes", "add_hours":
			return FnType([]*VType{TAny}, rt)
		case "sub_seconds", "sub_minutes", "sub_hours":
			return FnType([]*VType{TAny}, rt)
		case "sub_days":
			return FnType([]*VType{TInt}, rt)
		case "diff_seconds":
			return FnType([]*VType{rt}, TFloat)
		case "format_rfc3339":
			return FnType(nil, TString)
		}
	case "option":
		switch name {
		case "unwrap":
			return FnType(nil, rt.Elem)
		case "unwrap_or":
			return FnType([]*VType{rt.Elem}, rt.Elem)
		case "is_some":
			return FnType(nil, TBool)
		case "is_none":
			return FnType(nil, TBool)
		case "map":
			return FnType([]*VType{TAny}, TAny)
		}
	case "result":
		switch name {
		case "unwrap":
			return FnType(nil, rt.Elem)
		case "is_ok":
			return FnType(nil, TBool)
		case "is_err":
			return FnType(nil, TBool)
		}
	}
	return nil
}

func (c *Checker) checkField(ex *FieldExpr, s *scope) *VType {
	prevSym, prevPath := c.fieldReadSym, c.fieldReadPath
	if c.fieldReadSym == nil && !ex.Optional {
		if fp := placeFieldPath(ex); fp != "" {
			if root, _, deref := placeRoot(ex); root != nil && !deref {
				if rsy, ok := s.lookup(root.Name); ok && (rsy.Typ == nil || rsy.Typ.Kind != "ref") && rsy.Typ != nil && rsy.Typ.Kind == "struct" {
					topField := fp
					if dot := strings.IndexByte(fp, '.'); dot >= 0 {
						topField = fp[:dot]
					}
					if rsy.Typ.StructFields != nil && rsy.Typ.StructFields[topField] != nil {
						c.fieldReadSym, c.fieldReadPath = rsy, fp
					}
				}
			}
		}
	}
	c.keepOptionRecv(ex)
	ot := c.checkExpr(ex.Obj, s)
	c.fieldReadSym, c.fieldReadPath = prevSym, prevPath
	if ex.Optional {
		// ?. on option<T> yields the field/method type of T (or none at runtime)
		if ot.Kind == "option" {
			inner := c.fieldTypeOn(ot.Elem, ex.Name, ex.GetSpan())
			if inner == nil {
				return TAny
			}
			// o?.f is none when o is none: a field of type T reads as T?
			if inner.Kind != "fn" && inner.Kind != "any" && inner.Kind != "typevar" && inner.Kind != "void" {
				return OptionOf(inner)
			}
			return inner
		}
		if ot.Kind == "any" {
			return TAny
		}
		// ?. on non-option: still allowed, type = field type
		return c.fieldTypeOn(ot, ex.Name, ex.GetSpan())
	}
	c.noteOptionMethod(ex, ot)
	return c.fieldTypeOn(ot, ex.Name, ex.GetSpan())
}

func (c *Checker) fieldTypeOn(ot *VType, name string, span Span) *VType {
	if ot == nil {
		return TAny
	}
	if ot.Kind == "ref" {
		ot = ot.Elem
	}
	switch ot.Kind {
	case "module":
		if ot.Members != nil {
			if mt, ok := ot.Members[name]; ok {
				return mt
			}
		}
		c.unknownModuleMember(ot, name, span)
		return TAny
	case "tuple":
		var idx int
		if _, err := fmt.Sscanf(name, "%d", &idx); err == nil && Itoa(idx) == name {
			if idx < 0 || idx >= len(ot.Params) {
				c.errAt(span, "tuple index %d out of range (tuple has %d elements)", idx, len(ot.Params))
				return TAny
			}
			return ot.Params[idx]
		}
		c.errAt(span, "tuple has no field '%s' (use .0, .1, ...)", name)
		return TAny
	case "enumtype":
		if info := c.Enums[ot.Name]; info != nil {
			fts, ok := info.Variants[name]
			if !ok {
				if hint := DidYouMean(name, info.VariantOrder); hint != "" {
					c.errAt(span, "enum %s has no variant '%s' (did you mean '%s'?)", ot.Name, name, hint)
				} else {
					c.errAt(span, "enum %s has no variant '%s'", ot.Name, name)
				}
				return TAny
			}
			enumT := &VType{Kind: "enum", Name: ot.Name}
			if len(info.Generics) > 0 {
				for _, g := range info.Generics {
					enumT.TypeArgs = append(enumT.TypeArgs, &VType{Kind: "typevar", Name: g})
				}
			}
			if len(fts) == 0 {
				return enumT
			}
			return FnType(fts, enumT)
		}
		return TAny
	case "enum":
		if info := c.Enums[ot.Name]; info != nil {
			if mt, ok := info.Methods[name]; ok {
				if len(info.Generics) > 0 && len(ot.TypeArgs) > 0 {
					m := map[string]*VType{}
					for i, g := range info.Generics {
						if i < len(ot.TypeArgs) {
							m[g] = ot.TypeArgs[i]
						}
					}
					nt := FnType(append([]*VType{}, mt.Params...), SubstTypeVars(mt.Ret, m))
					nt.UserFn = mt.UserFn
					for i, p := range nt.Params {
						nt.Params[i] = SubstTypeVars(p, m)
					}
					return nt
				}
				return mt
			}
			var cands []string
			for mn := range info.Methods {
				cands = append(cands, mn)
			}
			if hint := DidYouMean(name, cands); hint != "" {
				c.errAt(span, "enum %s has no method '%s' (did you mean '%s'?)", ot.Name, name, hint)
			} else {
				c.errAt(span, "enum %s has no method '%s'", ot.Name, name)
			}
		}
		return TAny
	case "struct":
		if ot.StructAny {
			return TAny
		}
		if mt := c.MethodTypeOn(ot, name); mt != nil {
			return mt
		}
		if ot.StructFields != nil {
			if ft, ok := ot.StructFields[name]; ok {
				if len(ot.TypeArgs) > 0 {
					if info := c.Structs[ot.Name]; info != nil {
						m := map[string]*VType{}
						for i, g := range info.Generics {
							if i < len(ot.TypeArgs) {
								m[g] = ot.TypeArgs[i]
							}
						}
						// substitute the declared field type: StructFields may
						// already be in terms of another instantiation's
						// parameters (Pair<B, A> inside impl Pair<A, B>)
						if dt, ok2 := info.Fields[name]; ok2 {
							ft = dt
						}
						return SubstTypeVars(ft, m)
					}
				}
				return ft
			}
		}
		var cands []string
		for fn := range ot.StructFields {
			cands = append(cands, fn)
		}
		if info := c.Structs[ot.Name]; info != nil {
			for mn := range info.Methods {
				cands = append(cands, mn)
			}
		}
		if hint := DidYouMean(name, cands); hint != "" {
			c.errAt(span, "struct %s has no field or method '%s' (did you mean '%s'?)", ot.Name, name, hint)
		} else {
			c.errAt(span, "struct %s has no field or method '%s'", ot.Name, name)
		}
		return TAny
	case "datetime":
		switch name {
		case "year", "month", "day", "hour", "minute", "second":
			return TInt
		}
		if mt := c.MethodTypeOn(ot, name); mt != nil {
			return mt
		}
		c.errBuiltinMember(ot, name, span)
		return TAny
	case "generator":
		if name == "next" {
			return FnType(nil, OptionOf(ot.Elem))
		}
		if mt := c.MethodTypeOn(ot, name); mt != nil {
			return mt
		}
		c.errBuiltinMember(ot, name, span)
		return TAny
	case "http-request":
		switch name {
		case "method", "path", "body":
			return TString
		case "headers":
			return MapOf(TString, TString)
		}
		c.errBuiltinMember(ot, name, span)
		return TAny
	case "http-response":
		switch name {
		case "status":
			return TInt
		case "body":
			return TString
		case "proto":
			return TString
		case "headers":
			return MapOf(TString, TString)
		}
		c.errBuiltinMember(ot, name, span)
		return TAny
	case "option":
		if mt := c.MethodTypeOn(ot, name); mt != nil {
			return mt
		}
		c.errAt(span, "cannot access '%s' on optional type %s (use '?.' or unwrap first)", name, ot)
		return TAny
	case "list", "string", "map", "fiber", "chan", "result", "set", "regex", "listener", "conn", "http-server", "bigint", "decimal", "array", "rawbuf", "fixedarray", "rawptr", "arena":
		if ot.Kind == "list" && name == "tally" && ot.Elem != nil {
			switch ot.Elem.Kind {
			case "int", "string", "bool", "any", "typevar":
			default:
				c.errAt(span, "tally() needs a list of int, string or bool, got %s", ot)
			}
		}
		if mt := c.MethodTypeOn(ot, name); mt != nil {
			return mt
		}
		c.errBuiltinMember(ot, name, span)
		return TAny
	case "cptr":
		if mt := CptrMethodType(name); mt != nil {
			return mt
		}
		c.errAt(span, "%s has no method '%s' (C pointers have is_null() and addr())", ot, name)
		return TAny
	case "any", "typevar":
		return TAny
	}
	return TAny
}

func BuiltinMemberNames(kind string) []string {
	switch kind {
	case "list":
		return []string{"push", "append", "pop", "len", "map", "filter", "reduce", "sum", "join", "contains", "index", "slice", "split_at_mut", "reverse", "sort", "sorted", "first", "last", "tally"}
	case "chan":
		return []string{"close"}
	case "string":
		return []string{"upper", "lower", "trim", "trim_left", "ltrim", "trim_right", "rtrim", "split", "join", "contains", "starts_with", "ends_with", "replace", "len", "chars", "repeat", "find", "rfind", "count", "words"}
	case "map":
		return []string{"len", "keys", "values", "entries", "get", "has", "delete", "remove"}
	case "option":
		return []string{"unwrap", "unwrap_or", "is_some", "is_none", "map"}
	case "result":
		return []string{"unwrap", "is_ok", "is_err"}
	case "set":
		return []string{"add", "remove", "has", "contains", "len", "is_empty", "clear", "union", "intersect", "difference", "to_list"}
	case "regex":
		return []string{"match", "find", "find_all", "groups", "replace", "split"}
	case "fiber":
		return []string{"join", "await", "wait", "done"}
	case "listener":
		return []string{"accept", "addr", "close"}
	case "conn":
		return []string{"read", "read_line", "write", "close"}
	case "http-server":
		return []string{"addr", "close"}
	case "generator":
		return []string{"next", "close"}
	case "bigint", "decimal":
		return []string{"to_int", "abs"}
	case "arena":
		return []string{"alloc", "free"}
	case "rawptr":
		return []string{"get_u8", "get_u32", "get_f64", "set_u8", "set_u32", "set_f64", "add", "offset", "base", "remaining"}
	case "rawbuf":
		return []string{"len", "get", "set", "u16_at", "u32_at", "u64_at", "f64_at", "put_u16", "put_u32", "put_u64", "put_f64", "slice", "to_string", "append_str"}
	case "fixedarray":
		return []string{"len", "get", "set", "sum", "min", "max", "to_list"}
	case "array":
		return []string{"len", "get", "set", "push", "sum", "min", "max", "to_list", "split_at_mut"}
	case "datetime":
		return []string{"year", "month", "day", "hour", "minute", "second", "format", "timestamp", "weekday", "add_seconds", "add_minutes", "add_hours", "add_days", "sub_seconds", "sub_minutes", "sub_hours", "sub_days", "diff_seconds", "format_rfc3339"}
	case "http-request":
		return []string{"method", "path", "body", "headers"}
	case "http-response":
		return []string{"status", "body", "headers", "proto"}
	}
	return nil
}

func (c *Checker) errBuiltinMember(ot *VType, name string, span Span) {
	if hint := DidYouMean(name, BuiltinMemberNames(ot.Kind)); hint != "" {
		c.errAt(span, "%s has no method '%s' (did you mean '%s'?)", ot, name, hint)
		return
	}
	c.errAt(span, "%s has no method '%s'", ot, name)
}

func (c *Checker) checkCall(ex *CallExpr, s *scope) *VType {
	c.noteFiberJoin(ex, s)
	// Special: struct construction  Name(...)
	if ve, ok := ex.Fn.(*VarExpr); ok {
		if info, isStruct := c.Structs[ve.Name]; isStruct {
			if sy, inScope := s.lookup(ve.Name); inScope && sy.Typ != nil && sy.Typ.Kind == "structtype" {
				c.recordResolved(ve, sy) // semantic edits: construction-site reference
			}
			if _, inScope := s.lookup(ve.Name); !inScope {
				c.unqualifiedModuleCtor(ve)
			}
			if _, shadowed := s.lookup(ve.Name); shadowed {
				// unless the binding is the structtype marker, fall through to normal call
				if sy, _ := s.lookup(ve.Name); sy != nil && sy.Typ.Kind != "structtype" {
					// user function shadows struct name — normal path
					goto normalCall
				}
			}
			return c.checkStructConstruction(ex, info, s)
		}
		if ve.Name == "some" || ve.Name == "Some" {
			// only if not shadowed by user
			if sy, found := s.lookup(ve.Name); !found || sy.Builtin {
				var at *VType = TAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				c.setCallMoves(ex)
				return OptionOf(at)
			}
		}
		if ve.Name == "ok" || ve.Name == "Ok" {
			if sy, found := s.lookup(ve.Name); !found || sy.Builtin {
				var at *VType = TAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				c.setCallMoves(ex)
				return ResultOf(at, TAny)
			}
		}
		if ve.Name == "err" || ve.Name == "Err" {
			if sy, found := s.lookup(ve.Name); !found || sy.Builtin {
				var at *VType = TAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				c.setCallMoves(ex)
				return ResultOf(TAny, at)
			}
		}
	}
normalCall:
	// method calls: adjust self param expectation
	recvType, isMethod := unknownType(), false
	var calleeT *VType
	var methodDecl *FnDecl
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		c.keepOptionRecv(fe)
		recvType = c.checkExpr(fe.Obj, s)
		if fe.Optional && recvType.Kind == "option" && recvType.Elem != nil {
			// o?.m(...) calls T's method on a present o
			recvType = recvType.Elem
			if c.optCalls == nil {
				c.optCalls = map[*CallExpr]bool{}
			}
			c.optCalls[ex] = true
		}
		if recvType.Kind == "ref" && !recvType.Mutable {
			switch fe.Name {
			case "push", "pop", "sort", "delete", "set", "insert", "remove", "clear", "add":
				c.errAt(ex.GetSpan(), "cannot call mutating method '%s' through immutable reference '%s'", fe.Name, recvType)
			}
		}
		unwrappedRecv := recvType
		if unwrappedRecv.Kind == "ref" {
			unwrappedRecv = unwrappedRecv.Elem
		}
		if BuiltinMutates(unwrappedRecv, fe.Name) {
			c.checkPlaceMutation(fe.Obj, s, ex.GetSpan(), "call mutating method '"+fe.Name+"' on")
			c.noteMutation(fe.Obj, s, ex.GetSpan(), mutMethod, fe.Name)
		} else if (unwrappedRecv.Kind == "any" || unwrappedRecv.Kind == "typevar") && c.userMethodMutates(fe.Name) {
			// the receiver's type is not known here, but a struct declares a
			// self-modifying method of this Name: treat the call as one
			c.noteMutation(fe.Obj, s, ex.GetSpan(), mutMethod, fe.Name)
		}
		if unwrappedRecv.Kind == "struct" && !unwrappedRecv.StructAny {
			methodDecl = c.MethodDecls[unwrappedRecv.Name][fe.Name]
		}
		if methodDecl != nil {
			c.noteFnUse(methodDecl, fe.Name, nil, s, ex.GetSpan())
			if fe.Name != "drop" && c.ParamMutated(methodDecl, 0) {
				// a user method that modifies `self` follows the rules of the
				// built-in mutating methods
				if recvType.Kind == "ref" && !recvType.Mutable {
					c.errAt(ex.GetSpan(), "cannot call mutating method '%s' through immutable reference '%s' (it modifies self)", fe.Name, recvType)
				}
				c.checkPlaceMutation(fe.Obj, s, ex.GetSpan(), "call mutating method '"+fe.Name+"' on")
				c.noteMutation(fe.Obj, s, ex.GetSpan(), mutMethod, fe.Name)
			}
		}
		isMethod = true
		if !fe.Optional {
			c.noteOptionMethod(fe, unwrappedRecv)
		}
		calleeT = c.fieldTypeOn(recvType, fe.Name, fe.GetSpan())
		// MethodTypeOn includes self as first param for struct/enum methods; drop it for arg checking
		if (unwrappedRecv.Kind == "struct" || unwrappedRecv.Kind == "enum") && calleeT != nil && calleeT.Kind == "fn" && len(calleeT.Params) > 0 {
			// first param is self (types line up since fnSigOfDecl keeps self param)
			nt := FnType(calleeT.Params[1:], calleeT.Ret)
			nt.UserFn = calleeT.UserFn
			calleeT = nt
		}
		// struct construction via field, e.g. util.Vec(x: 1, y: 2)
		if calleeT != nil && calleeT.Kind == "structtype" {
			if info := c.Structs[calleeT.Name]; info != nil {
				return c.checkStructConstruction(ex, info, s)
			}
		}
		_ = recvType
	} else {
		if lit, isLit := ex.Fn.(*FnExpr); isLit {
			// immediately invoked closure: collect what its body shares/returns
			if c.inlineSums == nil {
				c.inlineSums = map[*FnExpr]*fnSummary{}
			}
			sm := newSummary()
			c.inlineSums[lit] = sm
			c.sbNext = &sbRequest{sum: sm, inline: true}
		}
		calleeT = c.checkExpr(ex.Fn, s)
		c.sbNext = nil
	}
	// arena.alloc preserves the element type: arena.alloc(x) has x's type
	if fe, isField := ex.Fn.(*FieldExpr); isField && fe.Name == "alloc" && len(ex.Args) == 1 {
		if ve, ok := fe.Obj.(*VarExpr); ok {
			if sy, ok2 := s.lookup(ve.Name); ok2 && sy.isArena {
				return c.checkExpr(ex.Args[0], s)
			}
		}
	}
	// Check args, inferring callback parameter types for map / filter / reduce when known.
	argTypes := make([]*VType, len(ex.Args))
	checkedArg := make([]bool, len(ex.Args))
	checkWithHints := func(idx int, hints []*VType) {
		if idx < 0 || idx >= len(ex.Args) || checkedArg[idx] {
			return
		}
		checkedArg[idx] = true
		if _, isFn := ex.Args[idx].(*FnExpr); isFn && len(hints) > 0 {
			prev := c.fnParamHints
			c.fnParamHints = hints
			argTypes[idx] = c.checkExpr(ex.Args[idx], s)
			c.fnParamHints = prev
			return
		}
		argTypes[idx] = c.checkExpr(ex.Args[idx], s)
	}
	elemOfSeq := func(seq *VType) *VType {
		if seq == nil {
			return nil
		}
		if seq.Kind == "ref" {
			seq = seq.Elem
		}
		switch seq.Kind {
		case "list", "option":
			return seq.Elem
		case "array":
			if seq.Name == "f64" {
				return TFloat
			}
			return TInt
		}
		return nil
	}
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		if elemT := elemOfSeq(recvType); elemT != nil {
			switch fe.Name {
			case "map", "filter":
				if len(ex.Args) >= 1 {
					checkWithHints(0, []*VType{elemT})
				}
			case "reduce":
				if len(ex.Args) >= 2 && recvType.Kind != "option" {
					checkWithHints(1, nil)
					checkWithHints(0, []*VType{argTypes[1], elemT})
				}
			}
		}
	} else if ve, ok := ex.Fn.(*VarExpr); ok {
		if sy, found := s.lookup(ve.Name); found && sy.Builtin && (ve.Name == "map" || ve.Name == "filter" || ve.Name == "reduce") && len(ex.Args) >= 2 {
			checkWithHints(0, nil)
			if elemT := elemOfSeq(argTypes[0]); elemT != nil {
				switch ve.Name {
				case "map", "filter":
					checkWithHints(1, []*VType{elemT})
				case "reduce":
					if len(ex.Args) >= 3 {
						checkWithHints(2, nil)
						checkWithHints(1, []*VType{argTypes[2], elemT})
					} else {
						checkWithHints(1, []*VType{TAny, elemT})
					}
				}
			}
		}
	}
	// A generic function taking a callback (fn apply<T, U>(xs: list<T>,
	// f: fn(T) -> U)): bind the type parameters from the other arguments
	// first, then type an untyped lambda (x => x * 2) with them.
	if calleeT != nil && calleeT.Kind == "fn" && !calleeT.Variadic && len(calleeT.Params) == len(ex.Args) && HasTypeVar(calleeT) {
		hasLambda := false
		for _, a := range ex.Args {
			if _, isFn := a.(*FnExpr); isFn {
				hasLambda = true
			}
		}
		if hasLambda {
			binds := map[string]*VType{}
			for i, a := range ex.Args {
				if _, isFn := a.(*FnExpr); isFn {
					continue
				}
				checkWithHints(i, nil)
				BindTypeVars(calleeT.Params[i], c.refinedType(a, argTypes[i]), binds)
			}
			for i, a := range ex.Args {
				fx, isFn := a.(*FnExpr)
				pt := calleeT.Params[i]
				if !isFn || pt == nil || pt.Kind != "fn" || len(pt.Params) != len(fx.Params) {
					continue
				}
				hints := make([]*VType, len(pt.Params))
				known := true
				for j, p := range pt.Params {
					hints[j] = SubstTypeVarsDeep(p, binds)
					if HasTypeVar(hints[j]) || !IsConcrete(hints[j]) {
						known = false
					}
				}
				if known {
					checkWithHints(i, hints)
				}
			}
		}
	}
	for i := range ex.Args {
		checkWithHints(i, nil)
	}
	if fe, ok := ex.Fn.(*FieldExpr); ok && calleeT != nil && calleeT.Kind == "fn" {
		ur := recvType
		if ur != nil && ur.Kind == "ref" {
			ur = ur.Elem
		}
		if ur != nil && (ur.Kind == "list" || ur.Kind == "array") && len(argTypes) >= 1 {
			switch fe.Name {
			case "map":
				if argTypes[0].Kind == "fn" && argTypes[0].Ret != nil && argTypes[0].Ret.Kind != "void" && argTypes[0].Ret.Kind != "any" {
					calleeT = FnType(calleeT.Params, ListOf(argTypes[0].Ret))
				}
			case "reduce":
				if len(argTypes) >= 2 {
					rt := argTypes[1]
					if argTypes[0].Kind == "fn" && argTypes[0].Ret != nil && argTypes[0].Ret.Kind != "void" && argTypes[0].Ret.Kind != "any" {
						rt = argTypes[0].Ret
					}
					if rt != nil && rt.Kind != "void" {
						calleeT = FnType(calleeT.Params, rt)
					}
				}
			}
		} else if ur != nil && ur.Kind == "option" && fe.Name == "map" && len(argTypes) >= 1 {
			if argTypes[0].Kind == "fn" && argTypes[0].Ret != nil && argTypes[0].Ret.Kind != "void" && argTypes[0].Ret.Kind != "any" {
				calleeT = FnType(calleeT.Params, OptionOf(argTypes[0].Ret))
			}
		}
	}
	// Check simultaneous conflicting borrows across call arguments (XOR aliasing rule)
	c.checkArgAliasing(ex.Args, true, "call", s)
	// a reference stored into a container makes the container hold that borrow
	if fe, ok := ex.Fn.(*FieldExpr); ok && storingMethods[fe.Name] {
		for _, a := range ex.Args {
			c.checkLoopStore(fe.Obj, a, s, a.GetSpan())
			c.storeRefsInto(fe.Obj, a, s, ex.GetSpan())
		}
		if methodDecl == nil {
			c.setCallMoves(ex) // the container takes ownership of what it stores
		}
	}
	// arguments passed in a parameter position the callee mutates in place
	if calleeDecl, off := c.calleeDecl(ex, s); calleeDecl != nil {
		for i, a := range ex.Args {
			if c.ParamMutated(calleeDecl, i+off) {
				c.noteMutation(a, s, a.GetSpan(), mutArg, calleeDecl.Name)
			}
		}
	}
	// Usage-based element type inference for unannotated `let xs = []` via `xs.push(v)` / `xs.append(v)`
	if fe, ok := ex.Fn.(*FieldExpr); ok && (fe.Name == "push" || fe.Name == "append") && len(argTypes) == 1 {
		if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
			if sy, ok3 := s.lookup(ve.Name); ok3 && sy.inferredList && sy.Typ != nil && sy.Typ.Kind == "list" {
				at := argTypes[0]
				if at != nil && at.Kind != "any" && at.Kind != "none" {
					if sy.inferredEmpty {
						sy.Typ.Elem = at
						sy.inferredEmpty = false
					} else if !c.compatibleT(sy.Typ.Elem, at) {
						sy.Typ.Elem = Unify(sy.Typ.Elem, at)
					}
					if sy.initExpr != nil && c.types != nil {
						c.types[sy.initExpr] = sy.Typ
					}
					calleeT = FnType([]*VType{sy.Typ.Elem}, sy.Typ)
				}
			}
		}
	}
	// builtin special-cases by name (when callee is plain var and builtin)
	if ve, ok := ex.Fn.(*VarExpr); ok {
		if sy, found := s.lookup(ve.Name); found && sy.Builtin {
			return c.checkBuiltinCall(ve.Name, argTypes, ex, s)
		}
	}
	if calleeT == nil {
		return TAny
	}
	if calleeT.Kind == "structtype" {
		return TAny // field-access construction handled earlier; unknown struct
	}
	if calleeT.Kind != "fn" && calleeT.Kind != "any" && calleeT.Kind != "typevar" {
		c.errAt(ex.GetSpan(), "cannot call value of type %s", calleeT)
		return TAny
	}
	if calleeT.Kind == "fn" {
		// a source-declared function's parameter list is exact, even when empty
		if !calleeT.Variadic && (len(calleeT.Params) > 0 || (calleeT.UserFn && len(argTypes) > 0)) {
			if len(argTypes) != len(calleeT.Params) {
				// methods on slices etc have params possibly 0; only enforce when params known non-variadic
				// (builtin sigs with TAny params of length 1 are enforced too — desired)
				c.errAt(ex.GetSpan(), "expected %d argument(s), got %d", len(calleeT.Params), len(argTypes))
			} else {
				for i, at := range argTypes {
					pt := calleeT.Params[i]
					at = c.refinedType(ex.Args[i], at)
					if pt.Kind != "any" && pt.Kind != "typevar" && !c.compatibleT(pt, at) {
						c.errAt(ex.Args[i].GetSpan(), "argument %d: expected %s, got %s", i+1, pt, at)
					} else if calleeT.UserFn {
						c.noteDynBoundary(ex.Args[i], at, pt)
					}
				}
			}
		}
		_ = isMethod
		// generic call: bind type parameters from the arguments, require the
		// bindings to agree, and substitute them into the return type
		if !calleeT.Variadic && len(argTypes) == len(calleeT.Params) && HasTypeVar(calleeT) {
			binds := map[string]*VType{}
			for i, at := range argTypes {
				at = c.refinedType(ex.Args[i], at)
				if tv, a, b := BindTypeVars(calleeT.Params[i], at, binds); tv != "" {
					c.errAt(ex.Args[i].GetSpan(), "conflicting types for generic parameter %s: %s and %s", tv, a, b)
					return TAny
				}
			}
			if len(binds) > 0 {
				conc := SubstTypeVarsDeep(calleeT.Ret, binds)
				c.noteRefined(ex, conc)
				if calleeT.Ret != nil && calleeT.Ret.Kind == "enum" {
					return conc
				}
				if calleeT.Ret != nil && HasTypeVar(calleeT.Ret) && !HasTypeVar(conc) && IsConcrete(conc) {
					// the result is fully determined by the arguments: give
					// it its concrete type (T -> int, Pair<A, B> ->
					// Pair<int, string> with typed fields and methods)
					if conc.Kind == "struct" && len(conc.TypeArgs) > 0 {
						return c.withStructFields(conc)
					}
					return conc
				}
			}
		}
		if calleeT.NoValue {
			c.noteRefined(ex, TVoid)
		}
		return calleeT.Ret
	}
	return TAny
}

func unknownType() *VType { return TAny }

func (c *Checker) checkStructConstruction(ex *CallExpr, info *structInfo, s *scope) *VType {
	// generic type args from named/positional args: map typevars by field declared types
	// simple approach: check each provided arg against declared field type (typevar -> any ok)
	seenTypeVars := map[string]*VType{}
	c.setCallMoves(ex) // a struct takes ownership of its field values
	// Arguments fill fields exactly as at run time: a named argument fills its
	// field; a positional one fills the next unfilled field in declaration order.
	filled := map[string]bool{}
	posIdx := 0
	for i, a := range ex.Args {
		at := c.checkExpr(a, s)
		fname := ""
		if i < len(ex.ArgNames) {
			fname = ex.ArgNames[i]
		}
		if fname != "" {
			if _, ok := info.Fields[fname]; !ok {
				if hint := DidYouMean(fname, info.FieldOrder); hint != "" {
					c.errAt(a.GetSpan(), "struct %s has no field '%s' (did you mean '%s'?)", info.Name, fname, hint)
				} else {
					c.errAt(a.GetSpan(), "struct %s has no field '%s'", info.Name, fname)
				}
				continue
			}
			if filled[fname] {
				c.errAt(a.GetSpan(), "duplicate field '%s' in %s construction", fname, info.Name)
				continue
			}
		} else {
			for posIdx < len(info.FieldOrder) && filled[info.FieldOrder[posIdx]] {
				posIdx++
			}
			if posIdx >= len(info.FieldOrder) {
				if len(info.FieldOrder) > 0 || len(info.Fields) == 0 {
					c.errAt(a.GetSpan(), "too many arguments for struct %s: it has %d field(s)", info.Name, len(info.FieldOrder))
				}
				break
			}
			fname = info.FieldOrder[posIdx]
		}
		filled[fname] = true
		ft := info.Fields[fname]
		if ft == nil {
			continue
		}
		if len(info.Generics) > 0 && HasTypeVar(ft) {
			if tv, ca, cb := BindTypeVars(ft, at, seenTypeVars); tv != "" {
				c.errAt(a.GetSpan(), "conflicting types for generic parameter %s: %s and %s", tv, ca, cb)
			} else {
				substFt := SubstTypeVarsDeep(ft, seenTypeVars)
				if !c.compatibleT(substFt, at) {
					c.errAt(a.GetSpan(), "field '%s': expected %s, got %s", fname, substFt, at)
				}
			}
		} else if !c.compatibleT(ft, at) {
			c.errAt(a.GetSpan(), "field '%s': expected %s, got %s", fname, ft, at)
		}
	}
	var missing []string
	for _, fname := range info.FieldOrder {
		if !filled[fname] {
			missing = append(missing, "'"+fname+"'")
		}
	}
	if len(missing) > 0 {
		c.errAt(ex.GetSpan(), "missing field(s) %s in %s construction", strings.Join(missing, ", "), info.Name)
	}
	c.checkArgAliasing(ex.Args, false, "struct literal", s)
	var typeArgs []*VType
	substMap := map[string]*VType{}
	for _, g := range info.Generics {
		if tv, ok := seenTypeVars[g]; ok {
			typeArgs = append(typeArgs, tv)
			substMap[g] = tv
		} else {
			typeArgs = append(typeArgs, TAny)
		}
	}
	fields := info.Fields
	if len(info.Generics) > 0 && len(substMap) > 0 {
		fields = make(map[string]*VType, len(info.Fields))
		for k, ft := range info.Fields {
			fields[k] = SubstTypeVars(ft, substMap)
		}
	}
	return &VType{Kind: "struct", Name: info.Name, TypeArgs: typeArgs, StructFields: fields, FieldOrder: info.FieldOrder}
}

func (c *Checker) checkBuiltinCall(name string, argTypes []*VType, ex *CallExpr, s *scope) *VType {
	one := func() *VType {
		if len(argTypes) > 0 {
			return argTypes[0]
		}
		return TAny
	}
	switch name {
	case "print", "eprint":
		return TVoid
	case "len":
		return TInt
	case "str", "__vanta_str":
		return TString
	case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64",
		"wrapping_add", "wrapping_sub", "wrapping_mul":
		return TInt
	case "float":
		return TFloat
	case "bigint":
		return &VType{Kind: "bigint"}
	case "decimal":
		return &VType{Kind: "decimal"}
	case "cptr":
		if len(argTypes) == 1 && !Compatible(TInt, argTypes[0]) {
			c.errAt(ex.GetSpan(), "cptr() takes an int address, got %s", argTypes[0])
		}
		return TCPtr
	case "bool":
		return TBool
	case "type":
		return TString
	case "abs":
		at := one()
		if at.Kind == "int" || at.Kind == "float" || at.Kind == "bigint" || at.Kind == "decimal" {
			return at
		}
		return TAny
	case "memo_stats":
		return MapOf(TString, TInt)
	case "memo_clear":
		return TVoid
	case "min", "max", "dbg", "copy":
		if len(argTypes) > 0 {
			return argTypes[0]
		}
		return TAny
	case "sum":
		at := one()
		if at.Kind == "list" {
			return at.Elem
		}
		return TAny
	case "__range", "__range_incl", "range":
		return ListOf(TInt)
	case "__make_chan":
		if ex.ChanElem != nil {
			return ChanOf(c.ResolveType(ex.ChanElem))
		}
		return ChanOf(TAny)
	case "some", "Some":
		return OptionOf(one())
	case "ok", "Ok":
		return ResultOf(one(), TAny)
	case "err", "Err":
		return ResultOf(TAny, one())
	case "map":
		if len(argTypes) >= 2 && argTypes[1] != nil && argTypes[1].Kind == "fn" && argTypes[1].Ret != nil && argTypes[1].Ret.Kind != "void" {
			return ListOf(argTypes[1].Ret)
		}
		if len(argTypes) >= 1 {
			return ListOf(TAny)
		}
		return TAny
	case "filter":
		if len(argTypes) >= 1 {
			return argTypes[0]
		}
		return TAny
	case "reduce":
		if len(argTypes) >= 2 && argTypes[1] != nil && argTypes[1].Kind == "fn" && argTypes[1].Ret != nil && argTypes[1].Ret.Kind != "void" && argTypes[1].Ret.Kind != "any" {
			return argTypes[1].Ret
		}
		if len(argTypes) >= 3 {
			return argTypes[2]
		}
		return TAny
	case "sorted":
		return one()
	case "keys":
		at := one()
		if at.Kind == "map" {
			return ListOf(at.Key)
		}
		return ListOf(TAny)
	case "values":
		at := one()
		if at.Kind == "map" {
			return ListOf(at.Val)
		}
		return ListOf(TAny)
	case "enumerate":
		at := one()
		if at.Kind == "list" && at.Elem != nil {
			return ListOf(TupleOf([]*VType{TInt, at.Elem}))
		}
		return ListOf(TupleOf([]*VType{TInt, TAny}))
	case "zip":
		var e1, e2 *VType = TAny, TAny
		if len(argTypes) >= 1 && argTypes[0].Kind == "list" && argTypes[0].Elem != nil {
			e1 = argTypes[0].Elem
		}
		if len(argTypes) >= 2 && argTypes[1].Kind == "list" && argTypes[1].Elem != nil {
			e2 = argTypes[1].Elem
		}
		return ListOf(TupleOf([]*VType{e1, e2}))
	case "contains":
		return TBool
	case "push":
		if len(argTypes) >= 1 {
			return argTypes[0]
		}
		return TAny
	case "pop":
		at := one()
		if at.Kind == "list" {
			return at.Elem
		}
		return TAny
	case "join":
		return TString
	case "split":
		return ListOf(TString)
	case "assert", "assert_eq", "assert_ne":
		if name == "assert" {
			c.checkAssertCond(argTypes, ex)
		}
		return TVoid
	case "exit":
		return TVoid
	case "input":
		return TString
	case "args":
		return ListOf(TString)
	}
	return TAny
}

// ---------- Match ----------

func (c *Checker) checkMatch(ex *MatchExpr, s *scope) *VType {
	st := c.checkExpr(ex.Scr, s)
	var result *VType
	savedPatRefs := c.patRefs
	scrRefs := c.refsOf(ex.Scr)
	movedBefore := c.snapMoved()
	var movedAfter, movedDiverged map[*sym]Span
	fallsThrough := false
	// who owns what the patterns bind? A temporary scrutinee is consumed by the
	// match; a move-only variable matched directly is moved into its bindings;
	// anything else (an element, a field, a copyable aggregate) keeps ownership,
	// so move-only bindings can only be used in place.
	savedNoMove, savedBinds := c.patNoMove, c.patMoveBinds
	scrMovable := false
	c.patNoMove = false
	if root, direct, _ := placeRoot(ex.Scr); root != nil {
		if rsy, ok := s.lookup(root.Name); ok && isValueSym(rsy) {
			scrMovable = direct && c.isMoveType(rsy.Typ) && !rsy.noMove
			c.patNoMove = !scrMovable
		}
	}
	c.patMoveBinds = 0
	defer func() { c.patNoMove, c.patMoveBinds = savedNoMove, savedBinds }()
	var armFns []*sbTarget
	for _, arm := range ex.Arms {
		armScope := newScope(s)
		c.moved = unionMoved(movedBefore, nil)
		c.patRefs = scrRefs
		savedPatAlias := c.patAlias
		c.patAlias = c.aliasOf(ex.Scr)
		for _, pat := range arm.Patterns {
			c.checkPatternNames(pat)
			c.bindPattern(pat, st, armScope)
		}
		c.patAlias = savedPatAlias
		c.patRefs = savedPatRefs
		if arm.Guard != nil {
			gt := c.checkExpr(arm.Guard, armScope)
			if gt.Kind != "bool" && gt.Kind != "any" && gt.Kind != "typevar" {
				c.errAt(arm.Guard.GetSpan(), "match guard must be bool, got %s", gt)
			}
		}
		bt := c.checkExpr(arm.Body, armScope)
		armFns = mergeFnTargets(armFns, c.fnTargetsOf(arm.Body, armScope))
		// merge move state across arms; an arm that never falls through
		// (return/break/continue/throw) contributes nothing
		if exprDiverges(arm.Body) {
			movedDiverged = unionMoved(movedDiverged, c.moved)
		} else {
			fallsThrough = true
			movedAfter = unionMoved(movedAfter, c.moved)
		}
		if result == nil {
			result = bt
		} else {
			result = Unify(result, bt)
		}
	}
	if len(ex.Arms) == 0 {
		c.moved = movedBefore
	} else if fallsThrough {
		c.moved = movedAfter
	} else {
		c.moved = movedDiverged
	}
	if scrMovable && c.patMoveBinds > 0 {
		c.markMovedExpr(ex.Scr, s) // the bindings took the value
	}
	c.recordExprFnTargets(ex, armFns)
	c.checkExhaustive(ex, st)
	if result == nil {
		return TVoid
	}
	return result
}

// patIrrefutable: the pattern matches every value of its type.
func patIrrefutable(p Pattern) bool {
	switch pp := p.(type) {
	case *PatWildcard, *PatVar:
		return true
	case *PatTuple:
		for _, el := range pp.Elems {
			if !patIrrefutable(el) {
				return false
			}
		}
		return true
	case *PatStruct:
		for _, f := range pp.Fields {
			if f.Pat != nil && !patIrrefutable(f.Pat) {
				return false
			}
		}
		return true
	}
	return false
}

// patsCover reports whether the patterns together match every value of type
// t. It is conservative: when it cannot prove coverage it answers false.
// missing (if non-nil) collects a description of what is not covered.
func (c *Checker) patsCover(t *VType, pats []Pattern, missing *[]string, depth int) bool {
	for _, p := range pats {
		if patIrrefutable(p) {
			return true
		}
	}
	if t == nil || depth > 8 {
		return false
	}
	if t.Kind == "ref" && t.Elem != nil {
		t = t.Elem
	}
	note := func(m string) {
		if missing != nil {
			*missing = append(*missing, m)
		}
	}
	switch t.Kind {
	case "enum":
		info := c.Enums[t.Name]
		if info == nil {
			return false
		}
		ok := true
		for _, vname := range info.VariantOrder {
			var rows [][]Pattern
			seen := false
			for _, p := range pats {
				if pe, isEnum := p.(*PatEnum); isEnum && pe.EnumName == t.Name && pe.Variant == vname {
					seen = true
					rows = append(rows, pe.Args)
				}
			}
			fts := info.Variants[vname]
			if !seen || (len(fts) > 0 && !c.rowsCover(fts, rows, depth+1)) {
				note(t.Name + "." + vname)
				ok = false
			}
		}
		return ok
	case "bool":
		hasT, hasF := false, false
		for _, p := range pats {
			if pl, isLit := p.(*PatLiteral); isLit {
				if bl, isBool := pl.Value.(*BoolLit); isBool {
					if bl.Val {
						hasT = true
					} else {
						hasF = true
					}
				}
			}
		}
		if !hasT {
			note("true")
		}
		if !hasF {
			note("false")
		}
		return hasT && hasF
	case "int", "float", "string":
		note("_")
		return false
	case "option":
		hasNone := false
		var inner []Pattern
		for _, p := range pats {
			switch pp := p.(type) {
			case *PatLiteral:
				if _, isNil := pp.Value.(*NilLit); isNil {
					hasNone = true
				}
			case *PatSome:
				inner = append(inner, pp.Inner)
			}
		}
		someOK := len(inner) > 0 && c.patsCover(t.Elem, inner, nil, depth+1)
		if !someOK {
			note("some(_)")
		}
		if !hasNone {
			note("none")
		}
		return someOK && hasNone
	case "result":
		var oks, errs []Pattern
		for _, p := range pats {
			switch pp := p.(type) {
			case *PatOk:
				oks = append(oks, pp.Inner)
			case *PatErr:
				errs = append(errs, pp.Inner)
			}
		}
		okOK := len(oks) > 0 && c.patsCover(t.Elem, oks, nil, depth+1)
		errOK := len(errs) > 0 && c.patsCover(t.Val, errs, nil, depth+1)
		if !okOK {
			note("ok(_)")
		}
		if !errOK {
			note("err(_)")
		}
		return okOK && errOK
	case "tuple":
		var rows [][]Pattern
		for _, p := range pats {
			if pt, isTup := p.(*PatTuple); isTup && len(pt.Elems) == len(t.Params) {
				rows = append(rows, pt.Elems)
			}
		}
		return c.rowsCover(t.Params, rows, depth+1)
	}
	return false
}

// rowsCover: do the pattern rows cover every tuple of the given field types?
// Conservative: it looks for one column whose patterns are exhaustive among
// the rows that are irrefutable in every other column.
func (c *Checker) rowsCover(types []*VType, rows [][]Pattern, depth int) bool {
	for _, row := range rows {
		all := len(row) == len(types)
		for _, p := range row {
			if !patIrrefutable(p) {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	for col := range types {
		var colPats []Pattern
		for _, row := range rows {
			if len(row) != len(types) {
				continue
			}
			rest := true
			for i, p := range row {
				if i != col && !patIrrefutable(p) {
					rest = false
					break
				}
			}
			if rest {
				colPats = append(colPats, row[col])
			}
		}
		if len(colPats) > 0 && c.patsCover(types[col], colPats, nil, depth) {
			return true
		}
	}
	return false
}

// checkExhaustive reports a match that can fall through at run time.
func (c *Checker) checkExhaustive(ex *MatchExpr, st *VType) {
	if st == nil || len(ex.Arms) == 0 {
		return
	}
	t := st
	if t.Kind == "ref" && t.Elem != nil {
		t = t.Elem
	}
	switch t.Kind {
	case "enum", "bool", "option", "int", "float", "string":
	default:
		// dynamic scrutinees (any / typevar) are checked at run time
		return
	}
	var pats []Pattern
	for _, arm := range ex.Arms {
		if arm.Guard != nil {
			continue // a guarded arm may fail at run time
		}
		pats = append(pats, arm.Patterns...)
	}
	var missing []string
	if c.patsCover(t, pats, &missing, 0) {
		return
	}
	switch t.Kind {
	case "enum":
		if c.Enums[t.Name] == nil {
			return
		}
		c.errAt(ex.GetSpan(), "non-exhaustive match on enum %s: missing %s", t.Name, strings.Join(missing, ", "))
	default:
		c.errAt(ex.GetSpan(), "non-exhaustive match on %s: missing %s", st, strings.Join(missing, ", "))
	}
}

func (c *Checker) bindPattern(pat Pattern, scrut *VType, s *scope) {
	if c.patTypes != nil {
		c.patTypes[pat] = scrut
	}
	switch pp := pat.(type) {
	case *PatWildcard:
	case *PatVar:
		psy := &sym{Typ: scrut, FnDepth: c.FnDepth, bind: "pattern", DeclPos: pp.Pos}
		if c.movePlaceType(scrut) {
			c.patMoveBinds++
			psy.noMove = c.patNoMove
		}
		if len(c.patRefs) > 0 && c.mayHoldRef(scrut, true) {
			psy.refs = c.patRefs
		}
		s.define(pp.Name, psy)
		c.aliasPat(psy, pp.GetSpan())
	case *PatLiteral:
		c.checkExpr(pp.Value, s)
	case *PatSome:
		var inner *VType = TAny
		if scrut.Kind == "option" {
			inner = scrut.Elem
		} else if scrut.Kind != "any" && scrut.Kind != "typevar" && scrut.Kind != "none" && scrut.Kind != "json" {
			c.errAt(pp.GetSpan(), "some(...) pattern cannot match a value of non-option type %s", scrut)
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatOk:
		var inner *VType = TAny
		if scrut.Kind == "result" {
			inner = scrut.Elem
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatErr:
		var inner *VType = TAny
		if scrut.Kind == "result" {
			inner = scrut.Val
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatList:
		var elem *VType = TAny
		if scrut.Kind == "list" {
			elem = scrut.Elem
		}
		for _, el := range pp.Elems {
			c.bindPattern(el, elem, s)
		}
	case *PatTuple:
		for i, el := range pp.Elems {
			var et *VType = TAny
			if scrut.Kind == "tuple" && i < len(scrut.Params) {
				et = scrut.Params[i]
			}
			c.bindPattern(el, et, s)
		}
	case *PatEnum:
		if info, ok := c.Enums[pp.EnumName]; ok {
			fts, vok := info.Variants[pp.Variant]
			if !vok {
				if hint := DidYouMean(pp.Variant, info.VariantOrder); hint != "" {
					c.errAt(pp.GetSpan(), "enum %s has no variant '%s' (did you mean '%s'?)", pp.EnumName, pp.Variant, hint)
				} else {
					c.errAt(pp.GetSpan(), "enum %s has no variant '%s'", pp.EnumName, pp.Variant)
				}
				for _, a := range pp.Args {
					c.bindPattern(a, TAny, s)
				}
				return
			}
			if len(pp.Args) != len(fts) {
				c.errAt(pp.GetSpan(), "variant %s.%s expects %d field(s), pattern has %d", pp.EnumName, pp.Variant, len(fts), len(pp.Args))
			}
			m := map[string]*VType{}
			for i, g := range info.Generics {
				if scrut != nil && scrut.Kind == "enum" && i < len(scrut.TypeArgs) {
					m[g] = scrut.TypeArgs[i]
				}
			}
			for i, a := range pp.Args {
				var ft *VType = TAny
				if i < len(fts) {
					ft = SubstTypeVars(fts[i], m)
				}
				c.bindPattern(a, ft, s)
			}
		} else {
			c.errAt(pp.GetSpan(), "unknown enum '%s' in pattern", pp.EnumName)
			for _, a := range pp.Args {
				c.bindPattern(a, TAny, s)
			}
		}
	case *PatStruct:
		if info, ok := c.Structs[pp.Name]; ok {
			m := map[string]*VType{}
			for i, g := range info.Generics {
				if scrut != nil && scrut.Kind == "struct" && i < len(scrut.TypeArgs) {
					m[g] = scrut.TypeArgs[i]
				}
			}
			for _, f := range pp.Fields {
				var ft *VType = TAny
				if strings.HasPrefix(f.Name, "__") {
					// positional pattern: index into fieldOrder
					var idx int
					fmt.Sscanf(f.Name[2:], "%d", &idx)
					if idx < len(info.FieldOrder) {
						ft = SubstTypeVars(info.Fields[info.FieldOrder[idx]], m)
					}
				} else if t2, ok2 := info.Fields[f.Name]; ok2 {
					ft = SubstTypeVars(t2, m)
				}
				if f.Pat != nil {
					c.bindPattern(f.Pat, ft, s)
				}
			}
		} else {
			for _, f := range pp.Fields {
				if f.Pat != nil {
					c.bindPattern(f.Pat, TAny, s)
				}
			}
		}
	}
}

// ---------- Reference-escape analysis ----------

// mayHoldRef reports whether a value of type t can contain a reference
// (directly, inside a container/struct/tuple, or captured by a closure).
// anyCounts decides how untyped (any/typevar) positions are treated.
func (c *Checker) mayHoldRef(t *VType, anyCounts bool) bool {
	if t != nil {
		switch t.Kind {
		case "int", "float", "bool", "string", "void", "none", "module", "structtype", "enumtype":
			return false // fast path: no allocation for plain values
		case "ref", "fn":
			return true
		case "any", "typevar", "iface":
			return anyCounts
		}
	}
	return c.mayHoldRefRec(t, anyCounts, map[string]bool{})
}

func (c *Checker) mayHoldRefRec(t *VType, anyCounts bool, seen map[string]bool) bool {
	if t == nil {
		return anyCounts
	}
	switch t.Kind {
	case "ref", "fn":
		return true
	case "any", "typevar", "iface":
		return anyCounts
	case "list", "option", "chan", "set", "generator", "fixedarray":
		return t.Elem != nil && c.mayHoldRefRec(t.Elem, anyCounts, seen)
	case "map":
		return c.mayHoldRefRec(t.Key, anyCounts, seen) || c.mayHoldRefRec(t.Val, anyCounts, seen)
	case "result":
		return c.mayHoldRefRec(t.Elem, anyCounts, seen) || c.mayHoldRefRec(t.Val, anyCounts, seen)
	case "tuple":
		for _, p := range t.Params {
			if c.mayHoldRefRec(p, anyCounts, seen) {
				return true
			}
		}
		return false
	case "struct":
		if t.StructAny {
			return anyCounts
		}
		for _, a := range t.TypeArgs {
			if c.mayHoldRefRec(a, false, seen) {
				return true
			}
		}
		if seen[t.Name] {
			return false
		}
		seen[t.Name] = true
		if info := c.Structs[t.Name]; info != nil {
			for _, ft := range info.Fields {
				if c.mayHoldRefRec(ft, false, seen) {
					return true
				}
			}
		}
		return false
	case "enum":
		for _, a := range t.TypeArgs {
			if c.mayHoldRefRec(a, false, seen) {
				return true
			}
		}
		if seen["enum "+t.Name] {
			return false
		}
		seen["enum "+t.Name] = true
		if info := c.Enums[t.Name]; info != nil {
			for _, fts := range info.Variants {
				for _, ft := range fts {
					if c.mayHoldRefRec(ft, false, seen) {
						return true
					}
				}
			}
		}
		return false
	}
	return false
}

func (c *Checker) refsOf(e Expr) []refRoot {
	if e == nil || c.refs == nil {
		return nil
	}
	return c.refs[e]
}

// mergeRefs unions two root sets (by symbol).
func mergeRefs(a, b []refRoot) []refRoot {
	if len(b) == 0 {
		return a
	}
	out := append([]refRoot{}, a...)
	for _, r := range b {
		found := false
		for i := range out {
			if out[i].sym == r.sym {
				out[i].mutable = out[i].mutable || r.mutable
				if out[i].field != r.field {
					out[i].field = ""
				}
				out[i].reborrow = out[i].reborrow && r.reborrow
				out[i].capture = out[i].capture && r.capture
				found = true
				break
			}
		}
		if !found {
			out = append(out, r)
		}
	}
	return out
}

func placeFieldPath(e Expr) string {
	var parts []string
	cur := e
	for {
		fe, ok := cur.(*FieldExpr)
		if !ok || fe.Optional {
			return ""
		}
		parts = append(parts, fe.Name)
		cur = fe.Obj
		if _, isVar := cur.(*VarExpr); isVar {
			for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
				parts[i], parts[j] = parts[j], parts[i]
			}
			return strings.Join(parts, ".")
		}
	}
}

// placeRoot returns the variable at the root of a place expression
// (`x`, `x.f`, `x[i]`, `x[a:b]`, `*x`, and chains of those).
// direct is true when the place is the bare variable itself.
func placeRoot(e Expr) (root *VarExpr, direct bool, deref bool) {
	switch ex := e.(type) {
	case *VarExpr:
		return ex, true, false
	case *FieldExpr:
		r, _, d := placeRoot(ex.Obj)
		return r, false, d
	case *IndexExpr:
		r, _, d := placeRoot(ex.Obj)
		return r, false, d
	case *SliceExpr:
		r, _, d := placeRoot(ex.Obj)
		return r, false, d
	case *UnaryExpr:
		if ex.Op == "*" {
			r, _, _ := placeRoot(ex.Expr)
			return r, false, true
		}
	}
	return nil, false, false
}

// isValueSym reports whether sy is an ordinary variable (not a builtin,
// module, or type name) and so can be borrowed.
func isValueSym(sy *sym) bool {
	if sy == nil || sy.Builtin {
		return false
	}
	if sy.Typ != nil {
		switch sy.Typ.Kind {
		case "module", "structtype", "enumtype":
			return false
		}
	}
	return true
}

// borrowRoots computes what `&place` / `&mut place` points into.
func (c *Checker) borrowRoots(place Expr, isMut bool, s *scope) []refRoot {
	root, direct, deref := placeRoot(place)
	if root == nil {
		var out []refRoot
		for _, r := range c.refsOf(place) {
			r.mutable = r.mutable && isMut
			out = append(out, r)
		}
		return out
	}
	sy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(sy) {
		return nil
	}
	if !direct && (deref || (sy.Typ != nil && sy.Typ.Kind == "ref")) {
		// reference derived through a reference: it points into whatever the
		// root reference points into, and reborrows the root variable itself
		out := []refRoot{{sym: sy, Name: root.Name, mutable: isMut, reborrow: true}}
		for _, r := range sy.refs {
			r.mutable = r.mutable && isMut
			out = mergeRefs(out, []refRoot{r})
		}
		return out
	}
	field := c.elemTokFor(place, sy)
	if !direct && !deref && (sy.Typ == nil || sy.Typ.Kind != "ref") && sy.Typ != nil && sy.Typ.Kind == "struct" {
		if fp := placeFieldPath(place); fp != "" {
			topField := fp
			if dot := strings.IndexByte(fp, '.'); dot >= 0 {
				topField = fp[:dot]
			}
			if sy.Typ.StructFields != nil && sy.Typ.StructFields[topField] != nil {
				field = fp
			}
		}
	}
	return []refRoot{{sym: sy, Name: root.Name, mutable: isMut, field: field}}
}

func (c *Checker) stmtsTailRefs(stmts []Stmt) []refRoot {
	if len(stmts) == 0 {
		return nil
	}
	if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
		return c.refsOf(es.Expr)
	}
	return nil
}

// computeRefs returns the variables that the value of e may hold references
// into, from the already-recorded root sets of its sub-expressions. It is
// deliberately conservative: a call whose result type can carry a reference
// is assumed to return references derived from any of its arguments.
func (c *Checker) computeRefs(e Expr, rt *VType, s *scope) []refRoot {
	switch e.(type) {
	case *IntLit, *FloatLit, *StringLit, *BoolLit, *NilLit:
		return nil
	}
	if !c.mayHoldRef(rt, true) {
		return nil
	}
	switch ex := e.(type) {
	case *VarExpr:
		if sy, ok := s.lookup(ex.Name); ok {
			return sy.refs
		}
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			return c.borrowRoots(ex.Expr, ex.Op == "&mut", s)
		}
		return c.refsOf(ex.Expr)
	case *FieldExpr:
		return c.refsOf(ex.Obj)
	case *IndexExpr:
		return c.refsOf(ex.Obj)
	case *SliceExpr:
		return c.refsOf(ex.Obj)
	case *TryPropExpr:
		return c.refsOf(ex.Expr)
	case *RecvExpr:
		return c.refsOf(ex.Ch)
	case *AssignExpr:
		return c.refsOf(ex.Value)
	case *ListLit:
		var out []refRoot
		for _, el := range ex.Elems {
			out = mergeRefs(out, c.refsOf(el))
		}
		return out
	case *TupleLit:
		var out []refRoot
		for _, el := range ex.Elems {
			out = mergeRefs(out, c.refsOf(el))
		}
		return out
	case *DictLit:
		var out []refRoot
		for i := range ex.Keys {
			out = mergeRefs(out, c.refsOf(ex.Keys[i]))
			out = mergeRefs(out, c.refsOf(ex.Values[i]))
		}
		return out
	case *CallExpr:
		var out []refRoot
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			out = mergeRefs(out, c.refsOf(fe.Obj))
		} else {
			out = mergeRefs(out, c.refsOf(ex.Fn))
		}
		for _, a := range ex.Args {
			out = mergeRefs(out, c.refsOf(a))
		}
		return mergeRefs(out, c.callReborrows(ex, s))
	case *BinaryExpr:
		return mergeRefs(c.refsOf(ex.Left), c.refsOf(ex.Right))
	case *IfExpr:
		return mergeRefs(c.stmtsTailRefs(ex.Then), c.stmtsTailRefs(ex.Else))
	case *BlockExpr:
		return c.stmtsTailRefs(ex.Stmts)
	case *MatchExpr:
		var out []refRoot
		for _, a := range ex.Arms {
			out = mergeRefs(out, c.refsOf(a.Body))
		}
		return out
	case *FnExpr:
		// captured references, stashed by checkFnExpr
		return c.refsOf(ex)
	}
	return nil
}

func (c *Checker) setRefs(e Expr, roots []refRoot) {
	if len(roots) == 0 {
		if c.refs != nil {
			delete(c.refs, e)
		}
		return
	}
	if c.refs == nil {
		c.refs = map[Expr][]refRoot{}
	}
	c.refs[e] = roots
}

// bindRefs makes `holder` hold references into `roots`, registering the
// corresponding borrows in scope `reg` (they last until that scope ends).
func (c *Checker) bindRefs(holder *sym, roots []refRoot, reg *scope, pos Span, replace bool) {
	if replace {
		holder.refs = nil
	}
	if len(roots) == 0 {
		return
	}
	holder.refs = mergeRefs(holder.refs, roots)
	for _, r := range roots {
		reg.addBorrowField(r.sym, holder, r.mutable, r.field, pos)
	}
}

// checkRefEscape rejects storing a reference into a variable that outlives
// the referent (e.g. `r = &y` where y is declared in an inner block).
func (c *Checker) checkRefEscape(holder *sym, roots []refRoot, span Span) {
	if holder == nil || holder.Scope == nil {
		return
	}
	for _, r := range roots {
		if r.reborrow || r.capture || r.sym == nil || r.sym.Scope == nil || r.sym == holder {
			continue
		}
		if r.sym.Scope != holder.Scope && holder.Scope.encloses(r.sym.Scope) {
			c.errAt(span, "cannot store a reference to '%s' in '%s': '%s' does not live long enough (dangling reference)", r.Name, holder.Name, r.Name)
			return
		}
	}
}

// checkDanglingReturn rejects returning a value that may reference a local
// variable of the current function.
func (c *Checker) checkDanglingReturn(e Expr, span Span) {
	for _, r := range c.refsOf(e) {
		if r.reborrow || r.capture || r.sym == nil || r.sym.isParam || !isValueSym(r.sym) {
			continue
		}
		if c.FnDepth == 0 || r.sym.FnDepth != c.FnDepth {
			continue
		}
		if ue, ok := e.(*UnaryExpr); ok && (ue.Op == "&" || ue.Op == "&mut") {
			c.errAt(span, "cannot return reference to local variable '%s' (dangling reference)", r.Name)
		} else if ve, ok := e.(*VarExpr); ok {
			c.errAt(span, "cannot return reference '%s' pointing to local variable '%s' (dangling reference)", ve.Name, r.Name)
		} else {
			c.errAt(span, "cannot return a value that references local variable '%s' (dangling reference)", r.Name)
		}
		return
	}
}

// checkArgAliasing enforces the aliasing-XOR-mutability rule across the
// operands of one call / tuple / list / struct literal, comparing borrows by
// the root variable of each borrowed place.
func (c *Checker) checkArgAliasing(args []Expr, plainUses bool, where string, s *scope) {
	if len(args) < 2 {
		return
	}
	mutB := map[string]bool{}
	immB := map[string]bool{}
	mutFields := map[string][]string{}
	immFields := map[string][]string{}
	fieldLent := map[string][]string{} // root -> field paths lent as `&mut` ("" = not a pure field path)
	anyOverlap := func(list []string, fp string) bool {
		for _, prev := range list {
			if fieldsOverlap(prev, fp) {
				return true
			}
		}
		return false
	}
	for _, arg := range args {
		if ue, ok := arg.(*UnaryExpr); ok && (ue.Op == "&" || ue.Op == "&mut") {
			root, direct, deref := placeRoot(ue.Expr)
			if root == nil {
				continue
			}
			name := root.Name
			fp := ""
			if !direct && !deref {
				if rsy, found := s.lookup(name); found && (rsy.Typ == nil || rsy.Typ.Kind != "ref") && rsy.Typ != nil && rsy.Typ.Kind == "struct" {
					if cand := placeFieldPath(ue.Expr); cand != "" {
						topField := cand
						if dot := strings.IndexByte(cand, '.'); dot >= 0 {
							topField = cand[:dot]
						}
						if rsy.Typ.StructFields != nil && rsy.Typ.StructFields[topField] != nil {
							fp = cand
						}
					}
				}
			}
			if ue.Op == "&mut" {
				if anyOverlap(mutFields[name], fp) {
					c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable more than once at a time", name)
				} else if anyOverlap(immFields[name], fp) {
					c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable because it is also borrowed as immutable", name)
				}
				mutB[name] = true
				mutFields[name] = append(mutFields[name], fp)
			} else {
				if anyOverlap(mutFields[name], fp) {
					c.errAt(arg.GetSpan(), "cannot borrow '%s' as immutable because it is also borrowed as mutable", name)
				}
				immB[name] = true
				immFields[name] = append(immFields[name], fp)
			}
		} else if ve, ok := arg.(*VarExpr); ok && plainUses {
			if sy, found := s.lookup(ve.Name); found && isValueSym(sy) && isMutRef(sy.Typ) {
				// a `&mut` variable passed to a call is reborrowed for the call
				if mutB[ve.Name] || immB[ve.Name] {
					c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable more than once at a time (the `&mut` reference '%s' is passed twice to the same %s)", ve.Name, ve.Name, where)
				}
				mutB[ve.Name] = true
				mutFields[ve.Name] = append(mutFields[ve.Name], "")
				continue
			}
			if mutB[ve.Name] {
				c.errAt(arg.GetSpan(), "cannot use '%s' because it is also mutably borrowed in the same %s", ve.Name, where)
			}
			immB[ve.Name] = true
			immFields[ve.Name] = append(immFields[ve.Name], "")
		} else if plainUses && isMutRef(c.exprT[arg]) {
			// a `&mut` lent in place out of a container/field (`f(rs[0], rs[0])`)
			if root, _, _ := placeRoot(arg); root != nil {
				// two different fields of one struct (`f(s.a, s.b)`) are two
				// different references; anything else out of the same root
				// may be the same one
				path, clash := "", mutB[root.Name]
				if pureFieldPath(arg) {
					path = ContractExprText(arg)
					if prev, lent := fieldLent[root.Name]; lent {
						clash = false
						for _, pp := range prev {
							if pp == "" || pp == path || strings.HasPrefix(pp, path+".") || strings.HasPrefix(path, pp+".") {
								clash = true
							}
						}
					}
				}
				if clash {
					c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable more than once at a time (two `&mut` references out of '%s' are passed to the same %s)", root.Name, root.Name, where)
				}
				mutB[root.Name] = true
				fieldLent[root.Name] = append(fieldLent[root.Name], path)
			}
		}
	}
}

// pureFieldPath reports whether e is `v.f.g...` (field steps only).
func pureFieldPath(e Expr) bool {
	fe, ok := e.(*FieldExpr)
	if !ok {
		return false
	}
	if _, isVar := fe.Obj.(*VarExpr); isVar {
		return true
	}
	return pureFieldPath(fe.Obj)
}

// MutatingMethods are built-in container methods that modify the receiver in place.
var MutatingMethods = map[string]bool{
	"push": true, "append": true, "pop": true, "insert": true, "clear": true,
	"delete": true, "remove": true, "add": true, "set": true, "extend": true,
}

// storingMethods are built-in container methods that store their argument in the receiver.
var storingMethods = map[string]bool{
	"push": true, "append": true, "insert": true, "add": true, "set": true, "extend": true,
}

// ---------- Move analysis ----------

func (c *Checker) isMoved(sy *sym) bool {
	_, ok := c.moved[sy]
	return ok
}

func (c *Checker) setMoved(sy *sym, span Span) {
	if c.moved == nil {
		c.moved = map[*sym]Span{}
	}
	if _, ok := c.moved[sy]; !ok {
		c.moved[sy] = span
	}
}

func (c *Checker) snapMoved() map[*sym]Span {
	if len(c.moved) == 0 {
		return nil
	}
	out := make(map[*sym]Span, len(c.moved))
	for k, v := range c.moved {
		out[k] = v
	}
	return out
}

func unionMoved(a, b map[*sym]Span) map[*sym]Span {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[*sym]Span, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	return out
}

// markMoved marks move-only variables (drop-typed values and values holding a
// `&mut`) moved by a group of expressions that are evaluated together (e.g.
// the arguments of one call); naming the same variable twice in the group is
// a double move.
func (c *Checker) markMoved(exprs []Expr, s *scope) {
	c.markMovedMode(exprs, s, false, nil)
}

// markMovedMode is markMoved with an option: when reborrow is set (the
// expressions are the arguments of an ordinary call) a `&mut` reference named
// directly is lent to the callee for the duration of the call instead of
// being moved, unless keeps(i) says the callee keeps its i-th argument.
func (c *Checker) markMovedMode(exprs []Expr, s *scope, reborrow bool, keeps func(i int) bool) {
	var seen map[*sym]bool
	var rec func(e Expr, top bool)
	tail := func(stmts []Stmt) {
		if len(stmts) > 0 {
			if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
				rec(es.Expr, false)
			}
		}
	}
	// branches are alternatives: each starts from the same "seen" set
	branches := func(run []func()) {
		base := seen
		var merged map[*sym]bool
		for _, f := range run {
			seen = map[*sym]bool{}
			for k := range base {
				seen[k] = true
			}
			f()
			if merged == nil {
				merged = map[*sym]bool{}
			}
			for k := range seen {
				merged[k] = true
			}
		}
		if merged != nil {
			seen = merged
		}
	}
	rec = func(e Expr, top bool) {
		switch ex := e.(type) {
		case *VarExpr:
			sy, ok := s.lookup(ex.Name)
			if !ok || !isValueSym(sy) {
				return
			}
			if reborrow && top && isMutRef(sy.Typ) {
				return // implicit reborrow for the call
			}
			if !c.isMoveType(sy.Typ) {
				return
			}
			if seen[sy] {
				c.errAt(ex.GetSpan(), "use of moved value '%s'", ex.Name)
			}
			if seen == nil {
				seen = map[*sym]bool{}
			}
			seen[sy] = true
			what := "value"
			if c.holdsMutRef(sy.Typ) {
				what = "`&mut`"
			}
			if sy.noMove {
				if sy.bind == "pattern" {
					c.errAt(ex.GetSpan(), "cannot move a %s out of pattern binding '%s': the matched value still owns it; use it in place, or match on an owned variable or a call result", what, ex.Name)
				} else {
					c.errAt(ex.GetSpan(), "cannot move a %s out of loop variable '%s': it stands for an element the collection still owns; use it in place, or take elements out with `.pop()`", what, ex.Name)
				}
				return
			}
			if n := len(c.fnBounds); n > 0 && sy.FnDepth < c.fnBounds[n-1] {
				if _, isClosure := c.fxStack[len(c.fxStack)-1].key.(*FnExpr); isClosure {
					c.errAt(ex.GetSpan(), "cannot move captured variable '%s' out of a closure (the closure may run more than once; borrow it, or pass it as a parameter)", ex.Name)
				} else {
					c.errAt(ex.GetSpan(), "cannot move captured variable '%s' out of a function (the function may run more than once; borrow it, or pass it as a parameter)", ex.Name)
				}
				return
			}
			if hasShared, hasMut := s.activeBorrows(sy); hasShared && !hasMut {
				// (a `&mut` borrow is already reported when the variable is read)
				c.errAt(ex.GetSpan(), "cannot move '%s' because it is borrowed", ex.Name)
			}
			c.setMoved(sy, ex.GetSpan())
		case *IndexExpr, *FieldExpr, *UnaryExpr:
			if ue, isUnary := e.(*UnaryExpr); isUnary && ue.Op != "*" {
				return
			}
			root, _, _ := placeRoot(e)
			if root == nil {
				return
			}
			if rsy, ok := s.lookup(root.Name); !ok || !isValueSym(rsy) {
				return
			}
			t := c.exprT[e]
			if reborrow && top && isMutRef(t) {
				return // lent to the callee in place
			}
			text := ContractExprText(e)
			if c.holdsMutRef(t) {
				c.errAt(e.GetSpan(), "cannot move a `&mut` out of '%s'; borrow it in place (use '%s' directly, e.g. as `*%s = ...` or as a call argument)", text, text, text)
				return
			}
			if !c.dropDeep(t) {
				return
			}
			switch e.(type) {
			case *IndexExpr:
				c.errAt(e.GetSpan(), "cannot move out of '%s': the collection still owns the value and would drop it again; borrow it (`&%s`) or take it out first (`.pop()` / `.remove()`)", text, text)
			case *FieldExpr:
				c.errAt(e.GetSpan(), "cannot move out of '%s': '%s' still owns the value and would drop it again; borrow it (`&%s`)", text, root.Name, text)
			default:
				c.errAt(e.GetSpan(), "cannot move out of '%s': the value is behind a reference and is still owned elsewhere; pass the reference itself", text)
			}
		case *SliceExpr:
			if root, _, _ := placeRoot(e); root != nil && c.holdsMutRef(c.exprT[e]) {
				text := ContractExprText(e)
				c.errAt(e.GetSpan(), "cannot move a `&mut` out of '%s': a slice would copy the references; borrow the elements in place", text)
			}
		case *CallExpr:
			// a built-in method that hands out a value its receiver still owns
			fe, isMethod := ex.Fn.(*FieldExpr)
			if !isMethod {
				return
			}
			res := c.exprT[e]
			if reborrow && top && isMutRef(res) {
				return
			}
			rt := c.exprT[fe.Obj]
			if rt != nil && rt.Kind == "ref" {
				rt = rt.Elem
			}
			if rt == nil || !c.movePlaceType(res) {
				return
			}
			switch rt.Kind {
			case "list", "map", "set", "fixedarray", "tuple":
				switch fe.Name {
				case "pop", "remove", "delete":
					return // ownership is transferred to the caller
				}
				text := ContractExprText(fe.Obj)
				if c.holdsMutRef(res) {
					c.errAt(e.GetSpan(), "cannot move a `&mut` out of '%s' with '.%s()': '%s' still holds it; borrow it in place, or take it out with `.pop()`", text, fe.Name, text)
				} else {
					c.errAt(e.GetSpan(), "cannot move out of '%s' with '.%s()': the collection still owns the value and would drop it again; borrow it, or take it out with `.pop()`", text, fe.Name)
				}
			case "option", "result":
				rec(fe.Obj, false) // unwrapping consumes the receiver
			}
		case *BinaryExpr:
			if c.movePlaceType(c.exprT[e]) || c.holdsMutRef(c.exprT[e]) {
				rec(ex.Left, false)
				rec(ex.Right, false)
			}
		case *TryPropExpr:
			if c.movePlaceType(c.exprT[e]) {
				rec(ex.Expr, false)
			}
		case *ListLit:
			for _, el := range ex.Elems {
				rec(el, false)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				rec(el, false)
			}
		case *DictLit:
			for i := range ex.Keys {
				rec(ex.Keys[i], false)
				rec(ex.Values[i], false)
			}
		case *BlockExpr:
			tail(ex.Stmts)
		case *IfExpr:
			branches([]func(){func() { tail(ex.Then) }, func() { tail(ex.Else) }})
		case *MatchExpr:
			var run []func()
			for _, arm := range ex.Arms {
				body := arm.Body
				run = append(run, func() { rec(body, false) })
			}
			branches(run)
		}
	}
	for i, e := range exprs {
		if e != nil {
			rec(e, keeps == nil || !keeps(i))
		}
	}
}

// stmtsDiverge reports whether control never falls off the end of stmts
// (syntactically: ends in return/break/continue/throw, possibly nested).
func stmtsDiverge(stmts []Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch d := stmts[len(stmts)-1].(type) {
	case *ReturnStmt, *BreakStmt, *ContinueStmt, *ThrowStmt:
		return true
	case *BlockStmt:
		return stmtsDiverge(d.Stmts)
	case *UnsafeStmt:
		return stmtsDiverge(d.Body)
	case *ExprStmt:
		return exprDiverges(d.Expr)
	}
	return false
}

func exprDiverges(e Expr) bool {
	switch ex := e.(type) {
	case *IfExpr:
		return ex.Else != nil && stmtsDiverge(ex.Then) && stmtsDiverge(ex.Else)
	case *BlockExpr:
		return stmtsDiverge(ex.Stmts)
	}
	return false
}

func (c *Checker) enterLoop(s *scope) *loopFrame {
	f := &loopFrame{outer: s, before: c.snapMoved()}
	c.loops = append(c.loops, f)
	c.fiberLoopStart(f)
	return f
}

// exitLoop finishes a loop body: a drop-typed variable declared outside the
// loop that is (still) moved when the body ends or `continue`s would be moved
// again by the next iteration.
func (c *Checker) exitLoop(f *loopFrame) {
	c.fiberLoopEnd(f)
	c.loops = c.loops[:len(c.loops)-1]
	end := unionMoved(c.moved, f.contMoved)
	for sy, sp := range end {
		if _, was := f.before[sy]; was {
			continue
		}
		if sy.Scope != nil && sy.Scope.encloses(f.outer) {
			c.errAt(sp, "value '%s' moved in previous iteration of loop", sy.Name)
		}
	}
	c.moved = unionMoved(unionMoved(f.before, end), f.breakMoved)
}

// ---------- Definite-return analysis ----------

// blockReturns reports whether every path through a function body (or a
// branch in tail position) returns/throws or ends in a value expression.
func (c *Checker) blockReturns(stmts []Stmt) bool {
	if c.blockExits(stmts) {
		return true
	}
	if len(stmts) == 0 {
		return false
	}
	if es, ok := stmts[len(stmts)-1].(*ExprStmt); ok {
		return c.exprYields(es.Expr, es)
	}
	return false
}

// blockExits: some statement of the block always returns/throws.
func (c *Checker) blockExits(stmts []Stmt) bool {
	for _, st := range stmts {
		if c.stmtExits(st) {
			return true
		}
	}
	return false
}

func (c *Checker) stmtExits(st Stmt) bool {
	switch d := st.(type) {
	case *ReturnStmt, *ThrowStmt:
		return true
	case *BlockStmt:
		return c.blockExits(d.Stmts)
	case *UnsafeStmt:
		return c.blockExits(d.Body)
	case *WhileStmt:
		if bl, ok := d.Cond.(*BoolLit); ok && bl.Val {
			return !stmtsBreak(d.Body)
		}
	case *TryStmt:
		if d.HasFinallyClause() && c.blockExits(d.Finally) {
			return true
		}
		if !c.blockExits(d.Body) {
			return false
		}
		return !d.HasCatchClause() || c.blockExits(d.CatchBody)
	case *ExprStmt:
		return c.exprExits(d.Expr)
	}
	return false
}

func (c *Checker) exprExits(e Expr) bool {
	switch ex := e.(type) {
	case *IfExpr:
		return ex.Else != nil && c.blockExits(ex.Then) && c.blockExits(ex.Else)
	case *BlockExpr:
		return c.blockExits(ex.Stmts)
	case *MatchExpr:
		if len(ex.Arms) == 0 {
			return false
		}
		for _, a := range ex.Arms {
			if !c.exprExits(a.Body) {
				return false
			}
		}
		return true
	case *CallExpr:
		// exit(...) / os.exit(...) never return
		if ve, ok := ex.Fn.(*VarExpr); ok && ve.Name == "exit" {
			return true
		}
		if fe, ok := ex.Fn.(*FieldExpr); ok && fe.Name == "exit" {
			if ve, ok2 := fe.Obj.(*VarExpr); ok2 && ve.Name == "os" {
				return true
			}
		}
	}
	return false
}

// exprYields: an expression in tail position supplies the function's value
// on every path (branches may also return/throw instead).
func (c *Checker) exprYields(e Expr, es *ExprStmt) bool {
	switch ex := e.(type) {
	case *IfExpr:
		return ex.Else != nil && c.blockReturns(ex.Then) && c.blockReturns(ex.Else)
	case *BlockExpr:
		return c.blockReturns(ex.Stmts)
	case *MatchExpr:
		if len(ex.Arms) == 0 {
			return false
		}
		for _, a := range ex.Arms {
			if !c.exprExits(a.Body) && !c.exprYields(a.Body, nil) {
				return false
			}
		}
		return true
	}
	if c.exprExits(e) {
		return true
	}
	if es != nil && c.voidStmts[es] {
		return false
	}
	return true
}

// stmtsBreak reports whether stmts contain a `break` belonging to the
// enclosing loop (not to a nested loop or function).
func stmtsBreak(stmts []Stmt) bool {
	for _, st := range stmts {
		switch d := st.(type) {
		case *BreakStmt:
			return true
		case *BlockStmt:
			if stmtsBreak(d.Stmts) {
				return true
			}
		case *UnsafeStmt:
			if stmtsBreak(d.Body) {
				return true
			}
		case *TryStmt:
			if stmtsBreak(d.Body) || stmtsBreak(d.CatchBody) || stmtsBreak(d.Finally) {
				return true
			}
		case *ExprStmt:
			if exprBreaks(d.Expr) {
				return true
			}
		case *LetStmt:
			if d.Value != nil && exprBreaks(d.Value) {
				return true
			}
		}
	}
	return false
}

func exprBreaks(e Expr) bool {
	switch ex := e.(type) {
	case *IfExpr:
		return stmtsBreak(ex.Then) || stmtsBreak(ex.Else)
	case *BlockExpr:
		return stmtsBreak(ex.Stmts)
	case *MatchExpr:
		for _, a := range ex.Arms {
			if exprBreaks(a.Body) {
				return true
			}
		}
	case *AssignExpr:
		return exprBreaks(ex.Value)
	}
	return false
}

// needsReturnValue: does a declared return type oblige every path to
// produce a value?
func needsReturnValue(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "void", "any", "none":
		return false
	}
	return true
}

// checkImplicitReturnRefs applies the dangling-reference rule to a trailing
// expression used as the function's implicit return value.
func (c *Checker) checkImplicitReturnRefs(body []Stmt, declared, last *VType, span Span) {
	if len(body) == 0 {
		return
	}
	es, ok := body[len(body)-1].(*ExprStmt)
	if !ok {
		return
	}
	if declared != nil {
		if declared.Kind == "void" || !c.mayHoldRef(declared, true) {
			return
		}
	} else {
		// no declared return type: only a trailing expression that plainly is
		// a value (not a call or assignment made for its effect) is checked
		switch es.Expr.(type) {
		case *CallExpr, *AssignExpr:
			return
		}
		if !c.mayHoldRef(last, false) {
			return
		}
	}
	c.checkDanglingReturn(es.Expr, es.Expr.GetSpan())
}

// storeRefsInto records that the variable at the root of `target` (a field
// or element place, or a container receiving a pushed value) now holds the
// references carried by `value`.
func (c *Checker) storeRefsInto(target Expr, value Expr, s *scope, span Span) {
	roots := c.refsOf(value)
	if len(roots) == 0 {
		return
	}
	root, _, _ := placeRoot(target)
	if root == nil {
		return
	}
	hsy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(hsy) || hsy.Scope == nil {
		return
	}
	c.checkRefEscape(hsy, roots, span)
	c.bindRefs(hsy, roots, hsy.Scope, span, false)
}

// checkPlaceMutation rejects mutating a field/element of (or calling a
// mutating method on) a variable while it is borrowed.
func (c *Checker) checkPlaceMutation(target Expr, s *scope, span Span, what string) {
	root, direct, deref := placeRoot(target)
	if root == nil {
		return
	}
	rsy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(rsy) {
		return
	}
	bf := ""
	if !direct && !deref && (rsy.Typ == nil || rsy.Typ.Kind != "ref") && rsy.Typ != nil && rsy.Typ.Kind == "struct" {
		if fp := placeFieldPath(target); fp != "" {
			topField := fp
			if dot := strings.IndexByte(fp, '.'); dot >= 0 {
				topField = fp[:dot]
			}
			if rsy.Typ.StructFields != nil && rsy.Typ.StructFields[topField] != nil {
				bf = fp
			}
		}
	}
	hasShared, hasMut := s.activeBorrowsForField(rsy, bf)
	// an active &mut borrow is already reported when the place is evaluated
	if hasShared && !hasMut {
		if direct {
			c.errAt(span, "cannot %s '%s' because it is borrowed", what, root.Name)
		} else {
			c.errAt(span, "cannot %s part of '%s' because it is borrowed", what, root.Name)
		}
	}
}

// ---------- Type-hole helpers ----------

func nonNumericKind(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "string", "bool", "list", "map", "set", "tuple", "fn", "none":
		return true
	}
	return false
}

func cmpFamily(t *VType) string {
	if t == nil {
		return ""
	}
	switch t.Kind {
	case "int", "float", "bigint", "decimal":
		return "number"
	case "string":
		return "string"
	case "bool":
		return "bool"
	case "list", "map", "set", "tuple", "fn":
		return "uncomparable"
	}
	return ""
}

// binaryMismatch returns a diagnostic when both operand types are statically
// known and every backend rejects the combination at run time ("" otherwise).
func binaryMismatch(op string, lt, rt *VType) string {
	if !IsConcrete(lt) || !IsConcrete(rt) {
		return ""
	}
	switch op {
	case "-", "*", "/", "%", "**":
		if nonNumericKind(lt) || nonNumericKind(rt) {
			return fmt.Sprintf("operator %s requires numbers, got %s and %s", op, lt, rt)
		}
	case "+":
		if lt.Kind == "string" || rt.Kind == "string" {
			return "" // reported by the string-concatenation rule
		}
		if lt.Kind == "list" && rt.Kind == "list" {
			return ""
		}
		if nonNumericKind(lt) || nonNumericKind(rt) {
			return fmt.Sprintf("operator + requires two numbers, two strings or two lists, got %s and %s", lt, rt)
		}
	case "<", "<=", ">", ">=":
		lf, rf := cmpFamily(lt), cmpFamily(rt)
		if lf == "" || rf == "" {
			return ""
		}
		if lf != rf || lf == "uncomparable" {
			return fmt.Sprintf("cannot compare %s with %s using %s", lt, rt, op)
		}
	}
	return ""
}

// checkCompoundAssign type-checks `target op= value`.
func (c *Checker) checkCompoundAssign(ex *AssignExpr, targetT, vt *VType, what string) {
	if !IsConcrete(targetT) || !IsConcrete(vt) {
		return
	}
	op := strings.TrimSuffix(ex.Op, "=")
	if op == "+" && (targetT.Kind == "string") != (vt.Kind == "string") {
		c.errAt(ex.GetSpan(), "operator += requires two numbers or two strings, got %s and %s", targetT, vt)
		return
	}
	if msg := binaryMismatch(op, targetT, vt); msg != "" {
		c.errAt(ex.GetSpan(), "%s (in '%s')", msg, ex.Op)
		return
	}
	switch op {
	case "+", "-", "*", "/", "%", "**":
		if targetT.Kind == "int" && vt.Kind == "float" {
			c.errAt(ex.GetSpan(), "type mismatch: '%s' would store a float in %s (int)", ex.Op, what)
		}
	}
}

func (c *Checker) noteMixed(e Expr, ts []*VType) {
	if c.mixed == nil {
		c.mixed = map[Expr][]*VType{}
	}
	c.mixed[e] = ts
}

// checkMixedAgainst re-checks a heterogeneous literal / `??` expression
// (whose own type collapsed to any) against an annotated destination type.
func (c *Checker) checkMixedAgainst(expected *VType, value Expr, span Span, what string) {
	ets, ok := c.mixed[value]
	if !ok || expected == nil {
		return
	}
	switch v := value.(type) {
	case *ListLit:
		et := expected
		if et.Kind == "option" && et.Elem != nil {
			et = et.Elem
		}
		if (et.Kind != "list" && et.Kind != "fixedarray") || !IsConcrete(et.Elem) {
			return
		}
		for i, t := range ets {
			if i < len(v.Elems) && IsConcrete(t) && !c.compatibleT(et.Elem, t) {
				c.errAt(v.Elems[i].GetSpan(), "list element %d: expected %s, got %s", i+1, et.Elem, t)
			}
		}
	case *BinaryExpr:
		if !IsConcrete(expected) {
			return
		}
		for _, t := range ets {
			if IsConcrete(t) && !c.compatibleT(expected, t) {
				c.errAt(span, "type mismatch: cannot assign %s to %s of type %s", t, what, expected)
			}
		}
	}
}

// fnCompatible compares function types. Parameters are compared only when
// both signatures are fully typed; an untyped side stays permissive.
func HasTypeVar(t *VType) bool {
	if t == nil {
		return false
	}
	if t.Kind == "typevar" {
		return true
	}
	if HasTypeVar(t.Elem) || HasTypeVar(t.Key) || HasTypeVar(t.Val) {
		return true
	}
	if t.Kind == "fn" || t.Kind == "tuple" {
		for _, p := range t.Params {
			if HasTypeVar(p) {
				return true
			}
		}
		if t.Kind == "fn" && HasTypeVar(t.Ret) {
			return true
		}
	}
	for _, a := range t.TypeArgs {
		if HasTypeVar(a) {
			return true
		}
	}
	return false
}

// BindTypeVars matches a parameter type against an argument type, recording
// what each type parameter stands for. On a conflict it returns the type
// parameter's name and the two disagreeing types.
func BindTypeVars(pt, at *VType, m map[string]*VType) (string, *VType, *VType) {
	if pt == nil || at == nil || !IsConcrete(at) || at.Kind == "none" {
		return "", nil, nil
	}
	switch pt.Kind {
	case "typevar":
		prev, ok := m[pt.Name]
		if !ok {
			m[pt.Name] = at
			return "", nil, nil
		}
		if Compatible(prev, at) {
			return "", nil, nil
		}
		if Compatible(at, prev) {
			m[pt.Name] = at
			return "", nil, nil
		}
		return pt.Name, prev, at
	case "list", "option", "chan", "set", "ref":
		if at.Kind == pt.Kind {
			return BindTypeVars(pt.Elem, at.Elem, m)
		}
		if pt.Kind == "option" {
			return BindTypeVars(pt.Elem, at, m) // T auto-wraps to T?
		}
	case "map":
		if at.Kind == "map" {
			if tv, a, b := BindTypeVars(pt.Key, at.Key, m); tv != "" {
				return tv, a, b
			}
			return BindTypeVars(pt.Val, at.Val, m)
		}
	case "result":
		if at.Kind == "result" {
			if tv, a, b := BindTypeVars(pt.Elem, at.Elem, m); tv != "" {
				return tv, a, b
			}
			return BindTypeVars(pt.Val, at.Val, m)
		}
	case "tuple":
		if at.Kind == "tuple" && len(at.Params) == len(pt.Params) {
			for i := range pt.Params {
				if tv, a, b := BindTypeVars(pt.Params[i], at.Params[i], m); tv != "" {
					return tv, a, b
				}
			}
		}
	case "fn":
		// fn(T) -> U against a concrete function value: bind through the
		// parameter and result types (a closure passed to a generic function)
		if at.Kind == "fn" && len(at.Params) == len(pt.Params) {
			for i := range pt.Params {
				if tv, a, b := BindTypeVars(pt.Params[i], at.Params[i], m); tv != "" {
					return tv, a, b
				}
			}
			if at.Ret != nil && at.Ret.Kind != "void" {
				return BindTypeVars(pt.Ret, at.Ret, m)
			}
		}
	case "struct", "enum":
		if at.Kind == pt.Kind && at.Name == pt.Name && len(pt.TypeArgs) == len(at.TypeArgs) {
			for i := range pt.TypeArgs {
				if tv, a, b := BindTypeVars(pt.TypeArgs[i], at.TypeArgs[i], m); tv != "" {
					return tv, a, b
				}
			}
		}
	}
	return "", nil, nil
}

// substTypeVarsDeep replaces bound type parameters anywhere in t; unbound
// ones are left as they are (still permissive).
func SubstTypeVarsDeep(t *VType, m map[string]*VType) *VType {
	if t == nil || !HasTypeVar(t) {
		return t
	}
	if t.Kind == "typevar" {
		if r, ok := m[t.Name]; ok {
			return r
		}
		return t
	}
	nt := *t
	if t.Elem != nil {
		nt.Elem = SubstTypeVarsDeep(t.Elem, m)
	}
	if t.Key != nil {
		nt.Key = SubstTypeVarsDeep(t.Key, m)
	}
	if t.Val != nil {
		nt.Val = SubstTypeVarsDeep(t.Val, m)
	}
	if t.Kind == "fn" || t.Kind == "tuple" {
		nt.Params = make([]*VType, len(t.Params))
		for i, p := range t.Params {
			nt.Params[i] = SubstTypeVarsDeep(p, m)
		}
		if t.Ret != nil {
			nt.Ret = SubstTypeVarsDeep(t.Ret, m)
		}
	}
	if len(t.TypeArgs) > 0 {
		nt.TypeArgs = make([]*VType, len(t.TypeArgs))
		for i, a := range t.TypeArgs {
			nt.TypeArgs[i] = SubstTypeVarsDeep(a, m)
		}
	}
	return &nt
}

// bodyProducesValue reports whether a function body can produce a value:
// it ends in an expression, contains `return <value>`, or propagates with `?`.
func bodyProducesValue(body []Stmt) bool {
	if len(body) == 0 {
		return false
	}
	if _, ok := body[len(body)-1].(*ExprStmt); ok {
		return true
	}
	found := false
	WalkFnBody(body, func(st Stmt) {
		if rs, ok := st.(*ReturnStmt); ok && rs.Value != nil {
			found = true
		}
	}, func(e Expr) {
		if _, ok := e.(*TryPropExpr); ok {
			found = true
		}
	})
	return found
}

// walkFnBody visits every statement and expression of one function body,
// without entering nested function declarations, closures or spawn blocks.
func WalkFnBody(stmts []Stmt, onStmt func(Stmt), onExpr func(Expr)) {
	var walkE func(e Expr)
	var walkS func(stmts []Stmt)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		onExpr(e)
		switch ex := e.(type) {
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
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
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
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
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
		case *RecvExpr:
			walkE(ex.Ch)
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			onStmt(st)
			switch d := st.(type) {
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
				walkE(d.Expr)
			case *YieldStmt:
				walkE(d.Value)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
}

func (c *Checker) noteRefined(e Expr, t *VType) {
	if t == nil {
		return
	}
	if c.refined == nil {
		c.refined = map[Expr]*VType{}
	}
	c.refined[e] = t
}

// refinedType returns the checking-only precise type of e when one was
// recorded (see Checker.refined), else t.
func (c *Checker) refinedType(e Expr, t *VType) *VType {
	if c.refined != nil {
		if rt, ok := c.refined[e]; ok {
			return rt
		}
	}
	return t
}

// ---------- Ownership rules ----------
//
// Four rules built on the borrow/move tracking above:
//   1. `let` is deeply immutable: the value of a non-`mut` binding cannot be
//      modified through any place rooted at it (noteMutation).
//   2. `par for` bodies may not mutate state declared outside the body, except
//      by writing the slot that belongs to the current iteration (noteMutation,
//      parSlotWrite).
//   3. `&mut T` is move-only; it is implicitly reborrowed for call arguments
//      and method receivers (markMovedMode, callReborrows).
//   4. Values with a destructor cannot be moved out of a place the checker does
//      not track (elements, fields, `*r`) or out of a closure, and user methods
//      that modify `self` count as mutating methods (paramMutated).

type parFrame struct {
	Scope      *scope // scope holding the loop variable; the body's scopes nest inside it
	loopVar    *sym
	isRange    bool          // iterating `a..b`: every iteration sees a distinct loop value
	calleeUses map[*sym]Span // outer variables read by functions the body calls (see checkParReads)
}

// fnFx are the effects of one function/closure body that matter to callers.
type fnFx struct {
	mutatesOuter bool          // mutates a variable declared outside the body
	uses         []interface{} // other functions/closures/methods the body refers to
}

type fxFrame struct {
	depth int // fnDepth of the body
	key   interface{}
	fx    *fnFx
}

// fnInfo is a declared function or method, kept for the parameter-mutation analysis.
type fnInfo struct {
	decl   *FnDecl
	sig    *VType
	recv   string             // receiver struct name ("" for plain functions)
	byName map[string]*FnDecl // functions visible by name where it was declared
}

type mutKind int

const (
	mutAssignVar mutKind = iota // x = v (binding mutability has its own diagnostic)
	mutPlace                    // x.f = v, x[i] = v, *x = v
	mutMethod                   // x.push(v), x.bump()
	mutBorrow                   // &mut x.f
	mutBorrowVar                // &mut x (binding mutability has its own diagnostic)
	mutArg                      // f(x) where f modifies that parameter in place
)

func isMutRef(t *VType) bool { return t != nil && t.Kind == "ref" && t.Mutable }

// holdsMutRef reports whether a value of type t is, or contains, a `&mut`.
func (c *Checker) holdsMutRef(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "int", "float", "bool", "string", "void", "none", "any", "typevar", "module", "fn":
		return false
	case "ref":
		return t.Mutable
	}
	return c.typeHas(t, map[string]bool{}, func(x *VType) bool { return isMutRef(x) })
}

// dropDeep reports whether a value of type t has a destructor, directly or
// in a field / tuple element.
func (c *Checker) dropDeep(t *VType) bool {
	if t == nil || len(c.Drops) == 0 {
		return false
	}
	return c.dropDeepRec(t, map[string]bool{})
}

// dropDeepRec follows the parts a value is made of (struct fields, tuple
// elements, option/result payloads) but not collection elements: a list of
// droppable values is not itself dropped.
func (c *Checker) dropDeepRec(t *VType, seen map[string]bool) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "struct":
		if c.Drops[t.Name] {
			return true
		}
		if t.StructAny || seen[t.Name] {
			return false
		}
		seen[t.Name] = true
		if info := c.Structs[t.Name]; info != nil {
			for _, ft := range info.Fields {
				if c.dropDeepRec(ft, seen) {
					return true
				}
			}
		}
	case "tuple":
		for _, p := range t.Params {
			if c.dropDeepRec(p, seen) {
				return true
			}
		}
	case "option":
		return c.dropDeepRec(t.Elem, seen)
	case "result":
		return c.dropDeepRec(t.Elem, seen) || c.dropDeepRec(t.Val, seen)
	}
	return false
}

// ownsDrop: a destructor-carrying struct, or an option/result/tuple directly
// holding one. Variables of such types are move-tracked.
func (c *Checker) ownsDrop(t *VType) bool {
	if t == nil || len(c.Drops) == 0 {
		return false
	}
	switch t.Kind {
	case "struct":
		return c.Drops[t.Name]
	case "option":
		return c.ownsDrop(t.Elem)
	case "result":
		return c.ownsDrop(t.Elem) || c.ownsDrop(t.Val)
	case "tuple":
		for _, p := range t.Params {
			if c.ownsDrop(p) {
				return true
			}
		}
	}
	return false
}

// typeHas walks the value structure of t (not through shared references or
// function types) looking for a component satisfying pred.
func (c *Checker) typeHas(t *VType, seen map[string]bool, pred func(*VType) bool) bool {
	if t == nil {
		return false
	}
	if pred(t) {
		return true
	}
	switch t.Kind {
	case "list", "option", "chan", "set", "generator", "fixedarray":
		return c.typeHas(t.Elem, seen, pred)
	case "map":
		return c.typeHas(t.Key, seen, pred) || c.typeHas(t.Val, seen, pred)
	case "result":
		return c.typeHas(t.Elem, seen, pred) || c.typeHas(t.Val, seen, pred)
	case "tuple":
		for _, p := range t.Params {
			if c.typeHas(p, seen, pred) {
				return true
			}
		}
	case "struct":
		for _, a := range t.TypeArgs {
			if c.typeHas(a, seen, pred) {
				return true
			}
		}
		if t.StructAny || seen[t.Name] {
			return false
		}
		seen[t.Name] = true
		if info := c.Structs[t.Name]; info != nil {
			for _, ft := range info.Fields {
				if c.typeHas(ft, seen, pred) {
					return true
				}
			}
		}
	}
	return false
}

// isMoveType: values of this type are moved (not copied) when used by value.
func (c *Checker) isMoveType(t *VType) bool {
	return c.ownsDrop(t) || c.holdsMutRef(t)
}

// movePlaceType: a value of this type cannot be moved out of an element,
// field or dereference.
func (c *Checker) movePlaceType(t *VType) bool {
	return c.dropDeep(t) || c.holdsMutRef(t)
}

func (c *Checker) setCallMoves(ex *CallExpr) {
	if c.callMoves == nil {
		c.callMoves = map[*CallExpr]bool{}
	}
	c.callMoves[ex] = true
}

// BuiltinMutates reports whether calling the built-in method `name` on a
// receiver of type t modifies the receiver in place.
func BuiltinMutates(t *VType, name string) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "list", "map", "set", "array", "fixedarray", "any", "typevar":
		return MutatingMethods[name]
	case "rawbuf":
		switch name {
		case "set", "put_u16", "put_u32", "put_u64", "put_f64", "append_str":
			return true
		}
	}
	return false
}

// placeThroughRef reports whether a place rooted at variable sy goes through
// a reference (so the reference, not the binding, decides mutability).
func (c *Checker) placeThroughRef(place Expr, sy *sym) bool {
	if sy.Typ != nil && sy.Typ.Kind == "ref" {
		return true
	}
	isRef := func(e Expr) bool {
		t := c.exprT[e]
		return t != nil && t.Kind == "ref"
	}
	for e := place; e != nil; {
		switch ex := e.(type) {
		case *FieldExpr:
			if isRef(ex.Obj) {
				return true
			}
			e = ex.Obj
		case *IndexExpr:
			if isRef(ex.Obj) {
				return true
			}
			e = ex.Obj
		case *SliceExpr:
			if isRef(ex.Obj) {
				return true
			}
			e = ex.Obj
		case *UnaryExpr:
			return true
		default:
			return false
		}
	}
	return false
}

// noteMutation is called for every in-place modification of `place`. It
// enforces deep immutability of non-`mut` bindings and the `par for` sharing
// rule, and records the effect on the enclosing function bodies.
func (c *Checker) noteMutation(place Expr, s *scope, span Span, kind mutKind, what string) {
	root, direct, deref := placeRoot(place)
	if root == nil {
		return
	}
	sy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(sy) {
		return
	}
	name := root.Name
	c.aliasNoteMutation(place, sy, span, kind, what)
	// rule 1: the root binding decides, unless the place goes through a reference
	switch kind {
	case mutPlace, mutMethod, mutBorrow:
		viaRef := deref || c.placeThroughRef(place, sy)
		if t := c.exprT[place]; kind == mutMethod && t != nil && t.Kind == "ref" {
			viaRef = true // the receiver is itself a reference stored in the place
		}
		if !sy.mutable && !viaRef {
			switch {
			case sy.isConst:
				c.errAt(span, "cannot mutate '%s': it is declared `const`", name)
			case sy.bind == "for":
				c.errAt(span, "cannot mutate '%s': it is not declared `mut` (a loop variable is read-only; mutate the collection through an index instead)", name)
			case sy.bind != "":
				c.errAt(span, "cannot mutate '%s': it is not declared `mut` (a %s binding is read-only)", name, sy.bind)
			default:
				c.errAt(span, "cannot mutate '%s': it is not declared `mut` (declare it with 'let mut %s')", name, name)
			}
		}
	}
	// rule 2: state shared by the iterations of a `par for`
	for _, f := range c.parFrames {
		if f.Scope.encloses(sy.Scope) {
			continue // declared inside the body: private to one iteration
		}
		if kind == mutPlace && c.parSlotWrite(f, place, sy, s) {
			continue
		}
		var act string
		switch kind {
		case mutAssignVar:
			act = "assign to '" + name + "'"
		case mutPlace:
			if direct {
				act = "assign to '" + name + "'"
			} else {
				act = "assign to '" + ContractExprText(place) + "'"
			}
		case mutMethod:
			act = "call mutating method '" + what + "' on '" + name + "'"
		case mutArg:
			act = "pass '" + name + "' to '" + what + "' (which modifies it)"
		default:
			act = "borrow '" + name + "' as mutable"
		}
		hint := "write to out[i] instead, or combine results after the loop"
		if ix, isIndex := place.(*IndexExpr); isIndex && kind == mutPlace {
			if _, plain := ix.Obj.(*VarExpr); plain && f.isRange && isSlotContainer(sy.Typ) {
				hint = fmt.Sprintf("only the slot indexed by exactly the loop variable ('%s[%s]') may be written, or combine results after the loop", name, f.loopVar.Name)
			} else if plain && isSlotContainer(sy.Typ) {
				hint = "the loop must iterate a range (`for i in a..b`) and write out[i] for each iteration to own a distinct slot"
			}
		}
		c.errAt(span, "cannot %s inside par for: '%s' is shared by every par for iteration; %s", act, name, hint)
		break
	}
	// rule 3: spawned fibers cannot mutate outer bindings / shared state
	for _, sf := range c.spawnFrames {
		if sy.Scope != nil && sf.capturesScope(sy.Scope) && !isThreadSafeHandle(sy.Typ) {
			c.errAt(span, "cannot mutate outer variable '%s' inside spawn (send via a channel or copy it instead)", name)
			break
		}
	}
	c.checkFiberBorrow(sy, span, kind, name)
	// effects: the enclosing bodies that see this variable as an outer one
	for _, f := range c.fxStack {
		if sy.FnDepth < f.depth {
			f.fx.mutatesOuter = true
		}
	}
}

// parSlotWrite reports whether `place` is the one sound write to shared
// state in a `par for` body: an element of an outer list/array whose index is
// the loop variable itself (each iteration owns a distinct slot), or the
// row-major form `out[i * w + j]` with `for j in 0..w` nested in the body and
// `w` an immutable binding.
func (c *Checker) parSlotWrite(f *parFrame, place Expr, sy *sym, s *scope) bool {
	ix, ok := place.(*IndexExpr)
	if !ok || !f.isRange {
		return false
	}
	if _, direct := ix.Obj.(*VarExpr); !direct {
		return false
	}
	if !isSlotContainer(sy.Typ) {
		return false
	}
	symOf := func(e Expr) *sym {
		if ve, isVar := e.(*VarExpr); isVar {
			if vs, found := s.lookup(ve.Name); found && isValueSym(vs) {
				return vs
			}
		}
		return nil
	}
	if symOf(ix.Index) == f.loopVar {
		return true
	}
	sum, isSum := ix.Index.(*BinaryExpr)
	if !isSum || sum.Op != "+" {
		return false
	}
	rowMajor := func(mulE, innerE Expr) bool {
		mul, isMul := mulE.(*BinaryExpr)
		if !isMul || mul.Op != "*" {
			return false
		}
		var width *sym
		switch {
		case symOf(mul.Left) == f.loopVar:
			width = symOf(mul.Right)
		case symOf(mul.Right) == f.loopVar:
			width = symOf(mul.Left)
		}
		if width == nil || width == f.loopVar || width.mutable || width.Typ == nil || width.Typ.Kind != "int" {
			return false
		}
		inner := symOf(innerE)
		return inner != nil && inner != f.loopVar && inner.bind == "for" && inner.rangeHi == width && f.Scope.encloses(inner.Scope)
	}
	return rowMajor(sum.Left, sum.Right) || rowMajor(sum.Right, sum.Left)
}

// isSlotContainer: a list/array (possibly behind a reference) whose distinct
// elements can be written independently.
func isSlotContainer(t *VType) bool {
	if t != nil && t.Kind == "ref" {
		t = t.Elem
	}
	if t == nil {
		return false
	}
	switch t.Kind {
	case "list", "array", "fixedarray":
		return true
	}
	return false
}

// noteVarUse records what reading variable sy means for the enclosing
// closures (captures) and function bodies (calls of other functions).
func (c *Checker) noteVarUse(ex *VarExpr, sy *sym, s *scope) {
	if !isValueSym(sy) {
		return
	}
	for _, f := range c.capStack {
		if sy.FnDepth >= f.depth {
			continue
		}
		switch {
		case c.isDropType(sy.Typ):
			// the closure pins the captured value for as long as it lives
			f.refs = mergeRefs(f.refs, []refRoot{{sym: sy, Name: ex.Name, capture: true}})
		case isMutRef(sy.Typ):
			// the closure reborrows the captured `&mut` for as long as it lives
			f.refs = mergeRefs(f.refs, []refRoot{{sym: sy, Name: ex.Name, mutable: true, reborrow: true}})
		}
	}
	if sy.decl != nil {
		c.noteFnUse(sy.decl, ex.Name, sy, s, ex.GetSpan())
	} else if sy.fnExpr != nil {
		c.noteFnUse(sy.fnExpr, ex.Name, sy, s, ex.GetSpan())
	} else if len(sy.fnTargets) > 0 {
		for _, t := range sy.fnTargets {
			c.noteFnUse(t.key, ex.Name, sy, s, ex.GetSpan())
		}
	}
	for _, sf := range c.spawnFrames {
		if sy.Scope == nil || !sf.capturesScope(sy.Scope) {
			continue
		}
		if (sy.Typ != nil && sy.Typ.Kind == "ref") || len(sy.refs) > 0 || c.containsRefType(sy.Typ) {
			if !sf.seen[sy] {
				sf.seen[sy] = true
				c.errAt(ex.GetSpan(), "cannot capture reference '%s' in spawn (references cannot cross fiber boundaries)", ex.Name)
			}
			continue
		}
		if sy.decl != nil || sy.fnExpr != nil || len(sy.fnTargets) > 0 || isThreadSafeHandle(sy.Typ) {
			continue
		}
		if c.isDropType(sy.Typ) {
			if !sf.moved[sy] {
				sf.moved[sy] = true
				if hasS, hasM := sf.outer.activeBorrows(sy); hasS || hasM {
					c.errAt(ex.GetSpan(), "cannot move '%s' into spawn because it is borrowed", ex.Name)
				}
			}
			continue
		}
		c.noteFiberCapture(sf, sy)
		if c.aliasType(sy.Typ) && !sf.shared[sy] {
			sf.shared[sy] = true
			c.markExtShare(sy, sf.span, "it was captured by spawn")
		}
	}
}

func (c *Checker) containsRefType(t *VType) bool {
	return c.typeHas(t, map[string]bool{}, func(x *VType) bool {
		return x != nil && x.Kind == "ref"
	})
}

func isThreadSafeHandle(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "chan", "listener", "http-server", "fiber", "module", "structtype", "enumtype":
		return true
	}
	return false
}

// noteFnUse records that the code being checked refers to (calls) the
// function/closure/method identified by key. sy is nil for methods.
func (c *Checker) noteFnUse(key interface{}, name string, sy *sym, s *scope, span Span) {
	for _, f := range c.fxStack {
		f.fx.uses = append(f.fx.uses, key)
	}
	if len(c.spawnFrames) > 0 {
		inSpawn := false
		for _, sf := range c.spawnFrames {
			if sy == nil || (sy.Scope != nil && sf.capturesScope(sy.Scope)) {
				inSpawn = true
				break
			}
		}
		if inSpawn {
			c.deferred = append(c.deferred, func() {
				if fx := c.fx[key]; fx != nil && fx.mutatesOuter {
					c.errAt(span, "cannot call '%s' inside spawn: it modifies a variable declared outside itself (pass data via arguments or channels instead)", name)
				}
			})
		}
	}
	if len(c.parFrames) == 0 {
		return
	}
	outer := sy == nil
	if sy != nil {
		for _, f := range c.parFrames {
			if !f.Scope.encloses(sy.Scope) {
				outer = true
			}
		}
	}
	if !outer {
		return
	}
	// whether the callee mutates outer state is only known once every body
	// has been checked
	c.deferred = append(c.deferred, func() {
		if fx := c.fx[key]; fx != nil && fx.mutatesOuter {
			c.errAt(span, "cannot use '%s' inside par for: it modifies a variable declared outside itself, which is shared by every par for iteration; write to out[i] instead, or combine results after the loop", name)
		}
	})
}

// enterFnBody starts collecting the effects of a function/closure body
// (c.FnDepth is already that of the body) and returns the function that ends it.
func (c *Checker) enterFnBody(key interface{}) func() {
	c.pendingFx = nil
	fx := &fnFx{}
	if key != nil {
		if c.fx == nil {
			c.fx = map[interface{}]*fnFx{}
		}
		c.fx[key] = fx
	}
	c.fxStack = append(c.fxStack, &fxFrame{depth: c.FnDepth, key: key, fx: fx})
	c.fnBounds = append(c.fnBounds, c.FnDepth)
	return func() {
		c.fxStack = c.fxStack[:len(c.fxStack)-1]
		c.fnBounds = c.fnBounds[:len(c.fnBounds)-1]
	}
}

// finishOwnership runs the checks that need the effects of every function body.
func (c *Checker) finishOwnership() {
	for changed := true; changed; {
		changed = false
		for _, fx := range c.fx {
			if fx.mutatesOuter {
				continue
			}
			for _, k := range fx.uses {
				if u := c.fx[k]; u != nil && u.mutatesOuter {
					fx.mutatesOuter = true
					changed = true
					break
				}
			}
		}
	}
	pending := c.deferred
	c.deferred = nil
	for _, f := range pending {
		f()
	}
}

// callReborrows returns the `&mut` variables a call borrows for as long as
// its result lives: a `&mut` passed as an argument (or used as the receiver
// of a user method) is lent to the callee, and a result that can carry a
// reference may be derived from it.
func (c *Checker) callReborrows(ex *CallExpr, s *scope) []refRoot {
	if c.callMoves[ex] {
		return nil
	}
	var out []refRoot
	add := func(a Expr) {
		if ve, ok := a.(*VarExpr); ok {
			if sy, found := s.lookup(ve.Name); found && isValueSym(sy) && isMutRef(sy.Typ) {
				out = mergeRefs(out, []refRoot{{sym: sy, Name: ve.Name, mutable: true, reborrow: true}})
			}
		}
	}
	for _, a := range ex.Args {
		add(a)
	}
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		if t := c.exprT[fe.Obj]; t != nil && t.Kind == "ref" && t.Elem != nil && t.Elem.Kind == "struct" {
			if c.MethodDecls[t.Elem.Name][fe.Name] != nil {
				add(fe.Obj)
			}
		}
	}
	return out
}

// checkLoopStore rejects storing a fresh `&mut` borrow into a container that
// outlives the current loop iteration: the next iteration would create a
// second `&mut` to the same variable while the container still holds the first.
func (c *Checker) checkLoopStore(target, value Expr, s *scope, span Span) {
	if len(c.loops) == 0 {
		return
	}
	root, _, _ := placeRoot(target)
	if root == nil {
		return
	}
	hsy, ok := s.lookup(root.Name)
	if !ok || !isValueSym(hsy) || hsy.Scope == nil {
		return
	}
	for _, r := range c.refsOf(value) {
		if !r.mutable || r.sym == nil || r.sym.Scope == nil {
			continue
		}
		for _, f := range c.loops {
			if hsy.Scope.encloses(f.outer) && r.sym.Scope.encloses(f.outer) {
				c.errAt(span, "cannot borrow '%s' as mutable more than once at a time: '%s' still holds the `&mut` stored in the previous iteration of the loop", r.Name, root.Name)
				return
			}
		}
	}
}

// ---- which parameters does a function modify in place? ----

func (c *Checker) ensureFnTables() {
	if c.fnInfos == nil {
		c.fnInfos = map[*FnDecl]*fnInfo{}
	}
	if c.fnByName == nil {
		c.fnByName = map[string]*FnDecl{}
	}
	if c.MethodDecls == nil {
		c.MethodDecls = map[string]map[string]*FnDecl{}
	}
	if c.fnScope == nil {
		c.fnScope = map[*FnDecl]*scope{}
	}
}

func (c *Checker) registerFn(d *FnDecl, sig *VType, recv string) {
	c.ensureFnTables()
	c.fnInfos[d] = &fnInfo{decl: d, sig: sig, recv: recv, byName: c.fnByName}
	if recv == "" {
		c.fnByName[d.Name] = d
	} else {
		if c.MethodDecls[recv] == nil {
			c.MethodDecls[recv] = map[string]*FnDecl{}
		}
		c.MethodDecls[recv][d.Name] = d
	}
	c.mutDirty = true
}

// paramMutated reports whether function/method d modifies its i-th parameter
// in place (for a method, parameter 0 is `self`): it assigns to a field or
// element of it, calls a mutating method on it, takes `&mut` of it, or hands
// it to another function that does. Computed for all declarations together,
// to a fixed point.
func (c *Checker) ParamMutated(d *FnDecl, i int) bool {
	if d == nil {
		return false
	}
	if c.mutParams == nil || c.mutDirty {
		c.computeMutParams()
	}
	m := c.mutParams[d]
	return i >= 0 && i < len(m) && m[i]
}

// calleeDecl resolves the declaration a call invokes, when it is a named
// function or a method of a known struct type. off is the index of the
// parameter that receives the first argument (1 for Methods: `self` is 0).
func (c *Checker) calleeDecl(ex *CallExpr, s *scope) (decl *FnDecl, off int) {
	switch fn := ex.Fn.(type) {
	case *VarExpr:
		if sy, found := s.lookup(fn.Name); found {
			return sy.decl, 0
		}
	case *FieldExpr:
		t := c.exprT[fn.Obj]
		if t != nil && t.Kind == "ref" {
			t = t.Elem
		}
		if t != nil && t.Kind == "struct" && !t.StructAny {
			return c.MethodDecls[t.Name][fn.Name], 1
		}
	}
	return nil, 0
}

// paramKept reports whether function/method d may keep its i-th parameter
// beyond the call: it stores it in a container, field, variable or struct, or
// passes it to something that does. A `&mut` handed to such a parameter is
// moved, not lent for the call.
func (c *Checker) paramKept(d *FnDecl, i int) bool {
	if d == nil {
		return false
	}
	if c.mutParams == nil || c.mutDirty {
		c.computeMutParams()
	}
	m := c.keptParams[d]
	return i >= 0 && i < len(m) && m[i]
}

func (c *Checker) computeMutParams() {
	c.mutDirty = false
	c.mutParams = map[*FnDecl][]bool{}
	c.keptParams = map[*FnDecl][]bool{}
	for d := range c.fnInfos {
		c.mutParams[d] = make([]bool, len(d.Params))
		c.keptParams[d] = make([]bool, len(d.Params))
	}
	for changed := true; changed; {
		changed = false
		for _, info := range c.fnInfos {
			if c.scanParamMut(info) {
				changed = true
			}
		}
	}
}

// walkDeep visits every expression of a body, including nested closures,
// spawn blocks and local function declarations.
func walkDeep(stmts []Stmt, onExpr func(Expr)) {
	WalkFnBody(stmts, func(st Stmt) {
		if fd, ok := st.(*FnDecl); ok {
			walkDeep(fd.Body, onExpr)
		}
	}, func(e Expr) {
		onExpr(e)
		switch ex := e.(type) {
		case *FnExpr:
			walkDeep(ex.Body, onExpr)
		case *SpawnExpr:
			walkDeep(ex.Body, onExpr)
		}
	})
}

// scanParamMut makes one pass over a declaration; it reports whether a new
// mutated parameter was found.
func (c *Checker) scanParamMut(info *fnInfo) bool {
	d := info.decl
	if d.Body == nil || (info.recv != "" && d.Name == "drop") {
		return false
	}
	m := c.mutParams[d]
	params := map[string]int{}
	for i, p := range d.Params {
		params[p.Name] = i
	}
	paramType := func(i int) *VType {
		if i == 0 && info.recv != "" {
			return &VType{Kind: "struct", Name: info.recv}
		}
		if info.sig != nil && i < len(info.sig.Params) {
			return info.sig.Params[i]
		}
		return nil
	}
	// static type of a place rooted at a parameter (nil when unknown)
	var placeType func(e Expr) *VType
	placeType = func(e Expr) *VType {
		var t *VType
		switch ex := e.(type) {
		case *VarExpr:
			if i, ok := params[ex.Name]; ok {
				t = paramType(i)
			}
		case *FieldExpr:
			ot := placeType(ex.Obj)
			if ot == nil {
				return nil
			}
			switch ot.Kind {
			case "struct":
				if si := c.Structs[ot.Name]; si != nil {
					t = si.Fields[ex.Name]
				}
			case "tuple":
				var idx int
				if _, err := fmt.Sscanf(ex.Name, "%d", &idx); err == nil && idx >= 0 && idx < len(ot.Params) {
					t = ot.Params[idx]
				}
			}
		case *IndexExpr:
			ot := placeType(ex.Obj)
			if ot == nil {
				return nil
			}
			switch ot.Kind {
			case "list", "fixedarray", "option":
				t = ot.Elem
			case "map":
				t = ot.Val
			}
		case *UnaryExpr:
			if ex.Op == "*" {
				t = placeType(ex.Expr)
			}
		}
		if t != nil && t.Kind == "ref" {
			t = t.Elem
		}
		return t
	}
	rootParam := func(e Expr) (idx int, direct bool, ok bool) {
		root, dir, _ := placeRoot(e)
		if root == nil {
			return 0, false, false
		}
		idx, ok = params[root.Name]
		return idx, dir, ok
	}
	changed := false
	mark := func(i int) {
		if i < len(m) && !m[i] {
			m[i] = true
			changed = true
		}
	}
	raw := func(cd *FnDecl, i int) bool {
		cm := c.mutParams[cd]
		return cd != nil && i < len(cm) && cm[i]
	}
	recvMutated := func(t *VType, name string) bool {
		if t == nil || t.Kind == "any" || t.Kind == "typevar" || t.Kind == "iface" || (t.Kind == "struct" && t.StructAny) {
			// unknown receiver: assume the worst a method of that name can do
			if MutatingMethods[name] {
				return true
			}
			for _, ms := range c.MethodDecls {
				if md := ms[name]; md != nil && name != "drop" && raw(md, 0) {
					return true
				}
			}
			return false
		}
		if t.Kind == "struct" {
			md := c.MethodDecls[t.Name][name]
			return md != nil && name != "drop" && raw(md, 0)
		}
		return BuiltinMutates(t, name)
	}
	// parameters named directly in a position that keeps the value
	kept := c.keptParams[d]
	keep := func(e Expr) {
		if ve, ok := e.(*VarExpr); ok {
			if i, isParam := params[ve.Name]; isParam && i < len(kept) && !kept[i] {
				kept[i] = true
				changed = true
			}
		}
	}
	rawKept := func(cd *FnDecl, i int) bool {
		ck := c.keptParams[cd]
		return cd != nil && i < len(ck) && ck[i]
	}
	WalkFnBody(d.Body, func(st Stmt) {
		switch sd := st.(type) {
		case *LetStmt:
			// `let q = p` makes q another name for the parameter: what the
			// body then does to q, it does to p
			if ve, isVar := sd.Value.(*VarExpr); isVar {
				if i, isParam := params[ve.Name]; isParam {
					if _, taken := params[sd.Name]; !taken {
						params[sd.Name] = i
					}
					break
				}
			}
			keep(sd.Value)
		case *LetTupleStmt:
			keep(sd.Value)
		case *YieldStmt:
			keep(sd.Value)
		case *ThrowStmt:
			keep(sd.Value)
		}
	}, func(e Expr) {
		switch ex := e.(type) {
		case *AssignExpr:
			keep(ex.Value)
		case *ListLit:
			for _, el := range ex.Elems {
				keep(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				keep(el)
			}
		case *DictLit:
			for _, v := range ex.Values {
				keep(v)
			}
		case *BinaryExpr:
			if ex.Op == "<-" {
				keep(ex.Right)
			}
		case *CallExpr:
			switch fn := ex.Fn.(type) {
			case *VarExpr:
				_, shadowed := params[fn.Name]
				callee := info.byName[fn.Name]
				_, isStruct := c.Structs[fn.Name]
				_, isBuiltin := BuiltinCheckSigs[fn.Name]
				for j, a := range ex.Args {
					switch {
					case shadowed || isStruct:
						keep(a) // unknown callee / struct construction
					case callee != nil:
						if rawKept(callee, j) {
							keep(a)
						}
					case isBuiltin:
						switch fn.Name {
						case "some", "Some", "ok", "Ok", "err", "Err":
							keep(a)
						}
					default:
						keep(a) // a closure or other value we cannot see into
					}
				}
			case *FieldExpr:
				rt := placeType(fn.Obj)
				var callee *FnDecl
				if rt != nil && rt.Kind == "struct" {
					callee = c.MethodDecls[rt.Name][fn.Name]
				}
				for j, a := range ex.Args {
					switch {
					case callee != nil:
						if rawKept(callee, j+1) {
							keep(a)
						}
					case storingMethods[fn.Name]:
						keep(a)
					case rt == nil:
						// unknown receiver: any method of that name that keeps its argument
						for _, ms := range c.MethodDecls {
							if md := ms[fn.Name]; md != nil && rawKept(md, j+1) {
								keep(a)
							}
						}
					}
				}
			}
		}
	})
	walkDeep(d.Body, func(e Expr) {
		switch ex := e.(type) {
		case *AssignExpr:
			if i, direct, ok := rootParam(ex.Target); ok && !direct {
				mark(i)
			}
		case *UnaryExpr:
			if ex.Op == "&mut" {
				if i, _, ok := rootParam(ex.Expr); ok {
					mark(i)
				}
			}
		case *CallExpr:
			var callee *FnDecl
			off := 0
			switch fn := ex.Fn.(type) {
			case *FieldExpr:
				rt := placeType(fn.Obj)
				if i, _, ok := rootParam(fn.Obj); ok && recvMutated(rt, fn.Name) {
					mark(i)
				}
				if rt != nil && rt.Kind == "struct" {
					callee, off = c.MethodDecls[rt.Name][fn.Name], 1
				}
			case *VarExpr:
				if _, shadowed := params[fn.Name]; !shadowed {
					callee = info.byName[fn.Name]
				}
			}
			if callee == nil {
				return
			}
			for j, a := range ex.Args {
				if i, _, ok := rootParam(a); ok && raw(callee, j+off) {
					mark(i)
				}
			}
		}
	})
	return changed
}

// withStructFields returns a generic struct instance type whose StructFields
// are substituted with its TypeArgs.
func (c *Checker) withStructFields(t *VType) *VType {
	info := c.Structs[t.Name]
	if info == nil || len(info.Generics) != len(t.TypeArgs) {
		return t
	}
	m := map[string]*VType{}
	for i, g := range info.Generics {
		m[g] = t.TypeArgs[i]
	}
	nt := *t
	nt.StructFields = make(map[string]*VType, len(info.Fields))
	for k, ft := range info.Fields {
		nt.StructFields[k] = SubstTypeVars(ft, m)
	}
	nt.FieldOrder = info.FieldOrder
	return &nt
}

// implGenerics returns the type parameter names of an impl block: its own
// (impl Box<T>) or, when it declares none, those of the generic type.
func (c *Checker) implGenerics(d *ImplDecl) []string {
	if len(d.Generics) > 0 {
		return d.Generics
	}
	if info := c.Structs[d.TypeName]; info != nil && len(info.Generics) > 0 {
		return info.Generics
	}
	if info := c.Enums[d.TypeName]; info != nil && len(info.Generics) > 0 {
		return info.Generics
	}
	return nil
}
