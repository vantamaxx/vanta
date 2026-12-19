// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// nativePrelude is the Go runtime support code prepended to transpiled
// programs. Names are p-prefixed to avoid colliding with generated code.
const nativePrelude = `package main

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	crand "crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type VList struct {
	Elems []any
	arena *VArena
}
type VSet struct {
	M     map[any]bool
	Order []any
	arena *VArena
}

func vNewSet() *VSet { return &VSet{M: map[any]bool{}} }
func (s *VSet) add(v any) bool {
	if s.M[v] {
		return false
	}
	s.M[v] = true
	s.Order = append(s.Order, v)
	return true
}

type VDatetime struct{ T time.Time }
type VDict struct {
	M     map[any]any
	arena *VArena
}
type VOption struct {
	Some bool
	Val  any
}
type VTuple struct {
	Elems []any
}
type VRef struct {
	Get func() any
	Set func(any)
	Mut bool
}
func vUnwrapRef(v any) any {
	for {
		r, ok := v.(*VRef)
		if !ok {
			return v
		}
		v = r.Get()
	}
}
func vDeref(v any) any {
	r, ok := v.(*VRef)
	if !ok {
		vThrowf("cannot dereference %s", vTypeName(v))
	}
	return r.Get()
}
func vStoreRef(rv, val any) any {
	r, ok := rv.(*VRef)
	if !ok {
		vThrowf("cannot dereference %s", vTypeName(rv))
	}
	if !r.Mut {
		vThrowf("cannot assign through immutable reference")
	}
	r.Set(val)
	return val
}
func vNewTuple(elems ...any) *VTuple { return &VTuple{Elems: elems} }
func vIsTuple(v any) bool            { _, ok := v.(*VTuple); return ok }
func vTupleGet(v any, idx int) any {
	switch tv := v.(type) {
	case *VTuple:
		if idx < 0 || idx >= len(tv.Elems) {
			vThrowf("tuple index %d out of range", idx)
		}
		return tv.Elems[idx]
	case *VList:
		if idx < 0 || idx >= len(tv.Elems) {
			vThrowf("destructuring index %d out of range", idx)
		}
		return tv.Elems[idx]
	}
	vThrowf("cannot index tuple element on %s", vTypeName(v))
	return nil
}
func vEnumerate(v any) *VList {
	lv, ok := v.(*VList)
	if !ok {
		vThrowf("enumerate expects a list, got %s", vTypeName(v))
	}
	out := &VList{Elems: make([]any, len(lv.Elems))}
	for i, e := range lv.Elems {
		out.Elems[i] = &VTuple{Elems: []any{int64(i), e}}
	}
	return out
}
func vZip(a, b any) *VList {
	la, ok1 := a.(*VList)
	lb, ok2 := b.(*VList)
	if !ok1 || !ok2 {
		vThrowf("zip expects two lists")
	}
	n := len(la.Elems)
	if len(lb.Elems) < n {
		n = len(lb.Elems)
	}
	out := &VList{Elems: make([]any, n)}
	for i := 0; i < n; i++ {
		out.Elems[i] = &VTuple{Elems: []any{la.Elems[i], lb.Elems[i]}}
	}
	return out
}
type VResult struct {
	Ok  bool
	Val any
}
type vEnumIface interface {
	enumInfo() (string, string, []any)
}
func vEnumStr(enumName, variant string, fields []any) string {
	if len(fields) == 0 {
		return enumName + "." + variant
	}
	var sb strings.Builder
	sb.WriteString(enumName)
	sb.WriteString(".")
	sb.WriteString(variant)
	sb.WriteString("(")
	for i, f := range fields {
		if i > 0 {
			sb.WriteString(", ")
		}
		vWriteStr(&sb, f, true)
	}
	sb.WriteString(")")
	return sb.String()
}
func vEnumMatch(v any, enumName, variant string) ([]any, bool) {
	if ev, ok := v.(vEnumIface); ok {
		en, vr, fs := ev.enumInfo()
		if en == enumName && vr == variant {
			return fs, true
		}
	}
	return nil, false
}
type VThrow struct {
	Val   any
	Trace string
	User  bool // raised by a Vanta throw statement (reported as "thrown: ...")
}

func pThrowVal(v any) VThrow {
	return VThrow{Val: v, Trace: string(debug.Stack())}
}

func pRecoverMain() {
	if r := recover(); r != nil {
		if ve, ok := r.(VThrow); ok {
			tr := ve.Trace
			if tr == "" {
				tr = string(debug.Stack())
			}
			msg := vStr(ve.Val)
			if ve.User {
				msg = "thrown: " + msg
			}
			fmt.Fprintf(os.Stderr, "error: %s\n%s\n", msg, pCleanTrace(tr))
			os.Exit(1)
		}
		// unexpected Go panic: report it as a Vanta runtime error, not a
		// goroutine dump
		fmt.Fprintf(os.Stderr, "error: %s\n", pPanicMsg(r))
		os.Exit(1)
	}
}

// pPanicMsg renders a raw Go panic value as a Vanta runtime error message.
func pPanicMsg(r any) string {
	var msg string
	switch e := r.(type) {
	case VThrow:
		return vStr(e.Val)
	case error:
		msg = e.Error()
	case string:
		msg = e
	default:
		msg = fmt.Sprint(r)
	}
	msg = strings.TrimPrefix(msg, "runtime error: ")
	switch {
	case msg == "integer divide by zero":
		return "division by zero"
	case msg == "negative shift amount":
		return "negative shift count"
	case strings.HasPrefix(msg, "invalid memory address or nil pointer dereference"):
		return "unexpected none (nil) value"
	case strings.HasPrefix(msg, "interface conversion:"):
		return "type error: " + strings.TrimSpace(strings.TrimPrefix(msg, "interface conversion:"))
	}
	return msg
}

// vGenDone unwinds a generator body stopped via close(); try/catch never
// intercepts it (finally blocks still run).
type vGenDone struct{}

// pCatchVal maps a recovered panic to the value bound by a Vanta catch
// clause. ok is false for control panics that must keep unwinding.
func pCatchVal(r any) (any, bool) {
	switch e := r.(type) {
	case VThrow:
		return e.Val, true
	case vGenDone:
		return nil, false
	}
	return pPanicMsg(r), true
}

// Non-constant arithmetic helpers: the transpiler routes operations through
// these so the Go compiler never folds (and rejects) literal-only
// expressions; they evaluate at run time with wrapping int64 semantics.
func nxI(v int64) int64     { return v }
func nxF(v float64) float64 { return v }
func nxAdd(a, b int64) int64 {
	r := a + b
	if ((a ^ r) & (b ^ r)) < 0 {
		panic(pThrowVal("integer overflow"))
	}
	return r
}
func nxSub(a, b int64) int64 {
	r := a - b
	if ((a ^ b) & (a ^ r)) < 0 {
		panic(pThrowVal("integer overflow"))
	}
	return r
}
func nxMul(a, b int64) int64 {
	if int64(int32(a)) == a && int64(int32(b)) == b {
		return a * b
	}
	if a == 0 || b == 0 {
		return 0
	}
	if (a == math.MinInt64 && b == -1) || (a == -1 && b == math.MinInt64) {
		panic(pThrowVal("integer overflow"))
	}
	r := a * b
	if r/a != b {
		panic(pThrowVal("integer overflow"))
	}
	return r
}
func nxNeg(a int64) int64 {
	if a == math.MinInt64 {
		panic(pThrowVal("integer overflow"))
	}
	return -a
}
func nxPow(base, exp int64) int64 {
	if exp == 0 || base == 1 {
		return 1
	}
	if base == -1 {
		if exp&1 == 0 {
			return 1
		}
		return -1
	}
	if base == 0 {
		return 0
	}
	res := int64(1)
	for exp > 0 {
		if exp&1 != 0 {
			res = nxMul(res, base)
		}
		exp >>= 1
		if exp > 0 {
			base = nxMul(base, base)
		}
	}
	return res
}
func pWrapAdd(a, b int64) int64 { return a + b }
func pWrapSub(a, b int64) int64 { return a - b }
func pWrapMul(a, b int64) int64 { return a * b }
func nxDiv(a, b int64) int64 {
	if b == 0 {
		panic(pThrowVal("division by zero"))
	}
	if a == math.MinInt64 && b == -1 {
		panic(pThrowVal("integer overflow"))
	}
	return a / b
}
func nxMod(a, b int64) int64 {
	if b == 0 {
		panic(pThrowVal("modulo by zero"))
	}
	if a == math.MinInt64 && b == -1 {
		panic(pThrowVal("integer overflow"))
	}
	return a % b
}
func nxFDiv(a, b float64) float64 { return a / b }
func nxFMod(a, b float64) float64 { return math.Mod(a, b) }
func nxShl(a, b int64) int64 {
	if b < 0 {
		panic(pThrowVal("negative shift count"))
	}
	if b >= 64 {
		panic(pThrowVal("shift count out of range"))
	}
	return a << uint64(b)
}
func nxShr(a, b int64) int64 {
	if b < 0 {
		panic(pThrowVal("negative shift count"))
	}
	if b >= 64 {
		panic(pThrowVal("shift count out of range"))
	}
	return a >> uint64(b)
}

// vPush implements the push(list, value) builtin.
func vPush(l any, v any) any {
	lst, ok := vUnwrapRef(l).(*VList)
	if !ok {
		vThrowf("push list must be a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	lst.Elems = append(lst.Elems, v)
	return l
}

// vIterKeys returns a map's keys in iteration order (sorted, as keys()).
func vIterKeys(v any) []any {
	d, ok := v.(*VDict)
	if !ok {
		vThrowf("cannot iterate over %s", vTypeName(v))
	}
	pCheckArena(d.arena)
	return vSortedKeys(d)
}

// vIterator returns a pull function over the items a for-loop visits for a
// dynamically typed collection (list elements, string characters, map keys,
// generator values).
func vIterator(v any) func() (any, bool) {
	v = vUnwrapRef(v)
	pCheckArenaOf(v)
	var items []any
	switch c := v.(type) {
	case *VGenerator:
		return func() (any, bool) { return pGenNext(c) }
	case chan any:
		return func() (any, bool) {
			x, ok := <-c
			return x, ok
		}
	case *VList:
		i := 0
		return func() (any, bool) {
			if i >= len(c.Elems) {
				return nil, false
			}
			i++
			return c.Elems[i-1], true
		}
	case string:
		for _, r := range c {
			items = append(items, string(r))
		}
	case *VDict:
		items = vSortedKeys(c)
	default:
		vThrowf("cannot iterate over %s", vTypeName(v))
	}
	i := 0
	return func() (any, bool) {
		if i >= len(items) {
			return nil, false
		}
		i++
		return items[i-1], true
	}
}
type vCtlRet struct{ V any }
type vCtlBreak struct{}
type vCtlContinue struct{}

func vThrowf(format string, args ...any) {
	panic(pThrowVal(fmt.Sprintf(format, args...)))
}

// pRangeStep advances a counting loop by one and reports whether the
// just-finished iteration was the last. It never increments past the
// bound, so a counting loop to INT64_MAX terminates instead of
// wrapping to INT64_MIN (the VM/opt loop opcodes behave the same way).
func pRangeStep(cur, hi int64, incl bool) (int64, bool) {
	if incl {
		if cur >= hi {
			return cur, true
		}
		return cur + 1, false
	}
	next := cur + 1
	return next, next >= hi
}

// pParRange splits [lo, hi] (or [lo, hi) when !incl) into inclusive
// chunks [a, b] passed to fn. Counts are computed as offsets from lo
// in uint64 so an inclusive bound of INT64_MAX (conceptual end hi+1)
// cannot overflow.
func pParRange(lo, hi int64, incl bool, fn func(a, b int64)) {
	if (!incl && lo >= hi) || (incl && lo > hi) {
		return
	}
	// Number of values, as an offset count (lo <= hi here; for the
	// widest possible range this wraps, but such a loop never finishes).
	total := uint64(hi) - uint64(lo)
	if incl {
		total++
	}
	if total == 0 {
		return
	}
	last := hi
	if !incl {
		last = hi - 1
	}
	nw := uint64(runtime.NumCPU())
	if nw > total {
		nw = total
	}
	if nw <= 1 {
		fn(lo, last)
		return
	}
	var wg sync.WaitGroup
	var firstErr any
	var errMu sync.Mutex
	chunk := (total + nw - 1) / nw
	for w := uint64(0); w < nw; w++ {
		aOff := w * chunk
		bOff := aOff + chunk
		if bOff > total {
			bOff = total
		}
		if aOff >= bOff {
			continue
		}
		a := lo + int64(aOff)
		b := lo + int64(bOff-1)
		wg.Add(1)
		go func(s, e int64) {
			defer wg.Done()
			// a failing worker must not crash the process: re-raise its
			// error on the calling goroutine, where try/catch can see it
			defer func() {
				if r := recover(); r != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = r
					}
					errMu.Unlock()
				}
			}()
			fn(s, e)
		}(a, b)
	}
	wg.Wait()
	if firstErr != nil {
		panic(firstErr)
	}
}

func pDbg[T any](v T) T {
	fmt.Fprintf(os.Stderr, "[dbg] %s\n", vStr(v))
	return v
}

// pCopy implements copy(x): an independent deep copy of a value.
func pCopy[T any](v T) T {
	out, _ := pCopyAny(any(v)).(T)
	return out
}

func pCopyAny(v any) any {
	pCheckArenaOf(v)
	switch x := v.(type) {
	case nil:
		return nil
	case *VList:
		if x == nil {
			return x
		}
		out := &VList{Elems: make([]any, len(x.Elems))}
		for i, e := range x.Elems {
			out.Elems[i] = pCopyAny(e)
		}
		return out
	case *VTuple:
		if x == nil {
			return x
		}
		out := &VTuple{Elems: make([]any, len(x.Elems))}
		for i, e := range x.Elems {
			out.Elems[i] = pCopyAny(e)
		}
		return out
	case *VDict:
		if x == nil {
			return x
		}
		out := vNewDict()
		for k, e := range x.M {
			out.M[k] = pCopyAny(e)
		}
		return out
	case *VSet:
		if x == nil {
			return x
		}
		out := vNewSet()
		for _, k := range x.Order {
			out.add(k)
		}
		return out
	case VOption:
		if x.Some {
			return VOption{Some: true, Val: pCopyAny(x.Val)}
		}
		return x
	case VResult:
		return VResult{Ok: x.Ok, Val: pCopyAny(x.Val)}
	case *VArray:
		if x == nil {
			return x
		}
		return &VArray{Kind: x.Kind, Fixed: x.Fixed, I: append([]int64(nil), x.I...), F: append([]float64(nil), x.F...)}
	case []float64: // unboxed array<f64>
		return append([]float64{}, x...)
	case []int64: // unboxed array<i64>
		return append([]int64{}, x...)
	case []byte: // unboxed array<u8>
		return append([]byte{}, x...)
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Struct {
		return v
	}
	// user struct or enum value: copy every exported field recursively
	out := reflect.New(rv.Type()).Elem()
	out.Set(rv)
	for i := 0; i < out.NumField(); i++ {
		f := out.Field(i)
		if !f.CanSet() {
			continue
		}
		switch f.Kind() {
		case reflect.Slice:
			if f.IsNil() {
				continue
			}
			ns := reflect.MakeSlice(f.Type(), f.Len(), f.Len())
			for j := 0; j < f.Len(); j++ {
				pCopySet(ns.Index(j), f.Index(j))
			}
			f.Set(ns)
		case reflect.Ptr, reflect.Struct, reflect.Interface:
			pCopySet(f, f)
		}
	}
	res := out.Interface()
	if w, ok := res.(interface{ withArena(*VArena) any }); ok {
		return w.withArena(nil)
	}
	return res
}

func pCopySet(dst, src reflect.Value) {
	if !src.IsValid() || !src.CanInterface() {
		return
	}
	if (src.Kind() == reflect.Ptr || src.Kind() == reflect.Interface) && src.IsNil() {
		return
	}
	cp := reflect.ValueOf(pCopyAny(src.Interface()))
	if cp.IsValid() && cp.Type().AssignableTo(dst.Type()) {
		dst.Set(cp)
	}
}

func vNewList(elems ...any) *VList { return &VList{Elems: elems} }
func vNewDict() *VDict             { return &VDict{M: map[any]any{}} }

func vTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case int64:
		return t != 0
	case float64:
		return t != 0
	case string:
		return t != ""
	case *VList:
		return len(t.Elems) > 0
	case *VDict:
		return len(t.M) > 0
	case VOption:
		return t.Some
	case *VBigInt:
		return t.I.Sign() != 0
	case *VDecimal:
		return t.R.Sign() != 0
	}
	return true
}

func vTypeName(v any) string {
	switch t := v.(type) {
	case nil:
		return "none"
	case bool:
		return "bool"
	case int64:
		return "int"
	case float64:
		return "float"
	case string:
		return "string"
	case *VList:
		return "list"
	case *VTuple:
		return "tuple"
	case *VRef:
		return "ref"
	case vEnumIface:
		en, _, _ := t.enumInfo()
		return en
	case *VDict:
		return "map"
	case VOption:
		return vTypeName(vOptNorm(t))
	case VResult:
		return "result"
	case *VRawPtr:
		return "rawptr"
	case *VRawBuf:
		return "bytes"
	case []int64, []float64, []byte:
		return "array"
	case *VArray:
		return "array"
	case *VSet:
		return "set"
	case *VRegex:
		return "regex"
	case *VDatetime:
		return "datetime"
	case *VListener:
		return "listener"
	case *VConn:
		return "conn"
	case *VHTTPServer:
		return "http-server"
	case *VGenerator:
		return "generator"
	case *VBigInt:
		return "bigint"
	case *VDecimal:
		return "decimal"
	case *VHTTPRequest:
		return "http-request"
	case *VHTTPResponse:
		return "http-response"
	case chan any:
		return "chan"
	case VCPtr:
		return "cptr"
	case vStructNamer:
		return t.vStructName()
	}
	return fmt.Sprintf("%T", v)
}

func vFormatFloat(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if math.IsNaN(f) {
		return "nan"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func vStr(v any) string {
	var sb strings.Builder
	vWriteStr(&sb, v, false)
	return sb.String()
}

func vWriteStr(sb *strings.Builder, v any, quoted bool) {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case nil:
		sb.WriteString("none")
	case bool:
		if t {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case int64:
		sb.WriteString(strconv.FormatInt(t, 10))
	case float64:
		sb.WriteString(vFormatFloat(t))
	case string:
		if quoted {
			sb.WriteString(strconv.Quote(t))
		} else {
			sb.WriteString(t)
		}
	case *VList:
		sb.WriteString("[")
		for i, e := range t.Elems {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		sb.WriteString("]")
	case *VRef:
		vWriteStr(sb, t.Get(), quoted)
	case *VTuple:
		sb.WriteString("(")
		for i, e := range t.Elems {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		if len(t.Elems) == 1 {
			sb.WriteString(",")
		}
		sb.WriteString(")")
	case *VDict:
		keys := make([]any, 0, len(t.M))
		for k := range t.M {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return vStr(keys[i]) < vStr(keys[j]) })
		sb.WriteString("{")
		for i, k := range keys {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, k, true)
			sb.WriteString(": ")
			vWriteStr(sb, t.M[k], true)
		}
		sb.WriteString("}")
	case VOption:
		vWriteStr(sb, vOptNorm(t), quoted)
	case VResult:
		if t.Ok {
			sb.WriteString("Ok(")
		} else {
			sb.WriteString("Err(")
		}
		vWriteStr(sb, t.Val, true)
		sb.WriteString(")")
	case *VRawPtr:
		sb.WriteString("<ptr " + strconv.FormatInt(t.Off, 10) + ">")
	case *VRawBuf:
		sb.WriteString("<bytes " + strconv.Itoa(len(t.B)) + ">")
	case []int64:
		sb.WriteString("[")
		for i, e := range t {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		sb.WriteString("]")
	case []float64:
		sb.WriteString("[")
		for i, e := range t {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		sb.WriteString("]")
	case []byte:
		sb.WriteString("[")
		for i, e := range t {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, int64(e), true)
		}
		sb.WriteString("]")
	case *VArray:
		sb.WriteString("[")
		for i, e := range t.Elems() {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		sb.WriteString("]")
	case *VSet:
		sb.WriteString("{")
		for i, e := range t.Order {
			if i > 0 {
				sb.WriteString(", ")
			}
			vWriteStr(sb, e, true)
		}
		sb.WriteString("}")
	case *VDatetime:
		sb.WriteString(t.T.Format("2006-01-02 15:04:05"))
	case *VHTTPRequest:
		sb.WriteString("<http-request " + t.Method + " " + t.Path + ">")
	case *VHTTPResponse:
		sb.WriteString("Response(" + strconv.FormatInt(t.Status, 10) + ", ")
		vWriteStr(sb, t.Body, true)
		sb.WriteString(")")
	case *VHTTPServer:
		sb.WriteString("<http-server>")
	case *VBigInt:
		sb.WriteString(t.I.String())
	case *VDecimal:
		sb.WriteString(pDecimalString(t.R))
	case *VGenerator:
		sb.WriteString("<generator>")
	case *VListener:
		sb.WriteString("<listener>")
	case *VConn:
		sb.WriteString("<conn>")
	case *VRegex:
		sb.WriteString("<regex " + strconv.Quote(t.Re.String()) + ">")
	case chan any:
		sb.WriteString("<chan>")
	default:
		sb.WriteString(fmt.Sprintf("%v", v))
	}
}

func vIsNum(v any) bool {
	switch v.(type) {
	case int64, float64:
		return true
	}
	return false
}

func vToFloat(v any) float64 {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case float64:
		return n
	case *VBigInt:
		f, _ := n.I.Float64()
		return f
	case *VDecimal:
		f, _ := n.R.Float64()
		return f
	}
	vThrowf("expected number, got %s", vTypeName(v))
	return 0
}

func vAsInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return pF2I(n)
	}
	vThrowf("expected int, got %s", vTypeName(v))
	return 0
}

func vAsFloat64(v any) float64 { return vToFloat(v) }

func vAsString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	vThrowf("expected string, got %s", vTypeName(v))
	return ""
}

func vAsBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	vThrowf("expected bool, got %s", vTypeName(v))
	return false
}

func vEqual(a, b any) bool {
	pCheckArenaOf(a)
	pCheckArenaOf(b)
	_, aBig := a.(*VBigInt)
	_, aDec := a.(*VDecimal)
	_, bBig := b.(*VBigInt)
	_, bDec := b.(*VDecimal)
	if aBig || aDec || bBig || bDec {
		if _, isF := a.(float64); isF {
			return vToFloat(a) == vToFloat(b)
		}
		if _, isF := b.(float64); isF {
			return vToFloat(a) == vToFloat(b)
		}
		ar, aok := vRatOf(a)
		br, bok := vRatOf(b)
		return aok && bok && ar.Cmp(br) == 0
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			return ai == bi // exact above 2^53
		}
	}
	if vIsNum(a) && vIsNum(b) {
		return vToFloat(a) == vToFloat(b)
	}
	switch av := a.(type) {
	case *VList:
		bv, ok := b.(*VList)
		if !ok || len(av.Elems) != len(bv.Elems) {
			return false
		}
		for i := range av.Elems {
			if !vEqual(av.Elems[i], bv.Elems[i]) {
				return false
			}
		}
		return true
	case *VRef:
		return vEqual(av.Get(), vUnwrapRef(b))
	case *VTuple:
		bv, ok := b.(*VTuple)
		if !ok || len(av.Elems) != len(bv.Elems) {
			return false
		}
		for i := range av.Elems {
			if !vEqual(av.Elems[i], bv.Elems[i]) {
				return false
			}
		}
		return true
	case *VDict:
		bv, ok := b.(*VDict)
		if !ok || len(av.M) != len(bv.M) {
			return false
		}
		for k, v := range av.M {
			bvv, ok := bv.M[k]
			if !ok || !vEqual(v, bvv) {
				return false
			}
		}
		return true
	case *VArray:
		bv, ok := b.(*VArray)
		if !ok || av.Kind != bv.Kind || av.Len() != bv.Len() {
			return false
		}
		for i := range av.Elems() {
			if !vEqual(av.Elems()[i], bv.Elems()[i]) {
				return false
			}
		}
		return true
case *VSet:
		bv, ok := b.(*VSet)
		if !ok || len(av.M) != len(bv.M) {
			return false
		}
		for k := range av.M {
			if !bv.M[k] {
				return false
			}
		}
		return true
	case *VDatetime:
		bv, ok := b.(*VDatetime)
		return ok && av.T.Equal(bv.T)
	case *VRegex:
		bv, ok := b.(*VRegex)
		return ok && av.Re.String() == bv.Re.String()
	case VOption:
		bv, ok := b.(VOption)
		if !av.Some {
			return b == nil || (ok && !bv.Some)
		}
		if !ok || !bv.Some {
			return false
		}
		return vEqual(av.Val, bv.Val)
	case VResult:
		bv, ok := b.(VResult)
		return ok && av.Ok == bv.Ok && vEqual(av.Val, bv.Val)
	case vEnumIface:
		bv, ok := b.(vEnumIface)
		if !ok {
			return false
		}
		an, avt, af := av.enumInfo()
		bn, bvt, bf := bv.enumInfo()
		if an != bn || avt != bvt || len(af) != len(bf) {
			return false
		}
		for i := range af {
			if !vEqual(af[i], bf[i]) {
				return false
			}
		}
		return true
	case nil:
		if bv, ok := b.(VOption); ok {
			return !bv.Some
		}
		return b == nil
	case []float64: // unboxed array<f64>
		bv, ok := b.([]float64)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i] != bv[i] {
				return false
			}
		}
		return true
	case []int64: // unboxed array<i64>
		bv, ok := b.([]int64)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i] != bv[i] {
				return false
			}
		}
		return true
	case []byte: // unboxed array<u8>
		bv, ok := b.([]byte)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if av[i] != bv[i] {
				return false
			}
		}
		return true
	}
	// user structs reached through an any value: compare field by field so that
	// list/map fields compare by value, as on the other backends
	if ra, rb := reflect.ValueOf(a), reflect.ValueOf(b); ra.IsValid() && rb.IsValid() && ra.Kind() == reflect.Struct && ra.Type() == rb.Type() {
		for i := 0; i < ra.NumField(); i++ {
			if !ra.Type().Field(i).IsExported() {
				continue
			}
			if !vEqual(ra.Field(i).Interface(), rb.Field(i).Interface()) {
				return false
			}
		}
		return true
	}
	return a == b
}

func vCompare(a, b any) int {
	_, aBig := a.(*VBigInt)
	_, aDec := a.(*VDecimal)
	_, bBig := b.(*VBigInt)
	_, bDec := b.(*VDecimal)
	if aBig || aDec || bBig || bDec {
		if _, isF := a.(float64); isF {
			af, bf := vToFloat(a), vToFloat(b)
			if af < bf {
				return -1
			}
			if af > bf {
				return 1
			}
			return 0
		}
		if _, isF := b.(float64); isF {
			af, bf := vToFloat(a), vToFloat(b)
			if af < bf {
				return -1
			}
			if af > bf {
				return 1
			}
			return 0
		}
		ar, aok := vRatOf(a)
		br, bok := vRatOf(b)
		if !aok || !bok {
			vThrowf("cannot compare %s with %s", vTypeName(a), vTypeName(b))
		}
		return ar.Cmp(br)
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			if ai < bi {
				return -1
			}
			if ai > bi {
				return 1
			}
			return 0
		}
	}
	if vIsNum(a) && vIsNum(b) {
		af, bf := vToFloat(a), vToFloat(b)
		if af < bf {
			return -1
		}
		if af > bf {
			return 1
		}
		return 0
	}
	switch av := a.(type) {
	case string:
		if bv, ok := b.(string); ok {
			if av < bv {
				return -1
			}
			if av > bv {
				return 1
			}
			return 0
		}
	case bool:
		if bv, ok := b.(bool); ok {
			ai, bi := 0, 0
			if av {
				ai = 1
			}
			if bv {
				bi = 1
			}
			return ai - bi
		}
	}
	vThrowf("cannot compare %s with %s", vTypeName(a), vTypeName(b))
	return 0
}

func vRatOf(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case int64:
		return big.NewRat(n, 1), true
	case *VBigInt:
		return new(big.Rat).SetInt(n.I), true
	case *VDecimal:
		return new(big.Rat).Set(n.R), true
	case float64:
		return new(big.Rat).SetFloat64(n), true
	}
	return nil, false
}

func vNumOp(op string, a, b any) any {
	if _, isDec := a.(*VDecimal); isDec {
		return pDecimalBinary(op, a, b)
	}
	if _, isDec := b.(*VDecimal); isDec {
		return pDecimalBinary(op, a, b)
	}
	_, aFloat := a.(float64)
	_, bFloat := b.(float64)
	if !aFloat && !bFloat {
		if _, aBig := a.(*VBigInt); aBig {
			return pBigIntBinary(op, a, b)
		}
		if _, bBig := b.(*VBigInt); bBig {
			return pBigIntBinary(op, a, b)
		}
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			switch op {
			case "+":
				return nxAdd(ai, bi)
			case "-":
				return nxSub(ai, bi)
			case "*":
				return nxMul(ai, bi)
			case "/":
				return nxDiv(ai, bi)
			case "%":
				return nxMod(ai, bi)
			case "**":
				if bi < 0 {
					return math.Pow(float64(ai), float64(bi))
				}
				return nxPow(ai, bi)
			}
		}
	}
	if !pIsNumeric(a) || !pIsNumeric(b) {
		vThrowf("operator %s requires numbers, got %s and %s", op, vTypeName(a), vTypeName(b))
	}
	af, bf := vToFloat(a), vToFloat(b)
	switch op {
	case "+":
		return af + bf
	case "-":
		return af - bf
	case "*":
		return af * bf
	case "/":
		return af / bf
	case "%":
		return math.Mod(af, bf)
	case "**":
		return math.Pow(af, bf)
	}
	vThrowf("unknown operator %s", op)
	return nil
}

func vAdd(a, b any) any {
	if as, ok := a.(string); ok {
		if bs, ok := b.(string); ok {
			return as + bs
		}
		vThrowf("cannot add string and %s", vTypeName(b))
	}
	if al, ok := a.(*VList); ok {
		if bl, ok := b.(*VList); ok {
			out := &VList{}
			out.Elems = append(out.Elems, al.Elems...)
			out.Elems = append(out.Elems, bl.Elems...)
			return out
		}
	}
	return vNumOp("+", a, b)
}

func vHashKey(v any) any {
	switch v.(type) {
	case int64, float64, bool, string:
		return v
	}
	vThrowf("unhashable dict key type %s", vTypeName(v))
	return nil
}

func vIndex(c, i any) any {
	c = vUnwrapRef(c)
	pCheckArenaOf(c)
	switch o := c.(type) {
	case []float64: // typed array<f64> struct field
		return pIdxF64(o, i)
	case []int64: // typed array<i64> struct field
		return o[pIdxBounds(len(o), pIdxInt("array", i))]
	case *VRawPtr:
		pCheckArena(o.Buf.arena)
		pos := o.Off + vAsInt64(i)
		if pos < 0 || pos >= int64(len(o.Buf.B)) {
			vThrowf("raw pointer out of bounds (offset %d, len %d)", pos, len(o.Buf.B))
		}
		return int64(o.Buf.B[pos])
	case *VRawBuf:
		pCheckArena(o.arena)
		idx := pIdxInt("bytes", i)
		if idx < 0 {
			idx += int64(len(o.B))
		}
		if idx < 0 || idx >= int64(len(o.B)) {
			vThrowf("bytes index out of range (len %d)", len(o.B))
		}
		return int64(o.B[idx])
	case *VArray:
		idx := pIdxInt("array", i)
		if idx < 0 {
			idx += int64(o.Len())
		}
		if idx < 0 || idx >= int64(o.Len()) {
			vThrowf("array index out of range (len %d)", o.Len())
		}
		if o.Kind == "f64" {
			return o.F[idx]
		}
		return o.I[idx]
	case *VList:
		idx := pIdxInt("list", i)
		if idx < 0 {
			idx += int64(len(o.Elems))
		}
		if idx < 0 || idx >= int64(len(o.Elems)) {
			vThrowf("list index out of range (len %d)", len(o.Elems))
		}
		return o.Elems[idx]
	case string:
		idx := pIdxInt("string", i)
		r := []rune(o)
		if idx < 0 {
			idx += int64(len(r))
		}
		if idx < 0 || idx >= int64(len(r)) {
			vThrowf("string index out of range")
		}
		return string(r[idx])
	case *VDict:
		k := vHashKey(i)
		if v, ok := o.M[k]; ok {
			return v
		}
		return nil
	}
	vThrowf("cannot index %s", vTypeName(c))
	return nil
}

func vSlice(c, lo, hi any) any {
	pCheckArenaOf(c)
	n := 0
	switch o := c.(type) {
	case *VRawBuf:
		n = len(o.B)
	case *VList:
		n = len(o.Elems)
	case string:
		n = len([]rune(o))
	default:
		vThrowf("cannot slice %s", vTypeName(c))
	}
	loI, hiI := 0, n
	if lo != nil {
		loI = int(vAsInt64(lo))
	}
	if hi != nil {
		hiI = int(vAsInt64(hi))
	}
	if loI < 0 {
		loI += n
	}
	if hiI < 0 {
		hiI += n
	}
	if loI < 0 {
		loI = 0
	}
	if hiI > n {
		hiI = n
	}
	if loI > hiI {
		loI = hiI
	}
	switch o := c.(type) {
	case *VList:
		out := &VList{}
		out.Elems = append(out.Elems, o.Elems[loI:hiI]...)
		return out
	case *VRawBuf:
		return &VRawBuf{B: o.B[loI:hiI], arena: o.arena}
	case string:
		return string([]rune(o)[loI:hiI])
	}
	return nil
}

func vSetIndex(c, i, v any) any {
	c = vUnwrapRef(c)
	pCheckArenaOf(c)
	switch o := c.(type) {
	case []float64: // typed array<f64> struct field
		return pSetIdxF64(o, i, v)
	case []int64: // typed array<i64> struct field
		return pSetIdxI64(o, i, v)
	case *VRawPtr:
		pCheckArena(o.Buf.arena)
		pos := o.Off + vAsInt64(i)
		if pos < 0 || pos >= int64(len(o.Buf.B)) {
			vThrowf("raw pointer out of bounds (offset %d, len %d)", pos, len(o.Buf.B))
		}
		o.Buf.B[pos] = byte(vAsInt64(v))
		return int64(o.Buf.B[pos])
	case *VRawBuf:
		pCheckArena(o.arena)
		idx := vAsInt64(i)
		if idx < 0 {
			idx += int64(len(o.B))
		}
		if idx < 0 || idx >= int64(len(o.B)) {
			vThrowf("bytes index out of range (len %d)", len(o.B))
		}
		o.B[idx] = byte(vAsInt64(v))
		return int64(o.B[idx])
	case *VArray:
		idx := vAsInt64(i)
		if idx < 0 {
			idx += int64(o.Len())
		}
		if idx < 0 || idx >= int64(o.Len()) {
			vThrowf("array index out of range (len %d)", o.Len())
		}
		if o.Kind == "f64" {
			o.F[idx] = vToFloat(v)
			return o.F[idx]
		}
		if o.Kind == "u8" {
			o.I[idx] = int64(uint8(vAsInt64(v)))
		} else {
			o.I[idx] = vAsInt64(v)
		}
		return o.I[idx]
	case *VList:
		idx := vAsInt64(i)
		if idx < 0 {
			idx += int64(len(o.Elems))
		}
		if idx < 0 || idx >= int64(len(o.Elems)) {
			vThrowf("list index out of range (len %d)", len(o.Elems))
		}
		o.Elems[idx] = v
		return v
	case *VDict:
		o.M[vHashKey(i)] = v
		return v
	}
	vThrowf("cannot assign index on %s", vTypeName(c))
	return v
}

func vLen(v any) int64 {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case string:
		return int64(len([]rune(t)))
	case *VList:
		return int64(len(t.Elems))
	case *VTuple:
		return int64(len(t.Elems))
	case *VRef:
		return vLen(t.Get())
	case *VDict:
		return int64(len(t.M))
	case *VSet:
		return int64(len(t.M))
	case *VRawBuf:
		pCheckArena(t.arena)
		return int64(len(t.B))
	case []int64:
		return int64(len(t))
	case []float64:
		return int64(len(t))
	case []byte:
		return int64(len(t))
	case *VArray:
		return int64(t.Len())
	}
	vThrowf("len expects string, list, map, set, or array, got %s", vTypeName(v))
	return 0
}

func vSortedKeys(d *VDict) []any {
	pCheckArena(d.arena)
	keys := make([]any, 0, len(d.M))
	for k := range d.M {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return vStr(keys[i]) < vStr(keys[j]) })
	return keys
}

var vIn io.Reader = os.Stdin
var vLineBuf []byte
var vLineMu sync.Mutex

func vReadline() string {
	vLineMu.Lock()
	defer vLineMu.Unlock()
	for {
		if idx := indexByte(vLineBuf, '\n'); idx >= 0 {
			line := string(vLineBuf[:idx])
			vLineBuf = vLineBuf[idx+1:]
			return strings.TrimSuffix(line, "\r")
		}
		chunk := make([]byte, 4096)
		n, err := vIn.Read(chunk)
		if n > 0 {
			vLineBuf = append(vLineBuf, chunk[:n]...)
		}
		if err != nil {
			if len(vLineBuf) > 0 {
				line := string(vLineBuf)
				vLineBuf = nil
				return strings.TrimSuffix(line, "\r")
			}
			return ""
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

func vPrint(args ...any) any {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = vStr(a)
	}
	line := strings.Join(parts, " ")
	pSandboxOutputCheck(len(line) + 1)
	fmt.Fprintln(os.Stdout, line)
	return nil
}

func vEprint(args ...any) any {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = vStr(a)
	}
	line := strings.Join(parts, " ")
	pSandboxOutputCheck(len(line) + 1)
	fmt.Fprintln(os.Stderr, line)
	return nil
}

func vPInt(v any) any {
	switch t := v.(type) {
	case int64:
		return t
	case float64:
		return pF2I(t)
	case bool:
		if t {
			return int64(1)
		}
		return int64(0)
	case *VBigInt:
		if !t.I.IsInt64() {
			vThrowf("integer overflow")
		}
		return t.I.Int64()
	case *VDecimal:
		q := new(big.Int).Quo(t.R.Num(), t.R.Denom())
		if !q.IsInt64() {
			vThrowf("integer overflow")
		}
		return q.Int64()
	case string:
		s := strings.TrimSpace(t)
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return iv
		} else if errors.Is(err, strconv.ErrRange) {
			vThrowf("integer overflow")
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil {
			return pF2I(fv)
		}
		vThrowf("cannot convert %q to int", t)
	}
	vThrowf("cannot convert %s to int", vTypeName(v))
	return nil
}

func vPFloat(v any) any {
	switch t := v.(type) {
	case int64:
		return float64(t)
	case float64:
		return t
	case bool:
		if t {
			return float64(1)
		}
		return float64(0)
	case string:
		if fv, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return fv
		}
		vThrowf("cannot convert %q to float", t)
	}
	vThrowf("cannot convert %s to float", vTypeName(v))
	return nil
}

func vAbs(v any) any {
	switch t := v.(type) {
	case int64:
		if t == math.MinInt64 {
			vThrowf("integer overflow")
		}
		if t < 0 {
			return -t
		}
		return t
	case float64:
		return math.Abs(t)
	case *VBigInt:
		return &VBigInt{I: new(big.Int).Abs(t.I)}
	case *VDecimal:
		return &VDecimal{R: new(big.Rat).Abs(t.R)}
	}
	vThrowf("abs expects a number, got %s", vTypeName(v))
	return nil
}

func vMinMax(isMin bool, args ...any) any {
	if len(args) == 0 {
		vThrowf("min/max expects at least 1 argument")
	}
	var elems []any
	if len(args) == 1 {
		if l, ok := args[0].(*VList); ok {
			elems = l.Elems
		} else {
			elems = args
		}
	} else {
		elems = args
	}
	if len(elems) == 0 {
		vThrowf("min/max of empty list")
	}
	best := elems[0]
	for _, e := range elems[1:] {
		cmp := vCompare(e, best)
		if (isMin && cmp < 0) || (!isMin && cmp > 0) {
			best = e
		}
	}
	return best
}

func vReflectArg(v any, target reflect.Type) (reflect.Value, bool) {
	if target.Kind() == reflect.Interface && target.NumMethod() == 0 {
		if v == nil {
			return reflect.Zero(target), true
		}
		return reflect.ValueOf(v), true
	}
	if v == nil {
		return reflect.Zero(target), true
	}
	rv := reflect.ValueOf(v)
	if rv.Type().AssignableTo(target) {
		return rv, true
	}
	v = vUnwrapRef(v)
	if v == nil {
		return reflect.Zero(target), true
	}
	rv = reflect.ValueOf(v)
	if rv.Type().AssignableTo(target) {
		return rv, true
	}
	if rv.Kind() == reflect.Ptr && !rv.IsNil() && rv.Elem().Type().AssignableTo(target) {
		return rv.Elem(), true
	}
	if target.Kind() == reflect.Ptr && rv.Type().AssignableTo(target.Elem()) {
		pv := reflect.New(target.Elem())
		pv.Elem().Set(rv)
		return pv, true
	}
	switch target.Kind() {
	case reflect.Int64:
		return reflect.ValueOf(vAsInt64(v)), true
	case reflect.Float64:
		return reflect.ValueOf(vAsFloat64(v)), true
	case reflect.String:
		return reflect.ValueOf(vAsString(v)), true
	case reflect.Bool:
		return reflect.ValueOf(vAsBool(v)), true
	}
	if rv.Type().ConvertibleTo(target) {
		return rv.Convert(target), true
	}
	return reflect.Value{}, false
}

func vCall1(fn any, a any) any {
	switch f := fn.(type) {
	case func(any) any:
		return f(a)
	case func(int64) any:
		return f(vAsInt64(a))
	case func(int64) int64:
		return f(vAsInt64(a))
	case func(int64) bool:
		return f(vAsInt64(a))
	case func(int64) float64:
		return f(vAsInt64(a))
	case func(int64) string:
		return f(vAsInt64(a))
	case func(float64) any:
		return f(vAsFloat64(a))
	case func(float64) float64:
		return f(vAsFloat64(a))
	case func(float64) bool:
		return f(vAsFloat64(a))
	case func(float64) int64:
		return f(vAsFloat64(a))
	case func(string) any:
		return f(vAsString(a))
	case func(string) string:
		return f(vAsString(a))
	case func(string) bool:
		return f(vAsString(a))
	case func(string) int64:
		return f(vAsString(a))
	case func(bool) any:
		return f(vAsBool(a))
	case func(bool) bool:
		return f(vAsBool(a))
	case func() any:
		return f()
	}
	if rv := reflect.ValueOf(fn); rv.IsValid() && rv.Kind() == reflect.Func {
		ft := rv.Type()
		if ft.NumIn() == 1 {
			if arg, ok := vReflectArg(a, ft.In(0)); ok {
				res := rv.Call([]reflect.Value{arg})
				if len(res) == 0 {
					return nil
				}
				return res[0].Interface()
			}
		} else if ft.NumIn() == 0 {
			res := rv.Call(nil)
			if len(res) == 0 {
				return nil
			}
			return res[0].Interface()
		}
	}
	vThrowf("cannot call %s", vTypeName(fn))
	return nil
}

func vCall2(fn any, a, b any) any {
	switch f := fn.(type) {
	case func(any, any) any:
		return f(a, b)
	case func(int64, int64) any:
		return f(vAsInt64(a), vAsInt64(b))
	case func(float64, float64) any:
		return f(vAsFloat64(a), vAsFloat64(b))
	case func(string, string) any:
		return f(vAsString(a), vAsString(b))
	}
	if rv := reflect.ValueOf(fn); rv.IsValid() && rv.Kind() == reflect.Func && rv.Type().NumIn() == 2 {
		ft := rv.Type()
		arg0, ok0 := vReflectArg(a, ft.In(0))
		arg1, ok1 := vReflectArg(b, ft.In(1))
		if ok0 && ok1 {
			res := rv.Call([]reflect.Value{arg0, arg1})
			if len(res) == 0 {
				return nil
			}
			return res[0].Interface()
		}
	}
	vThrowf("cannot call %s", vTypeName(fn))
	return nil
}

func vRangeList(args []any, inclusive bool) *VList {
	var start, end, step int64 = 0, 0, 1
	switch len(args) {
	case 1:
		end = vAsInt64(args[0])
	case 2:
		start, end = vAsInt64(args[0]), vAsInt64(args[1])
	case 3:
		start, end, step = vAsInt64(args[0]), vAsInt64(args[1]), vAsInt64(args[2])
	default:
		vThrowf("range expects 1-3 arguments, got %d", len(args))
	}
	if step == 0 {
		vThrowf("range step cannot be zero")
	}
	out := &VList{}
	if step > 0 {
		for i := start; i < end || (inclusive && i == end); i += step {
			out.Elems = append(out.Elems, i)
		}
	} else {
		for i := start; i > end || (inclusive && i == end); i += step {
			out.Elems = append(out.Elems, i)
		}
	}
	return out
}

func vContains(c, item any) bool {
	pCheckArenaOf(c)
	switch t := c.(type) {
	case *VList:
		for _, e := range t.Elems {
			if vEqual(e, item) {
				return true
			}
		}
		return false
	case []int64:
		for _, e := range t {
			if vEqual(e, item) {
				return true
			}
		}
		return false
	case []float64:
		for _, e := range t {
			if vEqual(e, item) {
				return true
			}
		}
		return false
	case []byte:
		for _, e := range t {
			if vEqual(int64(e), item) {
				return true
			}
		}
		return false
	case *VArray:
		for _, e := range t.Elems() {
			if vEqual(e, item) {
				return true
			}
		}
		return false
	case *VDict:
		_, found := t.M[item]
		return found
	case string:
		s, ok := item.(string)
		if !ok {
			vThrowf("'in' for strings requires a string")
		}
		return strings.Contains(t, s)
	case *VSet:
		return t.M[item]
	}
	vThrowf("'in' requires a list, map, or string, got %s", vTypeName(c))
	return false
}

// builtin-style helpers operating on Vanta values
func vMapList(l any, fn any) any {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("map list must be a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	out := &VList{}
	for _, e := range lst.Elems {
		out.Elems = append(out.Elems, vCall1(fn, e))
	}
	return out
}

func vFilterList(l any, fn any) any {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("filter list must be a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	out := &VList{}
	for _, e := range lst.Elems {
		if vTruthy(vCall1(fn, e)) {
			out.Elems = append(out.Elems, e)
		}
	}
	return out
}

func vReduceList(l any, fn any, init any) any {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("reduce list must be a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	acc := init
	for _, e := range lst.Elems {
		acc = vCall2(fn, acc, e)
	}
	return acc
}

func vSortList(l any) {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("sort expects a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	sort.SliceStable(lst.Elems, func(i, j int) bool { return vCompare(lst.Elems[i], lst.Elems[j]) < 0 })
}

func vSortedList(l any) any {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("sorted expects a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	out := &VList{}
	out.Elems = append(out.Elems, lst.Elems...)
	sort.SliceStable(out.Elems, func(i, j int) bool { return vCompare(out.Elems[i], out.Elems[j]) < 0 })
	return out
}

// vMakeChan creates a channel with the given buffer capacity.
func vMakeChan(capacity int64) chan any {
	if capacity < 0 {
		vThrowf("chan capacity must be >= 0")
	}
	return make(chan any, capacity)
}

// vChanSend sends on a channel; sending on a closed channel is a catchable error.
func vChanSend(c chan any, v any) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				vThrowf("send on closed channel")
			}
		}()
		c <- v
	}()
}

// vChanRecv implements a receive (<-ch): receiving from a closed, drained channel is a catchable error.
func vChanRecv(c chan any) any {
	v, ok := <-c
	if !ok {
		vThrowf("receive from closed channel")
	}
	return v
}

func vChanClose(c chan any) {
	func() {
		defer func() {
			if r := recover(); r != nil {
				vThrowf("close of closed channel")
			}
		}()
		close(c)
	}()
}

// vCallMethod dispatches builtin methods (list/string/map/option/result/fiber/chan).
func vCallMethod(recv any, name string, args ...any) any {
	recv = vUnwrapRef(recv)
	pCheckArenaOf(recv)
	switch r := recv.(type) {
	case VCPtr:
		switch name {
		case "addr":
			return r.Addr
		case "is_null":
			return r.Addr == 0
		}
	case chan any:
		if name == "close" && len(args) == 0 {
			vChanClose(r)
			return nil
		}
	case *VList:
		switch name {
		case "push", "append":
			r.Elems = append(r.Elems, args[0])
			return r
		case "pop":
			if len(r.Elems) == 0 {
				return nil
			}
			v := r.Elems[len(r.Elems)-1]
			r.Elems = r.Elems[:len(r.Elems)-1]
			return v
		case "len":
			return int64(len(r.Elems))
		case "map":
			return vMapList(r, args[0])
		case "filter":
			return vFilterList(r, args[0])
		case "reduce":
			return vReduceList(r, args[0], args[1])
		case "sum":
			var total any = int64(0)
			for _, e := range r.Elems {
				total = vNumOp("+", total, e)
			}
			return total
		case "join":
			sep := vAsString(args[0])
			parts := make([]string, len(r.Elems))
			for i, e := range r.Elems {
				parts[i] = vStr(e)
			}
			return strings.Join(parts, sep)
		case "contains":
			return vContains(r, args[0])
		case "index":
			for i, e := range r.Elems {
				if vEqual(e, args[0]) {
					return int64(i)
				}
			}
			return int64(-1)
		case "slice":
			return vSlice(r, args[0], args[1])
		case "reverse":
			out := &VList{}
			for i := len(r.Elems) - 1; i >= 0; i-- {
				out.Elems = append(out.Elems, r.Elems[i])
			}
			return out
		case "sort":
			vSortList(r)
			return r
		case "sorted":
			return vSortedList(r)
		case "first":
			if len(r.Elems) == 0 {
				return nil
			}
			return r.Elems[0]
		case "last":
			if len(r.Elems) == 0 {
				return nil
			}
			return r.Elems[len(r.Elems)-1]
		case "tally":
			counts := make(map[any]int64, 64)
			for _, e := range r.Elems {
				switch e.(type) {
				case int64, string, bool:
					counts[e]++
				default:
					vThrowf("tally() needs int, string or bool elements, got %s", vTypeName(e))
				}
			}
			d := &VDict{M: make(map[any]any, len(counts))}
			for k, n := range counts {
				d.M[k] = n
			}
			return d
		}
	case string:
		switch name {
		case "upper":
			return strings.ToUpper(r)
		case "lower":
			return strings.ToLower(r)
		case "trim":
			return strings.TrimSpace(r)
		case "trim_left", "ltrim":
			return strings.TrimLeft(r, " \t\r\n")
		case "trim_right", "rtrim":
			return strings.TrimRight(r, " \t\r\n")
		case "split":
			out := &VList{}
			for _, p := range strings.Split(r, vAsString(args[0])) {
				out.Elems = append(out.Elems, p)
			}
			return out
		case "join":
			lst := args[0].(*VList)
			parts := make([]string, len(lst.Elems))
			for i, e := range lst.Elems {
				parts[i] = vStr(e)
			}
			return strings.Join(parts, r)
		case "contains":
			return strings.Contains(r, vAsString(args[0]))
		case "starts_with":
			return strings.HasPrefix(r, vAsString(args[0]))
		case "ends_with":
			return strings.HasSuffix(r, vAsString(args[0]))
		case "find":
			return pStrFindRune(r, vAsString(args[0]))
		case "rfind":
			return pStrRFindRune(r, vAsString(args[0]))
		case "count":
			return pStrCountRune(r, vAsString(args[0]))
		case "replace":
			return strings.ReplaceAll(r, vAsString(args[0]), vAsString(args[1]))
		case "len":
			return int64(len([]rune(r)))
		case "chars":
			out := &VList{}
			for _, ch := range r {
				out.Elems = append(out.Elems, string(ch))
			}
			return out
		case "words":
			parts := strings.Fields(r)
			out := &VList{Elems: make([]any, len(parts))}
			for i, p := range parts {
				out.Elems[i] = p
			}
			return out
		case "repeat":
			n := vAsInt64(args[0])
			if n < 0 {
				n = 0
			}
			return strings.Repeat(r, int(n))
		}
	case *VDict:
		switch name {
		case "len":
			return int64(len(r.M))
		case "keys":
			out := &VList{}
			for _, k := range vSortedKeys(r) {
				out.Elems = append(out.Elems, k)
			}
			return out
		case "values":
			out := &VList{}
			for _, k := range vSortedKeys(r) {
				out.Elems = append(out.Elems, r.M[k])
			}
			return out
		case "entries":
			out := &VList{}
			for _, k := range vSortedKeys(r) {
				out.Elems = append(out.Elems, &VTuple{Elems: []any{k, r.M[k]}})
			}
			return out
		case "get":
			if v, ok := r.M[args[0]]; ok {
				return v
			}
			return nil
		case "has":
			_, found := r.M[args[0]]
			return found
		case "delete", "remove":
			if _, found := r.M[args[0]]; found {
				delete(r.M, args[0])
				return true
			}
			return false
		}
	case *VRawPtr:
		bounds := func(off int64, size int64) {
			pCheckArena(r.Buf.arena)
			if off < 0 || off+size > int64(len(r.Buf.B)) {
				vThrowf("raw pointer out of bounds (offset %d, len %d)", off, len(r.Buf.B))
			}
		}
		switch name {
		case "get_u8":
			bounds(r.Off, 1)
			return int64(r.Buf.B[r.Off])
		case "set_u8":
			bounds(r.Off, 1)
			r.Buf.B[r.Off] = byte(vAsInt64(args[0]))
			return int64(r.Buf.B[r.Off])
		case "get_u32":
			bounds(r.Off, 4)
			var v uint32
			for k := 0; k < 4; k++ {
				v |= uint32(r.Buf.B[r.Off+int64(k)]) << uint(8*k)
			}
			return int64(v)
		case "set_u32":
			bounds(r.Off, 4)
			uv := uint32(vAsInt64(args[0]))
			for k := 0; k < 4; k++ {
				r.Buf.B[r.Off+int64(k)] = byte(uv >> uint(8*k))
			}
			return int64(uv)
		case "get_f64":
			bounds(r.Off, 8)
			var bits uint64
			for k := 0; k < 8; k++ {
				bits |= uint64(r.Buf.B[r.Off+int64(k)]) << uint(8*k)
			}
			return math.Float64frombits(bits)
		case "set_f64":
			bounds(r.Off, 8)
			bits := math.Float64bits(vAsFloat64(args[0]))
			for k := 0; k < 8; k++ {
				r.Buf.B[r.Off+int64(k)] = byte(bits >> uint(8*k))
			}
			return vAsFloat64(args[0])
		case "add":
			return &VRawPtr{Buf: r.Buf, Off: r.Off + vAsInt64(args[0])}
		case "offset":
			return r.Off
		case "base":
			return r.Buf
		case "remaining":
			return int64(len(r.Buf.B)) - r.Off
		}
	case *VRawBuf:
		checkBounds := func(i int64, need int64) {
			if i < 0 || i+need > int64(len(r.B)) {
				vThrowf("bytes index out of range (len %d)", len(r.B))
			}
		}
		switch name {
		case "len":
			return int64(len(r.B))
		case "get":
			idx := vAsInt64(args[0])
			checkBounds(idx, 1)
			return int64(r.B[idx])
		case "set":
			idx := vAsInt64(args[0])
			checkBounds(idx, 1)
			r.B[idx] = byte(vAsInt64(args[1]))
			return int64(r.B[idx])
		case "u16_at":
			idx := vAsInt64(args[0])
			checkBounds(idx, 2)
			return int64(uint16(r.B[idx]) | uint16(r.B[idx+1])<<8)
		case "u32_at":
			idx := vAsInt64(args[0])
			checkBounds(idx, 4)
			return int64(uint32(r.B[idx]) | uint32(r.B[idx+1])<<8 | uint32(r.B[idx+2])<<16 | uint32(r.B[idx+3])<<24)
		case "u64_at":
			idx := vAsInt64(args[0])
			checkBounds(idx, 8)
			var v uint64
			for k := 0; k < 8; k++ {
				v |= uint64(r.B[idx+int64(k)]) << uint(8*k)
			}
			return int64(v)
		case "f64_at":
			idx := vAsInt64(args[0])
			checkBounds(idx, 8)
			var bits uint64
			for k := 0; k < 8; k++ {
				bits |= uint64(r.B[idx+int64(k)]) << uint(8*k)
			}
			return math.Float64frombits(bits)
		case "put_u16":
			idx := vAsInt64(args[0])
			checkBounds(idx, 2)
			v := uint64(vAsInt64(args[1]))
			r.B[idx] = byte(v)
			r.B[idx+1] = byte(v >> 8)
			return int64(v)
		case "put_u32":
			idx := vAsInt64(args[0])
			checkBounds(idx, 4)
			v := uint64(vAsInt64(args[1]))
			for k := 0; k < 4; k++ {
				r.B[idx+int64(k)] = byte(v >> uint(8*k))
			}
			return int64(v)
		case "put_u64":
			idx := vAsInt64(args[0])
			checkBounds(idx, 8)
			v := uint64(vAsInt64(args[1]))
			for k := 0; k < 8; k++ {
				r.B[idx+int64(k)] = byte(v >> uint(8*k))
			}
			return int64(v)
		case "put_f64":
			idx := vAsInt64(args[0])
			checkBounds(idx, 8)
			bits := math.Float64bits(vAsFloat64(args[1]))
			for k := 0; k < 8; k++ {
				r.B[idx+int64(k)] = byte(bits >> uint(8*k))
			}
			return vAsFloat64(args[1])
		case "slice":
			return vSlice(r, args[0], args[1])
		case "to_string":
			return string(r.B)
		case "append_str":
			r.B = append(r.B, vAsString(args[0])...)
			return r
		}
	case *VArray:
		switch name {
		case "len":
			return int64(r.Len())
		case "get":
			idx := vAsInt64(args[0])
			if idx < 0 {
				idx += int64(r.Len())
			}
			if idx < 0 || idx >= int64(r.Len()) {
				vThrowf("array index out of range (len %d)", r.Len())
			}
			if r.Kind == "f64" {
				return r.F[idx]
			}
			return r.I[idx]
		case "set":
			idx := vAsInt64(args[0])
			if idx < 0 {
				idx += int64(r.Len())
			}
			if idx < 0 || idx >= int64(r.Len()) {
				vThrowf("array index out of range (len %d)", r.Len())
			}
			if r.Kind == "f64" {
				r.F[idx] = vToFloat(args[1])
				return r.F[idx]
			}
			if r.Kind == "u8" {
				r.I[idx] = int64(uint8(vAsInt64(args[1])))
			} else {
				r.I[idx] = vAsInt64(args[1])
			}
			return r.I[idx]
		case "push":
			if r.Fixed > 0 {
				vThrowf("cannot push to fixed-size array")
			}
			if r.Kind == "f64" {
				r.F = append(r.F, vToFloat(args[0]))
			} else if r.Kind == "u8" {
				r.I = append(r.I, int64(uint8(vAsInt64(args[0]))))
			} else {
				r.I = append(r.I, vAsInt64(args[0]))
			}
			return r
		case "sum":
			if r.Kind == "f64" {
				t := float64(0)
				for _, f := range r.F {
					t += f
				}
				return t
			}
			t := int64(0)
			for _, v := range r.I {
				t += v
			}
			return t
		case "min", "max":
			elems := r.Elems()
			if len(elems) == 0 {
				vThrowf("%s of empty array", name)
			}
			best := elems[0]
			for _, e := range elems[1:] {
				cmp := vCompare(e, best)
				if (name == "min" && cmp < 0) || (name == "max" && cmp > 0) {
					best = e
				}
			}
			return best
		case "to_list":
			out := vNewList()
			out.Elems = append(out.Elems, r.Elems()...)
			return out
		}
	case *VSet:
		switch name {
		case "add":
			r.add(args[0])
			return r
		case "remove":
			if r.M[args[0]] {
				delete(r.M, args[0])
				for i, e := range r.Order {
					if e == args[0] {
						r.Order = append(r.Order[:i], r.Order[i+1:]...)
						break
					}
				}
				return true
			}
			return false
		case "has", "contains":
			return r.M[args[0]]
		case "len":
			return int64(len(r.M))
		case "is_empty":
			return len(r.M) == 0
		case "clear":
			r.M = map[any]bool{}
			r.Order = nil
			return r
		case "union":
			out := vNewSet()
			for _, e := range r.Order {
				out.add(e)
			}
			for _, e := range args[0].(*VSet).Order {
				out.add(e)
			}
			return out
		case "intersect":
			out := vNewSet()
			for _, e := range r.Order {
				if args[0].(*VSet).M[e] {
					out.add(e)
				}
			}
			return out
		case "difference":
			out := vNewSet()
			for _, e := range r.Order {
				if !args[0].(*VSet).M[e] {
					out.add(e)
				}
			}
			return out
		case "to_list":
			out := vNewList()
			out.Elems = append(out.Elems, r.Order...)
			return out
		}
	case *VRegex:
		switch name {
		case "match":
			return r.Re.MatchString(vAsString(args[0]))
		case "find":
			m := r.Re.FindString(vAsString(args[0]))
			if m == "" && !r.Re.MatchString(vAsString(args[0])) {
				return nil
			}
			return m
		case "find_all":
			out := vNewList()
			for _, m := range r.Re.FindAllString(vAsString(args[0]), -1) {
				out.Elems = append(out.Elems, m)
			}
			return out
		case "groups":
			m := r.Re.FindStringSubmatch(vAsString(args[0]))
			if m == nil {
				return nil
			}
			out := vNewList()
			for _, g := range m {
				out.Elems = append(out.Elems, g)
			}
			return out
		case "replace":
			return r.Re.ReplaceAllString(vAsString(args[0]), vAsString(args[1]))
		case "split":
			out := vNewList()
			for _, p := range r.Re.Split(vAsString(args[0]), -1) {
				out.Elems = append(out.Elems, p)
			}
			return out
		}
	case *VDatetime:
		switch name {
		case "format":
			return r.T.Format(pStrftimeLayout(vAsString(args[0])))
		case "timestamp":
			return float64(r.T.UnixNano()) / 1e9
		case "weekday":
			return int64(r.T.Weekday())
		case "add_seconds":
			return &VDatetime{T: r.T.Add(time.Duration(vAsFloat64(args[0]) * float64(time.Second)))}
		case "add_days":
			return &VDatetime{T: r.T.AddDate(0, 0, int(vAsInt64(args[0])))}
		case "add_minutes":
			return &VDatetime{T: r.T.Add(time.Duration(vAsFloat64(args[0]) * float64(time.Minute)))}
		case "add_hours":
			return &VDatetime{T: r.T.Add(time.Duration(vAsFloat64(args[0]) * float64(time.Hour)))}
		case "sub_seconds":
			return &VDatetime{T: r.T.Add(time.Duration(-vAsFloat64(args[0]) * float64(time.Second)))}
		case "sub_minutes":
			return &VDatetime{T: r.T.Add(time.Duration(-vAsFloat64(args[0]) * float64(time.Minute)))}
		case "sub_hours":
			return &VDatetime{T: r.T.Add(time.Duration(-vAsFloat64(args[0]) * float64(time.Hour)))}
		case "sub_days":
			return &VDatetime{T: r.T.AddDate(0, 0, int(-vAsInt64(args[0])))}
		case "diff_seconds":
			other, ok := args[0].(*VDatetime)
			if !ok {
				vThrowf("diff_seconds argument must be a datetime, got %s", vTypeName(args[0]))
			}
			return pDiffSeconds(r, other)
		case "format_rfc3339":
			return r.T.Format(time.RFC3339)
		}
	case *VBigInt:
		switch name {
		case "to_int":
			if !r.I.IsInt64() {
				vThrowf("integer overflow")
			}
			return r.I.Int64()
		case "abs":
			return &VBigInt{I: new(big.Int).Abs(r.I)}
		}
	case *VDecimal:
		switch name {
		case "to_int":
			q := new(big.Int).Quo(r.R.Num(), r.R.Denom())
			if !q.IsInt64() {
				vThrowf("integer overflow")
			}
			return q.Int64()
		case "abs":
			return &VDecimal{R: new(big.Rat).Abs(r.R)}
		}
	case *VArena:
		switch name {
		case "alloc":
			if r.Freed {
				vThrowf("allocation from freed arena")
			}
			v := args[0]
			switch t := v.(type) {
			case interface{ setArena(*VArena) }:
				t.setArena(r)
			case *VList:
				t.arena = r
			case *VDict:
				t.arena = r
			case *VArray:
				t.arena = r
			case *VSet:
				t.arena = r
			case *VRawBuf:
				t.arena = r
			default:
				vThrowf("arena.alloc expects a heap value, got %s", vTypeName(v))
			}
			r.items = append(r.items, v)
			return v
		case "free":
			r.Freed = true
			r.items = nil
			return nil
		}
	case *VGenerator:
		switch name {
		case "next":
			val, ok := pGenNext(r)
			if !ok {
				return nil
			}
			return val
		case "close":
			r.Close()
			return nil
		}
	case *VListener:
		switch name {
		case "accept":
			c, err := r.L.Accept()
			if err != nil {
				vThrowf("accept: %v", err)
			}
			return &VConn{C: c, R: bufio.NewReader(c)}
		case "addr":
			return r.L.Addr().String()
		case "close":
			r.L.Close()
			return nil
		}
	case *VConn:
		switch name {
		case "read":
			n := vAsInt64(args[0])
			if n <= 0 {
				n = 1
			}
			buf := make([]byte, n)
			nr, _ := r.C.Read(buf)
			return string(buf[:nr])
		case "read_line":
			line, _ := r.R.ReadString('\n')
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			return line
		case "write":
			nw, err := io.WriteString(r.C, vAsString(args[0]))
			if err != nil {
				vThrowf("write: %v", err)
			}
			return int64(nw)
		case "close":
			r.C.Close()
			return nil
		}
	case *VHTTPServer:
		switch name {
		case "addr":
			return r.Addr
		case "close":
			r.Srv.Close()
			if r.wg != nil {
				r.wg.Wait()
			}
			return nil
		}
	case VOption:
		switch name {
		case "unwrap", "unwrap_or", "is_some", "is_none", "map":
			return vOptMethod(r, name, args...)
		}
	case nil:
		switch name {
		case "unwrap", "unwrap_or", "is_some", "is_none", "map":
			return vOptMethod(nil, name, args...)
		}
	case VResult:
		switch name {
		case "unwrap":
			if !r.Ok {
				panic(pThrowUser(r.Val))
			}
			return r.Val
		case "is_ok":
			return r.Ok
		case "is_err":
			return !r.Ok
		}
	case *VFiber:
		switch name {
		case "join", "await", "wait":
			return vFiberJoin(r)
		case "done":
			return r.isDone()
		}
	}
	// reflect dispatch for generated struct values (interface receivers)
	if rv := reflect.ValueOf(recv); rv.IsValid() {
		m := rv.MethodByName(name)
		if !m.IsValid() && len(name) > 0 {
			// generated Go methods are exported (capitalized)
			capName := strings.ToUpper(name[:1]) + name[1:]
			m = rv.MethodByName(capName)
		}
		if m.IsValid() {
			mt := m.Type()
			var in []reflect.Value
			for i, a := range args {
				var pt reflect.Type
				if i < mt.NumIn() {
					pt = mt.In(i)
				} else if mt.IsVariadic() {
					pt = mt.In(mt.NumIn() - 1)
				} else {
					break
				}
				if a == nil {
					in = append(in, reflect.Zero(pt))
					continue
				}
				av := reflect.ValueOf(&a).Elem()
				if av.Type().AssignableTo(pt) {
					in = append(in, av)
				} else if av.Type().ConvertibleTo(pt) {
					in = append(in, av.Convert(pt))
				} else {
					vThrowf("argument %d: cannot convert %s to %s", i+1, av.Type(), pt)
				}
			}
			out := m.Call(in)
			if len(out) == 0 {
				return nil
			}
			return out[0].Interface()
		}
	}
	vThrowf("%s has no method '%s'", vTypeName(recv), name)
	return nil
}

type VFiber struct {
	done   chan struct{}
	result any
	err    any
}

func (f *VFiber) isDone() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

func vSpawn(fn func() any) *VFiber {
	f := &VFiber{done: make(chan struct{})}
	go func() {
		defer close(f.done)
		defer func() {
			if r := recover(); r != nil {
				if ve, ok := r.(VThrow); ok {
					f.err = ve.Val
				} else {
					f.err = pPanicMsg(r)
				}
			}
		}()
		f.result = fn()
	}()
	return f
}

func vFiberJoin(f *VFiber) any {
	<-f.done
	if f.err != nil {
		panic(VThrow{Val: f.err})
	}
	return f.result
}

func vIsSome(v any) bool    { return vOptNorm(v) != nil }
func vUnwrapSome(v any) any { return vOptNorm(v) }
func vIsOk(v any) bool {
	r, ok := v.(VResult)
	return ok && r.Ok
}
func vIsErr(v any) bool {
	r, ok := v.(VResult)
	return ok && !r.Ok
}
func vUnwrapOk(v any) any  { return v.(VResult).Val }
func vUnwrapErr(v any) any { return v.(VResult).Val }
func vIsList(v any) bool {
	_, ok := v.(*VList)
	return ok
}

// stdlib modules ---------------------------------------------------------

var vRng = rand.New(rand.NewPCG(0x9e3779b97f4a7c15, 0xbf58476d1ce4e5b9))

func pMathSqrt(v any) any    { return math.Sqrt(vAsFloat64(v)) }
func pMathFloor(v any) any   { return pF2I(math.Floor(vAsFloat64(v))) }
func pMathCeil(v any) any    { return pF2I(math.Ceil(vAsFloat64(v))) }
func pMathRound(v any) any   { return pF2I(math.Round(vAsFloat64(v))) }

// pF2I: checked float -> int64 conversion (errors on NaN, Inf, and out-of-range).
func pF2I(f float64) int64 {
	switch {
	case f != f:
		vThrowf("cannot convert NaN to int")
	case math.IsInf(f, 0):
		vThrowf("cannot convert inf to int")
	case f >= 9223372036854775808.0 || f < -9223372036854775808.0:
		vThrowf("integer overflow")
	}
	return int64(f)
}
func pMathPow(a, b any) any  { return math.Pow(vAsFloat64(a), vAsFloat64(b)) }
func pMathAtan2(a, b any) any { return math.Atan2(vAsFloat64(a), vAsFloat64(b)) }
func pMathSin(v any) any     { return math.Sin(vAsFloat64(v)) }
func pMathCos(v any) any     { return math.Cos(vAsFloat64(v)) }
func pMathTan(v any) any     { return math.Tan(vAsFloat64(v)) }
func pMathExp(v any) any     { return math.Exp(vAsFloat64(v)) }
func pMathTanh(v any) any    { return math.Tanh(vAsFloat64(v)) }
func pMathSinh(v any) any    { return math.Sinh(vAsFloat64(v)) }
func pMathCosh(v any) any    { return math.Cosh(vAsFloat64(v)) }
func pMathLog(v any) any     { return math.Log(vAsFloat64(v)) }
func pMathLog10(v any) any   { return math.Log10(vAsFloat64(v)) }

func pStringsUpper(v any) any { return strings.ToUpper(vAsString(v)) }
func pStringsLower(v any) any { return strings.ToLower(vAsString(v)) }
func pStringsTrim(v any) any  { return strings.TrimSpace(vAsString(v)) }
func pStringsTrimLeft(v any) any {
	return strings.TrimLeft(vAsString(v), " \t\r\n")
}
func pStringsTrimRight(v any) any {
	return strings.TrimRight(vAsString(v), " \t\r\n")
}
func pStringsReverse(v any) any {
	r := []rune(vAsString(v))
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}
func pStringsSplit(s, sep any) any {
	out := vNewList()
	for _, p := range strings.Split(vAsString(s), vAsString(sep)) {
		out.Elems = append(out.Elems, p)
	}
	return out
}
func pStringsJoin(l, sep any) any {
	lst := l.(*VList)
	parts := make([]string, len(lst.Elems))
	for i, e := range lst.Elems {
		parts[i] = vStr(e)
	}
	return strings.Join(parts, vAsString(sep))
}
func pStringsContains(s, sub any) any {
	return strings.Contains(vAsString(s), vAsString(sub))
}

// pStrFindRune / pStrRFindRune / pStrCountRune mirror the interpreter's
// string.find / rfind / count: Go strings semantics, rune indexes.
func pRuneIndexOfByte(s string, byteIdx int) int64 {
	if byteIdx < 0 {
		return -1
	}
	return int64(utf8.RuneCountInString(s[:byteIdx]))
}
func pStrFindRune(s, sub string) int64 {
	return pRuneIndexOfByte(s, strings.Index(s, sub))
}
func pStrRFindRune(s, sub string) int64 {
	return pRuneIndexOfByte(s, strings.LastIndex(s, sub))
}
func pStrCountRune(s, sub string) int64 {
	if sub == "" {
		return int64(utf8.RuneCountInString(s)) + 1
	}
	return int64(strings.Count(s, sub))
}
func pStringsFind(s, sub any) any {
	return pStrFindRune(vAsString(s), vAsString(sub))
}
func pStringsRFind(s, sub any) any {
	return pStrRFindRune(vAsString(s), vAsString(sub))
}
func pStringsCount(s, sub any) any {
	return pStrCountRune(vAsString(s), vAsString(sub))
}
func pStringsStartsWith(s, p any) any {
	return strings.HasPrefix(vAsString(s), vAsString(p))
}
func pStringsEndsWith(s, p any) any {
	return strings.HasSuffix(vAsString(s), vAsString(p))
}
func pStringsReplace(s, o, n any) any {
	return strings.ReplaceAll(vAsString(s), vAsString(o), vAsString(n))
}
func pStringsRepeat(s, c any) any {
	n := vAsInt64(c)
	if n < 0 {
		n = 0
	}
	return strings.Repeat(vAsString(s), int(n))
}

func pJSONParse(s any) any {
	var raw any
	if err := json.Unmarshal([]byte(vAsString(s)), &raw); err != nil {
		vThrowf("json.parse: %v", err)
	}
	return vJSONToValue(raw)
}
func pJSONStringify(v any) any {
	enc, err := vJSONFromValue(v)
	if err != nil {
		panic(VThrow{Val: err.Error()})
	}
	b, err := json.Marshal(enc)
	if err != nil {
		vThrowf("json.stringify: %v", err)
	}
	return string(b)
}
func vJSONToValue(raw any) any {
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
	case []any:
		l := vNewList()
		for _, e := range t {
			l.Elems = append(l.Elems, vJSONToValue(e))
		}
		return l
	case map[string]any:
		d := vNewDict()
		for k, v := range t {
			d.M[k] = vJSONToValue(v)
		}
		return d
	}
	return nil
}
func vJSONFromValue(v any) (any, error) {
	switch t := v.(type) {
	case nil, bool, int64, float64, string:
		return t, nil
	case *VList:
		out := make([]any, len(t.Elems))
		for i, e := range t.Elems {
			enc, err := vJSONFromValue(e)
			if err != nil {
				return nil, err
			}
			out[i] = enc
		}
		return out, nil
	case *VDict:
		out := map[string]any{}
		for k, val := range t.M {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("json.stringify requires string map keys, got %s", vTypeName(k))
			}
			enc, err := vJSONFromValue(val)
			if err != nil {
				return nil, err
			}
			out[ks] = enc
		}
		return out, nil
	case VOption:
		if !t.Some {
			return nil, nil
		}
		return vJSONFromValue(t.Val)
	case VResult:
		enc, err := vJSONFromValue(t.Val)
		if err != nil {
			return nil, err
		}
		if t.Ok {
			return map[string]any{"Ok": enc}, nil
		}
		return map[string]any{"Err": enc}, nil
	case vFieldLister:
		names, vals := t.vFieldList()
		out := map[string]any{}
		for i, f := range vals {
			enc, err := vJSONFromValue(f)
			if err != nil {
				return nil, err
			}
			out[names[i]] = enc
		}
		return out, nil
	}
	return nil, fmt.Errorf("json.stringify cannot encode %s", vTypeName(v))
}

// Sandbox permission globals for --native --sandbox builds: generated
// main() sets them from the build flags. Zero values (the default) mean
// unrestricted, matching builds without the sandbox flags.
var pSandboxNoNet, pSandboxNoProc, pSandboxNoWrite bool

func pSandboxNetCheck() {
	if pSandboxNoNet {
		vThrowf("sandbox: network access denied")
	}
}
func pSandboxProcCheck() {
	if pSandboxNoProc {
		vThrowf("sandbox: process execution denied")
	}
}
func pSandboxWriteCheck() {
	if pSandboxNoWrite {
		vThrowf("sandbox: filesystem write denied")
	}
}

var pSandboxOutputLimit int64
var pSandboxOutBytes int64

func pSandboxOutputCheck(n int) {
	if pSandboxOutputLimit <= 0 {
		return
	}
	pSandboxOutBytes += int64(n)
	if pSandboxOutBytes > pSandboxOutputLimit {
		fmt.Fprintln(os.Stderr, "sandbox: output limit exceeded")
		os.Exit(1)
	}
}

func pIOReadFile(p any) any {
	b, err := os.ReadFile(vAsString(p))
	if err != nil {
		vThrowf("io.read_file: %v", err)
	}
	return string(b)
}
func pIOWriteFile(p, data any) any {
	pSandboxWriteCheck()
	if err := os.WriteFile(vAsString(p), []byte(vAsString(data)), 0644); err != nil {
		vThrowf("io.write_file: %v", err)
	}
	return nil
}
func pOSGetenv(n any) any { return os.Getenv(vAsString(n)) }
func pOSEnv() any {
	d := vNewDict()
	for _, kv := range os.Environ() {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 {
			d.M[parts[0]] = parts[1]
		}
	}
	return d
}
func pOSCwd() any {
	wd, err := os.Getwd()
	if err != nil {
		vThrowf("os.cwd: %v", err)
	}
	return wd
}
func pTimeNow() any { return float64(time.Now().UnixNano()) / 1e9 }
func pTimeSleep(v any) any {
	time.Sleep(time.Duration(vAsFloat64(v) * float64(time.Second)))
	return nil
}
func pRandomRand() any { return vRng.Float64() }
func pRandomRandint(a, b any) any {
	lo, hi := vAsInt64(a), vAsInt64(b)
	if hi < lo {
		vThrowf("randint: max < min")
	}
	return lo + vRng.Int64N(hi-lo+1)
}
func pRandomSeed(n any) any {
	s := vAsInt64(n)
	*vRng = *rand.New(rand.NewPCG(uint64(s), uint64(s)^0xa0761d6478bd642f))
	return nil
}
func pRandomChoice(v any) any {
	lst := v.(*VList)
	if len(lst.Elems) == 0 {
		vThrowf("choice from empty list")
	}
	return lst.Elems[vRng.IntN(len(lst.Elems))]
}
func pRandomShuffle(v any) any {
	lst := v.(*VList)
	vRng.Shuffle(len(lst.Elems), func(i, j int) { lst.Elems[i], lst.Elems[j] = lst.Elems[j], lst.Elems[i] })
	return lst
}

func vNeg(v any) any {
	switch n := v.(type) {
	case int64:
		return nxNeg(n)
	case float64:
		return -n
	case *VBigInt:
		return &VBigInt{I: new(big.Int).Neg(n.I)}
	case *VDecimal:
		return &VDecimal{R: new(big.Rat).Neg(n.R)}
	}
	vThrowf("cannot negate %s", vTypeName(v))
	return nil
}

func vAssert[T any](v any) T {
	if t, ok := v.(T); ok {
		return t
	}
	vThrowf("type assertion failed: expected %T, got %s", *new(T), vTypeName(v))
	var zero T
	return zero
}

func vSumList(v any) any {
	lst, ok := v.(*VList)
	if !ok {
		vThrowf("sum expects a list, got %s", vTypeName(v))
	}
	pCheckArena(lst.arena)
	var total any = int64(0)
	for _, e := range lst.Elems {
		total = vNumOp("+", total, e)
	}
	return total
}

func vKeysOf(v any) any {
	d, ok := v.(*VDict)
	if !ok {
		vThrowf("keys expects a map, got %s", vTypeName(v))
	}
	pCheckArena(d.arena)
	out := vNewList()
	for _, k := range vSortedKeys(d) {
		out.Elems = append(out.Elems, k)
	}
	return out
}

func vValuesOf(v any) any {
	d, ok := v.(*VDict)
	if !ok {
		vThrowf("values expects a map, got %s", vTypeName(v))
	}
	pCheckArena(d.arena)
	out := vNewList()
	for _, k := range vSortedKeys(d) {
		out.Elems = append(out.Elems, d.M[k])
	}
	return out
}

func vJoinList(l any, sep any) any {
	lst, ok := l.(*VList)
	if !ok {
		vThrowf("join expects a list, got %s", vTypeName(l))
	}
	pCheckArena(lst.arena)
	parts := make([]string, len(lst.Elems))
	for i, e := range lst.Elems {
		parts[i] = vStr(e)
	}
	return strings.Join(parts, vAsString(sep))
}

func vSplitStr(s, sep any) any {
	out := vNewList()
	for _, p := range strings.Split(vAsString(s), vAsString(sep)) {
		out.Elems = append(out.Elems, p)
	}
	return out
}

// vCall invokes a function value of unknown signature via reflection,
// converting arguments where assignable/convertible.
func vCall(fn any, args ...any) any {
	fv := reflect.ValueOf(fn)
	if !fv.IsValid() || fv.Kind() != reflect.Func {
		vThrowf("cannot call %s", vTypeName(fn))
	}
	ft := fv.Type()
	var in []reflect.Value
	for i, a := range args {
		var pt reflect.Type
		if i < ft.NumIn() {
			pt = ft.In(i)
		} else if ft.IsVariadic() {
			pt = ft.In(ft.NumIn() - 1)
		} else {
			vThrowf("wrong number of arguments")
		}
		if a == nil {
			in = append(in, reflect.Zero(pt))
			continue
		}
		av := reflect.ValueOf(a)
		if av.Type().AssignableTo(pt) {
			in = append(in, av)
		} else if av.Type().ConvertibleTo(pt) {
			in = append(in, av.Convert(pt))
		} else {
			vThrowf("argument %d: cannot convert %s to %s", i+1, av.Type(), pt)
		}
	}
	out := fv.Call(in)
	if len(out) == 0 {
		return nil
	}
	return out[0].Interface()
}

func vBitOp(op string, a, b any) any {
	ai, aok := a.(int64)
	bi, bok := b.(int64)
	if !aok || !bok {
		vThrowf("operator %s requires int operands, got %s and %s", op, vTypeName(a), vTypeName(b))
	}
	switch op {
	case "&":
		return ai & bi
	case "|":
		return ai | bi
	case "^":
		return ai ^ bi
	case "<<":
		return nxShl(ai, bi)
	case ">>":
		return nxShr(ai, bi)
	}
	vThrowf("unknown bitwise operator %s", op)
	return nil
}

func vBitNot(v any) any {
	if ai, ok := v.(int64); ok {
		return ^ai
	}
	vThrowf("operator ~ requires an int operand, got %s", vTypeName(v))
	return nil
}

func pWrapInt(x any, bits int64, unsigned bool) int64 {
	iv := vPInt(x).(int64)
	// vAsInt64 via string conversion fallback: mirror int() semantics
	switch bits {
	case 8:
		if unsigned {
			return int64(uint8(iv))
		}
		return int64(int8(iv))
	case 16:
		if unsigned {
			return int64(uint16(iv))
		}
		return int64(int16(iv))
	case 32:
		if unsigned {
			return int64(uint32(iv))
		}
		return int64(int32(iv))
	}
	return iv
}

func pMakeSet(args ...any) any {
	st := vNewSet()
	addOne := func(v any) {
		switch v.(type) {
		case int64, float64, bool, string:
		default:
			vThrowf("unhashable set element type %s", vTypeName(v))
		}
		st.add(v)
	}
	if len(args) == 1 {
		if l, ok := args[0].(*VList); ok {
			for _, e := range l.Elems {
				addOne(e)
			}
			return st
		}
	}
	for _, a := range args {
		addOne(a)
	}
	return st
}

func pStrftimeLayout(f string) string {
	out := f
	for _, r := range [][2]string{{"%Y", "2006"}, {"%m", "01"}, {"%d", "02"}, {"%H", "15"}, {"%M", "04"}, {"%S", "05"}} {
		out = strings.ReplaceAll(out, r[0], r[1])
	}
	return out
}

func pDTNow() any { return &VDatetime{T: time.Now()} }
func pDTFromTimestamp(v any) any {
	f := vAsFloat64(v)
	sec := int64(f)
	nsec := int64((f - float64(sec)) * 1e9)
	return &VDatetime{T: time.Unix(sec, nsec)}
}
func pDTParse(s, f any) any {
	tm, err := time.ParseInLocation(pStrftimeLayout(vAsString(f)), vAsString(s), time.Local)
	if err != nil {
		vThrowf("datetime.parse: %v", err)
	}
	return &VDatetime{T: tm}
}
func pDTParseRFC3339(s any) any {
	tm, err := time.Parse(time.RFC3339, vAsString(s))
	if err != nil {
		vThrowf("datetime.parse_rfc3339: %v", err)
	}
	return &VDatetime{T: tm}
}
func pDiffSeconds(a, b *VDatetime) float64 {
	return float64(a.T.Unix()-b.T.Unix()) + float64(a.T.Nanosecond()-b.T.Nanosecond())/1e9
}

type vFieldGetter interface {
	vGetField(string) (any, bool)
}

func pRunDropsTo(s *[]func(), mark int) {
	for len(*s) > mark {
		fn := (*s)[len(*s)-1]
		*s = (*s)[:len(*s)-1]
		if fn != nil {
			fn()
		}
	}
}

func pRunDrops(s *[]func()) { pRunDropsTo(s, 0) }

func vGetProp(v any, name string) any {
	v = vUnwrapRef(v)
	pCheckArenaOf(v)
	if rq, ok := v.(*VHTTPRequest); ok {
		switch name {
		case "method":
			return rq.Method
		case "path":
			return rq.Path
		case "headers":
			return rq.Headers
		case "body":
			return rq.Body
		}
	}
	if rp, ok := v.(*VHTTPResponse); ok {
		switch name {
		case "status":
			return rp.Status
		case "headers":
			return rp.Headers
		case "body":
			return rp.Body
		case "proto":
			return rp.Proto
		}
	}
	if dt, ok := v.(*VDatetime); ok {
		switch name {
		case "year":
			return int64(dt.T.Year())
		case "month":
			return int64(dt.T.Month())
		case "day":
			return int64(dt.T.Day())
		case "hour":
			return int64(dt.T.Hour())
		case "minute":
			return int64(dt.T.Minute())
		case "second":
			return int64(dt.T.Second())
		}
	}
	if fg, ok := v.(vFieldGetter); ok {
		if val, found := fg.vGetField(name); found {
			return val
		}
	}
	if tp, ok := v.(*VTuple); ok {
		if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(tp.Elems) {
			return tp.Elems[idx]
		}
	}
	if sn, ok := v.(vStructNamer); ok {
		vThrowf("struct %s has no field or method '%s'", sn.vStructName(), name)
	}
	if _, ok := v.(*VTuple); ok {
		vThrowf("tuple has no field '%s'", name)
	}
	vThrowf("%s has no field or method '%s'", vTypeName(v), name)
	return nil
}

type VRegex struct{ Re *regexp.Regexp }

func pReCompile(pat any) any {
	re, err := regexp.Compile(vAsString(pat))
	if err != nil {
		vThrowf("invalid regex: %v", err)
	}
	return &VRegex{Re: re}
}
func pReMatch(pat, s any) any {
	re := pReCompile(pat).(*VRegex)
	return re.Re.MatchString(vAsString(s))
}
func pReFind(pat, s any) any {
	re := pReCompile(pat).(*VRegex)
	str := vAsString(s)
	m := re.Re.FindString(str)
	if m == "" && !re.Re.MatchString(str) {
		return nil
	}
	return m
}
func pReFindAll(pat, s any) any {
	re := pReCompile(pat).(*VRegex)
	out := vNewList()
	for _, m := range re.Re.FindAllString(vAsString(s), -1) {
		out.Elems = append(out.Elems, m)
	}
	return out
}
func pReReplace(pat, s, repl any) any {
	re := pReCompile(pat).(*VRegex)
	return re.Re.ReplaceAllString(vAsString(s), vAsString(repl))
}

type VListener struct{ L net.Listener }
type VConn struct {
	C net.Conn
	R *bufio.Reader
}
type VHTTPServer struct {
	Srv  *http.Server
	Addr string
	wg   *sync.WaitGroup
}
type VHTTPRequest struct {
	Method  string
	Path    string
	Headers *VDict
	Body    string
}
type VHTTPResponse struct {
	Status  int64
	Headers *VDict
	Body    string
	Proto   string
}

func pNetListen(addr any) any {
	pSandboxNetCheck()
	l, err := net.Listen("tcp", vAsString(addr))
	if err != nil {
		vThrowf("net.listen: %v", err)
	}
	return &VListener{L: l}
}
func pNetDial(addr any) any {
	pSandboxNetCheck()
	c, err := net.Dial("tcp", vAsString(addr))
	if err != nil {
		vThrowf("net.dial: %v", err)
	}
	return &VConn{C: c, R: bufio.NewReader(c)}
}
func pHTTPListen(addr any, handler func(any) any) any {
	pSandboxNetCheck()
	var handlerMu sync.Mutex
	var wg sync.WaitGroup
	mux := http.NewServeMux()
	srv := &http.Server{Addr: vAsString(addr), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		bodyBytes, rerr := io.ReadAll(http.MaxBytesReader(w, req.Body, 64<<20))
		if rerr != nil {
			var tooBig *http.MaxBytesError
			if errors.As(rerr, &tooBig) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
		}
		hdrs := vNewDict()
		for k, vs := range req.Header {
			if len(vs) > 0 {
				hdrs.M[k] = vs[0]
			}
		}
		vreq := &VHTTPRequest{Method: req.Method, Path: req.URL.Path, Headers: hdrs, Body: string(bodyBytes)}
		wg.Add(1)
		defer wg.Done()
		var status int
		var body string
		var respHeaders map[string]string
		var rawResp any
		var thrown string
		func() {
			handlerMu.Lock()
			defer handlerMu.Unlock()
			defer func() {
				if r := recover(); r != nil {
					if ve, ok := r.(VThrow); ok {
						thrown = vStr(ve.Val)
					} else {
						thrown = fmt.Sprint(r)
					}
				}
			}()
			respVal := handler(vreq)
			if r, ok := respVal.(*VHTTPResponse); ok {
				status = int(r.Status)
				body = r.Body
				if r.Headers != nil && len(r.Headers.M) > 0 {
					respHeaders = make(map[string]string, len(r.Headers.M))
					for k, v := range r.Headers.M {
						if ks, ok := k.(string); ok {
							if vs, ok := v.(string); ok {
								respHeaders[ks] = vs
							}
						}
					}
				}
			} else {
				rawResp = respVal
			}
		}()
		if thrown != "" {
			w.WriteHeader(500)
			fmt.Fprint(w, thrown)
			return
		}
		if respHeaders != nil || body != "" || status != 0 {
			for k, v := range respHeaders {
				w.Header().Set(k, v)
			}
			if status == 0 {
				status = 200
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			return
		}
		pWriteHTTPResponse(w, rawResp)
	})
	l, err := net.Listen("tcp", vAsString(addr))
	if err != nil {
		vThrowf("http.listen: %v", err)
	}
	hs := &VHTTPServer{Srv: srv, Addr: l.Addr().String(), wg: &wg}
	go srv.Serve(l)
	return hs
}
func pWriteHTTPResponse(w http.ResponseWriter, respVal any) {
	switch r := respVal.(type) {
	case nil:
		w.WriteHeader(200)
	case string:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		fmt.Fprint(w, r)
	case *VHTTPResponse:
		for k, v := range r.Headers.M {
			if ks, ok := k.(string); ok {
				if vs, ok := v.(string); ok {
					w.Header().Set(ks, vs)
				}
			}
		}
		st := int(r.Status)
		if st == 0 {
			st = 200
		}
		w.WriteHeader(st)
		fmt.Fprint(w, r.Body)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		fmt.Fprint(w, vStr(respVal))
	}
}
func pHTTPDo(method, url, body string, headers *VDict) any {
	pSandboxNetCheck()
	var br io.Reader
	if method == "POST" {
		br = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, br)
	if err != nil {
		vThrowf("http: %v", err)
	}
	if headers != nil {
		for k, v := range headers.M {
			if ks, ok := k.(string); ok {
				if vs, ok := v.(string); ok {
					req.Header.Set(ks, vs)
				}
			}
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		vThrowf("http request failed: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		vThrowf("http: reading body: %v", err)
	}
	hdrs := vNewDict()
	for k, vs := range resp.Header {
		if len(vs) > 0 {
			hdrs.M[k] = vs[0]
		}
	}
	return &VHTTPResponse{Status: int64(resp.StatusCode), Headers: hdrs, Body: string(b), Proto: resp.Proto}
}
func pHTTPGet(url any) any { return pHTTPDo("GET", vAsString(url), "", nil) }
func pHTTPPost(url, body, headers any) any {
	var hd *VDict
	if headers != nil {
		hd = headers.(*VDict)
	}
	return pHTTPDo("POST", vAsString(url), vAsString(body), hd)
}
func pHTTPResponse(status, body, headers any) any {
	hd := vNewDict()
	if headers != nil {
		hd = headers.(*VDict)
	}
	return &VHTTPResponse{Status: vAsInt64(status), Headers: hd, Body: vAsString(body)}
}

// pCleanTrace shortens file paths in a debug.Stack trace to basenames.
func pCleanTrace(s string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if idx := strings.LastIndex(ln, "/"); idx >= 0 && strings.Contains(ln, ".go:") {
			lines[i] = ln[:idx+1] + ln[idx+1:]
			// trim directory prefix: keep from last slash's basename
			seg := ln[idx+1:]
			prefix := ln[:idx+1]
			_ = prefix
			lines[i] = "\t" + seg
		}
	}
	// drop the runtime/debug + pThrowVal/pRecoverMain frames at the top
	out := lines[:0]
	seenMain := false
	for _, ln := range lines {
		if strings.Contains(ln, "main.pThrowVal") || strings.Contains(ln, "main.pRecoverMain") || strings.Contains(ln, "runtime/debug.Stack") || strings.Contains(ln, "runtime/debug.") {
			continue
		}
		_ = seenMain
		out = append(out, ln)
	}
	return strings.Join(out, "\n")
}

type VGenerator struct {
	Ch     chan any
	Err    any
	Stop   chan struct{}
	Resume chan struct{} // consumer -> body: "produce the next value"
	once   sync.Once
	recvMu sync.Mutex
}

func pNewGen() *VGenerator {
	return &VGenerator{Ch: make(chan any), Stop: make(chan struct{}), Resume: make(chan struct{})}
}

// awaitResume parks the generator body until the consumer asks for the next
// value, so the body never runs ahead of its consumer.
func (g *VGenerator) awaitResume() {
	select {
	case <-g.Resume:
	case <-g.Stop:
		panic(vGenDone{})
	}
}

// pGenYield hands v to the consumer, then parks until the next request.
func pGenYield(g *VGenerator, v any) {
	select {
	case g.Ch <- v:
	case <-g.Stop:
		panic(vGenDone{})
	}
	g.awaitResume()
}

// pGenFinish records how a generator body ended (r is its recovered panic).
func pGenFinish(g *VGenerator, r any) {
	switch e := r.(type) {
	case nil, vGenDone:
	case VThrow:
		g.Err = e.Val
	default:
		g.Err = pPanicMsg(r)
	}
}

func (g *VGenerator) Close() {
	if g.Stop != nil {
		g.once.Do(func() { close(g.Stop) })
	}
}

type VBigInt struct{ I *big.Int }
type VDecimal struct{ R *big.Rat }

func vBigIntFromInt(v any) *VBigInt    { return &VBigInt{I: big.NewInt(vAsInt64(v))} }
func vBigIntFromStr(v any) *VBigInt {
	i, ok := new(big.Int).SetString(strings.TrimSpace(vAsString(v)), 10)
	if !ok {
		vThrowf("bigint: invalid integer %q", vAsString(v))
	}
	return &VBigInt{I: i}
}
func vDecimalFromInt(v any) *VDecimal { return &VDecimal{R: big.NewRat(vAsInt64(v), 1)} }
func vDecimalFromBig(v any) *VDecimal { return &VDecimal{R: new(big.Rat).SetInt(v.(*VBigInt).I)} }
func vDecimalFromStr(v any) *VDecimal {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(vAsString(v)))
	if !ok {
		vThrowf("decimal: invalid number %q", vAsString(v))
	}
	return &VDecimal{R: r}
}
func vBigIntZero() *VBigInt   { return &VBigInt{I: big.NewInt(0)} }
func vDecimalZero() *VDecimal { return &VDecimal{R: new(big.Rat)} }

func pDecimalString(r *big.Rat) string {
	den := new(big.Int).Set(r.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	zero := big.NewInt(0)
	count := func(p *big.Int) int {
		n := 0
		q, rem := new(big.Int), new(big.Int)
		for {
			q.QuoRem(den, p, rem)
			if rem.Cmp(zero) != 0 {
				break
			}
			den.Set(q)
			n++
		}
		return n
	}
	a, b := count(two), count(five)
	if den.Cmp(big.NewInt(1)) != 0 {
		return r.RatString()
	}
	scale := a
	if b > scale {
		scale = b
	}
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)))
	num := scaled.Num()
	sign := ""
	if num.Sign() < 0 {
		sign = "-"
		num = new(big.Int).Abs(num)
	}
	digits := num.String()
	for len(digits) <= scale {
		digits = "0" + digits
	}
	if scale == 0 {
		return sign + digits
	}
	intPart := digits[:len(digits)-scale]
	fracPart := strings.TrimRight(digits[len(digits)-scale:], "0")
	if fracPart == "" {
		return sign + intPart
	}
	return sign + intPart + "." + fracPart
}

func pBigIntOf(v any) any {
	switch t := v.(type) {
	case int64:
		return &VBigInt{I: big.NewInt(t)}
	case *VBigInt:
		return &VBigInt{I: new(big.Int).Set(t.I)}
	case float64:
		return &VBigInt{I: big.NewInt(int64(t))}
	case bool:
		if t {
			return &VBigInt{I: big.NewInt(1)}
		}
		return &VBigInt{I: big.NewInt(0)}
	case string:
		return vBigIntFromStr(t)
	}
	vThrowf("cannot convert %s to bigint", vTypeName(v))
	return nil
}

func pDecimalOf(v any) any {
	switch t := v.(type) {
	case string:
		return vDecimalFromStr(t)
	case *VDecimal:
		return &VDecimal{R: new(big.Rat).Set(t.R)}
	case int64:
		return &VDecimal{R: big.NewRat(t, 1)}
	case *VBigInt:
		return &VDecimal{R: new(big.Rat).SetInt(t.I)}
	case float64:
		return &VDecimal{R: new(big.Rat).SetFloat64(t)}
	}
	vThrowf("cannot convert %s to decimal", vTypeName(v))
	return nil
}

func pGenNext(v any) (any, bool) {
	g := v.(*VGenerator)
	if g.Stop != nil {
		select {
		case <-g.Stop:
			return nil, false
		default:
		}
	}
	var val any
	var ok bool
	if g.Resume == nil {
		val, ok = <-g.Ch
	} else {
		g.recvMu.Lock()
		select {
		case g.Resume <- struct{}{}:
			val, ok = <-g.Ch
		case val, ok = <-g.Ch:
		}
		g.recvMu.Unlock()
	}
	if !ok {
		if g.Err != nil {
			panic(pThrowVal(g.Err))
		}
		return nil, false
	}
	return val, true
}

type VArray struct {
	Kind  string
	I     []int64
	F     []float64
	arena *VArena
	Fixed int
}

func pToFixedArray(v any, kind string, n int64) *VArray {
	arr := &VArray{Kind: kind, Fixed: int(n)}
	add := func(e any) {
		if kind == "f64" {
			arr.F = append(arr.F, vToFloat(e))
		} else if kind == "u8" {
			arr.I = append(arr.I, int64(uint8(vAsInt64(e))))
		} else {
			arr.I = append(arr.I, vAsInt64(e))
		}
	}
	switch t := v.(type) {
	case *VList:
		if int64(len(t.Elems)) != n {
			vThrowf("fixed array length mismatch: expected %d, got %d", n, len(t.Elems))
		}
		for _, e := range t.Elems {
			add(e)
		}
	case *VArray:
		if int64(t.Len()) != n {
			vThrowf("fixed array length mismatch: expected %d, got %d", n, t.Len())
		}
		for _, e := range t.Elems() {
			add(e)
		}
	case *VRawBuf:
		if kind != "u8" && kind != "i64" {
			vThrowf("cannot convert bytes to fixed array of %s", kind)
		}
		if int64(len(t.B)) != n {
			vThrowf("fixed array length mismatch: expected %d, got %d", n, len(t.B))
		}
		for _, b := range t.B {
			add(int64(b))
		}
	default:
		vThrowf("cannot convert %s to fixed array", vTypeName(v))
	}
	return arr
}

func pCloneFixed(v any) any {
	if arr, ok := v.(*VArray); ok && arr.Fixed > 0 {
		out := &VArray{Kind: arr.Kind, Fixed: arr.Fixed, arena: arr.arena}
		if arr.Kind == "f64" {
			out.F = append([]float64{}, arr.F...)
		} else {
			out.I = append([]int64{}, arr.I...)
		}
		return out
	}
	return v
}

func pFixedZeros(kind string, n int64) *VArray {
	arr := &VArray{Kind: kind, Fixed: int(n)}
	if kind == "f64" {
		arr.F = make([]float64, n)
	} else {
		arr.I = make([]int64, n)
	}
	return arr
}

func (a *VArray) Len() int {
	if a.Kind == "f64" {
		return len(a.F)
	}
	return len(a.I)
}
func (a *VArray) Elems() []any {
	out := make([]any, 0, a.Len())
	if a.Kind == "f64" {
		for _, f := range a.F {
			out = append(out, f)
		}
	} else {
		for _, i := range a.I {
			out = append(out, i)
		}
	}
	return out
}
func pArrayEmpty(kind string) *VArray { return &VArray{Kind: kind} }
func pArrayZeros(v any) any {
	n := vAsInt64(v)
	if n < 0 {
		vThrowf("array.zeros: negative length")
	}
	return &VArray{Kind: "i64", I: make([]int64, n)}
}
func pArrayOf(kind string, v any) any {
	lst, ok := v.(*VList)
	if !ok {
		vThrowf("array.%s expects a list, got %s", kind, vTypeName(v))
	}
	arr := &VArray{Kind: kind}
	for _, e := range lst.Elems {
		switch kind {
		case "f64":
			arr.F = append(arr.F, vToFloat(e))
		case "u8":
			arr.I = append(arr.I, int64(uint8(vAsInt64(e))))
		default:
			arr.I = append(arr.I, vAsInt64(e))
		}
	}
	return arr
}
func pArrayI64(v any) any { return pArrayOf("i64", v) }
func pArrayF64(v any) any { return pArrayOf("f64", v) }
func pArrayU8(v any) any  { return pArrayOf("u8", v) }

type VArena struct {
	Freed bool
	items []any
}

func (l *VList) arenaPtr() *VArena   { return l.arena }
func (d *VDict) arenaPtr() *VArena   { return d.arena }
func (a *VArray) arenaPtr() *VArena  { return a.arena }
func (s *VSet) arenaPtr() *VArena    { return s.arena }
func (r *VRawBuf) arenaPtr() *VArena { return r.arena }

func (l *VList) setArena(a *VArena)   { l.arena = a }
func (d *VDict) setArena(a *VArena)   { d.arena = a }
func (a *VArray) setArena(ar *VArena) { a.arena = ar }
func (s *VSet) setArena(a *VArena)    { s.arena = a }
func (r *VRawBuf) setArena(a *VArena) { r.arena = a }

func pCheckArenaOf(v any) {
	if h, ok := v.(interface{ arenaPtr() *VArena }); ok {
		pCheckArena(h.arenaPtr())
	}
}

func pArenaTouch[T any](v T) T {
	pCheckArenaOf(v)
	return v
}

func pArenaNew() *VArena { return &VArena{} }

func pArenaFree(a *VArena) any {
	a.Freed = true
	a.items = nil
	return nil
}

// pArenaAlloc stores v in arena a and returns it poisoned after free via the arenaPtr check.
func pArenaAlloc[T any](a *VArena, v T) T {
	if a.Freed {
		vThrowf("allocation from freed arena")
	}
	if h, ok := any(v).(interface{ setArena(*VArena) }); ok {
		h.setArena(a)
	} else if h, ok := any(&v).(interface{ setArena(*VArena) }); ok {
		h.setArena(a)
	} else if w, ok := any(v).(interface{ withArena(*VArena) any }); ok {
		v = w.withArena(a).(T)
	}
	a.items = append(a.items, v)
	return v
}

func pCheckArena(a *VArena) {
	if a != nil && a.Freed {
		vThrowf("use after arena free")
	}
}

type VRawBuf struct {
	B     []byte
	arena *VArena
}

func pRawAlloc(v any) *VRawBuf {
	n := vAsInt64(v)
	if n < 0 {
		vThrowf("raw.alloc: negative size")
	}
	return &VRawBuf{B: make([]byte, n)}
}
func pRawFromString(v any) *VRawBuf { return &VRawBuf{B: []byte(vAsString(v))} }

func pTestFailMsg(r any) string {
	if ve, ok := r.(VThrow); ok {
		return vStr(ve.Val)
	}
	return fmt.Sprintf("%v", r)
}

func pBytesOf(v any) []byte {
	switch t := v.(type) {
	case string:
		return []byte(t)
	case []byte: // unboxed array<u8>
		return t
	case *VRawBuf:
		pCheckArena(t.arena)
		return t.B
	case *VArray:
		if t.Kind == "u8" {
			b := make([]byte, len(t.I))
			for i, x := range t.I {
				b[i] = byte(x)
			}
			return b
		}
	}
	vThrowf("expected string or bytes, got %s", vTypeName(v))
	return nil
}

func pCryptoSha256Hex(v any) any {
	s := sha256.Sum256(pBytesOf(v))
	return hex.EncodeToString(s[:])
}
func pCryptoSha1Hex(v any) any {
	s := sha1.Sum(pBytesOf(v))
	return hex.EncodeToString(s[:])
}
func pCryptoMd5Hex(v any) any {
	s := md5.Sum(pBytesOf(v))
	return hex.EncodeToString(s[:])
}
func pCryptoHmacSha256Hex(k, m any) any {
	mac := hmac.New(sha256.New, pBytesOf(k))
	mac.Write(pBytesOf(m))
	return hex.EncodeToString(mac.Sum(nil))
}
func pCryptoSha512Hex(v any) any {
	s := sha512.Sum512(pBytesOf(v))
	return hex.EncodeToString(s[:])
}
func pCryptoSha256(v any) any {
	s := sha256.Sum256(pBytesOf(v))
	b := make([]byte, len(s))
	copy(b, s[:])
	return &VRawBuf{B: b}
}
func pCryptoSha512(v any) any {
	s := sha512.Sum512(pBytesOf(v))
	b := make([]byte, len(s))
	copy(b, s[:])
	return &VRawBuf{B: b}
}
func pPbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	const hLen = 32
	numBlocks := (keyLen + hLen - 1) / hLen
	dk := make([]byte, 0, numBlocks*hLen)
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		var blk [4]byte
		binary.BigEndian.PutUint32(blk[:], uint32(block))
		mac.Write(blk[:])
		u := mac.Sum(nil)
		t := make([]byte, hLen)
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha256.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}
func pCryptoPbkdf2(pw, salt, iterV, keyLenV any) any {
	iter := vAsInt64(iterV)
	keyLen := vAsInt64(keyLenV)
	if iter <= 0 {
		vThrowf("pbkdf2: iterations must be positive")
	}
	if keyLen <= 0 {
		vThrowf("pbkdf2: keylen must be positive")
	}
	return &VRawBuf{B: pPbkdf2SHA256(pBytesOf(pw), pBytesOf(salt), int(iter), int(keyLen))}
}
func pEncodingBase64Encode(v any) string {
	return base64.StdEncoding.EncodeToString(pBytesOf(v))
}
func pEncodingBase64Decode(v any) *VRawBuf {
	b, err := base64.StdEncoding.DecodeString(vAsString(v))
	if err != nil {
		vThrowf("encoding.base64_decode: %v", err)
	}
	return &VRawBuf{B: b}
}
func pEncodingBase64URLEncode(v any) string {
	return base64.URLEncoding.EncodeToString(pBytesOf(v))
}
func pEncodingBase64URLDecode(v any) *VRawBuf {
	b, err := base64.URLEncoding.DecodeString(vAsString(v))
	if err != nil {
		vThrowf("encoding.base64_url_decode: %v", err)
	}
	return &VRawBuf{B: b}
}
func pEncodingHexEncode(v any) string {
	return hex.EncodeToString(pBytesOf(v))
}
func pEncodingHexDecode(v any) *VRawBuf {
	b, err := hex.DecodeString(vAsString(v))
	if err != nil {
		vThrowf("encoding.hex_decode: %v", err)
	}
	return &VRawBuf{B: b}
}
func pRandomBytes(v any) any {
	n := vAsInt64(v)
	if n < 0 {
		vThrowf("random_bytes: negative size")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(crand.Reader, b); err != nil {
		vThrowf("random_bytes: %v", err)
	}
	return &VRawBuf{B: b}
}

func pURLParse(v any) any {
	u, err := url.Parse(vAsString(v))
	if err != nil {
		vThrowf("url.parse: %v", err)
	}
	port := int64(0)
	if ps := u.Port(); ps != "" {
		pv, _ := strconv.ParseInt(ps, 10, 64)
		port = pv
	}
	q := vNewDict()
	for k, vs := range u.Query() {
		if len(vs) > 0 {
			q.M[k] = vs[0]
		}
	}
	d := vNewDict()
	d.M["scheme"] = u.Scheme
	d.M["hostname"] = u.Hostname()
	d.M["host"] = u.Host
	d.M["port"] = port
	d.M["path"] = u.Path
	d.M["query"] = q
	d.M["fragment"] = u.Fragment
	return d
}
func pURLEncodeQuery(v any) any {
	d := v.(*VDict)
	vals := url.Values{}
	for k, val := range d.M {
		ks, ok := k.(string)
		if !ok {
			vThrowf("encode_query: keys must be strings")
		}
		vals.Set(ks, vStr(val))
	}
	return vals.Encode()
}
func pURLDecodeQuery(v any) any {
	vals, err := url.ParseQuery(vAsString(v))
	if err != nil {
		vThrowf("url.decode_query: %v", err)
	}
	d := vNewDict()
	for k, vs := range vals {
		if len(vs) > 0 {
			d.M[k] = vs[0]
		}
	}
	return d
}

func pProcRun(v any) any {
	lst, ok := v.(*VList)
	if !ok {
		vThrowf("proc.run argument must be a list, got %s", vTypeName(v))
	}
	argv := make([]string, len(lst.Elems))
	for i, e := range lst.Elems {
		s, ok := e.(string)
		if !ok {
			vThrowf("proc.run argv element must be a string, got %s", vTypeName(e))
		}
		argv[i] = s
	}
	if len(argv) == 0 {
		vThrowf("proc: empty command")
	}
	return pProcExec(argv)
}
func pProcRunShell(v any) any { return pProcExec([]string{"sh", "-c", vAsString(v)}) }
func pProcExec(argv []string) any {
	pSandboxProcCheck()
	cmd := exec.Command(argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	status := int64(0)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			status = int64(ee.ExitCode())
		} else {
			vThrowf("proc: %v", err)
		}
	}
	d := vNewDict()
	d.M["status"] = status
	d.M["stdout"] = stdout.String()
	d.M["stderr"] = stderr.String()
	return d
}

func pOSJoin(parts ...any) any {
	ss := make([]string, len(parts))
	for i, p := range parts {
		ss[i] = vAsString(p)
	}
	return filepath.Join(ss...)
}
func pOSExists(v any) any {
	_, err := os.Stat(vAsString(v))
	return err == nil
}
func pOSIsDir(v any) any {
	st, err := os.Stat(vAsString(v))
	return err == nil && st.IsDir()
}
func pOSListDir(v any) any {
	entries, err := os.ReadDir(vAsString(v))
	if err != nil {
		vThrowf("os.list_dir: %v", err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := vNewList()
	for _, n := range names {
		out.Elems = append(out.Elems, n)
	}
	return out
}
func pOSMkdirAll(v any) any {
	pSandboxWriteCheck()
	if err := os.MkdirAll(vAsString(v), 0755); err != nil {
		vThrowf("os.mkdir_all: %v", err)
	}
	return true
}
func pOSRemove(v any) any {
	pSandboxWriteCheck()
	if err := os.RemoveAll(vAsString(v)); err != nil {
		vThrowf("os.remove: %v", err)
	}
	return true
}
func pOSStat(v any) any {
	st, err := os.Stat(vAsString(v))
	if err != nil {
		vThrowf("os.stat: %v", err)
	}
	d := vNewDict()
	d.M["size"] = st.Size()
	d.M["is_dir"] = st.IsDir()
	d.M["is_file"] = st.Mode().IsRegular()
	d.M["mtime"] = float64(st.ModTime().UnixNano()) / 1e9
	return d
}
func pOSRename(o, n any) any {
	pSandboxWriteCheck()
	if err := os.Rename(vAsString(o), vAsString(n)); err != nil {
		vThrowf("os.rename: %v", err)
	}
	return true
}
func pOSWalk(v any) any {
	root := vAsString(v)
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		vThrowf("os.walk: %v", err)
	}
	sort.Strings(paths)
	out := vNewList()
	for _, p := range paths {
		out.Elems = append(out.Elems, p)
	}
	return out
}

func pAssert(cond any, msg any) any {
	if !vTruthy(cond) {
		m := "assertion failed"
		if msg != nil {
			m = vStr(msg)
		}
		panic(pThrowUser(m))
	}
	return nil
}
func pAssertEq(a, b, msg any) any {
	if !vEqual(a, b) {
		m := fmt.Sprintf("expected %s, got %s", vStr(b), vStr(a))
		if msg != nil {
			m = vStr(msg)
		}
		panic(pThrowUser(m))
	}
	return nil
}
func pAssertNe(a, b, msg any) any {
	if vEqual(a, b) {
		m := fmt.Sprintf("expected different values, both were %s", vStr(a))
		if msg != nil {
			m = vStr(msg)
		}
		panic(pThrowUser(m))
	}
	return nil
}

// Typed slice helpers (native array<i64/f64/u8> locals are real Go slices).
func pArrayInts(v any) []int64 {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case []int64:
		return t
	case *VArray:
		if t.Kind == "f64" {
			out := make([]int64, len(t.F))
			for i, f := range t.F {
				out[i] = int64(f)
			}
			return out
		}
		return t.I
	case []byte:
		out := make([]int64, len(t))
		for i, b := range t {
			out[i] = int64(b)
		}
		return out
	case *VList:
		out := make([]int64, len(t.Elems))
		for i, e := range t.Elems {
			out[i] = vAsInt64(e)
		}
		return out
	}
	vThrowf("expected int array, got %s", vTypeName(v))
	return nil
}
func pArrayFloats(v any) []float64 {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case []float64:
		return t
	case *VArray:
		if t.Kind == "f64" {
			return t.F
		}
		out := make([]float64, len(t.I))
		for i, x := range t.I {
			out[i] = float64(x)
		}
		return out
	case *VList:
		out := make([]float64, len(t.Elems))
		for i, e := range t.Elems {
			out[i] = vToFloat(e)
		}
		return out
	}
	vThrowf("expected float array, got %s", vTypeName(v))
	return nil
}
func pArrayBytes(v any) []byte {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case []byte:
		return t
	case *VArray:
		if t.Kind == "f64" {
			vThrowf("expected byte array, got float array")
		}
		b := make([]byte, len(t.I))
		for i, x := range t.I {
			b[i] = byte(x)
		}
		return b
	case *VList:
		b := make([]byte, len(t.Elems))
		for i, e := range t.Elems {
			b[i] = byte(vAsInt64(e))
		}
		return b
	case *VRawBuf:
		return t.B
	}
	vThrowf("expected byte array, got %s", vTypeName(v))
	return nil
}

func pIdxBounds(n int, i int64) int64 {
	if i < 0 {
		i += int64(n)
	}
	if i < 0 || i >= int64(n) {
		vThrowf("array index out of range (len %d)", n)
	}
	return i
}
func pIdxI64(s []int64, i any) int64   { return s[pIdxBounds(len(s), vAsInt64(i))] }
func pIdxF64(s []float64, i any) float64 { return s[pIdxBounds(len(s), vAsInt64(i))] }
func pIdxU8(s []byte, i any) int64     { return int64(s[pIdxBounds(len(s), vAsInt64(i))]) }
func pSetIdxI64(s []int64, i, v any) int64 {
	idx := pIdxBounds(len(s), vAsInt64(i))
	s[idx] = vAsInt64(v)
	return s[idx]
}
func pSetIdxF64(s []float64, i, v any) float64 {
	idx := pIdxBounds(len(s), vAsInt64(i))
	s[idx] = vToFloat(v)
	return s[idx]
}
func pSetIdxU8(s []byte, i, v any) int64 {
	idx := pIdxBounds(len(s), vAsInt64(i))
	s[idx] = byte(vAsInt64(v))
	return int64(s[idx])
}
func pSliceBounds(n int, lo, hi any) (int, int) {
	loI, hiI := 0, n
	if lo != nil {
		loI = int(vAsInt64(lo))
	}
	if hi != nil {
		hiI = int(vAsInt64(hi))
	}
	if loI < 0 {
		loI += n
	}
	if hiI < 0 {
		hiI += n
	}
	if loI < 0 {
		loI = 0
	}
	if hiI > n {
		hiI = n
	}
	if loI > hiI {
		loI = hiI
	}
	return loI, hiI
}
func pSliceI64(s []int64, lo, hi any) []int64 {
	a, b := pSliceBounds(len(s), lo, hi)
	return s[a:b]
}
func pSliceF64(s []float64, lo, hi any) []float64 {
	a, b := pSliceBounds(len(s), lo, hi)
	return s[a:b]
}
func pSliceU8(s []byte, lo, hi any) []byte {
	a, b := pSliceBounds(len(s), lo, hi)
	return s[a:b]
}
func pSumI64(s []int64) int64 {
	t := int64(0)
	for _, x := range s {
		t = nxAdd(t, x)
	}
	return t
}
func pSumF64(s []float64) float64 {
	t := float64(0)
	for _, x := range s {
		t += x
	}
	return t
}
func pMinI64(s []int64) int64 {
	if len(s) == 0 {
		vThrowf("min of empty array")
	}
	m := s[0]
	for _, x := range s[1:] {
		if x < m {
			m = x
		}
	}
	return m
}
func pMaxI64(s []int64) int64 {
	if len(s) == 0 {
		vThrowf("max of empty array")
	}
	m := s[0]
	for _, x := range s[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
func pMinF64(s []float64) float64 {
	if len(s) == 0 {
		vThrowf("min of empty array")
	}
	m := s[0]
	for _, x := range s[1:] {
		if x < m {
			m = x
		}
	}
	return m
}
func pMaxF64(s []float64) float64 {
	if len(s) == 0 {
		vThrowf("max of empty array")
	}
	m := s[0]
	for _, x := range s[1:] {
		if x > m {
			m = x
		}
	}
	return m
}
func pIntsToList(s []int64) *VList {
	out := vNewList()
	for _, x := range s {
		out.Elems = append(out.Elems, x)
	}
	return out
}
func pFloatsToList(s []float64) *VList {
	out := vNewList()
	for _, x := range s {
		out.Elems = append(out.Elems, x)
	}
	return out
}
func pBytesToList(s []byte) *VList {
	out := vNewList()
	for _, x := range s {
		out.Elems = append(out.Elems, int64(x))
	}
	return out
}

type VRawPtr struct {
	Buf *VRawBuf
	Off int64
}

func (p *VRawPtr) arenaPtr() *VArena {
	if p.Buf == nil {
		return nil
	}
	return p.Buf.arena
}

func pRawPtr(v any, off any) *VRawPtr {
	buf, ok := v.(*VRawBuf)
	if !ok {
		vThrowf("raw.ptr expects a bytes buffer, got %s", vTypeName(v))
	}
	pCheckArena(buf.arena)
	o := vAsInt64(off)
	if o < 0 || o > int64(len(buf.B)) {
		vThrowf("raw.ptr offset out of range (len %d)", len(buf.B))
	}
	return &VRawPtr{Buf: buf, Off: o}
}

var _ = bufio.NewReader
func pBigIntBinary(op string, a, b any) any {
	toBig := func(v any) *big.Int {
		switch n := v.(type) {
		case int64:
			return big.NewInt(n)
		case *VBigInt:
			return new(big.Int).Set(n.I)
		}
		vThrowf("operator %s requires numbers, got %s and %s", op, vTypeName(a), vTypeName(b))
		return nil
	}
	ai, bi := toBig(a), toBig(b)
	r := new(big.Int)
	switch op {
	case "+":
		r.Add(ai, bi)
	case "-":
		r.Sub(ai, bi)
	case "*":
		r.Mul(ai, bi)
	case "/":
		if bi.Sign() == 0 {
			vThrowf("division by zero")
		}
		r.Quo(ai, bi)
	case "%":
		if bi.Sign() == 0 {
			vThrowf("modulo by zero")
		}
		r.Rem(ai, bi)
	case "**":
		if bi.Sign() < 0 {
			return math.Pow(vToFloat(a), vToFloat(b))
		}
		if !bi.IsInt64() || bi.Int64() > 100000 {
			vThrowf("exponent too large")
		}
		r.Exp(ai, bi, nil)
	default:
		vThrowf("unknown operator %s", op)
	}
	return &VBigInt{I: r}
}

func pDecimalBinary(op string, a, b any) any {
	ar, aok := vRatOf(a)
	br, bok := vRatOf(b)
	if !aok || !bok {
		vThrowf("operator %s requires numbers, got %s and %s", op, vTypeName(a), vTypeName(b))
	}
	r := new(big.Rat)
	switch op {
	case "+":
		r.Add(ar, br)
	case "-":
		r.Sub(ar, br)
	case "*":
		r.Mul(ar, br)
	case "/":
		if br.Sign() == 0 {
			vThrowf("division by zero")
		}
		r.Quo(ar, br)
	case "%":
		if br.Sign() == 0 {
			vThrowf("modulo by zero")
		}
		q := new(big.Rat).Quo(ar, br)
		trunc := new(big.Int).Quo(q.Num(), q.Denom())
		r.Sub(ar, new(big.Rat).Mul(new(big.Rat).SetInt(trunc), br))
	case "**":
		if !br.IsInt() {
			return math.Pow(vToFloat(a), vToFloat(b))
		}
		exp := br.Num()
		if !exp.IsInt64() || exp.Int64() > 1000 || exp.Int64() < -1000 {
			vThrowf("exponent too large")
		}
		e := exp.Int64()
		if e >= 0 {
			r.SetInt(new(big.Int).Exp(ar.Num(), big.NewInt(e), nil))
			r.Quo(r, new(big.Rat).SetInt(new(big.Int).Exp(ar.Denom(), big.NewInt(e), nil)))
		} else {
			inv := new(big.Rat).Inv(ar)
			r.SetInt(new(big.Int).Exp(inv.Num(), big.NewInt(-e), nil))
			r.Quo(r, new(big.Rat).SetInt(new(big.Int).Exp(inv.Denom(), big.NewInt(-e), nil)))
		}
	default:
		vThrowf("unknown operator %s", op)
	}
	return &VDecimal{R: r}
}

func pSimdF64Slice(v any) []float64 {
	pCheckArenaOf(v)
	switch t := v.(type) {
	case []float64:
		return t
	case *VArray:
		if t.Kind == "f64" {
			return t.F
		}
		out := make([]float64, len(t.I))
		for i, x := range t.I {
			out[i] = float64(x)
		}
		return out
	case *VList:
		out := make([]float64, len(t.Elems))
		for i, e := range t.Elems {
			out[i] = vAsFloat64(e)
		}
		return out
	}
	vThrowf("simd expects array or list")
	return nil
}
func pSimdI64Slice(v any) []int64 {
	switch t := v.(type) {
	case []int64:
		return t
	case *VArray:
		return t.I
	case *VList:
		out := make([]int64, len(t.Elems))
		for i, e := range t.Elems {
			out[i] = vAsInt64(e)
		}
		return out
	}
	vThrowf("simd expects array or list")
	return nil
}
func pSimdDot(av, bv any) float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.dot: length mismatch")
	}
	var s0, s1, s2, s3 float64
	i, n := 0, len(a)
	for ; i+3 < n; i += 4 {
		s0 = math.FMA(a[i], b[i], s0)
		s1 = math.FMA(a[i+1], b[i+1], s1)
		s2 = math.FMA(a[i+2], b[i+2], s2)
		s3 = math.FMA(a[i+3], b[i+3], s3)
	}
	t := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		t = math.FMA(a[i], b[i], t)
	}
	return t
}
func pSimdSum(av any) float64 {
	a := pSimdF64Slice(av)
	var s0, s1, s2, s3 float64
	i, n := 0, len(a)
	for ; i+3 < n; i += 4 {
		s0 += a[i]
		s1 += a[i+1]
		s2 += a[i+2]
		s3 += a[i+3]
	}
	t := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		t += a[i]
	}
	return t
}
func pSimdAdd(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.add: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] + b[i]
	}
	return out
}
func pSimdSub(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.sub: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] - b[i]
	}
	return out
}
func pSimdMul(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.mul: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] * b[i]
	}
	return out
}
func pSimdScale(av, kv any) []float64 {
	a, k := pSimdF64Slice(av), vAsFloat64(kv)
	out := make([]float64, len(a))
	for i, x := range a {
		out[i] = x * k
	}
	return out
}
func pSimdFma(av, bv, cv any) []float64 {
	a, b, c := pSimdF64Slice(av), pSimdF64Slice(bv), pSimdF64Slice(cv)
	if len(a) != len(b) || len(a) != len(c) {
		vThrowf("simd.fma: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = math.FMA(a[i], b[i], c[i])
	}
	return out
}
func pSimdDotI64(av, bv any) int64 {
	a, b := pSimdI64Slice(av), pSimdI64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.dot_i64: length mismatch")
	}
	var s0, s1, s2, s3 int64
	i, n := 0, len(a)
	for ; i+3 < n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	t := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		t += a[i] * b[i]
	}
	return t
}
func pSimdAddI64(av, bv any) []int64 {
	a, b := pSimdI64Slice(av), pSimdI64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.add_i64: length mismatch")
	}
	out := make([]int64, len(a))
	for i := range a {
		out[i] = a[i] + b[i]
	}
	return out
}
func pSimdDiv(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.div: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = a[i] / b[i]
	}
	return out
}
func pSimdMin(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.min: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = math.Min(a[i], b[i])
	}
	return out
}
func pSimdMax(av, bv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	if len(a) != len(b) {
		vThrowf("simd.max: length mismatch")
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = math.Max(a[i], b[i])
	}
	return out
}
func pSimdSqrt(av any) []float64 {
	a := pSimdF64Slice(av)
	out := make([]float64, len(a))
	for i, x := range a {
		out[i] = math.Sqrt(x)
	}
	return out
}
func pSimdExp(av any) []float64 {
	a := pSimdF64Slice(av)
	out := make([]float64, len(a))
	for i, x := range a {
		out[i] = math.Exp(x)
	}
	return out
}
func pSimdRelu(av any) []float64 {
	a := pSimdF64Slice(av)
	out := make([]float64, len(a))
	for i, x := range a {
		if x > 0 {
			out[i] = x
		}
	}
	return out
}
func pSimdMatmul(av, bv, mv, kv, nv any) []float64 {
	a, b := pSimdF64Slice(av), pSimdF64Slice(bv)
	m64, k64, n64 := vAsInt64(mv), vAsInt64(kv), vAsInt64(nv)
	// a dimension above 2^31 cannot match a real slice length, so rejecting
	// it here also keeps the products below from overflowing
	const dimMax = int64(1) << 31
	if m64 < 0 || k64 < 0 || n64 < 0 || m64 > dimMax || k64 > dimMax || n64 > dimMax ||
		int64(len(a)) != m64*k64 || int64(len(b)) != k64*n64 || m64*n64 > int64(1)<<40 {
		vThrowf("simd.matmul: shape mismatch")
	}
	m, k, n := int(m64), int(k64), int(n64)
	out := make([]float64, m*n)
	for i := 0; i < m; i++ {
		aRow := a[i*k : (i+1)*k]
		cRow := out[i*n : (i+1)*n]
		for p := 0; p < k; p++ {
			av := aRow[p]
			if av == 0 {
				continue
			}
			bRow := b[p*n : (p+1)*n]
			for j := 0; j < n; j++ {
				cRow[j] = math.FMA(av, bRow[j], cRow[j])
			}
		}
	}
	return out
}
func pSimdBackend() string     { return "native-go" }
func pSimdGpuAvailable() bool { return false }

// Bounded LRU/Arena Memo Cache for native builds
type pMemoNode[K comparable, V any] struct {
	key        K
	val        V
	prev, next *pMemoNode[K, V]
}

type pMemoCache[K comparable, V any] struct {
	mu        sync.Mutex
	limit     int
	policy    string
	hits      int64
	misses    int64
	evictions int64
	entries   map[K]*pMemoNode[K, V]
	head      *pMemoNode[K, V]
	tail      *pMemoNode[K, V]
}

var (
	pMemoRegMu     sync.Mutex
	pMemoStatsMap  = map[string]func() map[string]int64{}
	pMemoClearMap  = map[string]func(){}
)

func pNewMemoCache[K comparable, V any](limit int, policy, fnName string) *pMemoCache[K, V] {
	if policy == "arena" && limit <= 0 {
		limit = 4096
	}
	c := &pMemoCache[K, V]{
		limit:   limit,
		policy:  policy,
		entries: map[K]*pMemoNode[K, V]{},
	}
	pMemoRegMu.Lock()
	pMemoStatsMap[fnName] = c.stats
	pMemoClearMap[fnName] = c.clear
	pMemoRegMu.Unlock()
	return c
}

func (c *pMemoCache[K, V]) moveFront(n *pMemoNode[K, V]) {
	if c.head == n {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	}
	if c.tail == n {
		c.tail = n.prev
	}
	n.prev = nil
	n.next = c.head
	if c.head != nil {
		c.head.prev = n
	}
	c.head = n
	if c.tail == nil {
		c.tail = n
	}
}

func (c *pMemoCache[K, V]) Get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n, ok := c.entries[k]; ok {
		c.hits++
		c.moveFront(n)
		return n.val, true
	}
	c.misses++
	var zero V
	return zero, false
}

func (c *pMemoCache[K, V]) Put(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n, ok := c.entries[k]; ok {
		n.val = v
		c.moveFront(n)
		return
	}
	if c.limit > 0 && len(c.entries) >= c.limit {
		if c.policy == "arena" {
			c.evictions += int64(len(c.entries))
			c.entries = map[K]*pMemoNode[K, V]{}
			c.head = nil
			c.tail = nil
		} else if c.tail != nil {
			old := c.tail
			c.tail = old.prev
			if c.tail != nil {
				c.tail.next = nil
			} else {
				c.head = nil
			}
			delete(c.entries, old.key)
			c.evictions++
		}
	}
	n := &pMemoNode[K, V]{key: k, val: v, next: c.head}
	if c.head != nil {
		c.head.prev = n
	}
	c.head = n
	if c.tail == nil {
		c.tail = n
	}
	c.entries[k] = n
}

func (c *pMemoCache[K, V]) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[K]*pMemoNode[K, V]{}
	c.head = nil
	c.tail = nil
}

func (c *pMemoCache[K, V]) stats() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]int64{
		"hits":      c.hits,
		"misses":    c.misses,
		"evictions": c.evictions,
		"size":      int64(len(c.entries)),
		"limit":     int64(c.limit),
	}
}

// pMemoStats returns a Vanta map<string, int>, the same shape as the other
// backends, so it prints and indexes the same way.
func pMemoStats(name string) *VDict {
	pMemoRegMu.Lock()
	fn := pMemoStatsMap[name]
	pMemoRegMu.Unlock()
	st := map[string]int64{"hits": 0, "misses": 0, "evictions": 0, "size": 0, "limit": 0}
	if fn != nil {
		st = fn()
	}
	d := vNewDict()
	for k, v := range st {
		d.M[k] = v
	}
	return d
}

func pMemoClear(name string) {
	pMemoRegMu.Lock()
	fn := pMemoClearMap[name]
	pMemoRegMu.Unlock()
	if fn != nil {
		fn()
	}
}

`
