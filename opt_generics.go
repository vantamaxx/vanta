// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// Zero-cost generics for the --opt (C) backend.
//
// Every generic struct, enum, impl method, generic method and generic function
// is monomorphized: each distinct list of concrete type arguments gets its own
// C struct / tagged union / function, so a Box<int> holds a plain int64_t and a
// method on it compiles exactly like a hand-written one. Nothing is boxed and
// there is no runtime type information.
//
// An instance is represented inside the code generator by a struct / enum
// VType whose Name is the instance name (for example "4Pair_is" for
// Pair<int, string>); its structInfo / enumInfo holds the substituted field and
// variant types, so the rest of the backend handles it like any other struct.
//
// Name mangling is stable (it depends only on the types, never on emission
// order) and collision-free:
//
//	instance        <len(base)><base>_<enc(arg)>...       S_4Pair_is, E_5Maybe_i
//	instance method S_<instance>_<method>                  S_4Pair_is_swap
//	generic method  GM_<enc(receiver)>_<len(m)><m>_<enc>  GM_S3Boxi_3map_s
//	generic fn      fn_<len(name)><name>_<enc(arg)>...     fn_2id_i
//
// enc is a prefix code over [A-Za-z0-9_] (struct and enum names are length
// prefixed), and user identifiers never start with a digit, so an instance
// name can never equal a user type name and no two instantiations share one.

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

type optGenInst struct {
	kind    string // "struct" or "enum"
	base    string // declared name, e.g. "Pair"
	args    []*VType
	name    string // instance name (VType.Name); C type S_<name> / E_<name>
	display string // e.g. "Pair<int, string>"
	subst   map[string]*VType
}

type optGenMethod struct {
	decl *FnDecl
	impl *ImplDecl
}

type optGenState struct {
	active   bool // the program declares generic structs, enums or methods
	structs  map[string]*StructDecl
	enums    map[string]*EnumDecl
	methods  map[string]map[string]*optGenMethod // type -> method -> decl (generic types, and generic methods of any type)
	insts    map[string]*optGenInst
	report   map[string]bool
	done     map[string]bool
	pending  []func()
	want     map[Expr]*VType // expected type of a generic constructor (from an annotation / parameter)
	building map[string]bool // instances whose C layout is being emitted (recursive references)
	vecFns   map[string][]string
}

// genInit records the generic declarations of the program. It must run before
// any code is emitted.
func (g *optCodegen) genInit() {
	st := &optGenState{
		structs:  map[string]*StructDecl{},
		enums:    map[string]*EnumDecl{},
		methods:  map[string]map[string]*optGenMethod{},
		insts:    map[string]*optGenInst{},
		report:   map[string]bool{},
		done:     map[string]bool{},
		want:     map[Expr]*VType{},
		building: map[string]bool{},
		vecFns:   map[string][]string{},
	}
	g.gen = st
	// Instances are added to these maps: keep the checker's own maps intact.
	si := make(map[string]*structInfo, len(g.structInfos))
	for k, v := range g.structInfos {
		si[k] = v
	}
	g.structInfos = si
	ei := make(map[string]*enumInfo, len(g.enumInfos))
	for k, v := range g.enumInfos {
		ei[k] = v
	}
	g.enumInfos = ei
	sd := make(map[string]bool, len(g.structDrops))
	for k, v := range g.structDrops {
		sd[k] = v
	}
	g.structDrops = sd
	for _, s := range g.prog {
		switch d := s.(type) {
		case *StructDecl:
			if len(d.Generics) > 0 {
				st.structs[d.Name] = d
				st.active = true
			}
		case *EnumDecl:
			if len(d.Generics) > 0 {
				st.enums[d.Name] = d
				st.active = true
			}
		}
	}
	for _, s := range g.prog {
		d, ok := s.(*ImplDecl)
		if !ok {
			continue
		}
		genType := st.structs[d.TypeName] != nil || st.enums[d.TypeName] != nil
		for _, m := range d.Methods {
			if genType || len(m.Generics) > 0 {
				if st.methods[d.TypeName] == nil {
					st.methods[d.TypeName] = map[string]*optGenMethod{}
				}
				st.methods[d.TypeName][m.Name] = &optGenMethod{decl: m, impl: d}
				st.active = true
			}
		}
	}
}

// genSkipImpl reports whether an impl block belongs to a generic type (its
// methods are emitted per instance, on demand).
func (g *optCodegen) genSkipImpl(d *ImplDecl) bool {
	return g.gen != nil && (g.gen.structs[d.TypeName] != nil || g.gen.enums[d.TypeName] != nil)
}

// genNote records one instantiation for the report.
func (g *optCodegen) genNote(s string) {
	if g.gen != nil {
		g.gen.report[s] = true
	}
}

