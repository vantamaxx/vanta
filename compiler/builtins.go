// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"math/rand/v2"
	"net"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func bi(name string, fn func(ctx *CallCtx, args []Value) (Value, error)) Value {
	return &VBuiltin{Name: name, Fn: fn}
}

func needArgs(name string, args []Value, n int) error {
	if len(args) != n {
		return RtErr(Span{}, "%s expects %d argument(s), got %d", name, n, len(args))
	}
	return nil
}

func needString(v Value, what string) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return "", RtErr(Span{}, "%s must be a string, got %s", what, typeNameOf(v))
}

func needList(v Value, what string) (*VList, error) {
	if l, ok := v.(*VList); ok {
		return l, nil
	}
	return nil, RtErr(Span{}, "%s must be a list, got %s", what, typeNameOf(v))
}

func needDict(v Value, what string) (*VDict, error) {
	if d, ok := v.(*VDict); ok {
		return d, nil
	}
	return nil, RtErr(Span{}, "%s must be a map, got %s", what, typeNameOf(v))
}

func needInt(v Value, what string) (int64, error) {
	if i, ok := ToInt(v); ok {
		if _, isFloat := v.(float64); isFloat {
			return 0, RtErr(Span{}, "%s must be an int, got float", what)
		}
		return i, nil
	}
	return 0, RtErr(Span{}, "%s must be an int, got %s", what, typeNameOf(v))
}

func needNumFloat(v Value, what string) (float64, error) {
	if f, ok := toFloat(v); ok {
		return f, nil
	}
	return 0, RtErr(Span{}, "%s must be a number, got %s", what, typeNameOf(v))
}

func needDatetime(v Value, what string) (*VDatetime, error) {
	if dt, ok := v.(*VDatetime); ok {
		return dt, nil
	}
	return nil, RtErr(Span{}, "%s must be a datetime, got %s", what, typeNameOf(v))
}

// diffSecondsFloat is (a - b) in seconds, decomposed as whole seconds
// plus the nanosecond remainder so it agrees with the --opt C runtime
// for every representable time (time.Time.Sub saturates near ±292 years).
func diffSecondsFloat(a, b *VDatetime) float64 {
	return float64(a.T.Unix()-b.T.Unix()) + float64(a.T.Nanosecond()-b.T.Nanosecond())/1e9
}

