// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"strings"
	"testing"
)

func TestCompilerPackageParseAndFormat(t *testing.T) {
	src := "fn add(a: int, b: int) -> int { return a + b }\nprint(add(19, 23))\n"
	prog, err := ParseSource(src, "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	if len(prog) != 2 {
		t.Fatalf("prog stmts=%d, want 2", len(prog))
	}
	fn, ok := prog[0].(*FnDecl)
	if !ok || fn.Name != "add" {
		t.Fatalf("first stmt = %T %v", prog[0], prog[0])
	}
	out, err := FormatSource(src, "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fn add(a: int, b: int) -> int") {
		t.Fatalf("formatted=%q", out)
	}
}

func TestCompilerPackageVType(t *testing.T) {
	lt := ListOf(TInt)
	if lt.Kind != "list" || lt.Elem != TInt {
		t.Fatalf("ListOf=%+v", lt)
	}
	ft := FnType([]*VType{TInt, TString}, TBool)
	if ft.String() != "fn(int, string) -> bool" {
		t.Fatalf("fnType.String()=%q", ft.String())
	}
	if !Compatible(TInt, TInt) || Compatible(TInt, TString) {
		t.Fatal("Compatible basics broken")
	}
	if ValidatePermissionPath("fs.read", "../escape") == "" {
		t.Fatal("ValidatePermissionPath must reject .. escapes")
	}
	if ValidatePermissionPath("fs.read", "./data") != "" {
		t.Fatal("ValidatePermissionPath must accept ./data")
	}
}

func TestCompilerPackageLex(t *testing.T) {
	toks, err := LexAll("let x = 41 + 1\n", "t.vt")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[TokenKind]bool{}
	for _, tok := range toks {
		kinds[tok.Kind] = true
	}
	for _, want := range []TokenKind{T_LET, T_IDENT, T_ASSIGN, T_INT, T_PLUS} {
		if !kinds[want] {
			t.Fatalf("missing token kind %v in %v", want, kinds)
		}
	}
}
