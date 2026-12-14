// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// `vanta bindgen`: generate Vanta extern declarations from a C header.
//
// The header is run through the system C preprocessor (`cc -E`, falling back
// to `clang -E`), so includes, macros and conditional compilation are expanded
// exactly as the C compiler sees them. The preprocessed text is tokenized and
// a small declaration parser reads the top-level typedefs, struct / union /
// enum declarations and function prototypes; `cc -dM -E` lists the macros,
// whose integer (and string) values are evaluated here. Only declarations
// that come from the named header itself are emitted (the headers it includes
// are used for typedef resolution only). Anything that has no Vanta
// representation is listed in a comment with the reason.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type bindgenOpts struct {
	header   string
	out      string
	prefix   string
	strip    bool
	incDirs  []string
	defines  []string
	links    []string
	noHeader bool
}

func cmdBindgen(args []string, stdout, stderr io.Writer) int {
	var o bindgenOpts
	usage := "Usage: vanta bindgen <header.h> [-o out.vt] [--prefix sqlite3_] [--strip-prefix] [-I dir]... [-D NAME[=V]]... [--link lib]...\n"
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, bool) {
			if i+1 < len(args) {
				i++
				return args[i], true
			}
			fmt.Fprintf(stderr, "vanta bindgen: %s needs a value\n\n%s", a, usage)
			return "", false
		}
		switch {
		case a == "-o":
			v, ok := next()
			if !ok {
				return 2
			}
			o.out = v
		case a == "--prefix":
			v, ok := next()
			if !ok {
				return 2
			}
			o.prefix = v
		case strings.HasPrefix(a, "--prefix="):
			o.prefix = strings.TrimPrefix(a, "--prefix=")
		case a == "--strip-prefix":
			o.strip = true
		case a == "--link":
			v, ok := next()
			if !ok {
				return 2
			}
			o.links = append(o.links, v)
		case strings.HasPrefix(a, "--link="):
			o.links = append(o.links, strings.TrimPrefix(a, "--link="))
		case a == "-I":
			v, ok := next()
			if !ok {
				return 2
			}
			o.incDirs = append(o.incDirs, v)
		case strings.HasPrefix(a, "-I"):
			o.incDirs = append(o.incDirs, strings.TrimPrefix(a, "-I"))
		case a == "-D":
			v, ok := next()
			if !ok {
				return 2
			}
			o.defines = append(o.defines, v)
		case strings.HasPrefix(a, "-D"):
			o.defines = append(o.defines, strings.TrimPrefix(a, "-D"))
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, usage)
			return 0
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "vanta bindgen: unknown flag %s\n\n%s", a, usage)
			return 2
		default:
			if o.header != "" {
				fmt.Fprintf(stderr, "vanta bindgen: only one header may be given\n\n%s", usage)
				return 2
			}
			o.header = a
		}
	}
	if o.header == "" {
		fmt.Fprint(stderr, "vanta bindgen: missing header\n\n"+usage)
		return 2
	}
	res, err := runBindgen(o)
	if err != nil {
		fmt.Fprintln(stderr, "vanta bindgen:", err)
		return 1
	}
	if o.out == "" {
		io.WriteString(stdout, res.src)
	} else {
		if err := os.WriteFile(o.out, []byte(res.src), 0644); err != nil {
			fmt.Fprintln(stderr, "vanta bindgen:", err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %s (%s)\n", o.out, res.summary())
	}
	return 0
}

// bindgenResult is the generated source plus what was emitted and skipped.
type bindgenResult struct {
	src       string
	functions int
	types     int
	constants int
	skipped   map[string]int // reason category -> count
}

func (r *bindgenResult) summary() string {
	s := fmt.Sprintf("%d functions, %d types, %d constants", r.functions, r.types, r.constants)
	if n := r.skippedTotal(); n > 0 {
		s += fmt.Sprintf(", %d skipped", n)
	}
	return s
}

func (r *bindgenResult) skippedTotal() int {
	n := 0
	for _, c := range r.skipped {
		n += c
	}
	return n
}

// ---- C preprocessor ----

func findCPreprocessor() (string, error) {
	for _, c := range []string{"clang", "cc", "gcc"} {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no C compiler found (tried cc, clang, gcc); bindgen needs one to preprocess the header")
}

func runBindgen(o bindgenOpts) (*bindgenResult, error) {
	cc, err := findCPreprocessor()
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "vanta-bindgen-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	include := "#include <" + o.header + ">\n"
	headerArg := o.header
	isLocal := false
	if st, err := os.Stat(o.header); err == nil && !st.IsDir() {
		abs, _ := filepath.Abs(o.header)
		include = "#include " + cQuote(abs) + "\n"
		isLocal = true
	}
	src := filepath.Join(tmp, "bindgen_input.c")
	if err := os.WriteFile(src, []byte(include), 0644); err != nil {
		return nil, err
	}
	var flags []string
	for _, d := range o.incDirs {
		flags = append(flags, "-I"+d)
	}
	for _, d := range o.defines {
		flags = append(flags, "-D"+d)
	}
	run := func(extra ...string) ([]byte, error) {
		args := append(append([]string{"-E"}, extra...), flags...)
		args = append(args, src)
		cmd := exec.Command(cc, args...)
		var out, errb bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errb
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("preprocessing %s failed: %v\n%s", o.header, err, strings.TrimSpace(errb.String()))
		}
		return out.Bytes(), nil
	}
	pp, err := run()
	if err != nil {
		return nil, err
	}
	macros, err := run("-dM")
	if err != nil {
		return nil, err
	}
	g := newBindgen(o)
	if err := g.parsePreprocessed(string(pp), src); err != nil {
		return nil, err
	}
	if g.mainFile == "" {
		return nil, fmt.Errorf("could not locate %s in the preprocessor output", o.header)
	}
	mainSrc, _ := os.ReadFile(g.mainFile)
	g.collectMacros(string(macros), string(mainSrc))
	headerDirective := headerArg
	if isLocal {
		headerDirective = filepath.ToSlash(o.header)
		if o.out != "" {
			absH, _ := filepath.Abs(o.header)
			absO, _ := filepath.Abs(filepath.Dir(o.out))
			if rel, err := filepath.Rel(absO, absH); err == nil {
				headerDirective = filepath.ToSlash(rel)
			}
		}
	}
	return g.emit(headerDirective)
}

// ---- C tokens ----

type cTok struct {
	kind byte // 'i' ident, 'n' number, 's' string, 'c' char, 'p' punct
	text string
	file string
	line int
}

func cTokenize(src string, emitFile func(tokFile string, line int)) []cTok {
	var toks []cTok
	file := ""
	line := 1
	i := 0
	n := len(src)
	atLineStart := true
	for i < n {
		c := src[i]
		if c == '\n' {
			line++
			i++
			atLineStart = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v' {
			i++
			continue
		}
		if atLineStart && c == '#' {
			// line marker: # <line> "file" flags...  (or #pragma / #line)
			j := i
			for j < n && src[j] != '\n' {
				j++
			}
			directive := strings.TrimSpace(src[i+1 : j])
			directive = strings.TrimPrefix(directive, "line ")
			fields := strings.Fields(directive)
			if len(fields) >= 2 {
				if ln, err := strconv.Atoi(fields[0]); err == nil {
					q := strings.Index(directive, "\"")
					if q >= 0 {
						rest := directive[q+1:]
						if e := strings.LastIndex(rest, "\""); e >= 0 {
							file = unescapeCPath(rest[:e])
						}
					}
					line = ln - 1 // the newline that ends the marker advances it
					if emitFile != nil {
						emitFile(directive, ln)
					}
				}
			}
			i = j
			continue
		}
		atLineStart = false
		switch {
		case c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			j := i + 1
			for j < n && (src[j] == '_' || src[j] == '$' || (src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || (src[j] >= '0' && src[j] <= '9')) {
				j++
			}
			// L"..." / u8"..." prefixes
			if j < n && (src[j] == '"' || src[j] == '\'') && (src[i:j] == "L" || src[i:j] == "u" || src[i:j] == "U" || src[i:j] == "u8") {
				i = j
				continue
			}
			toks = append(toks, cTok{'i', src[i:j], file, line})
			i = j
		case c >= '0' && c <= '9' || (c == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9'):
			j := i + 1
			for j < n {
				d := src[j]
				if d == '.' || d == '_' || (d >= '0' && d <= '9') || (d >= 'a' && d <= 'z') || (d >= 'A' && d <= 'Z') {
					j++
					continue
				}
				if d == '+' || d == '-' {
					prev := src[j-1]
					isHex := strings.HasPrefix(strings.ToLower(src[i:j]), "0x")
					if ((prev == 'e' || prev == 'E') && !isHex) || prev == 'p' || prev == 'P' {
						j++
						continue
					}
				}
				break
			}
			toks = append(toks, cTok{'n', src[i:j], file, line})
			i = j
		case c == '"' || c == '\'':
			j := i + 1
			for j < n && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j < n && src[j] == c {
				j++
			}
			kind := byte('s')
			if c == '\'' {
				kind = 'c'
			}
			toks = append(toks, cTok{kind, src[i:j], file, line})
			i = j
		default:
			p := string(c)
			for _, op := range []string{"...", "<<=", ">>=", "->", "++", "--", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "&=", "^=", "|=", "##"} {
				if strings.HasPrefix(src[i:], op) {
					p = op
					break
				}
			}
			toks = append(toks, cTok{'p', p, file, line})
			i += len(p)
		}
	}
	return toks
}

func unescapeCPath(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ---- C types ----

type cTy struct {
	kind     string // "base", "ptr", "func", "array", "struct", "union", "enum", "named"
	name     string // base spelling ("unsigned int"), tag name, or typedef name
	isConst  bool   // the pointee / value is const-qualified
	elem     *cTy   // ptr / array element, func result
	params   []cParam
	variadic bool
	noProto  bool // `f()` (unspecified parameters)
}

type cParam struct {
	name string
	ty   *cTy
}

func (t *cTy) String() string {
	if t == nil {
		return "?"
	}
	c := ""
	if t.isConst {
		c = "const "
	}
	switch t.kind {
	case "ptr":
		return t.elem.String() + "*"
	case "array":
		return t.elem.String() + "[]"
	case "func":
		ps := make([]string, len(t.params))
		for i, p := range t.params {
			ps[i] = p.ty.String()
		}
		if t.variadic {
			ps = append(ps, "...")
		}
		return t.elem.String() + "(" + strings.Join(ps, ", ") + ")"
	case "struct", "union", "enum":
		return c + t.kind + " " + t.name
	}
	return c + t.name
}

type cFunc struct {
	name string
	ty   *cTy
	line int
}

type cEnumConst struct {
	name  string
	value int64
	line  int
	ok    bool
}

type bindgen struct {
	o          bindgenOpts
	mainFile   string
	typedefs   map[string]*cTy
	tdOrder    []string
	tdMain     map[string]bool
	tags       map[string]bool // "struct X" / "union X" / "enum X" with a body
	funcs      []cFunc
	funcSeen   map[string]bool
	enumConsts []cEnumConst
	enumVals   map[string]int64
	macros     []bgMacro
	skipped    []bgSkip
	skipCount  map[string]int
	handles    map[string]bool
	handleList []string
	toks       []cTok
	pos        int
}

type bgMacro struct {
	name  string
	kind  byte // 'i' int, 's' string
	ival  int64
	sval  string
	order int
}

type bgSkip struct {
	name, reason, category string
	line                   int
}

func newBindgen(o bindgenOpts) *bindgen {
	return &bindgen{
		o:         o,
		typedefs:  map[string]*cTy{},
		tdMain:    map[string]bool{},
		tags:      map[string]bool{},
		funcSeen:  map[string]bool{},
		enumVals:  map[string]int64{},
		skipCount: map[string]int{},
		handles:   map[string]bool{},
	}
}

func (g *bindgen) skip(name, category, reason string, line int) {
	g.skipped = append(g.skipped, bgSkip{name: name, reason: reason, category: category, line: line})
	g.skipCount[category]++
}

func (g *bindgen) parsePreprocessed(pp, inputFile string) error {
	inputAbs, _ := filepath.Abs(inputFile)
	var prevFile string
	g.toks = cTokenize(pp, func(directive string, line int) {
		q := strings.Index(directive, "\"")
		if q < 0 {
			return
		}
		rest := directive[q+1:]
		e := strings.LastIndex(rest, "\"")
		if e < 0 {
			return
		}
		f := unescapeCPath(rest[:e])
		flags := strings.Fields(rest[e+1:])
		entering := len(flags) > 0 && flags[0] == "1"
		if strings.HasPrefix(f, "<") {
			return // <built-in>, <command line>
		}
		// The main header is the last file entered directly from the
		// synthetic input.c. GCC first enters stdc-predef.h from it,
		// which must not latch mainFile (it contains no declarations
		// we want); overwriting on each entry makes the actual target
		// header (entered last from input.c) win on both gcc/clang.
		if entering && sameFile(prevFile, inputAbs) && !strings.HasSuffix(f, "stdc-predef.h") {
			g.mainFile = f
		}
		prevFile = f
	})
	for g.pos < len(g.toks) {
		if err := g.topDecl(); err != nil {
			return err
		}
	}
	return nil
}

func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func (g *bindgen) peek() cTok {
	if g.pos < len(g.toks) {
		return g.toks[g.pos]
	}
	return cTok{kind: 'p', text: "<eof>"}
}

func (g *bindgen) peekAt(k int) cTok {
	if g.pos+k < len(g.toks) {
		return g.toks[g.pos+k]
	}
	return cTok{kind: 'p', text: "<eof>"}
}

func (g *bindgen) next() cTok {
	t := g.peek()
	if g.pos < len(g.toks) {
		g.pos++
	}
	return t
}

func (g *bindgen) is(text string) bool { t := g.peek(); return t.kind == 'p' && t.text == text }

func (g *bindgen) accept(text string) bool {
	if g.is(text) {
		g.pos++
		return true
	}
	return false
}

// skipBalanced skips a balanced (...) / [...] / {...} group starting at the
// current opening token.
func (g *bindgen) skipBalanced() {
	depth := 0
	for g.pos < len(g.toks) {
		t := g.next()
		if t.kind != 'p' {
			continue
		}
		switch t.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth <= 0 {
				return
			}
		}
	}
}

// skipToSemi skips the rest of a declaration we cannot parse.
func (g *bindgen) skipToSemi() {
	for g.pos < len(g.toks) {
		if g.is("(") || g.is("[") || g.is("{") {
			wasBrace := g.is("{")
			g.skipBalanced()
			if wasBrace && !g.is(";") && !g.is(",") && g.peek().kind != 'i' {
				return // a function body
			}
			continue
		}
		if g.accept(";") {
			return
		}
		g.pos++
	}
}

var cQualifiers = map[string]bool{
	"const": true, "volatile": true, "restrict": true, "__restrict": true, "__restrict__": true,
	"_Nullable": true, "_Nonnull": true, "_Null_unspecified": true, "__nullable": true, "__nonnull": true,
	"_Nullable_result": true, "__const": true, "__volatile__": true, "_Atomic": false,
	"register": true, "auto": true, "extern": true, "static": true, "inline": true, "__inline": true,
	"__inline__": true, "_Noreturn": true, "__extension__": true, "_Thread_local": true, "__thread": true,
	"__unaligned": true, "__ptr32": false, "__ptr64": false, "__cdecl": true, "__stdcall": true,
}

var cBaseWords = map[string]bool{
	"void": true, "char": true, "short": true, "int": true, "long": true, "signed": true, "unsigned": true,
	"float": true, "double": true, "_Bool": true, "bool": true, "__int128": true, "_Complex": true,
	"__signed": true, "__signed__": true, "_Float16": true, "__fp16": true, "__bf16": true,
}

// skipAttributes skips GNU / MS attribute syntax.
func (g *bindgen) skipAttributes() bool {
	any := false
	for {
		t := g.peek()
		if t.kind != 'i' {
			return any
		}
		switch t.text {
		case "__attribute__", "__attribute", "__declspec", "__asm__", "__asm", "asm", "_Alignas", "__alignas", "alignas":
			g.pos++
			if g.is("(") {
				g.skipBalanced()
			}
			any = true
		default:
			if cQualifiers[t.text] {
				return any
			}
			return any
		}
	}
}

// specifiers parses declaration specifiers. ok is false when the tokens do
// not start a declaration we understand.
func (g *bindgen) specifiers() (base *cTy, isTypedef bool, ok bool) {
	var words []string
	isConst := false
	for g.pos < len(g.toks) {
		g.skipAttributes()
		t := g.peek()
		if t.kind != 'i' {
			break
		}
		switch {
		case t.text == "typedef":
			isTypedef = true
			g.pos++
		case t.text == "const" || t.text == "__const":
			isConst = true
			g.pos++
		case t.text == "_Atomic":
			g.pos++
			if g.is("(") {
				g.skipBalanced()
			}
		case cQualifiers[t.text]:
			g.pos++
		case t.text == "__typeof__" || t.text == "typeof" || t.text == "__typeof":
			g.pos++
			g.skipBalanced()
			base = &cTy{kind: "named", name: "__typeof"}
		case t.text == "struct" || t.text == "union" || t.text == "enum":
			if base != nil || len(words) > 0 {
				return nil, isTypedef, false
			}
			g.pos++
			g.skipAttributes()
			name := ""
			if g.peek().kind == 'i' {
				name = g.next().text
			}
			g.skipAttributes()
			if g.is("{") {
				if name == "" {
					name = fmt.Sprintf("__anon%d", g.pos)
				}
				if t.text == "enum" {
					g.enumBody(t.line)
				} else {
					g.skipBalanced()
				}
				g.tags[t.text+" "+name] = true
			} else if t.text == "enum" && g.is(":") {
				// enum E : type (C23) -- skip the underlying type
				for !g.is("{") && !g.is(";") && g.pos < len(g.toks) {
					g.pos++
				}
				if g.is("{") {
					g.enumBody(t.line)
				}
			}
			base = &cTy{kind: t.text, name: name}
		case cBaseWords[t.text]:
			if base != nil {
				return nil, isTypedef, false
			}
			words = append(words, t.text)
			g.pos++
		case base == nil && len(words) == 0 && (g.typedefs[t.text] != nil || bgBuiltinTypedefs[t.text]):
			base = &cTy{kind: "named", name: t.text}
			g.pos++
		default:
			goto done
		}
	}
done:
	if base == nil && len(words) > 0 {
		base = &cTy{kind: "base", name: canonicalCBase(words)}
	}
	if base == nil {
		return nil, isTypedef, false
	}
	base.isConst = isConst
	return base, isTypedef, true
}

var bgBuiltinTypedefs = map[string]bool{"__builtin_va_list": true, "__gnuc_va_list": true, "va_list": true}

func canonicalCBase(words []string) string {
	unsigned, signed := false, false
	longs := 0
	core := ""
	for _, w := range words {
		switch w {
		case "unsigned":
			unsigned = true
		case "signed", "__signed", "__signed__":
			signed = true
		case "long":
			longs++
		case "int":
			if core == "" {
				core = "int"
			}
		default:
			core = w
		}
	}
	_ = signed
	switch core {
	case "char":
		if unsigned {
			return "unsigned char"
		}
		if signed {
			return "signed char"
		}
		return "char"
	case "short":
		if unsigned {
			return "unsigned short"
		}
		return "short"
	case "double":
		if longs > 0 {
			return "long double"
		}
		return "double"
	case "float", "void", "_Bool", "bool", "__int128", "_Complex", "_Float16", "__fp16", "__bf16":
		if unsigned && core == "__int128" {
			return "unsigned __int128"
		}
		return core
	}
	// int with modifiers
	name := "int"
	if longs == 1 {
		name = "long"
	} else if longs >= 2 {
		name = "long long"
	}
	if unsigned {
		return "unsigned " + name
	}
	return name
}

func (g *bindgen) enumBody(line int) {
	g.next() // {
	next := int64(0)
	okChain := true
	for g.pos < len(g.toks) && !g.is("}") {
		t := g.next()
		if t.kind != 'i' {
			continue
		}
		g.skipAttributes()
		val := next
		ok := okChain
		if g.accept("=") {
			start := g.pos
			depth := 0
			for g.pos < len(g.toks) {
				if depth == 0 && (g.is(",") || g.is("}")) {
					break
				}
				if g.is("(") {
					depth++
				} else if g.is(")") {
					depth--
				}
				g.pos++
			}
			v, err := evalCConst(g.toks[start:g.pos], g.constLookup)
			val, ok = v, err == nil
		}
		if ok {
			g.enumVals[t.text] = val
			next = val + 1
		}
		okChain = ok
		if t.file == g.mainFile {
			g.enumConsts = append(g.enumConsts, cEnumConst{name: t.text, value: val, line: t.line, ok: ok})
		}
		g.accept(",")
	}
	g.accept("}")
}

func (g *bindgen) constLookup(name string) (int64, bool) {
	v, ok := g.enumVals[name]
	return v, ok
}

// declarator parses one (possibly abstract) declarator around base.
func (g *bindgen) declarator(base *cTy) (string, *cTy, error) {
	g.skipAttributes()
	for g.is("*") || g.is("^") {
		if g.is("^") {
			return "", nil, fmt.Errorf("block pointer")
		}
		g.pos++
		p := &cTy{kind: "ptr", elem: base}
		for {
			g.skipAttributes()
			t := g.peek()
			if t.kind == 'i' && (t.text == "const" || t.text == "__const") {
				g.pos++
				continue
			}
			if t.kind == 'i' && cQualifiers[t.text] {
				g.pos++
				continue
			}
			break
		}
		base = p
	}
	g.skipAttributes()
	if g.is("(") && g.groupedDeclarator() {
		g.pos++
		hole := &cTy{}
		name, inner, err := g.declarator(hole)
		if err != nil {
			return "", nil, err
		}
		if !g.accept(")") {
			return "", nil, fmt.Errorf("expected ')' in declarator")
		}
		outer, err := g.suffixes(base)
		if err != nil {
			return "", nil, err
		}
		*hole = *outer
		return name, inner, nil
	}
	name := ""
	if t := g.peek(); t.kind == 'i' && !cQualifiers[t.text] && t.text != "__attribute__" {
		name = t.text
		g.pos++
	}
	t, err := g.suffixes(base)
	g.skipAttributes()
	return name, t, err
}

// groupedDeclarator decides whether "(" opens a nested declarator (as in
// `int (*fp)(void)`) rather than a parameter list.
func (g *bindgen) groupedDeclarator() bool {
	t := g.peekAt(1)
	if t.kind == 'p' {
		return t.text == "*" || t.text == "^" || t.text == "("
	}
	if t.kind == 'i' {
		if cBaseWords[t.text] || cQualifiers[t.text] || t.text == "struct" || t.text == "union" || t.text == "enum" || t.text == "void" || g.typedefs[t.text] != nil || bgBuiltinTypedefs[t.text] {
			return false
		}
		if t.text == "__attribute__" {
			return true
		}
		return true
	}
	return false
}

func (g *bindgen) suffixes(base *cTy) (*cTy, error) {
	if g.accept("[") {
		for !g.is("]") && g.pos < len(g.toks) {
			if g.is("(") || g.is("[") {
				g.skipBalanced()
				continue
			}
			g.pos++
		}
		g.accept("]")
		rest, err := g.suffixes(base)
		if err != nil {
			return nil, err
		}
		return &cTy{kind: "array", elem: rest}, nil
	}
	if g.is("(") {
		g.pos++
		fn := &cTy{kind: "func"}
		if g.accept(")") {
			fn.noProto = true
		} else {
			for {
				if g.accept("...") {
					fn.variadic = true
					break
				}
				pb, _, ok := g.specifiers()
				if !ok {
					return nil, fmt.Errorf("unsupported parameter near %q", g.peek().text)
				}
				pname, pt, err := g.declarator(pb)
				if err != nil {
					return nil, err
				}
				fn.params = append(fn.params, cParam{name: pname, ty: pt})
				if !g.accept(",") {
					break
				}
			}
			if !g.accept(")") {
				return nil, fmt.Errorf("expected ')' after parameters")
			}
			if len(fn.params) == 1 && fn.params[0].name == "" && fn.params[0].ty.kind == "base" && fn.params[0].ty.name == "void" {
				fn.params = nil
			}
		}
		rest, err := g.suffixes(base)
		if err != nil {
			return nil, err
		}
		fn.elem = rest
		return fn, nil
	}
	return base, nil
}

func (g *bindgen) topDecl() error {
	if g.accept(";") {
		return nil
	}
	start := g.peek()
	if start.kind == 'i' && (start.text == "_Static_assert" || start.text == "static_assert" || start.text == "__asm__" || start.text == "asm") {
		g.skipToSemi()
		return nil
	}
	base, isTypedef, ok := g.specifiers()
	if !ok {
		g.skipToSemi()
		return nil
	}
	if g.accept(";") {
		return nil // struct / enum declaration only
	}
	for {
		saved := g.pos
		name, ty, err := g.declarator(base)
		if err != nil || name == "" {
			if name != "" && start.file == g.mainFile && !isTypedef {
				g.skip(name, "unparsed", "declaration could not be parsed ("+errString(err)+")", start.line)
			}
			if g.pos == saved {
				g.pos++
			}
			g.skipToSemi()
			return nil
		}
		if isTypedef {
			if _, dup := g.typedefs[name]; !dup {
				g.tdOrder = append(g.tdOrder, name)
			}
			g.typedefs[name] = ty
			if start.file == g.mainFile {
				g.tdMain[name] = true
			}
		} else if ty.kind == "func" && start.file == g.mainFile && !g.funcSeen[name] {
			g.funcSeen[name] = true
			g.funcs = append(g.funcs, cFunc{name: name, ty: ty, line: start.line})
		}
		if g.is("{") {
			g.skipBalanced() // inline function body
			return nil
		}
		if g.accept("=") {
			for !g.is(",") && !g.is(";") && g.pos < len(g.toks) {
				if g.is("(") || g.is("{") || g.is("[") {
					g.skipBalanced()
					continue
				}
				g.pos++
			}
		}
		if g.accept(",") {
			continue
		}
		g.accept(";")
		return nil
	}
}

func errString(err error) string {
	if err == nil {
		return "no name"
	}
	return err.Error()
}

// ---- constant expressions ----

// evalCConst evaluates an integer constant expression.
func evalCConst(toks []cTok, lookup func(string) (int64, bool)) (int64, error) {
	e := &cExprEval{toks: toks, lookup: lookup}
	v, err := e.ternary()
	if err != nil {
		return 0, err
	}
	if e.pos != len(e.toks) {
		return 0, fmt.Errorf("unexpected %q", e.toks[e.pos].text)
	}
	return v, nil
}

type cExprEval struct {
	toks   []cTok
	pos    int
	lookup func(string) (int64, bool)
}

func (e *cExprEval) peek() string {
	if e.pos < len(e.toks) {
		return e.toks[e.pos].text
	}
	return ""
}

func (e *cExprEval) ternary() (int64, error) {
	c, err := e.binary(0)
	if err != nil {
		return 0, err
	}
	if e.peek() == "?" {
		e.pos++
		a, err := e.ternary()
		if err != nil {
			return 0, err
		}
		if e.peek() != ":" {
			return 0, fmt.Errorf("expected ':'")
		}
		e.pos++
		b, err := e.ternary()
		if err != nil {
			return 0, err
		}
		if c != 0 {
			return a, nil
		}
		return b, nil
	}
	return c, nil
}

var cBinPrec = map[string]int{
	"||": 1, "&&": 2, "|": 3, "^": 4, "&": 5, "==": 6, "!=": 6,
	"<": 7, ">": 7, "<=": 7, ">=": 7, "<<": 8, ">>": 8, "+": 9, "-": 9, "*": 10, "/": 10, "%": 10,
}

func (e *cExprEval) binary(minPrec int) (int64, error) {
	l, err := e.unary()
	if err != nil {
		return 0, err
	}
	for {
		op := e.peek()
		prec, ok := cBinPrec[op]
		if !ok || prec <= minPrec || e.toks[e.pos].kind != 'p' {
			return l, nil
		}
		e.pos++
		r, err := e.binary(prec)
		if err != nil {
			return 0, err
		}
		switch op {
		case "||":
			l = b2i(l != 0 || r != 0)
		case "&&":
			l = b2i(l != 0 && r != 0)
		case "|":
			l |= r
		case "^":
			l ^= r
		case "&":
			l &= r
		case "==":
			l = b2i(l == r)
		case "!=":
			l = b2i(l != r)
		case "<":
			l = b2i(l < r)
		case ">":
			l = b2i(l > r)
		case "<=":
			l = b2i(l <= r)
		case ">=":
			l = b2i(l >= r)
		case "<<":
			if r < 0 || r > 63 {
				return 0, fmt.Errorf("shift out of range")
			}
			l <<= uint(r)
		case ">>":
			if r < 0 || r > 63 {
				return 0, fmt.Errorf("shift out of range")
			}
			l >>= uint(r)
		case "+":
			l += r
		case "-":
			l -= r
		case "*":
			l *= r
		case "/", "%":
			if r == 0 {
				return 0, fmt.Errorf("division by zero")
			}
			if op == "/" {
				l /= r
			} else {
				l %= r
			}
		}
	}
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

var cIntCastTypes = map[string]bool{
	"int": true, "unsigned": true, "long": true, "short": true, "char": true, "signed": true,
	"int8_t": true, "int16_t": true, "int32_t": true, "int64_t": true, "uint8_t": true, "uint16_t": true,
	"uint32_t": true, "uint64_t": true, "size_t": true, "ssize_t": true, "intptr_t": true, "uintptr_t": true,
}

func (e *cExprEval) unary() (int64, error) {
	if e.pos >= len(e.toks) {
		return 0, fmt.Errorf("unexpected end")
	}
	t := e.toks[e.pos]
	if t.kind == 'p' {
		switch t.text {
		case "-", "+", "~", "!":
			e.pos++
			v, err := e.unary()
			if err != nil {
				return 0, err
			}
			switch t.text {
			case "-":
				return -v, nil
			case "~":
				return ^v, nil
			case "!":
				return b2i(v == 0), nil
			}
			return v, nil
		case "(":
			// integer cast: (int) x, (unsigned long) x
			j := e.pos + 1
			isCast := j < len(e.toks) && e.toks[j].kind == 'i'
			for j < len(e.toks) && e.toks[j].kind == 'i' {
				if !cIntCastTypes[e.toks[j].text] {
					isCast = false
				}
				j++
			}
			if isCast && j < len(e.toks) && e.toks[j].text == ")" && j+1 < len(e.toks) {
				e.pos = j + 1
				return e.unary()
			}
			e.pos++
			v, err := e.ternary()
			if err != nil {
				return 0, err
			}
			if e.peek() != ")" {
				return 0, fmt.Errorf("expected ')'")
			}
			e.pos++
			return v, nil
		}
		return 0, fmt.Errorf("unexpected %q", t.text)
	}
	e.pos++
	switch t.kind {
	case 'n':
		return parseCInt(t.text)
	case 'c':
		return parseCChar(t.text)
	case 'i':
		if v, ok := e.lookup(t.text); ok {
			return v, nil
		}
		return 0, fmt.Errorf("unknown name %s", t.text)
	}
	return 0, fmt.Errorf("unexpected %q", t.text)
}

func parseCInt(s string) (int64, error) {
	t := strings.TrimRight(s, "uUlL")
	if strings.ContainsAny(t, ".") || (!strings.HasPrefix(strings.ToLower(t), "0x") && strings.ContainsAny(t, "eE")) {
		return 0, fmt.Errorf("not an integer: %s", s)
	}
	t = strings.ReplaceAll(t, "'", "")
	var u uint64
	var err error
	switch {
	case strings.HasPrefix(t, "0x") || strings.HasPrefix(t, "0X"):
		u, err = strconv.ParseUint(t[2:], 16, 64)
	case strings.HasPrefix(t, "0b") || strings.HasPrefix(t, "0B"):
		u, err = strconv.ParseUint(t[2:], 2, 64)
	case len(t) > 1 && t[0] == '0':
		u, err = strconv.ParseUint(t[1:], 8, 64)
	default:
		u, err = strconv.ParseUint(t, 10, 64)
	}
	if err != nil {
		return 0, err
	}
	if u > 1<<63-1 {
		return 0, fmt.Errorf("%s does not fit int", s)
	}
	return int64(u), nil
}

func parseCChar(s string) (int64, error) {
	if len(s) < 3 {
		return 0, fmt.Errorf("bad char literal")
	}
	body := s[1 : len(s)-1]
	if body[0] != '\\' {
		if len(body) != 1 {
			return 0, fmt.Errorf("multi-char literal")
		}
		return int64(body[0]), nil
	}
	v, _, tail, err := strconv.UnquoteChar(body, '\'')
	if err != nil || tail != "" {
		return 0, fmt.Errorf("bad char literal")
	}
	return int64(v), nil
}

// ---- macros ----

var reDefine = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*define[ \t]+([A-Za-z_][A-Za-z0-9_]*)([ \t]|$)`)

func (g *bindgen) collectMacros(dm, mainSrc string) {
	defs := map[string][]cTok{}
	for _, ln := range strings.Split(dm, "\n") {
		ln = strings.TrimSpace(ln)
		if !strings.HasPrefix(ln, "#define ") {
			continue
		}
		rest := ln[len("#define "):]
		nameEnd := 0
		for nameEnd < len(rest) && (rest[nameEnd] == '_' || (rest[nameEnd] >= 'a' && rest[nameEnd] <= 'z') || (rest[nameEnd] >= 'A' && rest[nameEnd] <= 'Z') || (rest[nameEnd] >= '0' && rest[nameEnd] <= '9')) {
			nameEnd++
		}
		name := rest[:nameEnd]
		if nameEnd < len(rest) && rest[nameEnd] == '(' {
			continue // function-like macro
		}
		defs[name] = cTokenize(rest[nameEnd:], nil)
	}
	order := 0
	seen := map[string]bool{}
	var names []string
	for _, m := range reDefine.FindAllStringSubmatch(mainSrc, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			names = append(names, m[1])
		}
	}
	var evalMacro func(name string, depth int) (int64, bool)
	evalMacro = func(name string, depth int) (int64, bool) {
		if v, ok := g.enumVals[name]; ok {
			return v, true
		}
		toks, ok := defs[name]
		if !ok || depth > 32 || len(toks) == 0 {
			return 0, false
		}
		v, err := evalCConst(toks, func(n string) (int64, bool) { return evalMacro(n, depth+1) })
		return v, err == nil
	}
	for _, name := range names {
		toks, defined := defs[name]
		if !defined || len(toks) == 0 || strings.HasPrefix(name, "_") {
			continue
		}
		if !g.matchesPrefix(name, true) {
			continue
		}
		order++
		if v, ok := evalMacro(name, 0); ok {
			g.macros = append(g.macros, bgMacro{name: name, kind: 'i', ival: v, order: order})
			continue
		}
		if len(toks) == 1 && toks[0].kind == 's' {
			if s, err := strconv.Unquote(toks[0].text); err == nil {
				g.macros = append(g.macros, bgMacro{name: name, kind: 's', sval: s, order: order})
				continue
			}
		}
		g.skip(name, "macro", "macro is not an integer or string constant", 0)
	}
}

func (g *bindgen) matchesPrefix(name string, constant bool) bool {
	p := g.o.prefix
	if p == "" {
		return true
	}
	if strings.HasPrefix(name, p) {
		return true
	}
	if !constant {
		return false
	}
	// constants are usually upper case, and often drop a version digit:
	// --prefix sqlite3_ also selects SQLITE_OK
	up := strings.ToUpper(name)
	for _, cand := range []string{strings.ToUpper(p), strings.ToUpper(strings.TrimRight(strings.TrimRight(p, "_"), "0123456789")) + "_"} {
		if len(cand) > 1 && strings.HasPrefix(up, cand) {
			return true
		}
	}
	return false
}

// ---- mapping to Vanta ----

var bgStdTypedefs = map[string]string{
	"int8_t": "i8", "int16_t": "i16", "int32_t": "i32", "int64_t": "i64",
	"uint8_t": "u8", "uint16_t": "u16", "uint32_t": "u32", "uint64_t": "u64",
	"size_t": "usize", "ssize_t": "isize", "intptr_t": "isize", "uintptr_t": "usize", "ptrdiff_t": "isize",
	"off_t": "i64", "time_t": "i64", "bool": "bool", "_Bool": "bool",
}

var bgBaseTypes = map[string]string{
	"char": "i8", "signed char": "i8", "unsigned char": "u8",
	"short": "i16", "unsigned short": "u16",
	"int": "i32", "unsigned int": "u32",
	"long": "i64", "unsigned long": "u64",
	"long long": "i64", "unsigned long long": "u64",
	"float": "f32", "double": "f64", "_Bool": "bool", "bool": "bool",
}

// resolve follows typedefs, stopping at names with a direct Vanta mapping.
func (g *bindgen) resolve(t *cTy) *cTy {
	for i := 0; i < 64 && t != nil && t.kind == "named"; i++ {
		if _, ok := bgStdTypedefs[t.name]; ok {
			return t
		}
		if bgBuiltinTypedefs[t.name] {
			return t
		}
		next := g.typedefs[t.name]
		if next == nil {
			return t
		}
		if t.isConst && !next.isConst {
			c := *next
			c.isConst = true
			next = &c
		}
		t = next
	}
	return t
}

// handleFor returns the Vanta handle type name for a pointer to t, or "".
func (g *bindgen) handleFor(pointee *cTy) string {
	// a typedef name for a struct: `typedef struct sqlite3 sqlite3;` -> sqlite3
	if pointee.kind == "named" {
		r := g.resolve(pointee)
		if r.kind == "struct" {
			return g.structHandleName(r.name, pointee.name)
		}
		return ""
	}
	if pointee.kind == "struct" {
		return g.structHandleName(pointee.name, "")
	}
	return ""
}

func (g *bindgen) structHandleName(tag, preferred string) string {
	if preferred != "" && !strings.HasPrefix(preferred, "__") {
		return preferred
	}
	// prefer a typedef that names this struct directly
	for _, td := range g.tdOrder {
		t := g.typedefs[td]
		if t.kind == "struct" && t.name == tag {
			return td
		}
	}
	if strings.HasPrefix(tag, "__anon") {
		return ""
	}
	return tag
}

// pointerTypedefHandle maps `typedef struct gzFile_s *gzFile;` to gzFile.
func (g *bindgen) pointerTypedefHandle(named string) string {
	t := g.typedefs[named]
	if t == nil || t.kind != "ptr" {
		return ""
	}
	in := t.elem
	if in.kind == "named" {
		in = g.resolve(in)
	}
	if in.kind == "struct" {
		return named
	}
	return ""
}

// vantaType maps a C type to a Vanta extern type. why explains a failure.
func (g *bindgen) vantaType(t *cTy, isRet bool) (vt string, why string, cat string) {
	if t.kind == "named" {
		if v, ok := bgStdTypedefs[t.name]; ok {
			return v, "", ""
		}
		if bgBuiltinTypedefs[t.name] {
			return "", "takes a va_list", "va_list"
		}
		if h := g.pointerTypedefHandle(t.name); h != "" {
			g.useHandle(h)
			return h, "", ""
		}
	}
	r := g.resolve(t)
	switch r.kind {
	case "base":
		if r.name == "void" {
			if isRet {
				return "void", "", ""
			}
			return "", "void parameter", "unsupported type"
		}
		if v, ok := bgBaseTypes[r.name]; ok {
			return v, "", ""
		}
		return "", "is " + r.name, "unsupported type"
	case "named":
		if v, ok := bgStdTypedefs[r.name]; ok {
			return v, "", ""
		}
		if bgBuiltinTypedefs[r.name] {
			return "", "takes a va_list", "va_list"
		}
		return "", "unknown type " + r.name, "unsupported type"
	case "enum":
		return "i32", "", ""
	case "struct":
		return "", "passes struct " + r.name + " by value", "struct by value"
	case "union":
		return "", "passes union " + r.name + " by value", "union"
	case "array":
		return g.pointerType(&cTy{kind: "ptr", elem: r.elem}, isRet)
	case "ptr":
		return g.pointerType(r, isRet)
	case "func":
		return "", "function type", "unsupported type"
	}
	return "", "unsupported type " + r.String(), "unsupported type"
}

func (g *bindgen) pointerType(p *cTy, isRet bool) (string, string, string) {
	el := p.elem
	if el.kind == "named" {
		if h := g.pointerTypedefHandle(el.name); h != "" {
			// pointer to a handle: an out-parameter
			g.useHandle(h)
			if isRet {
				return "cptr", "", ""
			}
			return "&mut " + h, "", ""
		}
	}
	rel := g.resolve(el)
	if bgIsCharType(el, rel) {
		if isRet {
			return "cstr", "", ""
		}
		if rel.isConst || el.isConst {
			return "cstr?", "", "" // may be NULL: pass a string or none
		}
		return "cptr", "", "" // a writable char buffer
	}
	if h := g.handleFor(el); h != "" {
		g.useHandle(h)
		return h, "", ""
	}
	switch rel.kind {
	case "base":
		if rel.name == "void" {
			return "cptr", "", ""
		}
		// a byte pointer is a buffer; another number pointer an out-parameter
		if v, ok := bgBaseTypes[rel.name]; ok && v != "i8" && v != "u8" && !isRet && !rel.isConst && !el.isConst {
			return "&mut " + v, "", ""
		}
		return "cptr", "", ""
	case "named":
		if v, ok := bgStdTypedefs[rel.name]; ok && v != "i8" && v != "u8" && !isRet && !rel.isConst && !el.isConst {
			return "&mut " + v, "", ""
		}
		return "cptr", "", ""
	case "enum":
		if !isRet && !rel.isConst {
			return "&mut i32", "", ""
		}
		return "cptr", "", ""
	case "ptr":
		// pointer to pointer: an out-parameter for a handle or a pointer
		inner := rel.elem
		if h := g.handleFor(inner); h != "" && !isRet {
			g.useHandle(h)
			return "&mut " + h, "", ""
		}
		if isRet {
			return "cptr", "", ""
		}
		return "&mut cptr", "", ""
	case "func":
		return "cptr", "", "" // function pointer: pass none or a cptr
	case "union":
		return "cptr", "", ""
	}
	return "cptr", "", ""
}

func bgIsCharType(el, rel *cTy) bool {
	if rel.kind == "base" && (rel.name == "char" || rel.name == "unsigned char" || rel.name == "signed char") {
		// a typedef'd byte (zlib's Bytef) is a buffer, not text
		return el.kind != "named" || el.name == "char"
	}
	return false
}

func (g *bindgen) useHandle(h string) {
	if !g.handles[h] {
		g.handles[h] = true
		g.handleList = append(g.handleList, h)
	}
}

var bgReserved = map[string]bool{
	"self": true, "result": true, "type": false, "Some": true, "Ok": true, "Err": true, "some": true, "ok": true, "err": true,
}

func bgIdent(name string) string {
	if _, kw := keywords[name]; kw || bgReserved[name] {
		return name + "_"
	}
	return name
}

func (g *bindgen) emit(headerDirective string) (*bindgenResult, error) {
	res := &bindgenResult{skipped: map[string]int{}}
	var fnLines []string
	for _, f := range g.funcs {
		if !g.matchesPrefix(f.name, false) {
			continue
		}
		if strings.HasPrefix(f.name, "__") {
			continue
		}
		ft := f.ty
		if ft.variadic {
			g.skip(f.name, "variadic", "variadic function", f.line)
			continue
		}
		if ft.noProto {
			g.skip(f.name, "unsupported type", "declared without a prototype", f.line)
			continue
		}
		var ps []string
		used := map[string]bool{}
		bad := ""
		badCat := ""
		cbNote := false
		for i, p := range ft.params {
			vt, why, cat := g.vantaType(p.ty, false)
			if vt == "" {
				bad, badCat = fmt.Sprintf("parameter %d %s", i+1, why), cat
				break
			}
			if rp := g.resolve(p.ty); rp.kind == "ptr" && g.resolve(rp.elem).kind == "func" {
				cbNote = true
			}
			pn := p.name
			if pn == "" {
				pn = fmt.Sprintf("p%d", i)
			}
			pn = bgIdent(pn)
			for used[pn] {
				pn += "_"
			}
			used[pn] = true
			ps = append(ps, pn+": "+vt)
		}
		var rt string
		if bad == "" {
			var why, cat string
			rt, why, cat = g.vantaType(ft.elem, true)
			if rt == "" {
				why = strings.TrimPrefix(strings.TrimPrefix(why, "passes "), "is ")
				why = strings.TrimPrefix(why, "takes ")
				bad, badCat = "returns "+why, cat
			}
		}
		if bad != "" {
			if badCat == "unsupported type" && strings.Contains(bad, "function type") {
				badCat = "function pointer"
			}
			g.skip(f.name, badCat, bad, f.line)
			continue
		}
		vname := f.name
		attr := ""
		if g.o.strip && g.o.prefix != "" && strings.HasPrefix(vname, g.o.prefix) && len(vname) > len(g.o.prefix) {
			vname = strings.TrimPrefix(vname, g.o.prefix)
		}
		vname = bgIdent(vname)
		if vname != f.name {
			attr = "@cname(" + strconv.Quote(f.name) + ")\n"
		}
		line := attr + "extern fn " + vname + "(" + strings.Join(ps, ", ") + ")"
		if rt != "void" {
			line += " -> " + rt
		}
		if rt == "cstr" {
			if r := g.resolve(ft.elem); r.kind == "ptr" && !r.elem.isConst && !g.resolve(r.elem).isConst {
				line += " // returns char*: copied, not freed"
			}
		}
		if cbNote {
			line += " // callback parameters are cptr: pass none"
		}
		fnLines = append(fnLines, line)
		res.functions++
	}

	var b strings.Builder
	cmd := "vanta bindgen " + filepath.ToSlash(g.o.header)
	if g.o.prefix != "" {
		cmd += " --prefix " + g.o.prefix
	}
	if g.o.strip {
		cmd += " --strip-prefix"
	}
	for _, l := range g.o.links {
		cmd += " --link " + l
	}
	fmt.Fprintf(&b, "// Code generated by `%s`. DO NOT EDIT.\n", cmd)
	b.WriteString("//\n// C type mapping: int -> i32, long -> i64, char* -> cstr, struct pointers -> extern types,\n")
	b.WriteString("// T** out-parameters -> &mut T, other pointers (void*, buffers, callbacks) -> cptr.\n\n")
	if !g.o.noHeader {
		fmt.Fprintf(&b, "@header(%s)\n", strconv.Quote(headerDirective))
	}
	for _, l := range g.o.links {
		fmt.Fprintf(&b, "@link(%s)\n", strconv.Quote(l))
	}
	b.WriteString("\n")

	// constants: macros first (header order), then enum constants
	usedNames := map[string]bool{}
	for _, f := range g.funcs {
		usedNames[f.name] = true
	}
	var constLines []string
	for _, m := range g.macros {
		if usedNames[m.name] {
			continue
		}
		if _, kw := keywords[m.name]; kw {
			continue
		}
		usedNames[m.name] = true
		if m.kind == 'i' {
			constLines = append(constLines, fmt.Sprintf("const %s = %d", m.name, m.ival))
		} else {
			constLines = append(constLines, fmt.Sprintf("const %s = %s", m.name, strconv.Quote(m.sval)))
		}
	}
	for _, ec := range g.enumConsts {
		if !g.matchesPrefix(ec.name, true) || usedNames[ec.name] || strings.HasPrefix(ec.name, "_") {
			continue
		}
		if _, kw := keywords[ec.name]; kw {
			continue
		}
		if !ec.ok {
			g.skip(ec.name, "enum constant", "enum value could not be evaluated", ec.line)
			continue
		}
		usedNames[ec.name] = true
		constLines = append(constLines, fmt.Sprintf("const %s = %d", ec.name, ec.value))
	}
	res.constants = len(constLines)

	handles := g.handleList
	res.types = len(handles)
	if len(handles) > 0 {
		b.WriteString("// Opaque C types (pointers to them are handles; their fields are not accessible).\n")
		for _, h := range handles {
			fmt.Fprintf(&b, "extern type %s\n", h)
		}
		b.WriteString("\n")
	}
	if len(constLines) > 0 {
		b.WriteString("// Constants (#define and enum values).\n")
		for _, l := range constLines {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	if len(fnLines) > 0 {
		b.WriteString("// Functions.\n")
		for _, l := range fnLines {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n")
	}
	if len(g.skipped) > 0 {
		var fnSkips []bgSkip
		for _, s := range g.skipped {
			res.skipped[s.category]++
			if s.category != "macro" {
				fnSkips = append(fnSkips, s)
			}
		}
		cats := make([]string, 0, len(res.skipped))
		for c := range res.skipped {
			cats = append(cats, c)
		}
		sort.Strings(cats)
		var parts []string
		for _, c := range cats {
			parts = append(parts, fmt.Sprintf("%s: %d", c, res.skipped[c]))
		}
		fmt.Fprintf(&b, "// Skipped %d declarations (%s).\n", res.skippedTotal(), strings.Join(parts, ", "))
		for _, s := range fnSkips {
			fmt.Fprintf(&b, "// skipped %s: %s\n", s.name, s.reason)
		}
		if n := res.skipped["macro"]; n > 0 {
			var names []string
			for _, s := range g.skipped {
				if s.category == "macro" {
					names = append(names, s.name)
				}
			}
			b.WriteString(wrapComment("skipped macros (not integer or string constants): "+strings.Join(names, ", "), 100))
		}
	}
	src := b.String()
	formatted, err := FormatSource(src, "bindgen.vt")
	if err != nil {
		return nil, fmt.Errorf("generated source does not parse (please report this): %v", err)
	}
	res.src = formatted
	return res, nil
}

// wrapComment renders text as // comment lines of at most width columns.
func wrapComment(text string, width int) string {
	var b strings.Builder
	line := "//"
	for _, w := range strings.Fields(text) {
		if len(line)+1+len(w) > width && line != "//" {
			b.WriteString(line + "\n")
			line = "//"
		}
		line += " " + w
	}
	if line != "//" {
		b.WriteString(line + "\n")
	}
	return b.String()
}
