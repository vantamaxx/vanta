// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import "fmt"

// @verified functions (VANTA022).
//
// By default the static verifier is best effort: an obligation it cannot
// prove keeps its runtime check, and only a proven violation is an error
// (under --strict). `@verified fn` turns that into a guarantee for the
// functions that opt in:
//
//   - every obligation the verifier records inside the body (bounds,
//     overflow/division, shift, the requires clauses of the functions it
//     calls directly, and the function's own ensures clauses) must be
//     proven; `@verified(bounds, contract)` restricts the kinds;
//   - every direct call of the function that the verifier analyzes must
//     prove its requires clauses (callers carry the proof, as in Rattle).
//
// Anything else is a compile error at the unproven site, on every command
// (check, run, test, build) and every backend. What @verified does NOT
// cover, stated plainly: termination; failures with no recorded obligation
// (pop on an empty list, unwrapping none, string indexing, conversions,
// explicit throw); calls through function values, methods or other
// modules, where the callee's runtime requires check stays in place.

// hasVerifiedFns reports whether prog declares any @verified function.
func hasVerifiedFns(prog []Stmt) bool {
	return len(collectVerifiedFns(prog)) > 0
}

func collectVerifiedFns(prog []Stmt) []*FnDecl {
	var out []*FnDecl
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			if d.Verified {
				out = append(out, d)
			}
		case *ImplDecl:
			for _, m := range d.Methods {
				if m.Verified {
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func verifiedKindOn(d *FnDecl, kind string) bool {
	if len(d.VerifiedKinds) == 0 {
		return true
	}
	for _, k := range d.VerifiedKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// enforceVerified runs the static verifier when prog has @verified
// functions (CheckProgram does not run it otherwise) and reports every
// obligation they leave unproven as a checker error.
func (c *Checker) enforceVerified(prog []Stmt) {
	fns := collectVerifiedFns(prog)
	if len(fns) == 0 || len(c.errors) > 0 {
		return
	}
	if c.Verify == nil {
		c.Verify = runStaticVerifier(prog, c)
	}
	info := c.Verify
	if info == nil || info.Aborted {
		for _, d := range fns {
			c.errAt(d.NamePos, "@verified fn %s: the static verifier did not complete (program exceeds its analysis budget), so nothing in it is proven", d.Name)
		}
		return
	}
	want := map[*FnDecl]bool{}
	for _, d := range fns {
		want[d] = true
		if d.Body == nil {
			c.errAt(d.NamePos, "@verified fn %s: a bodiless extern function has nothing to verify", d.Name)
		} else if !info.analyzed[d] {
			c.errAt(d.NamePos, "@verified fn %s: the static verifier did not analyze this body, so nothing in it is proven", d.Name)
		}
	}
	for _, o := range info.obligations {
		if o.Status == ProofStatusProven {
			continue
		}
		if o.owner != nil && want[o.owner] && verifiedKindOn(o.owner, o.Kind) {
			c.errAt(o.Span, "%s obligation not proved in @verified fn %s: %s", o.Kind, o.owner.Name, o.Detail)
			continue
		}
		if o.Kind == ProofKindContract && o.callee != nil && want[o.callee] && verifiedKindOn(o.callee, ProofKindContract) {
			c.errAt(o.Span, "requires of @verified fn %s not proved at this call: %s", o.callee.Name, o.Detail)
		}
	}
	for _, g := range info.verifiedGaps {
		c.errAt(g.Span, "%s", g.Detail)
	}
}

// verifiedGap records a direct call of a @verified function with requires
// clauses that the verifier could not analyze against the callee.
func (v *staticVerifier) verifiedGap(ce *CallExpr, decl *FnDecl, why string) {
	if !decl.Verified || !verifiedKindOn(decl, ProofKindContract) {
		return
	}
	v.verifiedGaps = append(v.verifiedGaps, ProofObligation{
		Kind: ProofKindContract, Status: ProofStatusUnknown, Span: ce.GetSpan(), callee: decl,
		Detail: fmt.Sprintf("requires of @verified fn %s not proved at this call: %s", decl.Name, why),
	})
}

// noteOwner records the function whose body contains an obligation site.
func (v *staticVerifier) noteOwner(k interface{}) {
	if v.curOwner == nil {
		return
	}
	if _, ok := v.owner[k]; !ok {
		v.owner[k] = v.curOwner
	}
}
