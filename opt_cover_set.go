// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// set<T> under --opt. A set is a reference (as on the interpreter, where
// it is a shared *VSet): a heap struct holding the elements in insertion
// order plus a hash index for membership. Elements are hashable values (int,
// float, bool, string), exactly the ones the interpreter accepts.

// covSetType returns the C struct name (without the pointer) of set<et>.
func (g *optCodegen) covSetType(et *VType, span Span) string {
	cov := g.covInit()
	if et == nil || et.Kind == "any" {
		g.fail(span, "cannot determine the element type of this set in --opt (annotate it, e.g. `let s: set<string> = set()`)")
	}
	switch et.Kind {
	case "int", "float", "bool", "string":
	default:
		g.fail(span, "set<%s> is not supported (set elements must be int, float, bool or string)", et)
	}
	ec := g.cType(et, span)
	if n, ok := cov.sets[ec]; ok {
		return n
	}
	name := fmt.Sprintf("VSet_%d", len(cov.sets)+1)
	cov.sets[ec] = name
	vc := g.cType(listOf(et), span)
	mc := g.cType(mapOf(et, tInt), span)
	push := fmt.Sprintf("%s_push(&s->items, x)", vc)
	elem := "s->items.data[i]"
	if vc == "VVec_bool" {
		push = fmt.Sprintf("%s_push(&s->items, (uint8_t)x)", vc)
		elem = "(s->items.data[i] != 0)"
	}
	eq := g.eqExpr(elem, "x", et, span)
	fmt.Fprintf(&g.typeDecls, `typedef struct %[1]s { %[2]s items; %[3]s idx; } %[1]s;
static %[1]s* %[1]s_new(void) {
    %[1]s* s = (%[1]s*)calloc(1, sizeof(%[1]s));
    if (!s) vrt_die("out of memory");
    s->items = %[2]s_new();
    s->idx = %[3]s_new();
    return s;
}
static inline bool %[1]s_has(%[1]s* s, %[4]s x) { return s && %[3]s_has(s->idx, x); }
static inline int64_t %[1]s_len(%[1]s* s) { return s ? s->items.len : 0; }
static %[1]s* %[1]s_add(%[1]s* s, %[4]s x) {
    if (!s) vrt_rt_error("add on an uninitialized set");
    if (%[3]s_has(s->idx, x)) return s;
    %[3]s_set(&s->idx, x, 1);
    %[5]s;
    return s;
}
static bool %[1]s_remove(%[1]s* s, %[4]s x) {
    if (!s || !%[3]s_has(s->idx, x)) return false;
    %[3]s_del(&s->idx, x);
    for (int64_t i = 0; i < s->items.len; i++) {
        if (%[6]s) {
            memmove(s->items.data + i, s->items.data + i + 1, (size_t)(s->items.len - i - 1) * sizeof(s->items.data[0]));
            s->items.len--;
            break;
        }
    }
    return true;
}
static %[1]s* %[1]s_clear(%[1]s* s) {
    if (!s) return s;
    s->items = %[2]s_new();
    s->idx = %[3]s_new();
    return s;
}
static %[1]s* %[1]s_copy(%[1]s* s) {
    %[1]s* o = %[1]s_new();
    if (s) for (int64_t i = 0; i < s->items.len; i++) %[1]s_add(o, s->items.data[i]);
    return o;
}
static %[2]s %[1]s_to_list(%[1]s* s) {
    if (!s) return %[2]s_new();
    return %[2]s_slice(s->items, 0, 0, false, false);
}
static %[1]s* %[1]s_from_list(%[2]s v) {
    %[1]s* o = %[1]s_new();
    for (int64_t i = 0; i < v.len; i++) %[1]s_add(o, v.data[i]);
    return o;
}
static %[1]s* %[1]s_union(%[1]s* a, %[1]s* b) {
    %[1]s* o = %[1]s_copy(a);
    if (b) for (int64_t i = 0; i < b->items.len; i++) %[1]s_add(o, b->items.data[i]);
    return o;
}
static %[1]s* %[1]s_intersect(%[1]s* a, %[1]s* b) {
    %[1]s* o = %[1]s_new();
    if (a) for (int64_t i = 0; i < a->items.len; i++) if (%[1]s_has(b, a->items.data[i])) %[1]s_add(o, a->items.data[i]);
    return o;
}
static %[1]s* %[1]s_difference(%[1]s* a, %[1]s* b) {
    %[1]s* o = %[1]s_new();
    if (a) for (int64_t i = 0; i < a->items.len; i++) if (!%[1]s_has(b, a->items.data[i])) %[1]s_add(o, a->items.data[i]);
    return o;
}
`, name, vc, mc, ec, push, eq)
	return name
}

