// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Value is the universal runtime value representation shared by the
// interpreter and the bytecode VM.
type Value = interface{}

// VList is a list value (arena set when arena-allocated).
type VList struct {
	mu    sync.RWMutex
	Elems []Value
	arena *VArena
}

func (l *VList) Len() int {
	l.mu.RLock()
	n := len(l.Elems)
	l.mu.RUnlock()
	return n
}

func (l *VList) Snapshot() []Value {
	l.mu.RLock()
	cp := append([]Value(nil), l.Elems...)
	l.mu.RUnlock()
	return cp
}

func (l *VList) GetAt(idx int64) (Value, int, bool) {
	l.mu.RLock()
	n := len(l.Elems)
	i := idx
	if i < 0 {
		i += int64(n)
	}
	if i < 0 || i >= int64(n) {
		l.mu.RUnlock()
		return nil, n, false
	}
	v := l.Elems[i]
	l.mu.RUnlock()
	return v, n, true
}

func (l *VList) GetNonNeg(idx int) (Value, int, bool) {
	l.mu.RLock()
	n := len(l.Elems)
	if idx < 0 || idx >= n {
		l.mu.RUnlock()
		return nil, n, false
	}
	v := l.Elems[idx]
	l.mu.RUnlock()
	return v, n, true
}

func (l *VList) SetAt(idx int64, val Value) (int, bool) {
	l.mu.Lock()
	n := len(l.Elems)
	i := idx
	if i < 0 {
		i += int64(n)
	}
	if i < 0 || i >= int64(n) {
		l.mu.Unlock()
		return n, false
	}
	l.Elems[i] = val
	l.mu.Unlock()
	return n, true
}

func (l *VList) Append(vs ...Value) {
	l.mu.Lock()
	l.Elems = append(l.Elems, vs...)
	l.mu.Unlock()
}

func (l *VList) Pop() (Value, bool) {
	l.mu.Lock()
	if len(l.Elems) == 0 {
		l.mu.Unlock()
		return nil, false
	}
	v := l.Elems[len(l.Elems)-1]
	l.Elems = l.Elems[:len(l.Elems)-1]
	l.mu.Unlock()
	return v, true
}

func (l *VList) ReverseCopy() *VList {
	snap := l.Snapshot()
	rev := make([]Value, len(snap))
	for i := range snap {
		rev[i] = snap[len(snap)-1-i]
	}
	return &VList{Elems: rev}
}

func (l *VList) SliceBoundsCopy(hasLo bool, lo int, hasHi bool, hi int) *VList {
	l.mu.RLock()
	n := len(l.Elems)
	loI, hiI := 0, n
	if hasLo {
		loI = lo
	}
	if hasHi {
		hiI = hi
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
	cp := append([]Value(nil), l.Elems[loI:hiI]...)
	l.mu.RUnlock()
	return &VList{Elems: cp}
}

func (l *VList) First() (Value, bool) {
	l.mu.RLock()
	if len(l.Elems) == 0 {
		l.mu.RUnlock()
		return nil, false
	}
	v := l.Elems[0]
	l.mu.RUnlock()
	return v, true
}

func (l *VList) Last() (Value, bool) {
	l.mu.RLock()
	if len(l.Elems) == 0 {
		l.mu.RUnlock()
		return nil, false
	}
	v := l.Elems[len(l.Elems)-1]
	l.mu.RUnlock()
	return v, true
}

func (l *VList) WithShuffle(fn func(n int, swap func(i, j int))) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fn(len(l.Elems), func(i, j int) {
		l.Elems[i], l.Elems[j] = l.Elems[j], l.Elems[i]
	})
}

// VTuple is an immutable fixed-arity tuple value: (a, b, ...).
type VTuple struct {
	Elems []Value
}

// VRef is a borrow-checked reference (&T or &mut T).
type VRef struct {
	Get func() Value
	Set func(Value)
	Mut bool
}

func UnwrapRef(v Value) Value {
	for {
		r, ok := v.(*VRef)
		if !ok {
			return v
		}
		v = r.Get()
	}
}

type VDict struct {
	mu    sync.RWMutex
	M     map[interface{}]Value
	arena *VArena
}

func newDict() *VDict { return &VDict{M: map[interface{}]Value{}} }

func (d *VDict) Len() int {
	d.mu.RLock()
	n := len(d.M)
	d.mu.RUnlock()
	return n
}

func (d *VDict) Get(k interface{}) (Value, bool) {
	d.mu.RLock()
	v, ok := d.M[k]
	d.mu.RUnlock()
	return v, ok
}

func (d *VDict) Has(k interface{}) bool {
	d.mu.RLock()
	_, ok := d.M[k]
	d.mu.RUnlock()
	return ok
}

func (d *VDict) Set(k interface{}, v Value) {
	d.mu.Lock()
	d.M[k] = v
	d.mu.Unlock()
}

func (d *VDict) Delete(k interface{}) bool {
	d.mu.Lock()
	_, ok := d.M[k]
	if ok {
		delete(d.M, k)
	}
	d.mu.Unlock()
	return ok
}

func (d *VDict) Snapshot() map[interface{}]Value {
	d.mu.RLock()
	cp := make(map[interface{}]Value, len(d.M))
	for k, v := range d.M {
		cp[k] = v
	}
	d.mu.RUnlock()
	return cp
}

type dictPair struct {
	K Value
	V Value
}

// sortedKeys returns d's keys in deterministic sorted order matching key string form.
func (d *VDict) sortedKeys() []Value {
	d.mu.RLock()
	keys := make([]Value, 0, len(d.M))
	for k := range d.M {
		keys = append(keys, k)
	}
	d.mu.RUnlock()
	sort.Slice(keys, func(i, j int) bool { return VantaStr(keys[i]) < VantaStr(keys[j]) })
	return keys
}

func (d *VDict) sortedPairs() []dictPair {
	snap := d.Snapshot()
	pairs := make([]dictPair, 0, len(snap))
	for k, v := range snap {
		pairs = append(pairs, dictPair{K: k, V: v})
	}
	sort.Slice(pairs, func(i, j int) bool { return VantaStr(pairs[i].K) < VantaStr(pairs[j].K) })
	return pairs
}

type StructTypeVal struct {
	Name     string
	Fields   []string
	FieldIdx map[string]int
}

type VStruct struct {
	Type   *StructTypeVal
	Fields []Value
	arena  *VArena
}

type EnumTypeVal struct {
	Name         string
	Variants     []string
	VariantArity map[string]int
}

type VEnumCtor struct {
	EnumName string
	Variant  string
	Arity    int
}

