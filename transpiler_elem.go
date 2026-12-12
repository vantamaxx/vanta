// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "fmt"

func (t *transpiler) nativeElemRef(ix *IndexExpr, isMut bool) string {
	ot := t.typesOf(ix.Obj)
	if ot != nil && ot.Kind == "ref" {
		ot = ot.Elem
	}
	if ot == nil || (ot.Kind != "list" && ot.Kind != "array") {
		return ""
	}
	oc := t.genExpr(ix.Obj)
	ic := t.genExpr(ix.Index)
	if ot.Kind == "array" && !t.usesArena && isVarExpr(ix.Obj) {
		// typed arrays held in a variable are Go slices here
		get, set := map[string]string{"i64": "pIdxI64", "f64": "pIdxF64", "u8": "pIdxU8"}[ot.Name],
			map[string]string{"i64": "pSetIdxI64", "f64": "pSetIdxF64", "u8": "pSetIdxU8"}[ot.Name]
		if get != "" {
			return fmt.Sprintf("(func() *VRef { __o, __i := %s, any(%s); _ = %s(__o, __i); return &VRef{Mut: %v, Get: func() any { return %s(__o, __i) }, Set: func(__v any) { %s(__o, __i, __v) }} })()",
				oc, ic, get, isMut, get, set)
		}
	}
	return fmt.Sprintf("(func() *VRef { __o, __i := any(%s), any(%s); _ = vIndex(__o, __i); return &VRef{Mut: %v, Get: func() any { return vIndex(__o, __i) }, Set: func(__v any) { vSetIndex(__o, __i, __v) }} })()",
		oc, ic, isMut)
}
