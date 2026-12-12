// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

// Drop rule for method receivers: a method taking `self` by value borrows
// its receiver. When the receiver is a place (a variable, field or element)
// its owner keeps it and drops it when the owner's scope ends; when it is a
// temporary (`make().method()`), nothing else owns it, so it is dropped as
// soon as the call returns, unless the result still refers to it. The
// --native backend follows the same rule.

func IsPlaceExpr(e Expr) bool {
	switch x := e.(type) {
	case *VarExpr:
		return true
	case *FieldExpr:
		return IsPlaceExpr(x.Obj)
	case *IndexExpr:
		return IsPlaceExpr(x.Obj)
	case *UnaryExpr:
		return x.Op == "*"
	}
	return false
}

// dropTempReceiver drops a temporary struct receiver after a method call.
func (it *Interpreter) dropTempReceiver(ex *CallExpr, recv, result Value, env *Env) {
	fe, ok := ex.Fn.(*FieldExpr)
	if !ok || IsPlaceExpr(fe.Obj) || fe.Name == "drop" {
		return
	}
	sv, ok := recv.(*VStruct)
	if !ok {
		return
	}
	it.mu.Lock()
	hasDrop := it.Methods[sv.Type.Name]["drop"] != nil
	it.mu.Unlock()
	if !hasDrop || valueReferences(result, sv) {
		return
	}
	for e := env; e != nil; e = e.parent {
		e.mu.RLock()
		for _, v := range e.vars {
			if valueReferences(v, sv) {
				e.mu.RUnlock()
				return
			}
		}
		e.mu.RUnlock()
	}
	it.droppedMu.Lock()
	if it.dropped == nil {
		it.dropped = map[*VStruct]bool{}
	}
	if it.dropped[sv] {
		it.droppedMu.Unlock()
		return
	}
	it.dropped[sv] = true
	it.droppedMu.Unlock()
	if _, err := it.CallMethod(sv, "drop", nil, ex.GetSpan()); err != nil {
		panic(err)
	}
}
