// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
	"strings"
)

// Interface-typed values in --opt.
//
// A value of interface type I is represented by a tagged box
//
//	typedef struct { int tag; struct S_C0* v0; struct S_C1* v1; } VIface_I;
//
// where C0, C1, ... are the program's structs conforming to I (sorted by
// name) and tag selects the member. The box holds a heap copy of the
// concrete struct, so passing and returning boxes is by value while
// mutations through a box (a selfByRef method, a field assignment) reach
// the original heap copy. Converting a concrete value to an interface
// type calls a generated VIface_I_from_<C> helper (see ifaceBoxConvert,
// hooked into convertC); method calls, field accesses and field
// assignments on an interface-typed receiver dispatch on the tag. This
// covers interface parameters, lets, returns, struct fields and list
// elements uniformly -- unlike the per-call-site clones of opt_cover_poly,
// which cannot represent a value whose concrete type is only known at
// run time. Interface values are rejected in --freestanding mode (the box
// allocates), with a clear error.

type optIfaceBox struct {
	name      string // interface name
	cName     string // VIface_<name>
	concretes []string
	index     map[string]int
}

// ifaceConcretes returns the sorted names of the program structs that
// conform to the interface named name.
func (g *optCodegen) ifaceConcretes(name string) []string {
	var names []string
	for sname, info := range g.structInfos {
		if info == nil || len(info.Generics) > 0 {
			continue
		}
		if g.gen != nil && g.gen.structs[sname] != nil {
			continue // generic base: only its instances are concrete C types
		}
		if g.enumInfos != nil && g.enumInfos[sname] != nil {
			continue
		}
		if g.chk != nil && g.chk.Ifaces != nil {
			if _, ok := g.chk.Ifaces[name]; ok && !g.chk.ConformsTo(&VType{Kind: "struct", Name: sname}, name) {
				continue
			}
		}
		names = append(names, sname)
	}
	sort.Strings(names)
	return names
}

// ifaceBoxOf returns (creating on first use) the box type for interface t.
func (g *optCodegen) ifaceBoxOf(t *VType, span Span) *optIfaceBox {
	cov := g.covInit()
	if b, ok := cov.ifaces[t.Name]; ok {
		return b
	}
	if g.opts.Freestanding {
		g.fail(span, "interface-typed values (%s) are not supported in --freestanding mode (use --native)", t.Name)
	}
	b := &optIfaceBox{name: t.Name, cName: "VIface_" + t.Name, index: map[string]int{}}
	b.concretes = g.ifaceConcretes(t.Name)
	for i, c := range b.concretes {
		b.index[c] = i
	}
	cov.ifaces[t.Name] = b
	var sb strings.Builder
	sb.WriteString("typedef struct { int tag; ")
	if len(b.concretes) == 0 {
		sb.WriteString("void* _pad; ")
	} else {
		for i, c := range b.concretes {
			fmt.Fprintf(&sb, "struct S_%s* v%d; ", c, i)
		}
	}
	sb.WriteString("} " + b.cName + ";\n")
	g.typeDecls.WriteString(sb.String())
	return b
}

// ifaceCType is the C type of an interface-typed value (see covCType).
func (g *optCodegen) ifaceCType(t *VType, span Span) string {
	return g.ifaceBoxOf(t, span).cName
}

