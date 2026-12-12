// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// C interop for the --opt backend.
//
// A bodiless `extern fn` (or any extern fn carrying @cname) compiles to a
// small static C wrapper with the usual Vanta calling convention (int64_t,
// double, VStr, void* ...). The wrapper checks that every integer argument
// fits its declared C type, turns strings into NUL-terminated copies that live
// for the duration of the call, performs the call, copies out-parameters back
// and converts the result. Clang inlines the wrapper at -O3, so the call site
// is a direct C call.
//
// When the program names a header with @header("..."), the header is
// #included and the C function is called by name, so the compiler checks the
// call against the real prototype. The name is parenthesized, `(f)(args)`, so
// a function-like macro of the same name (zlib's gzgetc) cannot capture the
// call. Without a header, the wrapper declares the C function itself from
// the Vanta signature, under a private name bound to the C symbol with an asm
// label, so it can never clash with a declaration in a system header.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type optFFIState struct {
	externs     map[string]bool // names of the C-implemented extern fns
	used        map[string]bool // extern fns the program refers to
	headers     []string        // #include lines, in declaration order
	hasHeaders  bool
	helpersDone bool
}

// ffiParamKind classifies how one extern parameter or result crosses into C.
type ffiParamKind int

const (
	ffiBad ffiParamKind = iota
	ffiInt
	ffiFloat
	ffiBool
	ffiStr
	ffiOwnedStr
	ffiOptStr
	ffiPtr
	ffiRawBuf
	ffiRef
)

type ffiSlot struct {
	kind  ffiParamKind
	ctype string // C type of the value (pointee for ffiRef)
	name  string // Vanta spelling for messages (i32, cstr, ...)
	ityp  ffiIntType
	check bool      // integer needs a range check against the int64_t value
	inner *ffiSlot  // ffiRef: the pointee
	vt    *VType    // Vanta type
	te    *TypeExpr // declared type
	mut   bool      // ffiRef: &mut
}

// classifyFFI maps a declared extern type to how it crosses the boundary.
func (g *optCodegen) classifyFFI(te *TypeExpr, vt *VType, isRet bool) *ffiSlot {
	s := &ffiSlot{vt: vt, te: te}
	if te == nil {
		return s
	}
	switch te.Kind {
	case TypNamed:
		s.name = te.Name
		if it, ok := ffiIntTypes[te.Name]; ok {
			s.kind, s.ctype, s.ityp = ffiInt, it.Ctype, it
			s.check = it.Bits < 64 || it.Unsigned
			return s
		}
		if ct, ok := ffiFloatTypes[te.Name]; ok {
			s.kind, s.ctype = ffiFloat, ct
			return s
		}
		switch te.Name {
		case "int":
			s.kind, s.ctype, s.ityp = ffiInt, "int64_t", ffiIntType{Ctype: "int64_t", Bits: 64, Unsigned: false}
			return s
		case "float":
			s.kind, s.ctype = ffiFloat, "double"
			return s
		case "bool":
			s.kind, s.ctype = ffiBool, "bool"
			return s
		case "cstr", "string":
			s.kind, s.ctype = ffiStr, "const char*"
			return s
		case "owned_cstr":
			s.kind, s.ctype = ffiOwnedStr, "char*"
			if !isRet {
				s.kind = ffiStr
				s.ctype = "const char*"
			}
			return s
		case "rawbuf":
			if !isRet {
				s.kind, s.ctype = ffiRawBuf, "void*"
			}
			return s
		}
		if vt != nil && vt.Kind == "cptr" {
			s.kind, s.ctype = ffiPtr, "void*"
			return s
		}
	case TypOption:
		if !isRet && len(te.Args) == 1 && te.Args[0].Kind == TypNamed {
			switch te.Args[0].Name {
			case "cstr", "string":
				s.kind, s.ctype, s.name = ffiOptStr, "const char*", te.Args[0].Name+"?"
				return s
			}
		}
	case TypRef:
		if isRet || len(te.Args) != 1 || vt == nil || vt.Kind != "ref" {
			return s
		}
		in := g.classifyFFI(te.Args[0], vt.Elem, false)
		switch in.kind {
		case ffiInt, ffiFloat, ffiBool, ffiPtr:
			s.kind, s.inner, s.mut, s.ctype = ffiRef, in, te.Mutable, "void*"
			s.name = "&" + in.name
			if te.Mutable {
				s.name = "&mut " + in.name
			}
		}
		return s
	}
	return s
}

