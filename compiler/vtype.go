// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import "strings"

// VType is Vanta's static type representation, shared by the checker,
// verifier, and every backend. (Extracted from checker.go; see
// compiler/README.md for the package layout.)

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
	UserFn       bool // fn declared in source: the parameter list is exact (even when empty)
	NoValue      bool // fn declared without a return type whose body never produces a value
}

var (
	TInt    = &VType{Kind: "int"}
	TFloat  = &VType{Kind: "float"}
	TBool   = &VType{Kind: "bool"}
	TString = &VType{Kind: "string"}
	TVoid   = &VType{Kind: "void"}
	TAny    = &VType{Kind: "any"}
	TNone   = &VType{Kind: "none"}
	TError  = &VType{Kind: "error"}
)

func ListOf(e *VType) *VType { return &VType{Kind: "list", Elem: e} }

// OptionOf is T?. Options do not nest: (T?)? is T? (see option_sema.go).
func OptionOf(e *VType) *VType {
	if e != nil && (e.Kind == "option" || e.Kind == "none") {
		return e // options are flat: T?? is T?, some(none) is none
	}
	return &VType{Kind: "option", Elem: e}
}
func ChanOf(e *VType) *VType   { return &VType{Kind: "chan", Elem: e} }
func MapOf(k, v *VType) *VType { return &VType{Kind: "map", Key: k, Val: v} }
func ResultOf(ok, err *VType) *VType {
	return &VType{Kind: "result", Elem: ok, Val: err}
}
func FnType(params []*VType, ret *VType) *VType {
	return &VType{Kind: "fn", Params: params, Ret: ret}
}
func TupleOf(elems []*VType) *VType {
	return &VType{Kind: "tuple", Params: elems}
}
func RefOf(inner *VType, mutable bool) *VType {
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
		return "[" + t.Elem.String() + "; " + Itoa(t.Len) + "]"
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
	case "fiber":
		if t.Elem != nil && t.Elem.Kind != "void" {
			return "fiber<" + t.Elem.String() + ">"
		}
		return "fiber"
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
	case "cptr":
		return CptrString(t)
	}
	return t.Kind
}

// isNumeric reports whether kind is int/float.
func IsNumKind(k string) bool { return k == "int" || k == "float" }

// Compatible: may a value of type `actual` be used where `expected` is required?
func Compatible(expected, actual *VType) bool {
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
		return expected.Kind == "option" || expected.Kind == "any" || expected.Kind == "cptr"
	}
	if expected.Kind == "option" && actual.Kind == "option" {
		return Compatible(expected.Elem, actual.Elem)
	}
	if expected.Kind == "option" {
		// T assignable to T? (auto-wrap), T? handled above
		return Compatible(expected.Elem, actual)
	}
	if expected.Kind == "fixedarray" {
		if actual.Kind == "fixedarray" {
			return expected.Len == actual.Len && Compatible(expected.Elem, actual.Elem)
		}
		if actual.Kind == "list" {
			return Compatible(expected.Elem, actual.Elem)
		}
		if actual.Kind == "array" {
			var at *VType = TInt
			if actual.Name == "f64" {
				at = TFloat
			}
			return Compatible(expected.Elem, at)
		}
		return false
	}
	if expected.Kind != actual.Kind {
		return false
	}
	switch expected.Kind {
	case "list", "set":
		return Compatible(expected.Elem, actual.Elem)
	case "array":
		return expected.Name == actual.Name || actual.Name == "" || expected.Name == ""
	case "map":
		return Compatible(expected.Key, actual.Key) && Compatible(expected.Val, actual.Val)
	case "chan", "generator":
		return Compatible(expected.Elem, actual.Elem)
	case "fiber":
		// fiber<T> carries the spawn body's result type; an unannotated
		// `fiber` (nil element) matches any fiber.
		if expected.Elem == nil || actual.Elem == nil || expected.Elem.Kind == "void" || actual.Elem.Kind == "void" {
			return expected.Elem == nil || actual.Elem == nil || expected.Elem.Kind == actual.Elem.Kind
		}
		return Compatible(expected.Elem, actual.Elem)
	case "result":
		return Compatible(expected.Elem, actual.Elem) && Compatible(expected.Val, actual.Val)
	case "tuple":
		if len(expected.Params) != len(actual.Params) {
			return false
		}
		for i := range expected.Params {
			if !Compatible(expected.Params[i], actual.Params[i]) {
				return false
			}
		}
		return true
	case "ref":
		if expected.Mutable && !actual.Mutable {
			return false
		}
		return Compatible(expected.Elem, actual.Elem)
	case "struct", "enum":
		if expected.Name != actual.Name {
			return false
		}
		if len(expected.TypeArgs) > 0 && len(actual.TypeArgs) == len(expected.TypeArgs) {
			for i := range expected.TypeArgs {
				if !Compatible(expected.TypeArgs[i], actual.TypeArgs[i]) {
					return false
				}
			}
		}
		return true
	case "fn":
		return FnCompatible(expected, actual)
	case "module":
		return expected.Name == actual.Name
	case "cptr":
		return CptrCompatible(expected, actual)
	case "typevar":
		return true
	default:
		return true
	}
}

