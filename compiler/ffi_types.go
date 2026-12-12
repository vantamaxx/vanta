// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

func (c *Checker) resolveFFIType(te *TypeExpr) *VType {
	if te == nil || te.Kind != TypNamed || len(te.Args) > 0 {
		return nil
	}
	if _, ok := FFIIntTypes[te.Name]; ok {
		return TInt
	}
	if _, ok := FFIFloatTypes[te.Name]; ok {
		return TFloat
	}
	if FFIStringTypes[te.Name] {
		if c.externSig == 0 {
			c.errAt(te.Pos, "'%s' is only valid in extern fn signatures (use string)", te.Name)
		}
		return TString
	}
	if te.Name == "cptr" {
		return TCPtr
	}
	if c.externTypes[te.Name] {
		return CHandleType(te.Name)
	}
	return nil
}

// recordExternType registers an opaque handle type from `extern type Name`.

func (c *Checker) recordExternType(d *LinkDirectiveStmt) {
	if c.externTypes == nil {
		c.externTypes = map[string]bool{}
	}
	if _, clash := c.Structs[d.Value]; clash {
		c.errAt(d.GetSpan(), "extern type '%s' clashes with a struct of the same name", d.Value)
	}
	c.externTypes[d.Value] = true
}

// cptrMethodType types the methods every C pointer value has.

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

func CptrMethodType(name string) *VType {
	switch name {
	case "is_null":
		return FnType(nil, TBool)
	case "addr":
		return FnType(nil, TInt)
	}
	return nil
}

// externNeedsCompiledBackend is the error the interpreter and VM report for
// a call to a bodiless extern function.

type FFIIntType struct {
	Ctype    string // C spelling used by the --opt backend
	Bits     int
	Unsigned bool
}

var FFIIntTypes = map[string]FFIIntType{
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

var TCPtr = &VType{Kind: "cptr"}

var FFIFloatTypes = map[string]string{"f32": "float", "f64": "double"}

// FFIStringTypes are the C string spellings: `cstr` is borrowed in both
// directions (a returned `char*` is copied and left alone), `owned_cstr` is a
// returned `char*` that Vanta copies and then releases with free().

var FFIStringTypes = map[string]bool{"cstr": true, "owned_cstr": true}

// tCPtr is the untyped C pointer (`void*`).

func CHandleType(name string) *VType { return &VType{Kind: "cptr", Name: name} }

// resolveFFIType resolves the C interop type names. It returns nil for any
// other name so resolveType can continue with its usual lookup.