// ffiRange returns the inclusive bounds of an integer C type as C literals.
func ffiRange(it ffiIntType) (lo, hi string) {
	if it.Unsigned {
		if it.Bits >= 64 {
			return "0LL", ""
		}
		return "0LL", fmt.Sprintf("%dLL", (int64(1)<<uint(it.Bits))-1)
	}
	if it.Bits >= 64 {
		return "", ""
	}
	return fmt.Sprintf("(%dLL)", -(int64(1) << uint(it.Bits-1))), fmt.Sprintf("%dLL", (int64(1)<<uint(it.Bits-1))-1)
}

func ffiRangeCheck(val string, it ffiIntType) string {
	lo, hi := ffiRange(it)
	var conds []string
	if lo != "" {
		conds = append(conds, fmt.Sprintf("%s < %s", val, lo))
	}
	if hi != "" {
		conds = append(conds, fmt.Sprintf("%s > %s", val, hi))
	}
	if len(conds) == 0 {
		return ""
	}
	return strings.Join(conds, " || ")
}

// isCExtern reports whether d is implemented in C (rather than by its Vanta
// default body).
func isCExtern(d *FnDecl) bool {
	return d != nil && d.Extern && (d.Body == nil || d.CName != "")
}

func validCSymbol(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// ffiInit records the program's headers and emits the #include lines.
func (g *optCodegen) ffiInit(prog []Stmt) {
	g.ffi = &optFFIState{externs: map[string]bool{}}
	for _, st := range prog {
		if fd, ok := st.(*FnDecl); ok && isCExtern(fd) {
			if len(fd.Generics) > 0 {
				g.fail(fd.GetSpan(), "extern fn %s: generic extern functions cannot be called from C", fd.Name)
			}
			g.ffi.externs[fd.Name] = true
		}
		d, ok := st.(*LinkDirectiveStmt)
		if !ok || d.Kind != "header" {
			continue
		}
		line := ffiIncludeLine(d.Value, g.srcFile)
		dup := false
		for _, h := range g.ffi.headers {
			dup = dup || h == line
		}
		if !dup {
			g.ffi.headers = append(g.ffi.headers, line)
		}
	}
	// Only referenced externs get a wrapper: a binding file may declare
	// functions that this version of the C library does not have.
	g.ffi.used = map[string]bool{}
	if len(g.ffi.externs) > 0 {
		r := &flatRenamer{top: map[string]string{}, aliases: map[string]*flatModule{}, visit: func(v *VarExpr) {
			if g.ffi.externs[v.Name] {
				g.ffi.used[v.Name] = true
			}
		}}
		for _, st := range prog {
			r.topStmt(st)
		}
	}
	if len(g.ffi.headers) > 0 {
		if g.opts.Freestanding {
			g.fail(Span{}, "@header is not supported in --freestanding mode")
		}
		g.ffi.hasHeaders = true
		g.typeDecls.WriteString("// ---- C headers (@header) ----\n")
		for _, h := range g.ffi.headers {
			g.typeDecls.WriteString(h + "\n")
		}
	}
}

// ffiIncludeLine turns a @header value into an #include line: a path that
// exists relative to the source file is included by absolute path, anything
// else is a system header searched on the include path.
func ffiIncludeLine(h, srcFile string) string {
	h = strings.TrimSpace(h)
	if strings.HasPrefix(h, "<") || strings.HasPrefix(h, "\"") {
		return "#include " + h
	}
	if filepath.IsAbs(h) {
		return "#include " + cQuote(h)
	}
	if srcFile != "" {
		p := filepath.Join(filepath.Dir(srcFile), h)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return "#include " + cQuote(p)
		}
	}
	return "#include <" + h + ">"
}

