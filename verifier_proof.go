// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
)

// Machine-readable proof status (Roadmap Milestone B).
//
// runStaticVerifier records one ProofObligation per proof site it
// evaluates in its recording pass:
//
//   - bounds:   one per list/array/fixed-array index expression
//     the verifier evaluates (kind "bounds").
//   - contract: one per requires clause per call site of a top-level
//     function, and one per ensures clause per function with ensures
//     (kind "contract").
//   - overflow: one per int arithmetic expression the verifier
//     evaluates: + - * / % **, unary -, compound assignment, and
//     abs(...). Division/modulo by zero and MinInt64 / -1 are grouped
//     under this kind (the JSON schema's four kinds have no separate
//     div-zero kind); the detail names the exact trap.
//   - shift:    one per << / >> int expression (the shift count must
//     lie in 0..63).
//
// Status is "proven" when the obligation holds on every evaluation
// the verifier's abstract state describes, "violated" when it fails
// on every evaluation (a proven violation: the same facts reported in
// VerifyInfo.StaticViolations), and "unknown" otherwise. Unknown is
// the conservative default: the verifier could not follow the value,
// an opaque call may have changed it, a loop did not stabilise, and
// so on. Unknown obligations keep their runtime checks.
//
// Strict mode (vanta check/run/build/test --strict, and the older
// spellings --verify on check and --strict-contracts on build) is
// defined entirely over this status: it rejects a program iff it has
// at least one "violated" obligation. "unknown" obligations never
// reject, and "proven" programs pass unchanged. See
// VerifyInfo.StrictViolations.

const (
	ProofKindBounds   = "bounds"
	ProofKindContract = "contract"
	ProofKindOverflow = "overflow"
	ProofKindShift    = "shift"
)

const (
	ProofStatusProven   = "proven"
	ProofStatusViolated = "violated"
	ProofStatusUnknown  = "unknown"
)

// ProofObligation is one proof site with its verifier verdict.
//
// The JSON form is exactly
//
//	{"kind":"bounds|contract|overflow|shift","status":"proven|violated|unknown","detail":"..."}
//
// (Span is omitted from JSON on purpose: a diagnostics emitter
// already carries the span in its own fields and can format this
// span with Span.String() if it wants it inside the proof object.)
// ProofObligationJSON returns that exact object as a map for callers
// that build their JSON by hand.
type ProofObligation struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Span   Span   `json:"-"`
	Detail string `json:"detail"`
}

// ProofSummary counts obligations by status. Its JSON form is
// exactly {"proven":N,"unknown":M,"violated":K}.
type ProofSummary struct {
	Proven   int `json:"proven"`
	Unknown  int `json:"unknown"`
	Violated int `json:"violated"`
}

// ProofObligations returns the obligations collected by
// runStaticVerifier, sorted by span. The slice is a copy; it is nil
// when the verifier did not run or aborted (Aborted) -- in that case
// nothing is proved and every obligation is effectively unknown, so
// strict mode rejects nothing.
func (v *VerifyInfo) ProofObligations() []ProofObligation {
	if v == nil || len(v.obligations) == 0 {
		return nil
	}
	out := make([]ProofObligation, len(v.obligations))
	copy(out, v.obligations)
	return out
}

// ProofSummary counts ProofObligations by status.
func (v *VerifyInfo) ProofSummary() ProofSummary {
	var s ProofSummary
	if v == nil {
		return s
	}
	for _, o := range v.obligations {
		switch o.Status {
		case ProofStatusProven:
			s.Proven++
		case ProofStatusViolated:
			s.Violated++
		default:
			s.Unknown++
		}
	}
	return s
}

// ViolatedObligations returns the proven violations: exactly the
// obligations strict mode rejects on.
func (v *VerifyInfo) ViolatedObligations() []ProofObligation {
	if v == nil {
		return nil
	}
	var out []ProofObligation
	for _, o := range v.obligations {
		if o.Status == ProofStatusViolated {
			out = append(out, o)
		}
	}
	return out
}

// StrictViolations renders the violated obligations as diagnostic
// lines "<span>: <detail>" -- byte-identical to the corresponding
// VerifyInfo.StaticViolations entries for bounds and contracts.
func (v *VerifyInfo) StrictViolations() []string {
	viol := v.ViolatedObligations()
	if len(viol) == 0 {
		return nil
	}
	out := make([]string, len(viol))
	for i, o := range viol {
		out[i] = fmt.Sprintf("%s: %s", o.Span.String(), o.Detail)
	}
	return out
}