type VEnumVal struct {
	EnumName string
	Variant  string
	Fields   []Value
	arena    *VArena
}

type VOption struct {
	Some bool
	Val  Value
}

type VResult struct {
	Ok  bool
	Val Value
}

type VModule struct {
	Name    string
	Members map[string]Value
}

type VChan struct{ Ch chan Value }

// Send delivers v on the channel, blocking until there is room. Sending on a
// closed channel is a catchable runtime error (Go panics instead).
func (c *VChan) Send(v Value, span Span) {
	if err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = RtErr(span, "send on closed channel")
			}
		}()
		c.Ch <- v
		return nil
	}(); err != nil {
		panic(err)
	}
}

// Recv takes the next value; ok is false once the channel is closed and drained.
func (c *VChan) Recv() (Value, bool) {
	v, ok := <-c.Ch
	return v, ok
}

// RecvOrErr is `<-ch`: receiving from a closed, drained channel is a
// catchable runtime error.
func (c *VChan) RecvOrErr(span Span) Value {
	v, ok := <-c.Ch
	if !ok {
		panic(RtErr(span, "receive from closed channel"))
	}
	return v
}

// Close closes the channel; closing it twice is a catchable runtime error.
func (c *VChan) Close(span Span) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = RtErr(span, "close of closed channel")
		}
	}()
	close(c.Ch)
	return nil
}

type VFiber struct {
	done   chan struct{}
	result Value
	err    error
}

func (f *VFiber) isDone() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// VReturnSignal carries a `return` from inside a match arm across the
// compiler-generated match wrapper (VM only; never user-visible).
type VReturnSignal struct{ Val Value }

// VSet is a Vanta set value (insertion-ordered).
type VSet struct {
	mu    sync.RWMutex
	M     map[interface{}]bool
	Order []interface{}
	arena *VArena
}

func newSet() *VSet { return &VSet{M: map[interface{}]bool{}} }

func (s *VSet) Len() int {
	s.mu.RLock()
	n := len(s.M)
	s.mu.RUnlock()
	return n
}

func (s *VSet) Has(v interface{}) bool {
	s.mu.RLock()
	ok := s.M[v]
	s.mu.RUnlock()
	return ok
}

// add inserts v (must be hashable, validated by caller). Returns true if new.
func (s *VSet) add(v interface{}) bool {
	s.mu.Lock()
	if s.M[v] {
		s.mu.Unlock()
		return false
	}
	s.M[v] = true
	s.Order = append(s.Order, v)
	s.mu.Unlock()
	return true
}

