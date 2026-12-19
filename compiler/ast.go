// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Span is a source position.
type Span struct {
	File    string
	Line    int
	Col     int
	EndLine int
	EndCol  int
}

func (s Span) String() string {
	if s.File != "" {
		return s.File + ":" + Itoa(s.Line) + ":" + Itoa(s.Col)
	}
	return Itoa(s.Line) + ":" + Itoa(s.Col)
}

func Itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		pos--
		b[pos] = '-'
	}
	return string(b[pos:])
}

// ---- Expressions ----

type Expr interface {
	exprNode()
	GetSpan() Span
	// DynWant is the static type a dynamically typed value must be checked
	// against at run time (nil: no check); see BaseExpr.dynWant.
	DynWant() *VType
}

type BaseExpr struct {
	Pos Span
	// dynWant is set by the checker when the expression's static type is
	// `any` but it flows into a place of a checkable static type (an
	// annotated let, a typed parameter or return): every backend checks the
	// value at run time (see option_sema.go).
	dynWant *VType
}

func (b *BaseExpr) GetSpan() Span { return b.Pos }

// DynWant is the static type the value must be checked against at run time
// (nil: no check).
func (b *BaseExpr) DynWant() *VType { return b.dynWant }

func (b *BaseExpr) SetDynWant(t *VType) { b.dynWant = t }

// SetDynWant marks e for a run-time type check (see BaseExpr.dynWant).
func SetDynWant(e Expr, t *VType) {
	if d, ok := e.(interface{ SetDynWant(*VType) }); ok {
		d.SetDynWant(t)
	}
}

type IntLit struct {
	BaseExpr
	Val int64
}

type FloatLit struct {
	BaseExpr
	Val float64
}

type StringLit struct {
	BaseExpr
	Val string
}

type BoolLit struct {
	BaseExpr
	Val bool
}

type NilLit struct{ BaseExpr } // none

type ListLit struct {
	BaseExpr
	Elems []Expr
}

type TupleLit struct {
	BaseExpr
	Elems []Expr
}

type TryPropExpr struct {
	BaseExpr
	Expr Expr
	// OnOption is set by the checker when Expr has an option type (so a
	// present result held by an option is not mistaken for a result).
	OnOption bool
}

type DictLit struct {
	BaseExpr
	Keys   []Expr
	Values []Expr
}

type VarExpr struct {
	BaseExpr
	Name string
}

type BinaryExpr struct {
	BaseExpr
	Op          string
	Left, Right Expr
}

type UnaryExpr struct {
	BaseExpr
	Op   string
	Expr Expr
}

type CallExpr struct {
	BaseExpr
	Fn   Expr
	Args []Expr
	// NamedArgs used for struct construction: FieldName[i] set when Name != ""
	ArgNames []string
	// ChanElem holds the element type annotation from `chan<T>(...)` / `chan[T](...)`.
	ChanElem *TypeExpr
}

type IndexExpr struct {
	BaseExpr
	Obj, Index Expr
}

type SliceExpr struct {
	BaseExpr
	Obj    Expr
	Lo, Hi Expr // may be nil
}

type FieldExpr struct {
	BaseExpr
	Obj      Expr
	Name     string
	Optional bool // ?. — yields none if Obj is none
	// OptRecv is set by the checker when this is an option method
	// (unwrap, unwrap_or, is_some, is_none, map) called on a receiver of
	// option type: the untyped backends then never dispatch it to the held
	// value's own method of the same name.
	OptRecv bool
}

type AssignExpr struct {
	BaseExpr
	Target Expr
	Value  Expr
	Op     string // "=", "+=", ...
}

type IfExpr struct {
	BaseExpr
	Cond Expr
	Then []Stmt
	Else []Stmt // nil if no else
}

type BlockExpr struct {
	BaseExpr
	Stmts []Stmt
}

type Param struct {
	Name string
	Type *TypeExpr // may be nil
	Pos  Span
}

