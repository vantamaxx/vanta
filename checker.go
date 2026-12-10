package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ---------- Resolved types ----------

type VType struct {
	Kind     string // int float bool string void any none error list map option result struct fn chan fiber module typevar
	Elem     *VType // list/option/chan elem; result ok-type
	Key      *VType // map key
	Val      *VType // map value; result err-type
	Name     string // struct name / module name / typevar name
	Params   []*VType
	Ret      *VType
	Variadic bool
	Mutable  bool     // ref: &mut T vs &T
	TypeArgs []*VType // struct generic instantiation
	Len      int      // fixedarray length
	Members  map[string]*VType
	// struct info (when Kind=="struct" and registry-known)
	StructFields map[string]*VType
	FieldOrder   []string
	StructAny    bool // unknown struct: field access -> any
}

var (
	tInt    = &VType{Kind: "int"}
	tFloat  = &VType{Kind: "float"}
	tBool   = &VType{Kind: "bool"}
	tString = &VType{Kind: "string"}
	tVoid   = &VType{Kind: "void"}
	tAny    = &VType{Kind: "any"}
	tNone   = &VType{Kind: "none"}
	tError  = &VType{Kind: "error"}
)

func listOf(e *VType) *VType   { return &VType{Kind: "list", Elem: e} }
func optionOf(e *VType) *VType { return &VType{Kind: "option", Elem: e} }
func chanOf(e *VType) *VType   { return &VType{Kind: "chan", Elem: e} }
func mapOf(k, v *VType) *VType { return &VType{Kind: "map", Key: k, Val: v} }
func resultOf(ok, err *VType) *VType {
	return &VType{Kind: "result", Elem: ok, Val: err}
}
func fnType(params []*VType, ret *VType) *VType {
	return &VType{Kind: "fn", Params: params, Ret: ret}
}
func tupleOf(elems []*VType) *VType {
	return &VType{Kind: "tuple", Params: elems}
}
func refOf(inner *VType, mutable bool) *VType {
	return &VType{Kind: "ref", Elem: inner, Mutable: mutable}
}
func (t *VType) String() string {
	if t == nil {
		return "any"
	}
	switch t.Kind {
	case "list":
		return "list<" + t.Elem.String() + ">"
	case "option":
		return t.Elem.String() + "?"
	case "map":
		return "map<" + t.Key.String() + ", " + t.Val.String() + ">"
	case "result":
		return "Result<" + t.Elem.String() + ", " + t.Val.String() + ">"
	case "struct", "enum":
		if len(t.TypeArgs) == 0 {
			return t.Name
		}
		parts := make([]string, len(t.TypeArgs))
		for i, a := range t.TypeArgs {
			parts[i] = a.String()
		}
		return t.Name + "<" + strings.Join(parts, ", ") + ">"
	case "chan":
		return "chan<" + t.Elem.String() + ">"
	case "set":
		return "set<" + t.Elem.String() + ">"
	case "arena":
		return "arena"
	case "rawbuf":
		return "bytes"
	case "fixedarray":
		return "[" + t.Elem.String() + "; " + itoa(t.Len) + "]"
	case "array":
		k := t.Name
		if k == "" {
			k = "i64"
		}
		return "array<" + k + ">"
	case "generator":
		if t.Elem != nil {
			return "generator<" + t.Elem.String() + ">"
		}
		return "generator"
	case "fn":
		ps := make([]string, len(t.Params))
		for i, p := range t.Params {
			ps[i] = p.String()
		}
		return "fn(" + strings.Join(ps, ", ") + ") -> " + t.Ret.String()
	case "tuple":
		ps := make([]string, len(t.Params))
		for i, p := range t.Params {
			ps[i] = p.String()
		}
		return "(" + strings.Join(ps, ", ") + ")"
	case "ref":
		if t.Mutable {
			return "&mut " + t.Elem.String()
		}
		return "&" + t.Elem.String()
	case "typevar", "iface":
		return t.Name
	case "module":
		return "module " + t.Name
	}
	return t.Kind
}

// isNumeric reports whether kind is int/float.
func isNumKind(k string) bool { return k == "int" || k == "float" }

// compatible: may a value of type `actual` be used where `expected` is required?
func compatible(expected, actual *VType) bool {
	if expected == nil || actual == nil {
		return true
	}
	if expected.Kind == "any" || actual.Kind == "any" {
		return true
	}
	if expected.Kind == "typevar" || actual.Kind == "typevar" {
		return true
	}
	if expected.Kind == "bigint" && actual.Kind == "int" {
		return true
	}
	if expected.Kind == "decimal" && (actual.Kind == "int" || actual.Kind == "bigint") {
		return true
	}
	if expected.Kind == "int" && actual.Kind == "float" {
		return false // no implicit float->int narrowing
	}
	if expected.Kind == "float" && actual.Kind == "int" {
		return true // widening
	}
	if actual.Kind == "none" {
		return expected.Kind == "option" || expected.Kind == "any"
	}
	if expected.Kind == "option" && actual.Kind == "option" {
		return compatible(expected.Elem, actual.Elem)
	}
	if expected.Kind == "option" {
		// T assignable to T? (auto-wrap), T? handled above
		return compatible(expected.Elem, actual)
	}
	if expected.Kind == "fixedarray" {
		if actual.Kind == "fixedarray" {
			return expected.Len == actual.Len && compatible(expected.Elem, actual.Elem)
		}
		if actual.Kind == "list" {
			return compatible(expected.Elem, actual.Elem)
		}
		if actual.Kind == "array" {
			var at *VType = tInt
			if actual.Name == "f64" {
				at = tFloat
			}
			return compatible(expected.Elem, at)
		}
		return false
	}
	if expected.Kind != actual.Kind {
		return false
	}
	switch expected.Kind {
	case "list", "set":
		return compatible(expected.Elem, actual.Elem)
	case "array":
		return expected.Name == actual.Name || actual.Name == "" || expected.Name == ""
	case "map":
		return compatible(expected.Key, actual.Key) && compatible(expected.Val, actual.Val)
	case "chan":
		return compatible(expected.Elem, actual.Elem)
	case "result":
		return compatible(expected.Elem, actual.Elem) && compatible(expected.Val, actual.Val)
	case "tuple":
		if len(expected.Params) != len(actual.Params) {
			return false
		}
		for i := range expected.Params {
			if !compatible(expected.Params[i], actual.Params[i]) {
				return false
			}
		}
		return true
	case "ref":
		if expected.Mutable && !actual.Mutable {
			return false
		}
		return compatible(expected.Elem, actual.Elem)
	case "struct", "enum":
		return expected.Name == actual.Name
	case "fn":
		return true // loose for closures
	case "module":
		return expected.Name == actual.Name
	case "typevar":
		return true
	default:
		return true
	}
}

// unify two branch types (least upper bound-ish)
func unify(a, b *VType) *VType {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if compatible(a, b) {
		// prefer the more general (expected) side when numeric widening
		if a.Kind == "float" && b.Kind == "int" {
			return a
		}
		if b.Kind == "float" && a.Kind == "int" {
			return b
		}
		if a.Kind == "option" && b.Kind != "option" {
			return a
		}
		if b.Kind == "option" && a.Kind != "option" {
			return b
		}
		return a
	}
	if compatible(b, a) {
		if b.Kind == "float" && a.Kind == "int" {
			return b
		}
		if a.Kind == "float" && b.Kind == "int" {
			return a
		}
		if a.Kind == "option" {
			return a
		}
		if b.Kind == "option" {
			return b
		}
		return b
	}
	return tAny
}

type ifaceInfo struct {
	methods map[string]*VType // name -> fn type (including self param)
}

// compatibleT is compatible() plus interface conformance (needs checker state).
func (c *Checker) compatibleT(expected, actual *VType) bool {
	if expected == nil || actual == nil {
		return true
	}
	if expected.Kind == "iface" {
		if actual.Kind == "iface" {
			return expected.Name == actual.Name
		}
		if actual.Kind == "struct" {
			return c.conformsTo(actual, expected.Name)
		}
		if actual.Kind == "any" || actual.Kind == "typevar" {
			return true
		}
		return false
	}
	return compatible(expected, actual)
}

