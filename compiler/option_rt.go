// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Run-time option semantics for the interpreter and the VM (see
// option_sema.go and "Options" in VANTA_SPEC.md): a present option is the
// held value itself, none is nil. *VOption values are no longer created by
// the language; the few that may still exist (legacy callers) are read as
// what they hold.

// OptNorm turns a legacy *VOption into the flat representation.
func OptNorm(v Value) Value {
	if ov, ok := v.(*VOption); ok {
		if !ov.Some {
			return nil
		}
		return OptNorm(ov.Val)
	}
	return v
}

// CallOptionMethod runs an option method on o (nil = none, anything else =
// present).
func CallOptionMethod(o Value, name string, args []Value, ctx *CallCtx) (Value, error) {
	o = OptNorm(o)
	switch name {
	case "unwrap":
		if err := needArgs(name, args, 0); err != nil {
			return nil, err
		}
		if o == nil {
			return nil, RtErr(Span{}, "called unwrap on none")
		}
		return o, nil
	case "unwrap_or":
		if err := needArgs(name, args, 1); err != nil {
			return nil, err
		}
		if o == nil {
			return args[0], nil
		}
		return o, nil
	case "is_some":
		return o != nil, nil
	case "is_none":
		return o == nil, nil
	case "map":
		if err := needArgs(name, args, 1); err != nil {
			return nil, err
		}
		if o == nil {
			return nil, nil
		}
		v, err := ctx.Call(args[0], []Value{o})
		if err != nil {
			return nil, err
		}
		return OptNorm(v), nil
	}
	return nil, RtErr(Span{}, "option has no method '%s'", name)
}

// ownsMethod reports whether recv's own type defines method name (so an
// unannotated call is not an option method call on a present value).
func ownsMethod(recv Value, name string, userMethods func(typeName string) bool) bool {
	switch r := recv.(type) {
	case nil, *VOption:
		return false
	case *VStruct:
		if _, isField := r.Type.FieldIdx[name]; isField {
			return true
		}
		return userMethods(r.Type.Name)
	case *VEnumVal:
		return userMethods(r.EnumName)
	case *VModule:
		_, ok := r.Members[name]
		return ok
	}
	return isBuiltinMethodName(recv, name)
}

// dynConvert checks a dynamically typed value against static type t at a
// typed boundary (annotated let, typed parameter / return) and converts it
// like --opt's json decoding: int -> float widening, deep for lists, maps
// and options. The error text matches every backend.
func dynConvert(v Value, t *VType) (Value, error) {
	v = OptNorm(v)
	fail := func(want string) (Value, error) {
		return nil, RtErr(Span{}, "expected %s value, got %s", want, typeNameOf(v))
	}
	switch t.Kind {
	case "int":
		if _, ok := v.(int64); ok {
			return v, nil
		}
		return fail("int")
	case "float":
		switch x := v.(type) {
		case float64:
			return v, nil
		case int64:
			return float64(x), nil
		}
		return fail("float")
	case "bool":
		if _, ok := v.(bool); ok {
			return v, nil
		}
		return fail("bool")
	case "string":
		if _, ok := v.(string); ok {
			return v, nil
		}
		return fail("string")
	case "option":
		if v == nil {
			return nil, nil
		}
		return dynConvert(v, t.Elem)
	case "list":
		l, ok := v.(*VList)
		if !ok {
			return fail("list")
		}
		elems := l.Snapshot()
		var out []Value
		for i, e := range elems {
			ce, err := dynConvert(e, t.Elem)
			if err != nil {
				return nil, err
			}
			if out == nil && !sameDynValue(ce, e) {
				out = make([]Value, len(elems))
				copy(out, elems[:i])
			}
			if out != nil {
				out[i] = ce
			}
		}
		if out == nil {
			return v, nil
		}
		return &VList{Elems: out}, nil
	case "map":
		d, ok := v.(*VDict)
		if !ok {
			return fail("map")
		}
		pairs := d.sortedPairs()
		var out *VDict
		for i, p := range pairs {
			if _, isStr := p.K.(string); !isStr {
				return nil, RtErr(Span{}, "expected string key, got %s", typeNameOf(p.K))
			}
			cv, err := dynConvert(p.V, t.Val)
			if err != nil {
				return nil, err
			}
			if out == nil && !sameDynValue(cv, p.V) {
				out = newDict()
				for _, q := range pairs[:i] {
					out.Set(q.K, q.V)
				}
			}
			if out != nil {
				out.Set(p.K, cv)
			}
		}
		if out == nil {
			return v, nil
		}
		return out, nil
	}
	return v, nil
}

// sameDynValue: dynConvert returned its input unchanged.
func sameDynValue(a, b Value) bool {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || x != x)
	case *VList:
		y, ok := b.(*VList)
		return ok && x == y
	case *VDict:
		y, ok := b.(*VDict)
		return ok && x == y
	}
	return true
}

// dynCheck applies the run-time boundary check recorded on e (if any).
func dynCheck(e Expr, v Value, span Span) Value {
	t := e.DynWant()
	if t == nil {
		return v
	}
	cv, err := dynConvert(v, t)
	if err != nil {
		if ve, ok := err.(*VantaError); ok && ve.Span.Line == 0 {
			ve.Span = span
		}
		panic(err)
	}
	return cv
}