func (s *VSet) Delete(v interface{}) bool {
	s.mu.Lock()
	if !s.M[v] {
		s.mu.Unlock()
		return false
	}
	delete(s.M, v)
	for i, e := range s.Order {
		if e == v {
			s.Order = append(s.Order[:i], s.Order[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	return true
}

func (s *VSet) Clear() {
	s.mu.Lock()
	s.M = map[interface{}]bool{}
	s.Order = nil
	s.mu.Unlock()
}

func (s *VSet) SnapshotOrder() []interface{} {
	s.mu.RLock()
	cp := append([]interface{}(nil), s.Order...)
	s.mu.RUnlock()
	return cp
}

func (s *VSet) SnapshotMap() map[interface{}]bool {
	s.mu.RLock()
	cp := make(map[interface{}]bool, len(s.M))
	for k, v := range s.M {
		cp[k] = v
	}
	s.mu.RUnlock()
	return cp
}

// VRegex is a compiled regular expression.
type VRegex struct{ Re *regexp.Regexp }

// VDatetime is a date-time value.
type VDatetime struct{ T time.Time }

// VListener is a TCP listener.
type VListener struct{ L net.Listener }

// VConn is a TCP connection.
type VConn struct {
	C net.Conn
	R *bufio.Reader
}

// VHTTPServer is a running HTTP server.
type VHTTPServer struct {
	Srv  *http.Server
	Addr string
	wg   *sync.WaitGroup
}

// VHTTPRequest is an inbound HTTP request passed to handlers.
type VHTTPRequest struct {
	Method  string
	Path    string
	Headers *VDict
	Body    string
}

// VHTTPResponse is an outbound HTTP response.
type VHTTPResponse struct {
	Status  int64
	Headers *VDict
	Body    string
	// Proto is the response protocol as reported by the transport
	// (e.g. "HTTP/2.0", "HTTP/1.1"); empty for locally constructed
	// responses (http.response).
	Proto string
}

// VGenerator is a suspended generator (yield) object.
//
// The generator body runs on its own goroutine but strictly alternates
// with its consumer: it only advances (from its start, or past a yield)
// after the consumer asks for the next value via Recv. Resume carries
// that request; a nil Resume means a free-running producer.
type VGenerator struct {
	Ch       chan Value
	Err      error
	Stop     chan struct{}
	Resume   chan struct{}
	stopOnce sync.Once
	recvMu   sync.Mutex
}

// Recv asks the generator for its next value and waits for it. ok is
// false once the generator has finished (g.Err holds any failure).
func (g *VGenerator) Recv() (v Value, ok bool) {
	if g.Resume == nil {
		v, ok = <-g.Ch
		return v, ok
	}
	g.recvMu.Lock()
	defer g.recvMu.Unlock()
	select {
	case g.Resume <- struct{}{}:
		v, ok = <-g.Ch
	case v, ok = <-g.Ch:
	}
	return v, ok
}

// awaitResume parks the generator body until the consumer requests the
// next value; it unwinds the body with ctlGenDone if the generator is
// closed first. Called on the generator's own goroutine.
func (g *VGenerator) awaitResume() {
	if g.Resume == nil {
		return
	}
	select {
	case <-g.Resume:
	case <-g.Stop:
		panic(ctlGenDone{})
	}
}

// yield hands v to the consumer and then parks until the next request.
func (g *VGenerator) yield(v Value) {
	select {
	case g.Ch <- v:
	case <-g.Stop:
		panic(ctlGenDone{})
	}
	g.awaitResume()
}

// Close signals the generator to stop at its next yield.
func (g *VGenerator) Close() {
	if g.Stop != nil {
		g.stopOnce.Do(func() { close(g.Stop) })
	}
}

// IsClosed reports whether Close() has already been called on this generator.
func (g *VGenerator) IsClosed() bool {
	if g.Stop == nil {
		return false
	}
	select {
	case <-g.Stop:
		return true
	default:
		return false
	}
}

// ctlGenDone unwinds a generator stopped via Close.
type ctlGenDone struct{}

// VBigInt is an arbitrary-precision integer.
type VBigInt struct{ I *big.Int }

// VDecimal is an exact decimal (rational) number.
type VDecimal struct{ R *big.Rat }

// VArray is a typed numeric array (kind: "i64", "f64", or "u8").
type VArray struct {
	Kind  string
	I     []int64
	F     []float64
	arena *VArena
	Fixed int // >0: fixed-size array of this length (value semantics)
}

// Clone copies the backing slices (value semantics for fixed arrays).
func (a *VArray) Clone() *VArray {
	out := &VArray{Kind: a.Kind, Fixed: a.Fixed, arena: a.arena}
	if a.Kind == "f64" {
		out.F = append([]float64{}, a.F...)
	} else {
		out.I = append([]int64{}, a.I...)
	}
	return out
}

// toFixedArrayValue converts v (list/array/rawbuf) to a fixed-size array of
// the given element kind and length.
func toFixedArrayValue(v Value, kind string, n int, span Span) (*VArray, error) {
	arr := &VArray{Kind: kind, Fixed: n}
	add := func(e Value) error {
		cv, err := arr.convertElem(e, span)
		if err != nil {
			return err
		}
		if kind == "f64" {
			arr.F = append(arr.F, cv.(float64))
		} else {
			arr.I = append(arr.I, cv.(int64))
		}
		return nil
	}
	switch t := v.(type) {
	case *VList:
		elems := t.Snapshot()
		if len(elems) != n {
			return nil, RtErr(span, "fixed array length mismatch: expected %d, got %d", n, len(elems))
		}
		for _, e := range elems {
			if err := add(e); err != nil {
				return nil, err
			}
		}
	case *VArray:
		if t.Len() != n {
			return nil, RtErr(span, "fixed array length mismatch: expected %d, got %d", n, t.Len())
		}
		for _, e := range t.Elems() {
			if err := add(e); err != nil {
				return nil, err
			}
		}
	case *VRawBuf:
		if kind != "u8" && kind != "i64" {
			return nil, RtErr(span, "cannot convert bytes to fixed array of %s", kind)
		}
		if len(t.B) != n {
			return nil, RtErr(span, "fixed array length mismatch: expected %d, got %d", n, len(t.B))
		}
		for _, b := range t.B {
			if err := add(int64(b)); err != nil {
				return nil, err
			}
		}
	default:
		return nil, RtErr(span, "cannot convert %s to fixed array", typeNameOf(v))
	}
	return arr, nil
}

func (a *VArray) Len() int {
	if a.Kind == "f64" {
		return len(a.F)
	}
	return len(a.I)
}

// Elems boxes the elements as Vanta values.
func (a *VArray) Elems() []Value {
	out := make([]Value, 0, a.Len())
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

func (a *VArray) Get(i int) Value {
	if a.Kind == "f64" {
		return a.F[i]
	}
	return a.I[i]
}

// convertElem converts v to the array's element type.
func (a *VArray) convertElem(v Value, span Span) (Value, error) {
	switch a.Kind {
	case "f64":
		f, ok := toFloat(v)
		if !ok {
			return nil, RtErr(span, "array f64 element must be a number, got %s", typeNameOf(v))
		}
		return f, nil
	case "u8":
		iv, ok := ToInt(v)
		if !ok {
			return nil, RtErr(span, "array u8 element must be an int, got %s", typeNameOf(v))
		}
		return wrapIntBits(iv, 8, true), nil
	default: // i64
		iv, ok := ToInt(v)
		if !ok {
			return nil, RtErr(span, "array i64 element must be an int, got %s", typeNameOf(v))
		}
		return iv, nil
	}
}

// Set converts and stores v at index i (i must be in bounds).
func (a *VArray) Set(i int, v Value, span Span) (Value, error) {
	cv, err := a.convertElem(v, span)
	if err != nil {
		return nil, err
	}
	if a.Kind == "f64" {
		a.F[i] = cv.(float64)
	} else {
		a.I[i] = cv.(int64)
	}
	return cv, nil
}

// Push converts and appends v.
func (a *VArray) Push(v Value, span Span) (Value, error) {
	if a.Fixed > 0 {
		return nil, RtErr(span, "cannot push to fixed-size array")
	}
	cv, err := a.convertElem(v, span)
	if err != nil {
		return nil, err
	}
	if a.Kind == "f64" {
		a.F = append(a.F, cv.(float64))
	} else {
		a.I = append(a.I, cv.(int64))
	}
	return a, nil
}

// VArena is an arena allocator region: values allocated from it are
// reclaimed (poisoned) wholesale at free(), without per-value GC work.
type VArena struct {
	Freed bool
	items []Value
}

// checkArena panics if a is a freed arena (use-after-free backstop;
// the checker catches most cases statically).
func checkArena(a *VArena, span Span) {
	if a != nil && a.Freed {
		panic(RtErr(span, "use after arena free"))
	}
}

// arenaOf extracts the owning arena of a heap value, if any.
func arenaOf(v Value) *VArena {
	switch t := v.(type) {
	case *VStruct:
		return t.arena
	case *VList:
		return t.arena
	case *VDict:
		return t.arena
	case *VArray:
		return t.arena
	case *VSet:
		return t.arena
	case *VRawBuf:
		return t.arena
	}
	return nil
}

// checkArenaOf panics if v belongs to a freed arena.
func checkArenaOf(v Value, span Span) {
	checkArena(arenaOf(v), span)
}

// setArenaValue attaches v to arena a (for arena.alloc). Returns false if
// v's type cannot be arena-owned.
func setArenaValue(v Value, a *VArena) bool {
	switch t := v.(type) {
	case *VStruct:
		t.arena = a
	case *VList:
		t.arena = a
	case *VDict:
		t.arena = a
	case *VArray:
		t.arena = a
	case *VSet:
		t.arena = a
	case *VRawBuf:
		t.arena = a
	default:
		return false
	}
	a.items = append(a.items, v)
	return true
}

// VRawBuf is a raw byte buffer (shared backing for slice views).
type VRawBuf struct {
	B []byte
	// arena is set when allocated from an arena (poisoned after free).
	arena *VArena
}

// VRawPtr is a raw pointer into a byte buffer (created only inside
// unsafe blocks; dereferences remain bounds-checked at runtime).
type VRawPtr struct {
	Buf *VRawBuf
	Off int64
}

// VBuiltin is a native function.
type VBuiltin struct {
	Name string
	Fn   func(ctx *CallCtx, args []Value) (Value, error)
}

// VBoundMethod is a method detached from its receiver (field access without call).
type VBoundMethod struct {
	Recv Value
	Name string
	IFn  *IFunc      // interpreter method (struct impl), may be nil
	VMFn *VMFunction // VM method, may be nil
}

// memoEntry is one entry inside VMemoCache's doubly-linked LRU list.
type memoEntry struct {
	key        string
	val        Value
	prev, next *memoEntry
}

// VMemoCache stores memoized function results with optional LRU or arena
// eviction policies and hit/miss/eviction statistics.
type VMemoCache struct {
	mu        sync.Mutex
	Limit     int
	Policy    string // "", "lru", or "arena"
	Hits      int64
	Misses    int64
	Evictions int64
	entries   map[string]*memoEntry
	head      *memoEntry // most recently used
	tail      *memoEntry // least recently used
}

func NewVMemoCache(limit int, policy string) *VMemoCache {
	if policy == "arena" && limit <= 0 {
		limit = 4096
	}
	return &VMemoCache{
		Limit:   limit,
		Policy:  policy,
		entries: map[string]*memoEntry{},
	}
}

func (mc *VMemoCache) moveFront(e *memoEntry) {
	if mc.head == e {
		return
	}
	if e.prev != nil {
		e.prev.next = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	}
	if mc.tail == e {
		mc.tail = e.prev
	}
	e.prev = nil
	e.next = mc.head
	if mc.head != nil {
		mc.head.prev = e
	}
	mc.head = e
	if mc.tail == nil {
		mc.tail = e
	}
}

func (mc *VMemoCache) Get(key string) (Value, bool) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if mc.entries == nil {
		mc.entries = map[string]*memoEntry{}
	}
	if e, ok := mc.entries[key]; ok {
		mc.Hits++
		mc.moveFront(e)
		return e.val, true
	}
	mc.Misses++
	return nil, false
}

func (mc *VMemoCache) Put(key string, val Value) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if mc.entries == nil {
		mc.entries = map[string]*memoEntry{}
	}
	if e, ok := mc.entries[key]; ok {
		e.val = val
		mc.moveFront(e)
		return
	}
	if mc.Limit > 0 && len(mc.entries) >= mc.Limit {
		if mc.Policy == "arena" {
			mc.Evictions += int64(len(mc.entries))
			mc.entries = map[string]*memoEntry{}
			mc.head = nil
			mc.tail = nil
		} else if mc.tail != nil {
			old := mc.tail
			mc.tail = old.prev
			if mc.tail != nil {
				mc.tail.next = nil
			} else {
				mc.head = nil
			}
			delete(mc.entries, old.key)
			mc.Evictions++
		}
	}
	e := &memoEntry{key: key, val: val, next: mc.head}
	if mc.head != nil {
		mc.head.prev = e
	}
	mc.head = e
	if mc.tail == nil {
		mc.tail = e
	}
	mc.entries[key] = e
}

func (mc *VMemoCache) Clear() {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	mc.entries = map[string]*memoEntry{}
	mc.head = nil
	mc.tail = nil
}

func (mc *VMemoCache) Stats() *VDict {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	d := newDict()
	d.M["hits"] = mc.Hits
	d.M["misses"] = mc.Misses
	d.M["evictions"] = mc.Evictions
	d.M["size"] = int64(len(mc.entries))
	d.M["limit"] = int64(mc.Limit)
	return d
}

// CallCtx carries host services to builtins.
type CallCtx struct {
	Out    io.Writer
	ErrOut io.Writer
	In     io.Reader
	Args   []string
	// Call invokes a Vanta callable value (closure / builtin / bound method).
	Call func(fn Value, args []Value) (Value, error)
	// SpawnCtx returns a fresh call context bound to a child VM (used by
	// the HTTP server to invoke handlers concurrently). Nil for the
	// interpreter, where Call is already concurrency-safe.
	SpawnCtx func() *CallCtx
	// MemoCacheOf returns the VM memo cache for a closure value (when running on VM).
	MemoCacheOf func(fn Value) *VMemoCache
	// for input/readline buffering
	LineReader *LineReader
	// Sandbox is nil (or disabled) when no sandbox applies; see sandbox.go.
	Sandbox   *SandboxConfig
	sandboxSt *sandboxState
}

type LineReader struct {
	mu  sync.Mutex
	R   io.Reader
	buf []byte
}

func (lr *LineReader) readline() (string, error) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	for {
		if idx := indexByte(lr.buf, '\n'); idx >= 0 {
			line := string(lr.buf[:idx])
			lr.buf = lr.buf[idx+1:]
			return strings.TrimSuffix(line, "\r"), nil
		}
		chunk := make([]byte, 4096)
		n, err := lr.R.Read(chunk)
		if n > 0 {
			lr.buf = append(lr.buf, chunk[:n]...)
		}
		if err != nil {
			if len(lr.buf) > 0 {
				line := string(lr.buf)
				lr.buf = nil
				return strings.TrimSuffix(line, "\r"), nil
			}
			return "", err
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

// ---- Errors & control flow ----

type VantaError struct {
	Val   Value
	Span  Span
	Msg   string   // if non-empty, Val is this string (runtime errors)
	Trace []string // Vanta-level stack trace (innermost first), set when uncaught
}

func (e *VantaError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return VantaStr(e.Val)
}

func RtErr(span Span, format string, args ...interface{}) *VantaError {
	return &VantaError{Val: fmt.Sprintf(format, args...), Span: span, Msg: fmt.Sprintf(format, args...)}
}

func throwErr(span Span, v Value) *VantaError {
	return &VantaError{Val: v, Span: span}
}

type CtlReturn struct{ Val Value }

// ctlTailCall requests frame replacement by a tail call (interpreter trampoline).
type ctlTailCall struct {
	Fn      *IFunc
	Args    []Value
	Self    Value
	HasSelf bool
	Span    Span
}
type ctlBreak struct{}
type ctlContinue struct{}
type CtlExit struct{ Code int }

// ---- Numeric helpers ----

func isNum(v Value) bool {
	switch v.(type) {
	case int64, float64:
		return true
	}
	return false
}

func toFloat(v Value) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case *VBigInt:
		f, _ := n.I.Float64()
		return f, true
	case *VDecimal:
		f, _ := n.R.Float64()
		return f, true
	}
	return 0, false
}

// toBigIntValue converts int64/*VBigInt to *big.Int.
func toBigIntValue(v Value) (*big.Int, bool) {
	switch n := v.(type) {
	case int64:
		return big.NewInt(n), true
	case *VBigInt:
		return new(big.Int).Set(n.I), true
	}
	return nil, false
}

// toRatValue converts int64/*VBigInt/*VDecimal/float64 to *big.Rat.
func toRatValue(v Value) (*big.Rat, bool) {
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

// decimalString renders a Rat as a terminating decimal when possible,
// otherwise as a fraction a/b.
func decimalString(r *big.Rat) string {
	// terminating check: denominator = 2^a * 5^b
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
	// value * 10^scale is an integer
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

func ToInt(v Value) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case float64:
		return int64(n), true
	}
	return 0, false
}

func truthy(v Value) bool {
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
		return t.Len() > 0
	case *VDict:
		return t.Len() > 0
	case *VOption:
		return t.Some
	case *VRawBuf:
		return len(t.B) > 0
	case *VArray:
		return t.Len() > 0
	case *VBigInt:
		return t.I.Sign() != 0
	case *VDecimal:
		return t.R.Sign() != 0
	}
	return true
}

func valuesEqual(a, b Value) bool {
	if isBigOrDec(a) || isBigOrDec(b) {
		if _, isF := a.(float64); isF {
			af, _ := toFloat(a)
			bf, bok := toFloat(b)
			return bok && af == bf
		}
		if _, isF := b.(float64); isF {
			bf, _ := toFloat(b)
			af, aok := toFloat(a)
			return aok && af == bf
		}
		ar, aok := toRatValue(a)
		br, bok := toRatValue(b)
		return aok && bok && ar.Cmp(br) == 0
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			return ai == bi // exact above 2^53
		}
	}
	if isNum(a) && isNum(b) {
		af, _ := toFloat(a)
		bf, _ := toFloat(b)
		return af == bf
	}
	switch av := a.(type) {
	case nil:
		return OptNorm(b) == nil
	case *VOption:
		// legacy wrapper: a present option equals the value it holds
		return valuesEqual(OptNorm(a), OptNorm(b))
	case *VList:
		bv, ok := b.(*VList)
		if !ok {
			return false
		}
		ae := av.Snapshot()
		be := bv.Snapshot()
		if len(ae) != len(be) {
			return false
		}
		for i := range ae {
			if !valuesEqual(ae[i], be[i]) {
				return false
			}
		}
		return true
	case *VTuple:
		bv, ok := b.(*VTuple)
		if !ok || len(av.Elems) != len(bv.Elems) {
			return false
		}
		for i := range av.Elems {
			if !valuesEqual(av.Elems[i], bv.Elems[i]) {
				return false
			}
		}
		return true
	case *VRef:
		return valuesEqual(av.Get(), UnwrapRef(b))
	case *VDict:
		bv, ok := b.(*VDict)
		if !ok {
			return false
		}
		am := av.Snapshot()
		bm := bv.Snapshot()
		if len(am) != len(bm) {
			return false
		}
		for k, v := range am {
			bvv, ok := bm[k]
			if !ok || !valuesEqual(v, bvv) {
				return false
			}
		}
		return true
	case *VStruct:
		bv, ok := b.(*VStruct)
		if !ok || av.Type.Name != bv.Type.Name || len(av.Fields) != len(bv.Fields) {
			return false
		}
		for i := range av.Fields {
			if !valuesEqual(av.Fields[i], bv.Fields[i]) {
				return false
			}
		}
		return true
	case *VEnumVal:
		bv, ok := b.(*VEnumVal)
		if !ok || av.EnumName != bv.EnumName || av.Variant != bv.Variant || len(av.Fields) != len(bv.Fields) {
			return false
		}
		for i := range av.Fields {
			if !valuesEqual(av.Fields[i], bv.Fields[i]) {
				return false
			}
		}
		return true
	case *VSet:
		bv, ok := b.(*VSet)
		if !ok {
			return false
		}
		am := av.SnapshotMap()
		bm := bv.SnapshotMap()
		if len(am) != len(bm) {
			return false
		}
		for k := range am {
			if !bm[k] {
				return false
			}
		}
		return true
	case *VDatetime:
		bv, ok := b.(*VDatetime)
		if !ok {
			return false
		}
		return av.T.Equal(bv.T)
	case *VRegex:
		bv, ok := b.(*VRegex)
		if !ok {
			return false
		}
		return av.Re.String() == bv.Re.String()
	case *VHTTPResponse:
		bv, ok := b.(*VHTTPResponse)
		return ok && av.Status == bv.Status && av.Body == bv.Body && valuesEqual(av.Headers, bv.Headers)
	case *VRawPtr:
		bv, ok := b.(*VRawPtr)
		return ok && av.Buf == bv.Buf && av.Off == bv.Off
	case *VRawBuf:
		bv, ok := b.(*VRawBuf)
		if !ok || len(av.B) != len(bv.B) {
			return false
		}
		for i := range av.B {
			if av.B[i] != bv.B[i] {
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
			if !valuesEqual(av.Elems()[i], bv.Elems()[i]) {
				return false
			}
		}
		return true
	case *VResult:
		bv, ok := b.(*VResult)
		if !ok || av.Ok != bv.Ok {
			return false
		}
		return valuesEqual(av.Val, bv.Val)
	}
	return a == b
}

// compareVals orders numbers/strings/bools. Returns -1/0/1 and ok=false if incomparable.
func isBigOrDec(v Value) bool {
	switch v.(type) {
	case *VBigInt, *VDecimal:
		return true
	}
	return false
}

func cmpFloats(af, bf float64) int {
	if af < bf {
		return -1
	}
	if af > bf {
		return 1
	}
	return 0
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareVals(a, b Value) (int, bool) {
	if isBigOrDec(a) || isBigOrDec(b) {
		if _, isF := a.(float64); isF {
			af, _ := toFloat(a)
			bf, bok := toFloat(b)
			if !bok {
				return 0, false
			}
			return cmpFloats(af, bf), true
		}
		if _, isF := b.(float64); isF {
			bf, _ := toFloat(b)
			af, aok := toFloat(a)
			if !aok {
				return 0, false
			}
			return cmpFloats(af, bf), true
		}
		ar, aok := toRatValue(a)
		br, bok := toRatValue(b)
		if !aok || !bok {
			return 0, false
		}
		return ar.Cmp(br), true
	}
	if ai, ok := a.(int64); ok {
		if bi, ok := b.(int64); ok {
			// exact: ints above 2^53 must not collapse to the same float
			return cmpInt64(ai, bi), true
		}
	}
	if isNum(a) && isNum(b) {
		af, _ := toFloat(a)
		bf, _ := toFloat(b)
		if af < bf {
			return -1, true
		}
		if af > bf {
			return 1, true
		}
		return 0, true
	}
	switch av := a.(type) {
	case string:
		if bv, ok := b.(string); ok {
			if av < bv {
				return -1, true
			}
			if av > bv {
				return 1, true
			}
			return 0, true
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
			return ai - bi, true
		}
	}
	return 0, false
}

// float formatting matching results in tests: integral floats print without decimal in some langs; Vanta prints 2.0 as "2"
func formaTFloat(f float64) string {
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

// vantaStr renders a value the way print/str see it.
func VantaStr(v Value) string {
	var sb strings.Builder
	writeValueStr(&sb, v, false)
	return sb.String()
}

func writeValueStr(sb *strings.Builder, v Value, quoted bool) {
	// rendering a value reads it: freed-arena values are rejected like any
	// other use (as --native does)
	checkArenaOf(v, Span{})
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
		sb.WriteString(formaTFloat(t))
	case string:
		if quoted {
			sb.WriteString(strconv.Quote(t))
		} else {
			sb.WriteString(t)
		}
	case *VList:
		sb.WriteString("[")
		for i, e := range t.Snapshot() {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeValueStr(sb, e, true)
		}
		sb.WriteString("]")
	case *VTuple:
		sb.WriteString("(")
		for i, e := range t.Elems {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeValueStr(sb, e, true)
		}
		if len(t.Elems) == 1 {
			sb.WriteString(",")
		}
		sb.WriteString(")")
	case *VRef:
		writeValueStr(sb, t.Get(), quoted)
	case *VDict:
		// deterministic: sort keys by their string form
		pairs := t.sortedPairs()
		sb.WriteString("{")
		for i, p := range pairs {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeValueStr(sb, p.K, true)
			sb.WriteString(": ")
			writeValueStr(sb, p.V, true)
		}
		sb.WriteString("}")
	case *VStruct:
		sb.WriteString(t.Type.Name)
		sb.WriteString("(")
		for i, f := range t.Fields {
			if i > 0 {
				sb.WriteString(", ")
			}
			if i < len(t.Type.Fields) {
				sb.WriteString(t.Type.Fields[i])
				sb.WriteString(": ")
			}
			writeValueStr(sb, f, true)
		}
		sb.WriteString(")")
	case *VOption:
		// a present option prints as the value it holds
		writeValueStr(sb, OptNorm(t), quoted)
	case *VResult:
		if t.Ok {
			sb.WriteString("Ok(")
		} else {
			sb.WriteString("Err(")
		}
		writeValueStr(sb, t.Val, true)
		sb.WriteString(")")
	case *VModule:
		sb.WriteString("<module ")
		sb.WriteString(t.Name)
		sb.WriteString(">")
	case *VChan:
		sb.WriteString("<chan>")
	case *VFiber:
		sb.WriteString("<fiber>")
	case *IFunc:
		sb.WriteString("<fn ")
		if t.Name != "" {
			sb.WriteString(t.Name)
		} else {
			sb.WriteString("anonymous")
		}
		sb.WriteString(">")
	case *VMClosure:
		sb.WriteString("<fn ")
		if t.Fn.Name != "" {
			sb.WriteString(t.Fn.Name)
		} else {
			sb.WriteString("anonymous")
		}
		sb.WriteString(">")
	case *VBuiltin:
		sb.WriteString("<builtin ")
		sb.WriteString(t.Name)
		sb.WriteString(">")
	case *VReturnSignal:
		sb.WriteString("<return>")
	case *VSet:
		sb.WriteString("{")
		for i, e := range t.SnapshotOrder() {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeValueStr(sb, e, true)
		}
		sb.WriteString("}")
	case *VRegex:
		sb.WriteString("<regex ")
		sb.WriteString(strconv.Quote(t.Re.String()))
		sb.WriteString(">")
	case *VDatetime:
		sb.WriteString(t.T.Format("2006-01-02 15:04:05"))
	case *VListener:
		sb.WriteString("<listener>")
	case *VConn:
		sb.WriteString("<conn>")
	case *VHTTPServer:
		sb.WriteString("<http-server>")
	case *VHTTPRequest:
		sb.WriteString("<http-request ")
		sb.WriteString(t.Method)
		sb.WriteString(" ")
		sb.WriteString(t.Path)
		sb.WriteString(">")
	case *VBigInt:
		sb.WriteString(t.I.String())
	case *VDecimal:
		sb.WriteString(decimalString(t.R))
	case *VRawBuf:
		sb.WriteString("<bytes ")
		sb.WriteString(strconv.Itoa(len(t.B)))
		sb.WriteString(">")
	case *VArray:
		sb.WriteString("[")
		for i, e := range t.Elems() {
			if i > 0 {
				sb.WriteString(", ")
			}
			writeValueStr(sb, e, true)
		}
		sb.WriteString("]")
	case *VRawPtr:
		sb.WriteString("<ptr ")
		sb.WriteString(strconv.FormatInt(t.Off, 10))
		sb.WriteString(">")
	case *VGenerator:
		sb.WriteString("<generator>")
	case *VHTTPResponse:
		sb.WriteString("Response(")
		sb.WriteString(strconv.FormatInt(t.Status, 10))
		sb.WriteString(", ")
		writeValueStr(sb, t.Body, true)
		sb.WriteString(")")
	case *VBoundMethod:
		if t.IFn != nil {
			sb.WriteString("<method ")
			sb.WriteString(t.IFn.Name)
			sb.WriteString(">")
		} else if t.VMFn != nil {
			sb.WriteString("<method ")
			sb.WriteString(t.VMFn.Name)
			sb.WriteString(">")
		} else {
			sb.WriteString("<bound ")
			sb.WriteString(t.Name)
			sb.WriteString(">")
		}
	case *StructTypeVal:
		sb.WriteString("<struct ")
		sb.WriteString(t.Name)
		sb.WriteString(">")
	case *EnumTypeVal:
		sb.WriteString("<enum ")
		sb.WriteString(t.Name)
		sb.WriteString(">")
	case *VEnumCtor:
		sb.WriteString("<enum ctor ")
		sb.WriteString(t.EnumName)
		sb.WriteString(".")
		sb.WriteString(t.Variant)
		sb.WriteString(">")
	case *VEnumVal:
		sb.WriteString(t.EnumName)
		sb.WriteString(".")
		sb.WriteString(t.Variant)
		if len(t.Fields) > 0 {
			sb.WriteString("(")
			for i, f := range t.Fields {
				if i > 0 {
					sb.WriteString(", ")
				}
				writeValueStr(sb, f, true)
			}
			sb.WriteString(")")
		}
	default:
		sb.WriteString(fmt.Sprintf("%v", v))
	}
}

// typeNameOf returns the Vanta type name for `type(x)` and error messages.
func typeNameOf(v Value) string {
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
	case *VDict:
		return "map"
	case *VStruct:
		return t.Type.Name
	case *VOption:
		return typeNameOf(OptNorm(t))
	case *VResult:
		return "result"
	case *IFunc, *VMClosure, *VBuiltin, *VBoundMethod:
		return "fn"
	case *VFiber:
		return "fiber"
	case *VChan:
		return "chan"
	case *VModule:
		return "module"
	case *StructTypeVal:
		return "type"
	case *EnumTypeVal:
		return "type"
	case *VEnumCtor:
		return "fn"
	case *VEnumVal:
		return t.EnumName
	case *VReturnSignal:
		return "return-signal"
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
	case *VHTTPRequest:
		return "http-request"
	case *VHTTPResponse:
		return "http-response"
	case *VRawPtr:
		return "rawptr"
	case *VGenerator:
		return "generator"
	case *VBigInt:
		return "bigint"
	case *VDecimal:
		return "decimal"
	case *VRawBuf:
		return "bytes"
	case *VArray:
		return "array"
	}
	return fmt.Sprintf("%T", v)
}

// hashKey validates a dict key and returns the comparable form.
func hashKey(v Value) (interface{}, bool) {
	switch v.(type) {
	case int64, float64, bool, string:
		return v, true
	}
	return nil, false
}

// numericBinary applies + - * / % ** with Vanta semantics. span for errors.
func numericBinary(op string, a, b Value, span Span) (Value, error) {
	if _, isDec := a.(*VDecimal); isDec {
		return decimalBinary(op, a, b, span)
	}
	if _, isDec := b.(*VDecimal); isDec {
		return decimalBinary(op, a, b, span)
	}
	if isBigOrDec(a) || isBigOrDec(b) {
		_, aFloat := a.(float64)
		_, bFloat := b.(float64)
		if aFloat || bFloat {
			// fall through to float arithmetic below
		} else {
			return bigIntBinary(op, a, b, span)
		}
	}
	// string + string handled by caller
	if ai, aok := a.(int64); aok {
		if bi, bok := b.(int64); bok {
			switch op {
			case "+":
				r, ok := checkedAdd64(ai, bi)
				if !ok {
					return nil, RtErr(span, "integer overflow")
				}
				return r, nil
			case "-":
				r, ok := checkedSub64(ai, bi)
				if !ok {
					return nil, RtErr(span, "integer overflow")
				}
				return r, nil
			case "*":
				r, ok := checkedMul64(ai, bi)
				if !ok {
					return nil, RtErr(span, "integer overflow")
				}
				return r, nil
			case "/":
				if bi == 0 {
					return nil, RtErr(span, "division by zero")
				}
				if ai == math.MinInt64 && bi == -1 {
					return nil, RtErr(span, "integer overflow")
				}
				return ai / bi, nil
			case "%":
				if bi == 0 {
					return nil, RtErr(span, "modulo by zero")
				}
				if ai == math.MinInt64 && bi == -1 {
					return nil, RtErr(span, "integer overflow")
				}
				return ai % bi, nil
			case "**":
				if bi < 0 {
					return math.Pow(float64(ai), float64(bi)), nil
				}
				r, ok := checkedPow64(ai, bi)
				if !ok {
					return nil, RtErr(span, "integer overflow")
				}
				return r, nil
			}
		}
	}
	af, aok := toFloat(a)
	bf, bok := toFloat(b)
	if !aok || !bok {
		return nil, RtErr(span, "operator %s requires numbers, got %s and %s", op, typeNameOf(a), typeNameOf(b))
	}
	switch op {
	case "+":
		return af + bf, nil
	case "-":
		return af - bf, nil
	case "*":
		return af * bf, nil
	case "/":
		return af / bf, nil
	case "%":
		return math.Mod(af, bf), nil
	case "**":
		return math.Pow(af, bf), nil
	}
	return nil, RtErr(span, "unknown operator %s", op)
}

// bitBinary applies &, |, ^, <<, >> with int64 semantics.
func bitBinary(op string, a, b Value, span Span) (Value, error) {
	ai, aok := a.(int64)
	bi, bok := b.(int64)
	if !aok || !bok {
		return nil, RtErr(span, "operator %s requires int operands, got %s and %s", op, typeNameOf(a), typeNameOf(b))
	}
	switch op {
	case "&":
		return ai & bi, nil
	case "|":
		return ai | bi, nil
	case "^":
		return ai ^ bi, nil
	case "<<":
		if bi < 0 {
			return nil, RtErr(span, "negative shift count")
		}
		if bi >= 64 {
			return nil, RtErr(span, "shift count out of range")
		}
		return ai << uint(bi), nil
	case ">>":
		if bi < 0 {
			return nil, RtErr(span, "negative shift count")
		}
		if bi >= 64 {
			return nil, RtErr(span, "shift count out of range")
		}
		return ai >> uint(bi), nil
	}
	return nil, RtErr(span, "unknown bitwise operator %s", op)
}

func bitNot(v Value, span Span) (Value, error) {
	if ai, ok := v.(int64); ok {
		return ^ai, nil
	}
	return nil, RtErr(span, "operator ~ requires an int operand, got %s", typeNameOf(v))
}

// wrapIntBits wraps an int64 value to the given width (two's complement),
// matching Go conversion semantics.
func wrapIntBits(v int64, bits int, unsigned bool) int64 {
	switch bits {
	case 8:
		if unsigned {
			return int64(uint8(v))
		}
		return int64(int8(v))
	case 16:
		if unsigned {
			return int64(uint16(v))
		}
		return int64(int16(v))
	case 32:
		if unsigned {
			return int64(uint32(v))
		}
		return int64(int32(v))
	}
	return v
}

func bigIntBinary(op string, a, b Value, span Span) (Value, error) {
	ai, aok := toBigIntValue(a)
	bi, bok := toBigIntValue(b)
	if !aok || !bok {
		return nil, RtErr(span, "operator %s requires numbers, got %s and %s", op, typeNameOf(a), typeNameOf(b))
	}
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
			return nil, RtErr(span, "division by zero")
		}
		r.Quo(ai, bi)
	case "%":
		if bi.Sign() == 0 {
			return nil, RtErr(span, "modulo by zero")
		}
		r.Rem(ai, bi)
	case "**":
		if bi.Sign() < 0 {
			af, _ := toFloat(a)
			bf, _ := toFloat(b)
			return math.Pow(af, bf), nil
		}
		if !bi.IsInt64() || bi.Int64() > 100000 {
			return nil, RtErr(span, "exponent too large")
		}
		r.Exp(ai, bi, nil)
	default:
		return nil, RtErr(span, "unknown operator %s", op)
	}
	return &VBigInt{I: r}, nil
}