// ifaceFromHelper returns the name of the helper that boxes a value of
// struct type conc as box: it heap-copies the value and tags it.
func (g *optCodegen) ifaceFromHelper(box *optIfaceBox, conc string, span Span) string {
	cov := g.covInit()
	key := box.cName + "|" + conc
	if fn, ok := cov.ifaceFrom[key]; ok {
		return fn
	}
	idx, ok := box.index[conc]
	if !ok {
		g.fail(span, "type %s cannot be used as %s in --opt (use --native)", conc, box.name)
	}
	fn := fmt.Sprintf("%s_from_%s", box.cName, conc)
	cov.ifaceFrom[key] = fn
	fmt.Fprintf(&g.fnDecls, "static %s %s(S_%s v);\n", box.cName, fn, conc)
	var b strings.Builder
	fmt.Fprintf(&b, "static %s %s(S_%s v) {\n    %s out;\n    out.tag = %d;\n", box.cName, fn, conc, box.cName, idx)
	for i := range box.concretes {
		fmt.Fprintf(&b, "    out.v%d = NULL;\n", i)
	}
	fmt.Fprintf(&b, "    out.v%d = (S_%s*)malloc(sizeof(S_%s));\n", idx, conc, conc)
	fmt.Fprintf(&b, "    if (!out.v%d) vrt_die(\"out of memory\");\n", idx)
	fmt.Fprintf(&b, "    *out.v%d = v;\n    return out;\n}\n", idx)
	g.fnDefs.WriteString(b.String())
	return fn
}

// ifaceBoxConvert converts code (of type from) to interface type to:
// a concrete struct boxes through its from-helper, an interface value of
// the same interface passes through. Hooked into convertC.
func (g *optCodegen) ifaceBoxConvert(code string, from, to *VType, span Span) (string, bool) {
	if to == nil || to.Kind != "iface" || from == nil {
		return "", false
	}
	if from.Kind == "iface" {
		if from.Name == to.Name {
			return code, true
		}
		g.fail(span, "cannot use %s as %s in --opt (use --native)", from.Name, to.Name)
	}
	ft := from
	if from.Kind == "ref" && from.Elem != nil {
		ft = from.Elem
		code = "(*(" + code + "))"
	}
	if ft.Kind == "struct" {
		box := g.ifaceBoxOf(to, span)
		if _, ok := box.index[ft.Name]; !ok {
			g.fail(span, "type %s does not conform to interface %s in --opt (use --native)", ft.Name, to.Name)
		}
		return fmt.Sprintf("%s(%s)", g.ifaceFromHelper(box, ft.Name, span), code), true
	}
	switch ft.Kind {
	case "any", "typevar", "json":
		g.fail(span, "cannot convert a dynamically typed value to interface %s in --opt (use --native)", to.Name)
	}
	return "", false
}

// ifaceSigOf returns the declared signature of method on interface name.
func (g *optCodegen) ifaceSigOf(name, method string) *VType {
	if g.chk == nil || g.chk.Ifaces == nil {
		return nil
	}
	if info, ok := g.chk.Ifaces[name]; ok && info != nil {
		return info.Methods[method]
	}
	return nil
}

// ifaceConcreteMethodSig returns the (lowered) signature of conc's method,
// or nil when conc has no such method.
func (g *optCodegen) ifaceConcreteMethodSig(conc, method string) *VType {
	info := g.structInfos[conc]
	if info == nil {
		return nil
	}
	sig := info.Methods[method]
	if sig == nil {
		return nil
	}
	return g.genLower(sig)
}

func ifaceRetOK(t *VType) bool {
	return t != nil && t.Kind != "" && t.Kind != "any" && t.Kind != "typevar"
}

// ifaceMethodRetOf is the result type of calling method on a value of
// interface type recvT: the interface's declared return type when known,
// else the checker's recorded type of the call, else a concrete method's
// return type (inferred from its body as a last resort). ex may be nil.
func (g *optCodegen) ifaceMethodRetOf(recvT *VType, method string, ex *CallExpr) *VType {
	if sig := g.ifaceSigOf(recvT.Name, method); sig != nil && ifaceRetOK(sig.Ret) {
		return g.genLower(sig.Ret)
	}
	if ex != nil {
		if t, ok := g.types[ex]; ok && ifaceRetOK(t) {
			return t
		}
	}
	concs := g.ifaceConcretes(recvT.Name)
	for _, conc := range concs {
		if sig := g.ifaceConcreteMethodSig(conc, method); ifaceRetOK(sig) && ifaceRetOK(sig.Ret) {
			return sig.Ret
		}
	}
	for _, conc := range concs {
		key := recvT.Name + "." + method + "/" + conc
		cov := g.covInit()
		if cov.ifaceBusy[key] || g.chk == nil || g.chk.MethodDecls == nil {
			continue
		}
		decl := g.chk.MethodDecls[conc][method]
		if decl == nil || decl.RetType != nil {
			continue
		}
		cov.ifaceBusy[key] = true
		r := g.genInferRet(decl.Body)
		cov.ifaceBusy[key] = false
		if ifaceRetOK(r) {
			return r
		}
	}
	return nil
}

