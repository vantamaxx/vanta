package main

import (
	"fmt"
	"strings"
)

// Declaration order of the program's own (non-generic) structs and enums.
//
// Every such type is forward-declared first (`typedef struct S_N S_N;`) and
// counts as incomplete until its layout has been emitted, so a type may hold
// a list of itself (`struct N { kids: list<N> }`, `enum E { Node(list<E>) }`)
// or of a type declared later: the vector's functions are emitted once the
// element is complete (genVecOfIncomplete). Types are emitted in dependency
// order of what they hold by value, so declaration order in the source does
// not matter either.

// covTypeDeclOrder returns prog's non-generic struct and enum declarations,
// each after the types it holds by value, and emits their forward
// declarations.
func (g *optCodegen) covTypeDeclOrder(prog []Stmt) []Stmt {
	byName := map[string]Stmt{}
	var decls []Stmt
	for _, st := range prog {
		switch d := st.(type) {
		case *StructDecl:
			if len(d.Generics) == 0 && g.structInfos[d.Name] != nil {
				byName[d.Name] = st
				decls = append(decls, st)
			}
		case *EnumDecl:
			if len(d.Generics) == 0 && g.enumInfos[d.Name] != nil {
				byName[d.Name] = st
				decls = append(decls, st)
			}
		}
	}
	for _, st := range decls {
		switch d := st.(type) {
		case *StructDecl:
			fmt.Fprintf(&g.typeDecls, "typedef struct S_%s S_%s;\n", d.Name, d.Name)
			fmt.Fprintf(&g.fnDecls, "static inline void v_print_S_%s(S_%s s);\n", d.Name, d.Name)
			g.gen.building[d.Name] = true
		case *EnumDecl:
			fmt.Fprintf(&g.typeDecls, "typedef struct E_%s E_%s;\n", d.Name, d.Name)
			fmt.Fprintf(&g.fnDecls, "static inline void v_print_E_%s(E_%s e);\nstatic inline bool v_eq_E_%s(E_%s a, E_%s b);\n", d.Name, d.Name, d.Name, d.Name, d.Name)
			g.gen.building[d.Name] = true
		}
	}
	var valueDeps func(t *VType, out map[string]bool)
	valueDeps = func(t *VType, out map[string]bool) {
		if t == nil {
			return
		}
		switch t.Kind {
		case "struct", "enum":
			out[t.Name] = true
		case "option", "fixedarray":
			valueDeps(t.Elem, out)
		case "tuple", "result":
			for _, p := range t.Params {
				valueDeps(p, out)
			}
			valueDeps(t.Elem, out)
		}
	}
	state := map[string]int{} // 1 visiting, 2 done
	var order []Stmt
	var visit func(name string)
	visit = func(name string) {
		st := byName[name]
		if st == nil || state[name] != 0 {
			return
		}
		state[name] = 1
		deps := map[string]bool{}
		switch d := st.(type) {
		case *StructDecl:
			info := g.structInfos[d.Name]
			for _, f := range info.fieldOrder {
				valueDeps(info.fields[f], deps)
			}
		case *EnumDecl:
			info := g.enumInfos[d.Name]
			for _, v := range info.variantOrder {
				for _, ft := range info.variants[v] {
					valueDeps(ft, deps)
				}
			}
		}
		for _, st2 := range decls { // deterministic: source order
			n := covDeclName(st2)
			if deps[n] && n != name {
				visit(n)
			}
		}
		state[name] = 2
		order = append(order, st)
	}
	for _, st := range decls {
		visit(covDeclName(st))
	}
	return order
}

func covDeclName(st Stmt) string {
	switch d := st.(type) {
	case *StructDecl:
		return d.Name
	case *EnumDecl:
		return d.Name
	}
	return ""
}

// covTypeComplete marks a program type's layout as emitted.
func (g *optCodegen) covTypeComplete(name string) {
	delete(g.gen.building, name)
}

// covMapOfIncomplete is genVecOfIncomplete for maps: a map whose value type
// is still incomplete gets its struct now and its functions once the value
// type is complete.
func (g *optCodegen) covMapOfIncomplete(name, kc, vc string, vt *VType, args string) bool {
	if g.gen == nil || vt == nil {
		return false
	}
	vt = g.genLower(vt)
	if (vt.Kind != "struct" && vt.Kind != "enum") || !g.gen.building[vt.Name] {
		return false
	}
	fns := covFnsMacro("DEFINE_VMAP", "(NAME, K, V, HASH, EQ, KCMP)")
	if fns == "" {
		return false
	}
	if !g.gen.done["#vmap-split"] {
		g.gen.done["#vmap-split"] = true
		g.typeDecls.WriteString(fns)
	}
	fmt.Fprintf(&g.typeDecls, "typedef struct { %s* keys; %s* vals; uint8_t* states; int64_t len; int64_t cap; } %s;\n", kc, vc, name)
	g.gen.vecFns[vt.Name] = append(g.gen.vecFns[vt.Name], "DEFINE_VMAP_FNS("+args+")\n")
	return true
}

// covFnsMacro derives NAME_FNS (the container's functions without its
// typedef) from the runtime's NAME macro.
func covFnsMacro(macro, params string) string {
	head := "#define " + macro + params + " \\\n"
	i := strings.Index(optRuntimeHeader, head)
	if i < 0 {
		return ""
	}
	lines := strings.SplitAfter(optRuntimeHeader[i+len(head):], "\n")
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
	return "#define " + macro + "_FNS" + params + " \\\n" + strings.Join(body[1:], "")
}