func decimalBinary(op string, a, b Value, span Span) (Value, error) {
	ar, aok := toRatValue(a)
	br, bok := toRatValue(b)
	if !aok || !bok {
		return nil, RtErr(span, "operator %s requires numbers, got %s and %s", op, typeNameOf(a), typeNameOf(b))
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
			return nil, RtErr(span, "division by zero")
		}
		r.Quo(ar, br)
	case "%":
		if br.Sign() == 0 {
			return nil, RtErr(span, "modulo by zero")
		}
		q := new(big.Rat).Quo(ar, br)
		trunc := new(big.Int).Quo(q.Num(), q.Denom())
		r.Sub(ar, new(big.Rat).Mul(new(big.Rat).SetInt(trunc), br))
	case "**":
		if !br.IsInt() {
			af, _ := ar.Float64()
			bf, _ := br.Float64()
			return math.Pow(af, bf), nil
		}
		exp := br.Num()
		if !exp.IsInt64() || exp.Int64() > 1000 || exp.Int64() < -1000 {
			return nil, RtErr(span, "exponent too large")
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
		return nil, RtErr(span, "unknown operator %s", op)
	}
	return &VDecimal{R: r}, nil
}

// valueReferences reports whether target (a *VStruct) is reachable from
// root through struct fields and container elements (identity comparison
// for the struct itself, deep equality not required).
func valueReferences(root, target Value) bool {
	if root == nil || target == nil {
		return false
	}
	seen := map[interface{}]bool{}
	var visit func(v Value) bool
	visit = func(v Value) bool {
		if v == nil {
			return false
		}
		if v == target {
			return true
		}
		switch t := v.(type) {
		case *VStruct:
			if seen[t] {
				return false
			}
			seen[t] = true
			for _, f := range t.Fields {
				if visit(f) {
					return true
				}
			}
		case *VList:
			if seen[t] {
				return false
			}
			seen[t] = true
			for _, e := range t.Snapshot() {
				if visit(e) {
					return true
				}
			}
		case *VDict:
			if seen[t] {
				return false
			}
			seen[t] = true
			for k, val := range t.Snapshot() {
				if visit(k) || visit(val) {
					return true
				}
			}
		case *VArray:
			if seen[t] {
				return false
			}
			seen[t] = true
			for _, e := range t.Elems() {
				if visit(e) {
					return true
				}
			}
		case *VSet:
			if seen[t] {
				return false
			}
			seen[t] = true
			for _, e := range t.SnapshotOrder() {
				if visit(e) {
					return true
				}
			}
		case *VReturnSignal:
			return visit(t.Val)
		}
		return false
	}
	return visit(root)
}