func (c *Checker) conformsTo(actual *VType, ifaceName string) bool {
	iface, ok := c.ifaces[ifaceName]
	if !ok {
		return true
	}
	if actual.StructAny {
		return true
	}
	info := c.structs[actual.Name]
	if info == nil {
		return true
	}
	for name, isig := range iface.methods {
		msig, ok := info.methods[name]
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
	target  string
	mutable bool
	pos     Span
}

type sym struct {
	typ           *VType
	mutable       bool
	isConst       bool
	builtin       bool
	isParam       bool
	fnDepth       int
	arenaID       int  // >0: value derived from arena with this id
	moved         bool // drop-type value was moved out (use is an error)
	isArena       bool // this variable IS an arena handle
	inferredEmpty bool // unannotated `let x = []` whose elem type may be refined by .push()
	inferredList  bool // unannotated `let x = []` refined via .push() (widen on mixed push)
	borrowTarget  string
	borrowMut     bool
	borrowLocal   bool
	borrowFnDepth int
}

type scope struct {
	vars    map[string]*sym
	borrows map[string][]activeBorrow
	parent  *scope
}

func newScope(parent *scope) *scope {
	return &scope{vars: map[string]*sym{}, parent: parent}
}

func (s *scope) addBorrow(target string, mutable bool, pos Span) {
	if s.borrows == nil {
		s.borrows = map[string][]activeBorrow{}
	}
	s.borrows[target] = append(s.borrows[target], activeBorrow{target: target, mutable: mutable, pos: pos})
}

func (s *scope) activeBorrows(target string) (hasShared bool, hasMut bool) {
	for sc := s; sc != nil; sc = sc.parent {
		if sc.borrows == nil {
			continue
		}
		for _, b := range sc.borrows[target] {
			if b.mutable {
				hasMut = true
			} else {
				hasShared = true
			}
		}
	}
	return
}

func (s *scope) lookup(name string) (*sym, bool) {
	for sc := s; sc != nil; sc = sc.parent {
		if v, ok := sc.vars[name]; ok {
			return v, true
		}
	}
	return nil, false
}
func (s *scope) define(name string, sy *sym) { s.vars[name] = sy }

type structInfo struct {
	name       string
	generics   []string
	fields     map[string]*VType
	fieldOrder []string
	methods    map[string]*VType // name -> fn type (including self param)
}

type enumInfo struct {
	name         string
	generics     []string
	variants     map[string][]*VType
	variantOrder []string
	methods      map[string]*VType
}

type Checker struct {
	errors    []string
	structs   map[string]*structInfo
	enums     map[string]*enumInfo
	ifaces    map[string]*ifaceInfo
	fileDir   string
	file      string
	visited   map[string]bool // module files already checked (cycle guard)
	loopDepth int
	fnDepth   int
	retStack  []*VType   // declared/expect return types; nil entry = infer
	retInfer  [][]*VType // explicit return types seen, parallel to retStack
	generics  []string   // current generic params in scope (fn-local)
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
	drops         map[string]bool // struct name -> has drop method
	constInts     map[string]int64
	constVals     map[string]Value
	constFns      map[string]*FnDecl
}

// CheckAndCollect checks a program and returns recorded expression types
// plus the checker itself (for struct/method registries and resolveType).
func CheckAndCollect(prog []Stmt, file string) ([]string, map[Expr]*VType, map[Pattern]*VType, map[Expr]int, *Checker) {
	c := &Checker{
		structs: map[string]*structInfo{}, enums: map[string]*enumInfo{}, ifaces: map[string]*ifaceInfo{},
		file:        file,
		visited:     map[string]bool{},
		types:       map[Expr]*VType{},
		patTypes:    map[Pattern]*VType{},
		taints:      map[Expr]int{},
		freedArenas: map[int]bool{},
		drops:       map[string]bool{},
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
	c.checkStmts(prog, global, true)
	return c.errors, c.types, c.patTypes, c.taints, c
}

func CheckProgram(prog []Stmt, file string) []string {
	return CheckProgramSeeded(prog, file, nil)
}

// CheckProgramSeeded checks with extra pre-declared names (used by the REPL,
// where earlier chunks already defined names in the environment).
func CheckProgramSeeded(prog []Stmt, file string, seeds map[string]*VType) []string {
	c := &Checker{
		structs: map[string]*structInfo{}, enums: map[string]*enumInfo{}, ifaces: map[string]*ifaceInfo{},
		file:        file,
		visited:     map[string]bool{},
		taints:      map[Expr]int{},
		freedArenas: map[int]bool{},
		drops:       map[string]bool{},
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
		if _, isBuiltin := builtinCheckSigs[name]; isBuiltin {
			continue
		}
		global.define(name, &sym{typ: t, mutable: true})
	}
	c.checkStmts(prog, global, true)
	return c.errors
}

func (c *Checker) errAt(span Span, format string, args ...interface{}) {
	c.errors = append(c.errors, fmt.Sprintf("%s: %s", span.String(), fmt.Sprintf(format, args...)))
}

func (c *Checker) builtinScope() *scope {
	s := newScope(nil)
	for name, ft := range builtinCheckSigs {
		s.define(name, &sym{typ: ft, builtin: true})
	}
	for _, n := range []string{"__range", "__range_incl", "__vanta_str", "__make_chan", "some", "Some", "ok", "Ok", "err", "Err"} {
		if _, ok := s.vars[n]; !ok {
			// filled below if absent
		}
	}
	// range helpers precise
	s.define("__range", &sym{typ: fnType([]*VType{tInt, tInt}, listOf(tInt)), builtin: true})
	s.define("__range_incl", &sym{typ: fnType([]*VType{tInt, tInt}, listOf(tInt)), builtin: true})
	s.define("__vanta_str", &sym{typ: fnType([]*VType{tAny}, tString), builtin: true})
	s.define("__make_chan", &sym{typ: fnType([]*VType{tInt}, chanOf(tAny)), builtin: true})
	return s
}

var builtinCheckSigs map[string]*VType

func init() {
	builtinCheckSigs = map[string]*VType{
		"print":     {Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tVoid},
		"eprint":    {Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tVoid},
		"dbg":       fnType([]*VType{tAny}, tAny),
		"len":       fnType([]*VType{tAny}, tInt),
		"str":       fnType([]*VType{tAny}, tString),
		"int":       fnType([]*VType{tAny}, tInt),
		"bigint":    fnType([]*VType{tAny}, &VType{Kind: "bigint"}),
		"decimal":   fnType([]*VType{tAny}, &VType{Kind: "decimal"}),
		"int8":      fnType([]*VType{tAny}, tInt),
		"int16":     fnType([]*VType{tAny}, tInt),
		"int32":     fnType([]*VType{tAny}, tInt),
		"int64":     fnType([]*VType{tAny}, tInt),
		"uint8":     fnType([]*VType{tAny}, tInt),
		"uint16":    fnType([]*VType{tAny}, tInt),
		"uint32":    fnType([]*VType{tAny}, tInt),
		"uint64":    fnType([]*VType{tAny}, tInt),
		"float":     fnType([]*VType{tAny}, tFloat),
		"bool":      fnType([]*VType{tAny}, tBool),
		"type":      fnType([]*VType{tAny}, tString),
		"abs":       fnType([]*VType{tAny}, tAny),
		"min":       {Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tAny},
		"max":       {Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tAny},
		"sum":       fnType([]*VType{listOf(tAny)}, tAny),
		"set":       {Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: &VType{Kind: "set", Elem: tAny}},
		"range":     fnType([]*VType{tInt, tInt}, listOf(tInt)),
		"map":       fnType([]*VType{tAny, tAny}, listOf(tAny)),
		"filter":    fnType([]*VType{tAny, tAny}, tAny),
		"reduce":    fnType([]*VType{tAny, tAny, tAny}, tAny),
		"sorted":    fnType([]*VType{tAny}, tAny),
		"keys":      fnType([]*VType{tAny}, listOf(tAny)),
		"values":    fnType([]*VType{tAny}, listOf(tAny)),
		"enumerate": fnType([]*VType{tAny}, listOf(tupleOf([]*VType{tInt, tAny}))),
		"zip":       fnType([]*VType{tAny, tAny}, listOf(tupleOf([]*VType{tAny, tAny}))),
		"contains":  fnType([]*VType{tAny, tAny}, tBool),
		"push":      fnType([]*VType{tAny, tAny}, tAny),
		"pop":       fnType([]*VType{tAny}, tAny),
		"join":      fnType([]*VType{tAny, tAny}, tString),
		"split":     fnType([]*VType{tAny, tAny}, listOf(tString)),
		"exit":      fnType([]*VType{tInt}, tVoid),
		"assert":    {Kind: "fn", Params: []*VType{tAny, tAny}, Variadic: true, Ret: tVoid},
		"assert_eq": {Kind: "fn", Params: []*VType{tAny, tAny, tAny}, Variadic: true, Ret: tVoid},
		"assert_ne": {Kind: "fn", Params: []*VType{tAny, tAny, tAny}, Variadic: true, Ret: tVoid},
		"input":     fnType([]*VType{tString}, tString),
		"args":      &VType{Kind: "list", Elem: tString},
	}
}

// stdlib module member signatures for the checker
func stdlibModuleType(name string) *VType {
	anyFn := func(ret *VType) *VType {
		return &VType{Kind: "fn", Params: []*VType{tAny, tAny, tAny}, Variadic: true, Ret: ret}
	}
	m := &VType{Kind: "module", Name: name, Members: map[string]*VType{}}
	switch name {
	case "re":
		m.Members["compile"] = fnType([]*VType{tString}, &VType{Kind: "regex"})
		m.Members["match"] = fnType([]*VType{tString, tString}, tBool)
		m.Members["find"] = fnType([]*VType{tString, tString}, optionOf(tString))
		m.Members["find_all"] = fnType([]*VType{tString, tString}, listOf(tString))
		m.Members["replace"] = fnType([]*VType{tString, tString, tString}, tString)
	case "datetime":
		dt := &VType{Kind: "datetime"}
		m.Members["now"] = fnType(nil, dt)
		m.Members["from_timestamp"] = fnType([]*VType{tAny}, dt)
		m.Members["parse"] = fnType([]*VType{tString, tString}, dt)
	case "array":
		arrOf := func(kind string) *VType { return &VType{Kind: "array", Name: kind} }
		m.Members["i64"] = fnType([]*VType{listOf(tAny)}, arrOf("i64"))
		m.Members["f64"] = fnType([]*VType{listOf(tAny)}, arrOf("f64"))
		m.Members["u8"] = fnType([]*VType{listOf(tAny)}, arrOf("u8"))
		m.Members["zeros"] = fnType([]*VType{tInt}, arrOf("i64"))
	case "arena":
		m.Members["new"] = fnType(nil, &VType{Kind: "arena"})
	case "raw":
		rawbuf := &VType{Kind: "rawbuf"}
		m.Members["alloc"] = fnType([]*VType{tInt}, rawbuf)
		m.Members["from_string"] = fnType([]*VType{tString}, rawbuf)
		m.Members["ptr"] = fnType([]*VType{rawbuf, tInt}, &VType{Kind: "rawptr"})
	case "net":
		m.Members["listen"] = fnType([]*VType{tString}, &VType{Kind: "listener"})
		m.Members["dial"] = fnType([]*VType{tString}, &VType{Kind: "conn"})
	case "http":
		m.Members["listen"] = fnType([]*VType{tString, tAny}, &VType{Kind: "http-server"})
		m.Members["get"] = fnType([]*VType{tString}, &VType{Kind: "http-response"})
		m.Members["post"] = &VType{Kind: "fn", Params: []*VType{tString, tString, tAny}, Variadic: true, Ret: &VType{Kind: "http-response"}}
		m.Members["response"] = &VType{Kind: "fn", Params: []*VType{tAny, tAny, tAny}, Variadic: true, Ret: &VType{Kind: "http-response"}}
	case "math":
		m.Members["sqrt"] = fnType([]*VType{tAny}, tFloat)
		m.Members["floor"] = fnType([]*VType{tAny}, tInt)
		m.Members["ceil"] = fnType([]*VType{tAny}, tInt)
		m.Members["round"] = fnType([]*VType{tAny}, tInt)
		m.Members["abs"] = fnType([]*VType{tAny}, tAny)
		m.Members["pow"] = fnType([]*VType{tAny}, tFloat)
		m.Members["sin"] = fnType([]*VType{tAny}, tFloat)
		m.Members["cos"] = fnType([]*VType{tAny}, tFloat)
		m.Members["tan"] = fnType([]*VType{tAny}, tFloat)
		m.Members["exp"] = fnType([]*VType{tAny}, tFloat)
		m.Members["log"] = fnType([]*VType{tAny}, tFloat)
		m.Members["log10"] = fnType([]*VType{tAny}, tFloat)
		m.Members["pi"] = tFloat
		m.Members["e"] = tFloat
		m.Members["tau"] = tFloat
		m.Members["max"] = anyFn(tAny)
		m.Members["min"] = anyFn(tAny)
	case "strings":
		for _, n := range []string{"upper", "lower", "trim", "trim_left", "trim_right", "reverse", "repeat", "replace"} {
			m.Members[n] = anyFn(tString)
		}
		m.Members["split"] = anyFn(listOf(tString))
		m.Members["join"] = anyFn(tString)
		m.Members["contains"] = anyFn(tBool)
		m.Members["starts_with"] = anyFn(tBool)
		m.Members["ends_with"] = anyFn(tBool)
		m.Members["len"] = fnType([]*VType{tAny}, tInt)
	case "json":
		m.Members["parse"] = fnType([]*VType{tString}, tAny)
		m.Members["stringify"] = fnType([]*VType{tAny}, tString)
	case "crypto":
		m.Members["sha256_hex"] = fnType([]*VType{tAny}, tString)
		m.Members["sha1_hex"] = fnType([]*VType{tAny}, tString)
		m.Members["md5_hex"] = fnType([]*VType{tAny}, tString)
		m.Members["hmac_sha256_hex"] = fnType([]*VType{tAny, tAny}, tString)
		m.Members["random_bytes"] = fnType([]*VType{tInt}, &VType{Kind: "rawbuf"})
	case "url":
		m.Members["parse"] = fnType([]*VType{tString}, mapOf(tString, tAny))
		m.Members["encode_query"] = fnType([]*VType{mapOf(tString, tAny)}, tString)
		m.Members["decode_query"] = fnType([]*VType{tString}, mapOf(tString, tAny))
	case "proc":
		m.Members["run"] = fnType([]*VType{listOf(tString)}, mapOf(tString, tAny))
		m.Members["run_shell"] = fnType([]*VType{tString}, mapOf(tString, tAny))
	case "simd":
		f64Arr := &VType{Kind: "array", Name: "f64"}
		i64Arr := &VType{Kind: "array", Name: "i64"}
		m.Members["f64x4"] = fnType([]*VType{tFloat, tFloat, tFloat, tFloat}, f64Arr)
		m.Members["i64x4"] = fnType([]*VType{tInt, tInt, tInt, tInt}, i64Arr)
		m.Members["dot"] = fnType([]*VType{tAny, tAny}, tFloat)
		m.Members["sum"] = fnType([]*VType{tAny}, tFloat)
		m.Members["add"] = fnType([]*VType{tAny, tAny}, f64Arr)
		m.Members["sub"] = fnType([]*VType{tAny, tAny}, f64Arr)
		m.Members["mul"] = fnType([]*VType{tAny, tAny}, f64Arr)
		m.Members["scale"] = fnType([]*VType{tAny, tFloat}, f64Arr)
		m.Members["fma"] = fnType([]*VType{tAny, tAny, tAny}, f64Arr)
		m.Members["dot_i64"] = fnType([]*VType{tAny, tAny}, tInt)
		m.Members["add_i64"] = fnType([]*VType{tAny, tAny}, i64Arr)
	case "os":
		m.Members["getenv"] = fnType([]*VType{tString}, tString)
		m.Members["join"] = &VType{Kind: "fn", Params: []*VType{tString}, Variadic: true, Ret: tString}
		m.Members["dirname"] = fnType([]*VType{tString}, tString)
		m.Members["basename"] = fnType([]*VType{tString}, tString)
		m.Members["extname"] = fnType([]*VType{tString}, tString)
		m.Members["exists"] = fnType([]*VType{tString}, tBool)
		m.Members["is_dir"] = fnType([]*VType{tString}, tBool)
		m.Members["list_dir"] = fnType([]*VType{tString}, listOf(tString))
		m.Members["mkdir_all"] = fnType([]*VType{tString}, tBool)
		m.Members["remove"] = fnType([]*VType{tString}, tBool)
		m.Members["args"] = listOf(tString)
		m.Members["cwd"] = fnType(nil, tString)
		m.Members["exit"] = fnType([]*VType{tInt}, tVoid)
		m.Members["env"] = fnType(nil, mapOf(tString, tString))
	case "io":
		m.Members["readline"] = fnType(nil, tString)
		m.Members["read_file"] = fnType([]*VType{tString}, tString)
		m.Members["write_file"] = fnType([]*VType{tString, tString}, tVoid)
		m.Members["print"] = &VType{Kind: "fn", Params: []*VType{tAny}, Variadic: true, Ret: tVoid}
		m.Members["eprint"] = m.Members["print"]
	case "time":
		m.Members["now"] = fnType(nil, tFloat)
		m.Members["sleep"] = fnType([]*VType{tFloat}, tVoid)
		m.Members["time"] = fnType(nil, tFloat)
	case "random":
		m.Members["rand"] = fnType(nil, tFloat)
		m.Members["randint"] = fnType([]*VType{tInt, tInt}, tInt)
		m.Members["seed"] = fnType([]*VType{tInt}, tVoid)
		m.Members["choice"] = fnType([]*VType{tAny}, tAny)
		m.Members["shuffle"] = fnType([]*VType{tAny}, tVoid)
	}
	return m
}

var stdlibNames = map[string]bool{
	"math": true, "strings": true, "json": true, "os": true, "io": true, "time": true, "random": true,
	"re": true, "datetime": true, "net": true, "http": true, "array": true, "raw": true, "arena": true, "crypto": true, "url": true, "proc": true, "simd": true,
}

func (c *Checker) resolveType(te *TypeExpr) *VType {
	if te == nil {
		return tAny
	}
	switch te.Kind {
	case TypList:
		return listOf(c.resolveType(te.Args[0]))
	case TypMap:
		return mapOf(c.resolveType(te.Args[0]), c.resolveType(te.Args[1]))
	case TypOption:
		return optionOf(c.resolveType(te.Args[0]))
	case TypChan:
		return chanOf(c.resolveType(te.Args[0]))
	case TypTuple:
		var ps []*VType
		for _, a := range te.Args {
			ps = append(ps, c.resolveType(a))
		}
		return tupleOf(ps)
	case TypRef:
		return refOf(c.resolveType(te.Args[0]), te.Mutable)
	case TypFn:
		var ret *VType = tVoid
		if len(te.Args) > 0 && te.Args[0] != nil {
			ret = c.resolveType(te.Args[0])
		}
		var ps []*VType
		for i := 1; i < len(te.Args); i++ {
			ps = append(ps, c.resolveType(te.Args[i]))
		}
		return fnType(ps, ret)
	case TypFixedArray:
		n := te.Len
		if te.LenExpr != nil {
			if c.constVals == nil {
				c.constVals = map[string]Value{}
			}
			if c.constFns == nil {
				c.constFns = map[string]*FnDecl{}
			}
			if v, ok := evalConstExpr(te.LenExpr, c.constVals, c.constFns); ok {
				if iv, ok2 := toInt(v); ok2 {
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
			if c.constInts == nil {
				c.constInts = map[string]int64{}
			}
			if v, ok := c.constInts[te.LenName]; ok {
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
		return &VType{Kind: "fixedarray", Elem: c.resolveType(te.Args[0]), Name: kind, Len: n}
	case TypNamed:
		switch te.Name {
		case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
			return tInt
		case "float":
			return tFloat
		case "bool":
			return tBool
		case "string":
			return tString
		case "void":
			return tVoid
		case "any":
			return tAny
		case "error":
			return tError
		case "fiber":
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
				return &VType{Kind: "set", Elem: c.resolveType(te.Args[0])}
			}
			return &VType{Kind: "set", Elem: tAny}
		case "Result":
			if len(te.Args) == 2 {
				return resultOf(c.resolveType(te.Args[0]), c.resolveType(te.Args[1]))
			}
			return &VType{Kind: "result", Elem: tAny, Val: tAny}
		case "List":
			if len(te.Args) == 1 {
				return listOf(c.resolveType(te.Args[0]))
			}
			return listOf(tAny)
		case "Map":
			if len(te.Args) == 2 {
				return mapOf(c.resolveType(te.Args[0]), c.resolveType(te.Args[1]))
			}
			return mapOf(tAny, tAny)
		case "Option":
			if len(te.Args) == 1 {
				return optionOf(c.resolveType(te.Args[0]))
			}
			return optionOf(tAny)
		}
		for _, g := range c.generics {
			if g == te.Name {
				return &VType{Kind: "typevar", Name: te.Name}
			}
		}
		if info, ok := c.structs[te.Name]; ok {
			vt := &VType{Kind: "struct", Name: te.Name, StructFields: info.fields, FieldOrder: info.fieldOrder}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.resolveType(a))
			}
			return vt
		}
		if _, ok := c.enums[te.Name]; ok {
			vt := &VType{Kind: "enum", Name: te.Name}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.resolveType(a))
			}
			return vt
		}
		if _, isIface := c.ifaces[te.Name]; isIface {
			return &VType{Kind: "iface", Name: te.Name}
		}
		if len(te.Name) > 0 && te.Name[0] >= 'A' && te.Name[0] <= 'Z' {
			// unknown struct type: be permissive structurally, flag once
			vt := &VType{Kind: "struct", Name: te.Name, StructAny: true}
			for _, a := range te.Args {
				vt.TypeArgs = append(vt.TypeArgs, c.resolveType(a))
			}
			return vt
		}
		c.errAt(te.Pos, "unknown type '%s'", te.Name)
		return tAny
	}
	return tAny
}

// substTypeVars replaces typevar T with m[T] if present.
func substTypeVars(t *VType, m map[string]*VType) *VType {
	if t == nil {
		return tAny
	}
	if t.Kind == "typevar" {
		if r, ok := m[t.Name]; ok {
			return r
		}
		return tAny
	}
	if t.Elem != nil {
		nt := *t
		nt.Elem = substTypeVars(t.Elem, m)
		if t.Key != nil {
			nt.Key = substTypeVars(t.Key, m)
		}
		if t.Val != nil {
			nt.Val = substTypeVars(t.Val, m)
		}
		return &nt
	}
	return t
}

// preRegisterstructs/fns in a stmt list into scope s (for forward refs)
func (c *Checker) preRegister(stmts []Stmt, s *scope) {
	for _, st := range stmts {
		switch d := st.(type) {
		case *ImportStmt:
			c.checkImport(d, s)
		case *StructDecl:
			info := &structInfo{name: d.Name, generics: d.Generics, fields: map[string]*VType{}, methods: map[string]*VType{}}
			saved := c.generics
			c.generics = append([]string{}, d.Generics...)
			for _, f := range d.Fields {
				info.fields[f.Name] = c.resolveType(f.Type)
				info.fieldOrder = append(info.fieldOrder, f.Name)
			}
			c.generics = saved
			c.structs[d.Name] = info
			s.define(d.Name, &sym{typ: &VType{Kind: "structtype", Name: d.Name}})
		case *EnumDecl:
			if c.enums == nil {
				c.enums = map[string]*enumInfo{}
			}
			info := &enumInfo{name: d.Name, generics: d.Generics, variants: map[string][]*VType{}, methods: map[string]*VType{}}
			saved := c.generics
			c.generics = append([]string{}, d.Generics...)
			for _, v := range d.Variants {
				var fts []*VType
				for _, ft := range v.Fields {
					fts = append(fts, c.resolveType(ft))
				}
				info.variants[v.Name] = fts
				info.variantOrder = append(info.variantOrder, v.Name)
			}
			c.generics = saved
			c.enums[d.Name] = info
			s.define(d.Name, &sym{typ: &VType{Kind: "enumtype", Name: d.Name}})
		case *InterfaceDecl:
			info := &ifaceInfo{methods: map[string]*VType{}}
			for _, m := range d.Methods {
				info.methods[m.Name] = c.fnSigOfDecl(m, "")
			}
			if c.ifaces == nil {
				c.ifaces = map[string]*ifaceInfo{}
			}
			c.ifaces[d.Name] = info
			s.define(d.Name, &sym{typ: &VType{Kind: "iface", Name: d.Name}})
		case *ImplDecl:
			if einfo, isEnum := c.enums[d.TypeName]; isEnum {
				savedG := c.generics
				c.generics = append(append([]string{}, d.Generics...), savedG...)
				for _, m := range d.Methods {
					einfo.methods[m.Name] = c.fnSigOfDecl(m, d.TypeName)
				}
				c.generics = savedG
				continue
			}
			info := c.structs[d.TypeName]
			if info == nil {
				info = &structInfo{name: d.TypeName, fields: map[string]*VType{}, methods: map[string]*VType{}}
				c.structs[d.TypeName] = info
			}
			savedG := c.generics
			c.generics = append(append([]string{}, d.Generics...), savedG...)
			for _, m := range d.Methods {
				info.methods[m.Name] = c.fnSigOfDecl(m, d.TypeName)
				if m.Name == "drop" {
					if c.drops == nil {
						c.drops = map[string]bool{}
					}
					c.drops[d.TypeName] = true
				}
			}
			c.generics = savedG
		case *FnDecl:
			sig := c.fnSigOfDecl(d, "")
			s.define(d.Name, &sym{typ: sig})
			if d.Const {
				if c.constFns == nil {
					c.constFns = map[string]*FnDecl{}
				}
				c.constFns[d.Name] = d
			}
		}
	}
}

func (c *Checker) fnSigOfDecl(d *FnDecl, recvType string) *VType {
	saved := c.generics
	c.generics = append(append([]string{}, saved...), d.Generics...)
	var params []*VType
	for _, prm := range d.Params {
		if prm.Type != nil {
			params = append(params, c.resolveType(prm.Type))
		} else {
			params = append(params, tAny)
		}
	}
	ret := tVoid
	if d.RetType != nil {
		ret = c.resolveType(d.RetType)
	} else if ContainsYield(d.Body) {
		ret = &VType{Kind: "generator", Elem: tAny}
	} else {
		ret = tAny // unknown until body checked; refined by caller if needed
	}
	c.generics = saved
	return &VType{Kind: "fn", Params: params, Ret: ret}
}

func (c *Checker) checkStmts(stmts []Stmt, s *scope, top bool) *VType {
	if top {
		c.preRegister(stmts, s)
	}
	var last *VType = tVoid
	for _, st := range stmts {
		last = c.checkStmt(st, s)
	}
	return last
}

// checkBlockBody checks a block's statements; registers decls first for forward refs.
func (c *Checker) checkBlockBody(stmts []Stmt, parent *scope) *VType {
	s := newScope(parent)
	c.preRegister(stmts, s)
	var last *VType = tVoid
	for _, st := range stmts {
		last = c.checkStmt(st, s)
	}
	return last
}

func (c *Checker) checkStmt(st Stmt, s *scope) *VType {
	switch d := st.(type) {
	case *ExprStmt:
		return c.checkExpr(d.Expr, s)
	case *LetStmt:
		var vt *VType = tAny
		if d.Type != nil {
			vt = c.resolveType(d.Type)
		}
		if d.Value != nil {
			et := c.checkExpr(d.Value, s)
			if d.Type != nil && vt.Kind == "fixedarray" {
				if ll, ok := d.Value.(*ListLit); ok && len(ll.Elems) != vt.Len {
					c.errAt(d.GetSpan(), "fixed array length mismatch: expected %d, got %d", vt.Len, len(ll.Elems))
				}
			}
			if d.Type != nil {
				if !c.compatibleT(vt, et) {
					c.errAt(d.GetSpan(), "type mismatch: cannot assign %s to '%s' of type %s", et, d.Name, vt)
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
			if cv, ok := evalConstExpr(d.Value, c.constVals, c.constFns); ok {
				c.constVals[d.Name] = cv
			}
			if il, ok := d.Value.(*IntLit); ok {
				if c.constInts == nil {
					c.constInts = map[string]int64{}
				}
				c.constInts[d.Name] = il.Val
			}
			if ue, ok := d.Value.(*UnaryExpr); ok && ue.Op == "-" {
				if il, ok2 := ue.Expr.(*IntLit); ok2 {
					if c.constInts == nil {
						c.constInts = map[string]int64{}
					}
					c.constInts[d.Name] = -il.Val
				}
			}
		}
		sy := &sym{typ: vt, mutable: d.Mutable, isConst: d.Const, fnDepth: c.fnDepth}
		if d.Value != nil {
			if ue, ok := d.Value.(*UnaryExpr); ok && (ue.Op == "&" || ue.Op == "&mut") {
				if ve, ok2 := ue.Expr.(*VarExpr); ok2 {
					isMut := ue.Op == "&mut"
					s.addBorrow(ve.Name, isMut, d.GetSpan())
					sy.borrowTarget = ve.Name
					sy.borrowMut = isMut
					if bsy, ok3 := s.lookup(ve.Name); ok3 {
						if !bsy.isParam && bsy.fnDepth == c.fnDepth && c.fnDepth > 0 {
							sy.borrowLocal = true
							sy.borrowFnDepth = c.fnDepth
						}
					}
				}
			} else if ve, ok := d.Value.(*VarExpr); ok && vt.Kind == "ref" {
				if rsy, ok2 := s.lookup(ve.Name); ok2 && rsy.borrowTarget != "" {
					s.addBorrow(rsy.borrowTarget, vt.Mutable, d.GetSpan())
					sy.borrowTarget = rsy.borrowTarget
					sy.borrowMut = vt.Mutable
					sy.borrowLocal = rsy.borrowLocal
					sy.borrowFnDepth = rsy.borrowFnDepth
				}
			}
		}
		if d.Type == nil && d.Value != nil {
			if ll, isLL := d.Value.(*ListLit); isLL && len(ll.Elems) == 0 && vt.Kind == "list" && vt.Elem != nil && vt.Elem.Kind == "any" {
				sy.inferredEmpty = true
				sy.inferredList = true
			}
		}
		if d.Value != nil {
			c.assignLetArena(sy, d, s)
		}
		s.define(d.Name, sy)
		if d.Value != nil {
			c.markMovedExpr(d.Value, s)
		}
		return tVoid
	case *LetTupleStmt:
		vt := c.checkExpr(d.Value, s)
		if vt.Kind == "tuple" && len(vt.Params) != len(d.Names) {
			c.errAt(d.GetSpan(), "tuple destructuring expects %d element(s), got %d", len(d.Names), len(vt.Params))
		}
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			var et *VType = tAny
			if vt.Kind == "tuple" && i < len(vt.Params) {
				et = vt.Params[i]
			} else if vt.Kind == "list" && vt.Elem != nil {
				et = vt.Elem
			}
			s.define(name, &sym{typ: et, mutable: d.Mutable})
		}
		return tVoid
	case *FnDecl:
		// signature already pre-registered (top) or register now
		if _, ok := s.lookup(d.Name); !ok {
			s.define(d.Name, &sym{typ: c.fnSigOfDecl(d, "")})
		}
		if d.Const {
			names := map[string]bool{}
			for n := range c.constFns {
				names[n] = true
			}
			if msg := validateConstBody(d.Body, names); msg != "" {
				c.errAt(d.GetSpan(), "%s", msg)
			}
		}
		if d.Body != nil {
			retT := c.checkFnBody(d.Params, d.RetType, d.Generics, d.Body, s, d.GetSpan())
			c.checkFnContracts(d, retT, s)
		}
		return tVoid
	case *StructDecl:
		return tVoid // handled in preRegister
	case *EnumDecl:
		return tVoid // handled in preRegister
	case *InterfaceDecl:
		return tVoid // handled in preRegister
	case *ImplDecl:
		// methods checked in preRegister types; bodies here
		for _, m := range d.Methods {
			if _, isEnum := c.enums[d.TypeName]; isEnum && len(m.Params) > 0 && m.Params[0].Name == "self" && m.Params[0].Type == nil {
				m.Params[0].Type = &TypeExpr{Kind: TypNamed, Name: d.TypeName, Pos: m.Params[0].Pos}
			}
			retT := c.checkFnBody(m.Params, m.RetType, m.Generics, m.Body, s, m.GetSpan())
			c.checkFnContracts(m, retT, s)
		}
		return tVoid
	case *ImportStmt:
		alias := d.Alias
		if alias == "" {
			base := filepath.Base(d.Path)
			alias = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if _, already := s.vars[alias]; !already {
			c.checkImport(d, s)
		}
		return tVoid
	case *ReturnStmt:
		if c.fnDepth == 0 {
			c.errAt(d.GetSpan(), "'return' outside a function")
			return tVoid
		}
		var vt *VType = tVoid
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
			// Dangling reference check: cannot return a reference to a local variable
			if ue, ok := d.Value.(*UnaryExpr); ok && (ue.Op == "&" || ue.Op == "&mut") {
				if ve, ok2 := ue.Expr.(*VarExpr); ok2 {
					if bsy, ok3 := s.lookup(ve.Name); ok3 && !bsy.isParam && bsy.fnDepth == c.fnDepth {
						c.errAt(d.GetSpan(), "cannot return reference to local variable '%s' (dangling reference)", ve.Name)
					}
				}
			} else if ve, ok := d.Value.(*VarExpr); ok && vt.Kind == "ref" {
				if rsy, ok2 := s.lookup(ve.Name); ok2 && rsy.borrowLocal && rsy.borrowFnDepth == c.fnDepth {
					c.errAt(d.GetSpan(), "cannot return reference '%s' pointing to local variable '%s' (dangling reference)", ve.Name, rsy.borrowTarget)
				}
			}
			c.markMovedExpr(d.Value, s)
		}
		if len(c.retStack) > 0 {
			exp := c.retStack[len(c.retStack)-1]
			if exp != nil && exp.Kind != "any" && !c.compatibleT(exp, vt) {
				c.errAt(d.GetSpan(), "return type mismatch: expected %s, got %s", exp, vt)
			}
		}
		return tVoid
	case *WhileStmt:
		ct := c.checkExpr(d.Cond, s)
		if ct.Kind != "bool" && ct.Kind != "any" && ct.Kind != "typevar" {
			c.errAt(d.GetSpan(), "while condition must be bool, got %s", ct)
		}
		c.loopDepth++
		snapW := c.snapFreed()
		c.checkBlockBody(d.Body, s)
		c.freedArenas = unionFreed(snapW, c.freedArenas)
		c.loopDepth--
		return tVoid
	case *ForStmt:
		it := c.checkExpr(d.Iter, s)
		var elemT *VType = tAny
		switch it.Kind {
		case "list":
			elemT = it.Elem
		case "map":
			elemT = it.Key
		case "string":
			elemT = tString
		case "generator":
			elemT = it.Elem
		case "any", "typevar":
			elemT = tAny
		default:
			c.errAt(d.GetSpan(), "cannot iterate over %s", it)
		}
		bs := newScope(s)
		bs.define(d.Var, &sym{typ: elemT})
		c.loopDepth++
		snapFor := c.snapFreed()
		c.checkBlockBody(d.Body, bs)
		c.freedArenas = unionFreed(snapFor, c.freedArenas)
		c.loopDepth--
		return tVoid
	case *BreakStmt:
		if c.loopDepth == 0 {
			c.errAt(d.GetSpan(), "'break' outside a loop")
		}
		return tVoid
	case *ContinueStmt:
		if c.loopDepth == 0 {
			c.errAt(d.GetSpan(), "'continue' outside a loop")
		}
		return tVoid
	case *UnsafeStmt:
		c.unsafeDepth++
		c.checkBlockBody(d.Body, s)
		c.unsafeDepth--
		return tVoid
	case *YieldStmt:
		if c.fnDepth == 0 {
			c.errAt(d.GetSpan(), "'yield' outside a function")
		}
		c.checkExpr(d.Value, s)
		return tVoid
	case *DeferStmt:
		if _, isCall := d.Expr.(*CallExpr); !isCall {
			c.errAt(d.GetSpan(), "defer requires a call expression")
		}
		c.checkExpr(d.Expr, s)
		return tVoid
	case *ThrowStmt:
		c.checkExpr(d.Value, s)
		return tVoid
	case *TryStmt:
		c.checkBlockBody(d.Body, s)
		if d.CatchBody != nil {
			cs := newScope(s)
			cs.define(d.CatchVar, &sym{typ: tAny})
			c.checkBlockBody(d.CatchBody, cs)
		}
		if d.Finally != nil {
			c.checkBlockBody(d.Finally, s)
		}
		return tVoid
	case *BlockStmt:
		c.checkBlockBody(d.Stmts, s)
		return tVoid
	}
	return tAny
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
	if stdlibNames[d.Path] {
		s.define(alias, &sym{typ: stdlibModuleType(d.Path)})
		return
	}
	// file module
	fpath := resolveImportPath(d.Path, c.fileDir)
	abs, _ := filepath.Abs(fpath)
	if abs != "" && !c.visited[abs] {
		data, err := os.ReadFile(fpath)
		if err == nil {
			if prog, perr := ParseSource(string(data), fpath); perr == nil {
				// check in isolated checker; collect exports
				sub := &Checker{structs: map[string]*structInfo{}, enums: map[string]*enumInfo{}, ifaces: map[string]*ifaceInfo{}, file: fpath, visited: c.visited, taints: map[Expr]int{}, freedArenas: map[int]bool{}, drops: map[string]bool{}}
				sub.fileDir = filepath.Dir(abs)
				sub.visited[abs] = true
				// share struct/enum registry so cross-module types resolve
				for k, v := range c.structs {
					sub.structs[k] = v
				}
				for k, v := range c.enums {
					sub.enums[k] = v
				}
				scope := sub.builtinScope()
				sub.preRegister(prog, scope)
				exports := map[string]*VType{}
				for _, st := range prog {
					switch dd := st.(type) {
					case *FnDecl:
						if sig, ok2 := scope.vars[dd.Name]; ok2 {
							exports[dd.Name] = sig.typ
						}
					case *LetStmt:
						exports[dd.Name] = tAny
					case *StructDecl:
						exports[dd.Name] = &VType{Kind: "structtype", Name: dd.Name}
					case *EnumDecl:
						exports[dd.Name] = &VType{Kind: "enumtype", Name: dd.Name}
					}
					sub.checkStmt(st, scope)
				}
				// merge module struct/enum definitions back so the importing
				// file resolves field/method types precisely
				for k, v := range sub.structs {
					c.structs[k] = v
				}
				for k, v := range sub.enums {
					if c.enums == nil {
						c.enums = map[string]*enumInfo{}
					}
					c.enums[k] = v
				}
				for k, v := range sub.drops {
					if c.drops == nil {
						c.drops = map[string]bool{}
					}
					c.drops[k] = v
				}
				c.errors = append(c.errors, sub.errors...)
				mt := &VType{Kind: "module", Name: alias, Members: exports}
				s.define(alias, &sym{typ: mt})
				return
			} else {
				c.errAt(d.GetSpan(), "import %s: %v", d.Path, perr)
				s.define(alias, &sym{typ: tAny})
				return
			}
		}
	}
	// already visited (cycle) or unreadable: permissive module
	s.define(alias, &sym{typ: &VType{Kind: "module", Name: alias, Members: map[string]*VType{}}})
}

func contractExprText(e Expr) string {
	p := &printer{}
	return p.expr(e, 0)
}

func (c *Checker) checkFnContracts(d *FnDecl, retT *VType, outer *scope) {
	if len(d.Requires) == 0 && len(d.Ensures) == 0 {
		return
	}
	savedGen := c.generics
	if len(d.Generics) > 0 {
		c.generics = append([]string{}, d.Generics...)
	}
	defer func() { c.generics = savedGen }()
	ps := newScope(outer)
	for _, g := range d.Generics {
		ps.define(g, &sym{typ: &VType{Kind: "typevar", Name: g}})
	}
	for _, prm := range d.Params {
		var pt *VType = tAny
		if prm.Type != nil {
			pt = c.resolveType(prm.Type)
		}
		ps.define(prm.Name, &sym{typ: pt})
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
			rt = tAny
		}
		es.define("result", &sym{typ: rt})
		for _, ens := range d.Ensures {
			et := c.checkExpr(ens, es)
			if et.Kind != "bool" && et.Kind != "any" && et.Kind != "typevar" {
				c.errAt(ens.GetSpan(), "ensures contract must be bool, got %s", et)
			}
		}
	}
}

func (c *Checker) checkFnBody(params []Param, retType *TypeExpr, generics []string, body []Stmt, outer *scope, span Span) *VType {
	savedGenerics := c.generics
	if len(generics) > 0 {
		c.generics = append([]string{}, generics...)
	}
	s := newScope(outer)
	for _, g := range generics {
		s.define(g, &sym{typ: &VType{Kind: "typevar", Name: g}})
	}
	for _, prm := range params {
		var pt *VType = tAny
		if prm.Type != nil {
			pt = c.resolveType(prm.Type)
		}
		psy := &sym{typ: pt, mutable: true, isParam: true, fnDepth: c.fnDepth + 1}
		if pt.Kind == "arena" {
			c.arenaSeq++
			psy.isArena = true
			psy.arenaID = c.arenaSeq
		}
		s.define(prm.Name, psy)
	}
	var declared *VType
	if retType != nil {
		declared = c.resolveType(retType)
	}
	c.fnDepth++
	savedLoop := c.loopDepth
	c.loopDepth = 0
	savedFreed := c.freedArenas
	c.freedArenas = map[int]bool{}
	defer func() { c.freedArenas = savedFreed }()
	c.retStack = append(c.retStack, declared)
	c.retInfer = append(c.retInfer, nil)
	// body statements (not new scope beyond params scope is fine: use checkBlockBody-like on same s)
	c.preRegister(body, s)
	var last *VType = tVoid
	for _, st := range body {
		last = c.checkStmt(st, s)
	}
	inferred := c.retInfer[len(c.retInfer)-1]
	c.retInfer = c.retInfer[:len(c.retInfer)-1]
	c.retStack = c.retStack[:len(c.retStack)-1]
	c.loopDepth = savedLoop
	c.fnDepth--
	c.generics = savedGenerics
	// implicit return: last expr statement value
	if declared != nil {
		if len(body) > 0 {
			if _, isExpr := body[len(body)-1].(*ExprStmt); isExpr {
				if !c.compatibleT(declared, last) && last.Kind != "void" {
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
			r = unify(r, t)
		}
		return r
	}
	if len(body) > 0 {
		if _, isExpr := body[len(body)-1].(*ExprStmt); isExpr {
			return last
		}
	}
	return tVoid
}

// ---------- Expressions ----------

func (c *Checker) checkExpr(e Expr, s *scope) *VType {
	t := c.checkExprInner(e, s)
	if c.types != nil {
		c.types[e] = t
	}
	if c.taints != nil {
		c.taints[e] = c.computeTaint(e, t, s)
	}
	if ce, ok := e.(*CallExpr); ok {
		c.checkArenaCall(ce, s)
	}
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
				if vs, ok4 := s.lookup(ve.Name); ok4 && vs.typ != nil && vs.typ.Kind == "module" && vs.typ.Name == "arena" {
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
	return t != nil && t.Kind == "struct" && c.drops[t.Name]
}

// markMovedExpr marks drop-typed variables moved out by an expression in a
// move position (let-init, assignment RHS, return, call args, containers).
func (c *Checker) markMovedExpr(e Expr, s *scope) {
	if e == nil {
		return
	}
	switch ex := e.(type) {
	case *VarExpr:
		if sy, ok := s.lookup(ex.Name); ok && c.isDropType(sy.typ) {
			sy.moved = true
		}
	case *ListLit:
		for _, el := range ex.Elems {
			c.markMovedExpr(el, s)
		}
	case *DictLit:
		for i := range ex.Keys {
			c.markMovedExpr(ex.Keys[i], s)
			c.markMovedExpr(ex.Values[i], s)
		}
	}
}

func rootVarOf(e Expr) *VarExpr {
	switch ex := e.(type) {
	case *VarExpr:
		return ex
	case *FieldExpr:
		return rootVarOf(ex.Obj)
	case *IndexExpr:
		return rootVarOf(ex.Obj)
	case *SliceExpr:
		return rootVarOf(ex.Obj)
	}
	return nil
}

// checkArenaCall enforces arena escape/lifecycle rules for a call site.
// Runs after argument types/taints are recorded.
func (c *Checker) checkArenaCall(ex *CallExpr, s *scope) {
	if c.unsafeDepth == 0 {
		if fe, ok := ex.Fn.(*FieldExpr); ok {
			if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
				if sy, ok3 := s.lookup(ve.Name); ok3 && sy.typ != nil && sy.typ.Kind == "module" && sy.typ.Name == "raw" && fe.Name == "ptr" {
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
		if sy, found := s.lookup(ve.Name); found && !sy.builtin {
			// user function: arguments move
		} else if found {
			// other builtins (map/filter/...) consume callbacks, not
			// drop structs typically; fall through to marking
		}
	}
	for _, a := range ex.Args {
		c.markMovedExpr(a, s)
	}
}

func (c *Checker) checkExprInner(e Expr, s *scope) *VType {
	switch ex := e.(type) {
	case *IntLit:
		return tInt
	case *FloatLit:
		return tFloat
	case *StringLit:
		return tString
	case *BoolLit:
		return tBool
	case *NilLit:
		return tNone
	case *ListLit:
		var elem *VType = tAny
		if len(ex.Elems) > 0 {
			elem = c.checkExpr(ex.Elems[0], s)
			for _, el := range ex.Elems[1:] {
				et := c.checkExpr(el, s)
				elem = unify(elem, et)
			}
		}
		return listOf(elem)
	case *TupleLit:
		elems := make([]*VType, len(ex.Elems))
		for i, el := range ex.Elems {
			elems[i] = c.checkExpr(el, s)
		}
		return tupleOf(elems)
	case *TryPropExpr:
		et := c.checkExpr(ex.Expr, s)
		if c.fnDepth == 0 {
			c.errAt(ex.GetSpan(), "operator '?' can only be used inside a function")
			return tAny
		}
		switch et.Kind {
		case "result":
			if et.Elem != nil {
				return et.Elem
			}
			return tAny
		case "option":
			if et.Elem != nil {
				return et.Elem
			}
			return tAny
		case "any", "typevar":
			return tAny
		default:
			c.errAt(ex.GetSpan(), "operator '?' requires Result or Option, got %s", et)
			return tAny
		}
	case *DictLit:
		var kt, vt *VType = tAny, tAny
		for i, k := range ex.Keys {
			kty := c.checkExpr(k, s)
			vty := c.checkExpr(ex.Values[i], s)
			if i == 0 {
				kt, vt = kty, vty
			} else {
				kt = unify(kt, kty)
				vt = unify(vt, vty)
			}
		}
		return mapOf(kt, vt)
	case *VarExpr:
		if sy, ok := s.lookup(ex.Name); ok {
			if sy.moved {
				c.errAt(ex.GetSpan(), "use of moved value '%s'", ex.Name)
			}
			if _, hasMut := s.activeBorrows(ex.Name); hasMut {
				c.errAt(ex.GetSpan(), "cannot use '%s' because it is mutably borrowed", ex.Name)
			}
			if sy.arenaID != 0 && !sy.isArena && c.freedArenas[sy.arenaID] {
				c.errAt(ex.GetSpan(), "use of arena value after free")
			}
			// generic type param referenced as value: treat as any
			if sy.typ.Kind == "typevar" {
				return tAny
			}
			return sy.typ
		}
		// struct/enum type names pre-registered too; check registries
		if _, ok := c.structs[ex.Name]; ok {
			return &VType{Kind: "structtype", Name: ex.Name}
		}
		if _, ok := c.enums[ex.Name]; ok {
			return &VType{Kind: "enumtype", Name: ex.Name}
		}
		if hint := didYouMeanScope(ex.Name, s); hint != "" {
			c.errAt(ex.GetSpan(), "undefined variable '%s' (did you mean '%s'?)", ex.Name, hint)
		} else {
			c.errAt(ex.GetSpan(), "undefined variable '%s'", ex.Name)
		}
		return tAny
	case *BinaryExpr:
		return c.checkBinary(ex, s)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			isMut := ex.Op == "&mut"
			if ve, ok := ex.Expr.(*VarExpr); ok {
				sy, found := s.lookup(ve.Name)
				if !found {
					if hint := didYouMeanScope(ve.Name, s); hint != "" {
						c.errAt(ex.GetSpan(), "undefined variable '%s' (did you mean '%s'?)", ve.Name, hint)
					} else {
						c.errAt(ex.GetSpan(), "undefined variable '%s'", ve.Name)
					}
					return refOf(tAny, isMut)
				}
				if sy.moved {
					c.errAt(ex.GetSpan(), "cannot borrow moved value '%s'", ve.Name)
				}
				if isMut && !sy.mutable && !(sy.typ != nil && sy.typ.Kind == "ref" && sy.typ.Mutable) {
					c.errAt(ex.GetSpan(), "cannot borrow immutable variable '%s' as mutable (declare with 'let mut %s')", ve.Name, ve.Name)
				}
				hasShared, hasMut := s.activeBorrows(ve.Name)
				if isMut && (hasShared || hasMut) {
					c.errAt(ex.GetSpan(), "cannot borrow '%s' as mutable because it is already borrowed", ve.Name)
				} else if !isMut && hasMut {
					c.errAt(ex.GetSpan(), "cannot borrow '%s' as immutable because it is already mutably borrowed", ve.Name)
				}
				if c.types != nil {
					c.types[ve] = sy.typ
				}
				return refOf(sy.typ, isMut)
			}
			et := c.checkExpr(ex.Expr, s)
			return refOf(et, isMut)
		}
		et := c.checkExpr(ex.Expr, s)
		switch ex.Op {
		case "*":
			if et.Kind == "ref" {
				return et.Elem
			}
			if et.Kind == "any" || et.Kind == "typevar" {
				return tAny
			}
			c.errAt(ex.GetSpan(), "cannot dereference non-reference type %s", et)
			return tAny
		case "-":
			if et.Kind == "int" || et.Kind == "float" || et.Kind == "bigint" || et.Kind == "decimal" {
				return et
			}
			return tAny
		case "!":
			return tBool
		case "~":
			if et.Kind == "int" || et.Kind == "any" || et.Kind == "typevar" {
				return tInt
			}
			c.errAt(ex.GetSpan(), "operator ~ requires an int operand, got %s", et)
			return tInt
		}
		return tAny
	case *CallExpr:
		return c.checkCall(ex, s)
	case *IndexExpr:
		ot := c.checkExpr(ex.Obj, s)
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
				return tFloat
			default:
				return tInt
			}
		case "rawptr":
			return tInt
		case "rawbuf":
			return tInt
		case "list":
			return ot.Elem
		case "map":
			return ot.Val
		case "string":
			return tString
		case "any", "typevar":
			return tAny
		case "option":
			return ot.Elem
		}
		return tAny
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
		return tAny
	case *FieldExpr:
		return c.checkField(ex, s)
	case *AssignExpr:
		return c.checkAssign(ex, s)
	case *IfExpr:
		ct := c.checkExpr(ex.Cond, s)
		if ct.Kind != "bool" && ct.Kind != "any" && ct.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "if condition must be bool, got %s", ct)
		}
		snapF := c.snapFreed()
		tt := c.checkBlockBody(ex.Then, s)
		thenFreed := c.snapFreed()
		c.freedArenas = snapF
		var et *VType = tVoid
		hasElse := ex.Else != nil
		if hasElse {
			et = c.checkBlockBody(ex.Else, s)
		}
		c.freedArenas = unionFreed(unionFreed(snapF, thenFreed), c.freedArenas)
		if hasElse {
			// branch value = trailing expr type; checkBlockBody returns last stmt type
			return unify(tt, et)
		}
		return tt
	case *BlockExpr:
		return c.checkBlockBody(ex.Stmts, s)
	case *FnExpr:
		return c.checkFnExpr(ex, s)
	case *MatchExpr:
		return c.checkMatch(ex, s)
	case *SpawnExpr:
		if c.freeVarTaint(ex.Body, s) != 0 {
			c.errAt(ex.GetSpan(), "arena value captured by spawn")
		}
		// a spawn body is function-like: return is allowed, loops reset
		c.fnDepth++
		savedLoop := c.loopDepth
		c.loopDepth = 0
		c.retStack = append(c.retStack, nil)
		c.checkBlockBody(ex.Body, s)
		c.retStack = c.retStack[:len(c.retStack)-1]
		c.loopDepth = savedLoop
		c.fnDepth--
		return &VType{Kind: "fiber"}
	case *RecvExpr:
		ct := c.checkExpr(ex.Ch, s)
		if ct.Kind == "chan" {
			return ct.Elem
		}
		return tAny
	}
	return tAny
}

func (c *Checker) checkFnExpr(ex *FnExpr, s *scope) *VType {
	inner := newScope(s)
	var paramTypes []*VType
	for _, g := range ex.Generics {
		inner.define(g, &sym{typ: &VType{Kind: "typevar", Name: g}})
	}
	savedGen := c.generics
	if len(ex.Generics) > 0 {
		c.generics = append([]string{}, ex.Generics...)
	}
	for _, prm := range ex.Params {
		var pt *VType = tAny
		if prm.Type != nil {
			pt = c.resolveType(prm.Type)
		}
		paramTypes = append(paramTypes, pt)
		psy := &sym{typ: pt, mutable: true, isParam: true, fnDepth: c.fnDepth + 1}
		if pt.Kind == "arena" {
			c.arenaSeq++
			psy.isArena = true
			psy.arenaID = c.arenaSeq
		}
		inner.define(prm.Name, psy)
	}
	var declared *VType
	if ex.RetType != nil {
		declared = c.resolveType(ex.RetType)
	}
	c.generics = savedGen
	c.fnDepth++
	savedLoop := c.loopDepth
	c.loopDepth = 0
	savedFreedFn := c.freedArenas
	c.freedArenas = map[int]bool{}
	defer func() { c.freedArenas = savedFreedFn }()
	c.retStack = append(c.retStack, declared)
	c.retInfer = append(c.retInfer, nil)
	c.preRegister(ex.Body, inner)
	var last *VType = tVoid
	for _, st := range ex.Body {
		last = c.checkStmt(st, inner)
	}
	inferred := c.retInfer[len(c.retInfer)-1]
	c.retInfer = c.retInfer[:len(c.retInfer)-1]
	c.retStack = c.retStack[:len(c.retStack)-1]
	c.loopDepth = savedLoop
	c.fnDepth--
	ret := declared
	if ret == nil {
		if len(inferred) > 0 {
			ret = inferred[0]
			for _, t := range inferred[1:] {
				ret = unify(ret, t)
			}
		} else if len(ex.Body) > 0 {
			if _, isExpr := ex.Body[len(ex.Body)-1].(*ExprStmt); isExpr {
				ret = last
			} else {
				ret = tVoid
			}
		} else {
			ret = tVoid
		}
	}
	ft := fnType(paramTypes, ret)
	if ex.Name != "" {
		s.define(ex.Name, &sym{typ: ft})
	}
	return ft
}

func (c *Checker) checkBinary(ex *BinaryExpr, s *scope) *VType {
	if ex.Op == "<-" {
		ct := c.checkExpr(ex.Left, s)
		vt := c.checkExpr(ex.Right, s)
		if ct.Kind == "chan" && !c.compatibleT(ct.Elem, vt) {
			c.errAt(ex.GetSpan(), "cannot send %s on chan<%s>", vt, ct.Elem)
		}
		return tVoid
	}
	if ex.Op == "??" {
		lt := c.checkExpr(ex.Left, s)
		rt := c.checkExpr(ex.Right, s)
		if lt.Kind == "option" {
			if c.compatibleT(lt.Elem, rt) {
				return lt.Elem
			}
			return unify(lt.Elem, rt)
		}
		if lt.Kind == "none" {
			return rt
		}
		return unify(lt, rt)
	}
	lt := c.checkExpr(ex.Left, s)
	rt := c.checkExpr(ex.Right, s)
	if lt.Kind == "bigint" || rt.Kind == "bigint" || lt.Kind == "decimal" || rt.Kind == "decimal" {
		switch ex.Op {
		case "+", "-", "*", "/", "%", "**":
			if lt.Kind == "float" || rt.Kind == "float" {
				return tFloat
			}
			if lt.Kind == "decimal" || rt.Kind == "decimal" {
				return &VType{Kind: "decimal"}
			}
			return &VType{Kind: "bigint"}
		case "==", "!=", "<", "<=", ">", ">=":
			return tBool
		}
	}
	switch ex.Op {
	case "+":
		if lt.Kind == "string" && rt.Kind == "string" {
			return tString
		}
		if lt.Kind == "list" && rt.Kind == "list" {
			return listOf(unify(lt.Elem, rt.Elem))
		}
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return tFloat
			}
			return tInt
		}
		if lt.Kind == "string" || rt.Kind == "string" {
			c.errAt(ex.GetSpan(), "operator + requires two numbers or two strings, got %s and %s", lt, rt)
			return tAny
		}
		return tAny
	case "-", "*":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return tFloat
			}
			return tInt
		}
		if lt.Kind == "any" || rt.Kind == "any" || lt.Kind == "typevar" || rt.Kind == "typevar" {
			return tAny
		}
		return tAny
	case "/":
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			if lt.Kind == "float" || rt.Kind == "float" {
				return tFloat
			}
			return tInt
		}
		return tAny
	case "%":
		if lt.Kind == "int" && rt.Kind == "int" {
			return tInt
		}
		if isNumKind(lt.Kind) && isNumKind(rt.Kind) {
			return tFloat
		}
		return tAny
	case "**":
		if lt.Kind == "float" || rt.Kind == "float" {
			return tFloat
		}
		if lt.Kind == "int" && rt.Kind == "int" {
			return tInt
		}
		return tAny
	case "==", "!=", "<", "<=", ">", ">=":
		return tBool
	case "&&", "||":
		if lt.Kind != "bool" && lt.Kind != "any" && lt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires bool operands, got %s", ex.Op, lt)
		}
		if rt.Kind != "bool" && rt.Kind != "any" && rt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires bool operands, got %s", ex.Op, rt)
		}
		return tBool
	case "in":
		return tBool
	case "&", "|", "^", "<<", ">>":
		if lt.Kind != "int" && lt.Kind != "any" && lt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires int operands, got %s", ex.Op, lt)
		}
		if rt.Kind != "int" && rt.Kind != "any" && rt.Kind != "typevar" {
			c.errAt(ex.GetSpan(), "operator %s requires int operands, got %s", ex.Op, rt)
		}
		return tInt
	}
	return tAny
}