// genReport lists every instantiation of the program, sorted.
func (g *optCodegen) genReport() []string {
	if g.gen == nil {
		return nil
	}
	out := make([]string, 0, len(g.gen.report))
	for s := range g.gen.report {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// genFinish emits the instance methods requested so far (which may request
// more) and publishes the instantiation report.
func (g *optCodegen) genFinish() {
	if g.gen == nil {
		return
	}
	for len(g.gen.pending) > 0 {
		job := g.gen.pending[0]
		g.gen.pending = g.gen.pending[1:]
		job()
	}
	rep := g.genReport()
	if g.opts.MonoReport != nil {
		*g.opts.MonoReport = rep
	}
	if os.Getenv("VANTA_OPT_MONO") != "" {
		fmt.Fprintf(os.Stderr, "--opt monomorphization: %d instantiation(s)\n", len(rep))
		for _, r := range rep {
			fmt.Fprintf(os.Stderr, "  %s\n", r)
		}
	}
}

// optGenConcrete reports whether t is fully known: no any, no type variable and
// no generic type left without (concrete) arguments.
func (g *optCodegen) optGenConcrete(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "any", "typevar", "iface":
		return false
	case "struct", "enum":
		if g.gen != nil && (g.gen.structs[t.Name] != nil || g.gen.enums[t.Name] != nil) {
			return false // generic base: not lowered to an instance
		}
		if t.StructAny {
			return false
		}
		return true
	case "list", "option", "chan", "set", "ref", "generator", "fixedarray":
		return g.optGenConcrete(t.Elem)
	case "map":
		return g.optGenConcrete(t.Key) && g.optGenConcrete(t.Val)
	case "result":
		return g.optGenConcrete(t.Elem) && g.optGenConcrete(t.Val)
	case "tuple":
		for _, p := range t.Params {
			if !g.optGenConcrete(p) {
				return false
			}
		}
		return true
	case "fn":
		for _, p := range t.Params {
			if !g.optGenConcrete(p) {
				return false
			}
		}
		return t.Ret == nil || t.Ret.Kind == "void" || g.optGenConcrete(t.Ret)
	}
	return true
}

// genLower replaces every generic struct / enum type with concrete arguments by
// its instance (creating it on first use) and every bound type variable by its
// binding. Types that cannot be lowered yet are returned unchanged.
func (g *optCodegen) genLower(t *VType) *VType {
	if t == nil || g.gen == nil {
		return t
	}
	return g.genLowerRec(t, 0)
}

func (g *optCodegen) genLowerRec(t *VType, depth int) *VType {
	if t == nil {
		return nil
	}
	if depth > 64 {
		g.fail(Span{}, "generic type %s nests too deeply (infinitely recursive instantiation?)", t)
	}
	switch t.Kind {
	case "typevar":
		if r, ok := g.monoSubst[t.Name]; ok && r != nil && r.Kind != "typevar" {
			return g.genLowerRec(r, depth+1)
		}
		return t
	case "struct", "enum":
		var arity int
		if d := g.gen.structs[t.Name]; d != nil && t.Kind == "struct" {
			arity = len(d.Generics)
		} else if d := g.gen.enums[t.Name]; d != nil && t.Kind == "enum" {
			arity = len(d.Generics)
		} else {
			return t
		}
		if len(t.TypeArgs) != arity {
			return t
		}
		args := make([]*VType, arity)
		for i, a := range t.TypeArgs {
			args[i] = g.genLowerRec(a, depth+1)
			if !g.optGenConcrete(args[i]) {
				return t
			}
		}
		return g.genInstance(t.Kind, t.Name, args).vtype(g)
	}
	changed := false
	nt := *t
	if t.Elem != nil {
		if e := g.genLowerRec(t.Elem, depth+1); e != t.Elem {
			nt.Elem, changed = e, true
		}
	}
	if t.Key != nil {
		if e := g.genLowerRec(t.Key, depth+1); e != t.Key {
			nt.Key, changed = e, true
		}
	}
	if t.Val != nil {
		if e := g.genLowerRec(t.Val, depth+1); e != t.Val {
			nt.Val, changed = e, true
		}
	}
	if t.Ret != nil {
		if e := g.genLowerRec(t.Ret, depth+1); e != t.Ret {
			nt.Ret, changed = e, true
		}
	}
	if len(t.Params) > 0 {
		ps := make([]*VType, len(t.Params))
		pc := false
		for i, p := range t.Params {
			ps[i] = g.genLowerRec(p, depth+1)
			if ps[i] != p {
				pc = true
			}
		}
		if pc {
			nt.Params, changed = ps, true
		}
	}
	if !changed {
		return t
	}
	return &nt
}

func (inst *optGenInst) vtype(g *optCodegen) *VType {
	if inst.kind == "enum" {
		return &VType{Kind: "enum", Name: inst.name}
	}
	info := g.structInfos[inst.name]
	return &VType{Kind: "struct", Name: inst.name, StructFields: info.Fields, FieldOrder: info.FieldOrder}
}

// genEnc is the mangling code of a concrete (lowered) type.
func (g *optCodegen) genEnc(t *VType) string {
	if t == nil {
		g.fail(Span{}, "internal: mangling a missing type")
	}
	switch t.Kind {
	case "int":
		return "i"
	case "float":
		return "d"
	case "bool":
		return "b"
	case "string":
		return "s"
	case "void":
		return "v"
	case "none":
		return "n"
	case "bigint":
		return "G"
	case "decimal":
		return "H"
	case "arena":
		return "Q"
	case "rawbuf":
		return "W"
	case "list":
		return "L" + g.genEnc(t.Elem)
	case "option":
		return "O" + g.genEnc(t.Elem)
	case "chan":
		return "C" + g.genEnc(t.Elem)
	case "set":
		return "Z" + g.genEnc(t.Elem)
	case "generator":
		return "Y" + g.genEnc(t.Elem)
	case "fixedarray":
		return "X" + strconv.Itoa(t.Len) + g.genEnc(t.Elem)
	case "ref":
		if t.Mutable {
			return "m" + g.genEnc(t.Elem)
		}
		return "r" + g.genEnc(t.Elem)
	case "map":
		return "M" + g.genEnc(t.Key) + g.genEnc(t.Val)
	case "result":
		return "R" + g.genEnc(t.Elem) + g.genEnc(t.Val)
	case "array":
		switch t.Name {
		case "f64":
			return "Ad"
		case "u8":
			return "Au"
		}
		return "Ai"
	case "tuple", "fn":
		var b strings.Builder
		if t.Kind == "tuple" {
			b.WriteString("T")
		} else {
			b.WriteString("F")
		}
		b.WriteString(strconv.Itoa(len(t.Params)))
		for _, p := range t.Params {
			b.WriteString(g.genEnc(p))
		}
		if t.Kind == "fn" {
			r := t.Ret
			if r == nil || r.Kind == "any" {
				r = tVoid
			}
			b.WriteString(g.genEnc(r))
		}
		return b.String()
	case "struct", "enum":
		pfx := "S"
		if t.Kind == "enum" {
			pfx = "E"
		}
		if inst := g.gen.insts[t.Name]; inst != nil {
			var b strings.Builder
			b.WriteString(pfx + strconv.Itoa(len(inst.base)) + inst.base)
			for _, a := range inst.args {
				b.WriteString(g.genEnc(a))
			}
			return b.String()
		}
		return pfx + strconv.Itoa(len(t.Name)) + t.Name
	}
	g.fail(Span{}, "type %s cannot be a generic type argument in --opt", t)
	return ""
}

// genDisplay renders a lowered type the way the source spells it.
func (g *optCodegen) genDisplay(t *VType) string {
	if t == nil {
		return "any"
	}
	switch t.Kind {
	case "struct", "enum":
		if inst := g.gen.insts[t.Name]; inst != nil {
			return inst.display
		}
		return t.Name
	case "list":
		return "list<" + g.genDisplay(t.Elem) + ">"
	case "option":
		return g.genDisplay(t.Elem) + "?"
	case "map":
		return "map<" + g.genDisplay(t.Key) + ", " + g.genDisplay(t.Val) + ">"
	case "result":
		return "Result<" + g.genDisplay(t.Elem) + ", " + g.genDisplay(t.Val) + ">"
	case "ref":
		if t.Mutable {
			return "&mut " + g.genDisplay(t.Elem)
		}
		return "&" + g.genDisplay(t.Elem)
	case "tuple", "fn":
		ps := make([]string, len(t.Params))
		for i, p := range t.Params {
			ps[i] = g.genDisplay(p)
		}
		if t.Kind == "tuple" {
			return "(" + strings.Join(ps, ", ") + ")"
		}
		r := "void"
		if t.Ret != nil && t.Ret.Kind != "any" {
			r = g.genDisplay(t.Ret)
		}
		return "fn(" + strings.Join(ps, ", ") + ") -> " + r
	}
	return t.String()
}

func (g *optCodegen) genDisplayList(ts []*VType) string {
	ps := make([]string, len(ts))
	for i, a := range ts {
		ps[i] = g.genDisplay(a)
	}
	return strings.Join(ps, ", ")
}

// genInstance returns (creating and emitting it on first use) the instance of
// generic struct / enum base for the concrete, lowered type arguments args.
func (g *optCodegen) genInstance(kind, base string, args []*VType) *optGenInst {
	var b strings.Builder
	b.WriteString(strconv.Itoa(len(base)) + base + "_")
	for _, a := range args {
		b.WriteString(g.genEnc(a))
	}
	name := b.String()
	if inst := g.gen.insts[name]; inst != nil {
		return inst
	}
	inst := &optGenInst{kind: kind, base: base, args: args, name: name, subst: map[string]*VType{}}
	inst.display = base + "<" + g.genDisplayList(args) + ">"
	var gens []string
	if kind == "struct" {
		gens = g.gen.structs[base].Generics
	} else {
		gens = g.gen.enums[base].Generics
	}
	for i, gn := range gens {
		inst.subst[gn] = args[i]
	}
	g.gen.insts[name] = inst
	pfx := "S_"
	if kind == "enum" {
		pfx = "E_"
	}
	g.genNote(fmt.Sprintf("%s %s => %s%s", kind, inst.display, pfx, name))
	span := Span{}
	if kind == "struct" {
		decl := g.gen.structs[base]
		span = decl.GetSpan()
		baseInfo := g.chk.Structs[base]
		info := &structInfo{Name: name, Fields: map[string]*VType{}, FieldOrder: baseInfo.FieldOrder, Methods: map[string]*VType{}}
		g.structInfos[name] = info // registered first: recursive field types refer to it
		for _, f := range baseInfo.FieldOrder {
			info.Fields[f] = g.genLowerRec(substTypeVarsDeep(baseInfo.Fields[f], inst.subst), 0)
		}
		if g.structDrops[base] {
			g.structDrops[name] = true
		}
		g.genEmitStruct(inst, info, span)
		if g.structDrops[name] {
			g.genEnsureMethod(inst.vtype(g), "drop", span)
		}
	} else {
		decl := g.gen.enums[base]
		span = decl.GetSpan()
		baseInfo := g.chk.Enums[base]
		info := &enumInfo{Name: name, Variants: map[string][]*VType{}, VariantOrder: baseInfo.VariantOrder, Methods: map[string]*VType{}}
		g.enumInfos[name] = info
		for _, v := range baseInfo.VariantOrder {
			var fts []*VType
			for _, ft := range baseInfo.Variants[v] {
				fts = append(fts, g.genLowerRec(substTypeVarsDeep(ft, inst.subst), 0))
			}
			info.Variants[v] = fts
		}
		g.genEmitEnum(inst, info, span)
	}
	return inst
}

func (g *optCodegen) genEmitStruct(inst *optGenInst, info *structInfo, span Span) {
	name := inst.name
	fmt.Fprintf(&g.typeDecls, "typedef struct S_%s S_%s;\n", name, name)
	g.gen.building[name] = true
	cts := make([]string, len(info.FieldOrder))
	for i, f := range info.FieldOrder {
		ft := info.Fields[f]
		if !g.optGenConcrete(ft) {
			g.fail(span, "field '%s' of %s has no concrete type in --opt", f, inst.display)
		}
		if (ft.Kind == "struct" && ft.Name == name) || (ft.Kind == "fixedarray" && ft.Elem != nil && ft.Elem.Kind == "struct" && ft.Elem.Name == name) {
			g.fail(span, "%s contains itself by value (infinite size); hold it in a list instead", inst.display)
		}
		cts[i] = g.cType(ft, span)
	}
	delete(g.gen.building, name)
	fmt.Fprintf(&g.typeDecls, "struct S_%s {\n", name)
	for i, f := range info.FieldOrder {
		fmt.Fprintf(&g.typeDecls, "    %s %s;\n", cts[i], cIdent(f))
	}
	if len(info.FieldOrder) == 0 {
		g.typeDecls.WriteString("    char _empty;\n")
	}
	g.typeDecls.WriteString("};\n")
	g.genFlushVecFns(name)
}

func (g *optCodegen) genEmitEnum(inst *optGenInst, info *enumInfo, span Span) {
	name := inst.name
	fmt.Fprintf(&g.typeDecls, "typedef struct E_%s E_%s;\n", name, name)
	g.gen.building[name] = true
	cts := map[string][]string{}
	for _, v := range info.VariantOrder {
		for _, ft := range info.Variants[v] {
			if !g.optGenConcrete(ft) {
				g.fail(span, "variant %s of %s has no concrete payload type in --opt", v, inst.display)
			}
			if ft.Kind == "enum" && ft.Name == name {
				g.fail(span, "%s contains itself by value (infinite size); hold it in a list instead", inst.display)
			}
			cts[v] = append(cts[v], g.cType(ft, span))
		}
	}
	delete(g.gen.building, name)
	fmt.Fprintf(&g.typeDecls, "struct E_%s {\n    int tag;\n    union {\n", name)
	for vi, v := range info.VariantOrder {
		if len(cts[v]) == 0 {
			continue
		}
		g.typeDecls.WriteString("        struct { ")
		for fi, c := range cts[v] {
			fmt.Fprintf(&g.typeDecls, "%s f%d; ", c, fi)
		}
		fmt.Fprintf(&g.typeDecls, "} v%d;\n", vi)
	}
	g.typeDecls.WriteString("        int _pad;\n    } u;\n};\n")
	g.genFlushVecFns(name)
	var w strings.Builder
	if !g.genEqSupported(inst.vtype(g), map[string]bool{}) {
		return // == on this instance is rejected by genEqType
	}
	g.gen.done["eq:"+name] = true
	fmt.Fprintf(&g.fnDecls, "static inline bool v_eq_E_%s(E_%s a, E_%s b);\n", name, name, name)
	fmt.Fprintf(&w, "static inline bool v_eq_E_%s(E_%s a, E_%s b) {\n    if (a.tag != b.tag) return false;\n    switch (a.tag) {\n", name, name, name)
	for vi, v := range info.VariantOrder {
		fts := info.Variants[v]
		fmt.Fprintf(&w, "    case %d: return ", vi)
		if len(fts) == 0 {
			w.WriteString("true;\n")
			continue
		}
		parts := make([]string, len(fts))
		for fi, ft := range fts {
			parts[fi] = g.eqExpr(fmt.Sprintf("a.u.v%d.f%d", vi, fi), fmt.Sprintf("b.u.v%d.f%d", vi, fi), ft, span)
		}
		fmt.Fprintf(&w, "%s;\n", strings.Join(parts, " && "))
	}
	w.WriteString("    default: return true;\n    }\n}\n")
	g.copyDefs.WriteString(w.String())
}

// genPrintType lowers the type of a printed value and makes sure the print
// helper of an instance exists. Helpers are emitted on first use (a field of
// a type --opt cannot print only matters when the value is printed) as whole
// functions appended to copyDefs, never interleaved with another helper.
func (g *optCodegen) genPrintType(t *VType) *VType {
	t = g.genLower(t)
	if g.gen == nil || t == nil || (t.Kind != "struct" && t.Kind != "enum") {
		return t
	}
	inst := g.gen.insts[t.Name]
	if inst == nil || g.gen.done["print:"+t.Name] {
		return t
	}
	g.gen.done["print:"+t.Name] = true // first: recursive payloads print through it
	name := inst.name
	var w strings.Builder
	span := Span{}
	if inst.kind == "struct" {
		info := g.structInfos[name]
		fmt.Fprintf(&g.fnDecls, "static inline void v_print_S_%s(S_%s s);\n", name, name)
		fmt.Fprintf(&w, "static inline void v_print_S_%s(S_%s s) {\n    fputs(%s, stdout);\n", name, name, cQuote(inst.base+"("))
		for i, f := range info.FieldOrder {
			if i > 0 {
				w.WriteString("    fputs(\", \", stdout);\n")
			}
			fmt.Fprintf(&w, "    fputs(%s, stdout);\n", cQuote(f+": "))
			g.emitPrintValue(&w, "s."+cIdent(f), info.Fields[f], span, true)
		}
		w.WriteString("    putchar(')');\n}\n")
	} else {
		info := g.enumInfos[name]
		fmt.Fprintf(&g.fnDecls, "static inline void v_print_E_%s(E_%s e);\n", name, name)
		fmt.Fprintf(&w, "static inline void v_print_E_%s(E_%s e) {\n    switch (e.tag) {\n", name, name)
		for vi, v := range info.VariantOrder {
			fts := info.Variants[v]
			fmt.Fprintf(&w, "    case %d: fputs(%s, stdout);", vi, cQuote(inst.base+"."+v))
			if len(fts) > 0 {
				w.WriteString(" putchar('(');\n")
				for fi, ft := range fts {
					if fi > 0 {
						w.WriteString("    fputs(\", \", stdout);\n")
					}
					g.emitPrintValue(&w, fmt.Sprintf("e.u.v%d.f%d", vi, fi), ft, span, true)
				}
				w.WriteString("    putchar(')');")
			}
			w.WriteString(" break;\n")
		}
		w.WriteString("    }\n}\n")
	}
	g.copyDefs.WriteString(w.String())
	return t
}

// genEqSupported reports whether eqExpr can compare values of type t.
func (g *optCodegen) genEqSupported(t *VType, seen map[string]bool) bool {
	switch t.Kind {
	case "int", "float", "bool", "string":
		return true
	case "tuple":
		for _, p := range t.Params {
			if !g.genEqSupported(p, seen) {
				return false
			}
		}
		return true
	case "enum":
		inst := g.gen.insts[t.Name]
		if inst == nil {
			return true // ordinary enum: its helper is emitted with its declaration
		}
		if seen[t.Name] {
			return true
		}
		seen[t.Name] = true
		info := g.enumInfos[t.Name]
		for _, v := range info.VariantOrder {
			for _, ft := range info.Variants[v] {
				if !g.genEqSupported(ft, seen) {
					return false
				}
			}
		}
		return true
	}
	return false
}

// genEqType lowers the operand type of == and rejects instances whose
// payloads cannot be compared.
func (g *optCodegen) genEqType(t *VType, span Span) *VType {
	t = g.genLower(t)
	if g.gen != nil && t != nil && t.Kind == "enum" {
		if inst := g.gen.insts[t.Name]; inst != nil && !g.gen.done["eq:"+t.Name] {
			g.fail(span, "equality on %s not yet supported in --opt", inst.display)
		}
	}
	return t
}

// ---- recursive types: list<T> inside T ----

// genVecOfIncomplete is called by cType for a new list type. When the element
// is an instance whose layout is still being emitted, only the vector struct is
// declared now (it holds a pointer, so an incomplete element is fine); its
// inline functions follow the element's definition.
func (g *optCodegen) genVecOfIncomplete(vecName, elemC string, elem *VType) bool {
	if g.gen == nil || elem == nil || (elem.Kind != "struct" && elem.Kind != "enum") || !g.gen.building[elem.Name] {
		return false
	}
	fns := optVecFnsMacro()
	if fns == "" {
		return false
	}
	if !g.gen.done["#vvec-split"] {
		g.gen.done["#vvec-split"] = true
		g.typeDecls.WriteString(fns)
	}
	fmt.Fprintf(&g.typeDecls, "typedef struct { %s* data; int64_t len; int64_t cap; } %s;\n", elemC, vecName)
	g.gen.vecFns[elem.Name] = append(g.gen.vecFns[elem.Name], fmt.Sprintf("DEFINE_VVEC_FNS(%s, %s)\n", vecName, elemC))
	return true
}

func (g *optCodegen) genFlushVecFns(name string) {
	for _, s := range g.gen.vecFns[name] {
		g.typeDecls.WriteString(s)
	}
	delete(g.gen.vecFns, name)
}

// optVecFnsMacro derives DEFINE_VVEC_FNS (the vector's functions without its
// typedef) from the runtime's DEFINE_VVEC, so the two can never drift apart.
func optVecFnsMacro() string {
	const head = "#define DEFINE_VVEC(NAME, T) \\\n"
	i := strings.Index(optRuntimeHeader, head)
	if i < 0 {
		return ""
	}
	rest := optRuntimeHeader[i+len(head):]
	lines := strings.SplitAfter(rest, "\n")
	var body []string
	for _, ln := range lines {
		body = append(body, ln)
		if !strings.HasSuffix(strings.TrimRight(ln, "\n"), "\\") {
			break
		}
	}
	if len(body) < 2 || !strings.HasPrefix(body[0], "typedef struct {") {
		return ""
	}
	return "#define DEFINE_VVEC_FNS(NAME, T) \\\n" + strings.Join(body[1:], "")
}

// ---- type refinement ----

// genRefine lowers the static type of e and, where the checker could not pin
// a generic constructor's type arguments (inside a generic body, or from an
// empty literal), infers them from the arguments or the expected type.
func (g *optCodegen) genRefine(e Expr, t *VType) *VType {
	if g.gen == nil {
		return t
	}
	if g.gen.active {
		if r, isCtor := g.genCtorType(e); isCtor {
			return r
		}
	}
	switch e.(type) {
	case *MatchExpr, *IfExpr, *BlockExpr:
		// the expected type of a value-producing match / if (a return
		// value, an annotated binding) is exact; the checker's may name
		// another declaration's type parameters
		if w := g.gen.want[e]; w != nil && g.optGenConcrete(w) {
			return w
		}
	}
	t = g.genLower(t)
	if g.optGenConcrete(t) {
		return t
	}
	if ve, ok := e.(*VarExpr); ok {
		// the checker's type of a variable bound inside a generic body may
		// still mention type parameters; the variable's own type is concrete
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && g.optGenConcrete(v.typ) {
			return v.typ
		}
	}
	if r := g.genStructural(e); r != nil && g.optGenConcrete(r) {
		return r
	}
	if w := g.gen.want[e]; w != nil && g.optGenConcrete(w) {
		if _, isFn := e.(*FnExpr); isFn {
			return w
		}
	}
	if !g.gen.active {
		return t
	}
	if r := g.genInferCtor(e); r != nil {
		return r
	}
	if w := g.gen.want[e]; w != nil && g.optGenConcrete(w) {
		return w
	}
	return t
}

// genCtorType types a generic struct literal or generic enum variant from
// its arguments and expected type. The checker's type of a variant
// constructor names the enum declaration's own type parameters, which inside
// a generic body can collide with the body's (impl Maybe<T> { ... Maybe.Just(f(x)) }),
// so it is never used for one.
func (g *optCodegen) genCtorType(e Expr) (*VType, bool) {
	var base string
	isEnum := false
	switch x := e.(type) {
	case *CallExpr:
		if ve, ok := x.Fn.(*VarExpr); ok && g.gen.structs[ve.Name] != nil && g.lookupVar(ve.Name) == nil {
			base = ve.Name
		} else if fe, ok := x.Fn.(*FieldExpr); ok {
			if ve, ok2 := fe.Obj.(*VarExpr); ok2 && g.gen.enums[ve.Name] != nil && g.lookupVar(ve.Name) == nil {
				base, isEnum = ve.Name, true
			}
		}
	case *FieldExpr:
		if ve, ok := x.Obj.(*VarExpr); ok && g.gen.enums[ve.Name] != nil && g.lookupVar(ve.Name) == nil {
			if _, isVariant := g.chk.Enums[ve.Name].Variants[x.Name]; isVariant {
				base, isEnum = ve.Name, true
			}
		}
	}
	if base == "" {
		return nil, false
	}
	if r := g.genInferCtor(e); r != nil {
		return r, true
	}
	if isEnum {
		return &VType{Kind: "enum", Name: base}, true // unresolved: reported where it is emitted
	}
	return nil, false
}

// genSetWant records the expected type of a generic constructor expression.
func (g *optCodegen) genSetWant(e Expr, want *VType) {
	if g.gen == nil || want == nil {
		return
	}
	switch x := e.(type) {
	case *FnExpr:
		if want = g.genLower(want); want.Kind == "fn" && g.optGenConcrete(want) {
			g.gen.want[x] = want
		}
	case *MatchExpr, *IfExpr, *BlockExpr:
		if want = g.genLower(want); g.optGenConcrete(want) && want.Kind != "void" {
			g.gen.want[x] = want
		}
	case *CallExpr, *FieldExpr:
		if ce, ok := x.(*CallExpr); ok {
			if ve, ok2 := ce.Fn.(*VarExpr); ok2 && ve.Name == "set" && g.lookupVar(ve.Name) == nil {
				if want = g.genLower(want); want.Kind == "set" {
					g.gen.want[x] = want
				}
				return
			}
			if ve, ok2 := ce.Fn.(*VarExpr); ok2 && g.genericFns[ve.Name] != nil && g.lookupVar(ve.Name) == nil {
				// a generic function call: the expected result can bind
				// type parameters the arguments leave open
				if want = g.genLower(want); g.optGenConcrete(want) {
					g.gen.want[x] = want
				}
				return
			}
		}
		if !g.gen.active {
			return
		}
		want = g.genLower(want)
		if want.Kind == "struct" || want.Kind == "enum" {
			if g.gen.insts[want.Name] != nil {
				g.gen.want[x] = want
			}
		}
	}
}

// genBind matches a declared type pt (with type variables) against a concrete
// lowered type at, recording bindings in m.
func (g *optCodegen) genBind(pt, at *VType, m map[string]*VType) {
	if pt == nil || at == nil || at.Kind == "any" || at.Kind == "none" {
		return
	}
	switch pt.Kind {
	case "typevar":
		if _, ok := m[pt.Name]; !ok && g.optGenConcrete(at) {
			m[pt.Name] = at
		}
		return
	case "list", "option", "chan", "set", "ref", "generator", "fixedarray":
		if at.Kind == pt.Kind {
			g.genBind(pt.Elem, at.Elem, m)
		} else if pt.Kind == "option" {
			g.genBind(pt.Elem, at, m)
		} else if pt.Kind == "ref" {
			g.genBind(pt.Elem, at, m)
		}
	case "map":
		if at.Kind == "map" {
			g.genBind(pt.Key, at.Key, m)
			g.genBind(pt.Val, at.Val, m)
		}
	case "result":
		if at.Kind == "result" {
			g.genBind(pt.Elem, at.Elem, m)
			g.genBind(pt.Val, at.Val, m)
		}
	case "tuple", "fn":
		if at.Kind == pt.Kind && len(at.Params) == len(pt.Params) {
			for i := range pt.Params {
				g.genBind(pt.Params[i], at.Params[i], m)
			}
			if pt.Kind == "fn" {
				g.genBind(pt.Ret, at.Ret, m)
			}
		}
	case "struct", "enum":
		if at.Kind != pt.Kind {
			return
		}
		if inst := g.gen.insts[at.Name]; inst != nil && inst.base == pt.Name && len(pt.TypeArgs) == len(inst.args) {
			for i := range pt.TypeArgs {
				g.genBind(pt.TypeArgs[i], inst.args[i], m)
			}
		} else if at.Name == pt.Name && len(at.TypeArgs) == len(pt.TypeArgs) {
			for i := range pt.TypeArgs {
				g.genBind(pt.TypeArgs[i], g.genLower(at.TypeArgs[i]), m)
			}
		}
	}
}

// genInferCtor infers the instance built by a generic struct literal or enum
// variant constructor from its arguments.
func (g *optCodegen) genInferCtor(e Expr) *VType {
	switch x := e.(type) {
	case *CallExpr:
		if ve, ok := x.Fn.(*VarExpr); ok {
			decl := g.gen.structs[ve.Name]
			if decl == nil || g.lookupVar(ve.Name) != nil {
				return nil
			}
			baseInfo := g.chk.Structs[ve.Name]
			m := map[string]*VType{}
			pos := 0
			for i, a := range x.Args {
				fname := ""
				if i < len(x.ArgNames) && x.ArgNames[i] != "" {
					fname = x.ArgNames[i]
				} else if pos < len(baseInfo.FieldOrder) {
					fname = baseInfo.FieldOrder[pos]
					pos++
				}
				if ft := baseInfo.Fields[fname]; ft != nil {
					g.genBind(ft, g.typeOf(a), m)
				}
			}
			return g.genCompleteArgs("struct", ve.Name, decl.Generics, m, e)
		}
		if fe, ok := x.Fn.(*FieldExpr); ok {
			if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
				decl := g.gen.enums[ve.Name]
				if decl == nil || g.lookupVar(ve.Name) != nil {
					return nil
				}
				fts := g.chk.Enums[ve.Name].Variants[fe.Name]
				m := map[string]*VType{}
				for i, a := range x.Args {
					if i < len(fts) {
						g.genBind(fts[i], g.typeOf(a), m)
					}
				}
				return g.genCompleteArgs("enum", ve.Name, decl.Generics, m, e)
			}
		}
	case *FieldExpr:
		if ve, ok := x.Obj.(*VarExpr); ok {
			if decl := g.gen.enums[ve.Name]; decl != nil && g.lookupVar(ve.Name) == nil {
				return g.genCompleteArgs("enum", ve.Name, decl.Generics, map[string]*VType{}, e)
			}
		}
	}
	return nil
}