func checkedAdd64(a, b int64) (int64, bool) {
	r := a + b
	return r, ((a ^ r) & (b ^ r)) >= 0
}

func checkedSub64(a, b int64) (int64, bool) {
	r := a - b
	return r, ((a ^ b) & (a ^ r)) >= 0
}

func checkedMul64(a, b int64) (int64, bool) {
	if int64(int32(a)) == a && int64(int32(b)) == b {
		return a * b, true
	}
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == math.MinInt64 && b == -1 || a == -1 && b == math.MinInt64 {
		return 0, false
	}
	r := a * b
	return r, r/a == b
}

func checkedPow64(base, exp int64) (int64, bool) {
	if exp == 0 || base == 1 {
		return 1, true
	}
	if base == -1 {
		if exp&1 == 0 {
			return 1, true
		}
		return -1, true
	}
	if base == 0 {
		return 0, true
	}
	res := int64(1)
	for exp > 0 {
		if exp&1 != 0 {
			var ok bool
			res, ok = checkedMul64(res, base)
			if !ok {
				return 0, false
			}
		}
		exp >>= 1
		if exp > 0 {
			var ok bool
			base, ok = checkedMul64(base, base)
			if !ok {
				return 0, false
			}
		}
	}
	return res, true
}

// floatToIntChecked converts a finite float within [MinInt64, 2^63) to int64,
// raising a runtime error on NaN, Inf, or out-of-range values.
func floatToIntChecked(f float64, span Span) (int64, error) {
	switch {
	case f != f:
		return 0, RtErr(span, "cannot convert NaN to int")
	case math.IsInf(f, 0):
		return 0, RtErr(span, "cannot convert inf to int")
	case f >= 9223372036854775808.0 || f < -9223372036854775808.0:
		return 0, RtErr(span, "integer overflow")
	}
	return int64(f), nil
}