func (c *Checker) checkAssign(ex *AssignExpr, s *scope) *VType {
	vt := c.checkExpr(ex.Value, s)
	defer func() {
		if ve, ok := ex.Target.(*VarExpr); ok {
			if sy, ok2 := s.lookup(ve.Name); ok2 {
				sy.moved = false
			}
		}
		c.markMovedExpr(ex.Value, s)
	}()
	if rt := c.taints[ex.Value]; rt != 0 {
		switch tgt := ex.Target.(type) {
		case *VarExpr:
			if sy, ok := s.lookup(tgt.Name); ok && sy.arenaID != rt {
				c.errAt(ex.GetSpan(), "arena value assigned to non-arena variable")
			}
		case *FieldExpr:
			if rv := rootVarOf(tgt); rv != nil {
				if sy, ok := s.lookup(rv.Name); !ok || sy.arenaID != rt {
					c.errAt(ex.GetSpan(), "arena value stored into non-arena container")
				}
			}
		case *IndexExpr:
			if rv := rootVarOf(tgt); rv != nil {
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
			if hint := didYouMeanScope(tgt.Name, s); hint != "" {
				c.errAt(ex.GetSpan(), "assignment to undefined variable '%s' (did you mean '%s'?)", tgt.Name, hint)
			} else {
				c.errAt(ex.GetSpan(), "assignment to undefined variable '%s'", tgt.Name)
			}
			return vt
		}
		if sy.builtin {
			c.errAt(ex.GetSpan(), "cannot assign to builtin '%s'", tgt.Name)
			return vt
		}
		if !sy.mutable {
			c.errAt(ex.GetSpan(), "cannot assign to immutable '%s' (declare it with 'let mut')", tgt.Name)
			return vt
		}
		if hasShared, hasMut := s.activeBorrows(tgt.Name); hasShared || hasMut {
			c.errAt(ex.GetSpan(), "cannot assign to '%s' because it is borrowed", tgt.Name)
		}
		if ex.Op != "=" {
			if sy.typ != nil && sy.typ.Kind == "fixedarray" {
				c.errAt(ex.GetSpan(), "compound assignment on a fixed-size array variable is not supported")
			}
			return sy.typ
		}
		if !c.compatibleT(sy.typ, vt) {
			c.errAt(ex.GetSpan(), "type mismatch: cannot assign %s to '%s' (%s)", vt, tgt.Name, sy.typ)
		}
		return sy.typ
	case *UnaryExpr:
		if tgt.Op == "*" {
			rt := c.checkExpr(tgt.Expr, s)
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
		c.checkExpr(tgt.Index, s)
		if ot.Kind == "list" {
			return ot.Elem
		}
		if ot.Kind == "map" {
			return ot.Val
		}
		return tAny
	case *FieldExpr:
		ot := c.checkExpr(tgt.Obj, s)
		if ot.Kind == "ref" {
			if !ot.Mutable {
				c.errAt(ex.GetSpan(), "cannot mutate field '%s' through immutable reference '%s'", tgt.Name, ot)
			}
			ot = ot.Elem
		}
		if ot.Kind == "struct" && ot.StructFields != nil {
			if ft, ok := ot.StructFields[tgt.Name]; ok {
				if ex.Op == "=" && !c.compatibleT(ft, vt) {
					c.errAt(ex.GetSpan(), "type mismatch for field '%s': expected %s, got %s", tgt.Name, ft, vt)
				}
				return ft
			}
		}
		return tAny
	}
	c.errAt(ex.GetSpan(), "invalid assignment target")
	return vt
}

// methodTypeOn returns the fn type for a method/builtin field on receiver type rt, or nil.
func (c *Checker) methodTypeOn(rt *VType, name string) *VType {
	switch rt.Kind {
	case "struct":
		if info := c.structs[rt.Name]; info != nil {
			if mt, ok := info.methods[name]; ok {
				// substitute type args from receiver
				m := map[string]*VType{}
				for i, g := range info.generics {
					if i < len(rt.TypeArgs) {
						m[g] = rt.TypeArgs[i]
					}
				}
				nt := fnType(append([]*VType{}, mt.Params...), substTypeVars(mt.Ret, m))
				for i, p := range nt.Params {
					nt.Params[i] = substTypeVars(p, m)
				}
				return nt
			}
		}
		return nil
	case "list":
		elem := rt.Elem
		switch name {
		case "push", "append":
			return fnType([]*VType{elem}, rt)
		case "pop":
			return fnType(nil, elem)
		case "len":
			return fnType(nil, tInt)
		case "map":
			return fnType([]*VType{tAny}, listOf(tAny))
		case "filter":
			return fnType([]*VType{tAny}, rt)
		case "reduce":
			return fnType([]*VType{tAny, tAny}, tAny)
		case "sum":
			return fnType(nil, elem)
		case "join":
			return fnType([]*VType{tString}, tString)
		case "contains":
			return fnType([]*VType{elem}, tBool)
		case "index":
			return fnType([]*VType{elem}, tInt)
		case "slice":
			return fnType([]*VType{tInt, tInt}, rt)
		case "reverse":
			return fnType(nil, rt)
		case "sort", "sorted":
			return fnType(nil, rt)
		case "first":
			return fnType(nil, elem)
		case "last":
			return fnType(nil, elem)
		}
	case "string":
		switch name {
		case "upper":
			return fnType(nil, tString)
		case "lower":
			return fnType(nil, tString)
		case "trim":
			return fnType(nil, tString)
		case "split":
			return fnType([]*VType{tString}, listOf(tString))
		case "join":
			return fnType([]*VType{tAny}, tString)
		case "contains":
			return fnType([]*VType{tString}, tBool)
		case "starts_with":
			return fnType([]*VType{tString}, tBool)
		case "ends_with":
			return fnType([]*VType{tString}, tBool)
		case "replace":
			return fnType([]*VType{tString, tString}, tString)
		case "len":
			return fnType(nil, tInt)
		case "chars":
			return fnType(nil, listOf(tString))
		case "repeat":
			return fnType([]*VType{tInt}, tString)
		}
	case "map":
		switch name {
		case "len":
			return fnType(nil, tInt)
		case "keys":
			return fnType(nil, listOf(rt.Key))
		case "values":
			return fnType(nil, listOf(rt.Val))
		case "entries":
			return fnType(nil, listOf(tupleOf([]*VType{rt.Key, rt.Val})))
		case "get":
			return fnType([]*VType{rt.Key}, optionOf(rt.Val))
		case "has":
			return fnType([]*VType{rt.Key}, tBool)
		case "delete", "remove":
			return fnType([]*VType{rt.Key}, tBool)
		}
	case "fiber":
		switch name {
		case "join", "await", "wait":
			return fnType(nil, tAny)
		case "done":
			return fnType(nil, tBool)
		}
	case "listener":
		switch name {
		case "accept":
			return fnType(nil, &VType{Kind: "conn"})
		case "addr":
			return fnType(nil, tString)
		case "close":
			return fnType(nil, tVoid)
		}
	case "conn":
		switch name {
		case "read":
			return fnType([]*VType{tInt}, tString)
		case "read_line":
			return fnType(nil, tString)
		case "write":
			return fnType([]*VType{tString}, tInt)
		case "close":
			return fnType(nil, tVoid)
		}
	case "http-server":
		switch name {
		case "addr":
			return fnType(nil, tString)
		case "close":
			return fnType(nil, tVoid)
		}
	case "generator":
		switch name {
		case "next":
			return fnType(nil, optionOf(rt.Elem))
		case "close":
			return fnType(nil, tVoid)
		}
	case "bigint":
		switch name {
		case "to_int":
			return fnType(nil, tInt)
		case "abs":
			return fnType(nil, rt)
		}
	case "decimal":
		switch name {
		case "to_int":
			return fnType(nil, tInt)
		case "abs":
			return fnType(nil, rt)
		}
	case "arena":
		switch name {
		case "alloc":
			return fnType([]*VType{tAny}, tAny)
		case "free":
			return fnType(nil, tVoid)
		}
	case "rawptr":
		switch name {
		case "get_u8", "get_u32":
			return fnType(nil, tInt)
		case "get_f64":
			return fnType(nil, tFloat)
		case "set_u8", "set_u32":
			return fnType([]*VType{tInt}, tInt)
		case "set_f64":
			return fnType([]*VType{tFloat}, tFloat)
		case "add":
			return fnType([]*VType{tInt}, rt)
		case "offset":
			return fnType(nil, tInt)
		case "base":
			return fnType(nil, &VType{Kind: "rawbuf"})
		case "remaining":
			return fnType(nil, tInt)
		}
	case "rawbuf":
		switch name {
		case "len":
			return fnType(nil, tInt)
		case "get":
			return fnType([]*VType{tInt}, tInt)
		case "set":
			return fnType([]*VType{tInt, tInt}, tInt)
		case "u16_at", "u32_at", "u64_at":
			return fnType([]*VType{tInt}, tInt)
		case "f64_at":
			return fnType([]*VType{tInt}, tFloat)
		case "put_u16", "put_u32", "put_u64":
			return fnType([]*VType{tInt, tInt}, tInt)
		case "put_f64":
			return fnType([]*VType{tInt, tFloat}, tFloat)
		case "slice":
			return fnType([]*VType{tInt, tInt}, rt)
		case "to_string":
			return fnType(nil, tString)
		case "append_str":
			return fnType([]*VType{tString}, rt)
		}
	case "fixedarray":
		switch name {
		case "len":
			return fnType(nil, tInt)
		case "get":
			return fnType([]*VType{tInt}, rt.Elem)
		case "set":
			return fnType([]*VType{tInt, rt.Elem}, rt.Elem)
		case "sum", "min", "max":
			return fnType(nil, rt.Elem)
		case "to_list":
			return fnType(nil, listOf(rt.Elem))
		}
	case "array":
		var elemT *VType = tInt
		if rt.Name == "f64" {
			elemT = tFloat
		}
		switch name {
		case "len":
			return fnType(nil, tInt)
		case "get":
			return fnType([]*VType{tInt}, elemT)
		case "set":
			return fnType([]*VType{tInt, elemT}, elemT)
		case "push":
			return fnType([]*VType{elemT}, rt)
		case "sum", "min", "max":
			return fnType(nil, elemT)
		case "to_list":
			return fnType(nil, listOf(elemT))
		}
	case "set":
		switch name {
		case "add":
			return fnType([]*VType{rt.Elem}, rt)
		case "remove", "has", "contains":
			return fnType([]*VType{rt.Elem}, tBool)
		case "len":
			return fnType(nil, tInt)
		case "is_empty":
			return fnType(nil, tBool)
		case "clear":
			return fnType(nil, rt)
		case "union", "intersect", "difference":
			return fnType([]*VType{rt}, rt)
		case "to_list":
			return fnType(nil, listOf(rt.Elem))
		}
	case "regex":
		switch name {
		case "match":
			return fnType([]*VType{tString}, tBool)
		case "find":
			return fnType([]*VType{tString}, optionOf(tString))
		case "find_all":
			return fnType([]*VType{tString}, listOf(tString))
		case "groups":
			return fnType([]*VType{tString}, optionOf(listOf(tString)))
		case "replace":
			return fnType([]*VType{tString, tString}, tString)
		case "split":
			return fnType([]*VType{tString}, listOf(tString))
		}
	case "datetime":
		switch name {
		case "format":
			return fnType([]*VType{tString}, tString)
		case "timestamp":
			return fnType(nil, tFloat)
		case "weekday":
			return fnType(nil, tInt)
		case "add_seconds":
			return fnType([]*VType{tAny}, rt)
		case "add_days":
			return fnType([]*VType{tInt}, rt)
		}
	case "option":
		switch name {
		case "unwrap":
			return fnType(nil, rt.Elem)
		case "unwrap_or":
			return fnType([]*VType{rt.Elem}, rt.Elem)
		case "is_some":
			return fnType(nil, tBool)
		case "is_none":
			return fnType(nil, tBool)
		case "map":
			return fnType([]*VType{tAny}, tAny)
		}
	case "result":
		switch name {
		case "unwrap":
			return fnType(nil, rt.Elem)
		case "is_ok":
			return fnType(nil, tBool)
		case "is_err":
			return fnType(nil, tBool)
		}
	}
	return nil
}

func (c *Checker) checkField(ex *FieldExpr, s *scope) *VType {
	ot := c.checkExpr(ex.Obj, s)
	if ex.Optional {
		// ?. on option<T> yields the field/method type of T (or none at runtime)
		if ot.Kind == "option" {
			inner := c.fieldTypeOn(ot.Elem, ex.Name, ex.GetSpan())
			if inner == nil {
				return tAny
			}
			return inner
		}
		if ot.Kind == "any" {
			return tAny
		}
		// ?. on non-option: still allowed, type = field type
		return c.fieldTypeOn(ot, ex.Name, ex.GetSpan())
	}
	return c.fieldTypeOn(ot, ex.Name, ex.GetSpan())
}

func (c *Checker) fieldTypeOn(ot *VType, name string, span Span) *VType {
	if ot == nil {
		return tAny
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
		return tAny
	case "tuple":
		var idx int
		if _, err := fmt.Sscanf(name, "%d", &idx); err == nil && itoa(idx) == name {
			if idx < 0 || idx >= len(ot.Params) {
				c.errAt(span, "tuple index %d out of range (tuple has %d elements)", idx, len(ot.Params))
				return tAny
			}
			return ot.Params[idx]
		}
		c.errAt(span, "tuple has no field '%s' (use .0, .1, ...)", name)
		return tAny
	case "enumtype":
		if info := c.enums[ot.Name]; info != nil {
			fts, ok := info.variants[name]
			if !ok {
				if hint := didYouMean(name, info.variantOrder); hint != "" {
					c.errAt(span, "enum %s has no variant '%s' (did you mean '%s'?)", ot.Name, name, hint)
				} else {
					c.errAt(span, "enum %s has no variant '%s'", ot.Name, name)
				}
				return tAny
			}
			enumT := &VType{Kind: "enum", Name: ot.Name}
			if len(fts) == 0 {
				return enumT
			}
			return fnType(fts, enumT)
		}
		return tAny
	case "enum":
		if info := c.enums[ot.Name]; info != nil {
			if mt, ok := info.methods[name]; ok {
				return mt
			}
			var cands []string
			for mn := range info.methods {
				cands = append(cands, mn)
			}
			if hint := didYouMean(name, cands); hint != "" {
				c.errAt(span, "enum %s has no method '%s' (did you mean '%s'?)", ot.Name, name, hint)
			} else {
				c.errAt(span, "enum %s has no method '%s'", ot.Name, name)
			}
		}
		return tAny
	case "struct":
		if ot.StructAny {
			return tAny
		}
		if mt := c.methodTypeOn(ot, name); mt != nil {
			return mt
		}
		if ot.StructFields != nil {
			if ft, ok := ot.StructFields[name]; ok {
				if len(ot.TypeArgs) > 0 {
					if info := c.structs[ot.Name]; info != nil {
						m := map[string]*VType{}
						for i, g := range info.generics {
							if i < len(ot.TypeArgs) {
								m[g] = ot.TypeArgs[i]
							}
						}
						return substTypeVars(ft, m)
					}
				}
				return ft
			}
		}
		var cands []string
		for fn := range ot.StructFields {
			cands = append(cands, fn)
		}
		if info := c.structs[ot.Name]; info != nil {
			for mn := range info.methods {
				cands = append(cands, mn)
			}
		}
		if hint := didYouMean(name, cands); hint != "" {
			c.errAt(span, "struct %s has no field or method '%s' (did you mean '%s'?)", ot.Name, name, hint)
		} else {
			c.errAt(span, "struct %s has no field or method '%s'", ot.Name, name)
		}
		return tAny
	case "datetime":
		switch name {
		case "year", "month", "day", "hour", "minute", "second":
			return tInt
		}
		if mt := c.methodTypeOn(ot, name); mt != nil {
			return mt
		}
		return tAny
	case "generator":
		if name == "next" {
			return fnType(nil, optionOf(ot.Elem))
		}
		if mt := c.methodTypeOn(ot, name); mt != nil {
			return mt
		}
		return tAny
	case "http-request":
		switch name {
		case "method", "path", "body":
			return tString
		case "headers":
			return mapOf(tString, tString)
		}
		return tAny
	case "http-response":
		switch name {
		case "status":
			return tInt
		case "body":
			return tString
		case "headers":
			return mapOf(tString, tString)
		}
		return tAny
	case "list", "string", "map", "fiber", "option", "result", "set", "regex", "listener", "conn", "http-server", "bigint", "decimal", "array", "rawbuf", "fixedarray", "rawptr":
		if mt := c.methodTypeOn(ot, name); mt != nil {
			return mt
		}
		return tAny
	case "any", "typevar":
		return tAny
	}
	return tAny
}

func (c *Checker) checkCall(ex *CallExpr, s *scope) *VType {
	// Special: struct construction  Name(...)
	if ve, ok := ex.Fn.(*VarExpr); ok {
		if info, isStruct := c.structs[ve.Name]; isStruct {
			if _, shadowed := s.lookup(ve.Name); shadowed {
				// unless the binding is the structtype marker, fall through to normal call
				if sy, _ := s.lookup(ve.Name); sy != nil && sy.typ.Kind != "structtype" {
					// user function shadows struct name — normal path
					goto normalCall
				}
			}
			return c.checkStructConstruction(ex, info, s)
		}
		if ve.Name == "some" || ve.Name == "Some" {
			// only if not shadowed by user
			if sy, found := s.lookup(ve.Name); !found || sy.builtin {
				var at *VType = tAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				return optionOf(at)
			}
		}
		if ve.Name == "ok" || ve.Name == "Ok" {
			if sy, found := s.lookup(ve.Name); !found || sy.builtin {
				var at *VType = tAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				return resultOf(at, tAny)
			}
		}
		if ve.Name == "err" || ve.Name == "Err" {
			if sy, found := s.lookup(ve.Name); !found || sy.builtin {
				var at *VType = tAny
				if len(ex.Args) > 0 {
					at = c.checkExpr(ex.Args[0], s)
				}
				return resultOf(tAny, at)
			}
		}
	}
normalCall:
	// method calls: adjust self param expectation
	recvType, isMethod := unknownType(), false
	var calleeT *VType
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		recvType = c.checkExpr(fe.Obj, s)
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
		isMethod = true
		calleeT = c.fieldTypeOn(recvType, fe.Name, fe.GetSpan())
		// methodTypeOn includes self as first param for struct/enum methods; drop it for arg checking
		if (unwrappedRecv.Kind == "struct" || unwrappedRecv.Kind == "enum") && calleeT != nil && calleeT.Kind == "fn" && len(calleeT.Params) > 0 {
			// first param is self (types line up since fnSigOfDecl keeps self param)
			nt := fnType(calleeT.Params[1:], calleeT.Ret)
			calleeT = nt
		}
		// struct construction via field, e.g. util.Vec(x: 1, y: 2)
		if calleeT != nil && calleeT.Kind == "structtype" {
			if info := c.structs[calleeT.Name]; info != nil {
				return c.checkStructConstruction(ex, info, s)
			}
		}
		_ = recvType
	} else {
		calleeT = c.checkExpr(ex.Fn, s)
	}
	// arena.alloc preserves the element type: arena.alloc(x) has x's type
	if fe, isField := ex.Fn.(*FieldExpr); isField && fe.Name == "alloc" && len(ex.Args) == 1 {
		if ve, ok := fe.Obj.(*VarExpr); ok {
			if sy, ok2 := s.lookup(ve.Name); ok2 && sy.isArena {
				return c.checkExpr(ex.Args[0], s)
			}
		}
	}
	// Check simultaneous conflicting borrows across call arguments (XOR aliasing rule)
	if len(ex.Args) > 1 {
		mutB := map[string]bool{}
		immB := map[string]bool{}
		for _, arg := range ex.Args {
			if ue, ok := arg.(*UnaryExpr); ok && (ue.Op == "&" || ue.Op == "&mut") {
				if ve, ok2 := ue.Expr.(*VarExpr); ok2 {
					if ue.Op == "&mut" {
						if mutB[ve.Name] {
							c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable more than once at a time", ve.Name)
						} else if immB[ve.Name] {
							c.errAt(arg.GetSpan(), "cannot borrow '%s' as mutable because it is also borrowed as immutable", ve.Name)
						}
						mutB[ve.Name] = true
					} else {
						if mutB[ve.Name] {
							c.errAt(arg.GetSpan(), "cannot borrow '%s' as immutable because it is also borrowed as mutable", ve.Name)
						}
						immB[ve.Name] = true
					}
				}
			} else if ve, ok := arg.(*VarExpr); ok {
				if mutB[ve.Name] {
					c.errAt(arg.GetSpan(), "cannot use '%s' because it is also mutably borrowed in the same call", ve.Name)
				}
				immB[ve.Name] = true
			}
		}
	}
	// check args
	var argTypes []*VType
	for _, a := range ex.Args {
		argTypes = append(argTypes, c.checkExpr(a, s))
	}
	// Usage-based element type inference for unannotated `let xs = []` via `xs.push(v)` / `xs.append(v)`
	if fe, ok := ex.Fn.(*FieldExpr); ok && (fe.Name == "push" || fe.Name == "append") && len(argTypes) == 1 {
		if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
			if sy, ok3 := s.lookup(ve.Name); ok3 && sy.inferredList && sy.typ != nil && sy.typ.Kind == "list" {
				at := argTypes[0]
				if at != nil && at.Kind != "any" && at.Kind != "none" {
					if sy.inferredEmpty {
						sy.typ.Elem = at
						sy.inferredEmpty = false
					} else if !c.compatibleT(sy.typ.Elem, at) {
						sy.typ.Elem = unify(sy.typ.Elem, at)
					}
					calleeT = fnType([]*VType{sy.typ.Elem}, sy.typ)
				}
			}
		}
	}
	// builtin special-cases by name (when callee is plain var and builtin)
	if ve, ok := ex.Fn.(*VarExpr); ok {
		if sy, found := s.lookup(ve.Name); found && sy.builtin {
			return c.checkBuiltinCall(ve.Name, argTypes, ex, s)
		}
	}
	if calleeT == nil {
		return tAny
	}
	if calleeT.Kind == "structtype" {
		return tAny // field-access construction handled earlier; unknown struct
	}
	if calleeT.Kind != "fn" && calleeT.Kind != "any" && calleeT.Kind != "typevar" {
		c.errAt(ex.GetSpan(), "cannot call value of type %s", calleeT)
		return tAny
	}
	if calleeT.Kind == "fn" {
		if !calleeT.Variadic && len(calleeT.Params) > 0 {
			if len(argTypes) != len(calleeT.Params) {
				// methods on slices etc have params possibly 0; only enforce when params known non-variadic
				// (builtin sigs with tAny params of length 1 are enforced too — desired)
				c.errAt(ex.GetSpan(), "expected %d argument(s), got %d", len(calleeT.Params), len(argTypes))
			} else {
				for i, at := range argTypes {
					pt := calleeT.Params[i]
					if pt.Kind != "any" && pt.Kind != "typevar" && !c.compatibleT(pt, at) {
						c.errAt(ex.Args[i].GetSpan(), "argument %d: expected %s, got %s", i+1, pt, at)
					}
				}
			}
		}
		_ = isMethod
		return calleeT.Ret
	}
	return tAny
}

