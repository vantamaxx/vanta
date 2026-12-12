// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Native transpiler: Vanta AST + checker-recorded types -> Go source.
// The output is a single Go file: prelude (see prelude.go) + generated code.

type transpileError struct{ msg string }

func (e transpileError) Error() string { return e.msg }

type moduleRef struct {
	stdlib string // non-empty for stdlib modules
	idx    int    // module index for file modules, -1 for stdlib
}

type dropSlotInfo struct {
	slotVar   string
	dropStack string
	owner     int
}

type dropScopeFrame struct {
	dropStackName string
	dropStackUsed bool
	dropScopes    [][]dropSlotInfo
	loopDropBases []int
}

type varInfo struct {
	movedAway bool
	genNames  []string
	goName    string
	typ       *VType
	mut       bool
	mod       *moduleRef // non-nil for module aliases
	dropStack string
	dropSlot  string
	dropOwner int
}

type structFieldInfo struct {
	vanta  string
	goName string
	typ    *VType
}

type structGoInfo struct {
	generics []string
	goName   string // Go type name
	simple   string // Vanta name
	modIdx   int
	fields   []structFieldInfo
	fieldIdx map[string]int
	methods  map[string]*VType // name -> fn type (including self param)
	pointer  map[string]bool   // method mutates self
}

type nativeModule struct {
	idx      int
	prefix   string // "", "m1_", ...
	file     string
	dir      string
	prog     []Stmt
	types    map[Expr]*VType
	patTypes map[Pattern]*VType
	taints   map[Expr]int
	chk      *Checker
	globals  map[string]*varInfo
	fnSigs   map[string]*VType
}

type enumGoInfo struct {
	goName   string
	simple   string
	modIdx   int
	variants map[string][]*VType
	methods  map[string]*VType
}

type transpiler struct {
	litWant   map[Expr]*VType // annotated type of a generic struct literal
	hasFFI    bool
	sandbox   *SandboxConfig
	usesArena bool
	mods      []*nativeModule
	modByPath map[string]int
	structs   map[string]*structGoInfo // key "idx:Name"
	enums     map[string]*enumGoInfo   // key "idx:Name"
	pending   []int                    // module indices awaiting generation

	// generation state
	w             *strings.Builder
	curMod        *nativeModule
	scopes        []map[string]*varInfo
	constructs    []string // "fn" | "try" | "loop"
	matchDepth    int
	retType       *VType
	retGo         string
	selfStruct    *structGoInfo
	ctlRetVal     string
	iifeDepth     int
	genCtx        []string
	dropScopes    [][]dropSlotInfo
	loopDropBases []int
	dropStackName string
	dropStackUsed bool
	topFnSeq      int
	curTopFn      int
	inGen         bool
	tmpN          int
	decls         strings.Builder
	curRequires   []Expr
	curEnsures    []Expr
	curFnName     string
}

func TranspileProgram(prog []Stmt, file string) (string, error) {
	return transpileProgram(prog, file, nil, nil)
}

// TranspileProgramSandbox is TranspileProgram with a build-time sandbox
// config: generated main() applies RLIMIT_CPU/RLIMIT_AS via
// vrtApplySandboxLimits (written beside main.go by the build command).
func TranspileProgramSandbox(prog []Stmt, file string, sb *SandboxConfig) (string, error) {
	return transpileProgram(prog, file, nil, sb)
}

// TranspileTestProgram transpiles with a test-driver main that runs the
// named test functions and exits nonzero if any fail.
func TranspileTestProgram(prog []Stmt, file string, tests []string) (string, error) {
	return transpileProgram(prog, file, tests, nil)
}

func transpileProgram(prog []Stmt, file string, testNames []string, sb *SandboxConfig) (src string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if te, ok := r.(transpileError); ok {
				err = te
				src = ""
				return
			}
			panic(r)
		}
	}()
	t := &transpiler{modByPath: map[string]int{}, structs: map[string]*structGoInfo{}, enums: map[string]*enumGoInfo{}, sandbox: sb}
	if _, err := os.Stat(filepath.Join(fileDirOf(file), "ffi.go")); err == nil {
		t.hasFFI = true
	}
	mainMod, err := t.registerModule(prog, file, fileDirOf(file), true)
	if err != nil {
		return "", err
	}
	// process queue: prescan imports per module (registering submodules)
	for qi := 0; qi < len(t.mods); qi++ {
		m := t.mods[qi]
		t.prescanImports(m)
	}
	var gen strings.Builder
	// per-module: structs, vars, fns, methods, init
	for _, m := range t.mods {
		t.collectStructs(m)
	}
	for _, m := range t.mods {
		t.collectGlobals(m)
	}
	for _, m := range t.mods {
		gen.WriteString(t.genModuleDecls(m))
	}
	gen.WriteString("var vArgs *VList\n")
	gen.WriteString(t.wrapInitFuncs())
	sbCall := ""
	if sb.Active() {
		sbCall = fmt.Sprintf("\tvrtApplySandboxLimits(%d, %d)\n", sb.MemLimitMB, int64(sb.TimeLimitSec+0.999))
		if !sb.AllowNet {
			sbCall += "\tpSandboxNoNet = true\n"
		}
		if !sb.AllowProc {
			sbCall += "\tpSandboxNoProc = true\n"
		}
		if !sb.AllowWrite {
			sbCall += "\tpSandboxNoWrite = true\n"
		}
		if sb.OutputLimitBytes > 0 {
			sbCall += fmt.Sprintf("\tpSandboxOutputLimit = %d\n", sb.OutputLimitBytes)
		}
	}
	// main()
	if testNames == nil {
		gen.WriteString(`
func main() {
	defer pRecoverMain()
	vArgs = vNewList()
	for _, a := range os.Args[1:] {
		vArgs.Elems = append(vArgs.Elems, a)
	}
` + sbCall + `	pModInitBody0()
}
`)
	} else {
		var mb strings.Builder
		mb.WriteString("\nfunc main() {\n\tdefer pRecoverMain()\n\tvArgs = vNewList()\n\tfor _, a := range os.Args[1:] { vArgs.Elems = append(vArgs.Elems, a) }\n\tpModInitBody0()\n\t__fails := 0\n")
		for _, tn := range testNames {
			fmt.Fprintf(&mb, "\tfunc() { defer func() { if r := recover(); r != nil { __fails++; fmt.Fprintf(os.Stderr, \"FAIL %s::%s: %%s\\n\", pTestFailMsg(r)) } }(); f_%s(); fmt.Fprintf(os.Stdout, \"PASS %s::%s\\n\") }()\n", file, tn, tn, file, tn)
		}
		mb.WriteString("\tif __fails > 0 { os.Exit(1) }\n}\n")
		gen.WriteString(mb.String())
	}
	bceFlushReport(mainMod.chk.Verify, "--native")
	return nativePrelude + nativeOptionPrelude + nativePreludeParity + gen.String(), nil
}

func (t *transpiler) fail(span Span, format string, args ...interface{}) {
	panic(transpileError{fmt.Sprintf("%s: native backend: %s", span.String(), fmt.Sprintf(format, args...))})
}

func (t *transpiler) registerModule(prog []Stmt, file, dir string, isMain bool) (*nativeModule, error) {
	errs, types, patTypes, taints, chk := CheckAndCollect(prog, file)
	for _, e := range errs {
		// checker errors are fatal for transpilation (except in submodules
		// already reported during main check — still fatal)
		return nil, transpileError{e}
	}
	idx := len(t.mods)
	prefix := ""
	if !isMain {
		prefix = fmt.Sprintf("m%d_", idx)
	}
	m := &nativeModule{
		idx: idx, prefix: prefix, file: file, dir: dir, prog: prog,
		types: types, patTypes: patTypes, taints: taints, chk: chk,
		globals: map[string]*varInfo{}, fnSigs: map[string]*VType{},
	}
	t.mods = append(t.mods, m)
	if abs, err := filepath.Abs(file); err == nil {
		t.modByPath[abs] = idx
	}
	return m, nil
}

