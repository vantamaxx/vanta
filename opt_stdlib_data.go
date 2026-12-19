// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// --opt code generation for the data stdlib modules: json, strings, datetime,
// url and crypto (plus the `args` builtin).
//
// JSON values. The checker types json.parse / url.parse / url.decode_query
// results as `any` (or map<string, any>), whose shape is only known at run
// time. --opt therefore gives them an internal static type, Kind "json",
// compiled to the C tagged union VJson (null / bool / int / float / string /
// list / map with sorted keys). Every operation the interpreter performs on an
// untyped value is available on a VJson with the interpreter's exact rules and
// error messages: indexing, printing / str() / interpolation, len, type(),
// int() / float(), truthiness, `!` and unary minus, arithmetic, comparisons,
// ==, `in`, `??`, for-in, and the map / list methods len, keys, values, get,
// has, contains and join. Non-empty list and map literals whose elements have
// different types (list<any> / map<string, any> to the checker) become json
// values too, so `json.stringify({"ok": true, "items": [1, 2]})` compiles.
// A json value flows into statically typed code through an annotation, a typed
// parameter or a typed return: that boundary decodes it with a checked
// conversion (int, float, bool, string, option<T>, list<T>, map<string, T>),
// raising a catchable "expected int value, got string" error on mismatch.
// json.stringify on a statically typed value uses a generated per-type encoder.
//
// Datetimes are the C struct VDateTime (instant + location); see
// opt_rt_datetime.go. All runtime C lives in the opt_rt_*.go files and is only
// emitted when one of these modules (or `args`) is used.

var tJSON = &VType{Kind: "json"}

type optDataState struct {
	rt  map[string]bool   // runtime sections in use
	enc map[string]string // C type -> generated static->VJson encoder
	dec map[string]string // C type -> generated VJson->static decoder
}

func (g *optCodegen) dataInit() *optDataState {
	if g.data == nil {
		g.data = &optDataState{rt: map[string]bool{}, enc: map[string]string{}, dec: map[string]string{}}
	}
	return g.data
}

var optDataModules = map[string]bool{"json": true, "strings": true, "datetime": true, "url": true, "crypto": true, "encoding": true}

// optDataImport registers `import "json"` (etc.); false for other modules.
func (g *optCodegen) optDataImport(alias, path string, span Span) bool {
	if !optDataModules[path] {
		return false
	}
	if g.opts.Freestanding {
		g.fail(span, "module %q is not supported in --freestanding mode", path)
	}
	d := g.dataInit()
	d.rt[path] = true
	if path == "strings" {
		g.usesUnicodeCase = true
	}
	g.defineVar(alias, &optVar{cName: alias, isMod: path})
	return true
}

// dataMod returns the data module a call target like json.parse refers to.
func (g *optCodegen) dataMod(fn Expr) (mod, name string) {
	fe, ok := fn.(*FieldExpr)
	if !ok {
		return "", ""
	}
	ve, ok := fe.Obj.(*VarExpr)
	if !ok {
		return "", ""
	}
	if v := g.lookupVar(ve.Name); v != nil && optDataModules[v.isMod] {
		return v.isMod, fe.Name
	}
	return "", ""
}

func (g *optCodegen) isJSON(e Expr) bool {
	t := g.typeOf(e)
	return t != nil && t.Kind == "json"
}

func optTypeHasAny(t *VType) bool {
	if t == nil || t.Kind == "any" {
		return true
	}
	switch t.Kind {
	case "list":
		return optTypeHasAny(t.Elem)
	case "map":
		return optTypeHasAny(t.Key) || optTypeHasAny(t.Val)
	}
	return false
}

// optDataTypeOf overrides the static type of json-producing expressions.
func (g *optCodegen) optDataTypeOf(e Expr) *VType {
	// os.stat produces a VJson map in --opt (like url.parse), even though
	// os is not a data module; check before the g.data == nil bail-out.
	if ce, ok := e.(*CallExpr); ok {
		if fe, ok := ce.Fn.(*FieldExpr); ok && fe.Name == "stat" {
			if ve, ok := fe.Obj.(*VarExpr); ok {
				if v := g.lookupVar(ve.Name); v != nil && v.isMod == "os" {
					g.dataInit()
					return tJSON
				}
			}
		}
	}
	// A heterogeneous list/map literal is a json value even before the
	// data runtime is initialized (its type must not depend on whether
	// some earlier expression happened to initialize it).
	if g.data == nil {
		return nil
	}
	switch ex := e.(type) {
	case *VarExpr:
		if v := g.lookupVar(ex.Name); v != nil && v.typ != nil && v.typ.Kind == "json" {
			return tJSON
		}
	case *CallExpr:
		if mod, name := g.dataMod(ex.Fn); mod != "" {
			if (mod == "json" && name == "parse") || (mod == "url" && (name == "parse" || name == "decode_query")) {
				return tJSON
			}
			return nil
		}
		if fe, ok := ex.Fn.(*FieldExpr); ok && g.isJSON(fe.Obj) {
			switch fe.Name {
			case "len":
				return tInt
			case "keys":
				return listOf(tString)
			case "values":
				return tJSON
			case "get":
				return optionOf(tJSON)
			case "has", "contains":
				return tBool
			case "join":
				return tString
			}
		}
	case *IndexExpr:
		if g.isJSON(ex.Obj) {
			return tJSON
		}
	case *BinaryExpr:
		switch ex.Op {
		case "==", "!=", "<", "<=", ">", ">=", "in", "&&", "||":
			return nil
		case "??":
			if g.isJSON(ex.Left) {
				return tJSON
			}
		default:
			if g.isJSON(ex.Left) || g.isJSON(ex.Right) {
				return tJSON
			}
		}
	case *UnaryExpr:
		if ex.Op == "-" && g.isJSON(ex.Expr) {
			return tJSON
		}
	case *ListLit:
		if g.dataDynLit(e) {
			return tJSON
		}
	case *DictLit:
		if g.dataDynLit(e) {
			return tJSON
		}
	}
	return nil
}