// genCompleteArgs turns bindings into an instance type; type parameters the
// arguments do not determine come from the expected type when there is one.
func (g *optCodegen) genCompleteArgs(kind, base string, gens []string, m map[string]*VType, e Expr) *VType {
	if w := g.gen.want[e]; w != nil {
		if inst := g.gen.insts[w.Name]; inst != nil && inst.base == base {
			for i, gn := range gens {
				if _, ok := m[gn]; !ok {
					m[gn] = inst.args[i]
				}
			}
		}
	}
	args := make([]*VType, len(gens))
	for i, gn := range gens {
		a, ok := m[gn]
		if !ok {
			return nil
		}
		args[i] = a
	}
	return g.genInstance(kind, base, args).vtype(g)
}

// genStructCtorName maps a generic struct literal to its instance name.
func (g *optCodegen) genStructCtorName(ex *CallExpr, name string) string {
	if g.gen == nil || g.gen.structs[name] == nil {
		return name
	}
	if w := g.gen.want[ex]; w != nil && w.Kind == "struct" {
		if inst := g.gen.insts[w.Name]; inst != nil && inst.base == name {
			return w.Name
		}
	}
	t := g.typeOf(ex)
	if t.Kind == "struct" && g.gen.insts[t.Name] != nil {
		return t.Name
	}
	g.fail(ex.GetSpan(), "cannot infer the type arguments of %s here (annotate the binding, e.g. `let x: %s<int> = ...`)", name, name)
	return name
}

