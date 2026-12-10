// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Helpers that keep the --native backend's output in line with the
// interpreter. See also prelude_parity.go for the runtime side.

// genStructFieldList emits the vFieldList method of a generated struct.
func genStructFieldList(recvT string, gi *structGoInfo) string {
	var names, vals []string
	for _, f := range gi.fields {
		names = append(names, fmt.Sprintf("%q", f.vanta))
		vals = append(vals, "s."+f.goName)
	}
	return fmt.Sprintf("func (s %s) vFieldList() ([]string, []any) { return []string{%s}, []any{%s} }\n",
		recvT, strings.Join(names, ", "), strings.Join(vals, ", "))
}

var goIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// adaptFnValue wraps a function value whose Go signature differs from the
// function type it is used as: a builtin such as str (func(any) string)
// passed as fn(int) -> string, a lambda returning a value passed as a void
// callback, or a named function whose generated signature is more precise
// than its Vanta type. Go function types are not covariant, so the value
// is wrapped in a closure that converts the arguments and the result.
func (t *transpiler) adaptFnValue(code string, from, to *VType) (string, bool) {
	if from.Variadic || to.Variadic || len(from.Params) != len(to.Params) {
		return "", false
	}
	// a type variable may stand for an instantiation chosen by Go at the
	// call (f_map[int64, string]): leave such values alone
	for _, p := range append(append([]*VType{}, from.Params...), to.Params...) {
		if p == nil || hasTypeVar(p) {
			return "", false
		}
	}
	if hasTypeVar(from.Ret) || hasTypeVar(to.Ret) {
		return "", false
	}
	fromGo, toGo := t.goType(from), t.goType(to)
	ident := goIdentRe.MatchString(code)
	if fromGo == toGo && !(ident && strings.HasPrefix(code, "f_")) {
		return "", false
	}
	if code == "nil" {
		return "", false
	}
	callee := code
	var sb strings.Builder
	if !ident {
		// evaluate the function expression once
		callee = "__fn"
		sb.WriteString("func(__fn " + fromGo + ") " + toGo + " { return ")
	}
	var params, args []string
	for i, p := range to.Params {
		name := fmt.Sprintf("__a%d", i)
		params = append(params, name+" "+t.goType(p))
		args = append(args, t.convert(name, p, from.Params[i]))
	}
	call := callee + "(" + strings.Join(args, ", ") + ")"
	sb.WriteString("func(" + strings.Join(params, ", ") + ")")
	if to.Ret == nil || to.Ret.Kind == "void" {
		sb.WriteString(" { " + call + " }")
	} else {
		fr := from.Ret
		if fr == nil || fr.Kind == "void" {
			sb.WriteString(" " + t.goType(to.Ret) + " { " + call + "; return " + zeroGo(t, to.Ret) + " }")
		} else {
			sb.WriteString(" " + t.goType(to.Ret) + " { return " + t.convert(call, fr, to.Ret) + " }")
		}
	}
	if !ident {
		sb.WriteString(" }(" + code + ")")
	}
	return sb.String(), true
}

// emitDiscarded evaluates an expression whose value is not used.
func (t *transpiler) emitDiscarded(code string, e Expr) {
	if code == "" || code == "nil" {
		return
	}
	if t.exprIsVoid(e) {
		t.emit(code)
		return
	}
	t.emit("_ = " + code)
}

// genStructWithField emits the vWithField method of a generated struct.
func (t *transpiler) genStructWithField(recvT string, gi *structGoInfo) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("func (s %s) vWithField(name string, v any) (any, bool) {\n", recvT))
	if len(gi.fields) > 0 {
		sb.WriteString("switch name {\n")
		for _, f := range gi.fields {
			sb.WriteString(fmt.Sprintf("case %q: s.%s = %s; return s, true\n", f.vanta, f.goName, t.convert("v", tAny, f.typ)))
		}
		sb.WriteString("}\n")
	}
	sb.WriteString("return s, false\n}\n")
	return sb.String()
}