const optFFIHelpers = `
// ---- C interop (extern fn) ----
#define VRT_FFI_STR2(x) #x
#define VRT_FFI_STR(x) VRT_FFI_STR2(x)
#define VRT_FFI_SYM(name) VRT_FFI_STR(__USER_LABEL_PREFIX__) name
__attribute__((noinline, cold, noreturn))
static void vrt_ffi_range(const char* fn, int arg, const char* ty, int64_t v) {
    char* p = (char*)malloc(200);
    if (!p) vrt_die("out of memory");
    int n = snprintf(p, 200, "extern %s: argument %d does not fit %s (got %lld)", fn, arg, ty, (long long)v);
    vrt_raise(v_str_lit(p, n), "runtime error: ");
}
__attribute__((noinline, cold, noreturn))
static void vrt_ffi_ret_range(const char* fn, const char* what, uint64_t v) {
    char* p = (char*)malloc(200);
    if (!p) vrt_die("out of memory");
    int n = snprintf(p, 200, "extern %s: %s value %llu does not fit int", fn, what, (unsigned long long)v);
    vrt_raise(v_str_lit(p, n), "runtime error: ");
}
static char* vrt_ffi_cstr(VStr s, const char* fn, int arg) {
    if (s.len > 0 && memchr(s.data, 0, (size_t)s.len)) {
        char* m = (char*)malloc(200);
        if (!m) vrt_die("out of memory");
        int n = snprintf(m, 200, "extern %s: argument %d contains a NUL byte and cannot be passed as a C string", fn, arg);
        vrt_raise(v_str_lit(m, n), "runtime error: ");
    }
    char* p = (char*)malloc((size_t)s.len + 1);
    if (!p) vrt_die("out of memory");
    if (s.len > 0) memcpy(p, s.data, (size_t)s.len);
    p[s.len] = 0;
    return p;
}
static VStr vrt_ffi_str(const char* s) {
    if (!s) return v_str_lit("", 0);
    size_t n = strlen(s);
    char* p = (char*)malloc(n + 1);
    if (!p) vrt_die("out of memory");
    memcpy(p, s, n + 1);
    return v_str_lit(p, (int64_t)n);
}
static void v_print_cptr(const char* name, const void* p) {
    if (p) printf("<%s %p>", name, p); else printf("<%s null>", name);
}
`

const optFFIHelpersFreestanding = `
// ---- C interop (extern fn) ----
#define VRT_FFI_STR2(x) #x
#define VRT_FFI_STR(x) VRT_FFI_STR2(x)
#define VRT_FFI_SYM(name) VRT_FFI_STR(__USER_LABEL_PREFIX__) name
static inline void vrt_ffi_range(const char* fn, int arg, const char* ty, int64_t v) { (void)fn; (void)arg; (void)ty; (void)v; __builtin_trap(); }
static inline void vrt_ffi_ret_range(const char* fn, const char* what, uint64_t v) { (void)fn; (void)what; (void)v; __builtin_trap(); }
`

func (g *optCodegen) ffiHelpers() {
	if g.ffi == nil {
		g.ffi = &optFFIState{}
	}
	if g.ffi.helpersDone {
		return
	}
	g.ffi.helpersDone = true
	if g.opts.Freestanding {
		g.typeDecls.WriteString(optFFIHelpersFreestanding)
	} else {
		g.typeDecls.WriteString(optFFIHelpers)
	}
}