func (t *transpiler) ensureModuleFile(path, fromDir string) (int, error) {
	p := resolveImportPath(path, fromDir)
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if idx, ok := t.modByPath[abs]; ok {
		return idx, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return -1, err
	}
	prog, err := ParseSource(string(data), p)
	if err != nil {
		return -1, err
	}
	m, err := t.registerModule(prog, p, filepath.Dir(abs), false)
	if err != nil {
		return -1, err
	}
	return m.idx, nil
}

func (t *transpiler) prescanImports(m *nativeModule) {
	for _, st := range m.prog {
		if imp, ok := st.(*ImportStmt); ok {
			if imp.Path == "arena" {
				t.usesArena = true
			}
			if stdlibNames[imp.Path] {
				continue
			}
			if _, err := t.ensureModuleFile(imp.Path, m.dir); err != nil {
				t.fail(imp.GetSpan(), "import %s: %v", imp.Path, err)
			}
		}
	}
}

// collectStructs registers Go struct types for a module's struct decls.
func (t *transpiler) collectStructs(m *nativeModule) {
	for _, st := range m.prog {
		sd, ok := st.(*StructDecl)
		if !ok {
			continue
		}
		info := m.chk.Structs[sd.Name]
		if info == nil {
			continue
		}
		gi := &structGoInfo{
			generics: append([]string{}, sd.Generics...),
			goName:   "S_" + m.prefix + sd.Name,
			simple:   sd.Name,
			modIdx:   m.idx,
			fieldIdx: map[string]int{},
			methods:  map[string]*VType{},
			pointer:  map[string]bool{},
		}
		for _, fname := range info.FieldOrder {
			gi.fields = append(gi.fields, structFieldInfo{
				vanta: fname, goName: goFieldName(fname), typ: info.Fields[fname],
			})
			gi.fieldIdx[fname] = len(gi.fields) - 1
		}
		for name, mt := range info.Methods {
			gi.methods[name] = mt
		}
		// detect self-mutating methods
		t.scanPointerMethods(m, sd.Name, gi)
		t.structs[fmt.Sprintf("%d:%s", m.idx, sd.Name)] = gi
	}
	for _, st := range m.prog {
		ed, ok := st.(*EnumDecl)
		if !ok {
			continue
		}
		info := m.chk.Enums[ed.Name]
		if info == nil {
			continue
		}
		ei := &enumGoInfo{
			goName:   "E_" + m.prefix + ed.Name,
			simple:   ed.Name,
			modIdx:   m.idx,
			variants: info.Variants,
			methods:  map[string]*VType{},
		}
		for name, mt := range info.Methods {
			ei.methods[name] = mt
		}
		t.enums[fmt.Sprintf("%d:%s", m.idx, ed.Name)] = ei
	}
}

func (t *transpiler) scanPointerMethods(m *nativeModule, typeName string, gi *structGoInfo) {
	for _, st := range m.prog {
		impl, ok := st.(*ImplDecl)
		if !ok || impl.TypeName != typeName {
			continue
		}
		for _, meth := range impl.Methods {
			if bodyAssignsSelfField(meth.Body) {
				gi.pointer[meth.Name] = true
			}
		}
	}
}

