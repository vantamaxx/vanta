// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "fmt"

// C interop types.
//
// `extern fn` declarations describe C functions with C-sized types. At the
// Vanta level every C integer type is an `int` and every C floating type is a
// `float`; the declared width only matters at the call boundary, where the
// compiled backends check that the value fits (a runtime error otherwise, like
// any other integer overflow). C strings are Vanta strings, and pointers are
// either opaque handles (`extern type sqlite3`) or the untyped `cptr`.

// ffiIntType describes one fixed-width C integer type.
type ffiIntType struct {
	ctype    string // C spelling used by the --opt backend
	bits     int
	unsigned bool
}

var ffiIntTypes = map[string]ffiIntType{
	"i8":    {"int8_t", 8, false},
	"i16":   {"int16_t", 16, false},
	"i32":   {"int32_t", 32, false},
	"i64":   {"int64_t", 64, false},
	"u8":    {"uint8_t", 8, true},
	"u16":   {"uint16_t", 16, true},
	"u32":   {"uint32_t", 32, true},
	"u64":   {"uint64_t", 64, true},
	"isize": {"intptr_t", 64, false},
	"usize": {"size_t", 64, true},
}

var ffiFloatTypes = map[string]string{"f32": "float", "f64": "double"}

// ffiStringTypes are the C string spellings: `cstr` is borrowed in both
// directions (a returned `char*` is copied and left alone), `owned_cstr` is a
// returned `char*` that Vanta copies and then releases with free().
var ffiStringTypes = map[string]bool{"cstr": true, "owned_cstr": true}

// tCPtr is the untyped C pointer (`void*`).
var tCPtr = &VType{Kind: "cptr"}

func cHandleType(name string) *VType { return &VType{Kind: "cptr", Name: name} }

// resolveFFIType resolves the C interop type names. It returns nil for any
// other name so resolveType can continue with its usual lookup.
func (c *Checker) resolveFFIType(te *TypeExpr) *VType {
	if te == nil || te.Kind != TypNamed || len(te.Args) > 0 {
		return nil
	}
	if _, ok := ffiIntTypes[te.Name]; ok {
		return tInt
	}
	if _, ok := ffiFloatTypes[te.Name]; ok {
		return tFloat
	}
	if ffiStringTypes[te.Name] {
		if c.externSig == 0 {
			c.errAt(te.Pos, "'%s' is only valid in extern fn signatures (use string)", te.Name)
		}
		return tString
	}
	if te.Name == "cptr" {
		return tCPtr
	}
	if c.externTypes[te.Name] {
		return cHandleType(te.Name)
	}
	return nil
}

// recordExternType registers an opaque handle type from `extern type Name`.
func (c *Checker) recordExternType(d *LinkDirectiveStmt) {
	if c.externTypes == nil {
		c.externTypes = map[string]bool{}
	}
	if _, clash := c.structs[d.Value]; clash {
		c.errAt(d.GetSpan(), "extern type '%s' clashes with a struct of the same name", d.Value)
	}
	c.externTypes[d.Value] = true
}

// cptrCompatible: may a pointer of type actual be used where expected is
// required? Handles are distinct types; any handle converts to `cptr`.
func cptrCompatible(expected, actual *VType) bool {
	return expected.Name == "" || expected.Name == actual.Name
}

func cptrString(t *VType) string {
	if t.Name != "" {
		return t.Name
	}
	return "cptr"
}

// cptrMethodType types the methods every C pointer value has.
func cptrMethodType(name string) *VType {
	switch name {
	case "is_null":
		return fnType(nil, tBool)
	case "addr":
		return fnType(nil, tInt)
	}
	return nil
}

// externNeedsCompiledBackend is the error the interpreter and VM report for
// a call to a bodiless extern function.
func externNeedsCompiledBackend(name string) string {
	return fmt.Sprintf("extern function '%s' is implemented in C and needs a compiled backend (vanta run --opt or vanta build --opt; vanta build --native links it only from an ffi.go)", name)
}

// mergeExternTypes makes the extern types another module's checker knows
// visible here: like struct names, C handle type names are global.
func (c *Checker) mergeExternTypes(from *Checker) {
	if from == nil || len(from.externTypes) == 0 {
		return
	}
	if c.externTypes == nil {
		c.externTypes = map[string]bool{}
	}
	for k := range from.externTypes {
		c.externTypes[k] = true
	}
}