// deepCopyValue implements copy(x): an independent deep copy of a value.
// Lists, maps, sets, tuples, options, results, structs, enum values and typed
// arrays are copied recursively; everything else (numbers, strings, functions,
// handles such as channels, buffers and files) is returned as is.
func deepCopyValue(v Value) Value {
	switch x := v.(type) {
	case *VRef:
		return deepCopyValue(UnwrapRef(x))
	case *VList:
		snap := x.Snapshot()
		out := &VList{Elems: make([]Value, len(snap))}
		for i, e := range snap {
			out.Elems[i] = deepCopyValue(e)
		}
		return out
	case *VTuple:
		out := &VTuple{Elems: make([]Value, len(x.Elems))}
		for i, e := range x.Elems {
			out.Elems[i] = deepCopyValue(e)
		}
		return out
	case *VDict:
		out := newDict()
		for k, e := range x.Snapshot() {
			out.M[k] = deepCopyValue(e)
		}
		return out
	case *VSet:
		out := newSet()
		for _, k := range x.SnapshotOrder() {
			out.add(k)
		}
		return out
	case *VStruct:
		out := &VStruct{Type: x.Type, Fields: make([]Value, len(x.Fields))}
		for i, e := range x.Fields {
			out.Fields[i] = deepCopyValue(e)
		}
		return out
	case *VEnumVal:
		out := &VEnumVal{EnumName: x.EnumName, Variant: x.Variant, Fields: make([]Value, len(x.Fields))}
		for i, e := range x.Fields {
			out.Fields[i] = deepCopyValue(e)
		}
		return out
	case *VOption:
		if x.Some {
			return &VOption{Some: true, Val: deepCopyValue(x.Val)}
		}
		return x
	case *VResult:
		return &VResult{Ok: x.Ok, Val: deepCopyValue(x.Val)}
	case *VArray:
		out := x.Clone()
		out.arena = nil
		return out
	}
	return v
}