// dataDynLit reports whether a non-empty list / map literal is heterogeneous
// (list<any> / map<string, any> to the checker) or holds json values, and is
// therefore built as a dynamic json value.
func (g *optCodegen) dataDynLit(e Expr) bool {
	switch ex := e.(type) {
	case *ListLit:
		if len(ex.Elems) == 0 {
			return false
		}
		// A homogeneous bigint/decimal literal is a typed list in --opt
		// even when the checker records list<any> for it (for example in
		// contexts where its element type was widened); it must not
		// become a dynamic json list (opt_bigint.go).
		if et := g.covDeref(g.typeOf(ex.Elems[0])); et != nil && optIsBigDecKind(et.Kind) {
			homogeneous := true
			for _, el := range ex.Elems[1:] {
				et2 := g.covDeref(g.typeOf(el))
				if et2 == nil || !optConvOK(et2, et) {
					homogeneous = false
					break
				}
			}
			if homogeneous {
				return false
			}
		}
		if optTypeHasAny(g.types[e]) {
			return true
		}
		// [none] is list<none> to the checker, which has no C form; as a
		// json value its elements are nulls (printed "none").
		if t := g.types[e]; t != nil && t.Kind == "list" && t.Elem != nil && t.Elem.Kind == "none" {
			return true
		}
		for _, el := range ex.Elems {
			if g.isJSON(el) {
				return true
			}
		}
	case *DictLit:
		if len(ex.Keys) == 0 {
			return false
		}
		for _, k := range ex.Keys {
			if kt := g.typeOf(k); kt.Kind != "string" {
				return false
			}
		}
		if len(ex.Values) > 0 {
			if et := g.covDeref(g.typeOf(ex.Values[0])); et != nil && optIsBigDecKind(et.Kind) {
				homogeneous := true
				for _, v := range ex.Values[1:] {
					et2 := g.covDeref(g.typeOf(v))
					if et2 == nil || !optConvOK(et2, et) {
						homogeneous = false
						break
					}
				}
				if homogeneous {
					return false
				}
			}
		}
		if optTypeHasAny(g.types[e]) {
			return true
		}
		if t := g.types[e]; t != nil && t.Kind == "map" && t.Val != nil && t.Val.Kind == "none" {
			return true
		}
		for _, v := range ex.Values {
			if g.isJSON(v) {
				return true
			}
		}
	}
	return false
}

func (g *optCodegen) optDataCType(t *VType) string {
	switch t.Kind {
	case "json":
		return "VJson"
	case "datetime":
		return "VDateTime"
	}
	return ""
}

func (g *optCodegen) optDataZero(t *VType) string {
	switch t.Kind {
	case "json":
		return "vj_null()"
	case "datetime":
		return "(VDateTime){0}"
	}
	return ""
}

// optDataConvert handles conversions to and from json values.
func (g *optCodegen) optDataConvert(code string, from, to *VType, span Span) (string, bool) {
	if from.Kind == "json" {
		return g.jsonDecode(code, to, span), true
	}
	if from.Kind == "any" {
		switch to.Kind {
		case "struct", "enum":
			return g.jsonDecode(code, to, span), true
		}
	}
	if to.Kind == "json" || to.Kind == "any" {
		if g.opts.Freestanding {
			return "", false
		}
		g.dataInit()
		return g.jsonEncode(code, from, span), true
	}
	return "", false
}

// optTypeName is the interpreter's typeNameOf for a value of static type t.
func optTypeName(t *VType) string {
	switch t.Kind {
	case "struct", "enum":
		return t.Name
	case "rawbuf":
		return "bytes"
	case "ref":
		return "ref"
	case "generator", "arena", "tuple", "option", "result", "fn", "datetime", "array", "list", "map", "none":
		return t.Kind
	}
	return t.Kind
}

// dataRaise is a C expression of type ct that raises a runtime error.
func (g *optCodegen) dataRaise(msg, zero string) string {
	return fmt.Sprintf("(vrt_rt_error(%s), %s)", cQuote(msg), zero)
}

func (g *optCodegen) dataHelper(cache map[string]string, ct, prefix string) (string, bool) {
	if n, ok := cache[ct]; ok {
		return n, true
	}
	n := fmt.Sprintf("%s_%d", prefix, len(g.data.enc)+len(g.data.dec)+1)
	cache[ct] = n
	return n, false
}

// jsonEncode converts a static value to VJson exactly like jsonFromValue.
func (g *optCodegen) jsonEncode(code string, t *VType, span Span) string {
	switch t.Kind {
	case "json", "any":
		return code
	case "int":
		return "vj_int(" + code + ")"
	case "float":
		return "vj_float(" + code + ")"
	case "bool":
		return "vj_bool(" + code + ")"
	case "string":
		return "vj_str(" + code + ")"
	case "none", "void":
		return "vj_null()"
	case "ref":
		return g.jsonEncode("(*("+code+"))", t.Elem, span)
	}
	ct := g.cType(t, span)
	name, done := g.dataHelper(g.data.enc, ct, "vje")
	if done {
		return name + "(" + code + ")"
	}
	fmt.Fprintf(&g.fnDecls, "static VJson %s(%s v);\n", name, ct)
	var b strings.Builder
	fmt.Fprintf(&b, "static VJson %s(%s v) {\n", name, ct)
	cannot := func(what string) {
		fmt.Fprintf(&b, "    (void)v;\n    vrt_rt_error(%s);\n    return vj_null();\n", cQuote("json.stringify cannot encode "+what))
	}
	switch t.Kind {
	case "list":
		fmt.Fprintf(&b, "    VJArr* a = vj_arr_new(v.len);\n    for (int64_t i = 0; i < v.len; i++) vj_arr_push(a, %s);\n    return vj_list(a);\n", g.jsonEncode("v.data[i]", t.Elem, span))
	case "map":
		if t.Key == nil || t.Key.Kind != "string" {
			kn := "int"
			if t.Key != nil {
				kn = optTypeName(t.Key)
			}
			fmt.Fprintf(&b, "    if (v.len > 0) vrt_rt_error(%s);\n    return vj_map(vj_obj_new(0));\n", cQuote("json.stringify requires string map keys, got "+kn))
			break
		}
		fmt.Fprintf(&b, "    VJObj* o = vj_obj_new(v.len);\n    for (int64_t i = 0; i < v.cap; i++) if (v.states[i] == 1) vj_obj_put(o, v.keys[i], %s);\n    return vj_map(o);\n", g.jsonEncode("v.vals[i]", t.Val, span))
	case "struct":
		info := g.structInfos[t.Name]
		if info == nil {
			cannot(t.Name)
			break
		}
		fmt.Fprintf(&b, "    VJObj* o = vj_obj_new(%d);\n", len(info.FieldOrder))
		for _, f := range info.FieldOrder {
			fmt.Fprintf(&b, "    vj_obj_put(o, v_str_lit(%s, %dLL), %s);\n", cQuote(f), len(f), g.jsonEncode("v."+cIdent(f), info.Fields[f], span))
		}
		b.WriteString("    return vj_map(o);\n")
	case "option":
		fmt.Fprintf(&b, "    if (!v.some) return vj_null();\n    return %s;\n", g.jsonEncode("v.val", t.Elem, span))
	case "result":
		okT, errT := t.Elem, t.Val
		if okT == nil || okT.Kind == "any" {
			okT = tInt
		}
		if errT == nil || errT.Kind == "any" {
			errT = tString
		}
		fmt.Fprintf(&b, "    VJObj* o = vj_obj_new(1);\n    if (v.ok) vj_obj_put(o, v_str_lit(\"Ok\", 2), %s);\n    else vj_obj_put(o, v_str_lit(\"Err\", 3), %s);\n    return vj_map(o);\n",
			g.jsonEncode("v.ok_val", okT, span), g.jsonEncode("v.err_val", errT, span))
	default:
		cannot(optTypeName(t))
	}
	b.WriteString("}\n")
	g.copyDefs.WriteString(b.String())
	return name + "(" + code + ")"
}