func builtinValues() map[string]Value {
	m := map[string]Value{}

	m["print"] = bi("print", func(ctx *CallCtx, args []Value) (Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = VantaStr(a)
		}
		line := strings.Join(parts, " ")
		if err := ctx.checkSandboxOutput(len(line) + 1); err != nil {
			panic(err)
		}
		fmt.Fprintln(ctx.Out, line)
		return nil, nil
	})
	m["eprint"] = bi("eprint", func(ctx *CallCtx, args []Value) (Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = VantaStr(a)
		}
		line := strings.Join(parts, " ")
		if err := ctx.checkSandboxOutput(len(line) + 1); err != nil {
			panic(err)
		}
		fmt.Fprintln(ctx.ErrOut, line)
		return nil, nil
	})
	m["len"] = bi("len", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("len", args, 1); err != nil {
			return nil, err
		}
		switch t := UnwrapRef(args[0]).(type) {
		case string:
			return int64(len([]rune(t))), nil
		case *VList:
			return int64(t.Len()), nil
		case *VTuple:
			return int64(len(t.Elems)), nil
		case *VDict:
			return int64(t.Len()), nil
		case *VArray:
			return int64(t.Len()), nil
		case *VRawBuf:
			checkArena(t.arena, Span{})
			return int64(len(t.B)), nil
		case *VSet:
			checkArena(t.arena, Span{})
			return int64(t.Len()), nil
		}
		return nil, RtErr(Span{}, "len expects string, list, map, set, or array, got %s", typeNameOf(args[0]))
	})
	m["str"] = bi("str", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("str", args, 1); err != nil {
			return nil, err
		}
		return VantaStr(args[0]), nil
	})
	m["__vanta_str"] = m["str"]
	m["int"] = bi("int", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("int", args, 1); err != nil {
			return nil, err
		}
		v := args[0]
		switch t := v.(type) {
		case int64:
			return t, nil
		case float64:
			return floatToIntChecked(t, Span{})
		case bool:
			if t {
				return int64(1), nil
			}
			return int64(0), nil
		case string:
			s := strings.TrimSpace(t)
			if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
				return iv, nil
			} else if errors.Is(err, strconv.ErrRange) {
				return nil, RtErr(Span{}, "integer overflow")
			}
			if fv, err := strconv.ParseFloat(s, 64); err == nil {
				return floatToIntChecked(fv, Span{})
			}
			return nil, RtErr(Span{}, "cannot convert %q to int", t)
		case *VBigInt:
			if !t.I.IsInt64() {
				return nil, RtErr(Span{}, "integer overflow")
			}
			return t.I.Int64(), nil
		case *VDecimal:
			q := new(big.Int).Quo(t.R.Num(), t.R.Denom())
			if !q.IsInt64() {
				return nil, RtErr(Span{}, "integer overflow")
			}
			return q.Int64(), nil
		}
		return nil, RtErr(Span{}, "cannot convert %s to int", typeNameOf(v))
	})
	for _, wc := range []struct {
		name     string
		bits     int
		unsigned bool
	}{{"int8", 8, false}, {"int16", 16, false}, {"int32", 32, false}, {"int64", 64, false}, {"uint8", 8, true}, {"uint16", 16, true}, {"uint32", 32, true}, {"uint64", 64, true}} {
		bits, unsigned, nm := wc.bits, wc.unsigned, wc.name
		m[nm] = bi(nm, func(ctx *CallCtx, args []Value) (Value, error) {
			if err := needArgs(nm, args, 1); err != nil {
				return nil, err
			}
			iv, ok := ToInt(args[0])
			if !ok {
				cv, cerr := builtinValues()["int"].(*VBuiltin).Fn(ctx, args)
				if cerr != nil {
					return nil, cerr
				}
				iv, _ = ToInt(cv)
			}
			return wrapIntBits(iv, bits, unsigned), nil
		})
	}
	m["cptr"] = bi("cptr", func(ctx *CallCtx, args []Value) (Value, error) {
		return nil, RtErr(Span{}, "cptr(): C pointers need a compiled backend (vanta run --opt)")
	})
	m["float"] = bi("float", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("float", args, 1); err != nil {
			return nil, err
		}
		v := args[0]
		switch t := v.(type) {
		case int64:
			return float64(t), nil
		case float64:
			return t, nil
		case bool:
			if t {
				return float64(1), nil
			}
			return float64(0), nil
		case string:
			if fv, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
				return fv, nil
			}
			return nil, RtErr(Span{}, "cannot convert %q to float", t)
		}
		return nil, RtErr(Span{}, "cannot convert %s to float", typeNameOf(v))
	})
	m["bool"] = bi("bool", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("bool", args, 1); err != nil {
			return nil, err
		}
		return truthy(args[0]), nil
	})
	m["type"] = bi("type", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("type", args, 1); err != nil {
			return nil, err
		}
		return typeNameOf(args[0]), nil
	})
	m["typeof"] = m["type"]
	m["dbg"] = bi("dbg", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("dbg", args, 1); err != nil {
			return nil, err
		}
		if ctx != nil && ctx.ErrOut != nil {
			fmt.Fprintf(ctx.ErrOut, "[dbg] %s\n", VantaStr(args[0]))
		}
		return args[0], nil
	})
	m["copy"] = bi("copy", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("copy", args, 1); err != nil {
			return nil, err
		}
		return deepCopyValue(args[0]), nil
	})
	m["enumerate"] = bi("enumerate", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("enumerate", args, 1); err != nil {
			return nil, err
		}
		lv, ok := args[0].(*VList)
		if !ok {
			return nil, RtErr(Span{}, "enumerate expects a list, got %s", typeNameOf(args[0]))
		}
		elems := lv.Snapshot()
		out := &VList{Elems: make([]Value, len(elems))}
		for i, e := range elems {
			out.Elems[i] = &VTuple{Elems: []Value{int64(i), e}}
		}
		return out, nil
	})
	m["zip"] = bi("zip", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("zip", args, 2); err != nil {
			return nil, err
		}
		a, ok1 := args[0].(*VList)
		b, ok2 := args[1].(*VList)
		if !ok1 || !ok2 {
			return nil, RtErr(Span{}, "zip expects two lists")
		}
		ae := a.Snapshot()
		be := b.Snapshot()
		n := len(ae)
		if len(be) < n {
			n = len(be)
		}
		out := &VList{Elems: make([]Value, n)}
		for i := 0; i < n; i++ {
			out.Elems[i] = &VTuple{Elems: []Value{ae[i], be[i]}}
		}
		return out, nil
	})
	m["abs"] = bi("abs", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("abs", args, 1); err != nil {
			return nil, err
		}
		switch t := args[0].(type) {
		case int64:
			if t == math.MinInt64 {
				return nil, RtErr(Span{}, "integer overflow")
			}
			if t < 0 {
				return -t, nil
			}
			return t, nil
		case float64:
			return math.Abs(t), nil
		case *VBigInt:
			return &VBigInt{I: new(big.Int).Abs(t.I)}, nil
		case *VDecimal:
			return &VDecimal{R: new(big.Rat).Abs(t.R)}, nil
		}
		return nil, RtErr(Span{}, "abs expects a number, got %s", typeNameOf(args[0]))
	})
	minmax := func(name string, isMin bool) Value {
		return bi(name, func(ctx *CallCtx, args []Value) (Value, error) {
			if len(args) == 0 {
				return nil, RtErr(Span{}, "%s expects at least 1 argument", name)
			}
			var elems []Value
			if len(args) == 1 {
				if l, ok := args[0].(*VList); ok {
					elems = l.Snapshot()
				} else if a, ok := args[0].(*VArray); ok {
					elems = a.Elems()
				} else {
					elems = args
				}
			} else {
				elems = args
			}
			if len(elems) == 0 {
				return nil, RtErr(Span{}, "%s of empty list", name)
			}
			best := elems[0]
			for _, e := range elems[1:] {
				cmp, ok := compareVals(e, best)
				if !ok {
					return nil, RtErr(Span{}, "%s requires comparable values", name)
				}
				if (isMin && cmp < 0) || (!isMin && cmp > 0) {
					best = e
				}
			}
			return best, nil
		})
	}
	m["min"] = minmax("min", true)
	m["max"] = minmax("max", false)
	m["sum"] = bi("sum", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("sum", args, 1); err != nil {
			return nil, err
		}
		var elems []Value
		if arr, ok := args[0].(*VArray); ok {
			elems = arr.Elems()
		} else {
			l, err := needList(args[0], "sum argument")
			if err != nil {
				return nil, err
			}
			elems = l.Snapshot()
		}
		var total Value = int64(0)
		for _, e := range elems {
			total = must(numericBinary("+", total, e, Span{}))
		}
		return total, nil
	})
	rangeFn := func(name string) Value {
		return bi(name, func(ctx *CallCtx, args []Value) (Value, error) {
			return rangeList(args, name == "__range_incl")
		})
	}
	m["range"] = rangeFn("range")
	m["__range"] = rangeFn("__range")
	m["__range_incl"] = rangeFn("__range_incl")
	m["some"] = bi("some", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("some", args, 1); err != nil {
			return nil, err
		}
		// options are not wrapped: some(v) is v (and some(none) is none)
		return OptNorm(args[0]), nil
	})
	m["Some"] = m["some"]
	m["ok"] = bi("ok", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("ok", args, 1); err != nil {
			return nil, err
		}
		return &VResult{Ok: true, Val: args[0]}, nil
	})
	m["Ok"] = m["ok"]
	m["err"] = bi("err", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("err", args, 1); err != nil {
			return nil, err
		}
		return &VResult{Ok: false, Val: args[0]}, nil
	})
	m["Err"] = m["err"]
	m["map"] = bi("map", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("map", args, 2); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "map list")
		if err != nil {
			return nil, err
		}
		out := &VList{}
		for _, e := range l.Snapshot() {
			v, err := ctx.Call(args[1], []Value{e})
			if err != nil {
				return nil, err
			}
			out.Elems = append(out.Elems, v)
		}
		return out, nil
	})
	m["filter"] = bi("filter", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("filter", args, 2); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "filter list")
		if err != nil {
			return nil, err
		}
		out := &VList{}
		for _, e := range l.Snapshot() {
			v, err := ctx.Call(args[1], []Value{e})
			if err != nil {
				return nil, err
			}
			if truthy(v) {
				out.Elems = append(out.Elems, e)
			}
		}
		return out, nil
	})
	m["reduce"] = bi("reduce", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("reduce", args, 3); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "reduce list")
		if err != nil {
			return nil, err
		}
		acc := args[2]
		for _, e := range l.Snapshot() {
			v, err := ctx.Call(args[1], []Value{acc, e})
			if err != nil {
				return nil, err
			}
			acc = v
		}
		return acc, nil
	})
	m["sorted"] = bi("sorted", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("sorted", args, 1); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "sorted list")
		if err != nil {
			return nil, err
		}
		out := &VList{Elems: l.Snapshot()}
		var serr error
		sort.SliceStable(out.Elems, func(i, j int) bool {
			cmp, ok := compareVals(out.Elems[i], out.Elems[j])
			if !ok {
				serr = RtErr(Span{}, "sorted requires comparable elements")
				return false
			}
			return cmp < 0
		})
		if serr != nil {
			return nil, serr
		}
		return out, nil
	})
	m["keys"] = bi("keys", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("keys", args, 1); err != nil {
			return nil, err
		}
		d, err := needDict(args[0], "keys argument")
		if err != nil {
			return nil, err
		}
		out := &VList{}
		for _, k := range sortedKeys(d) {
			out.Elems = append(out.Elems, k)
		}
		return out, nil
	})
	m["values"] = bi("values", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("values", args, 1); err != nil {
			return nil, err
		}
		d, err := needDict(args[0], "values argument")
		if err != nil {
			return nil, err
		}
		out := &VList{}
		for _, p := range d.sortedPairs() {
			out.Elems = append(out.Elems, p.V)
		}
		return out, nil
	})
	m["contains"] = bi("contains", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("contains", args, 2); err != nil {
			return nil, err
		}
		return containsValue(args[0], args[1], Span{}), nil
	})
	m["push"] = bi("push", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("push", args, 2); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "push list")
		if err != nil {
			return nil, err
		}
		l.Append(args[1])
		return l, nil
	})
	m["pop"] = bi("pop", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("pop", args, 1); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "pop list")
		if err != nil {
			return nil, err
		}
		v, ok := l.Pop()
		if !ok {
			return nil, nil
		}
		return v, nil
	})
	m["join"] = bi("join", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("join", args, 2); err != nil {
			return nil, err
		}
		l, err := needList(args[0], "join list")
		if err != nil {
			return nil, err
		}
		sep, err := needString(args[1], "join separator")
		if err != nil {
			return nil, err
		}
		return strings.Join(joinListParts(l), sep), nil
	})
	m["wrapping_add"] = bi("wrapping_add", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("wrapping_add", args, 2); err != nil {
			return nil, err
		}
		a, err := needInt(args[0], "a")
		if err != nil {
			return nil, err
		}
		b, err := needInt(args[1], "b")
		if err != nil {
			return nil, err
		}
		return a + b, nil
	})
	m["wrapping_sub"] = bi("wrapping_sub", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("wrapping_sub", args, 2); err != nil {
			return nil, err
		}
		a, err := needInt(args[0], "a")
		if err != nil {
			return nil, err
		}
		b, err := needInt(args[1], "b")
		if err != nil {
			return nil, err
		}
		return a - b, nil
	})
	m["wrapping_mul"] = bi("wrapping_mul", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("wrapping_mul", args, 2); err != nil {
			return nil, err
		}
		a, err := needInt(args[0], "a")
		if err != nil {
			return nil, err
		}
		b, err := needInt(args[1], "b")
		if err != nil {
			return nil, err
		}
		return a * b, nil
	})
	m["split"] = bi("split", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("split", args, 2); err != nil {
			return nil, err
		}
		s, err := needString(args[0], "split string")
		if err != nil {
			return nil, err
		}
		sep, err := needString(args[1], "split separator")
		if err != nil {
			return nil, err
		}
		out := &VList{}
		for _, p := range strings.Split(s, sep) {
			out.Elems = append(out.Elems, p)
		}
		return out, nil
	})
	m["exit"] = bi("exit", func(ctx *CallCtx, args []Value) (Value, error) {
		code := int64(0)
		if len(args) > 0 {
			c, err := needInt(args[0], "exit code")
			if err != nil {
				return nil, err
			}
			code = c
		}
		panic(CtlExit{Code: int(code)})
	})
	m["input"] = bi("input", func(ctx *CallCtx, args []Value) (Value, error) {
		if len(args) > 0 {
			prompt, err := needString(args[0], "input prompt")
			if err != nil {
				return nil, err
			}
			fmt.Fprint(ctx.Out, prompt)
		}
		line, err := ctx.LineReader.readline()
		if err != nil && line == "" {
			if err == io.EOF {
				return "", nil
			}
			return nil, err
		}
		return line, nil
	})
	m["__make_chan"] = bi("__make_chan", func(ctx *CallCtx, args []Value) (Value, error) {
		capacity := 0
		if len(args) > 0 {
			c, err := needInt(args[0], "chan capacity")
			if err != nil {
				return nil, err
			}
			if c < 0 {
				return nil, RtErr(Span{}, "chan capacity must be >= 0")
			}
			capacity = int(c)
		}
		return &VChan{Ch: make(chan Value, capacity)}, nil
	})
	addLoopCtlBuiltins(m)
	m["__vanta_ret"] = bi("__vanta_ret", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("__vanta_ret", args, 1); err != nil {
			return nil, err
		}
		return &VReturnSignal{Val: args[0]}, nil
	})
	m["__is_ret"] = bi("__is_ret", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("__is_ret", args, 1); err != nil {
			return nil, err
		}
		_, ok := args[0].(*VReturnSignal)
		return ok, nil
	})
	m["__ret_val"] = bi("__ret_val", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("__ret_val", args, 1); err != nil {
			return nil, err
		}
		if sig, ok := args[0].(*VReturnSignal); ok {
			return sig.Val, nil
		}
		return args[0], nil
	})
	m["set"] = bi("set", func(ctx *CallCtx, args []Value) (Value, error) {
		st := newSet()
		addOne := func(v Value) error {
			hk, ok := hashKey(v)
			if !ok {
				return RtErr(Span{}, "unhashable set element type %s", typeNameOf(v))
			}
			st.add(hk)
			return nil
		}
		if len(args) == 1 {
			if l, ok := args[0].(*VList); ok {
				for _, e := range l.Snapshot() {
					if err := addOne(e); err != nil {
						return nil, err
					}
				}
				return st, nil
			}
		}
		for _, a := range args {
			if err := addOne(a); err != nil {
				return nil, err
			}
		}
		return st, nil
	})
	m["bigint"] = bi("bigint", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("bigint", args, 1); err != nil {
			return nil, err
		}
		switch t := args[0].(type) {
		case int64:
			return &VBigInt{I: big.NewInt(t)}, nil
		case *VBigInt:
			return &VBigInt{I: new(big.Int).Set(t.I)}, nil
		case float64:
			return &VBigInt{I: big.NewInt(int64(t))}, nil
		case bool:
			if t {
				return &VBigInt{I: big.NewInt(1)}, nil
			}
			return &VBigInt{I: big.NewInt(0)}, nil
		case string:
			i, ok := new(big.Int).SetString(strings.TrimSpace(t), 10)
			if !ok {
				return nil, RtErr(Span{}, "bigint: invalid integer %q", t)
			}
			return &VBigInt{I: i}, nil
		}
		return nil, RtErr(Span{}, "cannot convert %s to bigint", typeNameOf(args[0]))
	})
	m["decimal"] = bi("decimal", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("decimal", args, 1); err != nil {
			return nil, err
		}
		switch t := args[0].(type) {
		case string:
			r, ok := new(big.Rat).SetString(strings.TrimSpace(t))
			if !ok {
				return nil, RtErr(Span{}, "decimal: invalid number %q", t)
			}
			return &VDecimal{R: r}, nil
		case *VDecimal:
			return &VDecimal{R: new(big.Rat).Set(t.R)}, nil
		}
		if r, ok := toRatValue(args[0]); ok {
			return &VDecimal{R: r}, nil
		}
		return nil, RtErr(Span{}, "cannot convert %s to decimal", typeNameOf(args[0]))
	})
	m["assert"] = bi("assert", func(ctx *CallCtx, args []Value) (Value, error) {
		if len(args) < 1 {
			return nil, RtErr(Span{}, "assert expects at least 1 argument")
		}
		if !truthy(args[0]) {
			msg := "assertion failed"
			if len(args) > 1 {
				msg = VantaStr(args[1])
			}
			return nil, throwErr(Span{}, msg)
		}
		return nil, nil
	})
	m["assert_eq"] = bi("assert_eq", func(ctx *CallCtx, args []Value) (Value, error) {
		if len(args) < 2 {
			return nil, RtErr(Span{}, "assert_eq expects at least 2 arguments")
		}
		if !valuesEqual(args[0], args[1]) {
			msg := fmt.Sprintf("expected %s, got %s", VantaStr(args[1]), VantaStr(args[0]))
			if len(args) > 2 {
				msg = VantaStr(args[2])
			}
			return nil, throwErr(Span{}, msg)
		}
		return nil, nil
	})
	m["assert_ne"] = bi("assert_ne", func(ctx *CallCtx, args []Value) (Value, error) {
		if len(args) < 2 {
			return nil, RtErr(Span{}, "assert_ne expects at least 2 arguments")
		}
		if valuesEqual(args[0], args[1]) {
			msg := fmt.Sprintf("expected different values, both were %s", VantaStr(args[0]))
			if len(args) > 2 {
				msg = VantaStr(args[2])
			}
			return nil, throwErr(Span{}, msg)
		}
		return nil, nil
	})
	m["sleep"] = bi("sleep", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("sleep", args, 1); err != nil {
			return nil, err
		}
		f, err := needNumFloat(args[0], "sleep seconds")
		if err != nil {
			return nil, err
		}
		time.Sleep(time.Duration(f * float64(time.Second)))
		return nil, nil
	})
	m["memo_stats"] = bi("memo_stats", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("memo_stats", args, 1); err != nil {
			return nil, err
		}
		if fn, ok := args[0].(*IFunc); ok && fn.MemoCache != nil {
			return fn.MemoCache.Stats(), nil
		}
		if ctx != nil && ctx.MemoCacheOf != nil {
			if mc := ctx.MemoCacheOf(args[0]); mc != nil {
				return mc.Stats(), nil
			}
		}
		return nil, RtErr(Span{}, "memo_stats expects a @memo / memo fn function")
	})
	m["memo_clear"] = bi("memo_clear", func(ctx *CallCtx, args []Value) (Value, error) {
		if err := needArgs("memo_clear", args, 1); err != nil {
			return nil, err
		}
		if fn, ok := args[0].(*IFunc); ok && fn.MemoCache != nil {
			fn.MemoCache.Clear()
			return nil, nil
		}
		if ctx != nil && ctx.MemoCacheOf != nil {
			if mc := ctx.MemoCacheOf(args[0]); mc != nil {
				mc.Clear()
				return nil, nil
			}
		}
		return nil, RtErr(Span{}, "memo_clear expects a @memo / memo fn function")
	})
	return m
}