// genEnumInstName maps a generic enum variant expression to its instance.
func (g *optCodegen) genEnumInstName(e Expr, name string) string {
	if g.gen == nil || g.gen.enums[name] == nil {
		return name
	}
	if w := g.gen.want[e]; w != nil && w.Kind == "enum" {
		if inst := g.gen.insts[w.Name]; inst != nil && inst.base == name {
			return w.Name
		}
	}
	t := g.typeOf(e)
	if t.Kind == "enum" && g.gen.insts[t.Name] != nil {
		return t.Name
	}
	g.fail(e.GetSpan(), "cannot infer the type arguments of %s here (annotate the binding, e.g. `let x: %s<int> = ...`)", name, name)
	return name
}

// genPatEnumName picks the enum info a pattern matches against.
func (g *optCodegen) genPatEnumName(name string, curT *VType) string {
	if g.gen != nil && g.gen.enums[name] != nil && curT != nil {
		t := g.genLower(curT)
		if t.Kind == "ref" && t.Elem != nil {
			t = t.Elem
		}
		if inst := g.gen.insts[t.Name]; inst != nil && inst.base == name {
			return t.Name
		}
		g.fail(Span{}, "cannot determine the type arguments of %s in this match", name)
	}
	return name
}

// genResolveType resolves a source type annotation in the current
// monomorphization context.
func (g *optCodegen) genResolveType(te *TypeExpr) *VType {
	saved := g.chk.Generics
	if len(g.monoSubst) > 0 {
		gens := append([]string{}, saved...)
		for k := range g.monoSubst {
			gens = append(gens, k)
		}
		sort.Strings(gens)
		g.chk.Generics = gens
	}
	t := g.chk.ResolveType(te)
	g.chk.Generics = saved
	if len(g.monoSubst) > 0 {
		t = substTypeVarsDeep(t, g.monoSubst)
	}
	return g.genLower(t)
}