func unknownType() *VType { return tAny }

func (c *Checker) checkStructConstruction(ex *CallExpr, info *structInfo, s *scope) *VType {
	// generic type args from named/positional args: map typevars by field declared types
	// simple approach: check each provided arg against declared field type (typevar -> any ok)
	hasNamed := false
	for _, n := range ex.ArgNames {
		if n != "" {
			hasNamed = true
		}
	}
	var typeArgs []*VType
	seenTypeVars := map[string]*VType{}
	if !hasNamed {
		for i, a := range ex.Args {
			at := c.checkExpr(a, s)
			if i < len(info.fieldOrder) {
				fname := info.fieldOrder[i]
				ft := info.fields[fname]
				if ft.Kind == "typevar" {
					seenTypeVars[ft.Name] = at
				} else if !c.compatibleT(ft, at) {
					c.errAt(a.GetSpan(), "field '%s': expected %s, got %s", fname, ft, at)
				}
			}
		}
		_ = typeArgs
	} else {
		for i, a := range ex.Args {
			at := c.checkExpr(a, s)
			fname := ""
			if i < len(ex.ArgNames) {
				fname = ex.ArgNames[i]
			}
			if fname == "" {
				continue
			}
			ft, ok := info.fields[fname]
			if !ok {
				c.errAt(a.GetSpan(), "struct %s has no field '%s'", info.name, fname)
				continue
			}
			if ft.Kind == "typevar" {
				seenTypeVars[ft.Name] = at
			} else if !c.compatibleT(ft, at) {
				c.errAt(a.GetSpan(), "field '%s': expected %s, got %s", fname, ft, at)
			}
		}
	}
	for _, g := range info.generics {
		if tv, ok := seenTypeVars[g]; ok {
			typeArgs = append(typeArgs, tv)
		} else {
			typeArgs = append(typeArgs, tAny)
		}
	}
	return &VType{Kind: "struct", Name: info.name, TypeArgs: typeArgs, StructFields: info.fields, FieldOrder: info.fieldOrder}
}