// jsonDecode converts a VJson to static type t (checked).
func (g *optCodegen) jsonDecode(code string, t *VType, span Span) string {
	switch t.Kind {
	case "json", "any":
		return code
	case "int":
		return "vj_as_int(" + code + ")"
	case "float":
		return "vj_as_float(" + code + ")"
	case "bool":
		return "vj_as_bool(" + code + ")"
	case "string":
		return "vj_as_str(" + code + ")"
	case "list", "map", "option":
	default:
		g.fail(span, "a dynamic json value cannot be converted to %s in --opt (convert it to int, float, bool, string, option, list or map<string, T>, or use --native)", t)
	}
	ct := g.cType(t, span)
	name, done := g.dataHelper(g.data.dec, ct, "vjd")
	if done {
		return name + "(" + code + ")"
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(VJson v);\n", ct, name)
	var b strings.Builder
	fmt.Fprintf(&b, "static %s %s(VJson v) {\n", ct, name)
	switch t.Kind {
	case "list":
		el := g.jsonDecode("a->data[i]", t.Elem, span)
		if t.Elem.Kind == "bool" {
			el = "(uint8_t)(" + el + ")"
		}
		fmt.Fprintf(&b, "    VJArr* a = vj_as_list(v);\n    %s r = %s_new();\n    for (int64_t i = 0; i < a->len; i++) %s_push(&r, %s);\n    return r;\n", ct, ct, ct, el)
	case "map":
		if t.Key == nil || t.Key.Kind != "string" {
			g.fail(span, "a dynamic json value can only be converted to a map with string keys in --opt")
		}
		fmt.Fprintf(&b, "    VJObj* o = vj_as_map(v);\n    %s r = %s_new();\n    for (int64_t i = 0; i < o->len; i++) %s_set(&r, o->keys[i], %s);\n    return r;\n", ct, ct, ct, g.jsonDecode("o->vals[i]", t.Val, span))
	case "option":
		fmt.Fprintf(&b, "    if (v.tag == VJ_NULL) return (%s){.some = false};\n    return (%s){.some = true, .val = %s};\n", ct, ct, g.jsonDecode("v", t.Elem, span))
	}
	b.WriteString("}\n")
	g.copyDefs.WriteString(b.String())
	return name + "(" + code + ")"
}

// dataStrOf is the interpreter's vantaStr of a value of static type t.
func (g *optCodegen) dataStrOf(code string, t *VType, span Span) string {
	switch t.Kind {
	case "int":
		return "v_i64_str(" + code + ")"
	case "float":
		return "v_f64_str(" + code + ")"
	case "bool":
		return "v_bool_str(" + code + ")"
	case "string":
		return code
	case "json":
		return "v_json_to_str(" + code + ")"
	case "datetime":
		return "v_dt_str(" + code + ")"
	case "none":
		return `v_str_lit("none", 4)`
	case "list":
		if optJSONShaped(t) {
			return "v_json_to_str(" + g.jsonEncode(code, t, span) + ")"
		}
	case "map":
		if optJSONShaped(t) {
			return "v_json_to_str(" + g.jsonEncode(code, t, span) + ")"
		}
	}
	g.fail(span, "converting a %s to a string here is not supported in --opt", t)
	return ""
}

// optJSONShaped: lists / string-keyed maps of scalars print like json values.
func optJSONShaped(t *VType) bool {
	switch t.Kind {
	case "int", "float", "bool", "string", "json":
		return true
	case "list":
		return t.Elem != nil && optJSONShaped(t.Elem)
	case "map":
		return t.Key != nil && t.Key.Kind == "string" && t.Val != nil && optJSONShaped(t.Val)
	}
	return false
}

// ---- argument checks (needString / needInt / needNumFloat / bytesOf) ----

func (g *optCodegen) dataEvalDiscard(code string, e Expr) {
	if !optPure(e) {
		g.emit("    (void)(" + code + ");")
	}
}

func (g *optCodegen) argStr(e Expr, what string, strict bool) string {
	t := g.typeOf(e)
	code := g.genExpr(e)
	switch t.Kind {
	case "string":
		return code
	case "json":
		if strict {
			return fmt.Sprintf("vj_need_str(%s, %s)", code, cQuote(what))
		}
		return "vj_opt_str(" + code + ")"
	}
	g.dataEvalDiscard(code, e)
	if strict {
		return g.dataRaise(what+" must be a string, got "+optTypeName(t), `v_str_lit("", 0)`)
	}
	return `v_str_lit("", 0)`
}

func (g *optCodegen) argInt(e Expr, what string) string {
	t := g.typeOf(e)
	code := g.genExpr(e)
	switch t.Kind {
	case "int":
		return code
	case "json":
		return fmt.Sprintf("vj_need_int(%s, %s)", code, cQuote(what))
	}
	g.dataEvalDiscard(code, e)
	return g.dataRaise(what+" must be an int, got "+optTypeName(t), "0LL")
}

func (g *optCodegen) argNum(e Expr, what string) string {
	t := g.typeOf(e)
	code := g.genExpr(e)
	switch t.Kind {
	case "int":
		return "((double)(" + code + "))"
	case "float":
		return code
	case "json":
		return fmt.Sprintf("vj_need_num(%s, %s)", code, cQuote(what))
	}
	g.dataEvalDiscard(code, e)
	return g.dataRaise(what+" must be a number, got "+optTypeName(t), "0.0")
}

func (g *optCodegen) argBytes(e Expr) string {
	t := g.typeOf(e)
	code := g.genExpr(e)
	switch {
	case t.Kind == "string":
		return "v_bytes_str(" + code + ")"
	case t.Kind == "rawbuf":
		return "v_bytes_raw(" + code + ")"
	case t.Kind == "array" && t.Name == "u8":
		return "v_bytes_u8(" + code + ")"
	case t.Kind == "json":
		return "vj_need_bytes(" + code + ")"
	}
	g.dataEvalDiscard(code, e)
	return g.dataRaise("expected string or bytes, got "+optTypeName(t), "(VBytes){0}")
}

// dataArity emits the interpreter's needArgs error for a wrong argument count.
func (g *optCodegen) dataArity(ex *CallExpr, name string, n int, zero string) (string, bool) {
	if len(ex.Args) == n {
		return "", false
	}
	for _, a := range ex.Args {
		g.dataEvalDiscard(g.genExpr(a), a)
	}
	return g.dataRaise(fmt.Sprintf("%s expects %d argument(s), got %d", name, n, len(ex.Args)), zero), true
}

// optDataExpr generates the expressions this file owns.
func (g *optCodegen) optDataExpr(e Expr) (string, bool) {
	if ve, ok := e.(*VarExpr); ok && ve.Name == "args" && g.lookupVar("args") == nil {
		if g.opts.Freestanding {
			g.fail(ve.GetSpan(), "args is not supported in --freestanding mode")
		}
		g.dataInit().rt["args"] = true
		return "v_args_list()", true
	}
	if ce, ok := e.(*CallExpr); ok {
		if c, ok := g.dataStringMethod(ce); ok {
			return c, true
		}
	}
	if g.data == nil {
		// A heterogeneous list/map literal is a json value (its recorded
		// type is json) even when no data module has initialized the
		// runtime yet; initialize it here so the literal builds as a
		// json value instead of falling through to the core typed-vec
		// builder, whose VVec_T1 result mismatches the json type (e.g.
		// `print([1, "a"])` generated `VJson t = vec;`).
		switch e.(type) {
		case *ListLit, *DictLit:
			if g.dataDynLit(e) {
				g.dataInit()
			} else {
				return "", false
			}
		default:
			return "", false
		}
	}
	span := e.GetSpan()
	switch ex := e.(type) {
	case *ListLit:
		if !g.dataDynLit(e) {
			return "", false
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJArr* %s = vj_arr_new(%d);", tmp, len(ex.Elems)))
		for _, el := range ex.Elems {
			g.emit(fmt.Sprintf("    vj_arr_push(%s, %s);", tmp, g.jsonEncode(g.genExpr(el), g.typeOf(el), span)))
		}
		return "vj_list(" + tmp + ")", true
	case *DictLit:
		if !g.dataDynLit(e) {
			return "", false
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJObj* %s = vj_obj_new(%d);", tmp, len(ex.Keys)))
		for i := range ex.Keys {
			kc := g.genExpr(ex.Keys[i])
			kTmp := g.temp()
			g.emit(fmt.Sprintf("    VStr %s = %s;", kTmp, kc))
			g.emit(fmt.Sprintf("    vj_obj_put(%s, %s, %s);", tmp, kTmp, g.jsonEncode(g.genExpr(ex.Values[i]), g.typeOf(ex.Values[i]), span)))
		}
		return "vj_map(" + tmp + ")", true
	case *IndexExpr:
		if !g.isJSON(ex.Obj) {
			return "", false
		}
		oc := g.genExpr(ex.Obj)
		it := g.typeOf(ex.Index)
		ic := g.genExpr(ex.Index)
		switch it.Kind {
		case "string":
			return fmt.Sprintf("vj_index_s(%s, %s)", oc, ic), true
		case "int":
			return fmt.Sprintf("vj_index_i(%s, %s)", oc, ic), true
		}
		return fmt.Sprintf("vj_index(%s, %s)", oc, g.jsonEncode(ic, it, span)), true
	case *UnaryExpr:
		if ex.Op == "-" && g.isJSON(ex.Expr) {
			return "vj_neg(" + g.genExpr(ex.Expr) + ")", true
		}
	case *FieldExpr:
		if t := g.typeOf(ex.Obj); t.Kind == "datetime" {
			switch ex.Name {
			case "year", "month", "day", "hour", "minute", "second":
				return fmt.Sprintf("v_dt_%s(%s)", ex.Name, g.genExpr(ex.Obj)), true
			}
			g.fail(span, "datetime has no field %q", ex.Name)
		}
	case *BinaryExpr:
		return g.dataBinary(ex, span)
	case *CallExpr:
		return g.dataCall(ex, span)
	}
	return "", false
}

// dataStringMethod implements the string methods the core --opt codegen
// lacks (repeat, split, join, replace, trim_left / ltrim, trim_right / rtrim,
// chars) with the strings-module runtime, i.e. Go's strings semantics.
func (g *optCodegen) dataStringMethod(ex *CallExpr) (string, bool) {
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok {
		return "", false
	}
	switch fe.Name {
	case "repeat", "split", "join", "replace", "trim_left", "ltrim", "trim_right", "rtrim", "chars", "words":
	default:
		return "", false
	}
	if g.dataModOf(fe) || g.typeOf(fe.Obj).Kind != "string" {
		return "", false
	}
	if g.opts.Freestanding {
		g.fail(ex.GetSpan(), "string.%s is not supported in --freestanding mode", fe.Name)
	}
	g.dataInit().rt["strings"] = true
	g.usesUnicodeCase = true
	span := ex.GetSpan()
	empty := `v_str_lit("", 0)`
	recv := g.dataTmp("VStr", g.genExpr(fe.Obj))
	switch fe.Name {
	case "trim_left", "ltrim":
		return "v_strs_trim_left(" + recv + ")", true
	case "trim_right", "rtrim":
		return "v_strs_trim_right(" + recv + ")", true
	case "chars":
		return fmt.Sprintf("v_strs_split(%s, %s)", recv, empty), true
	case "words":
		if c, bad := g.dataArity(ex, "words", 0, "VVec_str_new()"); bad {
			return c, true
		}
		return "v_strs_words(" + recv + ")", true
	case "split":
		if c, bad := g.dataArity(ex, "split", 1, "VVec_str_new()"); bad {
			return c, true
		}
		return fmt.Sprintf("v_strs_split(%s, %s)", recv, g.argStr(ex.Args[0], "split separator", true)), true
	case "replace":
		if c, bad := g.dataArity(ex, "replace", 2, empty); bad {
			return c, true
		}
		o := g.dataTmp("VStr", g.argStr(ex.Args[0], "replace old", true))
		return fmt.Sprintf("v_strs_replace(%s, %s, %s)", recv, o, g.argStr(ex.Args[1], "replace new", true)), true
	case "repeat":
		if c, bad := g.dataArity(ex, "repeat", 1, empty); bad {
			return c, true
		}
		return fmt.Sprintf("v_strs_repeat(%s, %s)", recv, g.argInt(ex.Args[0], "repeat count")), true
	case "join":
		if c, bad := g.dataArity(ex, "join", 1, empty); bad {
			return c, true
		}
		parts := g.dataStrList(ex.Args[0], span)
		return fmt.Sprintf("v_vec_str_join(%s, %s)", parts, recv), true
	}
	return "", false
}

// dataModOf reports whether fe is a member of an imported data module.
func (g *optCodegen) dataModOf(fe *FieldExpr) bool {
	mod, _ := g.dataMod(fe)
	return mod != ""
}

// dataStrList evaluates a list argument of join() into a VVec_str of the
// elements' vantaStr forms (needList error otherwise).
func (g *optCodegen) dataStrList(e Expr, span Span) string {
	if ll, ok := e.(*ListLit); ok && len(ll.Elems) == 0 {
		return "VVec_str_new()"
	}
	lt := g.typeOf(e)
	lc := g.genExpr(e)
	switch lt.Kind {
	case "json":
		g.data.rt["json"] = true
		tmp := g.dataTmp("VJson", lc)
		return fmt.Sprintf("vj_str_list(%s)", tmp)
	case "list":
		tmp := g.dataTmp(g.cType(lt, span), lc)
		if lt.Elem.Kind == "string" {
			return tmp
		}
		parts, idx := g.temp(), g.temp()
		g.emit(fmt.Sprintf("    VVec_str %s = VVec_str_new(); for (int64_t %s = 0; %s < %s.len; %s++) VVec_str_push(&%s, %s);",
			parts, idx, idx, tmp, idx, parts, g.dataStrOf(fmt.Sprintf("%s.data[%s]", tmp, idx), lt.Elem, span)))
		return parts
	}
	g.dataEvalDiscard(lc, e)
	return g.dataRaise("join list must be a list, got "+optTypeName(lt), "VVec_str_new()")
}

func (g *optCodegen) dataBinary(ex *BinaryExpr, span Span) (string, bool) {
	lt, rt := g.typeOf(ex.Left), g.typeOf(ex.Right)
	if lt.Kind == "datetime" && rt.Kind == "datetime" && (ex.Op == "==" || ex.Op == "!=") {
		c := fmt.Sprintf("v_dt_eq(%s, %s)", g.genExpr(ex.Left), g.genExpr(ex.Right))
		if ex.Op == "!=" {
			c = "(!" + c + ")"
		}
		return c, true
	}
	lj, rj := lt.Kind == "json", rt.Kind == "json"
	if !lj && !rj {
		return "", false
	}
	switch ex.Op {
	case "&&", "||":
		return "", false
	case "??":
		if !lj {
			return "", false
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJson %s = %s;", tmp, g.genExpr(ex.Left)))
		res := g.temp()
		g.emit(fmt.Sprintf("    VJson %s = %s;", res, tmp))
		g.emit(fmt.Sprintf("    if (%s.tag == VJ_NULL) {", tmp))
		g.emit(fmt.Sprintf("    %s = %s;", res, g.jsonEncode(g.genExpr(ex.Right), rt, span)))
		g.emit("    }")
		return res, true
	}
	l := g.jsonEncode(g.genExpr(ex.Left), lt, span)
	if !optPure(ex.Left) && !optPure(ex.Right) {
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJson %s = %s;", tmp, l))
		l = tmp
	}
	r := g.jsonEncode(g.genExpr(ex.Right), rt, span)
	switch ex.Op {
	case "+", "-", "*", "/", "%":
		return fmt.Sprintf("vj_arith('%s', %s, %s)", ex.Op, l, r), true
	case "**":
		return fmt.Sprintf("vj_arith('^', %s, %s)", l, r), true
	case "==":
		return fmt.Sprintf("vj_eq(%s, %s)", l, r), true
	case "!=":
		return fmt.Sprintf("(!vj_eq(%s, %s))", l, r), true
	case "<", "<=", ">", ">=":
		return fmt.Sprintf("(vj_cmp(%s, %s) %s 0)", l, r, ex.Op), true
	case "in":
		return fmt.Sprintf("vj_has(%s, %s)", r, l), true
	}
	g.fail(span, "operator %q on a dynamic json value is not supported in --opt", ex.Op)
	return "", false
}

func (g *optCodegen) dataCall(ex *CallExpr, span Span) (string, bool) {
	if mod, name := g.dataMod(ex.Fn); mod != "" {
		return g.dataModCall(mod, name, ex, span), true
	}
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		ot := g.typeOf(fe.Obj)
		switch ot.Kind {
		case "datetime":
			return g.dataDatetimeMethod(fe, ex, span), true
		case "json":
			return g.dataJSONMethod(fe, ex, span), true
		}
		return "", false
	}
	ve, ok := ex.Fn.(*VarExpr)
	if !ok || len(ex.Args) != 1 || g.lookupVar(ve.Name) != nil {
		return "", false
	}
	at := g.typeOf(ex.Args[0])
	if at.Kind != "json" && at.Kind != "datetime" {
		return "", false
	}
	ac := g.genExpr(ex.Args[0])
	switch ve.Name {
	case "str", "__vanta_str":
		return g.dataStrOf(ac, at, span), true
	case "type":
		if at.Kind == "json" {
			return "v_json_type(" + ac + ")", true
		}
		g.dataEvalDiscard(ac, ex.Args[0])
		return `v_str_lit("datetime", 8)`, true
	case "len":
		if at.Kind == "json" {
			return "vj_len(" + ac + ")", true
		}
		return g.dataRaise("len expects string, list, map, set, or array, got datetime", "0LL"), true
	case "int":
		if at.Kind == "json" {
			return "vj_to_int(" + ac + ")", true
		}
		return g.dataRaise("cannot convert datetime to int", "0LL"), true
	case "float":
		if at.Kind == "json" {
			return "vj_to_float(" + ac + ")", true
		}
		return g.dataRaise("cannot convert datetime to float", "0.0"), true
	}
	return "", false
}

func (g *optCodegen) dataJSONMethod(fe *FieldExpr, ex *CallExpr, span Span) string {
	oc := g.genExpr(fe.Obj)
	switch fe.Name {
	case "len":
		return "vj_len(" + oc + ")"
	case "keys":
		return "vj_keys(" + oc + ")"
	case "values":
		return "vj_values(" + oc + ")"
	case "get", "has", "contains":
		if len(ex.Args) != 1 {
			break
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJson %s = %s;", tmp, oc))
		kc := g.jsonEncode(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), span)
		switch fe.Name {
		case "has":
			return fmt.Sprintf("vj_m_has(%s, %s)", tmp, kc)
		case "contains":
			return fmt.Sprintf("vj_has(%s, %s)", tmp, kc)
		}
		optC := g.cType(optionOf(tJSON), span)
		res, found := g.temp(), g.temp()
		g.emit(fmt.Sprintf("    bool %s = false; VJson %s = vj_m_get(%s, %s, &%s);", found, res, tmp, kc, found))
		return fmt.Sprintf("(%s){.some = %s, .val = %s}", optC, found, res)
	case "join":
		if len(ex.Args) != 1 {
			break
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    VJson %s = %s;", tmp, oc))
		return fmt.Sprintf("v_vec_str_join(vj_str_list(%s), %s)", tmp, g.argStr(ex.Args[0], "join separator", true))
	}
	g.fail(span, "method .%s on a dynamic json value is not supported in --opt (convert it to a typed value first, e.g. `let s: string = v`)", fe.Name)
	return ""
}

func (g *optCodegen) dataDatetimeMethod(fe *FieldExpr, ex *CallExpr, span Span) string {
	tmp := g.temp()
	g.emit(fmt.Sprintf("    VDateTime %s = %s;", tmp, g.genExpr(fe.Obj)))
	switch fe.Name {
	case "format":
		if c, bad := g.dataArity(ex, "format", 1, `v_str_lit("", 0)`); bad {
			return c
		}
		return fmt.Sprintf("v_dt_format(%s, %s)", tmp, g.argStr(ex.Args[0], "datetime.format argument", true))
	case "timestamp":
		return fmt.Sprintf("v_dt_timestamp(%s)", tmp)
	case "weekday":
		return fmt.Sprintf("v_dt_weekday(%s)", tmp)
	case "add_seconds":
		if c, bad := g.dataArity(ex, "add_seconds", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_seconds(%s, %s)", tmp, g.argNum(ex.Args[0], "add_seconds argument"))
	case "add_days":
		if c, bad := g.dataArity(ex, "add_days", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_days(%s, %s)", tmp, g.argInt(ex.Args[0], "add_days argument"))
	case "add_minutes":
		if c, bad := g.dataArity(ex, "add_minutes", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_minutes(%s, %s)", tmp, g.argNum(ex.Args[0], "add_minutes argument"))
	case "add_hours":
		if c, bad := g.dataArity(ex, "add_hours", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_hours(%s, %s)", tmp, g.argNum(ex.Args[0], "add_hours argument"))
	case "sub_seconds":
		if c, bad := g.dataArity(ex, "sub_seconds", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_seconds(%s, -(%s))", tmp, g.argNum(ex.Args[0], "sub_seconds argument"))
	case "sub_minutes":
		if c, bad := g.dataArity(ex, "sub_minutes", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_minutes(%s, -(%s))", tmp, g.argNum(ex.Args[0], "sub_minutes argument"))
	case "sub_hours":
		if c, bad := g.dataArity(ex, "sub_hours", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_hours(%s, -(%s))", tmp, g.argNum(ex.Args[0], "sub_hours argument"))
	case "sub_days":
		if c, bad := g.dataArity(ex, "sub_days", 1, tmp); bad {
			return c
		}
		return fmt.Sprintf("v_dt_add_days(%s, -(%s))", tmp, g.argInt(ex.Args[0], "sub_days argument"))
	case "diff_seconds":
		if c, bad := g.dataArity(ex, "diff_seconds", 1, "0.0"); bad {
			return c
		}
		if ot := g.typeOf(ex.Args[0]); ot.Kind != "datetime" {
			g.dataEvalDiscard(g.genExpr(ex.Args[0]), ex.Args[0])
			return g.dataRaise("diff_seconds argument must be a datetime, got "+optTypeName(ot), "0.0")
		}
		other := g.dataTmp("VDateTime", g.genExpr(ex.Args[0]))
		return fmt.Sprintf("v_dt_diff_seconds(%s, %s)", tmp, other)
	case "format_rfc3339":
		return fmt.Sprintf("v_dt_format_rfc3339(%s)", tmp)
	}
	g.fail(span, "datetime has no method %q", fe.Name)
	return ""
}

func (g *optCodegen) dataModCall(mod, name string, ex *CallExpr, span Span) string {
	g.data.rt[mod] = true
	empty := `v_str_lit("", 0)`
	switch mod {
	case "json":
		switch name {
		case "parse":
			if c, bad := g.dataArity(ex, "parse", 1, "vj_null()"); bad {
				return c
			}
			return "v_json_parse(" + g.argStr(ex.Args[0], "json.parse argument", true) + ")"
		case "stringify":
			if c, bad := g.dataArity(ex, "stringify", 1, empty); bad {
				return c
			}
			a := ex.Args[0]
			return "v_json_stringify(" + g.jsonEncode(g.genExpr(a), g.typeOf(a), span) + ")"
		}
	case "strings":
		s1 := map[string]string{"upper": "v_strs_upper", "lower": "v_strs_lower", "trim": "vgo_trim_space",
			"trim_left": "v_strs_trim_left", "trim_right": "v_strs_trim_right", "reverse": "v_strs_reverse"}
		if fn, ok := s1[name]; ok {
			if c, bad := g.dataArity(ex, name, 1, empty); bad {
				return c
			}
			return fn + "(" + g.argStr(ex.Args[0], name+" argument", true) + ")"
		}
		switch name {
		case "len":
			if c, bad := g.dataArity(ex, "len", 1, "0LL"); bad {
				return c
			}
			return "vgo_rune_count(" + g.argStr(ex.Args[0], "len string", true) + ")"
		case "split":
			if c, bad := g.dataArity(ex, "split", 2, "VVec_str_new()"); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "split string", true))
			return fmt.Sprintf("v_strs_split(%s, %s)", s, g.argStr(ex.Args[1], "split separator", true))
		case "join":
			if c, bad := g.dataArity(ex, "join", 2, empty); bad {
				return c
			}
			return g.dataStringsJoin(ex, span)
		case "contains", "starts_with", "ends_with":
			if c, bad := g.dataArity(ex, name, 2, "false"); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "", false))
			sub := g.argStr(ex.Args[1], "", false)
			fn := map[string]string{"contains": "v_str_contains", "starts_with": "v_str_starts_with", "ends_with": "v_str_ends_with"}[name]
			return fmt.Sprintf("%s(%s, %s)", fn, s, sub)
		case "find", "rfind", "count":
			if c, bad := g.dataArity(ex, name, 2, "0LL"); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "", false))
			sub := g.argStr(ex.Args[1], "", false)
			fn := map[string]string{"find": "v_str_find", "rfind": "v_str_rfind", "count": "v_str_count"}[name]
			return fmt.Sprintf("%s(%s, %s)", fn, s, sub)
		case "replace":
			if c, bad := g.dataArity(ex, "replace", 3, empty); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "", false))
			o := g.dataTmp("VStr", g.argStr(ex.Args[1], "", false))
			return fmt.Sprintf("v_strs_replace(%s, %s, %s)", s, o, g.argStr(ex.Args[2], "", false))
		case "repeat":
			if c, bad := g.dataArity(ex, "repeat", 2, empty); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "", false))
			return fmt.Sprintf("v_strs_repeat(%s, %s)", s, g.argInt(ex.Args[1], "repeat count"))
		}
	case "crypto":
		switch name {
		case "sha256_hex", "sha1_hex", "md5_hex", "sha512_hex":
			if c, bad := g.dataArity(ex, name, 1, empty); bad {
				return c
			}
			return fmt.Sprintf("v_crypto_%s(%s)", name, g.argBytes(ex.Args[0]))
		case "sha256", "sha512":
			if c, bad := g.dataArity(ex, name, 1, "v_raw_alloc(0)"); bad {
				return c
			}
			return fmt.Sprintf("v_crypto_%s_raw(%s)", name, g.argBytes(ex.Args[0]))
		case "hmac_sha256_hex":
			if c, bad := g.dataArity(ex, name, 2, empty); bad {
				return c
			}
			k := g.dataTmp("VBytes", g.argBytes(ex.Args[0]))
			return fmt.Sprintf("v_crypto_hmac_sha256_hex(%s, %s)", k, g.argBytes(ex.Args[1]))
		case "pbkdf2":
			if c, bad := g.dataArity(ex, name, 4, "v_raw_alloc(0)"); bad {
				return c
			}
			pw := g.dataTmp("VBytes", g.argBytes(ex.Args[0]))
			salt := g.dataTmp("VBytes", g.argBytes(ex.Args[1]))
			it := g.dataTmp("int64_t", g.argInt(ex.Args[2], "pbkdf2 iterations"))
			return fmt.Sprintf("v_crypto_pbkdf2(%s, %s, %s, %s)", pw, salt, it, g.argInt(ex.Args[3], "pbkdf2 keylen"))
		case "random_bytes":
			if c, bad := g.dataArity(ex, name, 1, "v_raw_alloc(0)"); bad {
				return c
			}
			return fmt.Sprintf("v_crypto_random_bytes(%s)", g.argInt(ex.Args[0], "random_bytes size"))
		}
	case "encoding":
		switch name {
		case "base64_encode", "base64_url_encode", "hex_encode":
			if c, bad := g.dataArity(ex, name, 1, empty); bad {
				return c
			}
			return fmt.Sprintf("v_enc_%s(%s)", name, g.argBytes(ex.Args[0]))
		case "base64_decode", "base64_url_decode", "hex_decode":
			if c, bad := g.dataArity(ex, name, 1, "v_raw_alloc(0)"); bad {
				return c
			}
			return fmt.Sprintf("v_enc_%s(%s)", name, g.argStr(ex.Args[0], name+" argument", true))
		}
	case "url":
		g.data.rt["json"] = true
		switch name {
		case "parse":
			if c, bad := g.dataArity(ex, "parse", 1, "vj_null()"); bad {
				return c
			}
			return "v_url_parse(" + g.argStr(ex.Args[0], "url.parse argument", true) + ")"
		case "decode_query":
			if c, bad := g.dataArity(ex, "decode_query", 1, "vj_null()"); bad {
				return c
			}
			return "v_url_decode_query(" + g.argStr(ex.Args[0], "decode_query argument", true) + ")"
		case "encode_query":
			if c, bad := g.dataArity(ex, "encode_query", 1, empty); bad {
				return c
			}
			return g.dataEncodeQuery(ex.Args[0], span)
		}
	case "datetime":
		switch name {
		case "now":
			for _, a := range ex.Args {
				g.dataEvalDiscard(g.genExpr(a), a)
			}
			return "v_dt_now()"
		case "from_timestamp":
			if c, bad := g.dataArity(ex, "from_timestamp", 1, "(VDateTime){0}"); bad {
				return c
			}
			return "v_dt_from_timestamp(" + g.argNum(ex.Args[0], "from_timestamp argument") + ")"
		case "parse":
			if c, bad := g.dataArity(ex, "parse", 2, "(VDateTime){0}"); bad {
				return c
			}
			s := g.dataTmp("VStr", g.argStr(ex.Args[0], "datetime.parse input", true))
			return fmt.Sprintf("v_dt_parse(%s, %s)", s, g.argStr(ex.Args[1], "datetime.parse format", true))
		case "parse_rfc3339":
			if c, bad := g.dataArity(ex, "parse_rfc3339", 1, "(VDateTime){0}"); bad {
				return c
			}
			return "v_dt_parse_rfc3339(" + g.argStr(ex.Args[0], "datetime.parse_rfc3339 input", true) + ")"
		}
	}
	g.fail(span, "module %s has no member %q", mod, name)
	return ""
}

// dataTmp pins an argument into a temporary so later arguments are evaluated
// (and checked) after it, in source order.
func (g *optCodegen) dataTmp(ct, code string) string {
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", ct, tmp, code))
	return tmp
}

func (g *optCodegen) dataStringsJoin(ex *CallExpr, span Span) string {
	parts := g.dataStrList(ex.Args[0], span)
	return fmt.Sprintf("v_vec_str_join(%s, %s)", parts, g.argStr(ex.Args[1], "join separator", true))
}

func (g *optCodegen) dataEncodeQuery(arg Expr, span Span) string {
	t := g.typeOf(arg)
	code := g.genExpr(arg)
	if t.Kind == "ref" {
		code, t = "(*("+code+"))", t.Elem
	}
	switch t.Kind {
	case "json":
		return "vj_url_encode(" + code + ")"
	case "map":
		if t.Key == nil || t.Key.Kind != "string" {
			tmp := g.dataTmp(g.cType(t, span), code)
			return fmt.Sprintf("(%s.len > 0 ? %s : v_str_lit(\"\", 0))", tmp, g.dataRaise("encode_query: keys must be strings", `v_str_lit("", 0)`))
		}
		mc := g.cType(t, span)
		m, kv, j, i := g.temp(), g.temp(), g.temp(), g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s; VStr* %s = (VStr*)malloc((size_t)(%s.len > 0 ? %s.len : 1) * 2 * sizeof(VStr)); int64_t %s = 0;", mc, m, code, kv, m, m, j))
		g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.cap; %s++) if (%s.states[%s] == 1) { %s[2 * %s] = %s.keys[%s]; %s[2 * %s + 1] = %s; %s++; }",
			i, i, m, i, m, i, kv, j, m, i, kv, j, g.dataStrOf(fmt.Sprintf("%s.vals[%s]", m, i), t.Val, span), j))
		res := g.temp()
		g.emit(fmt.Sprintf("    VStr %s = v_url_encode(%s, %s); free(%s);", res, j, kv, kv))
		return res
	}
	g.dataEvalDiscard(code, arg)
	return g.dataRaise("encode_query argument must be a map, got "+optTypeName(t), `v_str_lit("", 0)`)
}