func rangeList(args []Value, inclusive bool) (Value, error) {
	var start, end, step int64 = 0, 0, 1
	switch len(args) {
	case 1:
		e, err := needInt(args[0], "range end")
		if err != nil {
			return nil, err
		}
		end = e
	case 2:
		s, err := needInt(args[0], "range start")
		if err != nil {
			return nil, err
		}
		e, err := needInt(args[1], "range end")
		if err != nil {
			return nil, err
		}
		start, end = s, e
	case 3:
		s, err := needInt(args[0], "range start")
		if err != nil {
			return nil, err
		}
		e, err := needInt(args[1], "range end")
		if err != nil {
			return nil, err
		}
		st, err := needInt(args[2], "range step")
		if err != nil {
			return nil, err
		}
		start, end, step = s, e, st
	default:
		return nil, RtErr(Span{}, "range expects 1-3 arguments, got %d", len(args))
	}
	if step == 0 {
		return nil, RtErr(Span{}, "range step cannot be zero")
	}
	out := &VList{}
	// Break at the bound instead of `i += step` past it: for an
	// inclusive INT64_MAX end (or a step that would overflow) the
	// counter would wrap and the loop would never terminate.
	if step > 0 {
		for i := start; i < end || (inclusive && i == end); {
			out.Elems = append(out.Elems, i)
			if i == end {
				break
			}
			next := i + step
			if next < i { // overflowed past INT64_MAX
				break
			}
			i = next
		}
	} else {
		for i := start; i > end || (inclusive && i == end); {
			out.Elems = append(out.Elems, i)
			if i == end {
				break
			}
			next := i + step
			if next > i { // overflowed past INT64_MIN
				break
			}
			i = next
		}
	}
	return out, nil
}

func joinListParts(l *VList) []string {
	elems := l.Snapshot()
	parts := make([]string, len(elems))
	for i, e := range elems {
		parts[i] = VantaStr(e)
	}
	return parts
}

func sortedKeys(d *VDict) []interface{} {
	return d.sortedKeys()
}

func registerBuiltins(env *Env, ctx *CallCtx) {
	_ = ctx
	for k, v := range builtinValues() {
		env.define(k, v)
	}
}

// ---------- Builtin methods ----------

var ListMethods = map[string]bool{
	"push": true, "append": true, "pop": true, "len": true, "map": true,
	"filter": true, "reduce": true, "sum": true, "join": true, "contains": true,
	"index": true, "slice": true, "reverse": true, "sort": true, "sorted": true, "first": true, "last": true,
}
var StringMethods = map[string]bool{
	"upper": true, "lower": true, "trim": true, "trim_left": true, "trim_right": true,
	"ltrim": true, "rtrim": true, "split": true, "join": true, "contains": true,
	"starts_with": true, "ends_with": true, "replace": true, "len": true, "chars": true, "repeat": true,
	"find": true, "rfind": true, "count": true,
}
var MapMethods = map[string]bool{
	"len": true, "keys": true, "values": true, "entries": true, "get": true, "has": true, "delete": true, "remove": true,
}
var OptionMethods = map[string]bool{
	"unwrap": true, "unwrap_or": true, "is_some": true, "is_none": true, "map": true,
}
var ResultMethods = map[string]bool{
	"unwrap": true, "is_ok": true, "is_err": true,
}
var setMethods = map[string]bool{
	"add": true, "remove": true, "has": true, "contains": true, "len": true,
	"union": true, "intersect": true, "difference": true, "to_list": true, "is_empty": true, "clear": true,
}
var regexMethods = map[string]bool{
	"match": true, "find": true, "find_all": true, "groups": true, "replace": true, "split": true,
}
var generatorMethods = map[string]bool{"next": true, "close": true}
var bigintMethods = map[string]bool{"to_int": true, "abs": true}
var rawptrMethods = map[string]bool{
	"get_u8": true, "set_u8": true, "get_u32": true, "set_u32": true, "get_f64": true, "set_f64": true,
	"add": true, "offset": true, "base": true, "remaining": true,
}
var rawbufMethods = map[string]bool{
	"len": true, "get": true, "set": true, "u16_at": true, "u32_at": true, "u64_at": true,
	"f64_at": true, "put_u16": true, "put_u32": true, "put_u64": true, "put_f64": true,
	"slice": true, "to_string": true, "append_str": true,
}
var arenaMethods = map[string]bool{"alloc": true, "free": true}
var arrayMethods = map[string]bool{
	"len": true, "get": true, "set": true, "push": true, "sum": true, "min": true, "max": true, "to_list": true,
}
var decimalMethods = map[string]bool{"to_int": true, "abs": true}
var datetimeMethods = map[string]bool{
	"format": true, "timestamp": true, "weekday": true, "add_seconds": true, "add_days": true,
	"add_minutes": true, "add_hours": true, "sub_seconds": true, "sub_minutes": true,
	"sub_hours": true, "sub_days": true, "diff_seconds": true, "format_rfc3339": true,
}
var listenerMethods = map[string]bool{"accept": true, "addr": true, "close": true}
var connMethods = map[string]bool{"read": true, "read_line": true, "write": true, "close": true}
var httpServerMethods = map[string]bool{"addr": true, "close": true}
var FiberMethods = map[string]bool{
	"join": true, "await": true, "wait": true, "done": true,
}
var chanMethods = map[string]bool{"close": true}

