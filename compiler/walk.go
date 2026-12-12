// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

func OptWalkAllStmts(stmts []Stmt, visit func(Stmt)) {
	for _, st := range stmts {
		visit(st)
		switch d := st.(type) {
		case *FnDecl:
			OptWalkAllStmts(d.Body, visit)
		case *BlockStmt:
			OptWalkAllStmts(d.Stmts, visit)
		case *WhileStmt:
			OptWalkAllStmts(d.Body, visit)
		case *ForStmt:
			OptWalkAllStmts(d.Body, visit)
		case *ImplDecl:
			for _, m := range d.Methods {
				OptWalkAllStmts(m.Body, visit)
			}
		}
	}
}

// sysRuntimeC is spliced after the base runtime header.