// ---- methods ----

func (g *optCodegen) genImplGenerics(gm *optGenMethod) []string {
	gens := gm.impl.Generics
	if len(gens) == 0 {
		if d := g.gen.structs[gm.impl.TypeName]; d != nil {
			gens = d.Generics
		} else if d := g.gen.enums[gm.impl.TypeName]; d != nil {
			gens = d.Generics
		}
	}
	return gens
}

// genRecvSubst maps the impl's (and the declaration's) type parameter names to
// the receiver instance's arguments.
func (g *optCodegen) genRecvSubst(gm *optGenMethod, recv *VType) map[string]*VType {
	m := map[string]*VType{}
	inst := g.gen.insts[recv.Name]
	if inst == nil {
		return m
	}
	for k, v := range inst.subst {
		m[k] = v
	}
	for i, gn := range gm.impl.Generics {
		if i < len(inst.args) {
			m[gn] = inst.args[i]
		}
	}
	return m
}

// genMethodSig is the concrete signature of a method for receiver recv under
// subst (impl and method type parameters bound).
func (g *optCodegen) genMethodSig(gm *optGenMethod, recv *VType, subst map[string]*VType) *VType {
	saved := g.chk.Generics
	g.chk.Generics = append([]string{}, g.genImplGenerics(gm)...)
	raw := g.chk.FnSigOfDecl(gm.decl, gm.impl.TypeName)
	g.chk.Generics = saved
	savedSubst := g.monoSubst
	g.monoSubst = subst
	defer func() { g.monoSubst = savedSubst }()
	sig := &VType{Kind: "fn", Params: make([]*VType, len(raw.Params)), UserFn: true}
	for i, p := range raw.Params {
		sig.Params[i] = g.genLower(substTypeVarsDeep(p, subst))
	}
	if len(sig.Params) > 0 && len(gm.decl.Params) > 0 && gm.decl.Params[0].Name == "self" {
		sig.Params[0] = recv
	}
	if gm.decl.RetType == nil {
		sig.Ret = g.genInferRet(gm.decl.Body)
	} else {
		sig.Ret = g.genLower(substTypeVarsDeep(raw.Ret, subst))
	}
	return sig
}