// genDynFieldStore assigns a field of a value whose static type is unknown:
// the struct is copied with the field replaced and stored back into the
// place it came from.
func (t *transpiler) genDynFieldStore(tgt *FieldExpr, objCode, valCode string, valType *VType, span Span) {
	tmp := t.temp()
	t.emit(fmt.Sprintf("%s := vSetFieldDyn(%s, %q, %s)", tmp, objCode, tgt.Name, t.convert(valCode, valType, tAny)))
	switch tgt.Obj.(type) {
	case *VarExpr, *IndexExpr, *FieldExpr:
		t.genAssignStore(tgt.Obj, tmp, tAny, span)
	default:
		t.emit("_ = " + tmp)
	}
}

// ---------- methods with their own type parameters ----------
//
// Go methods cannot declare type parameters, so a method such as
//
//	impl Box<T> { fn map<U>(self, f: fn(T) -> U) -> Box<U> { ... } }
//
// is lowered to a package-level generic function
//
//	func gm_S_Box_map[T any, U any](self S_Box[T], f func(T) U) S_Box[U]
//
// and calls pass the receiver as the first argument, with explicit type
// arguments where the checker's types determine them.

func genericMethodFuncName(gi *structGoInfo, name string) string {
	return "gm_" + gi.goName + "_" + goFieldName(name)
}

// findMethodDecl returns the declaration of a struct method.
func (t *transpiler) findMethodDecl(gi *structGoInfo, name string) *FnDecl {
	if gi.modIdx < 0 || gi.modIdx >= len(t.mods) {
		return nil
	}
	for _, st := range t.mods[gi.modIdx].prog {
		if impl, ok := st.(*ImplDecl); ok && impl.TypeName == gi.simple {
			for _, meth := range impl.Methods {
				if meth.Name == name {
					return meth
				}
			}
		}
	}
	return nil
}

func (t *transpiler) genGenericMethodFunc(m *nativeModule, typeName string, gi *structGoInfo, meth *FnDecl) string {
	code := t.genMethod(m, typeName, gi, meth)
	// rewrite "func (self R) Name(params)" into "func gm_S_Name[G](self R, params)"
	nl := strings.IndexByte(code, '\n')
	head, rest := code[:nl], code[nl:]
	open := strings.Index(head, ") ")
	recv := strings.TrimPrefix(head[:open], "func (")
	afterRecv := head[open+2:]
	paren := strings.IndexByte(afterRecv, '(')
	params := afterRecv[paren+1:]
	sep := ", "
	if strings.HasPrefix(params, ")") {
		sep = ""
	}
	gens := append(append([]string{}, gi.generics...), meth.Generics...)
	return "func " + genericMethodFuncName(gi, meth.Name) + "[" + genericParamsDecl(gens) + "](" + recv + sep + params + rest
}

func (t *transpiler) genGenericMethodCall(gi *structGoInfo, md *FnDecl, sig *VType, recvCode string, recvType *VType, ex *CallExpr, fe *FieldExpr, span Span) string {
	binding := map[string]*VType{}
	for i, g := range gi.generics {
		if i < len(recvType.TypeArgs) && recvType.TypeArgs[i] != nil {
			binding[g] = recvType.TypeArgs[i]
		}
	}
	var pts []*VType
	if len(sig.Params) > 0 {
		pts = sig.Params[1:]
	}
	for i, p := range pts {
		if i < len(ex.Args) {
			bindTypeVars(p, t.typesOf(ex.Args[i]), binding)
		}
	}
	bindTypeVars(sig.Ret, t.typesOf(ex), binding)
	// Only fully concrete bindings are trusted (inside generic code the
	// checker's types may be erased to any); otherwise Go infers the type
	// arguments from the arguments' Go types.
	gens := append(append([]string{}, gi.generics...), md.Generics...)
	explicit := true
	for _, g := range gens {
		if b, ok := binding[g]; !ok || !typeFullyConcrete(b) {
			explicit = false
		}
	}
	sub := make([]*VType, len(pts))
	for i, p := range pts {
		if explicit {
			sub[i] = substTypeVarsDeep(p, binding)
		} else if hasTypeVar(p) {
			sub[i] = tAny
		} else {
			sub[i] = p
		}
	}
	args := t.genCallArgs(ex, sub)
	var targs []string
	if explicit {
		for _, g := range gens {
			targs = append(targs, t.goType(binding[g]))
		}
	}
	fn := genericMethodFuncName(gi, md.Name)
	if len(targs) > 0 {
		fn += "[" + strings.Join(targs, ", ") + "]"
	}
	recvArg := recvCode
	if gi.pointer[md.Name] {
		if fe == nil || !isVarExpr(fe.Obj) {
			t.fail(span, "native backend: self-modifying generic method '%s' needs a variable receiver", md.Name)
		}
		recvArg = "&" + recvCode
	}
	return fn + "(" + strings.Join(append([]string{recvArg}, args...), ", ") + ")"
}