func isBuiltinMethodName(recv Value, name string) bool {
	switch recv.(type) {
	case nil:
		return OptionMethods[name]
	case *VList:
		return ListMethods[name]
	case string:
		return StringMethods[name]
	case *VDict:
		return MapMethods[name]
	case *VOption:
		return OptionMethods[name]
	case *VResult:
		return ResultMethods[name]
	case *VFiber:
		return FiberMethods[name]
	case *VChan:
		return chanMethods[name]
	case *VSet:
		return setMethods[name]
	case *VRegex:
		return regexMethods[name]
	case *VDatetime:
		return datetimeMethods[name]
	case *VGenerator:
		return generatorMethods[name]
	case *VBigInt:
		return bigintMethods[name]
	case *VDecimal:
		return decimalMethods[name]
	case *VArray:
		return arrayMethods[name]
	case *VRawBuf:
		return rawbufMethods[name]
	case *VRawPtr:
		return rawptrMethods[name]
	case *VArena:
		return arenaMethods[name]
	case *VListener:
		return listenerMethods[name]
	case *VConn:
		return connMethods[name]
	case *VHTTPServer:
		return httpServerMethods[name]
	}
	return false
}

// callBuiltinMethod handles list/string/map/option/result/fiber methods.
// it may be nil (VM): fiber join handled for shared VFiber values anyway.
func callBuiltinMethod(recv Value, name string, args []Value, ctx *CallCtx, it *Interpreter) (Value, bool, error) {
	// a bare `none` (nil) of type T? supports the option methods
	if recv == nil && OptionMethods[name] {
		v, err := CallOptionMethod(nil, name, args, ctx)
		return v, true, err
	}
	// a null C pointer (the only C pointer the interpreter and VM can hold)
	if recv == nil && len(args) == 0 {
		switch name {
		case "is_null":
			return true, true, nil
		case "addr":
			return int64(0), true, nil
		}
	}
	switch r := recv.(type) {
	case *VList:
		switch name {
		case "push", "append":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			r.Append(args[0])
			return r, true, nil
		case "pop":
			v, ok := r.Pop()
			if !ok {
				return nil, true, nil
			}
			return v, true, nil
		case "len":
			return int64(r.Len()), true, nil
		case "map":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			out := &VList{}
			for _, e := range r.Snapshot() {
				v, err := ctx.Call(args[0], []Value{e})
				if err != nil {
					return nil, true, err
				}
				out.Elems = append(out.Elems, v)
			}
			return out, true, nil
		case "filter":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			out := &VList{}
			for _, e := range r.Snapshot() {
				v, err := ctx.Call(args[0], []Value{e})
				if err != nil {
					return nil, true, err
				}
				if truthy(v) {
					out.Elems = append(out.Elems, e)
				}
			}
			return out, true, nil
		case "reduce":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			acc := args[1]
			for _, e := range r.Snapshot() {
				v, err := ctx.Call(args[0], []Value{acc, e})
				if err != nil {
					return nil, true, err
				}
				acc = v
			}
			return acc, true, nil
		case "sum":
			var total Value = int64(0)
			for _, e := range r.Snapshot() {
				total = must(numericBinary("+", total, e, Span{}))
			}
			return total, true, nil
		case "join":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sep, err := needString(args[0], "join separator")
			if err != nil {
				return nil, true, err
			}
			return strings.Join(joinListParts(r), sep), true, nil
		case "contains":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			return containsValue(r, args[0], Span{}), true, nil
		case "index":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			for i, e := range r.Snapshot() {
				if valuesEqual(e, args[0]) {
					return int64(i), true, nil
				}
			}
			return int64(-1), true, nil
		case "slice":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			return sliceValue(r, args[0], args[1], Span{}), true, nil
		case "reverse":
			return r.ReverseCopy(), true, nil
		case "sort":
			var serr error
			sort.SliceStable(r.Elems, func(i, j int) bool {
				cmp, ok := compareVals(r.Elems[i], r.Elems[j])
				if !ok {
					serr = RtErr(Span{}, "sort requires comparable elements")
					return false
				}
				return cmp < 0
			})
			if serr != nil {
				return nil, true, serr
			}
			return r, true, nil
		case "sorted":
			out := &VList{Elems: r.Snapshot()}
			var serr error
			sort.SliceStable(out.Elems, func(i, j int) bool {
				cmp, ok := compareVals(out.Elems[i], out.Elems[j])
				if !ok {
					serr = RtErr(Span{}, "sort requires comparable elements")
					return false
				}
				return cmp < 0
			})
			if serr != nil {
				return nil, true, serr
			}
			return out, true, nil
		case "first":
			v, ok := r.First()
			if !ok {
				return nil, true, nil
			}
			return v, true, nil
		case "last":
			v, ok := r.Last()
			if !ok {
				return nil, true, nil
			}
			return v, true, nil
		}
	case string:
		s := r
		switch name {
		case "upper":
			return strings.ToUpper(s), true, nil
		case "lower":
			return strings.ToLower(s), true, nil
		case "trim":
			return strings.TrimSpace(s), true, nil
		case "trim_left", "ltrim":
			return strings.TrimLeft(s, " \t\r\n"), true, nil
		case "trim_right", "rtrim":
			return strings.TrimRight(s, " \t\r\n"), true, nil
		case "split":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sep, err := needString(args[0], "split separator")
			if err != nil {
				return nil, true, err
			}
			out := &VList{}
			for _, p := range strings.Split(s, sep) {
				out.Elems = append(out.Elems, p)
			}
			return out, true, nil
		case "join":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			l, err := needList(args[0], "join list")
			if err != nil {
				return nil, true, err
			}
			return strings.Join(joinListParts(l), s), true, nil
		case "contains":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "contains argument")
			if err != nil {
				return nil, true, err
			}
			return strings.Contains(s, sub), true, nil
		case "starts_with":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "starts_with argument")
			if err != nil {
				return nil, true, err
			}
			return strings.HasPrefix(s, sub), true, nil
		case "ends_with":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "ends_with argument")
			if err != nil {
				return nil, true, err
			}
			return strings.HasSuffix(s, sub), true, nil
		case "find":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "find argument")
			if err != nil {
				return nil, true, err
			}
			return strFindRune(s, sub), true, nil
		case "rfind":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "rfind argument")
			if err != nil {
				return nil, true, err
			}
			return strRFindRune(s, sub), true, nil
		case "count":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			sub, err := needString(args[0], "count argument")
			if err != nil {
				return nil, true, err
			}
			return strCountRune(s, sub), true, nil
		case "replace":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			oldS, err := needString(args[0], "replace old")
			if err != nil {
				return nil, true, err
			}
			newS, err := needString(args[1], "replace new")
			if err != nil {
				return nil, true, err
			}
			return strings.ReplaceAll(s, oldS, newS), true, nil
		case "len":
			return int64(len([]rune(s))), true, nil
		case "chars":
			out := &VList{}
			for _, ch := range s {
				out.Elems = append(out.Elems, string(ch))
			}
			return out, true, nil
		case "repeat":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			n, err := needInt(args[0], "repeat count")
			if err != nil {
				return nil, true, err
			}
			if n < 0 {
				n = 0
			}
			return strings.Repeat(s, int(n)), true, nil
		}
	case *VDict:
		switch name {
		case "len":
			return int64(r.Len()), true, nil
		case "keys":
			out := &VList{}
			for _, k := range sortedKeys(r) {
				out.Elems = append(out.Elems, k)
			}
			return out, true, nil
		case "values":
			out := &VList{}
			for _, p := range r.sortedPairs() {
				out.Elems = append(out.Elems, p.V)
			}
			return out, true, nil
		case "entries":
			out := &VList{}
			for _, p := range r.sortedPairs() {
				out.Elems = append(out.Elems, &VTuple{Elems: []Value{p.K, p.V}})
			}
			return out, true, nil
		case "get":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return nil, true, RtErr(Span{}, "unhashable key type %s", typeNameOf(args[0]))
			}
			if v, found := r.Get(hk); found {
				return v, true, nil
			}
			return nil, true, nil
		case "has":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return false, true, nil
			}
			return r.Has(hk), true, nil
		case "delete", "remove":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return false, true, nil
			}
			return r.Delete(hk), true, nil
		}
	case *VOption:
		if OptionMethods[name] {
			v, err := CallOptionMethod(r, name, args, ctx)
			return v, true, err
		}
	case *VResult:
		switch name {
		case "unwrap":
			if !r.Ok {
				return nil, true, throwErr(Span{}, r.Val)
			}
			return r.Val, true, nil
		case "is_ok":
			return r.Ok, true, nil
		case "is_err":
			return !r.Ok, true, nil
		}
	case *VSet:
		switch name {
		case "add":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return nil, true, RtErr(Span{}, "unhashable set element type %s", typeNameOf(args[0]))
			}
			r.add(hk)
			return r, true, nil
		case "remove":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return false, true, nil
			}
			return r.Delete(hk), true, nil
		case "has", "contains":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			hk, ok := hashKey(args[0])
			if !ok {
				return false, true, nil
			}
			return r.Has(hk), true, nil
		case "len":
			return int64(r.Len()), true, nil
		case "is_empty":
			return r.Len() == 0, true, nil
		case "clear":
			r.Clear()
			return r, true, nil
		case "union":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			other, ok := args[0].(*VSet)
			if !ok {
				return nil, true, RtErr(Span{}, "union expects a set, got %s", typeNameOf(args[0]))
			}
			out := newSet()
			for _, e := range r.SnapshotOrder() {
				out.add(e)
			}
			for _, e := range other.SnapshotOrder() {
				out.add(e)
			}
			return out, true, nil
		case "intersect":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			other, ok := args[0].(*VSet)
			if !ok {
				return nil, true, RtErr(Span{}, "intersect expects a set, got %s", typeNameOf(args[0]))
			}
			out := newSet()
			otherMap := other.SnapshotMap()
			for _, e := range r.SnapshotOrder() {
				if otherMap[e] {
					out.add(e)
				}
			}
			return out, true, nil
		case "difference":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			other, ok := args[0].(*VSet)
			if !ok {
				return nil, true, RtErr(Span{}, "difference expects a set, got %s", typeNameOf(args[0]))
			}
			out := newSet()
			otherMap := other.SnapshotMap()
			for _, e := range r.SnapshotOrder() {
				if !otherMap[e] {
					out.add(e)
				}
			}
			return out, true, nil
		case "to_list":
			return &VList{Elems: r.SnapshotOrder()}, true, nil
		}
	case *VRegex:
		switch name {
		case "match":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.match argument")
			if err != nil {
				return nil, true, err
			}
			return r.Re.MatchString(str), true, nil
		case "find":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.find argument")
			if err != nil {
				return nil, true, err
			}
			m := r.Re.FindString(str)
			if m == "" && !r.Re.MatchString(str) {
				return nil, true, nil
			}
			return m, true, nil
		case "find_all":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.find_all argument")
			if err != nil {
				return nil, true, err
			}
			out := &VList{}
			for _, m := range r.Re.FindAllString(str, -1) {
				out.Elems = append(out.Elems, m)
			}
			return out, true, nil
		case "groups":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.groups argument")
			if err != nil {
				return nil, true, err
			}
			m := r.Re.FindStringSubmatch(str)
			if m == nil {
				return nil, true, nil
			}
			out := &VList{}
			for _, g := range m {
				out.Elems = append(out.Elems, g)
			}
			return out, true, nil
		case "replace":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.replace subject")
			if err != nil {
				return nil, true, err
			}
			repl, err := needString(args[1], "regex.replace replacement")
			if err != nil {
				return nil, true, err
			}
			return r.Re.ReplaceAllString(str, repl), true, nil
		case "split":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "regex.split argument")
			if err != nil {
				return nil, true, err
			}
			out := &VList{}
			for _, p := range r.Re.Split(str, -1) {
				out.Elems = append(out.Elems, p)
			}
			return out, true, nil
		}
	case *VDatetime:
		switch name {
		case "format":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needString(args[0], "datetime.format argument")
			if err != nil {
				return nil, true, err
			}
			return r.T.Format(strftimeLayout(f)), true, nil
		case "timestamp":
			return float64(r.T.UnixNano()) / 1e9, true, nil
		case "weekday":
			return int64(r.T.Weekday()), true, nil
		case "add_seconds":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "add_seconds argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(f * float64(time.Second)))}, true, nil
		case "add_days":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			n, err := needInt(args[0], "add_days argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.AddDate(0, 0, int(n))}, true, nil
		case "add_minutes":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "add_minutes argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(f * float64(time.Minute)))}, true, nil
		case "add_hours":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "add_hours argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(f * float64(time.Hour)))}, true, nil
		case "sub_seconds":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "sub_seconds argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(-f * float64(time.Second)))}, true, nil
		case "sub_minutes":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "sub_minutes argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(-f * float64(time.Minute)))}, true, nil
		case "sub_hours":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "sub_hours argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.Add(time.Duration(-f * float64(time.Hour)))}, true, nil
		case "sub_days":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			n, err := needInt(args[0], "sub_days argument")
			if err != nil {
				return nil, true, err
			}
			return &VDatetime{T: r.T.AddDate(0, 0, int(-n))}, true, nil
		case "diff_seconds":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			other, err := needDatetime(args[0], "diff_seconds argument")
			if err != nil {
				return nil, true, err
			}
			return diffSecondsFloat(r, other), true, nil
		case "format_rfc3339":
			return r.T.Format(time.RFC3339), true, nil
		}
	case *VListener:
		switch name {
		case "accept":
			c, err := r.L.Accept()
			if err != nil {
				return nil, true, RtErr(Span{}, "accept: %v", err)
			}
			return &VConn{C: c, R: bufioNewReader(c)}, true, nil
		case "addr":
			return r.L.Addr().String(), true, nil
		case "close":
			r.L.Close()
			return nil, true, nil
		}
	case *VConn:
		switch name {
		case "read":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			n, err := needInt(args[0], "read argument")
			if err != nil {
				return nil, true, err
			}
			if n <= 0 {
				n = 1
			}
			buf := make([]byte, n)
			nr, _ := r.C.Read(buf)
			return string(buf[:nr]), true, nil
		case "read_line":
			line, rerr := r.R.ReadString('\n')
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if rerr != nil && line == "" {
				return "", true, nil
			}
			return line, true, nil
		case "write":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "write argument")
			if err != nil {
				return nil, true, err
			}
			nw, werr := io.WriteString(r.C, str)
			if werr != nil {
				return nil, true, RtErr(Span{}, "write: %v", werr)
			}
			return int64(nw), true, nil
		case "close":
			r.C.Close()
			return nil, true, nil
		}
	case *VHTTPServer:
		switch name {
		case "addr":
			return r.Addr, true, nil
		case "close":
			r.Srv.Close()
			if r.wg != nil {
				r.wg.Wait()
			}
			return nil, true, nil
		}
	case *VBigInt:
		switch name {
		case "to_int":
			if !r.I.IsInt64() {
				return nil, true, RtErr(Span{}, "integer overflow")
			}
			return r.I.Int64(), true, nil
		case "abs":
			return &VBigInt{I: new(big.Int).Abs(r.I)}, true, nil
		}
	case *VDecimal:
		switch name {
		case "to_int":
			q := new(big.Int).Quo(r.R.Num(), r.R.Denom())
			if !q.IsInt64() {
				return nil, true, RtErr(Span{}, "integer overflow")
			}
			return q.Int64(), true, nil
		case "abs":
			return &VDecimal{R: new(big.Rat).Abs(r.R)}, true, nil
		}
	case *VRawBuf:
		boundsErr := func(i int64) error {
			if i < 0 || i >= int64(len(r.B)) {
				return RtErr(Span{}, "bytes index out of range (len %d)", len(r.B))
			}
			return nil
		}
		switch name {
		case "len":
			return int64(len(r.B)), true, nil
		case "get":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			i, err := needInt(args[0], "index")
			if err != nil {
				return nil, true, err
			}
			if err := boundsErr(i); err != nil {
				return nil, true, err
			}
			return int64(r.B[i]), true, nil
		case "set":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			i, err := needInt(args[0], "index")
			if err != nil {
				return nil, true, err
			}
			v, err := needInt(args[1], "value")
			if err != nil {
				return nil, true, err
			}
			if err := boundsErr(i); err != nil {
				return nil, true, err
			}
			r.B[i] = byte(v)
			return int64(r.B[i]), true, nil
		case "u16_at":
			return rawReadInt(r, args, 2, false)
		case "u32_at":
			return rawReadInt(r, args, 4, false)
		case "u64_at":
			return rawReadInt(r, args, 8, false)
		case "f64_at":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			i, err := needInt(args[0], "index")
			if err != nil {
				return nil, true, err
			}
			if i+8 > int64(len(r.B)) || i < 0 {
				return nil, true, RtErr(Span{}, "bytes index out of range (len %d)", len(r.B))
			}
			bits := uint64(0)
			for k := 0; k < 8; k++ {
				bits |= uint64(r.B[i+int64(k)]) << uint(8*k)
			}
			return math.Float64frombits(bits), true, nil
		case "put_u16":
			return rawWriteInt(r, args, 2)
		case "put_u32":
			return rawWriteInt(r, args, 4)
		case "put_u64":
			return rawWriteInt(r, args, 8)
		case "put_f64":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			i, err := needInt(args[0], "index")
			if err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[1], "value")
			if err != nil {
				return nil, true, err
			}
			if i+8 > int64(len(r.B)) || i < 0 {
				return nil, true, RtErr(Span{}, "bytes index out of range (len %d)", len(r.B))
			}
			bits := math.Float64bits(f)
			for k := 0; k < 8; k++ {
				r.B[i+int64(k)] = byte(bits >> uint(8*k))
			}
			return f, true, nil
		case "slice":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			return sliceValue(r, args[0], args[1], Span{}), true, nil
		case "to_string":
			return string(r.B), true, nil
		case "append_str":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			str, err := needString(args[0], "append_str argument")
			if err != nil {
				return nil, true, err
			}
			r.B = append(r.B, str...)
			return r, true, nil
		}
	case *VRawPtr:
		checkBounds := func(off int64, size int64) error {
			checkArena(r.Buf.arena, Span{})
			if off < 0 || off+size > int64(len(r.Buf.B)) {
				return RtErr(Span{}, "raw pointer out of bounds (offset %d, len %d)", off, len(r.Buf.B))
			}
			return nil
		}
		switch name {
		case "get_u8":
			if err := checkBounds(r.Off, 1); err != nil {
				return nil, true, err
			}
			return int64(r.Buf.B[r.Off]), true, nil
		case "set_u8":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			v, err := needInt(args[0], "value")
			if err != nil {
				return nil, true, err
			}
			if err := checkBounds(r.Off, 1); err != nil {
				return nil, true, err
			}
			r.Buf.B[r.Off] = byte(v)
			return int64(r.Buf.B[r.Off]), true, nil
		case "get_u32":
			if err := checkBounds(r.Off, 4); err != nil {
				return nil, true, err
			}
			var v uint32
			for k := 0; k < 4; k++ {
				v |= uint32(r.Buf.B[r.Off+int64(k)]) << uint(8*k)
			}
			return int64(v), true, nil
		case "set_u32":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			v, err := needInt(args[0], "value")
			if err != nil {
				return nil, true, err
			}
			if err := checkBounds(r.Off, 4); err != nil {
				return nil, true, err
			}
			uv := uint32(v)
			for k := 0; k < 4; k++ {
				r.Buf.B[r.Off+int64(k)] = byte(uv >> uint(8*k))
			}
			return v, true, nil
		case "get_f64":
			if err := checkBounds(r.Off, 8); err != nil {
				return nil, true, err
			}
			var bits uint64
			for k := 0; k < 8; k++ {
				bits |= uint64(r.Buf.B[r.Off+int64(k)]) << uint(8*k)
			}
			return math.Float64frombits(bits), true, nil
		case "set_f64":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			f, err := needNumFloat(args[0], "value")
			if err != nil {
				return nil, true, err
			}
			if err := checkBounds(r.Off, 8); err != nil {
				return nil, true, err
			}
			bits := math.Float64bits(f)
			for k := 0; k < 8; k++ {
				r.Buf.B[r.Off+int64(k)] = byte(bits >> uint(8*k))
			}
			return f, true, nil
		case "add":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			n, err := needInt(args[0], "offset delta")
			if err != nil {
				return nil, true, err
			}
			return &VRawPtr{Buf: r.Buf, Off: r.Off + n}, true, nil
		case "offset":
			return r.Off, true, nil
		case "base":
			return r.Buf, true, nil
		case "remaining":
			return int64(len(r.Buf.B)) - r.Off, true, nil
		}
	case *VArray:
		switch name {
		case "len":
			return int64(r.Len()), true, nil
		case "get":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			i, ok := ToInt(args[0])
			if !ok {
				return nil, true, RtErr(Span{}, "array index must be int, got %s", typeNameOf(args[0]))
			}
			if i < 0 {
				i += int64(r.Len())
			}
			if i < 0 || i >= int64(r.Len()) {
				return nil, true, RtErr(Span{}, "array index out of range (len %d)", r.Len())
			}
			return r.Get(int(i)), true, nil
		case "set":
			if err := needArgs(name, args, 2); err != nil {
				return nil, true, err
			}
			i, ok := ToInt(args[0])
			if !ok {
				return nil, true, RtErr(Span{}, "array index must be int, got %s", typeNameOf(args[0]))
			}
			if i < 0 {
				i += int64(r.Len())
			}
			if i < 0 || i >= int64(r.Len()) {
				return nil, true, RtErr(Span{}, "array index out of range (len %d)", r.Len())
			}
			cv, err := r.Set(int(i), args[1], Span{})
			if err != nil {
				return nil, true, err
			}
			return cv, true, nil
		case "push":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			if _, err := r.Push(args[0], Span{}); err != nil {
				return nil, true, err
			}
			return r, true, nil
		case "sum":
			var total Value = int64(0)
			if r.Kind == "f64" {
				total = float64(0)
			}
			for _, e := range r.Elems() {
				total = must(numericBinary("+", total, e, Span{}))
			}
			return total, true, nil
		case "min", "max":
			elems := r.Elems()
			if len(elems) == 0 {
				return nil, true, RtErr(Span{}, "%s of empty array", name)
			}
			best := elems[0]
			for _, e := range elems[1:] {
				cmp, ok := compareVals(e, best)
				if !ok {
					return nil, true, RtErr(Span{}, "%s requires comparable elements", name)
				}
				if (name == "min" && cmp < 0) || (name == "max" && cmp > 0) {
					best = e
				}
			}
			return best, true, nil
		case "to_list":
			out := &VList{}
			out.Elems = append(out.Elems, r.Elems()...)
			return out, true, nil
		}
	case *VArena:
		switch name {
		case "alloc":
			if err := needArgs(name, args, 1); err != nil {
				return nil, true, err
			}
			if r.Freed {
				return nil, true, RtErr(Span{}, "allocation from freed arena")
			}
			if !setArenaValue(args[0], r) {
				return nil, true, RtErr(Span{}, "arena.alloc expects a heap value (struct/list/map/set/array/bytes), got %s", typeNameOf(args[0]))
			}
			return args[0], true, nil
		case "free":
			r.Freed = true
			r.items = nil
			return nil, true, nil
		}
	case *VGenerator:
		switch name {
		case "next":
			if r.IsClosed() {
				return nil, true, nil
			}
			v, open := r.Recv()
			if !open {
				if r.Err != nil {
					return nil, true, r.Err
				}
				return nil, true, nil
			}
			return v, true, nil
		case "close":
			r.Close()
			return nil, true, nil
		}
	case *VChan:
		if name == "close" {
			if err := needArgs(name, args, 0); err != nil {
				return nil, true, err
			}
			return nil, true, r.Close(Span{})
		}
	case *VFiber:
		switch name {
		case "join", "await", "wait":
			<-r.done
			if r.err != nil {
				if ve, ok := r.err.(*VantaError); ok {
					return nil, true, ve
				}
				return nil, true, RtErr(Span{}, "%v", r.err)
			}
			return r.result, true, nil
		case "done":
			return r.isDone(), true, nil
		}
	}
	return nil, false, nil
}

