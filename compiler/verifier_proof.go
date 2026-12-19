// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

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
//
// Every obligation also carries a source span (Go API) and a
// machine-readable Explanation: the derivation kind, the interval the
// verdict was computed from, and the assumptions (for example the
// callee a contract obligation belongs to). Detail remains as human
// prose, but it is never the only payload.
//
// What remains unknown, honestly: an "unknown" status is the norm
// wherever the verifier cannot follow a value -- opaque calls and
// closures, aliasing it cannot rule out, heap/list contents, floats,
// non-recognized loop shapes, and loops whose fixpoint widens past
// usefulness. Unknown obligations keep their runtime checks on every
// backend. A successful check (or a clean strict run) is therefore
// NOT a whole-program proof: it says only that no obligation was
// proved violated, and that the proven ones hold. Termination,
// liveness, and every unrecorded property remain unproved.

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

// Derivation kinds for ProofExplanation.Kind: how the verdict was
// computed. "unknown" means the interval domain could not decide the
// obligation (see the file header); the runtime check is retained.
const (
	ProofDerivInterval         = "interval"
	ProofDerivContractRequires = "contract-requires"
	ProofDerivContractEnsures  = "contract-ensures"
	ProofDerivLoopCounter      = "loop-counter"
	ProofDerivUnknown          = "unknown"
)

// ProofInterval is a machine-readable interval bound. A nil Lo/Hi
// means unbounded on that side (the verifier's -inf/+inf sentinel);
// a constant MinInt64/MaxInt64 interval still reports its value.
type ProofInterval struct {
	Lo *int64 `json:"lo,omitempty"`
	Hi *int64 `json:"hi,omitempty"`
}

// ProofExplanation is the structured payload of a ProofObligation:
// how the verdict was derived, from which interval, and under which
// assumptions. Callee names the function a contract obligation (or a
// value justified by an ensures clause) belongs to.
type ProofExplanation struct {
	Kind        string         `json:"kind"`
	Interval    *ProofInterval `json:"interval,omitempty"`
	Assumptions []string       `json:"assumptions,omitempty"`
	Callee      string         `json:"callee,omitempty"`
}

// proofIntervalOf renders a domain interval, mapping the -inf/+inf
// sentinels to nil (unbounded) unless the interval is that constant.
func proofIntervalOf(r itv) *ProofInterval {
	p := &ProofInterval{}
	if r.lo != vNegInf || r.lo == r.hi {
		v := r.lo
		p.Lo = &v
	}
	if r.hi != vPosInf || r.lo == r.hi {
		v := r.hi
		p.Hi = &v
	}
	return p
}

// proofIntervalString formats r for assumption strings ("[0, 3]",
// "[1, +inf)", "(-inf, 3]" style bounds use -inf/+inf words).
func proofIntervalString(r itv) string {
	lo, hi := "-inf", "+inf"
	if r.lo != vNegInf || r.lo == r.hi {
		lo = fmt.Sprintf("%d", r.lo)
	}
	if r.hi != vPosInf || r.lo == r.hi {
		hi = fmt.Sprintf("%d", r.hi)
	}
	return "[" + lo + ", " + hi + "]"
}