// ProofSummaryJSON renders the summary in the exact shape
// {"proven":N,"unknown":M,"violated":K}, for a diagnostics emitter
// to embed verbatim. ProofSummaryJSON(nil) is all zeros.
func ProofSummaryJSON(info *VerifyInfo) map[string]any {
	s := info.ProofSummary()
	return map[string]any{
		"proven":   s.Proven,
		"unknown":  s.Unknown,
		"violated": s.Violated,
	}
}

// ProofObligationJSON renders one obligation in the exact shape
// {"status":"proven|violated|unknown","kind":"bounds|contract|overflow|shift","detail":"..."},
// for a diagnostics emitter to embed verbatim as a diagnostic's
// "proof" object.
func ProofObligationJSON(o ProofObligation) map[string]any {
	return map[string]any{
		"status": o.Status,
		"kind":   o.Kind,
		"detail": o.Detail,
	}
}

// ProofObligationsJSON renders every obligation of info with
// ProofObligationJSON.
func ProofObligationsJSON(info *VerifyInfo) []map[string]any {
	obs := info.ProofObligations()
	if len(obs) == 0 {
		return nil
	}
	out := make([]map[string]any, len(obs))
	for i, o := range obs {
		out[i] = ProofObligationJSON(o)
	}
	return out
}

// ---- collection (used by verifier.go) ----

type reqClauseKey struct {
	call *CallExpr
	idx  int
}

type ensClauseKey struct {
	decl *FnDecl
	idx  int
}

type reqClauseInfo struct {
	decl *FnDecl
	req  Expr
}

func statusOf(proven bool, violated bool) string {
	switch {
	case violated:
		return ProofStatusViolated
	case proven:
		return ProofStatusProven
	default:
		return ProofStatusUnknown
	}
}