// covSetCType is the C type of set<et> (a pointer).
func (g *optCodegen) covSetCType(t *VType, span Span) string {
	return g.covSetType(t.Elem, span) + "*"
}

// covInferSetElemFor finds the variable bound by ctor call ex (a let or
// assignment) and infers the set's element type from later add/push/has
// calls on that variable. Returns nil when no consistent type is found.
func (g *optCodegen) covInferSetElemFor(ex *CallExpr) *VType {
	var names []string
	optWalkAllStmts(g.prog, func(st Stmt) {
		if d, ok := st.(*LetStmt); ok && d.Value == ex {
			names = append(names, d.Name)
		}
	})
	optWalkExprs(g.prog, func(e Expr) {
		if ae, ok := e.(*AssignExpr); ok && ae.Value == ex {
			if ve, ok := ae.Target.(*VarExpr); ok {
				names = append(names, ve.Name)
			}
		}
	})
	for _, name := range names {
		if et := g.covInferSetElem(name); et != nil {
			return et
		}
	}
	return nil
}

// covInferSetElem infers a set element type from push/add/has-style calls
// on the named variable (or a let/copy alias of it) anywhere in the program.
func (g *optCodegen) covInferSetElem(name string) *VType {
	names := map[string]bool{name: true}
	optWalkAllStmts(g.prog, func(st Stmt) {
		d, ok := st.(*LetStmt)
		if !ok || d.Value == nil {
			return
		}
		src := ""
		if ve, ok := d.Value.(*VarExpr); ok {
			src = ve.Name
		}
		if ce, ok := d.Value.(*CallExpr); ok && len(ce.Args) == 1 {
			if ve, ok := ce.Fn.(*VarExpr); ok && ve.Name == "copy" {
				if av, ok := ce.Args[0].(*VarExpr); ok {
					src = av.Name
				}
			}
		}
		if src != "" && names[src] {
			names[d.Name] = true
		}
	})
	var found *VType
	conflict := false
	optWalkExprs(g.prog, func(e Expr) {
		if conflict {
			return
		}
		ce, ok := e.(*CallExpr)
		if !ok {
			return
		}
		fe, ok := ce.Fn.(*FieldExpr)
		if !ok {
			return
		}
		ve, ok := fe.Obj.(*VarExpr)
		if !ok || !names[ve.Name] {
			return
		}
		switch fe.Name {
		case "add", "push", "insert", "has", "contains", "remove", "discard", "delete":
		default:
			return
		}
		if len(ce.Args) != 1 {
			return
		}
		at := g.covDeref(g.typeOf(ce.Args[0]))
		if at == nil || at.Kind == "any" || at.Kind == "typevar" {
			return
		}
		if found == nil {
			found = at
			return
		}
		if found.String() == at.String() {
			return
		}
		if (found.Kind == "int" || found.Kind == "float") && (at.Kind == "int" || at.Kind == "float") {
			found = tFloat
			return
		}
		conflict = true
	})
	if conflict {
		return nil
	}
	return found
}