// emitExternWrapper emits fn_<name>, the checked bridge to the C function.
func (g *optCodegen) emitExternWrapper(d *FnDecl) {
	if g.ffi != nil && g.ffi.used != nil && !g.ffi.used[d.Name] {
		return
	}
	span := d.GetSpan()
	sig := g.fnSigs[d.Name]
	if sig == nil {
		g.fail(span, "extern fn %s: missing signature", d.Name)
	}
	if len(d.Generics) > 0 {
		g.fail(span, "extern fn %s: generic extern functions cannot be called from C", d.Name)
	}
	csym := d.CName
	if csym == "" {
		csym = d.Name
	}
	if !validCSymbol(csym) {
		g.fail(span, "extern fn %s: %q is not a valid C symbol name", d.Name, csym)
	}
	g.ffiHelpers()
	g.cType(sig.Ret, span) // make sure any helper type exists before use

	var params []*ffiSlot
	for i, p := range d.Params {
		if p.Type == nil {
			g.fail(p.Pos, "extern fn %s: parameter '%s' needs a type (C functions are called with declared C types)", d.Name, p.Name)
		}
		s := g.classifyFFI(p.Type, sig.Params[i], false)
		if s.kind == ffiBad {
			g.fail(p.Pos, "extern fn %s: parameter '%s' has type %s, which cannot be passed to C (use i8..i64, u8..u64, isize, usize, f32, f64, bool, cstr, cstr?, cptr, an extern type, rawbuf, or &mut of a number, bool or pointer)", d.Name, p.Name, sig.Params[i])
		}
		if g.opts.Freestanding && (s.kind == ffiStr || s.kind == ffiOptStr) {
			g.fail(p.Pos, "extern fn %s: C strings are not supported in --freestanding mode", d.Name)
		}
		params = append(params, s)
	}
	var ret *ffiSlot
	if d.RetType != nil && sig.Ret != nil && sig.Ret.Kind != "void" {
		ret = g.classifyFFI(d.RetType, sig.Ret, true)
		if ret.kind == ffiBad {
			g.fail(span, "extern fn %s: return type %s cannot be returned from C (use i8..i64, u8..u64, isize, usize, f32, f64, bool, cstr, owned_cstr, cptr or an extern type)", d.Name, sig.Ret)
		}
		if g.opts.Freestanding && (ret.kind == ffiStr || ret.kind == ffiOwnedStr) {
			g.fail(span, "extern fn %s: C strings are not supported in --freestanding mode", d.Name)
		}
	}

	callee := "(" + csym + ")"
	if !g.ffi.hasHeaders {
		callee = "vx_ext_" + d.Name
		retC := "void"
		if ret != nil {
			retC = ret.ctype
			if ret.kind == ffiOwnedStr {
				retC = "char*"
			}
		}
		var pcs []string
		for _, s := range params {
			pcs = append(pcs, s.ctype)
		}
		if len(pcs) == 0 {
			pcs = []string{"void"}
		}
		fmt.Fprintf(&g.fnDecls, "extern %s %s(%s) __asm__(VRT_FFI_SYM(%s));\n", retC, callee, strings.Join(pcs, ", "), cQuote(csym))
	}

	retC := g.cType(sig.Ret, span)
	if ret == nil {
		retC = "void"
	}
	var ps []string
	for i, p := range d.Params {
		ps = append(ps, fmt.Sprintf("%s a%d", g.cType(sig.Params[i], p.Pos), i))
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "static inline %s fn_%s(%s) {\n", retC, d.Name, strings.Join(ps, ", "))
	symQ := cQuote(csym)
	var args, frees, copyBack []string
	// range checks first, so a failing check allocates nothing
	for i, s := range params {
		a := fmt.Sprintf("a%d", i)
		switch s.kind {
		case ffiInt:
			if cond := ffiRangeCheck(a, s.ityp); s.check && cond != "" {
				fmt.Fprintf(&b, "    if (__builtin_expect(%s, 0)) vrt_ffi_range(%s, %d, %s, %s);\n", cond, symQ, i+1, cQuote(s.name), a)
			}
		case ffiRef:
			if s.inner.kind == ffiInt && s.inner.check {
				if cond := ffiRangeCheck("(*"+a+")", s.inner.ityp); cond != "" {
					fmt.Fprintf(&b, "    if (__builtin_expect(%s, 0)) vrt_ffi_range(%s, %d, %s, *%s);\n", cond, symQ, i+1, cQuote(s.inner.name), a)
				}
			}
		}
	}
	for i, s := range params {
		a := fmt.Sprintf("a%d", i)
		switch s.kind {
		case ffiInt:
			args = append(args, fmt.Sprintf("(%s)%s", s.ctype, a))
		case ffiFloat:
			args = append(args, fmt.Sprintf("(%s)%s", s.ctype, a))
		case ffiBool:
			args = append(args, a)
		case ffiStr:
			fmt.Fprintf(&b, "    char* s%d = vrt_ffi_cstr(%s, %s, %d);\n", i, a, symQ, i+1)
			args = append(args, fmt.Sprintf("(void*)s%d", i))
			frees = append(frees, fmt.Sprintf("    free(s%d);\n", i))
		case ffiOptStr:
			fmt.Fprintf(&b, "    char* s%d = %s.some ? vrt_ffi_cstr(%s.val, %s, %d) : NULL;\n", i, a, a, symQ, i+1)
			args = append(args, fmt.Sprintf("(void*)s%d", i))
			frees = append(frees, fmt.Sprintf("    free(s%d);\n", i))
		case ffiPtr:
			args = append(args, a)
		case ffiRawBuf:
			args = append(args, fmt.Sprintf("(void*)%s.data", a))
		case ffiRef:
			in := s.inner
			switch {
			case in.kind == ffiInt && in.ctype != "int64_t", in.kind == ffiFloat && in.ctype == "float":
				fmt.Fprintf(&b, "    %s t%d = (%s)(*%s);\n", in.ctype, i, in.ctype, a)
				args = append(args, fmt.Sprintf("(void*)&t%d", i))
				if s.mut {
					back := fmt.Sprintf("    *%s = (%s)t%d;\n", a, g.cType(in.vt, span), i)
					if in.kind == ffiInt && in.ityp.Unsigned && in.ityp.Bits >= 64 {
						back = fmt.Sprintf("    if (__builtin_expect((uint64_t)t%d > (uint64_t)INT64_MAX, 0)) vrt_ffi_ret_range(%s, \"out-parameter\", (uint64_t)t%d);\n", i, symQ, i) + back
					}
					copyBack = append(copyBack, back)
				}
			default:
				args = append(args, fmt.Sprintf("(void*)%s", a))
			}
		}
	}
	call := fmt.Sprintf("%s(%s)", callee, strings.Join(args, ", "))
	post := strings.Join(frees, "") + strings.Join(copyBack, "")
	if ret == nil {
		fmt.Fprintf(&b, "    %s;\n%s}\n\n", call, post)
	} else {
		switch ret.kind {
		case ffiInt:
			fmt.Fprintf(&b, "    %s r = (%s)(%s);\n%s", ret.ctype, ret.ctype, call, post)
			if ret.ityp.Unsigned && ret.ityp.Bits >= 64 {
				fmt.Fprintf(&b, "    if (__builtin_expect((uint64_t)r > (uint64_t)INT64_MAX, 0)) vrt_ffi_ret_range(%s, \"returned\", (uint64_t)r);\n", symQ)
			}
			b.WriteString("    return (int64_t)r;\n}\n\n")
		case ffiFloat:
			fmt.Fprintf(&b, "    double r = (double)(%s);\n%s    return r;\n}\n\n", call, post)
		case ffiBool:
			fmt.Fprintf(&b, "    bool r = (bool)(%s);\n%s    return r;\n}\n\n", call, post)
		case ffiStr:
			fmt.Fprintf(&b, "    const char* r = (const char*)(%s);\n%s    return vrt_ffi_str(r);\n}\n\n", call, post)
		case ffiOwnedStr:
			fmt.Fprintf(&b, "    char* r = (char*)(%s);\n%s    VStr out = vrt_ffi_str(r);\n    free(r);\n    return out;\n}\n\n", call, post)
		case ffiPtr:
			fmt.Fprintf(&b, "    void* r = (void*)(%s);\n%s    return r;\n}\n\n", call, post)
		}
	}
	g.fnDefs.WriteString(b.String())
}