// SpawnResultType is the type `join()` returns for a fiber running body: the
// unified type of its `return` values and of a trailing expression statement
// (which, as in a function body, is the fiber's result). It is nil (unknown)
// when they disagree, and void when the body produces no value.
func SpawnResultType(body []Stmt, rets []*VType, last *VType) *VType {
	var res *VType
	seen := false
	add := func(t *VType) {
		if t == nil || t.Kind == "any" || t.Kind == "typevar" {
			res, seen = nil, true
			return
		}
		if !seen {
			res, seen = t, true
			return
		}
		if res == nil {
			return
		}
		if Compatible(res, t) && Compatible(t, res) {
			return
		}
		u := Unify(res, t)
		if u == nil || u.Kind == "any" {
			res = nil
			return
		}
		res = u
	}
	for _, t := range rets {
		add(t)
	}
	if n := len(body); n > 0 {
		if _, isExpr := body[n-1].(*ExprStmt); isExpr && last != nil && last.Kind != "void" {
			add(last)
		}
	}
	if !seen {
		return TVoid
	}
	return res
}

// Unify two branch types (least upper bound-ish)
func Unify(a, b *VType) *VType {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if Compatible(a, b) {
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
	if Compatible(b, a) {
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
	return TAny
}

func WidenIfNone(a, b *VType) *VType {
	for _, pair := range [2][2]*VType{{a, b}, {b, a}} {
		nSide, vSide := pair[0], pair[1]
		if nSide.Kind == "none" && vSide.Kind != "none" && vSide.Kind != "any" && vSide.Kind != "void" && vSide.Kind != "typevar" {
			if vSide.Kind == "option" {
				return vSide
			}
			return &VType{Kind: "option", Elem: vSide}
		}
	}
	return TAny
}

func IsConcrete(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "any", "typevar", "iface":
		return false
	}
	return true
}

// nonNumericKind: a statically known type no arithmetic operator accepts.

func FnCompatible(expected, actual *VType) bool {
	typed := func(t *VType) bool {
		if t.Variadic {
			return false
		}
		for _, p := range t.Params {
			if !IsConcrete(p) {
				return false
			}
		}
		return true
	}
	if typed(expected) && typed(actual) {
		if len(expected.Params) != len(actual.Params) {
			return false
		}
		for i := range expected.Params {
			if !Compatible(actual.Params[i], expected.Params[i]) && !Compatible(expected.Params[i], actual.Params[i]) {
				return false
			}
		}
	}
	if expected.Ret == nil || actual.Ret == nil {
		return true
	}
	switch expected.Ret.Kind {
	case "void", "any", "typevar":
		return true
	}
	switch actual.Ret.Kind {
	case "any", "typevar":
		return true
	}
	return Compatible(expected.Ret, actual.Ret)
}

// CptrCompatible: may a pointer of type actual be used where expected is
// required? Handles are distinct types; any handle converts to `cptr`.
func CptrCompatible(expected, actual *VType) bool {
	return expected.Name == "" || expected.Name == actual.Name
}

func CptrString(t *VType) string {
	if t.Name != "" {
		return t.Name
	}
	return "cptr"
}
