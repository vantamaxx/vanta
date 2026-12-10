// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// nativePreludeParity is appended to nativePrelude: runtime helpers that
// bring the --native backend's observable behaviour (printing, type names,
// error messages, JSON) in line with the tree-walking interpreter.
const nativePreludeParity = `
// vStructNamer is implemented by every generated struct type: it reports
// the Vanta-level type name (type(), error messages).
type vStructNamer interface{ vStructName() string }

// vFieldLister is implemented by every generated struct type: field names
// and values in declaration order (json.stringify, reflection helpers).
type vFieldLister interface{ vFieldList() ([]string, []any) }

// vStrQ renders a value the way it appears nested inside a container or a
// struct: strings are quoted.
func vStrQ(v any) string {
	var sb strings.Builder
	vWriteStr(&sb, v, true)
	return sb.String()
}

// pThrowUser raises the value of a Vanta throw statement.
func pThrowUser(v any) VThrow {
	t := pThrowVal(v)
	t.User = true
	return t
}

// pIdxInt converts a dynamic index, reporting a non-int index the way the
// interpreter does ("list index must be int, got string").
func pIdxInt(kind string, i any) int64 {
	if n, ok := i.(int64); ok {
		return n
	}
	vThrowf("%s index must be int, got %s", kind, vTypeName(i))
	return 0
}

// vFieldSetter is implemented by every generated struct type: a copy of the
// struct with one field replaced (field assignment through an untyped value).
type vFieldSetter interface {
	vWithField(name string, v any) (any, bool)
}

// vSetFieldDyn assigns obj.name = val where obj's type is only known at run
// time, returning the updated value to store back (structs are values).
func vSetFieldDyn(obj any, name string, val any) any {
	if r, ok := obj.(*VRef); ok {
		r.Set(vSetFieldDyn(r.Get(), name, val))
		return obj
	}
	if fs, ok := obj.(vFieldSetter); ok {
		if nv, ok := fs.vWithField(name, val); ok {
			return nv
		}
	}
	vThrowf("%s has no field '%s'", vTypeName(obj), name)
	return obj
}

// VCPtr is an untyped C pointer (cptr(addr)) handed to ffi.go functions.
type VCPtr struct{ Addr int64 }

// pCPtr implements cptr(addr). Without an ffi.go there is no C code to pass
// it to, and like the interpreter the call is an error.
func pCPtr(v any, ffi bool) any {
	if !ffi {
		vThrowf("cptr(): C pointers need a compiled backend (vanta run --opt)")
	}
	return VCPtr{Addr: vAsInt64(v)}
}

// pCompoundNum checks the current value of a container element updated by
// a compound arithmetic assignment (m[k] += v on a missing key).
func pCompoundNum(op string, cur any, valType string) any {
	switch cur.(type) {
	case int64, float64:
		return cur
	}
	vThrowf("operator %s requires numbers, got %s and %s", op, vTypeName(cur), valType)
	return nil
}

// pIsNumeric reports whether v takes part in arithmetic (int, float,
// bigint, decimal).
func pIsNumeric(v any) bool {
	switch v.(type) {
	case int64, float64, *VBigInt, *VDecimal:
		return true
	}
	return false
}
`