// genCPtrMethod lowers the methods of C pointer values.
// genRawPtrMethod lowers raw-pointer methods (bounds-checked in C).
func (g *optCodegen) genRawPtrMethod(name, recv string, recvExpr Expr, ex *CallExpr, span Span) string {
	if !optPure(recvExpr) {
		recv = g.covTmp(&VType{Kind: "rawptr"}, recv, span)
	}
	switch name {
	case "get_u8":
		return fmt.Sprintf("v_rawptr_get_u8(%s)", recv)
	case "set_u8":
		return fmt.Sprintf("v_rawptr_set_u8(%s, %s)", recv, g.genExprAs(ex.Args[0], tInt, span))
	case "get_u32":
		return fmt.Sprintf("v_rawptr_get_u32(%s)", recv)
	case "set_u32":
		return fmt.Sprintf("v_rawptr_set_u32(%s, %s)", recv, g.genExprAs(ex.Args[0], tInt, span))
	case "get_f64":
		return fmt.Sprintf("v_rawptr_get_f64(%s)", recv)
	case "set_f64":
		return fmt.Sprintf("v_rawptr_set_f64(%s, %s)", recv, g.genExprAs(ex.Args[0], tFloat, span))
	case "add":
		return fmt.Sprintf("((VRawPtr){%s.buf, %s.off + (%s)})", recv, recv, g.genExprAs(ex.Args[0], tInt, span))
	case "offset":
		return "(" + recv + ".off)"
	case "remaining":
		return "(" + recv + ".buf.len - " + recv + ".off)"
	case "base":
		return "(" + recv + ".buf)"
	}
	g.fail(span, "raw pointer has no method '%s'", name)
	return "0"
}