// genEnsureMethod makes sure the (non-generic) method mname of the instance
// recv is declared, queuing its body, and records its signature in the
// instance info so the ordinary method-call path can use it.
func (g *optCodegen) genEnsureMethod(recv *VType, mname string, span Span) {
	if g.gen == nil || recv == nil {
		return
	}
	inst := g.gen.insts[recv.Name]
	if inst == nil {
		return
	}
	gm := g.gen.methods[inst.base][mname]
	if gm == nil || len(gm.decl.Generics) > 0 {
		return
	}
	pfx := "S_"
	var methods map[string]*VType
	if inst.kind == "enum" {
		pfx = "E_"
		methods = g.enumInfos[inst.name].Methods
	} else {
		methods = g.structInfos[inst.name].Methods
	}
	if methods[mname] != nil {
		return
	}
	subst := g.genRecvSubst(gm, recv)
	selfT := inst.vtype(g)
	sig := g.genMethodSig(gm, selfT, subst)
	if inst.kind == "struct" && mname != "drop" && len(gm.decl.Params) > 0 && gm.decl.Params[0].Name == "self" && g.chk.ParamMutated(gm.decl, 0) {
		sig.Params[0] = refOf(selfT, true)
		g.selfByRef[inst.name+"."+mname] = true
	}
	methods[mname] = sig
	cName := pfx + inst.name + "_" + mname
	g.genNote(fmt.Sprintf("method %s.%s => %s", inst.display, mname, cName))
	g.genDeclareAndQueue(cName, gm, sig, subst, inst.base+"."+mname, span)
}