func spanLess(a, b Span) bool {
	if a.File != b.File {
		return a.File < b.File
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	if a.Col != b.Col {
		return a.Col < b.Col
	}
	if a.EndLine != b.EndLine {
		return a.EndLine < b.EndLine
	}
	return a.EndCol < b.EndCol
}

// buildProofObligations synthesises the per-site obligations from the
// verifier's recording maps. Status precedence is violated > proven >
// unknown, mirroring recordAnd: a site is proven only if every
// recording evaluation proved it.
func (v *staticVerifier) buildProofObligations() {
	var out []ProofObligation

	for ix, st := range v.boundsSt {
		text := contractExprText(ix)
		detail, viol := v.boundsViol[ix]
		status := statusOf(st > 0, viol)
		switch status {
		case ProofStatusProven:
			detail = fmt.Sprintf("index proved in range: %s", text)
		case ProofStatusUnknown:
			detail = fmt.Sprintf("index not proved in range; runtime bounds check retained: %s", text)
		}
		out = append(out, ProofObligation{Kind: ProofKindBounds, Status: status, Span: ix.GetSpan(), Detail: detail})
	}

	for key, st := range v.reqClauseSt {
		info := v.reqInfo[key]
		detail, viol := v.reqViol[key]
		status := statusOf(st > 0, viol)
		fnName := ""
		reqText := ""
		if info.decl != nil {
			fnName = info.decl.Name
		}
		if info.req != nil {
			reqText = contractExprText(info.req)
		}
		switch status {
		case ProofStatusProven:
			detail = fmt.Sprintf("requires proved calling %s: requires '%s'", fnName, reqText)
		case ProofStatusUnknown:
			detail = fmt.Sprintf("requires not proved; runtime contract check retained calling %s: requires '%s'", fnName, reqText)
		}
		out = append(out, ProofObligation{Kind: ProofKindContract, Status: status, Span: key.call.GetSpan(), Detail: detail})
	}

	for _, d := range v.ensuresFns {
		res := v.ensuresRes[d]
		for i, ens := range d.Ensures {
			key := ensClauseKey{decl: d, idx: i}
			detail, viol := v.ensViol[key]
			proven := i < len(res) && res[i]
			status := statusOf(proven, viol)
			switch status {
			case ProofStatusProven:
				detail = fmt.Sprintf("ensures proved in %s: ensures '%s'", d.Name, contractExprText(ens))
			case ProofStatusUnknown:
				detail = fmt.Sprintf("ensures not proved; runtime contract check retained in %s: ensures '%s'", d.Name, contractExprText(ens))
			}
			out = append(out, ProofObligation{Kind: ProofKindContract, Status: status, Span: ens.GetSpan(), Detail: detail})
		}
	}

	for node, st := range v.arithSt {
		kind := v.arithKind[node]
		if kind == "" {
			kind = ProofKindOverflow
		}
		detail, viol := v.arithViol[node]
		status := statusOf(st > 0, viol)
		if status != ProofStatusViolated {
			text := contractExprText(node)
			switch {
			case kind == ProofKindShift && status == ProofStatusProven:
				detail = fmt.Sprintf("shift count proved in range 0..63: %s", text)
			case kind == ProofKindShift:
				detail = fmt.Sprintf("shift count not proved in range 0..63; runtime check retained: %s", text)
			case status == ProofStatusProven:
				detail = fmt.Sprintf("arithmetic proved free of int64 overflow and division-by-zero traps: %s", text)
			default:
				detail = fmt.Sprintf("arithmetic not proved free of int64 overflow/division traps; runtime checks retained: %s", text)
			}
		}
		out = append(out, ProofObligation{Kind: kind, Status: status, Span: node.GetSpan(), Detail: detail})
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if spanLess(a.Span, b.Span) {
			return true
		}
		if spanLess(b.Span, a.Span) {
			return false
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Detail != b.Detail {
			return a.Detail < b.Detail
		}
		return a.Status < b.Status
	})
	v.info.obligations = out
}

// recordArith judges one evaluated int binary operation (or compound
// assignment, whose op is the stripped AssignExpr op) in env and
// records its obligation.
func (v *staticVerifier) recordArith(node Expr, op string, l, r aval, env *vEnv) {
	if !v.rec || env == nil || env.dead {
		return
	}
	kind, proven, violated := arithSafety(op, env.bounds(l), env.bounds(r))
	v.recordArithResult(node, kind, proven, violated)
}

// recordNeg judges -(x): overflow iff x is always MinInt64.
func (v *staticVerifier) recordNeg(node Expr, x aval, env *vEnv) {
	if !v.rec || env == nil || env.dead {
		return
	}
	bx := env.bounds(x)
	violated := ""
	if bx.isConst() && bx.lo == vNegInf {
		violated = "static arithmetic violation: unary '-' of MinInt64 always overflows int64"
	}
	v.recordArithResult(node, ProofKindOverflow, bx.lo != vNegInf, violated)
}

// recordAbs judges abs(x): overflow iff x is always MinInt64.
func (v *staticVerifier) recordAbs(node Expr, x aval, env *vEnv) {
	if !v.rec || env == nil || env.dead {
		return
	}
	bx := env.bounds(x)
	violated := ""
	if bx.isConst() && bx.lo == vNegInf {
		violated = "static arithmetic violation: abs(MinInt64) always overflows int64"
	}
	v.recordArithResult(node, ProofKindOverflow, bx.lo != vNegInf, violated)
}

// recordArithResult folds one evaluated arithmetic site into the
// recording maps (AND semantics, like recordAnd) and, for a proven
// violation, into StaticViolations.
func (v *staticVerifier) recordArithResult(node Expr, kind string, proven bool, violated string) {
	if !v.rec || kind == "" {
		return
	}
	if v.arithSt == nil {
		v.arithSt = map[Expr]int8{}
		v.arithKind = map[Expr]string{}
		v.arithViol = map[Expr]string{}
	}
	if _, ok := v.arithKind[node]; !ok {
		v.arithKind[node] = kind
	}
	if violated != "" {
		if _, ok := v.arithViol[node]; !ok {
			v.arithViol[node] = violated
		}
		v.arithSt[node] = -1
		v.violationAt(node.GetSpan(), violated)
		return
	}
	if proven {
		if v.arithSt[node] == 0 {
			v.arithSt[node] = 1
		}
		return
	}
	v.arithSt[node] = -1
}

// arithSafety judges one int binary operation on operands whose
// (symbolically tightened) intervals are a and b. It returns the
// obligation kind ("" for operations with no trap), whether the
// operation is proved trap-free, and -- for a proven trap -- the
// violation detail. vNegInf/vPosInf are the interval sentinels for
// -inf/+inf (== MinInt64/MaxInt64), so a bound equal to a sentinel is
// treated as unbounded: that only ever loses a proof, never invents
// one. Violation conditions require the trap on every value in both
// intervals.
func arithSafety(op string, a, b itv) (kind string, proven bool, violated string) {
	finite := func(r itv) bool { return r.lo != vNegInf && r.hi != vPosInf }
	switch op {
	case "+":
		if a.lo != vNegInf && b.lo != vNegInf && a.lo > 0 && b.lo > 0 && a.lo > vPosInf-b.lo {
			return ProofKindOverflow, false, "static arithmetic violation: '+' always overflows int64"
		}
		if a.hi < 0 && b.hi < 0 && a.hi < vNegInf-b.hi {
			return ProofKindOverflow, false, "static arithmetic violation: '+' always overflows int64"
		}
		proven = finite(a) && finite(b)
		if proven {
			_, ok1 := checkedAdd64(a.lo, b.lo)
			_, ok2 := checkedAdd64(a.hi, b.hi)
			proven = ok1 && ok2
		}
		return ProofKindOverflow, proven, ""
	case "-":
		if b.hi < 0 && a.lo != vNegInf && a.lo > vPosInf+b.hi {
			return ProofKindOverflow, false, "static arithmetic violation: '-' always overflows int64"
		}
		if b.lo > 0 && a.hi < vNegInf+b.lo {
			return ProofKindOverflow, false, "static arithmetic violation: '-' always overflows int64"
		}
		proven = finite(a) && finite(b)
		if proven {
			_, ok1 := checkedSub64(a.lo, b.hi)
			_, ok2 := checkedSub64(a.hi, b.lo)
			proven = ok1 && ok2
		}
		return ProofKindOverflow, proven, ""
	case "*":
		if a.isConst() && b.isConst() {
			if _, ok := checkedMul64(a.lo, b.lo); !ok {
				return ProofKindOverflow, false, "static arithmetic violation: '*' always overflows int64"
			}
			return ProofKindOverflow, true, ""
		}
		if a.lo > 0 && b.lo > 0 && a.lo > vPosInf/b.lo {
			return ProofKindOverflow, false, "static arithmetic violation: '*' always overflows int64"
		}
		proven = finite(a) && finite(b)
		if proven {
			for _, p := range [][2]int64{{a.lo, b.lo}, {a.lo, b.hi}, {a.hi, b.lo}, {a.hi, b.hi}} {
				if _, ok := checkedMul64(p[0], p[1]); !ok {
					proven = false
					break
				}
			}
		}
		return ProofKindOverflow, proven, ""
	case "/", "%":
		name := "division by zero"
		ovfName := "integer overflow in '/' (MinInt64 / -1)"
		if op == "%" {
			name = "modulo by zero"
			ovfName = "integer overflow in '%' (MinInt64 % -1)"
		}
		if b.isConst() && b.lo == 0 {
			return ProofKindOverflow, false, "static arithmetic violation: " + name
		}
		if a.isConst() && a.lo == vNegInf && b.isConst() && b.lo == -1 {
			return ProofKindOverflow, false, "static arithmetic violation: " + ovfName
		}
		// Proved trap-free when the divisor excludes 0 and the
		// MinInt64 / -1 collision is impossible: a positive divisor,
		// or a negative divisor with a dividend bounded below by
		// more than the -inf sentinel.
		proven = b.lo > 0 || (b.hi < 0 && a.lo != vNegInf)
		return ProofKindOverflow, proven, ""
	case "**":
		if a.isConst() && b.isConst() && b.lo >= 0 {
			if _, ok := checkedPow64(a.lo, b.lo); !ok {
				return ProofKindOverflow, false, "static arithmetic violation: '**' always overflows int64"
			}
			return ProofKindOverflow, true, ""
		}
		proven = (b.isConst() && (b.lo == 0 || b.lo == 1)) ||
			(a.isConst() && (a.lo == 0 || a.lo == 1 || a.lo == -1) && b.lo >= 0)
		return ProofKindOverflow, proven, ""
	case "<<", ">>":
		if b.hi < 0 {
			return ProofKindShift, false, "static arithmetic violation: shift count is always negative"
		}
		if b.lo > 63 {
			return ProofKindShift, false, "static arithmetic violation: shift count is always >= 64"
		}
		return ProofKindShift, b.lo >= 0 && b.hi <= 63, ""
	}
	return "", false, ""
}