func (g *optCodegen) genCPtrMethod(name, recv string, nargs int, span Span) string {
	if nargs != 0 {
		g.fail(span, "%s() takes no arguments", name)
	}
	switch name {
	case "is_null":
		return "((" + recv + ") == NULL)"
	case "addr":
		return "((int64_t)(intptr_t)(" + recv + "))"
	}
	g.fail(span, "C pointers have no method '%s' (they have is_null() and addr())", name)
	return "0"
}

// genCPtrFromInt lowers the cptr(n) conversion.
func (g *optCodegen) genCPtrFromInt(ex *CallExpr, span Span) string {
	if len(ex.Args) != 1 {
		g.fail(span, "cptr() takes one int argument")
	}
	return "((void*)(intptr_t)(" + g.genExprAs(ex.Args[0], tInt, span) + "))"
}

// emitPrintCPtr prints a C pointer as <type 0x...>.
func (g *optCodegen) emitPrintCPtr(w *strings.Builder, code string, t *VType) {
	g.ffiHelpers()
	if g.opts.Freestanding {
		return
	}
	fmt.Fprintf(w, "    v_print_cptr(%s, %s);\n", cQuote(cptrString(t)), code)
}

// optFFIFlags returns the extra C compiler flags (include directories) and
// linker flags (libraries) that a program's @include and @link directives ask
// for. Relative paths are resolved against the source file's directory.
func optFFIFlags(prog []Stmt, file string) (cflags, ldflags []string) {
	dir := ""
	if file != "" && file != "<eval>" && file != "<stdin>" {
		dir = filepath.Dir(file)
	}
	rel := func(p string) string {
		if filepath.IsAbs(p) || dir == "" {
			return p
		}
		if q := filepath.Join(dir, p); fileOrDirExists(q) {
			if abs, err := filepath.Abs(q); err == nil {
				return abs
			}
			return q
		}
		return p
	}
	seen := map[string]bool{}
	add := func(dst *[]string, vs ...string) {
		key := strings.Join(vs, "\x00")
		if seen[key] {
			return
		}
		seen[key] = true
		*dst = append(*dst, vs...)
	}
	for _, st := range prog {
		d, ok := st.(*LinkDirectiveStmt)
		if !ok {
			continue
		}
		v := strings.TrimSpace(d.Value)
		if v == "" {
			continue
		}
		switch d.Kind {
		case "include":
			add(&cflags, "-I"+rel(v))
		case "link":
			switch {
			case strings.HasPrefix(v, "-"):
				add(&ldflags, strings.Fields(v)...)
			case strings.ContainsAny(v, `/\`) || strings.HasSuffix(v, ".a") || strings.HasSuffix(v, ".so") || strings.HasSuffix(v, ".dylib") || strings.HasSuffix(v, ".o"):
				add(&ldflags, rel(v))
			default:
				add(&ldflags, "-l"+strings.TrimPrefix(v, "lib"))
			}
		}
	}
	return cflags, ldflags
}

// optCCArgs inserts the FFI flags into a clang command line: compiler flags
// first, linker flags last (after the sources, as static linking requires).
func optCCArgs(args, cflags, ldflags []string, link bool) []string {
	out := make([]string, 0, len(args)+len(cflags)+len(ldflags))
	out = append(out, cflags...)
	out = append(out, args...)
	if link {
		out = append(out, ldflags...)
	}
	return out
}

// ffiIsExtern reports whether a call to name targets a C extern fn (which
// takes precedence over a builtin of the same name, e.g. `extern fn abs`).
func (g *optCodegen) ffiIsExtern(name string) bool {
	if g.ffi == nil || !g.ffi.externs[name] {
		return false
	}
	v := g.lookupVar(name)
	return v != nil && v.isDirectFn
}

// genExternCall calls the wrapper of a C extern fn.
func (g *optCodegen) genExternCall(name string, ex *CallExpr, span Span) string {
	v := g.lookupVar(name)
	if len(ex.Args) != len(v.typ.Params) {
		g.fail(span, "%s expects %d argument(s), got %d", name, len(v.typ.Params), len(ex.Args))
	}
	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		args[i] = g.genExprAs(a, v.typ.Params[i], span)
		g.markMoved(a)
	}
	return fmt.Sprintf("%s(%s)", v.cName, strings.Join(args, ", "))
}