// optDataCond: truthiness of a json value.
func (g *optCodegen) optDataCond(e Expr) (string, bool) {
	if g.data == nil || !g.isJSON(e) {
		return "", false
	}
	return "vj_truthy(" + g.genExpr(e) + ")", true
}

// optDataPrint prints json / datetime values (also nested in containers).
func (g *optCodegen) optDataPrint(w *strings.Builder, code string, t *VType, quoted bool) bool {
	switch t.Kind {
	case "json":
		fmt.Fprintf(w, "    v_print_json(%s, %v);\n", code, quoted)
		return true
	case "datetime":
		fmt.Fprintf(w, "    v_print_dt(%s);\n", code)
		return true
	}
	return false
}

// optDataFor: `for x in v` over a json list (elements), map (sorted keys) or
// string (characters); the loop variable is a json value.
func (g *optCodegen) optDataFor(d *ForStmt) bool {
	if !g.isJSON(d.Iter) {
		return false
	}
	if g.data == nil {
		// A heterogeneous literal iterates as json even when nothing
		// else initialized the data runtime (see optDataExpr).
		g.dataInit()
	}
	it, idx := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    { VJArr* %s = vj_iter(%s);", it, g.genExpr(d.Iter)))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s->len; %s++) {", idx, idx, it, idx))
	g.genLoopBody(d.Body, func() {
		if d.Var == "_" {
			return
		}
		cn := cIdent(d.Var)
		if g.boxLocals[d.Var] {
			g.emit(fmt.Sprintf("        VJson* %s = (VJson*)malloc(sizeof(VJson)); *%s = %s->data[%s];", cn, cn, it, idx))
			g.defineVar(d.Var, &optVar{cName: cn, typ: tJSON, boxed: true})
			return
		}
		g.emit(fmt.Sprintf("        VJson %s = %s->data[%s];", cn, it, idx))
		g.defineVar(d.Var, &optVar{cName: cn, typ: tJSON})
	})
	g.emit("    } }")
	return true
}

