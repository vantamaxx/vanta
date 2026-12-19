// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
)

// Bounds-check elimination (BCE).
//
// The static verifier (verifier.go) proves some list/array index expressions
// in range: 0 <= i < len(xs) every time the expression is evaluated, in the
// interpreter's evaluation order. The --opt backend emits such an access as
// a plain `xs.data[i]` instead of `xs.data[vrt_idx(i, xs.len, kind)]`; the
// --native backend emits `s[i]` instead of the pIdx* helpers (Go keeps its
// own bounds check there, so --native only saves the helper call and the
// negative-index branch).
//
// A proof is only used when C (or Go) evaluates the access in the order the
// verifier assumed: the index expression, and for an element assignment the
// assigned value, must not contain a call, assignment, channel receive or
// other construct that could change the container between the container's
// read and the access (C leaves the order of `xs.data` and `f()` in
// `xs.data[f()]` unspecified).
//
// VANTA_NO_BCE=1 turns elimination off. VANTA_BCE_REPORT=1 prints, on stderr
// at code generation time, every list/array index site with whether its
// check was eliminated and why not.

// bceDisabled reports whether the VANTA_NO_BCE kill switch is set.
func bceDisabled() bool {
	v := os.Getenv("VANTA_NO_BCE")
	return v != "" && v != "0"
}

func bceReportEnabled() bool {
	v := os.Getenv("VANTA_BCE_REPORT")
	return v != "" && v != "0"
}

// bceLog records, per verification run, the decision taken at each index
// site a backend generated. It is keyed by the VerifyInfo so that the code
// generator structs need no new fields.
type bceLog struct {
	sites map[*IndexExpr]string // "" = eliminated, otherwise the reason kept
	order []*IndexExpr
}

var (
	bceLogsMu sync.Mutex
	bceLogs   = map[*VerifyInfo]*bceLog{}
)

func bceRecord(info *VerifyInfo, ix *IndexExpr, why string) {
	if info == nil || !bceReportEnabled() {
		return
	}
	bceLogsMu.Lock()
	defer bceLogsMu.Unlock()
	l := bceLogs[info]
	if l == nil {
		l = &bceLog{sites: map[*IndexExpr]string{}}
		bceLogs[info] = l
	}
	if prev, ok := l.sites[ix]; ok {
		// The same node can be generated more than once (generic
		// instantiations); report it eliminated only if it always was.
		if prev == "" && why != "" {
			l.sites[ix] = why
		}
		return
	}
	l.sites[ix] = why
	l.order = append(l.order, ix)
}

// bceDecide reports whether the bounds check of ix (a list or array access)
// can be dropped, and records the decision for the report.
func bceDecide(info *VerifyInfo, ix *IndexExpr) bool {
	why := bceWhyKept(info, ix)
	bceRecord(info, ix, why)
	return why == ""
}

func bceWhyKept(info *VerifyInfo, ix *IndexExpr) string {
	switch {
	case bceDisabled():
		return "VANTA_NO_BCE is set"
	case info == nil || info.Aborted:
		return "verifier did not run to completion"
	case !info.ProvenBounds[ix]:
		return "index not proved in range"
	case !bceOrderSafe(ix.Index, info):
		return "index expression may have side effects (evaluation order)"
	}
	return ""
}

// bceOrderSafe reports whether evaluating e cannot change any container.
// Only a whitelist of expression forms qualifies: literals, variables,
// operators, field and index reads, and calls of the len/min/max/abs
// builtins (VerifyInfo.PureCalls).
func bceOrderSafe(e Expr, info *VerifyInfo) bool {
	if info == nil {
		return false
	}
	switch x := e.(type) {
	case *IntLit, *FloatLit, *BoolLit, *StringLit, *VarExpr:
		return true
	case *BinaryExpr:
		return x.Op != "<-" && x.Op != "|>" && bceOrderSafe(x.Left, info) && bceOrderSafe(x.Right, info)
	case *UnaryExpr:
		return bceOrderSafe(x.Expr, info)
	case *FieldExpr:
		return bceOrderSafe(x.Obj, info)
	case *IndexExpr:
		return bceOrderSafe(x.Obj, info) && bceOrderSafe(x.Index, info)
	case *CallExpr:
		if !info.PureCalls[x] {
			return false
		}
		if fe, ok := x.Fn.(*FieldExpr); ok && !bceOrderSafe(fe.Obj, info) {
			return false
		}
		for _, a := range x.Args {
			if !bceOrderSafe(a, info) {
				return false
			}
		}
		return true
	}
	return false
}

// optIndexC returns the C index to use in `oc.data[...]` for ix: the bare
// index when the check is eliminated, else the checked vrt_idx call.
func (g *optCodegen) optIndexC(ix *IndexExpr, ot *VType, oc, ic string) string {
	if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "fixedarray" {
		// A parameter (or a let alias of one) may share storage with a
		// caller container mutated during the call, invalidating the
		// verifier's length facts: keep the check there — except for a
		// direct, unboxed `p[i]`. A list/array parameter is a by-value
		// VVec struct, so `p.len` is this frame's own snapshot: only code
		// in this function (which the verifier sees) can change it, and the
		// runtime check would compare against that same snapshot. This is
		// what lets a `requires i < len(xs)` contract remove the callee's
		// check (the contract is proven at every call site or checked at
		// entry). Nested reads (`p[i][j]` loads an inner header from shared
		// storage) and boxed parameters (a closure may mutate them) keep it.
		// A struct field (`self.items[i]`): the verifier proves it against
		// the field's length, but the struct's storage may be shared with
		// the caller or another alias, so the --opt check stays for now.
		if _, field := ix.Obj.(*FieldExpr); field {
			bceRecord(g.chk.Verify, ix, "container is a struct field (may alias)")
			return fmt.Sprintf("vrt_idx(%s, %s.len, %d)", ic, oc, optIdxKind(ot))
		}
		if ve := rootVarOf(ix.Obj); ve != nil {
			_, direct := ix.Obj.(*VarExpr)
			if v := g.lookupVar(ve.Name); v != nil && v.paramRoot && (v.typ == nil || v.typ.Kind != "ref") && (!direct || v.boxed) {
				bceRecord(g.chk.Verify, ix, "container is a parameter (may alias caller state)")
				return fmt.Sprintf("vrt_idx(%s, %s.len, %d)", ic, oc, optIdxKind(ot))
			}
		}
		if bceDecide(g.chk.Verify, ix) {
			return "(" + ic + ")"
		}
	}
	return fmt.Sprintf("vrt_idx(%s, %s.len, %d)", ic, oc, optIdxKind(ot))
}