// typeFullyConcrete reports whether typ mentions neither type variables nor
// any.
func typeFullyConcrete(typ *VType) bool {
	ok := true
	var walk func(v *VType)
	walk = func(v *VType) {
		if v == nil || !ok {
			return
		}
		if v.Kind == "typevar" || v.Kind == "any" {
			ok = false
			return
		}
		walk(v.Elem)
		walk(v.Key)
		walk(v.Val)
		walk(v.Ret)
		for _, p := range v.Params {
			walk(p)
		}
		for _, a := range v.TypeArgs {
			walk(a)
		}
	}
	walk(typ)
	return ok
}

// eraseOuterTypeVars replaces the type variables of typ that are not type
// parameters of the Go function being generated by any (what goType does).
func (t *transpiler) eraseOuterTypeVars(typ *VType) *VType {
	if typ == nil || !hasTypeVar(typ) {
		return typ
	}
	m := map[string]*VType{}
	var walk func(v *VType)
	walk = func(v *VType) {
		if v == nil {
			return
		}
		if v.Kind == "typevar" {
			in := false
			for _, g := range t.genCtx {
				if g == v.Name {
					in = true
				}
			}
			if !in {
				m[v.Name] = tAny
			}
			return
		}
		walk(v.Elem)
		walk(v.Key)
		walk(v.Val)
		walk(v.Ret)
		for _, p := range v.Params {
			walk(p)
		}
		for _, a := range v.TypeArgs {
			walk(a)
		}
	}
	walk(typ)
	return substTypeVarsDeep(typ, m)
}

// tempReceiverDropCall calls a method on a temporary receiver of a struct
// with drop and drops the temporary when the call returns (the interpreter's
// rule, see interp_drop.go). Only results that cannot refer to the receiver
// qualify.
func (t *transpiler) tempReceiverDropCall(gi *structGoInfo, recvCode string, recvType *VType, name, argStr string, sig *VType, fe *FieldExpr) (string, bool) {
	if fe == nil || name == "drop" || isPlaceExpr(fe.Obj) || !t.isDropGoType(recvType) || !typeCannotHoldStruct(sig.Ret) {
		return "", false
	}
	call := "__r." + goFieldName(name) + "(" + argStr + ")"
	if sig.Ret == nil || sig.Ret.Kind == "void" {
		return "(func() { __r := " + recvCode + "; " + call + "; __r." + goFieldName("drop") + "() })()", true
	}
	return "(func() " + t.goType(sig.Ret) + " { __r := " + recvCode + "; __res := " + call + "; __r." + goFieldName("drop") + "(); return __res })()", true
}

// typeCannotHoldStruct reports whether a value of type typ is plain data
// that cannot refer to a struct value.
func typeCannotHoldStruct(typ *VType) bool {
	if typ == nil {
		return true
	}
	switch typ.Kind {
	case "void", "none", "int", "float", "bool", "string":
		return true
	case "list", "option", "set":
		return typeCannotHoldStruct(typ.Elem)
	case "map":
		return typeCannotHoldStruct(typ.Key) && typeCannotHoldStruct(typ.Val)
	}
	return false
}