func (g *optCodegen) genDeclareAndQueue(cName string, gm *optGenMethod, sig *VType, subst map[string]*VType, fnName string, span Span) {
	m := gm.decl
	retC := g.cType(sig.Ret, m.GetSpan())
	var ps []string
	for i, p := range m.Params {
		ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", retC, cName, strings.Join(ps, ", "))
	gens := append(append([]string{}, g.genImplGenerics(gm)...), m.Generics...)
	g.gen.pending = append(g.gen.pending, func() {
		savedSubst, savedGen := g.monoSubst, g.chk.Generics
		savedReq, savedEns, savedFnN := g.curRequires, g.curEnsures, g.curFnName
		savedScopes, savedDrops := g.scopes, g.dropScopes
		g.monoSubst, g.chk.Generics = subst, gens
		savedWant := g.genEnterCtx()
		g.curRequires, g.curEnsures, g.curFnName = m.Requires, m.Ensures, fnName
		g.scopes = []map[string]*optVar{savedScopes[0]}
		g.dropScopes = [][]string{nil}
		g.emitFnDef(cName, m.Params, sig, m.Body, m.GetSpan(), m.Name == "drop")
		g.genLeaveCtx(savedWant)
		g.scopes, g.dropScopes = savedScopes, savedDrops
		g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedFnN
		g.monoSubst, g.chk.Generics = savedSubst, savedGen
	})
}

// genPrepareMethod is called by the method-call path before it looks the
// method up: for an instance receiver it instantiates the method.
func (g *optCodegen) genPrepareMethod(rt *VType, mname string, span Span) {
	if g.gen != nil && g.gen.active {
		g.genEnsureMethod(rt, mname, span)
	}
}

// genGenericMethodCall compiles a call of a method that has its own type
// parameters (on a generic or ordinary receiver). ok is false when the method
// is not such a method.
func (g *optCodegen) genGenericMethodCall(rt *VType, fe *FieldExpr, ex *CallExpr, span Span, recvVal, recvPtr func() string, isRefRecv bool) (string, bool) {
	if g.gen == nil || !g.gen.active {
		return "", false
	}
	base := rt.Name
	if inst := g.gen.insts[rt.Name]; inst != nil {
		base = inst.base
	}
	gm := g.gen.methods[base][fe.Name]
	if gm == nil || len(gm.decl.Generics) == 0 {
		return "", false
	}
	subst := g.genRecvSubst(gm, rt)
	// bind the method's own type parameters from the arguments
	saved := g.chk.Generics
	g.chk.Generics = append([]string{}, g.genImplGenerics(gm)...)
	raw := g.chk.FnSigOfDecl(gm.decl, gm.impl.TypeName)
	g.chk.Generics = saved
	m := map[string]*VType{}
	for i, a := range ex.Args {
		if i+1 < len(raw.Params) {
			g.genBind(substTypeVarsDeep(raw.Params[i+1], subst), g.typeOf(a), m)
		}
	}
	if w := g.gen.want[ex]; w != nil {
		g.genBind(substTypeVarsDeep(raw.Ret, subst), w, m)
	}
	var targs []*VType
	for _, gn := range gm.decl.Generics {
		a, ok := m[gn]
		if !ok {
			g.fail(span, "cannot infer type parameter %s of method %s.%s in --opt (pass arguments that determine it)", gn, base, fe.Name)
		}
		subst[gn] = a
		targs = append(targs, a)
	}
	selfT := rt
	sig := g.genMethodSig(gm, selfT, subst)
	byRef := rt.Kind == "struct" && len(gm.decl.Params) > 0 && gm.decl.Params[0].Name == "self" && g.chk.ParamMutated(gm.decl, 0)
	if byRef {
		sig.Params[0] = refOf(selfT, true)
	}
	var enc strings.Builder
	for _, a := range targs {
		enc.WriteString(g.genEnc(a))
	}
	cName := "GM_" + g.genEnc(rt) + "_" + strconv.Itoa(len(fe.Name)) + fe.Name + "_" + enc.String()
	if !g.gen.done[cName] {
		g.gen.done[cName] = true
		g.genNote(fmt.Sprintf("method %s.%s<%s> => %s", g.genDisplay(rt), fe.Name, g.genDisplayList(targs), cName))
		g.genDeclareAndQueue(cName, gm, sig, subst, base+"."+fe.Name, span)
	}
	args := []string{}
	if byRef {
		if isRefRecv || g.optAddrPlace(fe.Obj) {
			args = append(args, recvPtr())
		} else {
			g.fail(span, "method %s.%s modifies self: call it on a variable", base, fe.Name)
		}
	} else {
		args = append(args, recvVal())
	}
	for i, a := range ex.Args {
		var pt *VType = tAny
		if i+1 < len(sig.Params) {
			pt = sig.Params[i+1]
		}
		args = append(args, g.genExprAs(a, pt, span))
	}
	return fmt.Sprintf("%s(%s)", cName, strings.Join(args, ", ")), true
}

// genMethodRetType is the result type of a call of a generic method (for
// typeOf), or nil.
func (g *optCodegen) genMethodRetType(ce *CallExpr) *VType {
	if g.gen == nil || !g.gen.active {
		return nil
	}
	fe, ok := ce.Fn.(*FieldExpr)
	if !ok {
		return nil
	}
	rt := g.typeOf(fe.Obj)
	if rt.Kind == "ref" && rt.Elem != nil {
		rt = rt.Elem
	}
	if rt.Kind != "struct" && rt.Kind != "enum" {
		return nil
	}
	base := rt.Name
	if inst := g.gen.insts[rt.Name]; inst != nil {
		base = inst.base
	}
	gm := g.gen.methods[base][fe.Name]
	if gm == nil {
		return nil
	}
	subst := g.genRecvSubst(gm, rt)
	saved := g.chk.Generics
	g.chk.Generics = append([]string{}, g.genImplGenerics(gm)...)
	raw := g.chk.FnSigOfDecl(gm.decl, gm.impl.TypeName)
	g.chk.Generics = saved
	if len(gm.decl.Generics) > 0 {
		for i, a := range ce.Args {
			if i+1 < len(raw.Params) {
				g.genBind(substTypeVarsDeep(raw.Params[i+1], subst), g.typeOf(a), subst)
			}
		}
	}
	if gm.decl.RetType == nil {
		if len(gm.decl.Generics) > 0 {
			return nil
		}
		g.genEnsureMethod(rt, fe.Name, ce.GetSpan())
		var methods map[string]*VType
		if info := g.structInfos[rt.Name]; info != nil && rt.Kind == "struct" {
			methods = info.Methods
		} else if info := g.enumInfos[rt.Name]; info != nil {
			methods = info.Methods
		}
		if sig := methods[fe.Name]; sig != nil {
			return sig.Ret
		}
		return nil
	}
	r := g.genLower(substTypeVarsDeep(raw.Ret, subst))
	if !g.optGenConcrete(r) && !(r != nil && r.Kind == "void") {
		return nil
	}
	return r
}

// ---- generic functions ----

// genFnName is the mangled C name of a generic function instance.
func (g *optCodegen) genFnName(gd *FnDecl, subst map[string]*VType) string {
	var b strings.Builder
	b.WriteString("fn_" + strconv.Itoa(len(gd.Name)) + gd.Name + "_")
	var disp []*VType
	for _, gn := range gd.Generics {
		b.WriteString(g.genEnc(subst[gn]))
		disp = append(disp, subst[gn])
	}
	name := b.String()
	g.genNote(fmt.Sprintf("fn %s<%s> => %s", gd.Name, g.genDisplayList(disp), name))
	return name
}

// genInferRet infers the result type of a body without a declared return type
// in the current monomorphization context.
func (g *optCodegen) genInferRet(body []Stmt) *VType {
	r := g.genLower(g.inferRetType(body))
	if r != nil && (r.Kind == "any" || !g.optGenConcrete(r)) && len(body) > 0 {
		if es, ok := body[len(body)-1].(*ExprStmt); ok {
			if _, isAssign := es.Expr.(*AssignExpr); isAssign {
				return tVoid
			}
		}
	}
	return r
}

// genStructural recomputes the type of an expression from its parts, for
// expressions whose checker type still mentions type parameters.
func (g *optCodegen) genStructural(e Expr) *VType {
	switch x := e.(type) {
	case *FieldExpr:
		ot := g.typeOf(x.Obj)
		if ot.Kind == "ref" && ot.Elem != nil {
			ot = ot.Elem
		}
		switch ot.Kind {
		case "struct":
			if info := g.structInfos[ot.Name]; info != nil {
				if ft := info.Fields[x.Name]; ft != nil {
					return g.genLower(ft)
				}
			}
		case "tuple":
			if i, err := strconv.Atoi(x.Name); err == nil && i >= 0 && i < len(ot.Params) {
				return ot.Params[i]
			}
		}
	case *IndexExpr:
		ot := g.typeOf(x.Obj)
		if ot.Kind == "ref" && ot.Elem != nil {
			ot = ot.Elem
		}
		switch ot.Kind {
		case "list", "fixedarray":
			return ot.Elem
		case "map":
			return ot.Val
		case "string":
			return tString
		}
	case *MatchExpr:
		for _, arm := range x.Arms {
			var r *VType
			if be, ok := arm.Body.(*BlockExpr); ok {
				if n := len(be.Stmts); n > 0 {
					if es, ok2 := be.Stmts[n-1].(*ExprStmt); ok2 {
						r = g.typeOf(es.Expr)
					}
				}
			} else {
				r = g.typeOf(arm.Body)
			}
			if r != nil && g.optGenConcrete(r) {
				return r
			}
		}
	case *IfExpr:
		for _, br := range [][]Stmt{x.Then, x.Else} {
			if n := len(br); n > 0 {
				if es, ok := br[n-1].(*ExprStmt); ok {
					if r := g.typeOf(es.Expr); r != nil && g.optGenConcrete(r) {
						return r
					}
				}
			}
		}
	case *BinaryExpr:
		switch x.Op {
		case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			return tBool
		case "??":
			if lt := g.typeOf(x.Left); lt.Kind == "option" && g.optGenConcrete(lt.Elem) {
				return lt.Elem
			}
			return g.typeOf(x.Right)
		}
		lt, rt := g.typeOf(x.Left), g.typeOf(x.Right)
		if lt.Kind == "float" || rt.Kind == "float" {
			return tFloat
		}
		if g.optGenConcrete(lt) {
			return lt
		}
		return rt
	case *UnaryExpr:
		if x.Op == "!" {
			return tBool
		}
		if x.Op == "-" {
			return g.typeOf(x.Expr)
		}
	case *ListLit:
		if len(x.Elems) > 0 {
			if et := g.typeOf(x.Elems[0]); g.optGenConcrete(et) {
				u := et
				for _, el := range x.Elems[1:] {
					if et2 := g.typeOf(el); et2 != nil {
						u2 := unify(u, et2)
						if u2 == nil || u2.Kind == "any" || !optConvOK(et2, u2) {
							return listOf(tAny)
						}
						u = u2
					}
				}
				return listOf(u)
			}
		}
	case *DictLit:
		if len(x.Keys) > 0 {
			kt, vt := g.typeOf(x.Keys[0]), g.typeOf(x.Values[0])
			if g.optGenConcrete(kt) && g.optGenConcrete(vt) {
				return mapOf(kt, vt)
			}
		}
	case *TupleLit:
		ps := make([]*VType, len(x.Elems))
		for i, el := range x.Elems {
			ps[i] = g.typeOf(el)
		}
		return &VType{Kind: "tuple", Params: ps}
	case *BlockExpr:
		if n := len(x.Stmts); n > 0 {
			if es, ok := x.Stmts[n-1].(*ExprStmt); ok {
				return g.typeOf(es.Expr)
			}
		}
	}
	return nil
}

// genBindLambda binds type parameters through an untyped lambda argument
// (x => x * 2) passed for a parameter of type pt (fn(T) -> U): once the
// parameter types are known from the other arguments, the lambda's body is
// typed with them to find its result type.
func (g *optCodegen) genBindLambda(pt *VType, a Expr, m map[string]*VType) {
	fx, ok := a.(*FnExpr)
	if !ok || pt == nil || pt.Kind != "fn" || len(pt.Params) != len(fx.Params) {
		return
	}
	if at := g.genLower(g.typeOf(fx)); g.optGenConcrete(at) {
		g.genBind(pt, at, m)
		return
	}
	scope := map[string]*optVar{}
	params := make([]*VType, len(fx.Params))
	for i, prm := range fx.Params {
		var t *VType
		if prm.Type != nil {
			t = g.genResolveType(prm.Type)
		} else {
			t = g.genLower(substTypeVarsDeep(pt.Params[i], m))
		}
		if !g.optGenConcrete(t) {
			return
		}
		params[i] = t
		scope[prm.Name] = &optVar{cName: cIdent(prm.Name), typ: t}
	}
	var ret *VType
	if fx.RetType != nil {
		ret = g.genResolveType(fx.RetType)
	} else {
		g.scopes = append(g.scopes, scope)
		ret = g.genInferRet(fx.Body)
		g.scopes = g.scopes[:len(g.scopes)-1]
	}
	if !g.optGenConcrete(ret) && !(ret != nil && ret.Kind == "void") {
		return
	}
	ft := fnType(params, ret)
	g.genBind(pt, ft, m)
	g.gen.want[fx] = g.genLower(substTypeVarsDeep(ft, m))
}

// genUnboundTypeParam rejects a call whose arguments (and expected result)
// do not determine type parameter gn although the signature mentions it:
// picking a type would be a guess.
func (g *optCodegen) genUnboundTypeParam(gd *FnDecl, sig *VType, gn string, ex *CallExpr) {
	if optTypeMentions(sig, gn) {
		g.fail(ex.GetSpan(), "cannot infer type parameter %s of %s in --opt (annotate the result, e.g. `let x: T = %s(...)` with a concrete T)", gn, gd.Name, gd.Name)
	}
}

func optTypeMentions(t *VType, name string) bool {
	if t == nil {
		return false
	}
	if t.Kind == "typevar" {
		return t.Name == name
	}
	if optTypeMentions(t.Elem, name) || optTypeMentions(t.Key, name) || optTypeMentions(t.Val, name) || optTypeMentions(t.Ret, name) {
		return true
	}
	for _, p := range t.Params {
		if optTypeMentions(p, name) {
			return true
		}
	}
	for _, a := range t.TypeArgs {
		if optTypeMentions(a, name) {
			return true
		}
	}
	return false
}

// genEnterCtx starts emitting a body in a new monomorphization context: an
// expected type recorded for an expression of a generic body in one
// instantiation must not leak into another.
func (g *optCodegen) genEnterCtx() map[Expr]*VType {
	saved := g.gen.want
	g.gen.want = map[Expr]*VType{}
	return saved
}

func (g *optCodegen) genLeaveCtx(saved map[Expr]*VType) {
	g.gen.want = saved
}