func bufioNewReader(c net.Conn) *bufio.Reader { return bufio.NewReader(c) }

// ---------- Stdlib modules ----------

func isStdlib(path string) bool { return StdlibNames[path] }

func makeStdlibModule(name string, ctx *CallCtx) Value {
	members := map[string]Value{}
	switch name {
	case "math":
		members["pi"] = math.Pi
		members["e"] = math.E
		members["tau"] = 2 * math.Pi
		f1 := func(n string, f func(float64) float64) {
			members[n] = bi("math."+n, func(c *CallCtx, args []Value) (Value, error) {
				if err := needArgs(n, args, 1); err != nil {
					return nil, err
				}
				x, err := needNumFloat(args[0], n+" argument")
				if err != nil {
					return nil, err
				}
				return f(x), nil
			})
		}
		f1("sqrt", func(x float64) float64 { return math.Sqrt(x) })
		f1("sin", math.Sin)
		f1("cos", math.Cos)
		f1("tan", math.Tan)
		f1("exp", math.Exp)
		f1("log", math.Log)
		f1("log10", math.Log10)
		f1("tanh", math.Tanh)
		f1("sinh", math.Sinh)
		f1("cosh", math.Cosh)
		i1 := func(n string, f func(float64) float64) {
			members[n] = bi("math."+n, func(c *CallCtx, args []Value) (Value, error) {
				if err := needArgs(n, args, 1); err != nil {
					return nil, err
				}
				x, err := needNumFloat(args[0], n+" argument")
				if err != nil {
					return nil, err
				}
				return floatToIntChecked(f(x), Span{})
			})
		}
		i1("floor", math.Floor)
		i1("ceil", math.Ceil)
		i1("round", math.Round)
		members["abs"] = builtinValues()["abs"]
		members["pow"] = bi("math.pow", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("pow", args, 2); err != nil {
				return nil, err
			}
			a, err := needNumFloat(args[0], "pow base")
			if err != nil {
				return nil, err
			}
			b, err := needNumFloat(args[1], "pow exponent")
			if err != nil {
				return nil, err
			}
			return math.Pow(a, b), nil
		})
		members["max"] = builtinValues()["max"]
		members["min"] = builtinValues()["min"]
		members["atan2"] = bi("math.atan2", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("atan2", args, 2); err != nil {
				return nil, err
			}
			y, err := needNumFloat(args[0], "atan2 y")
			if err != nil {
				return nil, err
			}
			x, err := needNumFloat(args[1], "atan2 x")
			if err != nil {
				return nil, err
			}
			return math.Atan2(y, x), nil
		})
	case "strings":
		s1 := func(n string, f func(string) string) {
			members[n] = bi("strings."+n, func(c *CallCtx, args []Value) (Value, error) {
				if err := needArgs(n, args, 1); err != nil {
					return nil, err
				}
				s, err := needString(args[0], n+" argument")
				if err != nil {
					return nil, err
				}
				return f(s), nil
			})
		}
		s1("upper", strings.ToUpper)
		s1("lower", strings.ToLower)
		s1("trim", strings.TrimSpace)
		s1("trim_left", func(s string) string { return strings.TrimLeft(s, " \t\r\n") })
		s1("trim_right", func(s string) string { return strings.TrimRight(s, " \t\r\n") })
		s1("reverse", func(s string) string {
			r := []rune(s)
			for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
				r[i], r[j] = r[j], r[i]
			}
			return string(r)
		})
		members["split"] = bi("strings.split", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("split", args, 2); err != nil {
				return nil, err
			}
			s, err := needString(args[0], "split string")
			if err != nil {
				return nil, err
			}
			sep, err := needString(args[1], "split separator")
			if err != nil {
				return nil, err
			}
			out := &VList{}
			for _, p := range strings.Split(s, sep) {
				out.Elems = append(out.Elems, p)
			}
			return out, nil
		})
		members["join"] = bi("strings.join", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("join", args, 2); err != nil {
				return nil, err
			}
			l, err := needList(args[0], "join list")
			if err != nil {
				return nil, err
			}
			sep, err := needString(args[1], "join separator")
			if err != nil {
				return nil, err
			}
			return strings.Join(joinListParts(l), sep), nil
		})
		members["contains"] = bi("strings.contains", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("contains", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "contains string")
			sub, _ := needString(args[1], "contains substring")
			return strings.Contains(s, sub), nil
		})
		members["starts_with"] = bi("strings.starts_with", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("starts_with", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "starts_with string")
			sub, _ := needString(args[1], "starts_with prefix")
			return strings.HasPrefix(s, sub), nil
		})
		members["ends_with"] = bi("strings.ends_with", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("ends_with", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "ends_with string")
			sub, _ := needString(args[1], "ends_with suffix")
			return strings.HasSuffix(s, sub), nil
		})
		members["find"] = bi("strings.find", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("find", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "find string")
			sub, _ := needString(args[1], "find substring")
			return strFindRune(s, sub), nil
		})
		members["rfind"] = bi("strings.rfind", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("rfind", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "rfind string")
			sub, _ := needString(args[1], "rfind substring")
			return strRFindRune(s, sub), nil
		})
		members["count"] = bi("strings.count", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("count", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "count string")
			sub, _ := needString(args[1], "count substring")
			return strCountRune(s, sub), nil
		})
		members["replace"] = bi("strings.replace", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("replace", args, 3); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "replace string")
			o, _ := needString(args[1], "replace old")
			n, _ := needString(args[2], "replace new")
			return strings.ReplaceAll(s, o, n), nil
		})
		members["repeat"] = bi("strings.repeat", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("repeat", args, 2); err != nil {
				return nil, err
			}
			s, _ := needString(args[0], "repeat string")
			n, err := needInt(args[1], "repeat count")
			if err != nil {
				return nil, err
			}
			if n < 0 {
				n = 0
			}
			return strings.Repeat(s, int(n)), nil
		})
		members["len"] = bi("strings.len", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("len", args, 1); err != nil {
				return nil, err
			}
			s, err := needString(args[0], "len string")
			if err != nil {
				return nil, err
			}
			return int64(len([]rune(s))), nil
		})
	case "json":
		members["parse"] = bi("json.parse", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("parse", args, 1); err != nil {
				return nil, err
			}
			s, err := needString(args[0], "json.parse argument")
			if err != nil {
				return nil, err
			}
			var raw interface{}
			if err := json.Unmarshal([]byte(s), &raw); err != nil {
				return nil, RtErr(Span{}, "json.parse: %v", err)
			}
			return jsonToValue(raw), nil
		})
		members["stringify"] = bi("json.stringify", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("stringify", args, 1); err != nil {
				return nil, err
			}
			enc, err := jsonFromValue(args[0])
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(enc)
			if err != nil {
				return nil, RtErr(Span{}, "json.stringify: %v", err)
			}
			return string(b), nil
		})
	case "os":
		for k, v := range osPathMembers() {
			members[k] = v
		}
		members["args"] = strList(ctx.Args)
		members["getenv"] = bi("os.getenv", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("getenv", args, 1); err != nil {
				return nil, err
			}
			n, err := needString(args[0], "getenv name")
			if err != nil {
				return nil, err
			}
			return os.Getenv(n), nil
		})
		members["env"] = bi("os.env", func(c *CallCtx, args []Value) (Value, error) {
			d := newDict()
			for _, kv := range os.Environ() {
				parts := strings.SplitN(kv, "=", 2)
				if len(parts) == 2 {
					d.M[parts[0]] = parts[1]
				}
			}
			return d, nil
		})
		members["cwd"] = bi("os.cwd", func(c *CallCtx, args []Value) (Value, error) {
			wd, err := os.Getwd()
			if err != nil {
				return nil, RtErr(Span{}, "os.cwd: %v", err)
			}
			return wd, nil
		})
		members["exit"] = builtinValues()["exit"]
	case "io":
		members["readline"] = bi("io.readline", func(c *CallCtx, args []Value) (Value, error) {
			line, err := c.LineReader.readline()
			if err != nil && line == "" {
				if err == io.EOF {
					return "", nil
				}
				return nil, err
			}
			return line, nil
		})
		members["read_file"] = bi("io.read_file", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("read_file", args, 1); err != nil {
				return nil, err
			}
			p, err := needString(args[0], "read_file path")
			if err != nil {
				return nil, err
			}
			if err := c.checkSandboxFSRead(p); err != nil {
				return nil, err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, RtErr(Span{}, "io.read_file: %v", err)
			}
			return string(b), nil
		})
		members["write_file"] = bi("io.write_file", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("write_file", args, 2); err != nil {
				return nil, err
			}
			p, err := needString(args[0], "write_file path")
			if err != nil {
				return nil, err
			}
			if err := c.checkSandboxFSWritePath(p); err != nil {
				return nil, err
			}
			data, err := needString(args[1], "write_file data")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(p, []byte(data), 0644); err != nil {
				return nil, RtErr(Span{}, "io.write_file: %v", err)
			}
			return nil, nil
		})
		members["print"] = builtinValues()["print"]
		members["eprint"] = builtinValues()["eprint"]
	case "time":
		members["now"] = bi("time.now", func(c *CallCtx, args []Value) (Value, error) {
			return float64(time.Now().UnixNano()) / 1e9, nil
		})
		members["time"] = members["now"]
		members["sleep"] = bi("time.sleep", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("sleep", args, 1); err != nil {
				return nil, err
			}
			f, err := needNumFloat(args[0], "sleep seconds")
			if err != nil {
				return nil, err
			}
			time.Sleep(time.Duration(f * float64(time.Second)))
			return nil, nil
		})
	case "random":
		rng := rand.New(rand.NewPCG(0x9e3779b97f4a7c15, 0xbf58476d1ce4e5b9))
		members["rand"] = bi("random.rand", func(c *CallCtx, args []Value) (Value, error) {
			return rng.Float64(), nil
		})
		members["randint"] = bi("random.randint", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("randint", args, 2); err != nil {
				return nil, err
			}
			a, err := needInt(args[0], "randint min")
			if err != nil {
				return nil, err
			}
			b, err := needInt(args[1], "randint max")
			if err != nil {
				return nil, err
			}
			if b < a {
				return nil, RtErr(Span{}, "randint: max < min")
			}
			return a + rng.Int64N(b-a+1), nil
		})
		members["seed"] = bi("random.seed", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("seed", args, 1); err != nil {
				return nil, err
			}
			n, err := needInt(args[0], "seed value")
			if err != nil {
				return nil, err
			}
			*rng = *rand.New(rand.NewPCG(uint64(n), uint64(n)^0xa0761d6478bd642f))
			return nil, nil
		})
		members["choice"] = bi("random.choice", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("choice", args, 1); err != nil {
				return nil, err
			}
			l, err := needList(args[0], "choice list")
			if err != nil {
				return nil, err
			}
			elems := l.Snapshot()
			if len(elems) == 0 {
				return nil, RtErr(Span{}, "choice from empty list")
			}
			return elems[rng.IntN(len(elems))], nil
		})
		members["shuffle"] = bi("random.shuffle", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("shuffle", args, 1); err != nil {
				return nil, err
			}
			l, err := needList(args[0], "shuffle list")
			if err != nil {
				return nil, err
			}
			l.WithShuffle(rng.Shuffle)
			return l, nil
		})
	case "re":
		compileRe := func(pat string) (*VRegex, error) {
			re, err := regexp.Compile(pat)
			if err != nil {
				return nil, RtErr(Span{}, "invalid regex: %v", err)
			}
			return &VRegex{Re: re}, nil
		}
		members["compile"] = bi("re.compile", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("compile", args, 1); err != nil {
				return nil, err
			}
			pat, err := needString(args[0], "re.compile pattern")
			if err != nil {
				return nil, err
			}
			v, err := compileRe(pat)
			if err != nil {
				return nil, err
			}
			return v, nil
		})
		withRe := func(nm string, f func(re *VRegex, args []Value) (Value, error)) Value {
			return bi("re."+nm, func(c *CallCtx, args []Value) (Value, error) {
				if len(args) < 1 {
					return nil, RtErr(Span{}, "%s expects at least 1 argument", nm)
				}
				pat, err := needString(args[0], nm+" pattern")
				if err != nil {
					return nil, err
				}
				re, err := compileRe(pat)
				if err != nil {
					return nil, err
				}
				return f(re, args[1:])
			})
		}
		members["match"] = withRe("match", func(re *VRegex, args []Value) (Value, error) {
			str, err := needString(args[0], "re.match subject")
			if err != nil {
				return nil, err
			}
			return re.Re.MatchString(str), nil
		})
		members["find"] = withRe("find", func(re *VRegex, args []Value) (Value, error) {
			str, err := needString(args[0], "re.find subject")
			if err != nil {
				return nil, err
			}
			m := re.Re.FindString(str)
			if m == "" && !re.Re.MatchString(str) {
				return nil, nil
			}
			return m, nil
		})
		members["find_all"] = withRe("find_all", func(re *VRegex, args []Value) (Value, error) {
			str, err := needString(args[0], "re.find_all subject")
			if err != nil {
				return nil, err
			}
			out := &VList{}
			for _, m := range re.Re.FindAllString(str, -1) {
				out.Elems = append(out.Elems, m)
			}
			return out, nil
		})
		members["replace"] = withRe("replace", func(re *VRegex, args []Value) (Value, error) {
			str, err := needString(args[0], "re.replace subject")
			if err != nil {
				return nil, err
			}
			repl, err := needString(args[1], "re.replace replacement")
			if err != nil {
				return nil, err
			}
			return re.Re.ReplaceAllString(str, repl), nil
		})
	case "datetime":
		members["now"] = bi("datetime.now", func(c *CallCtx, args []Value) (Value, error) {
			return &VDatetime{T: time.Now()}, nil
		})
		members["from_timestamp"] = bi("datetime.from_timestamp", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("from_timestamp", args, 1); err != nil {
				return nil, err
			}
			f, err := needNumFloat(args[0], "from_timestamp argument")
			if err != nil {
				return nil, err
			}
			sec := int64(f)
			nsec := int64((f - float64(sec)) * 1e9)
			return &VDatetime{T: time.Unix(sec, nsec)}, nil
		})
		members["parse"] = bi("datetime.parse", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("parse", args, 2); err != nil {
				return nil, err
			}
			str, err := needString(args[0], "datetime.parse input")
			if err != nil {
				return nil, err
			}
			f, err := needString(args[1], "datetime.parse format")
			if err != nil {
				return nil, err
			}
			tm, err := time.ParseInLocation(strftimeLayout(f), str, time.Local)
			if err != nil {
				return nil, RtErr(Span{}, "datetime.parse: %v", err)
			}
			return &VDatetime{T: tm}, nil
		})
		members["parse_rfc3339"] = bi("datetime.parse_rfc3339", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("parse_rfc3339", args, 1); err != nil {
				return nil, err
			}
			str, err := needString(args[0], "datetime.parse_rfc3339 input")
			if err != nil {
				return nil, err
			}
			tm, err := time.Parse(time.RFC3339, str)
			if err != nil {
				return nil, RtErr(Span{}, "datetime.parse_rfc3339: %v", err)
			}
			return &VDatetime{T: tm}, nil
		})
	case "arena":
		members["new"] = bi("arena.new", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("new", args, 0); err != nil {
				return nil, err
			}
			return &VArena{}, nil
		})
	case "crypto":
		for k, v := range cryptoModule() {
			members[k] = v
		}
	case "encoding":
		for k, v := range encodingModule() {
			members[k] = v
		}
	case "url":
		for k, v := range urlModule() {
			members[k] = v
		}
	case "proc":
		for k, v := range procModule() {
			members[k] = v
		}
	case "simd":
		for k, v := range simdModule() {
			members[k] = v
		}
	case "array":
		mk := func(kind string) Value {
			return bi("array."+kind, func(c *CallCtx, args []Value) (Value, error) {
				if err := needArgs("array."+kind, args, 1); err != nil {
					return nil, err
				}
				l, err := needList(args[0], "array."+kind+" argument")
				if err != nil {
					return nil, err
				}
				arr := &VArray{Kind: kind}
				for _, e := range l.Snapshot() {
					cv, err := arr.convertElem(e, Span{})
					if err != nil {
						return nil, err
					}
					if kind == "f64" {
						arr.F = append(arr.F, cv.(float64))
					} else {
						arr.I = append(arr.I, cv.(int64))
					}
				}
				return arr, nil
			})
		}
		members["i64"] = mk("i64")
		members["f64"] = mk("f64")
		members["u8"] = mk("u8")
		members["zeros"] = bi("array.zeros", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("zeros", args, 1); err != nil {
				return nil, err
			}
			n, err := needInt(args[0], "zeros argument")
			if err != nil {
				return nil, err
			}
			if n < 0 {
				return nil, RtErr(Span{}, "array.zeros: negative length")
			}
			return &VArray{Kind: "i64", I: make([]int64, n)}, nil
		})
	case "raw":
		members["alloc"] = bi("raw.alloc", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("alloc", args, 1); err != nil {
				return nil, err
			}
			n, err := needInt(args[0], "alloc size")
			if err != nil {
				return nil, err
			}
			if n < 0 {
				return nil, RtErr(Span{}, "raw.alloc: negative size")
			}
			return &VRawBuf{B: make([]byte, n)}, nil
		})
		members["from_string"] = bi("raw.from_string", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("from_string", args, 1); err != nil {
				return nil, err
			}
			s, err := needString(args[0], "from_string argument")
			if err != nil {
				return nil, err
			}
			return &VRawBuf{B: []byte(s)}, nil
		})
		members["ptr"] = bi("raw.ptr", func(c *CallCtx, args []Value) (Value, error) {
			if err := needArgs("ptr", args, 2); err != nil {
				return nil, err
			}
			buf, ok := args[0].(*VRawBuf)
			if !ok {
				return nil, RtErr(Span{}, "raw.ptr expects a bytes buffer, got %s", typeNameOf(args[0]))
			}
			off, err := needInt(args[1], "raw.ptr offset")
			if err != nil {
				return nil, err
			}
			if off < 0 || off > int64(len(buf.B)) {
				return nil, RtErr(Span{}, "raw.ptr offset out of range (len %d)", len(buf.B))
			}
			return &VRawPtr{Buf: buf, Off: off}, nil
		})
	case "net":
		members["listen"] = bi("net.listen", netListenMod)
		members["dial"] = bi("net.dial", netDialMod)
	case "http":
		members["listen"] = bi("http.listen", HTTPListenMod)
		members["get"] = bi("http.get", httpGetMod)
		members["post"] = bi("http.post", httpPostMod)
		members["response"] = bi("http.response", httpResponseMod)
	}
	return &VModule{Name: name, Members: members}
}