// ---------- C interop without ffi.go ----------

// genParityBuiltinCall handles builtins the interpreter provides that have
// no other native lowering.
func (t *transpiler) genParityBuiltinCall(name string, ex *CallExpr) (string, bool) {
	switch name {
	case "cptr":
		arg := "nil"
		if len(ex.Args) > 0 {
			arg = t.genExpr(ex.Args[0])
		}
		return fmt.Sprintf("pCPtr(%s, %v)", arg, t.hasFFI), true
	}
	return "", false
}

// genExternStub emits a bodiless extern function when no ffi.go provides
// it: calling it raises the interpreter's error.
func (t *transpiler) genExternStub(m *nativeModule, d *FnDecl) string {
	params := t.resolveParams(m, nil, d.Params)
	var ps []string
	for _, p := range params {
		ps = append(ps, "_ "+p.goT)
	}
	retGo := ""
	if d.RetType != nil {
		if rt := t.resolveRet(m, nil, d.RetType, tAny); rt != nil && rt.Kind != "void" {
			retGo = " " + t.goType(rt)
		}
	}
	body := fmt.Sprintf("\tvThrowf(\"%%s\", %q)\n", externNeedsCompiledBackend(d.Name))
	if retGo != "" {
		body += "\tpanic(\"unreachable\")\n"
	}
	name := m.fnPrefix() + goIdent(d.Name)
	if t.hasFFI {
		name = "Ext_" + goIdent(d.Name)
	}
	return fmt.Sprintf("func %s(%s)%s {\n%s}\n", name, strings.Join(ps, ", "), retGo, body)
}

// ffiDefines reports whether the program's ffi.go declares a top-level
// function with the given name.
func (t *transpiler) ffiDefines(name string) bool {
	if len(t.mods) == 0 {
		return false
	}
	data, err := os.ReadFile(filepath.Join(fileDirOf(t.mods[0].file), "ffi.go"))
	if err != nil {
		return false
	}
	return regexp.MustCompile(`(?m)^func\s+` + regexp.QuoteMeta(name) + `\s*[\[(]`).Match(data)
}

// fnValueIsVoid reports whether a function value's Go form returns nothing:
// its Vanta type says so, or it is a generated func literal without a
// result type.
func fnValueIsVoid(code string, ft *VType) bool {
	if ft != nil && ft.Kind == "fn" && (ft.Ret == nil || ft.Ret.Kind == "void") {
		return true
	}
	if strings.HasPrefix(code, "(func(") {
		if i := strings.Index(code, "{\n"); i > 0 {
			return strings.HasSuffix(strings.TrimSpace(code[:i]), ")")
		}
	}
	return false
}

// voidCallValue turns a call of a function that returns nothing into an
// expression whose value is none, for contexts that need a value
// (`let r = callback(x)`).
func (t *transpiler) voidCallValue(e Expr, code string) string {
	ce, ok := e.(*CallExpr)
	if !ok {
		return code
	}
	ve, ok := ce.Fn.(*VarExpr)
	if !ok {
		return code
	}
	vi := t.lookupVar(ve.Name)
	if vi == nil || vi.typ == nil || vi.typ.Kind != "fn" || (vi.typ.Ret != nil && vi.typ.Ret.Kind != "void") {
		return code
	}
	return "func() any { " + code + "; return nil }()"
}

// compoundIndexLoad reports a non-number element in `xs[i] op= v` the way
// the interpreter does ("operator + requires numbers, got none and int").
func (t *transpiler) compoundIndexLoad(op, curCode string, curType, valType *VType) string {
	if curType == nil || !isNumKind(curType.Kind) || !strings.HasPrefix(curCode, "vIndex(") || valType == nil {
		return curCode
	}
	switch op {
	case "+", "-", "*", "/", "%", "**":
	default:
		return curCode
	}
	switch valType.Kind {
	case "int", "float":
	default:
		return curCode
	}
	return fmt.Sprintf("pCompoundNum(%q, %s, %q)", op, curCode, valType.Kind)
}