type FnExpr struct {
	BaseExpr
	MatchWrapper bool   // compiler-generated match IIFE (VM): returns use sentinel
	Name         string // "" for anonymous
	NamePos      Span   // span of the name token when Name != "" (semantic edits)
	Params       []Param
	RetType      *TypeExpr
	Generics     []string
	Body         []Stmt
	IsArrow      bool // fn(x) => expr  (Body = [return expr])
}

type MatchArm struct {
	Patterns []Pattern
	Guard    Expr // may be nil
	Body     Expr
	Pos      Span
}

type Pattern interface {
	patternNode()
	GetSpan() Span
}

type BasePat struct{ Pos Span }

func (b *BasePat) GetSpan() Span { return b.Pos }

type PatWildcard struct{ BasePat }
type PatVar struct {
	BasePat
	Name string
}
type PatLiteral struct {
	BasePat
	Value Expr // IntLit/FloatLit/StringLit/BoolLit/NilLit
}
type PatSome struct {
	BasePat
	Inner Pattern
}
type PatOk struct {
	BasePat
	Inner Pattern
}
type PatErr struct {
	BasePat
	Inner Pattern
}
type PatList struct {
	BasePat
	Elems []Pattern
}
type PatTuple struct {
	BasePat
	Elems []Pattern
}
type PatStruct struct {
	BasePat
	Name   string
	Fields []PatField
}
type PatEnum struct {
	BasePat
	EnumName string
	Variant  string
	Args     []Pattern
}
type PatField struct {
	Name string
	Pat  Pattern // nil means bind same name
}

type MatchExpr struct {
	BaseExpr
	Scr  Expr
	Arms []MatchArm
	// Desugared marks compiler-generated matches (skip IIFE desugar).
	Desugared bool
}

type SpawnExpr struct {
	BaseExpr
	Body []Stmt
}

type RecvExpr struct {
	BaseExpr
	Ch Expr
}

// ---- Types ----

type TypeExprKind int

const (
	TypNamed TypeExprKind = iota
	TypList
	TypMap
	TypOption
	TypChan
	TypFn
	TypFixedArray
	TypTuple
	TypRef
)

type TypeExpr struct {
	Kind    TypeExprKind
	Name    string      // for TypNamed
	Qual    string      // TypNamed written qualified (`geo.Point`): the module alias; Name is "Point"
	Args    []*TypeExpr // generic args / list elem / map k,v / chan elem / option inner / ref inner
	Mutable bool        // TypRef: &mut T when true, &T when false
	Len     int         // TypFixedArray resolved length (checker-filled)
	LenName string      // TypFixedArray length from a const identifier
	LenExpr Expr        // TypFixedArray length expression (call/arith)
	Pos     Span
}

// ---- Statements ----

type Stmt interface {
	stmtNode()
	GetSpan() Span
}

type BaseStmt struct{ Pos Span }

func (b *BaseStmt) GetSpan() Span { return b.Pos }

type ExprStmt struct {
	BaseStmt
	Expr Expr
}

type LetStmt struct {
	BaseStmt
	Name    string
	NamePos Span // span of the bound name token (semantic edits)
	Type    *TypeExpr
	Value   Expr // may be nil
	Mutable bool
	Const   bool
}

type LetTupleStmt struct {
	BaseStmt
	Names   []string
	NamePos []Span // per-name token spans, parallel to Names (may be nil)
	Mutable bool
	Value   Expr
}