// ifaceFieldTypeOf is the type of field on an interface value: the field
// type of the first concrete that has it, or nil.
func (g *optCodegen) ifaceFieldTypeOf(recvT *VType, field string) *VType {
	for _, conc := range g.ifaceConcretes(recvT.Name) {
		if info := g.structInfos[conc]; info != nil {
			if ft := info.Fields[field]; ft != nil {
				return g.genLower(ft)
			}
		}
	}
	return nil
}

func (g *optCodegen) ifaceMissingError(span Span, msg string) string {
	if ps := g.covPosSet(span); ps != "" {
		g.emit("    " + ps)
	}
	g.emit(fmt.Sprintf("    vrt_rt_error(%s);", cQuote(msg)))
	return ""
}

// ifaceMethodCall generates a method call on an interface-typed receiver
// by dispatching on the box tag. ok=false leaves the call to the caller
// (the method exists neither on the interface nor on any concrete).
func (g *optCodegen) ifaceMethodCall(recvT *VType, fe *FieldExpr, ex *CallExpr, recvVal func() string, isRefRecv bool, span Span) (string, bool) {
	box := g.ifaceBoxOf(recvT, span)
	meth := fe.Name
	isig := g.ifaceSigOf(recvT.Name, meth)
	exists := isig != nil
	if !exists {
		for _, conc := range box.concretes {
			if info := g.structInfos[conc]; info != nil && info.Methods[meth] != nil {
				exists = true
				break
			}
		}
	}
	if !exists {
		return "", false
	}
	retT := g.ifaceMethodRetOf(recvT, meth, ex)
	if !ifaceRetOK(retT) {
		g.fail(span, "cannot determine the return type of method %s on %s in --opt (annotate it, or use --native)", meth, recvT.Name)
	}
	retT = g.genLower(retT)
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", box.cName, tmp, recvVal()))
	isVoid := retT.Kind == "void"
	var res string
	if !isVoid {
		res = g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(retT, span), res, g.zeroC(retT, span)))
	}
	tempRecv := !isRefRecv && !g.optAddrPlace(fe.Obj)
	g.emit(fmt.Sprintf("    switch (%s.tag) {", tmp))
	for idx, conc := range box.concretes {
		g.genPrepareMethod(&VType{Kind: "struct", Name: conc}, meth, span)
		sig := g.ifaceConcreteMethodSig(conc, meth)
		g.emit(fmt.Sprintf("    case %d: {", idx))
		if sig == nil {
			g.ifaceMissingError(span, fmt.Sprintf("struct %s has no method '%s'", conc, meth))
		} else {
			selfArg := fmt.Sprintf("(*(%s.v%d))", tmp, idx)
			if g.selfByRef[conc+"."+meth] {
				selfArg = fmt.Sprintf("%s.v%d", tmp, idx)
			}
			var call string
			var callRet *VType
			if g.chk != nil && g.chk.MethodDecls != nil && g.chk.MethodDecls[conc] != nil && g.covIsPolyMethod(conc, g.chk.MethodDecls[conc][meth]) {
				if c, ok := g.covPolyMethodCall(conc, meth, selfArg, ex, span); ok {
					call = c
				}
			}
			if call == "" {
				if sig.Ret != nil && sig.Ret.Kind == "void" && !isVoid {
					g.fail(span, "method %s.%s returns nothing, not %s as required by interface %s in --opt (use --native)", conc, meth, retT, recvT.Name)
				}
				args := []string{selfArg}
				for i, a := range ex.Args {
					var pt *VType = tAny
					if i+1 < len(sig.Params) {
						pt = g.genLower(sig.Params[i+1])
					}
					args = append(args, g.genExprAs(a, pt, span))
				}
				call = fmt.Sprintf("S_%s_%s(%s)", conc, meth, strings.Join(args, ", "))
				callRet = sig.Ret
			}
			if isVoid {
				g.emit("        " + call + ";")
			} else {
				g.emit(fmt.Sprintf("        %s = %s;", res, g.convertC(call, callRet, retT, span)))
			}
			if tempRecv && g.structDrops[conc] {
				g.emit(fmt.Sprintf("        S_%s_drop(*(%s.v%d));", conc, tmp, idx))
			}
		}
		g.emit("        break;")
		g.emit("    }")
	}
	g.emit("    default: {")
	g.ifaceMissingError(span, fmt.Sprintf("interface %s value has no method '%s'", recvT.Name, meth))
	g.emit("    }")
	g.emit("    }")
	if isVoid {
		return "((void)0)", true
	}
	return res, true
}

