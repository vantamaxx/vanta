// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

func ContractExprText(e Expr) string {
	p := &Printer{}
	return p.Expr(e, 0)
}