var (
	optJSONv2Once sync.Once
	optJSONv2     int
)

// optGoJSONv2 reports (1/0) whether this binary's encoding/json is the
// jsontext-backed implementation (GOEXPERIMENT=jsonv2, the Go 1.27 default),
// whose syntax-error wording differs from the classic scanner. json.parse in
// --opt reproduces whichever one the interpreter in this binary uses.
func optGoJSONv2() int {
	optJSONv2Once.Do(func() {
		var v interface{}
		if err := json.Unmarshal([]byte(`"\x"`), &v); err != nil && strings.Contains(err.Error(), "escape sequence") {
			optJSONv2 = 1
		}
	})
	return optJSONv2
}

// optDataRuntime returns the C runtime sections the program uses.
func (g *optCodegen) optDataRuntime() string {
	if g.data == nil {
		return ""
	}
	rt := g.data.rt
	var b strings.Builder
	b.WriteString(optRTDataCommon)
	b.WriteString(optRTDataQuote())
	b.WriteString(optRTDataSpace())
	b.WriteString(optRTDataTrim)
	fmt.Fprintf(&b, "#define VJ_JSONV2 %d\n", optGoJSONv2())
	b.WriteString(optRTJSON)
	b.WriteString(optRTDataGlue)
	if rt["strings"] {
		b.WriteString(optRTStrings)
	}
	if rt["datetime"] {
		b.WriteString(optRTDatetime)
	}
	if rt["url"] {
		b.WriteString(optRTURL())
		b.WriteString(optRTURLGlue)
	}
	if rt["crypto"] || rt["encoding"] {
		// The encoding runtime builds on VBytes / v_crypto_hex, so the
		// crypto section is emitted for encoding-only programs too.
		b.WriteString(optRTCrypto)
		b.WriteString(optRTCryptoGlue)
	}
	if rt["encoding"] {
		b.WriteString(optRTEncoding)
	}
	if rt["args"] {
		b.WriteString(optRTArgs)
	}
	return b.String()
}