// covSetCtor compiles set(a, b, ...) and set(list).
func (g *optCodegen) covSetCtor(ex *CallExpr, span Span) (string, bool) {
	t := g.typeOf(ex)
	var et *VType
	if t != nil && t.Kind == "set" && t.Elem != nil && t.Elem.Kind != "any" {
		et = t.Elem
	}
	if et == nil && g.gen != nil {
		if w := g.gen.want[ex]; w != nil && w.Kind == "set" && w.Elem != nil && w.Elem.Kind != "any" {
			et = w.Elem
		}
	}
	single := len(ex.Args) == 1 && g.covDeref(g.typeOf(ex.Args[0])).Kind == "list"
	if et == nil && len(ex.Args) > 0 {
		at := g.covDeref(g.typeOf(ex.Args[0]))
		if single {
			et = at.Elem
		} else {
			et = at
		}
	}
	if et == nil && len(ex.Args) == 0 {
		et = g.covInferSetElemFor(ex)
	}
	if et == nil {
		g.fail(span, "cannot determine the element type of set() in --opt (annotate it, e.g. `let s: set<string> = set()`)")
	}
	name := g.covSetType(et, span)
	if single {
		lt := g.typeOf(ex.Args[0])
		lc := g.covDerefCode(g.genExpr(ex.Args[0]), lt)
		vc := g.cType(listOf(et), span)
		if g.cType(g.covDeref(lt), span) != vc {
			g.fail(span, "set(): list element type does not match set<%s>", et)
		}
		return fmt.Sprintf("%s_from_list(%s)", name, lc), true
	}
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s* %s = %s_new();", name, tmp, name))
	for _, a := range ex.Args {
		g.emit(fmt.Sprintf("    %s_add(%s, %s);", name, tmp, g.genExprAs(a, et, span)))
	}
	return tmp, true
}

func (g *optCodegen) covSetHas(setC string, st *VType, item Expr, span Span) string {
	name := g.covSetType(st.Elem, span)
	return fmt.Sprintf("%s_has(%s, %s)", name, setC, g.genExprAs(item, st.Elem, span))
}

// covSetMethod compiles the set methods of the interpreter.
func (g *optCodegen) covSetMethod(fe *FieldExpr, ex *CallExpr, st *VType, recv func() string, span Span) (string, bool) {
	if ve, ok := fe.Obj.(*VarExpr); ok && !g.opts.Freestanding {
		if v := g.lookupVar(ve.Name); v != nil && v.boxed {
			g.emit(fmt.Sprintf("    vrt_check_alive(%s, %s);", v.cName, cQuote(ex.GetSpan().String())))
		}
	}
	name := g.covSetType(st.Elem, span)
	arg := func(i int) string { return g.genExprAs(ex.Args[i], st.Elem, span) }
	other := func() string {
		at := g.typeOf(ex.Args[0])
		return g.covDerefCode(g.genExpr(ex.Args[0]), at)
	}
	n := len(ex.Args)
	switch fe.Name {
	case "add":
		if n == 1 {
			// the interpreter's add returns the set itself
			rc := recv()
			if !optPure(fe.Obj) {
				rc = g.covTmp(st, rc, span)
			}
			g.emit(fmt.Sprintf("    %s_add(%s, %s);", name, rc, arg(0)))
			return rc, true
		}
	case "remove", "discard", "delete":
		if n == 1 {
			return fmt.Sprintf("%s_remove(%s, %s)", name, recv(), arg(0)), true
		}
	case "has", "contains":
		if n == 1 {
			return fmt.Sprintf("%s_has(%s, %s)", name, recv(), arg(0)), true
		}
	case "len":
		if n == 0 {
			return fmt.Sprintf("%s_len(%s)", name, recv()), true
		}
	case "is_empty":
		if n == 0 {
			return fmt.Sprintf("(%s_len(%s) == 0)", name, recv()), true
		}
	case "clear":
		if n == 0 {
			rc := recv()
			if !optPure(fe.Obj) {
				rc = g.covTmp(st, rc, span)
			}
			g.emit(fmt.Sprintf("    %s_clear(%s);", name, rc))
			return rc, true
		}
	case "to_list":
		if n == 0 {
			return fmt.Sprintf("%s_to_list(%s)", name, recv()), true
		}
	case "union", "intersect", "difference":
		if n == 1 {
			r := g.covTmp(st, recv(), span)
			return fmt.Sprintf("%s_%s(%s, %s)", name, fe.Name, r, other()), true
		}
	case "copy":
		if n == 0 {
			return fmt.Sprintf("%s_copy(%s)", name, recv()), true
		}
	}
	return "", false
}

// covSetZero is the zero value of a set: a fresh empty set.
func (g *optCodegen) covSetZero(t *VType, span Span) string {
	return strings.TrimSuffix(g.covSetCType(t, span), "*") + "_new()"
}