// strftimeLayout converts a strftime-style format (%Y %m %d %H %M %S) to a
// Go reference-time layout.
func strftimeLayout(f string) string {
	repl := []struct{ from, to string }{
		{"%Y", "2006"}, {"%m", "01"}, {"%d", "02"}, {"%H", "15"}, {"%M", "04"}, {"%S", "05"},
	}
	out := f
	for _, r := range repl {
		out = strings.ReplaceAll(out, r.from, r.to)
	}
	return out
}

func jsonToValue(raw interface{}) Value {
	switch t := raw.(type) {
	case nil:
		return nil
	case bool:
		return t
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 9.007199254740992e15 {
			return int64(t)
		}
		return t
	case string:
		return t
	case []interface{}:
		l := &VList{}
		for _, e := range t {
			l.Elems = append(l.Elems, jsonToValue(e))
		}
		return l
	case map[string]interface{}:
		d := newDict()
		for k, v := range t {
			d.M[k] = jsonToValue(v)
		}
		return d
	}
	return nil
}

func jsonFromValue(v Value) (interface{}, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case bool, int64, float64, string:
		return t, nil
	case *VList:
		elems := t.Snapshot()
		out := make([]interface{}, len(elems))
		for i, e := range elems {
			enc, err := jsonFromValue(e)
			if err != nil {
				return nil, err
			}
			out[i] = enc
		}
		return out, nil
	case *VDict:
		out := map[string]interface{}{}
		for k, val := range t.Snapshot() {
			ks, ok := k.(string)
			if !ok {
				return nil, RtErr(Span{}, "json.stringify requires string map keys, got %s", typeNameOf(k))
			}
			enc, err := jsonFromValue(val)
			if err != nil {
				return nil, err
			}
			out[ks] = enc
		}
		return out, nil
	case *VStruct:
		out := map[string]interface{}{}
		for i, f := range t.Fields {
			enc, err := jsonFromValue(f)
			if err != nil {
				return nil, err
			}
			name := fmt.Sprintf("field%d", i)
			if i < len(t.Type.Fields) {
				name = t.Type.Fields[i]
			}
			out[name] = enc
		}
		return out, nil
	case *VOption:
		if !t.Some {
			return nil, nil
		}
		return jsonFromValue(t.Val)
	case *VResult:
		enc, err := jsonFromValue(t.Val)
		if err != nil {
			return nil, err
		}
		if t.Ok {
			return map[string]interface{}{"Ok": enc}, nil
		}
		return map[string]interface{}{"Err": enc}, nil
	}
	return nil, RtErr(Span{}, "json.stringify cannot encode %s", typeNameOf(v))
}

