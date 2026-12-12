// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"os"
	"strings"
)

func ParseFile(path string) ([]Stmt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseSource(string(data), path)
}

func ElemRef(obj, idx Value, isMut bool, span Span) *VRef {
	o := UnwrapRef(obj)
	switch o.(type) {
	case *VList, *VArray:
	default:
		return nil
	}
	_ = indexValue(o, idx, span)
	return &VRef{
		Mut: isMut,
		Get: func() Value { return indexValue(o, idx, span) },
		Set: func(nv Value) { setIndexValue(o, idx, nv, span) },
	}
}

// nativeElemRef returns the Go code for `&xs[i]` / `&mut xs[i]` in the
// --native backend: a reference to the element of a list or typed array.

func DerefBuiltinArgs(name string, args []Value) []Value {
	switch name {
	case "type", "dbg", "copy":
		return args
	}
	if strings.HasPrefix(name, "__") {
		return args
	}
	var out []Value
	for i, a := range args {
		if _, isRef := a.(*VRef); isRef {
			if out == nil {
				out = make([]Value, len(args))
				copy(out, args)
			}
			out[i] = UnwrapRef(a)
		}
	}
	if out == nil {
		return args
	}
	return out
}

// hoistTopLevelFns returns the statements of a file (main program or module)
// with its top-level `fn` declarations moved to the front, in their original
// order, so a call above a declaration finds the function on the interpreter
// and VM, as it does on the native and --opt backends (which compile
// functions separately from the top-level code). Only functions move:
// `let`, `const`, structs, imports and every other statement keep their
// order. A hoisted function that reads a top-level `let` before it is
// initialised is rejected by the checker (checkTopLevelInitOrder).

func CQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\t':
			b.WriteString("\\t")
		case c < 0x20 || c >= 0x7f || c == '?':
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func ExternNeedsCompiledBackend(name string) string {
	return fmt.Sprintf("extern function '%s' is implemented in C and needs a compiled backend (vanta run --opt or vanta build --opt; vanta build --native links it only from an ffi.go)", name)
}

// mergeExternTypes makes the extern types another module's checker knows
// visible here: like struct names, C handle type names are global.
