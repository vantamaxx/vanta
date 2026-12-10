// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// --native support for the option semantics in option_sema.go: an option
// is a Go `any` holding the present value or nil (none). The legacy VOption
// struct is still understood (vOptNorm) but no longer produced.

// nativeDynDesc encodes a checkable static type for vDynCheck:
// i int, f float, b bool, s string, ?T option, [T list, {T map<string, T>.
func nativeDynDesc(t *VType) string {
	switch t.Kind {
	case "int":
		return "i"
	case "float":
		return "f"
	case "bool":
		return "b"
	case "string":
		return "s"
	case "option":
		return "?" + nativeDynDesc(t.Elem)
	case "list":
		return "[" + nativeDynDesc(t.Elem)
	case "map":
		return "{" + nativeDynDesc(t.Val)
	}
	return ""
}

const nativeOptionPrelude = `
func vOptNorm(v any) any {
	if o, ok := v.(VOption); ok {
		if !o.Some {
			return nil
		}
		return vOptNorm(o.Val)
	}
	return v
}

// vOptMethod runs an option method; recv is nil (none) or the present value.
func vOptMethod(recv any, name string, args ...any) any {
	recv = vOptNorm(recv)
	switch name {
	case "unwrap":
		if recv == nil {
			vThrowf("called unwrap on none")
		}
		return recv
	case "unwrap_or":
		if recv == nil {
			return args[0]
		}
		return recv
	case "is_some":
		return recv != nil
	case "is_none":
		return recv == nil
	case "map":
		if recv == nil {
			return nil
		}
		return vOptNorm(vCall1(args[0], recv))
	}
	vThrowf("option has no method '%s'", name)
	return nil
}

// vDynCheck checks (and converts int -> float in) a dynamically typed value
// flowing into a typed place; want is a nativeDynDesc string.
func vDynCheck(v any, want string) any {
	r, _ := vDynConv(vOptNorm(v), want)
	return r
}

func vDynConv(v any, want string) (any, string) {
	fail := func(name string) (any, string) {
		vThrowf("expected %s value, got %s", name, vTypeName(v))
		return nil, ""
	}
	if want == "" {
		return v, want
	}
	switch want[0] {
	case 'i':
		switch v.(type) {
		case int64:
			return v, want[1:]
		}
		return fail("int")
	case 'f':
		switch x := v.(type) {
		case float64:
			return v, want[1:]
		case int64:
			return float64(x), want[1:]
		}
		return fail("float")
	case 'b':
		if _, ok := v.(bool); ok {
			return v, want[1:]
		}
		return fail("bool")
	case 's':
		if _, ok := v.(string); ok {
			return v, want[1:]
		}
		return fail("string")
	case '?':
		if v == nil {
			return nil, vDynSkip(want[1:])
		}
		return vDynConv(v, want[1:])
	case '[':
		l, ok := v.(*VList)
		if !ok {
			return fail("list")
		}
		rest := vDynSkip(want[1:])
		var out []any
		for i, e := range l.Elems {
			ce, _ := vDynConv(vOptNorm(e), want[1:])
			if out == nil && !vDynSame(ce, e) {
				out = make([]any, len(l.Elems))
				copy(out, l.Elems[:i])
			}
			if out != nil {
				out[i] = ce
			}
		}
		if out == nil {
			return v, rest
		}
		return &VList{Elems: out}, rest
	case '{':
		d, ok := v.(*VDict)
		if !ok {
			return fail("map")
		}
		rest := vDynSkip(want[1:])
		keys := make([]any, 0, len(d.M))
		for k := range d.M {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return vStr(keys[i]) < vStr(keys[j]) })
		var out *VDict
		for i, k := range keys {
			if _, isStr := k.(string); !isStr {
				vThrowf("expected string key, got %s", vTypeName(k))
			}
			cv, _ := vDynConv(vOptNorm(d.M[k]), want[1:])
			if out == nil && !vDynSame(cv, d.M[k]) {
				out = &VDict{M: map[any]any{}}
				for _, q := range keys[:i] {
					out.M[q] = d.M[q]
				}
			}
			if out != nil {
				out.M[k] = cv
			}
		}
		if out == nil {
			return v, rest
		}
		return out, rest
	}
	return v, want
}

// vDynSkip returns the descriptor after the first complete type in d.
func vDynSkip(d string) string {
	for len(d) > 0 && (d[0] == '?' || d[0] == '[' || d[0] == '{') {
		d = d[1:]
	}
	if len(d) > 0 {
		return d[1:]
	}
	return d
}

func vDynSame(a, b any) bool {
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
`