// ifaceFieldAccess generates a field read on an interface-typed receiver
// (oc is the receiver's C code, already dereferenced when a reference).
func (g *optCodegen) ifaceFieldAccess(ex *FieldExpr, recvT *VType, oc string, span Span) string {
	if ex.Optional {
		g.fail(span, "optional field access on interface %s is not supported in --opt (use --native)", recvT.Name)
	}
	box := g.ifaceBoxOf(recvT, span)
	ft := g.ifaceFieldTypeOf(recvT, ex.Name)
	if ft == nil {
		g.ifaceMissingError(span, fmt.Sprintf("value of interface %s has no field or method '%s'", recvT.Name, ex.Name))
		if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" && zt.Kind != "iface" {
			return g.zeroC(zt, span)
		}
		g.dataInit()
		return g.zeroC(tJSON, span)
	}
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", box.cName, tmp, oc))
	res := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ft, span), res, g.zeroC(ft, span)))
	g.emit(fmt.Sprintf("    switch (%s.tag) {", tmp))
	for idx, conc := range box.concretes {
		g.emit(fmt.Sprintf("    case %d: {", idx))
		var fct *VType
		if info := g.structInfos[conc]; info != nil {
			fct = info.Fields[ex.Name]
		}
		if fct == nil {
			g.ifaceMissingError(span, fmt.Sprintf("struct %s has no field or method '%s'", conc, ex.Name))
		} else {
			fct = g.genLower(fct)
			if !optConvOK(fct, ft) && fct.String() != ft.String() {
				g.fail(span, "field %s.%s has type %s, not %s as on other implementations of %s in --opt (use --native)", conc, ex.Name, fct, ft, recvT.Name)
			}
			g.emit(fmt.Sprintf("        %s = %s;", res, g.convertC(fmt.Sprintf("%s.v%d->%s", tmp, idx, cIdent(ex.Name)), fct, ft, span)))
		}
		g.emit("        break;")
		g.emit("    }")
	}
	g.emit("    default: {")
	g.ifaceMissingError(span, fmt.Sprintf("value of interface %s has no field '%s'", recvT.Name, ex.Name))
	g.emit("    }")
	g.emit("    }")
	return res
}