func bodyAssignsSelfField(stmts []Stmt) bool {
	found := false
	var walkE func(e Expr)
	var walkS func(stmts []Stmt)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *AssignExpr:
			if fe, ok := ex.Target.(*FieldExpr); ok {
				if ve, ok := fe.Obj.(*VarExpr); ok && ve.Name == "self" {
					found = true
				}
			}
			walkE(ex.Value)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *FieldExpr:
			walkE(ex.Obj)
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *ReturnStmt:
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

func (t *transpiler) collectGlobals(m *nativeModule) {
	// imports first (aliases visible throughout the module)
	for _, st := range m.prog {
		if imp, ok := st.(*ImportStmt); ok {
			alias := aliasForImport(imp.Path, imp.Alias)
			if stdlibNames[imp.Path] {
				m.globals[alias] = &varInfo{goName: alias, typ: &VType{Kind: "module", Name: imp.Path}, mod: &moduleRef{stdlib: imp.Path, idx: -1}}
			} else {
				idx, err := t.ensureModuleFile(imp.Path, m.dir)
				if err != nil {
					t.fail(imp.GetSpan(), "import %s: %v", imp.Path, err)
				}
				m.globals[alias] = &varInfo{goName: alias, typ: &VType{Kind: "module", Name: alias}, mod: &moduleRef{idx: idx}}
			}
		}
	}
	// function signatures first (lets may reference their return types)
	for _, st := range m.prog {
		if d, ok := st.(*FnDecl); ok {
			sig := m.chk.FnSigOfDecl(d, "")
			if d.RetType == nil {
				sig.Ret = t.inferReturnType(m, d.Body)
			}
			m.fnSigs[d.Name] = sig
			goName := m.fnPrefix() + goIdent(d.Name)
			if d.Extern && t.hasFFI {
				goName = "Ext_" + goIdent(d.Name)
			}
			m.globals[d.Name] = &varInfo{goName: goName, typ: sig, genNames: append([]string{}, d.Generics...)}
		}
	}
	for _, st := range m.prog {
		switch d := st.(type) {
		case *LetStmt:
			vt := t.letValueType(m, d)
			m.globals[d.Name] = &varInfo{goName: m.varPrefix() + goIdent(d.Name), typ: vt, mut: d.Mutable}
		case *LetTupleStmt:
			vt := m.types[d.Value]
			for i, name := range d.Names {
				if name == "_" {
					continue
				}
				var et *VType = tAny
				if vt != nil && vt.Kind == "tuple" && i < len(vt.Params) {
					et = vt.Params[i]
				} else if vt != nil && vt.Kind == "list" && vt.Elem != nil {
					et = vt.Elem
				}
				m.globals[name] = &varInfo{goName: m.varPrefix() + goIdent(name), typ: et, mut: d.Mutable}
			}
		case *StructDecl:
			m.globals[d.Name] = &varInfo{goName: "S_" + m.prefix + d.Name, typ: &VType{Kind: "structtype", Name: d.Name}}
		case *EnumDecl:
			m.globals[d.Name] = &varInfo{goName: "E_" + m.prefix + d.Name, typ: &VType{Kind: "enumtype", Name: d.Name}}
		}
	}
}

func (m *nativeModule) varPrefix() string { return "g_" + m.prefix }
func (m *nativeModule) fnPrefix() string  { return "f_" + m.prefix }

var goKeywords = map[string]bool{
	"break": true, "case": true, "chan": true, "const": true, "continue": true,
	"default": true, "defer": true, "else": true, "fallthrough": true, "for": true,
	"func": true, "go": true, "goto": true, "if": true, "import": true,
	"interface": true, "map": true, "package": true, "range": true, "return": true,
	"select": true, "struct": true, "switch": true, "type": true, "var": true,
}

func goIdent(name string) string {
	if goKeywords[name] {
		return name + "_"
	}
	return name
}

func goFieldName(name string) string {
	if name == "" {
		return name
	}
	r := []rune(name)
	if r[0] >= 'a' && r[0] <= 'z' {
		r[0] = r[0] - 32
	}
	return goIdent(string(r))
}

// temp returns a fresh temporary variable name.
func (t *transpiler) temp() string {
	t.tmpN++
	return fmt.Sprintf("__vt%d", t.tmpN)
}

// ---------- scopes ----------

func (t *transpiler) enterDropClosure() dropScopeFrame {
	saved := dropScopeFrame{
		dropStackName: t.dropStackName,
		dropStackUsed: t.dropStackUsed,
		dropScopes:    t.dropScopes,
		loopDropBases: t.loopDropBases,
	}
	t.tmpN++
	t.dropStackName = fmt.Sprintf("__vdrops_%d", t.tmpN)
	t.dropStackUsed = false
	t.dropScopes = [][]dropSlotInfo{nil}
	t.loopDropBases = nil
	return saved
}

func (t *transpiler) leaveDropClosure(saved dropScopeFrame) (string, bool) {
	name, used := t.dropStackName, t.dropStackUsed
	t.dropStackName = saved.dropStackName
	t.dropStackUsed = saved.dropStackUsed
	t.dropScopes = saved.dropScopes
	t.loopDropBases = saved.loopDropBases
	return name, used
}

func (t *transpiler) enterLoop() {
	t.constructs = append(t.constructs, "loop")
	if len(t.dropScopes) > 0 {
		t.loopDropBases = append(t.loopDropBases, len(t.dropScopes)-1)
	}
}

func (t *transpiler) leaveLoop() {
	if len(t.constructs) > 0 && t.constructs[len(t.constructs)-1] == "loop" {
		t.constructs = t.constructs[:len(t.constructs)-1]
	}
	if len(t.loopDropBases) > 0 {
		t.loopDropBases = t.loopDropBases[:len(t.loopDropBases)-1]
	}
}

func (t *transpiler) pushScope() {
	t.scopes = append(t.scopes, map[string]*varInfo{})
	t.dropScopes = append(t.dropScopes, nil)
}
func (t *transpiler) popScope() {
	if len(t.dropScopes) > 0 {
		top := t.dropScopes[len(t.dropScopes)-1]
		t.dropScopes[len(t.dropScopes)-1] = nil
		if len(t.dropScopes) > 1 && len(top) > 0 && top[0].dropStack == t.dropStackName {
			t.emit(fmt.Sprintf("pRunDropsTo(&%s, %s)", t.dropStackName, top[0].slotVar))
		}
		t.dropScopes = t.dropScopes[:len(t.dropScopes)-1]
	}
	t.scopes = t.scopes[:len(t.scopes)-1]
}

// markMovedGo records that a drop-typed variable's value was moved out by
// expression e (whole-var move positions only) and disarms its runtime drop slot.
func (t *transpiler) markMovedGo(e Expr) {
	if ve, ok := e.(*VarExpr); ok {
		if vi := t.lookupVar(ve.Name); vi != nil {
			vi.movedAway = true
			if vi.dropSlot != "" && vi.dropStack != "" && vi.dropOwner == t.curTopFn {
				t.emit(fmt.Sprintf("if %s < len(%s) { %s[%s] = nil }", vi.dropSlot, vi.dropStack, vi.dropStack, vi.dropSlot))
			}
		}
	}
}

// isDropGoType reports whether typ is a struct with a drop method.
func (t *transpiler) isDropGoType(typ *VType) bool {
	if typ == nil || typ.Kind != "struct" {
		return false
	}
	gi := t.structInfoFor(typ.Name, -1)
	if gi == nil {
		return false
	}
	_, ok := gi.methods["drop"]
	return ok
}

func (t *transpiler) registerDropVar(name string, typ *VType) {
	if !t.isDropGoType(typ) || len(t.dropScopes) == 0 || t.dropStackName == "" {
		return
	}
	vi := t.lookupVar(name)
	if vi == nil {
		return
	}
	t.dropStackUsed = true
	slotVar := t.temp()
	t.emit(fmt.Sprintf("%s := len(%s)", slotVar, t.dropStackName))
	t.emit("_ = " + slotVar)
	t.emit(fmt.Sprintf("%s = append(%s, func() { %s.%s() })", t.dropStackName, t.dropStackName, vi.goName, goFieldName("drop")))
	vi.dropStack = t.dropStackName
	vi.dropSlot = slotVar
	vi.dropOwner = t.curTopFn
	top := len(t.dropScopes) - 1
	t.dropScopes[top] = append(t.dropScopes[top], dropSlotInfo{slotVar: slotVar, dropStack: t.dropStackName, owner: t.curTopFn})
}

// emitLoopScopeDrops emits runtime drops for loop-local variables declared so
// far in the innermost enclosing loop before a break or continue.
func (t *transpiler) emitLoopScopeDrops() {
	if len(t.loopDropBases) == 0 || t.dropStackName == "" {
		return
	}
	base := t.loopDropBases[len(t.loopDropBases)-1]
	for i := base; i < len(t.dropScopes); i++ {
		for _, info := range t.dropScopes[i] {
			if info.dropStack == t.dropStackName {
				t.emit(fmt.Sprintf("pRunDropsTo(&%s, %s)", t.dropStackName, info.slotVar))
				return
			}
		}
	}
}

func (t *transpiler) defineVar(name string, info *varInfo) {
	t.scopes[len(t.scopes)-1][name] = info
}

func (t *transpiler) lookupVar(name string) *varInfo {
	for i := len(t.scopes) - 1; i >= 0; i-- {
		if v, ok := t.scopes[i][name]; ok {
			return v
		}
	}
	if t.curMod != nil {
		if v, ok := t.curMod.globals[name]; ok {
			return v
		}
	}
	return nil
}

// ---------- type mapping ----------

func (t *transpiler) structInfoFor(name string, preferIdx int) *structGoInfo {
	if gi, ok := t.structs[fmt.Sprintf("%d:%s", preferIdx, name)]; ok {
		return gi
	}
	for _, m := range t.mods {
		if gi, ok := t.structs[fmt.Sprintf("%d:%s", m.idx, name)]; ok {
			return gi
		}
	}
	return nil
}

func (t *transpiler) enumInfoFor(name string, preferIdx int) *enumGoInfo {
	if ei, ok := t.enums[fmt.Sprintf("%d:%s", preferIdx, name)]; ok {
		return ei
	}
	for _, m := range t.mods {
		if ei, ok := t.enums[fmt.Sprintf("%d:%s", m.idx, name)]; ok {
			return ei
		}
	}
	return nil
}

func (t *transpiler) goType(typ *VType) string {
	if typ == nil {
		return "any"
	}
	switch typ.Kind {
	case "int":
		return "int64"
	case "float":
		return "float64"
	case "bool":
		return "bool"
	case "string":
		return "string"
	case "list":
		return "*VList"
	case "tuple":
		return "*VTuple"
	case "ref":
		return "*VRef"
	case "map":
		return "*VDict"
	case "option":
		return "any" // flat: the present value or nil (option_sema.go)
	case "result":
		return "VResult"
	case "chan":
		return "chan any"
	case "fiber":
		return "*VFiber"
	case "set":
		return "*VSet"
	case "regex":
		return "*VRegex"
	case "datetime":
		return "*VDatetime"
	case "generator":
		return "*VGenerator"
	case "bigint":
		return "*VBigInt"
	case "decimal":
		return "*VDecimal"
	case "rawbuf":
		return "*VRawBuf"
	case "rawptr":
		return "*VRawPtr"
	case "arena":
		return "*VArena"
	case "array":
		if t.usesArena {
			return "*VArray"
		}
		switch typ.Name {
		case "i64":
			return "[]int64"
		case "f64":
			return "[]float64"
		case "u8":
			return "[]byte"
		}
		return "*VArray"
	case "fixedarray":
		return "*VArray"
	case "listener":
		return "*VListener"
	case "conn":
		return "*VConn"
	case "http-server":
		return "*VHTTPServer"
	case "http-request":
		return "*VHTTPRequest"
	case "http-response":
		return "*VHTTPResponse"
	case "typevar":
		for _, g := range t.genCtx {
			if g == typ.Name {
				return typ.Name
			}
		}
		return "any"
	case "enum":
		prefer := -1
		if t.curMod != nil {
			prefer = t.curMod.idx
		}
		if ei := t.enumInfoFor(typ.Name, prefer); ei != nil {
			return ei.goName
		}
		return "any"
	case "struct":
		prefer := -1
		if t.curMod != nil {
			prefer = t.curMod.idx
		}
		if gi := t.structInfoFor(typ.Name, prefer); gi != nil {
			if len(gi.generics) > 0 {
				if len(typ.TypeArgs) == len(gi.generics) {
					parts := make([]string, len(typ.TypeArgs))
					for i, a := range typ.TypeArgs {
						parts[i] = t.goType(a)
					}
					return gi.goName + "[" + strings.Join(parts, ", ") + "]"
				}
				parts := make([]string, len(gi.generics))
				for i := range parts {
					parts[i] = "any"
				}
				return gi.goName + "[" + strings.Join(parts, ", ") + "]"
			}
			return gi.goName
		}
		return "any"
	case "fn":
		ps := make([]string, len(typ.Params))
		for i, p := range typ.Params {
			ps[i] = t.goType(p)
		}
		ret := t.goType(typ.Ret)
		if typ.Ret == nil || typ.Ret.Kind == "void" {
			return "func(" + strings.Join(ps, ", ") + ")"
		}
		return "func(" + strings.Join(ps, ", ") + ") " + ret
	}
	return "any"
}

func zeroGo(t *transpiler, typ *VType) string {
	if typ == nil {
		return "nil"
	}
	switch typ.Kind {
	case "int":
		return "int64(0)"
	case "float":
		return "float64(0)"
	case "bool":
		return "false"
	case "string":
		return `""`
	case "list":
		return "vNewList()"
	case "tuple":
		return "vNewTuple()"
	case "ref":
		return "nil"
	case "map":
		return "vNewDict()"
	case "set":
		return "vNewSet()"
	case "regex":
		return "nil"
	case "datetime":
		return "&VDatetime{}"
	case "listener", "conn", "http-server", "http-request", "http-response":
		return "nil"
	case "rawbuf":
		return "pRawAlloc(int64(0))"
	case "arena":
		return "pArenaNew()"
	case "typevar":
		// the zero value of a type parameter of the enclosing generic code
		if gt := t.goType(typ); gt != "any" {
			return "*new(" + gt + ")"
		}
		return "nil"
	case "fixedarray":
		k := typ.Name
		if k == "" {
			k = "i64"
		}
		return "pFixedZeros(\"" + k + "\", " + itoa(typ.Len) + ")"
	case "array":
		k := typ.Name
		if k == "" {
			k = "i64"
		}
		if t.usesArena {
			return "pArrayEmpty(\"" + k + "\")"
		}
		switch typ.Name {
		case "i64":
			return "[]int64{}"
		case "f64":
			return "[]float64{}"
		case "u8":
			return "[]byte{}"
		}
		return "pArrayEmpty(\"" + k + "\")"
	case "bigint":
		return "vBigIntZero()"
	case "decimal":
		return "vDecimalZero()"
	case "option":
		return "nil"
	case "result":
		return "VResult{}"
	case "enum":
		if ei := t.enumInfoFor(typ.Name, -1); ei != nil {
			return ei.goName + "{}"
		}
	case "struct":
		if gi := t.structInfoFor(typ.Name, -1); gi != nil {
			return t.goType(typ) + "{}"
		}
	}
	return "nil"
}

// anyIIFEPrefix starts every generated closure call whose Go result type is
// `any` regardless of the expression's static Vanta type.
const anyIIFEPrefix = "(func() any {"

// convert adapts an expression of type `from` to a required type `to`.
func (t *transpiler) convert(code string, from, to *VType) string {
	if to == nil || to.Kind == "any" || to.Kind == "void" {
		return code
	}
	if from == nil {
		from = tAny
	}
	if to.Kind == "array" && !t.usesArena {
		switch to.Name {
		case "i64":
			return "pArrayInts(" + code + ")"
		case "f64":
			return "pArrayFloats(" + code + ")"
		case "u8":
			return "pArrayBytes(" + code + ")"
		}
	}
	if to.Kind == "fixedarray" {
		kind := to.Name
		if kind == "" {
			kind = "i64"
		}
		if from.Kind == "fixedarray" {
			return "vAssert[*VArray](pCloneFixed(" + code + "))"
		}
		return "pToFixedArray(" + code + ", \"" + kind + "\", int64(" + itoa(to.Len) + "))"
	}
	if to.Kind == "bigint" && from.Kind == "int" {
		return "vBigIntFromInt(" + code + ")"
	}
	if to.Kind == "bigint" && from.Kind == "string" {
		return "vBigIntFromStr(" + code + ")"
	}
	if to.Kind == "decimal" && from.Kind == "int" {
		return "vDecimalFromInt(" + code + ")"
	}
	if to.Kind == "decimal" && from.Kind == "string" {
		return "vDecimalFromStr(" + code + ")"
	}
	if to.Kind == "decimal" && from.Kind == "bigint" {
		return "vDecimalFromBig(" + code + ")"
	}
	if to.Kind == "fn" && from.Kind == "fn" {
		if c, ok := t.adaptFnValue(code, from, to); ok {
			return c
		}
	}
	if from.Kind == "none" {
		if to.Kind == "option" {
			return "nil"
		}
		return code
	}
	if to.Kind == "option" {
		// options are flat: any value is a present option
		return code
	}
	if from.Kind == "option" {
		// a narrowed option: the Go value is the present value as `any`
		from = tAny
	}
	if from.Kind == "any" {
		switch to.Kind {
		case "int":
			return "vAsInt64(" + code + ")"
		case "float":
			return "vAsFloat64(" + code + ")"
		case "string":
			return "vAsString(" + code + ")"
		case "bool":
			return "vAsBool(" + code + ")"
		default:
			return "vAssert[" + t.goType(to) + "](" + code + ")"
		}
	}
	if from.Kind == "int" && to.Kind == "float" {
		if isAnyReturningCall(code) {
			return "vAsFloat64(" + code + ")"
		}
		return "float64(" + code + ")"
	}
	if to.Kind == "array" && t.usesArena && from.Kind != "array" {
		kind := to.Name
		if kind == "" {
			kind = "i64"
		}
		return "vAssert[*VArray](pArrayOf(" + fmt.Sprintf("%q", kind) + ", " + code + "))"
	}
	if from.Kind == to.Kind {
		if isAnyReturningCall(code) {
			switch to.Kind {
			case "int":
				return "vAsInt64(" + code + ")"
			case "float":
				return "vAsFloat64(" + code + ")"
			case "string":
				return "vAsString(" + code + ")"
			case "bool":
				return "vAsBool(" + code + ")"
			}
			if gt := t.goType(to); gt != "any" {
				return "vAssert[" + gt + "](" + code + ")"
			}
			return code
		}
		// Some generators produce `any`-typed Go values (vCallMethod,
		// vIndex, prelude helpers, ...) even when the Vanta type is
		// concrete: adapt with vAs* (primitives) or vAssert (composites).
		for _, pfx := range []string{"vGetProp(", "vCallMethod(", "vIndex(", "vSlice(", "vCall1(", "vCall2(", "vSumList(", "vSortedList(", "vMapList(", "vFilterList(", "vReduceList(", "vNumOp(", "vAdd(", "vNeg(", "vPInt(", "vPFloat(", "vAbs(", "vMinMax(", "vContains(", "vKeysOf(", "vValuesOf(", "vJoinList(", "vSplitStr(", "vRangeList(", "pMath", "pStrings", "pJSON", "pIOReadFile", "pOS", "pTime", "pRandom", "pRe", "pDT", "pNet", "pHTTP", "pArray", "pURL", "pProc", "pCrypto", "pRandomBytes(", "pOS", "vReadline(", "vSpawn(", "vFiberJoin(", "pBigIntOf(", "pDecimalOf("} {
			if strings.HasPrefix(code, pfx) {
				switch to.Kind {
				case "int":
					return "vAsInt64(" + code + ")"
				case "float":
					return "vAsFloat64(" + code + ")"
				case "string":
					return "vAsString(" + code + ")"
				case "bool":
					return "vAsBool(" + code + ")"
				default:
					return "vAssert[" + t.goType(to) + "](" + code + ")"
				}
			}
		}
		return code
	}
	return code
}

func (t *transpiler) emit(s string) {
	t.w.WriteString(s)
	t.w.WriteString("\n")
}

// ---------- module / top-level generation ----------

func (t *transpiler) genModuleDecls(m *nativeModule) string {
	t.curMod = m
	var out strings.Builder
	// struct types + String + Equal helpers
	for _, st := range m.prog {
		sd, ok := st.(*StructDecl)
		if !ok {
			continue
		}
		gi := t.structs[fmt.Sprintf("%d:%s", m.idx, sd.Name)]
		if gi == nil {
			continue
		}
		// generic struct: type S_Box[T any] struct {...}
		genDecl := ""
		recvT := gi.goName
		if len(gi.generics) > 0 {
			genDecl = "[" + genericParamsDecl(gi.generics) + "]"
			recvT = gi.goName + "[" + strings.Join(gi.generics, ", ") + "]"
		}
		savedGenCtx := t.genCtx
		t.genCtx = gi.generics
		out.WriteString("type " + gi.goName + genDecl + " struct {\n")
		for _, f := range gi.fields {
			out.WriteString(f.goName + " " + t.goType(f.typ) + "\n")
		}
		out.WriteString("_arena *VArena\n}\n")
		out.WriteString(fmt.Sprintf("func (s %s) arenaPtr() *VArena { return s._arena }\n", recvT))
		out.WriteString(fmt.Sprintf("func (s *%s) setArena(a *VArena) { s._arena = a }\n", recvT))
		out.WriteString(fmt.Sprintf("func (s %s) withArena(a *VArena) any { s._arena = a; return s }\n", recvT))
		// String() in Vanta format
		var sb strings.Builder
		if t.usesArena {
			sb.WriteString(fmt.Sprintf("func (s %s) String() string { pCheckArena(s._arena); return %q", recvT, sd.Name+"("))
		} else {
			sb.WriteString(fmt.Sprintf("func (s %s) String() string { return %q", recvT, sd.Name+"("))
		}
		for i, f := range gi.fields {
			if i > 0 {
				sb.WriteString(` + ", "`)
			}
			sb.WriteString(fmt.Sprintf(" + %q + vStrQ(s.%s)", f.vanta+": ", f.goName))
		}
		sb.WriteString(` + ")" }` + "\n")
		out.WriteString(sb.String())
		out.WriteString(fmt.Sprintf("func (s %s) vStructName() string { return %q }\n", recvT, sd.Name))
		out.WriteString(genStructFieldList(recvT, gi))
		out.WriteString(t.genStructWithField(recvT, gi))
		arenaGuard := ""
		if t.usesArena {
			arenaGuard = "pCheckArena(s._arena); "
		}
		if len(gi.fields) == 0 {
			out.WriteString(fmt.Sprintf("func (s %s) vGetField(name string) (any, bool) { %sreturn nil, false }\n", recvT, arenaGuard))
		} else {
			var fb strings.Builder
			fb.WriteString(fmt.Sprintf("func (s %s) vGetField(name string) (any, bool) {\n%sswitch name {\n", recvT, arenaGuard))
			for _, f := range gi.fields {
				fb.WriteString(fmt.Sprintf("case %q: return s.%s, true\n", f.vanta, f.goName))
			}
			fb.WriteString("}\nreturn nil, false\n}\n")
			out.WriteString(fb.String())
		}
		if len(gi.fields) > 0 {
			var eb strings.Builder
			eqGuard := ""
			if t.usesArena {
				eqGuard = "pCheckArena(a._arena); pCheckArena(b._arena); "
			}
			if len(gi.generics) > 0 {
				eb.WriteString(fmt.Sprintf("func pEq%s[%s](a, b %s) bool { %sreturn ", gi.goName, genericParamsDecl(gi.generics), recvT, eqGuard))
			} else {
				eb.WriteString(fmt.Sprintf("func pEq%s(a, b %s) bool { %sreturn ", gi.goName, gi.goName, eqGuard))
			}
			for i, f := range gi.fields {
				if i > 0 {
					eb.WriteString(" && ")
				}
				eb.WriteString("vEqual(a." + f.goName + ", b." + f.goName + ")")
			}
			eb.WriteString(" }\n")
			out.WriteString(eb.String())
		}
		t.genCtx = savedGenCtx
	}
	// enum types
	for _, st := range m.prog {
		ed, ok := st.(*EnumDecl)
		if !ok {
			continue
		}
		ei := t.enums[fmt.Sprintf("%d:%s", m.idx, ed.Name)]
		if ei == nil {
			continue
		}
		out.WriteString("type " + ei.goName + " struct {\nVariant string\nFields []any\n}\n")
		out.WriteString(fmt.Sprintf("func (e %s) enumInfo() (string, string, []any) { return %q, e.Variant, e.Fields }\n", ei.goName, ed.Name))
		out.WriteString(fmt.Sprintf("func (e %s) String() string { return vEnumStr(%q, e.Variant, e.Fields) }\n", ei.goName, ed.Name))
	}
	// package vars for top-level lets
	for _, st := range m.prog {
		if d, ok := st.(*LetStmt); ok {
			vi := m.globals[d.Name]
			out.WriteString("var " + vi.goName + " " + t.goType(vi.typ) + "\n")
		} else if d, ok := st.(*LetTupleStmt); ok {
			for _, name := range d.Names {
				if name == "_" {
					continue
				}
				vi := m.globals[name]
				out.WriteString("var " + vi.goName + " " + t.goType(vi.typ) + "\n")
			}
		}
	}
	// functions
	for _, st := range m.prog {
		if d, ok := st.(*FnDecl); ok {
			out.WriteString(t.genNamedFunc(m, d))
			out.WriteString("\n")
		}
	}
	// impl methods
	for _, st := range m.prog {
		if impl, ok := st.(*ImplDecl); ok {
			if gi := t.structs[fmt.Sprintf("%d:%s", m.idx, impl.TypeName)]; gi != nil {
				for _, meth := range impl.Methods {
					if len(meth.Generics) > 0 {
						// Go methods cannot have type parameters
						out.WriteString(t.genGenericMethodFunc(m, impl.TypeName, gi, meth))
					} else {
						out.WriteString(t.genMethod(m, impl.TypeName, gi, meth))
					}
					out.WriteString("\n")
				}
			} else if ei := t.enums[fmt.Sprintf("%d:%s", m.idx, impl.TypeName)]; ei != nil {
				for _, meth := range impl.Methods {
					out.WriteString(t.genEnumMethod(m, ei, meth))
					out.WriteString("\n")
				}
			}
		}
	}
	// init body
	out.WriteString(t.genInitFunc(m))
	return out.String()
}

func (t *transpiler) genInitFunc(m *nativeModule) string {
	var b strings.Builder
	saved := t.w
	t.w = &b
	t.curMod = m
	savedTopFn := t.curTopFn
	t.topFnSeq++
	t.curTopFn = t.topFnSeq
	defer func() { t.curTopFn = savedTopFn }()
	// retain outer scopes so closures can capture outer variables;
	// drop scopes reset: drops are function-local
	savedDrops := t.enterDropClosure()
	newScopes := make([]map[string]*varInfo, len(t.scopes)+1)
	copy(newScopes, t.scopes)
	newScopes[len(t.scopes)] = map[string]*varInfo{}
	t.scopes = newScopes
	t.constructs = []string{"fn"}
	t.retType = tAny
	t.retGo = ""
	t.matchDepth = 0
	if bodyHasTry(m.prog) {
		t.emit("var __ctl any")
	}
	// init wrapper name + Once handling for non-main modules happens in genImportInitCall
	for _, st := range m.prog {
		switch d := st.(type) {
		case *LetStmt:
			vi := m.globals[d.Name]
			t.emit(vi.goName + " = " + zeroGo(t, vi.typ))
			if d.Type != nil {
				t.noteLitWant(d.Value, vi.typ)
			}
			if d.Value != nil {
				t.emit(vi.goName + " = " + t.convert(t.voidCallValue(d.Value, t.genExpr(d.Value)), m.types[d.Value], vi.typ))
				t.markMovedGo(d.Value)
			}
			t.registerDropVar(d.Name, vi.typ)
		case *LetTupleStmt:
			tmp := t.temp()
			t.emit(tmp + " := any(" + t.genExpr(d.Value) + ")")
			for i, name := range d.Names {
				if name == "_" {
					continue
				}
				vi := m.globals[name]
				t.emit(vi.goName + " = " + t.convert(fmt.Sprintf("vTupleGet(%s, %d)", tmp, i), tAny, vi.typ))
			}
		case *FnDecl, *StructDecl, *EnumDecl, *ImplDecl, *LinkDirectiveStmt:
			// hoisted: nothing at init time
		case *ImportStmt:
			t.emit(t.importInitCall(d))
		default:
			t.genStmt(st)
		}
	}
	t.popScope()
	dropName, dropUsed := t.leaveDropClosure(savedDrops)
	t.w = saved
	bodyStr := b.String()
	if dropUsed {
		bodyStr = fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", dropName, dropName) + bodyStr
	}
	return fmt.Sprintf("func pModInitBody%d() {\n%s}\n", m.idx, bodyStr)
}

// importInitCall returns the statement that runs a module init once.
func (t *transpiler) importInitCall(d *ImportStmt) string {
	if stdlibNames[d.Path] {
		return ""
	}
	idx, err := t.ensureModuleFile(d.Path, t.curMod.dir)
	if err != nil {
		t.fail(d.GetSpan(), "import %s: %v", d.Path, err)
	}
	return fmt.Sprintf("pInitMod%d()", idx)
}

func (t *transpiler) wrapInitFuncs() string {
	var out strings.Builder
	for _, m := range t.mods {
		if m.idx == 0 {
			continue
		}
		out.WriteString(fmt.Sprintf("var mod%dOnce sync.Once\nfunc pInitMod%d() { mod%dOnce.Do(pModInitBody%d) }\n", m.idx, m.idx, m.idx, m.idx))
	}
	return out.String()
}

// paramInfo for function generation
type fnParam struct {
	name string // Vanta name
	goT  string
	typ  *VType
}

// inferReturnType scans a body for explicit returns / trailing expression.
func (t *transpiler) inferReturnType(m *nativeModule, body []Stmt) *VType {
	var found *VType
	collect := func(stmts []Stmt) {}
	_ = collect
	var walkS func(stmts []Stmt)
	var walkE func(e Expr)
	walkE = func(e Expr) {
		if e == nil {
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
			for _, a := range ex.Arms {
				walkE(a.Body)
			}
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			switch d := st.(type) {
			case *ReturnStmt:
				if d.Value != nil {
					if rt := m.types[d.Value]; rt != nil {
						if found == nil {
							found = rt
						} else {
							found = unify(found, rt)
						}
					}
				}
			case *ExprStmt:
				walkE(d.Expr)
			case *BlockStmt:
				walkS(d.Stmts)
			case *WhileStmt:
				walkS(d.Body)
			case *ForStmt:
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			case *LetStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			}
		}
	}
	walkS(body)
	if found != nil {
		return found
	}
	if len(body) > 0 {
		if es, ok := body[len(body)-1].(*ExprStmt); ok {
			if rt := m.types[es.Expr]; rt != nil && rt.Kind != "void" {
				return rt
			}
		}
	}
	// Mirror checker signature semantics: unannotated functions without a
	// value return are `any`, not void (callers may use the result).
	return tAny
}

func bodyHasTry(stmts []Stmt) bool {
	found := false
	var walkS func(stmts []Stmt)
	var walkE func(e Expr)
	walkE = func(e Expr) {
		switch ex := e.(type) {
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			for _, a := range ex.Arms {
				walkE(a.Body)
			}
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			switch d := st.(type) {
			case *TryStmt:
				found = true
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			case *ExprStmt:
				walkE(d.Expr)
			case *BlockStmt:
				walkS(d.Stmts)
			case *WhileStmt:
				walkS(d.Body)
			case *ForStmt:
				walkS(d.Body)
			case *LetStmt:
				walkE(d.Value)
			}
		}
	}
	walkS(stmts)
	return found
}

func (t *transpiler) resolveParams(m *nativeModule, generics []string, params []Param) []fnParam {
	saved := m.chk.Generics
	m.chk.Generics = append([]string{}, generics...)
	var out []fnParam
	for _, p := range params {
		var vt *VType = tAny
		if p.Type != nil {
			vt = m.chk.ResolveType(p.Type)
		}
		out = append(out, fnParam{name: p.Name, goT: t.goType(vt), typ: vt})
	}
	m.chk.Generics = saved
	return out
}

func (t *transpiler) resolveRet(m *nativeModule, generics []string, ann *TypeExpr, inferred *VType) *VType {
	if ann != nil {
		saved := m.chk.Generics
		m.chk.Generics = append(append([]string{}, saved...), generics...)
		rt := m.chk.ResolveType(ann)
		m.chk.Generics = saved
		return rt
	}
	if inferred != nil {
		return inferred
	}
	return tAny
}

// genFunctionLike generates a Go func literal / named func body.
// params already resolved; receiver handling by caller for methods.
func (t *transpiler) genFunctionLike(m *nativeModule, params []fnParam, body []Stmt, retType *VType) string {
	savedW := t.w
	var b strings.Builder
	t.w = &b
	savedScopes := t.scopes
	savedConstructs := t.constructs
	savedRet, savedRetGo := t.retType, t.retGo
	savedMatch := t.matchDepth
	// drop scopes are function-local even though scopes are retained
	savedDrops := t.enterDropClosure()
	// retain outer scopes so closures can capture outer variables
	newScopes := make([]map[string]*varInfo, len(t.scopes)+1)
	copy(newScopes, t.scopes)
	newScopes[len(t.scopes)] = map[string]*varInfo{}
	t.scopes = newScopes
	for _, p := range params {
		t.defineVar(p.name, &varInfo{goName: goIdent(p.name), typ: p.typ, mut: true})
		if p.name != "self" {
			t.registerDropVar(p.name, p.typ)
		}
	}
	t.constructs = []string{"fn"}
	t.retType = retType
	isGen := retType != nil && retType.Kind == "generator"
	if retType == nil || retType.Kind == "void" || isGen {
		t.retGo = ""
	} else {
		t.retGo = t.goType(retType)
	}
	t.matchDepth = 0
	savedInGen := t.inGen
	if isGen {
		t.inGen = true
	}
	if bodyHasTry(body) {
		t.emit("var __ctl any")
	}
	for _, req := range t.curRequires {
		msg := fmt.Sprintf("contract violation in %s: requires failed: %s", t.curFnName, contractExprText(req))
		t.emit(fmt.Sprintf("if !(%s) { vThrowf(%q) }", t.genCondition(req), msg))
	}
	effRetGo := t.retGo
	t.genTailValue(body, retType, effRetGo)
	t.inGen = savedInGen
	t.popScope()
	dropName, dropUsed := t.leaveDropClosure(savedDrops)
	bodyStr := b.String()
	if dropUsed {
		bodyStr = fmt.Sprintf("var %s []func()\ndefer pRunDrops(&%s)\n", dropName, dropName) + bodyStr
	}
	if isGen {
		// The body runs on its own goroutine but strictly alternates with
		// its consumer (see awaitResume/pGenYield in the prelude).
		bodyStr = "__gen := pNewGen()\ngo func() {\ndefer close(__gen.Ch)\ndefer func() { pGenFinish(__gen, recover()) }()\n__gen.awaitResume()\n" + bodyStr + "}()\nreturn __gen\n"
	}
	t.w = savedW
	t.scopes = savedScopes
	t.constructs = savedConstructs
	t.retType, t.retGo = savedRet, savedRetGo
	t.matchDepth = savedMatch
	return bodyStr
}

// genTailValue generates statements ending with a return (if retGo != "").
func (t *transpiler) genTailValue(stmts []Stmt, retType *VType, retGo string) {
	if len(stmts) == 0 {
		if retGo != "" {
			t.emit("return " + zeroGo(t, retType))
		}
		return
	}
	for _, st := range stmts[:len(stmts)-1] {
		t.genStmt(st)
	}
	last := stmts[len(stmts)-1]
	if es, ok := last.(*ExprStmt); ok {
		if et := t.typesOf(es.Expr); retGo != "" && et != nil && et.Kind == "void" {
			// a trailing call of a void function has no value to return
			t.genStmt(last)
			t.emit("return " + zeroGo(t, retType))
			return
		}
		if retGo != "" {
			// return inside try needs ctl protocol handled by genReturnExpr
			t.genReturnValue(es.Expr)
			return
		}
		t.genStmt(last)
		return
	}
	t.genStmt(last)
	if retGo != "" {
		// fallthrough return (last stmt was ReturnStmt: unreachable, harmless)
		if _, isRet := last.(*ReturnStmt); !isRet {
			t.emit("return " + zeroGo(t, retType))
		}
	}
}

// genReturnValue emits a return of an expression value (with ctl protocol).
func (t *transpiler) genReturnValue(e Expr) {
	if isStmtFormExpr(e) {
		rt := t.retType
		if rt == nil {
			rt = tAny
		}
		tmp := t.temp()
		t.emit("var " + tmp + " " + t.goType(rt) + " = " + zeroGo(t, rt))
		t.genValueAssignStmt(e, tmp, rt)
		t.markMovedGo(e)
		if t.inTryContext() {
			t.emit("__ctl = vCtlRet{V: " + tmp + "}")
			t.emitCtlReturn()
			return
		}
		t.emit("return " + tmp)
		return
	}
	code := t.genExpr(e)
	from := t.typesOf(e)
	t.markMovedGo(e)
	conv := t.convert(code, from, t.retType)
	if len(t.curEnsures) > 0 {
		conv = t.emitGoEnsures(conv, t.retType)
	}
	if t.inTryContext() {
		t.emit("__ctl = vCtlRet{V: " + conv + "}")
		t.emitCtlReturn()
		return
	}
	t.emit("return " + conv)
}

func (t *transpiler) emitGoEnsures(valCode string, retType *VType) string {
	tmp := t.temp()
	t.emit(fmt.Sprintf("%s := %s", tmp, valCode))
	t.pushScope()
	t.defineVar("result", &varInfo{goName: tmp, typ: retType})
	for _, ens := range t.curEnsures {
		msg := fmt.Sprintf("contract violation in %s: ensures failed: %s", t.curFnName, contractExprText(ens))
		t.emit(fmt.Sprintf("if !(%s) { vThrowf(%q) }", t.genCondition(ens), msg))
	}
	t.popScope()
	return tmp
}

func (t *transpiler) typesOf(e Expr) *VType {
	if t.curMod == nil {
		return tAny
	}
	if vt, ok := t.curMod.types[e]; ok && vt != nil {
		return vt
	}
	return tAny
}

func (t *transpiler) inTryContext() bool {
	for i := len(t.constructs) - 1; i >= 0; i-- {
		if t.constructs[i] == "fn" {
			return false
		}
		if t.constructs[i] == "try" {
			return true
		}
	}
	return false
}

// breakNeedsCtl reports whether break/continue must go through __ctl.
func (t *transpiler) breakNeedsCtl() bool {
	for i := len(t.constructs) - 1; i >= 0; i-- {
		switch t.constructs[i] {
		case "fn":
			return false
		case "loop":
			return false
		case "try":
			return true
		}
	}
	return false
}

func (t *transpiler) genNamedFunc(m *nativeModule, d *FnDecl) string {
	t.curMod = m
	savedGenCtx := t.genCtx
	t.genCtx = d.Generics
	defer func() { t.genCtx = savedGenCtx }()
	if d.Extern {
		if t.hasFFI {
			if d.Body == nil && !t.ffiDefines("Ext_"+goIdent(d.Name)) {
				return t.genExternStub(m, d) // ffi.go covers only some externs
			}
			return "" // provided by ffi.go as Ext_<name>
		}
		if d.Body == nil {
			// like the interpreter: the program builds and a call reports
			// that the C function needs ffi.go or the --opt backend
			return t.genExternStub(m, d)
		}
	}
	params := t.resolveParams(m, d.Generics, d.Params)
	inferred := t.inferReturnType(m, d.Body)
	savedChkGen := m.chk.Generics
	m.chk.Generics = d.Generics
	retType := t.resolveRet(m, d.Generics, d.RetType, inferred)
	m.chk.Generics = savedChkGen
	if ContainsYield(d.Body) {
		retType = &VType{Kind: "generator", Elem: tAny}
	}
	savedReq, savedEns, savedFnN := t.curRequires, t.curEnsures, t.curFnName
	t.curRequires, t.curEnsures, t.curFnName = d.Requires, d.Ensures, d.Name
	savedTopFn := t.curTopFn
	t.topFnSeq++
	t.curTopFn = t.topFnSeq
	body := t.genFunctionLike(m, params, d.Body, retType)
	t.curTopFn = savedTopFn
	t.curRequires, t.curEnsures, t.curFnName = savedReq, savedEns, savedFnN
	var ps []string
	for _, p := range params {
		ps = append(ps, goIdent(p.name)+" "+p.goT)
	}
	retGo := ""
	if retType != nil && retType.Kind != "void" {
		retGo = " " + t.goType(retType)
	}
	genDecl := ""
	if len(d.Generics) > 0 {
		genDecl = "[" + genericParamsDecl(d.Generics) + "]"
	}
	fnGoName := m.fnPrefix() + goIdent(d.Name)
	if d.Memo && len(d.Generics) == 0 && retGo != "" {
		var kfields, kvals []string
		for i, p := range params {
			kfields = append(kfields, fmt.Sprintf("a%d %s", i, p.goT))
			kvals = append(kvals, goIdent(p.name))
		}
		ktype := fmt.Sprintf("struct{ %s }", strings.Join(kfields, "; "))
		retTypeStr := strings.TrimSpace(retGo)
		memoVar := "__memo_" + fnGoName
		return fmt.Sprintf("var %s = pNewMemoCache[%s, %s](%d, %q, %q)\nfunc %s(%s)%s {\n\t__mk := %s{%s}\n\tif __mv, __ok := %s.Get(__mk); __ok { return __mv }\n\t__mr := (func()%s {\n%s})()\n\t%s.Put(__mk, __mr)\n\treturn __mr\n}\n",
			memoVar, ktype, retTypeStr, d.MemoLimit, d.MemoPolicy, fnGoName,
			fnGoName, strings.Join(ps, ", "), retGo,
			ktype, strings.Join(kvals, ", "),
			memoVar,
			retGo, body,
			memoVar)
	}
	return fmt.Sprintf("func %s%s(%s)%s {\n%s}\n", fnGoName, genDecl, strings.Join(ps, ", "), retGo, body)
}

func (t *transpiler) genMethod(m *nativeModule, typeName string, gi *structGoInfo, meth *FnDecl) string {
	t.curMod = m
	if gi == nil {
		return ""
	}
	savedSelf := t.selfStruct
	t.selfStruct = gi
	defer func() { t.selfStruct = savedSelf }()
	savedGenCtx := t.genCtx
	t.genCtx = append(append([]string{}, gi.generics...), meth.Generics...)
	defer func() { t.genCtx = savedGenCtx }()
	params := t.resolveParams(m, append(append([]string{}, gi.generics...), meth.Generics...), meth.Params)
	// params[0] is self
	var recvParams []fnParam
	if len(params) > 0 {
		params[0].typ = &VType{Kind: "struct", Name: typeName}
		recvParams = params[1:]
	}
	inferred := t.inferReturnType(m, meth.Body)
	savedChkGen := m.chk.Generics
	m.chk.Generics = append(append([]string{}, gi.generics...), meth.Generics...)
	retType := t.resolveRet(m, meth.Generics, meth.RetType, inferred)
	m.chk.Generics = savedChkGen
	if ContainsYield(meth.Body) {
		retType = &VType{Kind: "generator", Elem: tAny}
	}
	savedReq, savedEns, savedFnN := t.curRequires, t.curEnsures, t.curFnName
	t.curRequires, t.curEnsures, t.curFnName = meth.Requires, meth.Ensures, typeName+"."+meth.Name
	savedTopFn := t.curTopFn
	t.topFnSeq++
	t.curTopFn = t.topFnSeq
	body := t.genFunctionLike(m, params, meth.Body, retType)
	t.curTopFn = savedTopFn
	t.curRequires, t.curEnsures, t.curFnName = savedReq, savedEns, savedFnN
	var ps []string
	for _, p := range recvParams {
		ps = append(ps, goIdent(p.name)+" "+p.goT)
	}
	retGo := ""
	if retType != nil && retType.Kind != "void" {
		retGo = " " + t.goType(retType)
	}
	recvType := gi.goName
	if len(gi.generics) > 0 {
		recvType += "[" + strings.Join(gi.generics, ", ") + "]"
	}
	if gi.pointer[meth.Name] {
		recvType = "*" + recvType
	}
	if t.usesArena {
		body = "pCheckArena(self._arena)\n" + body
	}
	return fmt.Sprintf("func (self %s) %s(%s)%s {\n%s}\n", recvType, goFieldName(meth.Name), strings.Join(ps, ", "), retGo, body)
}

func (t *transpiler) genEnumMethod(m *nativeModule, ei *enumGoInfo, meth *FnDecl) string {
	t.curMod = m
	params := t.resolveParams(m, meth.Generics, meth.Params)
	var recvParams []fnParam
	if len(params) > 0 {
		params[0].typ = &VType{Kind: "enum", Name: ei.simple}
		params[0].goT = ei.goName
		recvParams = params[1:]
	}
	inferred := t.inferReturnType(m, meth.Body)
	retType := t.resolveRet(m, meth.Generics, meth.RetType, inferred)
	savedReq, savedEns, savedFnN := t.curRequires, t.curEnsures, t.curFnName
	t.curRequires, t.curEnsures, t.curFnName = meth.Requires, meth.Ensures, ei.simple+"."+meth.Name
	savedTopFn := t.curTopFn
	t.topFnSeq++
	t.curTopFn = t.topFnSeq
	body := t.genFunctionLike(m, params, meth.Body, retType)
	t.curTopFn = savedTopFn
	t.curRequires, t.curEnsures, t.curFnName = savedReq, savedEns, savedFnN
	var ps []string
	for _, p := range recvParams {
		ps = append(ps, goIdent(p.name)+" "+p.goT)
	}
	retGo := ""
	if retType != nil && retType.Kind != "void" {
		retGo = " " + t.goType(retType)
	}
	return fmt.Sprintf("func (self %s) %s(%s)%s {\n%s}\n", ei.goName, goFieldName(meth.Name), strings.Join(ps, ", "), retGo, body)
}

// exprIsVoid reports whether an expression evaluates to void (for
// trailing-position handling in spawn/value contexts).
func (t *transpiler) exprIsVoid(e Expr) bool {
	if vt := t.typesOf(e); vt != nil && vt.Kind == "void" {
		return true
	}
	if ce, ok := e.(*CallExpr); ok {
		if ve, ok := ce.Fn.(*VarExpr); ok {
			if vi := t.lookupVar(ve.Name); vi != nil && vi.typ != nil && vi.typ.Kind == "fn" {
				if vi.typ.Ret != nil && vi.typ.Ret.Kind == "void" {
					return true
				}
			}
		}
	}
	return false
}

// letValueType resolves a let's type, consulting known fn signatures when
// the checker recorded `any` for a call result.
func (t *transpiler) letValueType(m *nativeModule, d *LetStmt) *VType {
	if d.Type != nil {
		return m.chk.ResolveType(d.Type)
	}
	if d.Value == nil {
		return tAny
	}
	vt := m.types[d.Value]
	if vt != nil && vt.Kind == "any" {
		if ce, ok := d.Value.(*CallExpr); ok {
			if ve, ok := ce.Fn.(*VarExpr); ok {
				if sig, ok2 := m.fnSigs[ve.Name]; ok2 && sig.Ret != nil {
					return sig.Ret
				}
			}
		}
	}
	if vt == nil {
		return tAny
	}
	return vt
}

// effectiveRecvType returns t.selfStruct type when recv expr is `self`.
func (t *transpiler) effectiveRecvType(e Expr, recorded *VType) *VType {
	if recorded != nil && recorded.Kind == "struct" {
		return recorded
	}
	if t.selfStruct != nil {
		if ve, ok := e.(*VarExpr); ok && ve.Name == "self" {
			return &VType{Kind: "struct", Name: t.selfStruct.simple}
		}
	}
	// fall back to the transpiler-inferred variable type when the checker
	// recorded `any` (e.g. unannotated functions returning structs)
	if recorded == nil || recorded.Kind == "any" {
		if ve, ok := e.(*VarExpr); ok {
			if vi := t.lookupVar(ve.Name); vi != nil && vi.typ != nil && vi.typ.Kind == "struct" {
				return vi.typ
			}
		}
	}
	return recorded
}

// genericParamsDecl renders Go generic type parameter declarations.
func genericParamsDecl(gs []string) string {
	parts := make([]string, len(gs))
	for i, g := range gs {
		parts[i] = g + " any"
	}
	return strings.Join(parts, ", ")
}
