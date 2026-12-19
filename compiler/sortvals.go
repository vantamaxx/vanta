package compiler

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"
)

// sortValuesStable sorts elems in place by compareVals, stably. It is the
// single implementation behind sort()/sorted() on the interpreter and VM.
//
// Homogeneous int, float and string lists take a typed pdqsort: for them,
// elements that compare equal are indistinguishable (ints and strings by
// value; floats once NaN and -0.0 are excluded), so an unstable sort gives
// exactly the stable result. Everything else uses the generic stable sort.
func sortValuesStable(elems []Value, errMsg string) error {
	if len(elems) < 2 {
		return nil
	}
	switch elems[0].(type) {
	case int64:
		if allOfType[int64](elems) {
			slices.SortFunc(elems, func(a, b Value) int { return cmp.Compare(a.(int64), b.(int64)) })
			return nil
		}
	case float64:
		if floatsSortableUnstable(elems) {
			slices.SortFunc(elems, func(a, b Value) int {
				af, bf := a.(float64), b.(float64)
				if af < bf {
					return -1
				}
				if af > bf {
					return 1
				}
				return 0
			})
			return nil
		}
	case string:
		if allOfType[string](elems) {
			slices.SortFunc(elems, func(a, b Value) int { return strings.Compare(a.(string), b.(string)) })
			return nil
		}
	}
	var serr error
	sort.SliceStable(elems, func(i, j int) bool {
		c, ok := compareVals(elems[i], elems[j])
		if !ok {
			serr = RtErr(Span{}, "%s", errMsg)
			return false
		}
		return c < 0
	})
	return serr
}

func allOfType[T any](elems []Value) bool {
	for _, e := range elems {
		if _, ok := e.(T); !ok {
			return false
		}
	}
	return true
}

// floatsSortableUnstable: all float64, no NaN (compares equal to everything)
// and no -0.0 (equal to 0.0 but prints differently).
func floatsSortableUnstable(elems []Value) bool {
	for _, e := range elems {
		f, ok := e.(float64)
		if !ok || f != f || (f == 0 && math.Signbit(f)) {
			return false
		}
	}
	return true
}

// tallyValues counts each distinct element: list.tally() -> map<T, int>.
// Elements must be int, string or bool (the hashable kinds every backend
// keys maps by).
func tallyValues(elems []Value) (*VDict, error) {
	counts := make(map[interface{}]int64, 64)
	for _, e := range elems {
		switch e.(type) {
		case int64, string, bool:
			counts[e]++
		default:
			return nil, RtErr(Span{}, "tally() needs int, string or bool elements, got %s", typeNameOf(e))
		}
	}
	d := &VDict{M: make(map[interface{}]Value, len(counts))}
	for k, n := range counts {
		d.M[k] = n
	}
	return d, nil
}