type FnDecl struct {
	BaseStmt
	Const      bool   // declared `const fn`: compile-time evaluable
	Extern     bool   // declared `extern`: native builds may link ffi.go's Ext_<name>
	Memo       bool   // declared `memo fn` / `@memo`: automatically memoized pure function
	MemoLimit  int    // bounded cache capacity (0 = unbounded unless arena policy clears)
	MemoPolicy string // "", "lru", or "arena"
	CName      string // optional C symbol override from @cname("...")
	// Verified: declared `@verified` / `@verified(kinds)`. Every proof
	// obligation the static verifier records inside the body (and the
	// requires clauses at each analyzed direct call site) must be proven,
	// or checking fails (VANTA022). VerifiedKinds restricts the obligation
	// kinds (bounds, contract, overflow, shift); nil means all of them.
	Verified      bool
	VerifiedKinds []string
	Name          string
	NamePos       Span // span of the declared name token (semantic edits)
	Params        []Param
	RetType       *TypeExpr
	Generics      []string
	Requires      []Expr // precondition contracts (`requires <cond>`)
	Ensures       []Expr // postcondition contracts (`ensures <cond>`, may reference `result`)
	Body          []Stmt
	// BodyOpen/BodyClose span the `{`/`}` tokens of a block body (zero for
	// arrow bodies and bodiless externs); ArrowPos spans the `=>` token of
	// an arrow body. Recorded for `vanta edit replace-fn` span splicing.
	BodyOpen  Span
	BodyClose Span
	ArrowPos  Span
}

type StructField struct {
	Name string
	Type *TypeExpr
	Pos  Span
}

type StructDecl struct {
	BaseStmt
	Name     string
	NamePos  Span
	Generics []string
	Fields   []StructField
}

type EnumVariant struct {
	Name   string
	Fields []*TypeExpr // empty for unit variants
	Pos    Span
}

type EnumDecl struct {
	BaseStmt
	Name     string
	NamePos  Span
	Generics []string
	Variants []EnumVariant
}

type InterfaceDecl struct {
	BaseStmt
	Name    string
	NamePos Span
	Methods []*FnDecl // signatures only (Body is nil)
}

type ImplDecl struct {
	BaseStmt
	TypeName string
	TypePos  Span // span of the type-name token (semantic edits)
	Generics []string
	Methods  []*FnDecl
}

type ImportStmt struct {
	BaseStmt
	Path     string
	Alias    string
	AliasPos Span // span of the alias token when written with `as` (zero otherwise)
}

// LinkDirectiveStmt records `@link("...")`, `@header("...")`, or `@include("...")`,
// and `extern type Name` (Kind "type": an opaque C handle type).
type LinkDirectiveStmt struct {
	BaseStmt
	Kind  string // "link", "header", "include", "type"
	Value string
}

// PermissionDirective is one entry of a permissions{} block:
// fs.read("./data") / fs.write("./out") carry Mode "paths";
// network.none / subprocess.all / ffi.none carry Mode "none"|"all".
type PermissionDirective struct {
	Capability string // "fs.read", "fs.write", "network", "subprocess", "ffi"
	Mode       string // "paths", "none", or "all"
	Paths      []string
	Pos        Span
}

// PermissionsStmt is the in-language capability manifest block
// (`permissions { ... }`), allowed only as the first statement of a
// file. Backends execute it as a no-op; the effective sandbox is
// derived from it (see permissions.go). Keeping it in the []Stmt
// stream preserves the ParseSource API used by every backend.
type PermissionsStmt struct {
	BaseStmt
	Directives []PermissionDirective
}

type ReturnStmt struct {
	BaseStmt
	Value Expr // may be nil
}

type WhileStmt struct {
	BaseStmt
	Cond Expr
	Body []Stmt
}

type ForStmt struct {
	BaseStmt
	Var      string
	VarPos   Span // span of the loop-variable token (semantic edits)
	Iter     Expr
	Body     []Stmt
	Parallel bool // `par for` multi-core data-parallel loop
	Gpu      bool // `@gpu par for` optional GPU offload
}

type BreakStmt struct{ BaseStmt }
type ContinueStmt struct{ BaseStmt }

type UnsafeStmt struct {
	BaseStmt
	Body []Stmt
}

type YieldStmt struct {
	BaseStmt
	Value Expr
}

type DeferStmt struct {
	BaseStmt
	Expr Expr // must be a call
}

type ThrowStmt struct {
	BaseStmt
	Value Expr
}