func (c *Checker) checkBuiltinCall(name string, argTypes []*VType, ex *CallExpr, s *scope) *VType {
	one := func() *VType {
		if len(argTypes) > 0 {
			return argTypes[0]
		}
		return tAny
	}
	switch name {
	case "print", "eprint":
		return tVoid
	case "len":
		return tInt
	case "str", "__vanta_str":
		return tString
	case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
		return tInt
	case "float":
		return tFloat
	case "bool":
		return tBool
	case "type":
		return tString
	case "abs":
		at := one()
		if at.Kind == "int" || at.Kind == "float" {
			return at
		}
		return tAny
	case "min", "max", "dbg":
		if len(argTypes) > 0 {
			return argTypes[0]
		}
		return tAny
	case "sum":
		at := one()
		if at.Kind == "list" {
			return at.Elem
		}
		return tAny
	case "__range", "__range_incl", "range":
		return listOf(tInt)
	case "__make_chan":
		return chanOf(tAny)
	case "some", "Some":
		return optionOf(one())
	case "ok", "Ok":
		return resultOf(one(), tAny)
	case "err", "Err":
		return resultOf(tAny, one())
	case "map":
		if len(argTypes) >= 1 {
			return listOf(tAny)
		}
		return tAny
	case "filter":
		if len(argTypes) >= 1 {
			return argTypes[0]
		}
		return tAny
	case "reduce":
		if len(argTypes) >= 2 {
			return argTypes[2]
		}
		return tAny
	case "sorted":
		return one()
	case "keys":
		at := one()
		if at.Kind == "map" {
			return listOf(at.Key)
		}
		return listOf(tAny)
	case "values":
		at := one()
		if at.Kind == "map" {
			return listOf(at.Val)
		}
		return listOf(tAny)
	case "enumerate":
		at := one()
		if at.Kind == "list" && at.Elem != nil {
			return listOf(tupleOf([]*VType{tInt, at.Elem}))
		}
		return listOf(tupleOf([]*VType{tInt, tAny}))
	case "zip":
		var e1, e2 *VType = tAny, tAny
		if len(argTypes) >= 1 && argTypes[0].Kind == "list" && argTypes[0].Elem != nil {
			e1 = argTypes[0].Elem
		}
		if len(argTypes) >= 2 && argTypes[1].Kind == "list" && argTypes[1].Elem != nil {
			e2 = argTypes[1].Elem
		}
		return listOf(tupleOf([]*VType{e1, e2}))
	case "contains":
		return tBool
	case "push":
		if len(argTypes) >= 1 {
			return argTypes[0]
		}
		return tAny
	case "pop":
		at := one()
		if at.Kind == "list" {
			return at.Elem
		}
		return tAny
	case "join":
		return tString
	case "split":
		return listOf(tString)
	case "assert", "assert_eq", "assert_ne":
		return tVoid
	case "exit":
		return tVoid
	case "input":
		return tString
	case "args":
		return listOf(tString)
	}
	return tAny
}