// optElemAssignValue returns the C value of an element assignment
// `xs[i] op= value`, whose value's C text val has already been generated.
//
// For `=` the value is converted to the element's C type from val, so the
// value is generated, and evaluated, once (only the forms whose C text
// depends on the slot type, empty literals and option slots, are generated
// for it). When evaluating the value could change a container (it calls a
// function, say), it is stored in a temporary first: the interpreter
// evaluates the value before the element's container and index, and C
// leaves the order of the two sides of `=` unspecified.
func (g *optCodegen) optElemAssignValue(ae *AssignExpr, ot, elemT *VType, val string, span Span) string {
	if ae.Op == "=" {
		switch {
		case ot.Kind == "rawbuf" || (ot.Kind == "array" && ot.Name == "u8") || elemT.Kind == "bool":
			val = "(uint8_t)(" + val + ")"
		case optEmptyLit(ae.Value) || elemT.Kind == "option":
			val = g.genExprAs(ae.Value, elemT, span)
		default:
			val = g.convertC(val, g.typeOf(ae.Value), elemT, span)
		}
	}
	if !optEmptyLit(ae.Value) && !bceOrderSafe(ae.Value, g.chk.Verify) {
		tmp := g.temp()
		g.emit(fmt.Sprintf("    __typeof__(%s) %s = %s;", val, tmp, val))
		val = tmp
	}
	return val
}

func optEmptyLit(e Expr) bool {
	switch lit := e.(type) {
	case *ListLit:
		return len(lit.Elems) == 0
	case *DictLit:
		return len(lit.Keys) == 0
	}
	return false
}

// optShadows reports whether a let of name would shadow a variable of
// the same name in any enclosing --opt scope.
func optShadows(scopes []map[string]*optVar, name string) bool {
	for i := len(scopes) - 1; i >= 0; i-- {
		if _, ok := scopes[i][name]; ok {
			return true
		}
	}
	return false
}

// nativeVerify returns the verification facts of the module being
// transpiled by the --native backend.
func (t *transpiler) nativeVerify() *VerifyInfo {
	// Facts are per module; a program of several modules is not analysed as
	// a whole (an imported module's globals can be changed from outside),
	// so only single-module programs use them.
	if t.curMod == nil || t.curMod.chk == nil || len(t.mods) != 1 {
		return nil
	}
	return t.curMod.chk.Verify
}

// nativeIndexRead returns the Go expression for reading oc[ic] from a typed
// array (Go slice) whose element type is elem ("i64", "f64" or "u8") when
// the verifier proved the access in range, or "" when the checked helper
// must be used.
func (t *transpiler) nativeIndexRead(ix *IndexExpr, oc, ic, elem string) string {
	if elem != "i64" && elem != "f64" && elem != "u8" {
		return ""
	}
	if _, field := ix.Obj.(*FieldExpr); field {
		return "" // struct field: keep the check, as --opt does
	}
	if !bceDecide(t.nativeVerify(), ix) {
		return ""
	}
	acc := oc + "[vAsInt64(" + ic + ")]"
	if elem == "u8" {
		return "int64(" + acc + ")"
	}
	return acc
}

// bceReport returns the report for info's index sites (empty when nothing
// was recorded) and forgets them.
func bceReport(info *VerifyInfo, backend string) string {
	bceLogsMu.Lock()
	l := bceLogs[info]
	delete(bceLogs, info)
	bceLogsMu.Unlock()
	if l == nil {
		return ""
	}
	order := append([]*IndexExpr(nil), l.order...)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i].GetSpan(), order[j].GetSpan()
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
	var sb strings.Builder
	elim := 0
	for _, ix := range order {
		why := l.sites[ix]
		if why == "" {
			elim++
			fmt.Fprintf(&sb, "bce: %s: %s: bounds check eliminated\n", ix.GetSpan(), contractExprText(ix))
		} else {
			fmt.Fprintf(&sb, "bce: %s: %s: check kept (%s)\n", ix.GetSpan(), contractExprText(ix), why)
		}
	}
	fmt.Fprintf(&sb, "bce: %s: eliminated %d of %d list/array bounds checks\n", backend, elim, len(order))
	return sb.String()
}

// bceReportOut receives the VANTA_BCE_REPORT output (tests swap it).
var bceReportOut io.Writer = os.Stderr

// bceFlushReport prints and clears the report for info when
// VANTA_BCE_REPORT is set.
func bceFlushReport(info *VerifyInfo, backend string) {
	if info == nil || !bceReportEnabled() {
		return
	}
	if r := bceReport(info, backend); r != "" {
		fmt.Fprint(bceReportOut, r)
	}
}