// ProofObligation is one proof site with its verifier verdict.
//
// The struct's JSON form is
//
//	{"kind":"bounds|contract|overflow|shift","status":"proven|violated|unknown","detail":"...","explanation":{...}}
//
// Span is omitted from the struct's own JSON (Span has no JSON field
// names of its own; diagnostics emitters carry spans separately),
// but ProofObligationJSON renders it under "span" with the same
// lower-case keys as diag.go's jsonSpan. In Go, Span is always set.
type ProofObligation struct {
	Kind        string           `json:"kind"`
	Status      string           `json:"status"`
	Span        Span             `json:"-"`
	Detail      string           `json:"detail"`
	Explanation ProofExplanation `json:"explanation"`

	// owner is the named function whose body contains the site; callee
	// the function whose requires clause a contract obligation checks
	// (verified.go). Unexported: not part of the JSON schema.
	owner  *FnDecl
	callee *FnDecl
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

// ProofObligationJSON renders one obligation as
// {"status":...,"kind":...,"detail":...,"span":{...},"explanation":{...}},
// for a diagnostics emitter to embed verbatim as a diagnostic's
// "proof" object. The span uses the lower-case keys of diag.go's
// jsonSpan (without byte offsets, which the verifier does not know).
func ProofObligationJSON(o ProofObligation) map[string]any {
	m := map[string]any{
		"status":      o.Status,
		"kind":        o.Kind,
		"detail":      o.Detail,
		"explanation": o.Explanation,
	}
	if o.Span.Line >= 1 {
		m["span"] = map[string]any{
			"file":    o.Span.File,
			"line":    o.Span.Line,
			"col":     o.Span.Col,
			"endLine": o.Span.EndLine,
			"endCol":  o.Span.EndCol,
		}
	}
	return m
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
	decl    *FnDecl
	req     Expr
	explain *proofExplainInfo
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

// proofExplainInfo is the per-site snapshot buildProofObligations
// turns into a ProofExplanation. It is captured at the first recording
// evaluation of a site (like the violation maps): for a site evaluated
// in a loop that is the recording pass's single visit from the loop
// head invariant.
type proofExplainInfo struct {
	interval    itv // primary subject interval
	hasInterval bool
	lenInterval itv // bounds sites: the container length interval
	hasLen      bool
	lenKnown    bool
	obj         string // bounds sites: container name/text
	assumptions []string
	callee      string
	derivation  string // "" = the obligation kind's default
}

// explanationFor builds the ProofExplanation for one obligation.
// defDeriv is the derivation kind for a decided (proven/violated)
// site of this obligation family; an unknown site always reports
// ProofDerivUnknown and says the runtime check is retained.
func explanationFor(status, defDeriv string, info *proofExplainInfo, retained string) ProofExplanation {
	e := ProofExplanation{Kind: defDeriv}
	if info != nil {
		if info.hasInterval {
			e.Interval = proofIntervalOf(info.interval)
		}
		e.Assumptions = append(e.Assumptions, info.assumptions...)
		e.Callee = info.callee
		if info.derivation != "" {
			e.Kind = info.derivation
		}
	}
	if status == ProofStatusUnknown {
		e.Kind = ProofDerivUnknown
		e.Assumptions = append(e.Assumptions, retained)
	}
	return e
}

// buildProofObligations synthesises the per-site obligations from the
// verifier's recording maps. Status precedence is violated > proven >
// unknown, mirroring recordAnd: a site is proven only if every
// recording evaluation proved it.
func (v *staticVerifier) buildProofObligations() {
	var out []ProofObligation

	for ix, st := range v.boundsSt {
		text := ContractExprText(ix)
		detail, viol := v.boundsViol[ix]
		status := statusOf(st > 0, viol)
		switch status {
		case ProofStatusProven:
			detail = fmt.Sprintf("index proved in range: %s", text)
		case ProofStatusUnknown:
			detail = fmt.Sprintf("index not proved in range; runtime bounds check retained: %s", text)
		}
		info := v.boundsExplain[ix]
		defDeriv := ProofDerivInterval
		if info != nil && info.callee != "" {
			defDeriv = ProofDerivContractEnsures
		}
		expl := explanationFor(status, defDeriv, info, "runtime bounds check retained")
		if info != nil {
			// Length assumption first, ahead of loop/callee notes.
			var la string
			if info.hasLen && info.lenKnown {
				la = fmt.Sprintf("len(%s) in %s", info.obj, proofIntervalString(info.lenInterval))
			} else if info.hasLen {
				la = fmt.Sprintf("length of %s not tracked", info.obj)
			}
			if la != "" {
				expl.Assumptions = append([]string{la}, expl.Assumptions...)
			}
		}
		out = append(out, ProofObligation{Kind: ProofKindBounds, Status: status, Span: ix.GetSpan(), Detail: detail, Explanation: expl, owner: v.owner[ix]})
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
			reqText = ContractExprText(info.req)
		}
		switch status {
		case ProofStatusProven:
			detail = fmt.Sprintf("requires proved calling %s: requires '%s'", fnName, reqText)
		case ProofStatusUnknown:
			detail = fmt.Sprintf("requires not proved; runtime contract check retained calling %s: requires '%s'", fnName, reqText)
		}
		expl := explanationFor(status, ProofDerivContractRequires, info.explain, "runtime contract check retained")
		expl.Callee = fnName
		out = append(out, ProofObligation{Kind: ProofKindContract, Status: status, Span: key.call.GetSpan(), Detail: detail, Explanation: expl, owner: v.owner[key], callee: info.decl})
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
				detail = fmt.Sprintf("ensures proved in %s: ensures '%s'", d.Name, ContractExprText(ens))
			case ProofStatusUnknown:
				detail = fmt.Sprintf("ensures not proved; runtime contract check retained in %s: ensures '%s'", d.Name, ContractExprText(ens))
			}
			expl := explanationFor(status, ProofDerivContractEnsures, v.ensExplain[key], "runtime contract check retained")
			expl.Callee = d.Name
			out = append(out, ProofObligation{Kind: ProofKindContract, Status: status, Span: ens.GetSpan(), Detail: detail, Explanation: expl, owner: d})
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
			text := ContractExprText(node)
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
		retained := "runtime arithmetic checks retained"
		if kind == ProofKindShift {
			retained = "runtime shift check retained"
		}
		expl := explanationFor(status, ProofDerivInterval, v.arithExplain[node], retained)
		out = append(out, ProofObligation{Kind: kind, Status: status, Span: node.GetSpan(), Detail: detail, Explanation: expl, owner: v.owner[node]})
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
	info := &proofExplainInfo{
		interval:    env.bounds(v.arith(op, l, r)),
		hasInterval: true,
		assumptions: []string{
			fmt.Sprintf("left operand in %s", proofIntervalString(env.bounds(l))),
			fmt.Sprintf("right operand in %s", proofIntervalString(env.bounds(r))),
		},
	}
	if !proven && violated == "" {
		// Interval corners alone cannot see a guard edge such as
		// i + 1 <= len(xs) (the length's own upper bound is the
		// +inf sentinel). The monotonic-counter pattern -- a loop
		// guard i < len(xs) with step i += 1 -- is exactly this
		// shape; arithEdgeProven checks it in the interval+zone
		// domain, never by pattern faith.
		if extra, ok := v.arithEdgeProven(op, l, r, env); ok {
			proven = true
			info.assumptions = append(info.assumptions, extra)
			if v.counterFor(l) != nil || v.counterFor(r) != nil {
				info.derivation = ProofDerivLoopCounter
			}
		}
	}
	v.recordArithResult(node, kind, proven, violated, info)
}

// arithEdgeProven proves l+c (c a non-negative constant) trap-free
// from a zone edge x + c <= len(container), and x-c (c a non-negative
// constant) from a finite lower bound on x. A container length is a
// concrete int64 in [0, MaxInt64], so x + c <= len implies
// x + c <= MaxInt64; on the other side x >= MinInt64 concretely and
// c >= 0 can only move away from MinInt64. The second return value
// is the assumption string recorded in the explanation.
func (v *staticVerifier) arithEdgeProven(op string, l, r aval, env *vEnv) (string, bool) {
	switch op {
	case "+":
		for _, pair := range [][2]aval{{l, r}, {r, l}} {
			x, c := pair[0], pair[1]
			if !c.r.isConst() || c.r.lo < 0 {
				continue
			}
			for _, name := range v.lenNames(env) {
				lt := lenTerm(name)
				if env.proveLE(x, aval{r: env.get(lt), sym: lt}, c.r.lo) {
					return fmt.Sprintf("operand + %d <= len(%s) <= MaxInt64", c.r.lo, name), true
				}
			}
		}
	case "-":
		// Two non-negative int64s: x - y lies in [-MaxInt64, MaxInt64].
		if bx, by := env.bounds(l), env.bounds(r); bx.lo >= 0 && by.lo >= 0 {
			return "both operands >= 0, so the difference lies in [-MaxInt64, MaxInt64]", true
		}
		if r.r.isConst() && r.r.lo >= 0 {
			bx := env.bounds(l)
			if bx.lo != vNegInf {
				if _, ok := checkedSub64(bx.lo, r.r.lo); ok {
					return fmt.Sprintf("operand >= %s and step %d keep the result >= MinInt64", proofIntervalString(bx), r.r.lo), true
				}
			}
		}
	}
	return "", false
}

// counterFor returns the innermost recognized monotonic-counter loop
// (verifier.go) whose counter lo's symbolic term is av's, if any.
func (v *staticVerifier) counterFor(av aval) *counterPat {
	if av.sym == "" {
		return nil
	}
	for i := len(v.counterPats) - 1; i >= 0; i-- {
		if v.counterPats[i].Var == av.sym {
			return v.counterPats[i]
		}
	}
	return nil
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
	info := &proofExplainInfo{
		interval:    env.bounds(avRange(itvNeg(bx))),
		hasInterval: true,
		assumptions: []string{fmt.Sprintf("operand in %s", proofIntervalString(bx))},
	}
	v.recordArithResult(node, ProofKindOverflow, bx.lo != vNegInf, violated, info)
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
	res := bx
	if bx.lo < 0 {
		res = bx.hull(itvNeg(bx))
		if res.lo < 0 {
			res.lo = 0
		}
	}
	info := &proofExplainInfo{
		interval:    env.bounds(avRange(res)),
		hasInterval: true,
		assumptions: []string{fmt.Sprintf("operand in %s", proofIntervalString(bx))},
	}
	v.recordArithResult(node, ProofKindOverflow, bx.lo != vNegInf, violated, info)
}

// recordArithResult folds one evaluated arithmetic site into the
// recording maps (AND semantics, like recordAnd) and, for a proven
// violation, into StaticViolations. info (may be nil) is the first
// evaluation's explanation snapshot.
func (v *staticVerifier) recordArithResult(node Expr, kind string, proven bool, violated string, info *proofExplainInfo) {
	if !v.rec || kind == "" {
		return
	}
	if v.arithSt == nil {
		v.arithSt = map[Expr]int8{}
		v.arithKind = map[Expr]string{}
		v.arithViol = map[Expr]string{}
	}
	if info != nil && v.arithExplain[node] == nil {
		if v.arithExplain == nil {
			v.arithExplain = map[Expr]*proofExplainInfo{}
		}
		v.arithExplain[node] = info
	}
	v.noteOwner(node)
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