// ifaceFieldAssign generates a field assignment on an interface-typed
// receiver. The heap copy behind the box is shared, so the write reaches
// the value the receiver denotes.
func (g *optCodegen) ifaceFieldAssign(tgt *FieldExpr, ae *AssignExpr, recvT *VType, span Span) {
	box := g.ifaceBoxOf(recvT, span)
	ft := g.ifaceFieldTypeOf(recvT, tgt.Name)
	oc := g.genExpr(tgt.Obj)
	if g.refAwareType(tgt.Obj).Kind == "ref" {
		oc = "(*(" + oc + "))"
	}
	if ft == nil {
		var vc string
		if zt := g.typeOf(tgt); zt != nil && zt.Kind != "any" && zt.Kind != "void" && zt.Kind != "iface" {
			vc = g.genExprAs(ae.Value, zt, span)
		} else {
			vc = g.genExpr(ae.Value)
		}
		g.emit(fmt.Sprintf("    { __typeof__(%s) __v = %s; (void)__v; }", vc, vc))
		g.ifaceMissingError(span, fmt.Sprintf("value of interface %s has no field '%s'", recvT.Name, tgt.Name))
		return
	}
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", box.cName, tmp, oc))
	var rhs string
	if ae.Op == "=" {
		rhs = g.genExprAs(ae.Value, ft, span)
	} else {
		rhs = g.genExpr(ae.Value)
	}
	g.emit(fmt.Sprintf("    switch (%s.tag) {", tmp))
	for idx, conc := range box.concretes {
		g.emit(fmt.Sprintf("    case %d: {", idx))
		var fct *VType
		if info := g.structInfos[conc]; info != nil {
			fct = info.Fields[tgt.Name]
		}
		if fct == nil {
			g.ifaceMissingError(span, fmt.Sprintf("struct %s has no field '%s'", conc, tgt.Name))
		} else {
			fct = g.genLower(fct)
			place := fmt.Sprintf("%s.v%d->%s", tmp, idx, cIdent(tgt.Name))
			if ae.Op == "=" {
				g.emit(fmt.Sprintf("        %s = %s;", place, g.convertC(rhs, ft, fct, span)))
			} else {
				g.emitCompoundAssign(place, fct, ae, rhs, span)
			}
		}
		g.emit("        break;")
		g.emit("    }")
	}
	g.emit("    default: {")
	g.ifaceMissingError(span, fmt.Sprintf("value of interface %s has no field '%s'", recvT.Name, tgt.Name))
	g.emit("    }")
	g.emit("    }")
}

// ifaceAnyDrop reports whether any concrete implementing ifaceName has a
// drop method.
func (g *optCodegen) ifaceAnyDrop(ifaceName string) bool {
	for _, conc := range g.ifaceConcretes(ifaceName) {
		if g.structDrops[conc] {
			return true
		}
	}
	return false
}

// ifaceDropHelper returns the throw-time drop helper for a box of this
// interface: it dispatches on the tag to the concrete type's drop.
func (g *optCodegen) ifaceDropHelper(t *VType) string {
	box := g.ifaceBoxOf(t, Span{})
	name := "__drop_" + box.cName
	if g.dropHelpers == nil {
		g.dropHelpers = map[string]bool{}
	}
	if !g.dropHelpers[box.cName] {
		g.dropHelpers[box.cName] = true
		var b strings.Builder
		fmt.Fprintf(&b, "static void %s(void* p) { %s* b = (%s*)p; switch (b->tag) { ", name, box.cName, box.cName)
		for i, conc := range box.concretes {
			if g.structDrops[conc] {
				fmt.Fprintf(&b, "case %d: S_%s_drop(*(b->v%d)); break; ", i, conc, i)
			}
		}
		b.WriteString("default: break; } }\n")
		g.fnDecls.WriteString(b.String())
	}
	return name
}

// ifaceCopyBody writes the body of the deep-copy helper for an interface
// value (called from copyFn, which has already registered the helper):
// switch on the tag and deep-copy the concrete value behind the box.
func (g *optCodegen) ifaceCopyBody(b *strings.Builder, t *VType, ct string, span Span) {
	box := g.ifaceBoxOf(t, span)
	fmt.Fprintf(b, "    %s o = v;\n    switch (v.tag) {\n", ct)
	for i, conc := range box.concretes {
		fmt.Fprintf(b, "    case %d: o.v%d = (S_%s*)malloc(sizeof(S_%s)); if (o.v%d) *o.v%d = %s(*v.v%d); break;\n",
			i, i, conc, conc, i, i, g.copyFn(&VType{Kind: "struct", Name: conc}, span), i)
	}
	b.WriteString("    default: break;\n    }\n    return o;\n")
}