func rawReadInt(r *VRawBuf, args []Value, size int, _ bool) (Value, bool, error) {
	if err := needArgs("read", args, 1); err != nil {
		return nil, true, err
	}
	i, err := needInt(args[0], "index")
	if err != nil {
		return nil, true, err
	}
	if i < 0 || i+int64(size) > int64(len(r.B)) {
		return nil, true, RtErr(Span{}, "bytes index out of range (len %d)", len(r.B))
	}
	var v uint64
	for k := 0; k < size; k++ {
		v |= uint64(r.B[i+int64(k)]) << uint(8*k)
	}
	return int64(v), true, nil
}

func rawWriteInt(r *VRawBuf, args []Value, size int) (Value, bool, error) {
	if err := needArgs("write", args, 2); err != nil {
		return nil, true, err
	}
	i, err := needInt(args[0], "index")
	if err != nil {
		return nil, true, err
	}
	v, err := needInt(args[1], "value")
	if err != nil {
		return nil, true, err
	}
	if i < 0 || i+int64(size) > int64(len(r.B)) {
		return nil, true, RtErr(Span{}, "bytes index out of range (len %d)", len(r.B))
	}
	uv := uint64(v)
	for k := 0; k < size; k++ {
		r.B[i+int64(k)] = byte(uv >> uint(8*k))
	}
	return v, true, nil
}