const optRTDataGlue = `
// ---- argument checks / json helpers (opt_stdlib_data.go) ----
__attribute__((noinline, cold, noreturn))
static void vd_need_fail(const char* what, const char* want, VJson v) {
    VSb m = {0};
    vsb_cstr(&m, what);
    vsb_cstr(&m, want);
    vsb_cstr(&m, vj_type_name(v));
    vsb_raise(&m);
}
static inline VStr vj_need_str(VJson v, const char* what) {
    if (v.tag != VJ_STR) vd_need_fail(what, " must be a string, got ", v);
    return v.u.s;
}
static inline VStr vj_opt_str(VJson v) { return v.tag == VJ_STR ? v.u.s : v_str_lit("", 0); }
static inline int64_t vj_need_int(VJson v, const char* what) {
    if (v.tag == VJ_INT) return v.u.i;
    vd_need_fail(what, " must be an int, got ", v);
}
static inline double vj_need_num(VJson v, const char* what) {
    if (v.tag == VJ_INT) return (double)v.u.i;
    if (v.tag == VJ_FLOAT) return v.u.f;
    vd_need_fail(what, " must be a number, got ", v);
}
static VJson vj_values(VJson o) {
    if (o.tag != VJ_MAP) vj_fail1("values() requires a map, got ", o, "");
    VJArr* a = vj_arr_new(o.u.o->len);
    for (int64_t i = 0; i < o.u.o->len; i++) vj_arr_push(a, o.u.o->vals[i]);
    return vj_list(a);
}
// dict.get / dict.has: unhashable keys -> error / false; non-string keys are absent.
static VJson vj_m_get(VJson o, VJson k, bool* found) {
    *found = false;
    if (o.tag != VJ_MAP) vj_fail1("get() requires a map, got ", o, "");
    if (k.tag == VJ_LIST || k.tag == VJ_MAP || k.tag == VJ_NULL) vj_fail1("unhashable key type ", k, "");
    if (k.tag != VJ_STR) return vj_null();
    int64_t at = vj_obj_search(o.u.o, k.u.s);
    if (at < 0) return vj_null();
    *found = true;
    return o.u.o->vals[at];
}
static bool vj_m_has(VJson o, VJson k) {
    if (o.tag != VJ_MAP) vj_fail1("has() requires a map, got ", o, "");
    if (k.tag != VJ_STR) return false;
    return vj_obj_search(o.u.o, k.u.s) >= 0;
}
static VVec_str vj_str_list(VJson l) {
    if (l.tag != VJ_LIST) vd_need_fail("join list", " must be a list, got ", l);
    VVec_str r = VVec_str_new();
    for (int64_t i = 0; i < l.u.a->len; i++) VVec_str_push(&r, v_json_to_str(l.u.a->data[i]));
    return r;
}
#include <sys/stat.h>
#include <errno.h>
// os.stat as a VJson map {size, is_dir, is_file, mtime}, matching the
// interpreter's dict (mtime is Unix seconds as a float).
static VJson v_os_stat_json(VStr p) {
    char* tmp = (char*)malloc((size_t)p.len + 1);
    if (!tmp) vrt_die("out of memory");
    memcpy(tmp, p.data, (size_t)p.len); tmp[p.len] = 0;
    struct stat st;
    if (stat(tmp, &st) != 0) {
        int e = errno;
        char* buf = (char*)malloc((size_t)p.len + 160);
        if (!buf) vrt_die("out of memory");
        const char* rs = strerror(e);
        char fb[128];
        size_t rl = strlen(rs);
        if (rl >= sizeof fb) rl = sizeof fb - 1;
        memcpy(fb, rs, rl); fb[rl] = 0;
        if (rl && fb[0] >= 'A' && fb[0] <= 'Z') fb[0] = (char)(fb[0] - 'A' + 'a');
        snprintf(buf, (size_t)p.len + 160, "os.stat: stat %s: %s", tmp, fb);
        vrt_rt_error(buf);
    }
#if defined(__APPLE__)
    double mt = (double)st.st_mtimespec.tv_sec + (double)st.st_mtimespec.tv_nsec / 1e9;
#else
    double mt = (double)st.st_mtim.tv_sec + (double)st.st_mtim.tv_nsec / 1e9;
#endif
    VJObj* o = vj_obj_new(4);
    vj_obj_put(o, v_str_lit("size", 4), vj_int((int64_t)st.st_size));
    vj_obj_put(o, v_str_lit("is_dir", 6), vj_bool(S_ISDIR(st.st_mode) != 0));
    vj_obj_put(o, v_str_lit("is_file", 7), vj_bool(S_ISREG(st.st_mode) != 0));
    vj_obj_put(o, v_str_lit("mtime", 5), vj_float(mt));
    free(tmp);
    return vj_map(o);
}
`