type TryStmt struct {
	BaseStmt
	Body      []Stmt
	CatchVar  string
	CatchPos  Span // span of the catch-variable token (semantic edits)
	CatchBody []Stmt
	Finally   []Stmt // may be nil
	// HasCatch/HasFinally record whether the clause was present in the
	// source, even when its block is empty (an empty block parses to a
	// nil slice, indistinguishable from an absent clause otherwise).
	HasCatch   bool
	HasFinally bool
}

// HasCatchClause reports whether a catch clause is present (an empty
// catch body still catches).
func (d *TryStmt) HasCatchClause() bool { return d.HasCatch || d.CatchBody != nil }

// HasFinallyClause reports whether a finally clause is present.
func (d *TryStmt) HasFinallyClause() bool { return d.HasFinally || d.Finally != nil }

type BlockStmt struct {
	BaseStmt
	Stmts []Stmt
}

// marker methods
func (*IntLit) exprNode()      {}
func (*FloatLit) exprNode()    {}
func (*StringLit) exprNode()   {}
func (*BoolLit) exprNode()     {}
func (*NilLit) exprNode()      {}
func (*ListLit) exprNode()     {}
func (*TupleLit) exprNode()    {}
func (*TryPropExpr) exprNode() {}
func (*DictLit) exprNode()     {}
func (*VarExpr) exprNode()     {}
func (*BinaryExpr) exprNode()  {}
func (*UnaryExpr) exprNode()   {}
func (*CallExpr) exprNode()    {}
func (*IndexExpr) exprNode()   {}
func (*SliceExpr) exprNode()   {}
func (*FieldExpr) exprNode()   {}
func (*AssignExpr) exprNode()  {}
func (*IfExpr) exprNode()      {}
func (*BlockExpr) exprNode()   {}
func (*FnExpr) exprNode()      {}
func (*MatchExpr) exprNode()   {}
func (*SpawnExpr) exprNode()   {}
func (*RecvExpr) exprNode()    {}

func (*PatWildcard) patternNode() {}
func (*PatVar) patternNode()      {}
func (*PatLiteral) patternNode()  {}
func (*PatSome) patternNode()     {}
func (*PatOk) patternNode()       {}
func (*PatErr) patternNode()      {}
func (*PatList) patternNode()     {}
func (*PatTuple) patternNode()    {}
func (*PatStruct) patternNode()   {}
func (*PatEnum) patternNode()     {}

func (*ExprStmt) stmtNode()          {}
func (*LetStmt) stmtNode()           {}
func (*LetTupleStmt) stmtNode()      {}
func (*FnDecl) stmtNode()            {}
func (*StructDecl) stmtNode()        {}
func (*EnumDecl) stmtNode()          {}
func (*ImplDecl) stmtNode()          {}
func (*InterfaceDecl) stmtNode()     {}
func (*ImportStmt) stmtNode()        {}
func (*LinkDirectiveStmt) stmtNode() {}
func (*PermissionsStmt) stmtNode()   {}
func (*ReturnStmt) stmtNode()        {}
func (*WhileStmt) stmtNode()         {}
func (*ForStmt) stmtNode()           {}
func (*BreakStmt) stmtNode()         {}
func (*ContinueStmt) stmtNode()      {}
func (*ThrowStmt) stmtNode()         {}
func (*DeferStmt) stmtNode()         {}
func (*YieldStmt) stmtNode()         {}
func (*UnsafeStmt) stmtNode()        {}
func (*TryStmt) stmtNode()           {}
func (*BlockStmt) stmtNode()         {}

// ContainsYield reports whether stmts contain a yield that belongs to this
// function (stopping at nested FnExpr/SpawnExpr boundaries).
func ContainsYield(stmts []Stmt) bool {
	found := false
	var walkE func(e Expr)
	var walkS func(stmts []Stmt)
	walkE = func(e Expr) {
		if e == nil || found {
			return
		}
		switch ex := e.(type) {
		case *FnExpr, *SpawnExpr:
			// boundaries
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
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TryPropExpr:
			walkE(ex.Expr)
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
			if found {
				return
			}
			switch d := st.(type) {
			case *YieldStmt:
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
				walkE(d.Expr)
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