// ---------- Match ----------

func (c *Checker) checkMatch(ex *MatchExpr, s *scope) *VType {
	st := c.checkExpr(ex.Scr, s)
	var result *VType
	for _, arm := range ex.Arms {
		armScope := newScope(s)
		for _, pat := range arm.Patterns {
			c.bindPattern(pat, st, armScope)
		}
		if arm.Guard != nil {
			gt := c.checkExpr(arm.Guard, armScope)
			if gt.Kind != "bool" && gt.Kind != "any" && gt.Kind != "typevar" {
				c.errAt(arm.Guard.GetSpan(), "match guard must be bool, got %s", gt)
			}
		}
		bt := c.checkExpr(arm.Body, armScope)
		if result == nil {
			result = bt
		} else {
			result = unify(result, bt)
		}
	}
	// Compile-time exhaustiveness check when matching on an enum
	if st != nil && st.Kind == "enum" {
		if einfo := c.enums[st.Name]; einfo != nil {
			hasCatchAll := false
			covered := map[string]bool{}
			for _, arm := range ex.Arms {
				if arm.Guard != nil {
					continue // guarded arm may fail at runtime
				}
				for _, pat := range arm.Patterns {
					switch pp := pat.(type) {
					case *PatWildcard, *PatVar:
						hasCatchAll = true
					case *PatEnum:
						if pp.EnumName == st.Name {
							covered[pp.Variant] = true
						}
					}
				}
			}
			if !hasCatchAll {
				var missing []string
				for _, vname := range einfo.variantOrder {
					if !covered[vname] {
						missing = append(missing, st.Name+"."+vname)
					}
				}
				if len(missing) > 0 {
					c.errAt(ex.GetSpan(), "non-exhaustive match on enum %s: missing %s", st.Name, strings.Join(missing, ", "))
				}
			}
		}
	}
	if result == nil {
		return tVoid
	}
	return result
}