const optRTURLGlue = `
static VStr vj_url_encode(VJson m) {
    if (m.tag != VJ_MAP) vd_need_fail("encode_query argument", " must be a map, got ", m);
    int64_t n = m.u.o->len;
    VStr* kv = (VStr*)malloc((size_t)(n > 0 ? n : 1) * 2 * sizeof(VStr));
    for (int64_t i = 0; i < n; i++) { kv[2 * i] = m.u.o->keys[i]; kv[2 * i + 1] = v_json_to_str(m.u.o->vals[i]); }
    VStr r = v_url_encode(n, kv);
    free(kv);
    return r;
}
`

const optRTCryptoGlue = `
static inline VBytes vj_need_bytes(VJson v) {
    if (v.tag != VJ_STR) vd_need_fail("expected string or bytes", ", got ", v);
    return v_bytes_str(v.u.s);
}
`

const optRTArgs = `
// ---- args builtin (opt_stdlib_data.go) ----
static int vrt_args_argc;
static char** vrt_args_argv;
#if defined(__APPLE__) || defined(__GLIBC__)
__attribute__((constructor)) static void vrt_args_ctor(int argc, char** argv, char** envp) {
    (void)envp;
    vrt_args_argc = argc;
    vrt_args_argv = argv;
}
#endif
static VVec_str v_args_list(void) {
    VVec_str r = VVec_str_new();
    for (int i = 1; i < vrt_args_argc; i++) VVec_str_push(&r, vdm_cstr(vrt_args_argv[i]));
    return r;
}
`
