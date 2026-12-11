// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// boundsStatus returns the status of the first bounds obligation.
func boundsStatus(t *testing.T, info *VerifyInfo) string {
	t.Helper()
	for _, o := range info.ProofObligations() {
		if o.Kind == ProofKindBounds {
			return o.Status
		}
	}
	return ""
}

func TestVerifierFixedArrayLenGuardProven(t *testing.T) {
	_, info := verifyForTest(t, "fn f(xs: [int; 3]) { let mut i=0\n while i < len(xs) { print(xs[i])\n i += 1 } }\nf([1,2,3])\n")
	if got := boundsStatus(t, info); got != ProofStatusProven {
		t.Fatalf("fixed-array len guard status=%q, want proven", got)
	}
}

// Note: the xs.len() method form stays unknown (sound): in the
// recording pass the guard's counter aval is symless, so interval
// narrowing cannot meet it -- a pre-existing verifier limitation for
// method-call bounds, unrelated to the fixed-length fold (the len(xs)
// form above is proven).
func TestVerifierNeqLenGuardProven(t *testing.T) {
	_, info := verifyForTest(t, "fn f(xs: list<int>) { let mut i=0\n while i != len(xs) { print(xs[i])\n i += 1 } }\nf([1,2])\n")
	if got := boundsStatus(t, info); got != ProofStatusProven {
		t.Fatalf("!= len guard status=%q, want proven", got)
	}
}

func TestVerifierNeqDescendingProven(t *testing.T) {
	_, info := verifyForTest(t, "fn f(xs: list<int>) { let mut i=len(xs)-1\n while i != -1 { print(xs[i])\n i -= 1 } }\nf([1,2])\n")
	if got := boundsStatus(t, info); got != ProofStatusProven {
		t.Fatalf("descending != guard status=%q, want proven", got)
	}
}

func TestVerifierNeqStep2NotProven(t *testing.T) {
	// Step 2 can overshoot the bound (odd lengths): must stay unknown.
	_, info := verifyForTest(t, "fn f(xs: list<int>) { let mut i=0\n while i != len(xs) { print(xs[i])\n i += 2 } }\nf([1,2,3])\n")
	if got := boundsStatus(t, info); got == ProofStatusProven {
		t.Fatal("step-2 != guard must not be proven (overshoot possible)")
	}
}

func TestVerifierNeqInitAboveBoundNotProven(t *testing.T) {
	// Counter starts past the bound: != never holds the < invariant.
	_, info := verifyForTest(t, "fn f(xs: list<int>) { let mut i=len(xs)+1\n while i != len(xs) { print(xs[i])\n i += 1 } }\nf([1,2])\n")
	if got := boundsStatus(t, info); got == ProofStatusProven {
		t.Fatal("init-above-bound != guard must not be proven")
	}
}

func TestVerifierNeqBoundMutatedNotProven(t *testing.T) {
	// Body shrinks the bound container between guard checks: the
	// entry-checked narrowing must not fire.
	_, info := verifyForTest(t, "fn f(xs: list<int>) { let mut xs2 = xs\n let mut i=0\n while i != len(xs2) { print(xs2[i])\n xs2.pop()\n i += 1 } }\nf([1,2,3])\n")
	if got := boundsStatus(t, info); got == ProofStatusProven {
		t.Fatal("bound-mutating != body must not be proven")
	}
}