func (c *Checker) bindPattern(pat Pattern, scrut *VType, s *scope) {
	if c.patTypes != nil {
		c.patTypes[pat] = scrut
	}
	switch pp := pat.(type) {
	case *PatWildcard:
	case *PatVar:
		s.define(pp.Name, &sym{typ: scrut})
	case *PatLiteral:
		c.checkExpr(pp.Value, s)
	case *PatSome:
		var inner *VType = tAny
		if scrut.Kind == "option" {
			inner = scrut.Elem
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatOk:
		var inner *VType = tAny
		if scrut.Kind == "result" {
			inner = scrut.Elem
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatErr:
		var inner *VType = tAny
		if scrut.Kind == "result" {
			inner = scrut.Val
		}
		c.bindPattern(pp.Inner, inner, s)
	case *PatList:
		var elem *VType = tAny
		if scrut.Kind == "list" {
			elem = scrut.Elem
		}
		for _, el := range pp.Elems {
			c.bindPattern(el, elem, s)
		}
	case *PatTuple:
		for i, el := range pp.Elems {
			var et *VType = tAny
			if scrut.Kind == "tuple" && i < len(scrut.Params) {
				et = scrut.Params[i]
			}
			c.bindPattern(el, et, s)
		}
	case *PatEnum:
		if info, ok := c.enums[pp.EnumName]; ok {
			fts, vok := info.variants[pp.Variant]
			if !vok {
				if hint := didYouMean(pp.Variant, info.variantOrder); hint != "" {
					c.errAt(pp.GetSpan(), "enum %s has no variant '%s' (did you mean '%s'?)", pp.EnumName, pp.Variant, hint)
				} else {
					c.errAt(pp.GetSpan(), "enum %s has no variant '%s'", pp.EnumName, pp.Variant)
				}
				for _, a := range pp.Args {
					c.bindPattern(a, tAny, s)
				}
				return
			}
			if len(pp.Args) != len(fts) {
				c.errAt(pp.GetSpan(), "variant %s.%s expects %d field(s), pattern has %d", pp.EnumName, pp.Variant, len(fts), len(pp.Args))
			}
			for i, a := range pp.Args {
				var ft *VType = tAny
				if i < len(fts) {
					ft = fts[i]
				}
				c.bindPattern(a, ft, s)
			}
		} else {
			c.errAt(pp.GetSpan(), "unknown enum '%s' in pattern", pp.EnumName)
			for _, a := range pp.Args {
				c.bindPattern(a, tAny, s)
			}
		}
	case *PatStruct:
		if info, ok := c.structs[pp.Name]; ok {
			m := map[string]*VType{}
			for i, g := range info.generics {
				if scrut != nil && scrut.Kind == "struct" && i < len(scrut.TypeArgs) {
					m[g] = scrut.TypeArgs[i]
				}
			}
			for _, f := range pp.Fields {
				var ft *VType = tAny
				if strings.HasPrefix(f.Name, "__") {
					// positional pattern: index into fieldOrder
					var idx int
					fmt.Sscanf(f.Name[2:], "%d", &idx)
					if idx < len(info.fieldOrder) {
						ft = substTypeVars(info.fields[info.fieldOrder[idx]], m)
					}
				} else if t2, ok2 := info.fields[f.Name]; ok2 {
					ft = substTypeVars(t2, m)
				}
				if f.Pat != nil {
					c.bindPattern(f.Pat, ft, s)
				}
			}
		} else {
			for _, f := range pp.Fields {
				if f.Pat != nil {
					c.bindPattern(f.Pat, tAny, s)
				}
			}
		}
	}
}
