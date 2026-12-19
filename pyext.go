// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// `vanta build --opt --python` / `vanta pyext`: build a CPython extension
// module from a Vanta library source.
//
// The Vanta program is compiled with the --opt backend in C-ABI library
// mode (TranspileOptCEx with Lib), which emits the exported `vanta_<fn>`
// wrappers for every supported signature. The generated C is then combined
// in a single translation unit with a generated CPython wrapper that calls
// those exported functions, and the result is compiled with cc using the
// flags reported by python3-config. A single translation unit is used on
// purpose: the wrapper needs the generated runtime's exception state
// (VTry/vrt_try_top/v_exc_msg) so a Vanta throw becomes a Python
// RuntimeError instead of terminating the interpreter process.
//
// Supported exported types (see docs/python-interop.md for the full table):
// int, float, bool, string, void (return only), list<int|float|bool|string>,
// array<i64|f64|u8>, and structs with simple (supported) fields. Anything
// else in an exported signature is a generation-time error.
//
// Ownership: wrapper inputs are copied across the boundary, except that a
// contiguous float64/int64 buffer (NumPy array, array.array, memoryview,
// ...) passed for an array<f64>/array<i64> or list<float>/list<int>
// parameter is viewed in place (no copy) for the duration of the call.
// Outputs are always fresh Python objects copied out of Vanta memory.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// pyExportSig is one export candidate recorded by TranspileOptCEx
// (optBuildOpts.ExportSigs) with its inferred signature and the C types
// the code generator assigned to them.
type pyExportSig struct {
	Name       string
	ParamNames []string
	Params     []*VType
	Ret        *VType
	CRet       string
	CParams    []string
	Generic    bool
	// CallTarget is the C symbol the wrapper calls: vanta_<name>, or a
	// unique poly variant fn_<name>__pN for inferred signatures (set by
	// compilePyExt after transpilation; empty means vanta_<name>).
	CallTarget string
}

func cmdPyExt(args []string, stdout, stderr io.Writer) int {
	var file, out string
	debug := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--debug" || a == "-g":
			debug = true
		case a == "--opt" || a == "--lib":
			// Implied by pyext; accepted for symmetry with build.
		case a == "--freestanding" || a == "--no-libc":
			fmt.Fprint(stderr, "vanta pyext: --freestanding is not supported: Python extension builds are dynamic (hosted libc + libpython ABI)\n\nUsage: vanta pyext [--debug] <file.vt> [-o <module>]\n")
			return 2
		case a == "-o" && i+1 < len(args):
			out = args[i+1]
			i++
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "vanta pyext: unknown flag %q\n\nUsage: vanta pyext [--debug] <file.vt> [-o <module>]\n", a)
			return 2
		case file == "":
			file = a
		default:
			fmt.Fprintf(stderr, "vanta pyext: unexpected argument %q\n\nUsage: vanta pyext [--debug] <file.vt> [-o <module>]\n", a)
			return 2
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta pyext: missing file\n\nUsage: vanta pyext [--debug] <file.vt> [-o <module>]\n")
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta pyext:", err)
		return 1
	}
	outPath, err := compilePyExt(string(data), file, out, debug)
	if err != nil {
		fmt.Fprintln(stderr, "vanta pyext:", err)
		return 1
	}
	fmt.Fprintf(stdout, "built %s (%s, CPython extension)\n", outPath, file)
	return 0
}

// compilePyExt builds the CPython extension for src (Vanta source at file).
// out is the -o value: a module name or a path stem (e.g. "vmath" or
// "build/vmath"); the built module is <dir>/<module><extension-suffix>.
// It also writes <module>_pyext.c (the combined generated C + wrapper) and
// <module>.h (the C-ABI header) beside the module. Returns the .so/.pyd path.
func compilePyExt(src, file, out string, debug bool) (string, error) {
	_, cfg, err := pyFindPython()
	if err != nil {
		return "", err
	}
	mod, dir, outPath, err := pyModuleAndOut(file, out, cfg.extSuffix)
	if err != nil {
		return "", err
	}
	if err := secCheckOutputNotSource(file, outPath); err != nil {
		return "", err
	}
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", err
		}
	}
	prog, err := ParseSource(src, file)
	if err != nil {
		return "", err
	}
	flat, err := optFlattenImports(prog, file)
	if err != nil {
		return "", err
	}
	ffiCFlags, ffiLDFlags := optFFIFlags(flat, file)

	var sigs []pyExportSig
	ctypes := map[string]string{}
	cSrc, hdrSrc, terr := TranspileOptCEx(flat, file, optBuildOpts{Lib: true, Debug: debug, ExportSigs: &sigs, ExportCTypes: ctypes})
	if terr != nil {
		return "", terr
	}
	structs := map[string]*structInfo{}
	enums := map[string]*enumInfo{}
	if _, _, _, _, chk := CheckAndCollect(flat, file); chk != nil {
		if chk.Structs != nil {
			structs = chk.Structs
		}
		if chk.Enums != nil {
			enums = chk.Enums
		}
	}
	if err := pyValidateSigs(sigs, structs, enums); err != nil {
		return "", err
	}
	for i := range sigs {
		s := &sigs[i]
		if strings.Contains(cSrc, "vanta_"+s.Name+"(") {
			continue
		}
		// No plain export: the function exists only as inferred
		// monomorphized variants (fn_<name>__pN). Export it through a
		// unique variant whose C signature matches the recorded one.
		if target, ok := pyPolyVariant(cSrc, s); ok {
			s.CallTarget = target
			continue
		}
		return "", fmt.Errorf("pyext: function %q cannot be exported: no C-ABI wrapper vanta_%s was generated and no unique inferred variant matches its signature; annotate its parameters and return type explicitly (or give generic functions concrete wrappers)", s.Name, s.Name)
	}

	combined := "#define PY_SSIZE_T_CLEAN\n#define VPY_TRACK_GROW 1\n#include <Python.h>\n\n" +
		"// ===== Vanta-generated C (from " + filepath.Base(file) + ", --opt --lib) =====\n" + cSrc +
		"\n// ===== Python wrapper (generated by vanta build --python; do not edit) =====\n" +
		genPyWrapper(mod, filepath.Base(file), sigs, structs, enums, ctypes, pyGrowRiskParams(flat))
	combinedPath := filepath.Join(dir, mod+"_pyext.c")
	if err := os.WriteFile(combinedPath, []byte(combined), 0644); err != nil {
		return "", err
	}
	if hdrSrc != "" {
		if err := os.WriteFile(filepath.Join(dir, mod+".h"), []byte(hdrSrc), 0644); err != nil {
			return "", err
		}
	}

	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, err = exec.LookPath("cc")
		if err != nil {
			return "", fmt.Errorf("vanta --python: neither `clang` nor `cc` found in PATH")
		}
	}
	args := append([]string{}, cfg.cflags...)
	if debug {
		args = append(args, "-g", "-O0")
	} else {
		args = append(args, "-O3")
	}
	args = append(args, "-std=c11", "-fwrapv", "-ffp-contract=off", "-DNDEBUG", "-shared", "-fPIC", "-pthread")
	args = append(args, ffiCFlags...)
	if runtime.GOOS == "darwin" {
		// Extension symbols (PyArg_ParseTuple etc.) resolve from the host
		// Python process at import time.
		args = append(args, "-undefined", "dynamic_lookup")
	}
	args = append(args, combinedPath, "-o", absOut(outPath))
	args = append(args, cfg.ldflags...)
	args = append(args, ffiLDFlags...)
	args = append(args, "-lm")
	if outb, cerr := exec.Command(cc, args...).CombinedOutput(); cerr != nil {
		return "", fmt.Errorf("C compilation of Python extension failed (combined source kept at %s):\n%s", combinedPath, string(outb))
	}
	return outPath, nil
}

// pyPolyVariant finds a unique inferred variant fn_<name>__pN in the
// generated C whose signature matches the recorded C types exactly.
func pyPolyVariant(cSrc string, s *pyExportSig) (string, bool) {
	re := regexp.MustCompile(`fn_` + regexp.QuoteMeta(s.Name) + `__p[0-9]+\(`)
	distinct := map[string]bool{}
	for _, m := range re.FindAllString(cSrc, -1) {
		distinct[strings.TrimSuffix(m, "(")] = true
	}
	if len(distinct) != 1 {
		return "", false
	}
	var variant string
	for v := range distinct {
		variant = v
	}
	idx := strings.Index(cSrc, variant+"(")
	start := strings.LastIndex(cSrc[:idx], "static ")
	if start < 0 {
		return "", false
	}
	ret := strings.TrimSpace(cSrc[start+len("static ") : idx])
	ret = strings.TrimSpace(strings.TrimPrefix(ret, "inline"))
	norm := func(x string) string { return strings.ReplaceAll(x, " ", "") }
	if norm(ret) != norm(s.CRet) {
		return "", false
	}
	open := idx + len(variant)
	depth := 0
	closeIdx := -1
	for i := open; i < len(cSrc); i++ {
		if cSrc[i] == '(' {
			depth++
		} else if cSrc[i] == ')' {
			depth--
			if depth == 0 {
				closeIdx = i
				break
			}
		}
	}
	if closeIdx < 0 {
		return "", false
	}
	paramsStr := strings.TrimSpace(cSrc[open+1 : closeIdx])
	var protoParams []string
	if paramsStr != "" && paramsStr != "void" {
		for _, p := range strings.Split(paramsStr, ",") {
			p = strings.TrimSpace(p)
			if fields := strings.Fields(p); len(fields) >= 2 {
				p = strings.Join(fields[:len(fields)-1], " ")
			}
			protoParams = append(protoParams, norm(p))
		}
	}
	if len(protoParams) != len(s.CParams) {
		return "", false
	}
	for i := range protoParams {
		if protoParams[i] != norm(s.CParams[i]) {
			return "", false
		}
	}
	return variant, true
}

// pyContainsFn reports whether t mentions a function type anywhere.
func pyContainsFn(t *VType, structs map[string]*structInfo, enums map[string]*enumInfo, seen map[string]bool) bool {
	if t == nil {
		return false
	}
	key := t.String()
	if seen[key] {
		return false
	}
	seen[key] = true
	switch t.Kind {
	case "fn":
		return true
	case "list", "fixedarray", "option":
		return pyContainsFn(t.Elem, structs, enums, seen)
	case "tuple":
		for _, e := range t.Params {
			if pyContainsFn(e, structs, enums, seen) {
				return true
			}
		}
	case "result":
		return pyContainsFn(t.Elem, structs, enums, seen) || pyContainsFn(t.Val, structs, enums, seen)
	case "map":
		return pyContainsFn(t.Key, structs, enums, seen) || pyContainsFn(t.Val, structs, enums, seen)
	case "struct":
		if info := structs[t.Name]; info != nil {
			for _, fname := range info.FieldOrder {
				if pyContainsFn(info.Fields[fname], structs, enums, seen) {
					return true
				}
			}
		}
	case "enum":
		if info := enums[t.Name]; info != nil {
			for _, vname := range info.VariantOrder {
				for _, e := range info.Variants[vname] {
					if pyContainsFn(e, structs, enums, seen) {
						return true
					}
				}
			}
		}
	}
	return false
}

// pyFnPlacementOK reports whether fn types in an input type t are only in
// positions the wrapper can materialise: a callback's own parameters
// cannot be function types (Vanta would have to hand Python callables
// for them during the callback), while its return type may be.
func pyFnPlacementOK(t *VType, structs map[string]*structInfo, enums map[string]*enumInfo, seen map[string]bool) bool {
	if t == nil {
		return true
	}
	key := t.String()
	if seen[key] {
		return true
	}
	seen[key] = true
	switch t.Kind {
	case "fn":
		for _, p := range t.Params {
			if pyContainsFn(p, structs, enums, map[string]bool{}) {
				return false
			}
			if !pyFnPlacementOK(p, structs, enums, seen) {
				return false
			}
		}
		return pyFnPlacementOK(t.Ret, structs, enums, seen)
	case "list", "fixedarray", "option":
		return pyFnPlacementOK(t.Elem, structs, enums, seen)
	case "tuple":
		for _, e := range t.Params {
			if !pyFnPlacementOK(e, structs, enums, seen) {
				return false
			}
		}
	case "result":
		return pyFnPlacementOK(t.Elem, structs, enums, seen) && pyFnPlacementOK(t.Val, structs, enums, seen)
	case "map":
		return pyFnPlacementOK(t.Key, structs, enums, seen) && pyFnPlacementOK(t.Val, structs, enums, seen)
	case "struct":
		if info := structs[t.Name]; info != nil {
			for _, fname := range info.FieldOrder {
				if !pyFnPlacementOK(info.Fields[fname], structs, enums, seen) {
					return false
				}
			}
		}
	case "enum":
		if info := enums[t.Name]; info != nil {
			for _, vname := range info.VariantOrder {
				for _, e := range info.Variants[vname] {
					if !pyFnPlacementOK(e, structs, enums, seen) {
						return false
					}
				}
			}
		}
	}
	return true
}

// pyValidateSigs rejects exported signatures whose types cannot cross the
// Python boundary, naming the offending function and parameter.
func pyValidateSigs(sigs []pyExportSig, structs map[string]*structInfo, enums map[string]*enumInfo) error {
	if len(sigs) == 0 {
		return fmt.Errorf("pyext: no exported functions found: declare top-level `fn name(...) -> T` functions with supported types (see docs/python-interop.md)")
	}
	unsupported := func(fn, where string, t *VType) error {
		hint := ""
		if t != nil && t.Kind == "any" {
			hint = "; annotate the parameter explicitly (exported functions need known types)"
		}
		return fmt.Errorf("pyext: function %q %s has unsupported type %s across the Python boundary%s\nsupported types: int, float, bool, string, void (return only), list<T>, array<i64|f64|u8>, [T; N], T?, tuples, Result<T, E>, map<K, V>, bigint, decimal, structs and enums with supported fields, recursively; see docs/python-interop.md",
			fn, where, t.String(), hint)
	}
	for _, s := range sigs {
		if s.Generic {
			return fmt.Errorf("pyext: function %q is generic and cannot be exported directly; add a concrete annotated wrapper function that calls it (see docs/python-interop.md)", s.Name)
		}
		if pyContainsFn(s.Ret, structs, enums, map[string]bool{}) {
			return fmt.Errorf("pyext: function %q return type %s contains a function type: callbacks can be passed as inputs but Vanta function values cannot be returned to Python", s.Name, s.Ret.String())
		}
		if !cabiSupportedType(s.Ret, structs, enums, map[string]bool{}, map[string]bool{}) {
			return unsupported(s.Name, "return", s.Ret)
		}
		for i, p := range s.Params {
			if !pyFnPlacementOK(p, structs, enums, map[string]bool{}) {
				where := fmt.Sprintf("parameter %d (%s)", i+1, s.ParamNames[i])
				return fmt.Errorf("pyext: function %q %s has unsupported type %s across the Python boundary: a callback's own parameters cannot be function types (they would have to be materialised as Python callables during the callback)", s.Name, where, p.String())
			}
			if !cabiSupportedType(p, structs, enums, map[string]bool{}, map[string]bool{}) {
				where := fmt.Sprintf("parameter %d (%s)", i+1, s.ParamNames[i])
				return unsupported(s.Name, where, p)
			}
		}
	}
	return nil
}

type pyConfig struct {
	cflags    []string
	ldflags   []string
	extSuffix string
}

// pyFindPython locates python3 and asks python3-config for build flags,
// falling back to sysconfig when python3-config is unavailable.
func pyFindPython() (string, pyConfig, error) {
	py, err := exec.LookPath("python3")
	if err != nil {
		return "", pyConfig{}, fmt.Errorf("`python3` not found in PATH (required for Python extension builds; install Python 3 and python3-config)")
	}
	cfgBin, _ := exec.LookPath("python3-config")
	if cfgBin == "" {
		cfgBin, _ = exec.LookPath("python-config")
	}
	if cfgBin != "" {
		run := func(flag string) []string {
			out, rerr := exec.Command(cfgBin, flag).Output()
			if rerr != nil {
				return nil
			}
			return strings.Fields(string(out))
		}
		cflags := run("--cflags")
		ldflags := run("--ldflags")
		var filtered []string
		for _, f := range ldflags {
			// Extensions resolve libpython symbols from the host process;
			// linking -lpython would hard-require a matching shared lib.
			if strings.HasPrefix(f, "-lpython") {
				continue
			}
			filtered = append(filtered, f)
		}
		ext := run("--extension-suffix")
		if len(cflags) > 0 && len(ext) > 0 {
			return py, pyConfig{cflags: cflags, ldflags: filtered, extSuffix: ext[0]}, nil
		}
	}
	// Fallback: ask sysconfig for the include dir and extension suffix.
	cfg := pyConfig{extSuffix: ".so"}
	if runtime.GOOS == "windows" {
		cfg.extSuffix = ".pyd"
	}
	out, rerr := exec.Command(py, "-c", "import sysconfig; print(sysconfig.get_paths()['include']); print(sysconfig.get_config_var('EXT_SUFFIX') or '')").Output()
	if rerr == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) >= 1 && strings.TrimSpace(lines[0]) != "" {
			cfg.cflags = []string{"-I" + strings.TrimSpace(lines[0])}
		}
		if len(lines) >= 2 && strings.TrimSpace(lines[1]) != "" {
			cfg.extSuffix = strings.TrimSpace(lines[1])
		}
	}
	if len(cfg.cflags) == 0 {
		return "", pyConfig{}, fmt.Errorf("could not determine Python include flags (python3-config missing and sysconfig fallback failed)")
	}
	return py, cfg, nil
}

// pyModuleAndOut resolves the module name and output path from -o/file plus
// the interpreter's extension suffix.
func pyModuleAndOut(file, out, extSuffix string) (mod, dir, outPath string, err error) {
	dir = "."
	base := ""
	if out != "" {
		dir = filepath.Dir(out)
		base = filepath.Base(out)
	} else {
		base = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	s := base
	for {
		trimmed := s
		for _, suf := range []string{".so", ".pyd", ".dylib", ".a"} {
			trimmed = strings.TrimSuffix(trimmed, suf)
		}
		if trimmed == s {
			break
		}
		s = trimmed
	}
	for _, marker := range []string{".cpython-", ".abi3"} {
		if i := strings.Index(s, marker); i >= 0 {
			s = s[:i]
		}
	}
	valid := len(s) > 0
	for i, r := range s {
		ok := r == '_' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || (i > 0 && '0' <= r && r <= '9')
		if !ok {
			valid = false
			break
		}
	}
	if !valid {
		return "", "", "", fmt.Errorf("pyext: module name %q is not a valid Python identifier (use -o <module> with letters, digits and '_', not starting with a digit)", s)
	}
	return s, dir, filepath.Join(dir, s+extSuffix), nil
}

// pyGrowRiskParams conservatively detects, per top-level function,
// which parameters the Vanta side may grow (push/append, directly or
// through aliases, struct fields, index expressions, loop variables, or
// arguments passed to functions/methods that grow their parameters).
// A grow-risk parameter's buffers are always copied by the wrapper
// instead of borrowed zero-copy, so a Vanta push can never realloc
// caller-owned memory. The analysis is order-insensitive for aliases
// (false positives only forces copies) and does not track values stored
// into containers and retrieved later, or growth inside closures.
func pyGrowRiskParams(prog []Stmt) map[string][]bool {
	type unit struct {
		decl *FnDecl
		grow []bool
	}
	units := map[string]*unit{}
	byName := map[string]*unit{}
	methods := map[string][]*unit{}
	add := func(key string, d *FnDecl) *unit {
		u := &unit{decl: d, grow: make([]bool, len(d.Params))}
		units[key] = u
		return u
	}
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			u := add("fn:"+d.Name, d)
			if byName[d.Name] == nil {
				byName[d.Name] = u
			}
		case *ImplDecl:
			for _, m := range d.Methods {
				u := add("m:"+d.TypeName+"."+m.Name, m)
				methods[m.Name] = append(methods[m.Name], u)
			}
		}
	}
	scan := func(u *unit) {
		alias := map[string]int{}
		for i, p := range u.decl.Params {
			alias[p.Name] = i
		}
		var rootParam func(e Expr) (int, bool)
		rootParam = func(e Expr) (int, bool) {
			switch ex := e.(type) {
			case *VarExpr:
				idx, ok := alias[ex.Name]
				return idx, ok
			case *FieldExpr:
				return rootParam(ex.Obj)
			case *IndexExpr:
				return rootParam(ex.Obj)
			case *UnaryExpr:
				return rootParam(ex.Expr)
			}
			return 0, false
		}
		mark := func(e Expr) {
			if idx, ok := rootParam(e); ok && idx < len(u.grow) {
				u.grow[idx] = true
			}
		}
		markArgs := func(callee *unit, args []Expr, off int) {
			for j, a := range args {
				if j+off < len(callee.grow) && callee.grow[j+off] {
					mark(a)
				}
			}
		}
		walkFnBody(u.decl.Body, func(st Stmt) {
			switch d := st.(type) {
			case *LetStmt:
				if idx, ok := rootParam(d.Value); ok {
					alias[d.Name] = idx
				}
			case *LetTupleStmt:
				if idx, ok := rootParam(d.Value); ok {
					for _, n := range d.Names {
						alias[n] = idx
					}
				}
			case *ForStmt:
				if idx, ok := rootParam(d.Iter); ok {
					alias[d.Var] = idx
				}
			}
		}, func(e Expr) {
			switch ex := e.(type) {
			case *AssignExpr:
				if idx, ok := rootParam(ex.Value); ok {
					if v, ok := ex.Target.(*VarExpr); ok {
						alias[v.Name] = idx
					}
				}
			case *CallExpr:
				switch fn := ex.Fn.(type) {
				case *FieldExpr:
					if fn.Name == "push" || fn.Name == "append" {
						mark(fn.Obj)
						return
					}
					if us, ok := methods[fn.Name]; ok {
						if idx, ok2 := rootParam(fn.Obj); ok2 {
							for _, mu := range us {
								if len(mu.grow) > 0 && mu.grow[0] {
									u.grow[idx] = true
								}
							}
						}
						for _, mu := range us {
							markArgs(mu, ex.Args, 1)
						}
						return
					}
					if callee, ok := byName[fn.Name]; ok {
						markArgs(callee, ex.Args, 0)
					}
				case *VarExpr:
					if callee, ok := byName[fn.Name]; ok {
						markArgs(callee, ex.Args, 0)
					}
				}
			}
		})
	}
	for iter := 0; iter < len(units)+2; iter++ {
		changed := false
		for _, u := range units {
			before := append([]bool(nil), u.grow...)
			scan(u)
			for i := range before {
				if before[i] != u.grow[i] {
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}
	out := map[string][]bool{}
	for name, u := range byName {
		out[name] = u.grow
	}
	return out
}

// ---- generated wrapper ----

// pyCType is the fallback C type for a supported Vanta type when the code
// generator did not record one (must mirror optCodegen.cType for the
// subset whose names are deterministic). Compound generated typedefs
// (VOpt_N, VTup_N, VVec_TN, VMap_N, ...) come from pyGen.cType instead.
func pyCType(t *VType) string {
	switch t.Kind {
	case "int":
		return "int64_t"
	case "float":
		return "double"
	case "bool":
		return "bool"
	case "string":
		return "VStr"
	case "void":
		return "void"
	case "list", "fixedarray":
		if t.Elem == nil {
			return "VVec_i64"
		}
		switch t.Elem.Kind {
		case "float":
			return "VVec_f64"
		case "bool":
			return "VVec_bool"
		case "string":
			return "VVec_str"
		default:
			return "VVec_i64"
		}
	case "array":
		switch t.Name {
		case "f64":
			return "VVec_f64"
		case "u8":
			return "VVec_u8"
		default:
			return "VVec_i64"
		}
	case "struct":
		return "S_" + t.Name
	case "enum":
		return "E_" + t.Name
	}
	return "int64_t"
}

// pyDocType renders the Python-side type used in docstrings.
func pyDocType(t *VType) string {
	switch t.Kind {
	case "int":
		return "int"
	case "float":
		return "float"
	case "bool":
		return "bool"
	case "string":
		return "str"
	case "void":
		return "None"
	case "list":
		return "list[" + pyDocType(t.Elem) + "]"
	case "array":
		switch t.Name {
		case "f64":
			return "array.array('d') / float64 buffer"
		case "u8":
			return "array.array('B') / uint8 buffer"
		default:
			return "array.array('q') / int64 buffer"
		}
	case "fn":
		return "callable"
	case "bigint":
		return "int"
	case "decimal":
		return "decimal.Decimal"
	case "struct":
		return "dict (struct " + t.Name + ")"
	case "fixedarray":
		return "list[" + pyDocType(t.Elem) + "] (length " + strconv.Itoa(t.Len) + ")"
	case "option":
		return pyDocType(t.Elem) + " | None"
	case "tuple":
		parts := make([]string, len(t.Params))
		for i, e := range t.Params {
			parts[i] = pyDocType(e)
		}
		return "tuple[" + strings.Join(parts, ", ") + "]"
	case "result":
		return pyDocType(t.Elem) + " (Result: Err raises RuntimeError)"
	case "map":
		return "dict[" + pyDocType(t.Key) + ", " + pyDocType(t.Val) + "]"
	case "enum":
		return "str | tuple (enum " + t.Name + ")"
	}
	return t.String()
}

// pyGen collects every compound type reachable from exported signatures
// (through struct fields and enum payloads) and generates one pair of
// conversion helpers per distinct compound type. Trivial vectors of
// scalars/strings reuse the shared helpers in pyHelpersC; everything
// else (option/tuple/result/map/enum, vectors of structs or of vectors)
// gets a generated helper named vpy_<suffix>_from_py/_to_py.
type pyGen struct {
	ctypes      map[string]string
	structs     map[string]*structInfo
	enums       map[string]*enumInfo
	helpers     map[string]string // VType.String() -> helper suffix
	order       []*VType          // compound types needing helpers, post-order
	structOrder []string
	enumOrder   []string
	seenTypes   map[string]bool
	counters    map[string]int
	needBig     bool
	needDec     bool
}

func newPyGen(structs map[string]*structInfo, enums map[string]*enumInfo, ctypes map[string]string) *pyGen {
	return &pyGen{
		ctypes:    ctypes,
		structs:   structs,
		enums:     enums,
		helpers:   map[string]string{},
		seenTypes: map[string]bool{},
		counters:  map[string]int{},
	}
}

// cType resolves the C type name for t, preferring the code generator's
// recorded name (for generated compound typedefs) over the fallback.
func (g *pyGen) cType(t *VType) string {
	if c, ok := g.ctypes[t.String()]; ok {
		return c
	}
	return pyCType(t)
}

func pyTrivialElem(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "int", "float", "bool", "string":
		return true
	}
	return false
}

func (g *pyGen) needHelper(t *VType) {
	key := t.String()
	if _, ok := g.helpers[key]; ok {
		return
	}
	prefix := ""
	switch t.Kind {
	case "fn":
		prefix = "fn"
	case "option":
		prefix = "opt"
	case "tuple":
		prefix = "tup"
	case "result":
		prefix = "res"
	case "map":
		prefix = "map"
	case "enum":
		g.helpers[key] = "enum_" + t.Name
		g.order = append(g.order, t)
		return
	default: // list, fixedarray
		prefix = "vec"
	}
	g.counters[prefix]++
	g.helpers[key] = prefix + strconv.Itoa(g.counters[prefix])
	g.order = append(g.order, t)
}

func (g *pyGen) collect(t *VType) {
	if t == nil {
		return
	}
	key := t.String()
	if g.seenTypes[key] {
		return
	}
	g.seenTypes[key] = true
	switch t.Kind {
	case "struct":
		info := g.structs[t.Name]
		if info == nil {
			return
		}
		for _, fname := range info.FieldOrder {
			g.collect(info.Fields[fname])
		}
		g.structOrder = append(g.structOrder, t.Name)
	case "enum":
		info := g.enums[t.Name]
		if info == nil {
			return
		}
		for _, vname := range info.VariantOrder {
			for _, e := range info.Variants[vname] {
				g.collect(e)
			}
		}
		g.enumOrder = append(g.enumOrder, t.Name)
		g.needHelper(t)
	case "bigint":
		g.needBig = true
	case "decimal":
		g.needDec = true
	case "fn":
		g.collect(t.Ret)
		for _, e := range t.Params {
			g.collect(e)
		}
		g.needHelper(t)
	case "list", "fixedarray":
		if pyTrivialElem(t.Elem) {
			return
		}
		g.collect(t.Elem)
		g.needHelper(t)
	case "option":
		g.collect(t.Elem)
		g.needHelper(t)
	case "tuple":
		for _, e := range t.Params {
			g.collect(e)
		}
		g.needHelper(t)
	case "result":
		g.collect(t.Elem)
		g.collect(t.Val)
		g.needHelper(t)
	case "map":
		g.collect(t.Key)
		g.collect(t.Val)
		g.needHelper(t)
	}
}

func (g *pyGen) collectSigs(sigs []pyExportSig) {
	for _, s := range sigs {
		g.collect(s.Ret)
		for _, p := range s.Params {
			g.collect(p)
		}
	}
}

func cStrLit(s string) string { return strconv.Quote(s) }

// emitToC emits a conversion from a Python object expression to the C
// variable target (address taken), jumping to `fail` on error (Python
// exception already set). ctxExpr is the VPyCtx* expression (&vpy_ctx in
// wrappers, vpy_ctx in struct helpers where it is already a pointer).
// what is a Go string used as the literal error context.
func (g *pyGen) emitToC(b *strings.Builder, target string, t *VType, pyExpr, what, fail, ctxExpr string) {
	g.emitToCw(b, target, t, pyExpr, cStrLit(what), fail, ctxExpr)
}

// emitToCw is emitToC with the error context as a raw C expression
// (used inside compound helpers to propagate the caller's vpy_what).
func (g *pyGen) emitToCw(b *strings.Builder, target string, t *VType, pyExpr, whatExpr, fail, ctxExpr string) {
	helper := func(name string) string {
		return fmt.Sprintf("vpy_%s_from_py(%s, &%s, %s, %s)", name, pyExpr, target, ctxExpr, whatExpr)
	}
	call := ""
	switch t.Kind {
	case "float":
		call = fmt.Sprintf("vpy_f64scalar_from_py(%s, &%s, %s)", pyExpr, target, whatExpr)
	case "bool":
		call = fmt.Sprintf("vpy_bool_from_py(%s, &%s, %s)", pyExpr, target, whatExpr)
	case "string":
		call = helper("vstr")
	case "list":
		if pyTrivialElem(t.Elem) {
			switch t.Elem.Kind {
			case "float":
				call = helper("f64")
			case "bool":
				call = helper("boolvec")
			case "string":
				call = helper("strvec")
			default:
				call = helper("i64")
			}
		} else {
			call = helper(g.helpers[t.String()])
		}
	case "fixedarray":
		lt := &VType{Kind: "list", Elem: t.Elem}
		g.emitToCw(b, target, lt, pyExpr, whatExpr, fail, ctxExpr)
		fmt.Fprintf(b, "    if ((%s).len != %d) { PyErr_Format(PyExc_TypeError, \"%%s: expected length %d (got %%lld)\", %s, (long long)(%s).len); %s }\n", target, t.Len, t.Len, whatExpr, target, fail)
		return
	case "array":
		switch t.Name {
		case "u8":
			call = helper("u8")
		case "f64":
			call = helper("f64")
		default:
			call = helper("i64")
		}
	case "bigint":
		call = helper("bigint")
	case "decimal":
		call = helper("decimal")
	case "struct":
		call = fmt.Sprintf("vpy_to_S_%s(%s, &%s, %s, %s)", t.Name, pyExpr, target, ctxExpr, whatExpr)
	case "option", "tuple", "result", "map", "enum", "fn":
		call = helper(g.helpers[t.String()])
	default: // int
		call = fmt.Sprintf("vpy_i64scalar_from_py(%s, &%s, %s)", pyExpr, target, whatExpr)
	}
	fmt.Fprintf(b, "    if (%s < 0) { %s }\n", call, fail)
}

// fromCExpr renders a C expression producing a new-reference PyObject*
// from a C value expression of type t.
func (g *pyGen) fromCExpr(t *VType, cExpr string) string {
	switch t.Kind {
	case "int":
		return fmt.Sprintf("PyLong_FromLongLong(%s)", cExpr)
	case "float":
		return fmt.Sprintf("PyFloat_FromDouble(%s)", cExpr)
	case "bool":
		return fmt.Sprintf("PyBool_FromLong(%s)", cExpr)
	case "string":
		return fmt.Sprintf("vpy_unicode_from_vstr(%s)", cExpr)
	case "list", "fixedarray":
		if pyTrivialElem(t.Elem) {
			switch t.Elem.Kind {
			case "float":
				return fmt.Sprintf("vpy_list_f64(%s)", cExpr)
			case "bool":
				return fmt.Sprintf("vpy_list_bool(%s)", cExpr)
			case "string":
				return fmt.Sprintf("vpy_list_str(%s)", cExpr)
			default:
				return fmt.Sprintf("vpy_list_i64(%s)", cExpr)
			}
		}
		return fmt.Sprintf("vpy_%s_to_py(%s)", g.helpers[t.String()], cExpr)
	case "array":
		switch t.Name {
		case "f64":
			return fmt.Sprintf("vpy_array_f64(%s)", cExpr)
		case "u8":
			return fmt.Sprintf("vpy_array_u8(%s)", cExpr)
		default:
			return fmt.Sprintf("vpy_array_i64(%s)", cExpr)
		}
	case "bigint":
		return fmt.Sprintf("vpy_bigint_to_py(%s)", cExpr)
	case "decimal":
		return fmt.Sprintf("vpy_decimal_to_py(%s)", cExpr)
	case "struct":
		return fmt.Sprintf("vpy_from_S_%s(%s)", t.Name, cExpr)
	case "option", "tuple", "result", "map", "enum", "fn":
		return fmt.Sprintf("vpy_%s_to_py(%s)", g.helpers[t.String()], cExpr)
	}
	return "Py_None"
}

// genForwardDecls declares every generated conversion helper before any
// definition, breaking the mutual recursion between struct helpers and
// compound helpers (a struct may hold a list of itself-shaped values
// through containers, and vice versa).
func (g *pyGen) genForwardDecls(b *strings.Builder) {
	for _, name := range g.structOrder {
		fmt.Fprintf(b, "static int vpy_to_S_%s(PyObject*, S_%s*, VPyCtx*, const char*);\n", name, name)
		fmt.Fprintf(b, "static PyObject* vpy_from_S_%s(S_%s);\n", name, name)
	}
	for _, t := range g.order {
		suf := g.helpers[t.String()]
		ct := g.cType(t)
		fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject*, %s*, VPyCtx*, const char*);\n", suf, ct)
		fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s);\n", suf, ct)
	}
	b.WriteString("\n")
}

// genCompoundHelpers emits the per-compound-type conversion helpers.
func (g *pyGen) genCompoundHelpers(b *strings.Builder) {
	for _, t := range g.order {
		suf := g.helpers[t.String()]
		ct := g.cType(t)
		switch t.Kind {
		case "list", "fixedarray":
			ec := g.cType(t.Elem)
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			b.WriteString("    PyObject* vpy_seq = PySequence_Fast(vpy_obj, \"\");\n")
			b.WriteString("    if (!vpy_seq) { PyErr_Clear(); PyErr_Format(PyExc_TypeError, \"%s: expected a sequence\", vpy_what); return -1; }\n")
			b.WriteString("    Py_ssize_t vpy_n = PySequence_Fast_GET_SIZE(vpy_seq);\n")
			fmt.Fprintf(b, "    %s* vpy_data = NULL;\n", ec)
			b.WriteString("    if (vpy_n > 0) {\n")
			fmt.Fprintf(b, "        vpy_data = (%s*)malloc((size_t)vpy_n * sizeof(%s));\n", ec, ec)
			b.WriteString("        if (!vpy_data) { Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }\n")
			b.WriteString("        if (vpy_track(vpy_ctx, vpy_data) < 0) { free(vpy_data); Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }\n")
			b.WriteString("        for (Py_ssize_t vpy_i = 0; vpy_i < vpy_n; vpy_i++) {\n")
			fmt.Fprintf(b, "            %s vpy_e; memset(&vpy_e, 0, sizeof(vpy_e));\n", ec)
			g.emitToCw(b, "vpy_e", t.Elem, "PySequence_Fast_GET_ITEM(vpy_seq, vpy_i)", "vpy_what", "{ Py_DECREF(vpy_seq); return -1; }", "vpy_ctx")
			b.WriteString("            vpy_data[vpy_i] = vpy_e;\n        }\n    }\n")
			b.WriteString("    Py_DECREF(vpy_seq);\n    vpy_out->data = vpy_data; vpy_out->len = (int64_t)vpy_n; vpy_out->cap = (int64_t)vpy_n;\n    return 0;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n", suf, ct)
			b.WriteString("    PyObject* vpy_l = PyList_New(vpy_v.len); if (!vpy_l) return NULL;\n")
			b.WriteString("    for (int64_t vpy_i = 0; vpy_i < vpy_v.len; vpy_i++) {\n")
			fmt.Fprintf(b, "        PyObject* vpy_o = %s; if (!vpy_o) { Py_DECREF(vpy_l); return NULL; }\n", g.fromCExpr(t.Elem, "vpy_v.data[vpy_i]"))
			b.WriteString("        PyList_SET_ITEM(vpy_l, vpy_i, vpy_o);\n    }\n    return vpy_l;\n}\n\n")
		case "option":
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			fmt.Fprintf(b, "    *vpy_out = (%s){0};\n    if (vpy_obj == Py_None) return 0;\n", ct)
			g.emitToCw(b, "vpy_out->val", t.Elem, "vpy_obj", "vpy_what", "return -1;", "vpy_ctx")
			b.WriteString("    vpy_out->some = true;\n    return 0;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n", suf, ct)
			b.WriteString("    if (!vpy_v.some) { Py_INCREF(Py_None); return Py_None; }\n")
			fmt.Fprintf(b, "    return %s;\n}\n\n", g.fromCExpr(t.Elem, "vpy_v.val"))
		case "tuple":
			n := len(t.Params)
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			b.WriteString("    PyObject* vpy_seq = PySequence_Fast(vpy_obj, \"\");\n")
			b.WriteString("    if (!vpy_seq) { PyErr_Clear(); PyErr_Format(PyExc_TypeError, \"%s: expected a tuple/list of length " + strconv.Itoa(n) + "\", vpy_what); return -1; }\n")
			fmt.Fprintf(b, "    if (PySequence_Fast_GET_SIZE(vpy_seq) != %d) { Py_DECREF(vpy_seq); PyErr_Format(PyExc_TypeError, \"%%s: expected length %d (got %%zd)\", vpy_what, PySequence_Fast_GET_SIZE(vpy_seq)); return -1; }\n", n, n)
			fmt.Fprintf(b, "    *vpy_out = (%s){0};\n", ct)
			for i, e := range t.Params {
				g.emitToCw(b, fmt.Sprintf("vpy_out->f%d", i), e, fmt.Sprintf("PySequence_Fast_GET_ITEM(vpy_seq, %d)", i), "vpy_what", "{ Py_DECREF(vpy_seq); return -1; }", "vpy_ctx")
			}
			b.WriteString("    Py_DECREF(vpy_seq);\n    return 0;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n", suf, ct)
			fmt.Fprintf(b, "    PyObject* vpy_t = PyTuple_New(%d); if (!vpy_t) return NULL;\n    PyObject* vpy_o;\n", n)
			for i, e := range t.Params {
				fmt.Fprintf(b, "    vpy_o = %s; if (!vpy_o) { Py_DECREF(vpy_t); return NULL; } PyTuple_SET_ITEM(vpy_t, %d, vpy_o);\n", g.fromCExpr(e, fmt.Sprintf("vpy_v.f%d", i)), i)
			}
			b.WriteString("    return vpy_t;\n}\n\n")
		case "result":
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			fmt.Fprintf(b, "    *vpy_out = (%s){0};\n", ct)
			g.emitToCw(b, "vpy_out->ok_val", t.Elem, "vpy_obj", "vpy_what", "return -1;", "vpy_ctx")
			b.WriteString("    vpy_out->ok = true;\n    return 0;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n", suf, ct)
			fmt.Fprintf(b, "    if (vpy_v.ok) return %s;\n", g.fromCExpr(t.Elem, "vpy_v.ok_val"))
			fmt.Fprintf(b, "    PyObject* vpy_eo = %s; if (!vpy_eo) return NULL;\n", g.fromCExpr(t.Val, "vpy_v.err_val"))
			b.WriteString("    PyObject* vpy_so = PyObject_Str(vpy_eo); Py_DECREF(vpy_eo);\n")
			b.WriteString("    if (!vpy_so) return NULL;\n    const char* vpy_s = PyUnicode_AsUTF8(vpy_so);\n")
			b.WriteString("    if (!vpy_s) { Py_DECREF(vpy_so); return NULL; }\n")
			b.WriteString("    PyErr_SetString(PyExc_RuntimeError, vpy_s);\n    Py_DECREF(vpy_so);\n    return NULL;\n}\n\n")
		case "map":
			kc := g.cType(t.Key)
			vc := g.cType(t.Val)
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			b.WriteString("    if (!PyDict_Check(vpy_obj)) { PyErr_Format(PyExc_TypeError, \"%s: expected dict\", vpy_what); return -1; }\n")
			fmt.Fprintf(b, "    *vpy_out = %s_new();\n", ct)
			b.WriteString("    PyObject *vpy_k, *vpy_vo; Py_ssize_t vpy_pos = 0;\n")
			b.WriteString("    while (PyDict_Next(vpy_obj, &vpy_pos, &vpy_k, &vpy_vo)) {\n")
			fmt.Fprintf(b, "        %s vpy_key; memset(&vpy_key, 0, sizeof(vpy_key));\n", kc)
			fmt.Fprintf(b, "        %s vpy_val; memset(&vpy_val, 0, sizeof(vpy_val));\n", vc)
			g.emitToCw(b, "vpy_key", t.Key, "vpy_k", "vpy_what", "return -1;", "vpy_ctx")
			g.emitToCw(b, "vpy_val", t.Val, "vpy_vo", "vpy_what", "return -1;", "vpy_ctx")
			fmt.Fprintf(b, "        %s_set(vpy_out, vpy_key, vpy_val);\n", ct)
			b.WriteString("    }\n    return 0;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n", suf, ct)
			b.WriteString("    PyObject* vpy_d = PyDict_New(); if (!vpy_d) return NULL;\n")
			b.WriteString("    for (int64_t vpy_i = 0; vpy_i < vpy_v.cap; vpy_i++) {\n")
			b.WriteString("        if (!vpy_v.states || vpy_v.states[vpy_i] != 1) continue;\n")
			fmt.Fprintf(b, "        PyObject* vpy_ko = %s; if (!vpy_ko) { Py_DECREF(vpy_d); return NULL; }\n", g.fromCExpr(t.Key, "vpy_v.keys[vpy_i]"))
			fmt.Fprintf(b, "        PyObject* vpy_vo = %s; if (!vpy_vo) { Py_DECREF(vpy_ko); Py_DECREF(vpy_d); return NULL; }\n", g.fromCExpr(t.Val, "vpy_v.vals[vpy_i]"))
			b.WriteString("        int vpy_rc = PyDict_SetItem(vpy_d, vpy_ko, vpy_vo);\n        Py_DECREF(vpy_ko); Py_DECREF(vpy_vo);\n")
			b.WriteString("        if (vpy_rc < 0) { Py_DECREF(vpy_d); return NULL; }\n    }\n    return vpy_d;\n}\n\n")
		case "fn":
			rc := g.cType(t.Ret)
			voidRet := t.Ret.Kind == "void"
			retOut := "return vpy_out;"
			if voidRet {
				retOut = "return;"
			}
			params := []string{"void* vpy_env"}
			for i, p := range t.Params {
				params = append(params, fmt.Sprintf("%s vpy_a%d", g.cType(p), i))
			}
			fmt.Fprintf(b, "static %s vpy_%s_tramp(%s) {\n", rc, suf, strings.Join(params, ", "))
			b.WriteString("    VPyCbState* vpy_st = (VPyCbState*)vpy_env;\n")
			if !voidRet {
				fmt.Fprintf(b, "    %s vpy_out; memset(&vpy_out, 0, sizeof(vpy_out));\n", rc)
			}
			b.WriteString("    PyGILState_STATE vpy_gil = PyGILState_Ensure();\n")
			fmt.Fprintf(b, "    PyObject* vpy_args = PyTuple_New(%d);\n", len(t.Params))
			fmt.Fprintf(b, "    if (!vpy_args) { PyErr_Fetch(&vpy_st->vpy_et, &vpy_st->vpy_ev, &vpy_st->vpy_etb); PyGILState_Release(vpy_gil); %s }\n", retOut)
			for i, p := range t.Params {
				fmt.Fprintf(b, "    PyObject* vpy_o = %s; if (!vpy_o) { Py_DECREF(vpy_args); PyErr_Fetch(&vpy_st->vpy_et, &vpy_st->vpy_ev, &vpy_st->vpy_etb); PyGILState_Release(vpy_gil); %s }\n", g.fromCExpr(p, fmt.Sprintf("vpy_a%d", i)), retOut)
				fmt.Fprintf(b, "    PyTuple_SET_ITEM(vpy_args, %d, vpy_o);\n", i)
			}
			b.WriteString("    PyObject* vpy_res = PyObject_CallObject(vpy_st->vpy_callable, vpy_args);\n    Py_DECREF(vpy_args);\n")
			fmt.Fprintf(b, "    if (!vpy_res) { PyErr_Fetch(&vpy_st->vpy_et, &vpy_st->vpy_ev, &vpy_st->vpy_etb); PyGILState_Release(vpy_gil); %s }\n", retOut)
			if !voidRet {
				g.emitToCw(b, "vpy_out", t.Ret, "vpy_res", cStrLit("callback result"), "{ Py_DECREF(vpy_res); PyErr_Fetch(&vpy_st->vpy_et, &vpy_st->vpy_ev, &vpy_st->vpy_etb); PyGILState_Release(vpy_gil); return vpy_out; }", "vpy_st->vpy_ctx")
			}
			b.WriteString("    Py_DECREF(vpy_res);\n    PyGILState_Release(vpy_gil);\n")
			fmt.Fprintf(b, "    %s\n}\n\n", retOut)
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			b.WriteString("    if (!PyCallable_Check(vpy_obj)) { PyErr_Format(PyExc_TypeError, \"%s: expected a callable\", vpy_what); return -1; }\n")
			b.WriteString("    VPyCbState* vpy_st = (VPyCbState*)malloc(sizeof(VPyCbState));\n    if (!vpy_st) { PyErr_NoMemory(); return -1; }\n    memset(vpy_st, 0, sizeof(*vpy_st));\n    vpy_st->vpy_callable = vpy_obj; Py_INCREF(vpy_obj);\n    vpy_st->vpy_ctx = vpy_ctx;\n")
			b.WriteString("    if (vpy_track(vpy_ctx, vpy_st) < 0 || vpy_track_ref(vpy_ctx, vpy_obj) < 0 || vpy_track_cb(vpy_ctx, vpy_st) < 0) { PyErr_NoMemory(); return -1; }\n")
			fmt.Fprintf(b, "    vpy_out->fn = vpy_%s_tramp;\n    vpy_out->env = vpy_st;\n    return 0;\n}\n\n", suf)
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n    (void)vpy_v;\n    PyErr_SetString(PyExc_RuntimeError, \"Vanta function values cannot be returned to Python\");\n    return NULL;\n}\n\n", suf, ct)
		case "enum":
			info := g.enums[t.Name]
			fmt.Fprintf(b, "static int vpy_%s_from_py(PyObject* vpy_obj, %s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", suf, ct)
			b.WriteString("    const char* vpy_name = NULL; PyObject* vpy_seq = NULL; Py_ssize_t vpy_n = -1;\n")
			b.WriteString("    if (PyUnicode_Check(vpy_obj)) { vpy_name = PyUnicode_AsUTF8(vpy_obj); if (!vpy_name) return -1; }\n")
			b.WriteString("    else { vpy_seq = PySequence_Fast(vpy_obj, \"\"); if (!vpy_seq) { PyErr_Clear(); PyErr_Format(PyExc_TypeError, \"%s: expected an enum variant name or (name, payload...)\", vpy_what); return -1; } vpy_n = PySequence_Fast_GET_SIZE(vpy_seq); if (vpy_n < 1 || !PyUnicode_Check(PySequence_Fast_GET_ITEM(vpy_seq, 0))) { Py_DECREF(vpy_seq); PyErr_Format(PyExc_TypeError, \"%s: expected an enum variant name or (name, payload...)\", vpy_what); return -1; } vpy_name = PyUnicode_AsUTF8(PySequence_Fast_GET_ITEM(vpy_seq, 0)); if (!vpy_name) { Py_DECREF(vpy_seq); return -1; } }\n")
			for vi, vname := range info.VariantOrder {
				payloads := info.Variants[vname]
				fmt.Fprintf(b, "    if (strcmp(vpy_name, %s) == 0) {\n", cStrLit(vname))
				if len(payloads) == 0 {
					b.WriteString("        if (vpy_seq && vpy_n != 1) { Py_DECREF(vpy_seq); PyErr_Format(PyExc_TypeError, \"%s: variant '" + vname + "' takes no payload\", vpy_what); return -1; }\n")
				} else {
					fmt.Fprintf(b, "        if (!vpy_seq || vpy_n != %d) { if (vpy_seq) Py_DECREF(vpy_seq); PyErr_Format(PyExc_TypeError, \"%%s: variant '%s' expects %d payload(s)\", vpy_what); return -1; }\n", 1+len(payloads), vname, len(payloads))
				}
				fmt.Fprintf(b, "        *vpy_out = (%s){0}; vpy_out->tag = %d;\n", ct, vi)
				for fi, e := range payloads {
					g.emitToCw(b, fmt.Sprintf("vpy_out->u.v%d.f%d", vi, fi), e, fmt.Sprintf("PySequence_Fast_GET_ITEM(vpy_seq, %d)", fi+1), "vpy_what", "{ Py_DECREF(vpy_seq); return -1; }", "vpy_ctx")
				}
				b.WriteString("        if (vpy_seq) Py_DECREF(vpy_seq);\n        return 0;\n    }\n")
			}
			fmt.Fprintf(b, "    PyErr_Format(PyExc_TypeError, \"%%s: unknown variant '%%s' for enum %s\", vpy_what, vpy_name);\n", t.Name)
			b.WriteString("    if (vpy_seq) Py_DECREF(vpy_seq);\n    return -1;\n}\n\n")
			fmt.Fprintf(b, "static PyObject* vpy_%s_to_py(%s vpy_v) {\n    switch (vpy_v.tag) {\n", suf, ct)
			for vi, vname := range info.VariantOrder {
				payloads := info.Variants[vname]
				fmt.Fprintf(b, "    case %d: {\n", vi)
				if len(payloads) == 0 {
					fmt.Fprintf(b, "        return PyUnicode_FromString(%s);\n", cStrLit(vname))
				} else {
					fmt.Fprintf(b, "        PyObject* vpy_t = PyTuple_New(%d); if (!vpy_t) return NULL;\n", 1+len(payloads))
					fmt.Fprintf(b, "        PyObject* vpy_o = PyUnicode_FromString(%s); if (!vpy_o) { Py_DECREF(vpy_t); return NULL; } PyTuple_SET_ITEM(vpy_t, 0, vpy_o);\n", cStrLit(vname))
					for fi, e := range payloads {
						fmt.Fprintf(b, "        vpy_o = %s; if (!vpy_o) { Py_DECREF(vpy_t); return NULL; } PyTuple_SET_ITEM(vpy_t, %d, vpy_o);\n", g.fromCExpr(e, fmt.Sprintf("vpy_v.u.v%d.f%d", vi, fi)), fi+1)
					}
					b.WriteString("        return vpy_t;\n")
				}
				b.WriteString("    }\n")
			}
			fmt.Fprintf(b, "    }\n    PyErr_SetString(PyExc_RuntimeError, \"invalid enum tag for %s\");\n    return NULL;\n}\n\n", t.Name)
		}
	}
}

// genBigDecHelpers emits bigint/decimal conversions when those types are
// used. Parsing goes through the generated runtime's string parsers
// under a local throw trap, so an invalid literal is a Python
// ValueError instead of terminating the interpreter.
func (g *pyGen) genBigDecHelpers(b *strings.Builder) {
	if g.needBig {
		b.WriteString(pyBigintHelpersC)
	}
	if g.needDec {
		b.WriteString(pyDecimalHelpersC)
	}
}

const pyBigintHelpersC = `
static int vpy_bigint_from_py(PyObject* vpy_obj, VBigInt** vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    (void)vpy_ctx;
    if (PyBool_Check(vpy_obj)) { *vpy_out = vb_from_i64(PyObject_IsTrue(vpy_obj) ? 1 : 0); return 0; }
    if (!PyLong_Check(vpy_obj) && !PyUnicode_Check(vpy_obj)) { PyErr_Format(PyExc_TypeError, "%s: expected int or str for bigint", vpy_what); return -1; }
    PyObject* vpy_so = PyObject_Str(vpy_obj);
    if (!vpy_so) return -1;
    Py_ssize_t vpy_n = 0;
    const char* vpy_s = PyUnicode_AsUTF8AndSize(vpy_so, &vpy_n);
    if (!vpy_s) { Py_DECREF(vpy_so); return -1; }
    VStr vpy_vs = {vpy_s, vpy_n};
    VTry vpy_try; vpy_try.prev = vrt_try_top; vpy_try.call_depth = vrt_call_depth; vrt_try_top = &vpy_try; V_KEEP(&vpy_try); V_KEEP(&vpy_so);
    if (setjmp(vpy_try.jb) != 0) {
        vrt_try_top = vpy_try.prev; vrt_call_depth = vpy_try.call_depth;
        char vpy_msgbuf[256]; int64_t vpy_ml = (!v_exc_msg.data || v_exc_msg.len < 0) ? 0 : (v_exc_msg.len > 255 ? 255 : v_exc_msg.len);
        if (vpy_ml > 0) memcpy(vpy_msgbuf, v_exc_msg.data, (size_t)vpy_ml);
        vpy_msgbuf[vpy_ml] = '\\0';
        Py_DECREF(vpy_so);
        PyErr_Format(PyExc_ValueError, "%s: %s", vpy_what, vpy_ml > 0 ? vpy_msgbuf : "invalid bigint literal");
        return -1;
    }
    *vpy_out = vb_from_str(vpy_vs);
    vrt_try_top = vpy_try.prev;
    Py_DECREF(vpy_so);
    return 0;
}
static PyObject* vpy_bigint_to_py(VBigInt* vpy_v) {
    VStr vpy_s = vb_to_str(vpy_v);
    PyObject* vpy_u = vpy_unicode_from_vstr(vpy_s);
    if (!vpy_u) return NULL;
    PyObject* vpy_r = PyNumber_Long(vpy_u);
    Py_DECREF(vpy_u);
    return vpy_r;
}

`

const pyDecimalHelpersC = `
static int vpy_decimal_from_py(PyObject* vpy_obj, VDecimal** vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    (void)vpy_ctx;
    if (PyFloat_Check(vpy_obj)) {
        double vpy_d = PyFloat_AS_DOUBLE(vpy_obj);
        VTry vpy_try; vpy_try.prev = vrt_try_top; vpy_try.call_depth = vrt_call_depth; vrt_try_top = &vpy_try; V_KEEP(&vpy_try);
        if (setjmp(vpy_try.jb) != 0) {
            vrt_try_top = vpy_try.prev; vrt_call_depth = vpy_try.call_depth;
            PyErr_Format(PyExc_ValueError, "%s: cannot convert float to decimal", vpy_what);
            return -1;
        }
        *vpy_out = vd_from_f64(vpy_d);
        vrt_try_top = vpy_try.prev;
        return 0;
    }
    int vpy_is_dec = strcmp(Py_TYPE(vpy_obj)->tp_name, "decimal.Decimal") == 0;
    if (!PyLong_Check(vpy_obj) && !PyUnicode_Check(vpy_obj) && !vpy_is_dec) { PyErr_Format(PyExc_TypeError, "%s: expected int, float, str, or Decimal", vpy_what); return -1; }
    PyObject* vpy_so = PyObject_Str(vpy_obj);
    if (!vpy_so) return -1;
    Py_ssize_t vpy_n = 0;
    const char* vpy_s = PyUnicode_AsUTF8AndSize(vpy_so, &vpy_n);
    if (!vpy_s) { Py_DECREF(vpy_so); return -1; }
    VStr vpy_vs = {vpy_s, vpy_n};
    VTry vpy_try; vpy_try.prev = vrt_try_top; vpy_try.call_depth = vrt_call_depth; vrt_try_top = &vpy_try; V_KEEP(&vpy_try); V_KEEP(&vpy_so);
    if (setjmp(vpy_try.jb) != 0) {
        vrt_try_top = vpy_try.prev; vrt_call_depth = vpy_try.call_depth;
        char vpy_msgbuf[256]; int64_t vpy_ml = (!v_exc_msg.data || v_exc_msg.len < 0) ? 0 : (v_exc_msg.len > 255 ? 255 : v_exc_msg.len);
        if (vpy_ml > 0) memcpy(vpy_msgbuf, v_exc_msg.data, (size_t)vpy_ml);
        vpy_msgbuf[vpy_ml] = '\\0';
        Py_DECREF(vpy_so);
        PyErr_Format(PyExc_ValueError, "%s: %s", vpy_what, vpy_ml > 0 ? vpy_msgbuf : "invalid decimal literal");
        return -1;
    }
    *vpy_out = vd_from_str(vpy_vs);
    vrt_try_top = vpy_try.prev;
    Py_DECREF(vpy_so);
    return 0;
}
static PyObject* vpy_decimal_to_py(VDecimal* vpy_v) {
    VStr vpy_s = vd_to_str(vpy_v);
    PyObject* vpy_u = vpy_unicode_from_vstr(vpy_s);
    if (!vpy_u) return NULL;
    PyObject* vpy_mod = PyImport_ImportModule("decimal");
    if (!vpy_mod) { Py_DECREF(vpy_u); return NULL; }
    PyObject* vpy_ctor = PyObject_GetAttrString(vpy_mod, "Decimal");
    Py_DECREF(vpy_mod);
    if (!vpy_ctor) { Py_DECREF(vpy_u); return NULL; }
    PyObject* vpy_r = PyObject_CallOneArg(vpy_ctor, vpy_u);
    Py_DECREF(vpy_ctor); Py_DECREF(vpy_u);
    return vpy_r;
}

`

func (g *pyGen) genStructHelpers(b *strings.Builder) {
	for _, name := range g.structOrder {
		info := g.structs[name]
		// Python -> C
		fmt.Fprintf(b, "static int vpy_to_S_%s(PyObject* vpy_obj, S_%s* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {\n", name, name)
		for _, fname := range info.FieldOrder {
			ft := info.Fields[fname]
			objVar := "vpy_f_" + fname + "_obj"
			refVar := "vpy_f_" + fname + "_ref"
			fmt.Fprintf(b, "    PyObject* %s = NULL; int %s = 0;\n", objVar, refVar)
			fmt.Fprintf(b, "    if (PyDict_Check(vpy_obj)) { %s = PyDict_GetItemString(vpy_obj, %s); }\n", objVar, cStrLit(fname))
			fmt.Fprintf(b, "    else { %s = PyObject_GetAttrString(vpy_obj, %s); if (%s) %s = 1; }\n", objVar, cStrLit(fname), objVar, refVar)
			fmt.Fprintf(b, "    if (!%s) { PyErr_Format(PyExc_TypeError, \"%%s: struct %s requires field '%s'\", vpy_what); return -1; }\n", objVar, name, fname)
			fail := fmt.Sprintf("{ if (%s) Py_DECREF(%s); return -1; }", refVar, objVar)
			g.emitToC(b, "vpy_out->"+cIdent(fname), ft, objVar, fname, fail, "vpy_ctx")
			fmt.Fprintf(b, "    if (%s) Py_DECREF(%s);\n", refVar, objVar)
		}
		b.WriteString("    return 0;\n}\n\n")
		// C -> Python (dict)
		fmt.Fprintf(b, "static PyObject* vpy_from_S_%s(S_%s vpy_v) {\n", name, name)
		b.WriteString("    PyObject* vpy_d = PyDict_New(); if (!vpy_d) return NULL;\n    PyObject* vpy_o;\n")
		for _, fname := range info.FieldOrder {
			ft := info.Fields[fname]
			fmt.Fprintf(b, "    vpy_o = %s; if (!vpy_o) goto vpy_fail;\n", g.fromCExpr(ft, "vpy_v."+cIdent(fname)))
			fmt.Fprintf(b, "    if (PyDict_SetItemString(vpy_d, %s, vpy_o) < 0) { Py_DECREF(vpy_o); goto vpy_fail; } Py_DECREF(vpy_o);\n", cStrLit(fname))
		}
		b.WriteString("    return vpy_d;\nvpy_fail:\n    Py_DECREF(vpy_d); return NULL;\n}\n\n")
	}
}

const pyModuleDocExtra = `Type mapping (Vanta -> Python):
  int -> int (C int64_t)          float -> float (C double)
  bool -> bool                     string -> str (UTF-8; bytes also accepted on input)
  void -> None (return only)
  list<int> -> list[int]           list<float> -> list[float]
  list<bool> -> list[bool]         list<string> -> list[str]
  array<i64> -> array.array('q') (or a 1-D int64 buffer, e.g. NumPy)
  array<f64> -> array.array('d') (or a 1-D float64 buffer, e.g. NumPy)
  array<u8> -> array.array('B') (or a 1-D uint8 buffer)
  struct S -> dict with S's field names as keys (input may also be any
  object with matching attributes)
  [T; N] -> list[T] (length checked)  T? -> T | None
  (T1, T2) -> tuple[T1, T2]           Result<T, E> -> T (Err raises RuntimeError)
  map<K, V> -> dict[K, V]             enum E -> variant name, or (name, payload...)
  bigint -> int                       decimal -> decimal.Decimal
  fn(A) -> R -> callable (input only: Python callables; their exceptions
  propagate unchanged)
  Lists, maps, options, tuples, results and enums nest recursively, as
  do structs referencing themselves through containers (list<Node>).

Ownership and lifetimes:
  Inputs are copied across the boundary before the Vanta function runs
  and the copies are freed when the call returns, so a Vanta function
  must not retain pointers into its arguments beyond the call.
  EXCEPTION (zero-copy buffers): for array<f64>/array<i64>/array<u8> and
  list<float>/list<int> parameters, a contiguous buffer with the matching
  dtype (NumPy array, array.array, memoryview, ...) is viewed in place
  with no copy for the duration of the call. Index assignments by the
  Vanta function are then visible through the caller's buffer. If static
  analysis shows the Vanta side may grow an argument (push/append,
  directly or through calls), that argument is always copied instead,
  so growth can never touch caller memory. A non-contiguous buffer or
  a plain Python sequence is copied instead.
  Outputs are always fresh Python objects copied out of Vanta memory;
  the underlying Vanta buffers are owned by the Vanta runtime for the
  life of the process and must not be freed or retained by the caller.

Errors, threading, limits:
  Arguments may be passed positionally and/or by keyword (parameter
  names); wrong arity, duplicate, missing, or unexpected keyword
  arguments raise TypeError.
  A Vanta throw or runtime error is raised as RuntimeError.
  Top-level statements in the Vanta source run once at import time
  (vanta_init); a throw there fails the import.
  Calls are serialized process-wide and the GIL is released while a
  call executes, so other Python threads run concurrently; the Vanta
  call itself runs on a big-stack worker thread, so recursion depth
  matches a compiled program. The module uses multi-phase init (each
  interpreter gets its own module object), but Vanta runtime state is
  process-global: top-level initialization runs once per process, not
  per interpreter, and concurrent calls from different threads or
  subinterpreters are serialized through one lock. Callbacks that call
  back into this module on the same thread run inline.
`

func genPyWrapper(mod, srcBase string, sigs []pyExportSig, structs map[string]*structInfo, enums map[string]*enumInfo, ctypes map[string]string, growRisk map[string][]bool) string {
	var b strings.Builder
	b.WriteString(pyHelpersC)
	gen := newPyGen(structs, enums, ctypes)
	gen.collectSigs(sigs)
	gen.genForwardDecls(&b)
	gen.genCompoundHelpers(&b)
	gen.genStructHelpers(&b)
	gen.genBigDecHelpers(&b)

	for _, s := range sigs {
		nargs := len(s.Params)
		// Per-function call frame + worker entry point. The Vanta call
		// runs on a big-stack worker thread (like a compiled program's
		// main) with the throw trap installed there, so deep recursion
		// matches the interpreter and a throw becomes data, not exit(1).
		fmt.Fprintf(&b, "typedef struct {\n")
		for i, p := range s.Params {
			fmt.Fprintf(&b, "    %s vpy_a%d;\n", gen.cType(p), i)
		}
		if s.Ret.Kind != "void" {
			fmt.Fprintf(&b, "    %s vpy_r;\n", gen.cType(s.Ret))
		}
		b.WriteString("    int vpy_failed;\n    char vpy_exc[1024];\n} vpy_call_" + s.Name + ";\n")
		fmt.Fprintf(&b, "static void* vpy_run_%s(void* vpy_p) {\n    vpy_call_%s* vpy_c = (vpy_call_%s*)vpy_p;\n    vrt_deep_ok = 1;\n", s.Name, s.Name, s.Name)
		b.WriteString("    int vpy_prev_in_call = vpy_in_call; vpy_in_call = 1;\n")
		b.WriteString("    VTry vpy_try; vpy_try.prev = vrt_try_top; vpy_try.call_depth = vrt_call_depth; vrt_try_top = &vpy_try; V_KEEP(&vpy_try); V_KEEP(vpy_c);\n")
		b.WriteString("    if (setjmp(vpy_try.jb) != 0) {\n")
		b.WriteString("        vrt_try_top = vpy_try.prev; vrt_call_depth = vpy_try.call_depth;\n")
		b.WriteString("        int64_t vpy_ml = (!v_exc_msg.data || v_exc_msg.len < 0) ? 0 : (v_exc_msg.len > 1023 ? 1023 : v_exc_msg.len);\n")
		b.WriteString("        if (vpy_ml > 0) memcpy(vpy_c->vpy_exc, v_exc_msg.data, (size_t)vpy_ml);\n")
		b.WriteString("        vpy_c->vpy_exc[vpy_ml] = '\\0'; vpy_c->vpy_failed = 1; vpy_in_call = vpy_prev_in_call;\n")
		b.WriteString("        return NULL;\n    }\n")
		callArgs := make([]string, nargs)
		for i := range s.Params {
			callArgs[i] = fmt.Sprintf("vpy_c->vpy_a%d", i)
		}
		target := s.CallTarget
		if target == "" {
			target = "vanta_" + s.Name
		}
		if s.Ret.Kind == "void" {
			fmt.Fprintf(&b, "    %s(%s);\n", target, strings.Join(callArgs, ", "))
		} else {
			fmt.Fprintf(&b, "    vpy_c->vpy_r = %s(%s);\n", target, strings.Join(callArgs, ", "))
		}
		b.WriteString("    vrt_try_top = vpy_try.prev; vpy_in_call = vpy_prev_in_call;\n    return NULL;\n}\n\n")

		// Argument resolution: positional and/or keyword by parameter name.
		fmt.Fprintf(&b, "static PyObject* vpy_wrap_%s(PyObject* vpy_self, PyObject* vpy_args, PyObject* vpy_kwargs) {\n", s.Name)
		b.WriteString("    (void)vpy_self;\n")
		fmt.Fprintf(&b, "    const int64_t vpy_nargs = (int64_t)PyTuple_GET_SIZE(vpy_args);\n")
		fmt.Fprintf(&b, "    if (vpy_nargs > %d) { PyErr_Format(PyExc_TypeError, \"%s() takes %d positional argument(s) but %%zd were given\", vpy_nargs); return NULL; }\n", nargs, s.Name, nargs)
		arrSize := nargs
		if arrSize < 1 {
			arrSize = 1
		}
		fmt.Fprintf(&b, "    PyObject* vpy_params[%d];\n", arrSize)
		fmt.Fprintf(&b, "    for (int64_t vpy_i = 0; vpy_i < %d; vpy_i++) vpy_params[vpy_i] = vpy_i < vpy_nargs ? PyTuple_GET_ITEM(vpy_args, vpy_i) : NULL;\n", nargs)
		b.WriteString("    if (vpy_kwargs != NULL && PyDict_Size(vpy_kwargs) > 0) {\n")
		b.WriteString("        PyObject *vpy_k, *vpy_v; Py_ssize_t vpy_pos = 0;\n")
		b.WriteString("        while (PyDict_Next(vpy_kwargs, &vpy_pos, &vpy_k, &vpy_v)) {\n")
		b.WriteString("            const char* vpy_ks = PyUnicode_AsUTF8(vpy_k);\n            if (!vpy_ks) return NULL;\n")
		b.WriteString("            int64_t vpy_idx = -1;\n")
		for i := range s.Params {
			kw := "if"
			if i > 0 {
				kw = "else if"
			}
			fmt.Fprintf(&b, "            %s (strcmp(vpy_ks, %s) == 0) vpy_idx = %d;\n", kw, cStrLit(s.ParamNames[i]), i)
		}
		fmt.Fprintf(&b, "            if (vpy_idx < 0) { PyErr_Format(PyExc_TypeError, \"%s() got an unexpected keyword argument '%%s'\", vpy_ks); return NULL; }\n", s.Name)
		fmt.Fprintf(&b, "            if (vpy_params[vpy_idx] != NULL) { PyErr_Format(PyExc_TypeError, \"%s() got multiple values for argument '%%s'\", vpy_ks); return NULL; }\n", s.Name)
		b.WriteString("            vpy_params[vpy_idx] = vpy_v;\n        }\n    }\n")
		for i := range s.Params {
			fmt.Fprintf(&b, "    if (!vpy_params[%d]) { PyErr_SetString(PyExc_TypeError, %s); return NULL; }\n", i, cStrLit(fmt.Sprintf("%s() missing a required argument: '%s'", s.Name, s.ParamNames[i])))
		}
		b.WriteString("    VPyCtx vpy_ctx; memset(&vpy_ctx, 0, sizeof(vpy_ctx)); vpy_ctx.vpy_borrow_ok = 1;\n")
		fmt.Fprintf(&b, "    vpy_call_%s vpy_c; memset(&vpy_c, 0, sizeof(vpy_c));\n", s.Name)
		for i, p := range s.Params {
			what := fmt.Sprintf("%s argument '%s' (%s)", s.Name, s.ParamNames[i], p.String())
			risk := i < len(growRisk[s.Name]) && growRisk[s.Name][i]
			if risk {
				b.WriteString("    vpy_ctx.vpy_borrow_ok = 0; // may be grown by the Vanta side: force copies\n")
			}
			gen.emitToC(&b, fmt.Sprintf("vpy_c.vpy_a%d", i), p, fmt.Sprintf("vpy_params[%d]", i), what, "{ vpy_ctx_cleanup(&vpy_ctx); return NULL; }", "&vpy_ctx")
			if risk {
				b.WriteString("    vpy_ctx.vpy_borrow_ok = 1;\n")
			}
		}
		// Serialize Vanta execution process-wide (the runtime's arenas
		// and globals are not concurrent-call safe), run on a big-stack
		// worker, and release the GIL while waiting for it. The mutex is
		// unlocked BEFORE the GIL is reacquired, so a thread blocked on
		// the mutex while holding the GIL can always make progress.
		b.WriteString("    if (vpy_in_call) {\n")
		fmt.Fprintf(&b, "        vpy_run_%s(&vpy_c);\n", s.Name)
		b.WriteString("    } else {\n")
		b.WriteString("    pthread_mutex_lock(&vpy_call_mu);\n")
		b.WriteString("    pthread_t vpy_th;\n")
		fmt.Fprintf(&b, "    if (vpy_spawn_big(&vpy_th, vpy_run_%s, &vpy_c) == 0) {\n", s.Name)
		b.WriteString("        PyThreadState* vpy_save = PyEval_SaveThread();\n")
		b.WriteString("        pthread_join(vpy_th, NULL);\n")
		b.WriteString("        pthread_mutex_unlock(&vpy_call_mu);\n")
		b.WriteString("        PyEval_RestoreThread(vpy_save);\n")
		b.WriteString("    } else {\n")
		fmt.Fprintf(&b, "        vpy_run_%s(&vpy_c);\n", s.Name)
		b.WriteString("        pthread_mutex_unlock(&vpy_call_mu);\n    }\n    }\n")
		b.WriteString("    if (vpy_c.vpy_failed) { PyErr_Format(PyExc_RuntimeError, \"%s\", vpy_c.vpy_exc[0] ? vpy_c.vpy_exc : \"Vanta runtime error\"); vpy_ctx_cleanup(&vpy_ctx); return NULL; }\n")
		b.WriteString("    if (vpy_ctx.vpy_ncbs > 0) {\n")
		b.WriteString("        for (int64_t vpy_i = 0; vpy_i < vpy_ctx.vpy_ncbs; vpy_i++) {\n")
		b.WriteString("            VPyCbState* vpy_st = vpy_ctx.vpy_cbs[vpy_i];\n")
		b.WriteString("            if (vpy_st->vpy_et) { PyErr_Restore(vpy_st->vpy_et, vpy_st->vpy_ev, vpy_st->vpy_etb); vpy_st->vpy_et = vpy_st->vpy_ev = vpy_st->vpy_etb = NULL; vpy_ctx_cleanup(&vpy_ctx); return NULL; }\n")
		b.WriteString("        }\n    }\n")
		if s.Ret.Kind == "void" {
			b.WriteString("    PyObject* vpy_res = Py_None; Py_INCREF(vpy_res);\n")
		} else {
			fmt.Fprintf(&b, "    PyObject* vpy_res = %s;\n", gen.fromCExpr(s.Ret, "vpy_c.vpy_r"))
		}
		b.WriteString("    vpy_ctx_cleanup(&vpy_ctx);\n    return vpy_res;\n}\n\n")
	}

	// Method table and module definition.
	b.WriteString("static PyMethodDef vpy_mod_methods[] = {\n")
	for _, s := range sigs {
		params := make([]string, len(s.Params))
		for i, p := range s.Params {
			params[i] = s.ParamNames[i] + ": " + pyDocType(p)
		}
		doc := fmt.Sprintf("%s(%s) -> %s\n\nArguments are copied across the boundary (see the module docstring); numeric arguments also accept contiguous buffers (e.g. NumPy) without a copy.", s.Name, strings.Join(params, ", "), pyDocType(s.Ret))
		fmt.Fprintf(&b, "    {%s, (PyCFunction)(void*)vpy_wrap_%s, METH_VARARGS | METH_KEYWORDS, %s},\n", cStrLit(s.Name), s.Name, cStrLit(doc))
	}
	b.WriteString("    {NULL, NULL, 0, NULL}\n};\n\n")
	modDoc := fmt.Sprintf("%s -- Vanta-compiled Python extension (generated by `vanta build --opt --python` from %s).\n\n%s", mod, srcBase, pyModuleDocExtra)
	// Multi-phase init (PEP 489): each interpreter gets its own module
	// object (m_size = 0; the wrapper itself is stateless), while the
	// Vanta runtime state stays process-global and calls remain
	// serialized by vpy_call_mu across interpreters.
	b.WriteString("static int vpy_exec(PyObject*);\nstatic PyModuleDef_Slot vpy_slots[] = { {Py_mod_exec, (void*)vpy_exec}, {0, NULL} };\n")
	fmt.Fprintf(&b, "static struct PyModuleDef vpy_moddef = { PyModuleDef_HEAD_INIT, %s, %s, 0, vpy_mod_methods, vpy_slots, NULL, NULL, NULL };\n\n", cStrLit(mod), cStrLit(modDoc))
	// Exec runs the Vanta top-level statements once per process
	// (vanta_init, the same entry a C host calls); a throw there fails
	// the import.
	b.WriteString("static int vpy_exec(PyObject* vpy_m) {\n    (void)vpy_m;\n")
	b.WriteString("    pthread_mutex_lock(&vpy_call_mu);\n")
	b.WriteString("    VTry vpy_try; vpy_try.prev = vrt_try_top; vpy_try.call_depth = vrt_call_depth; vrt_try_top = &vpy_try; V_KEEP(&vpy_try);\n")
	b.WriteString("    if (setjmp(vpy_try.jb) != 0) {\n")
	b.WriteString("        vrt_try_top = vpy_try.prev; vrt_call_depth = vpy_try.call_depth;\n")
	b.WriteString("        char vpy_msgbuf[1024]; int64_t vpy_ml = (!v_exc_msg.data || v_exc_msg.len < 0) ? 0 : (v_exc_msg.len > 1023 ? 1023 : v_exc_msg.len);\n")
	b.WriteString("        if (vpy_ml > 0) memcpy(vpy_msgbuf, v_exc_msg.data, (size_t)vpy_ml); vpy_msgbuf[vpy_ml] = '\\0';\n")
	b.WriteString("        pthread_mutex_unlock(&vpy_call_mu);\n")
	b.WriteString("        PyErr_Format(PyExc_RuntimeError, \"%s\", vpy_ml > 0 ? vpy_msgbuf : \"Vanta runtime error\");\n")
	b.WriteString("        return -1;\n    }\n")
	b.WriteString("    vrt_deep_ok = 1;\n    vanta_init();\n    vrt_try_top = vpy_try.prev;\n    pthread_mutex_unlock(&vpy_call_mu);\n")
	b.WriteString("    return 0;\n}\n\n")
	fmt.Fprintf(&b, "PyMODINIT_FUNC PyInit_%s(void) { return PyModuleDef_Init(&vpy_moddef); }\n", mod)
	return b.String()
}

// pyHelpersC is the shared conversion runtime appended after the generated
// Vanta C. All helpers that may be unused are static inline.
const pyHelpersC = `
// ---- Python interop helpers (generated) ----
// Vanta execution is serialized process-wide (the runtime's arenas and
// globals are not safe for concurrent calls, including across
// subinterpreters); calls run on a big-stack worker thread so recursion
// depth matches a compiled program's main thread.
static pthread_mutex_t vpy_call_mu = PTHREAD_MUTEX_INITIALIZER;
// Set while a thread executes a Vanta call (the worker, or a trampoline
// callback re-entering the extension on that same thread): nested calls
// then run inline instead of deadlocking on vpy_call_mu.
static _Thread_local int vpy_in_call = 0;
static inline int vpy_spawn_big(pthread_t* vpy_th, void* (*vpy_fn)(void*), void* vpy_arg) {
    static const size_t vpy_sizes[] = {512u * 1024u * 1024u, 64u * 1024u * 1024u, 8u * 1024u * 1024u};
    for (int vpy_i = 0; vpy_i < 3; vpy_i++) {
        pthread_attr_t vpy_attr;
        if (pthread_attr_init(&vpy_attr) != 0) return -1;
        pthread_attr_setstacksize(&vpy_attr, vpy_sizes[vpy_i]);
        int vpy_rc = pthread_create(vpy_th, &vpy_attr, vpy_fn, vpy_arg);
        pthread_attr_destroy(&vpy_attr);
        if (vpy_rc == 0) return 0;
    }
    return -1;
}
// Registry of wrapper-tracked allocation bases. Generated vector growth
// in this translation unit goes through vpy_grow_realloc (VPY_TRACK_GROW),
// which updates the current base here when realloc moves a tracked copy,
// so cleanup can free the live pointer (see VPyCtx cleanup).
typedef struct { void* vpy_orig; void* vpy_cur; } VPyRegEnt;
static VPyRegEnt* vpy_reg_ents = NULL;
static int64_t vpy_reg_len = 0, vpy_reg_cap = 0;
static pthread_mutex_t vpy_reg_mu = PTHREAD_MUTEX_INITIALIZER;
static int vpy_reg_add(void* vpy_p) {
    pthread_mutex_lock(&vpy_reg_mu);
    int vpy_ok = 0;
    if (vpy_reg_len == vpy_reg_cap) {
        int64_t vpy_nc = vpy_reg_cap ? vpy_reg_cap * 2 : 64;
        VPyRegEnt* vpy_ni = (VPyRegEnt*)realloc(vpy_reg_ents, (size_t)vpy_nc * sizeof(VPyRegEnt));
        if (vpy_ni) { vpy_reg_ents = vpy_ni; vpy_reg_cap = vpy_nc; vpy_ok = 1; }
    } else vpy_ok = 1;
    if (vpy_ok) { vpy_reg_ents[vpy_reg_len].vpy_orig = vpy_p; vpy_reg_ents[vpy_reg_len].vpy_cur = vpy_p; vpy_reg_len++; }
    pthread_mutex_unlock(&vpy_reg_mu);
    return vpy_ok ? 0 : -1;
}
static void* vpy_grow_realloc(void* vpy_old, size_t vpy_n) {
    void* vpy_np = realloc(vpy_old, vpy_n);
    if (!vpy_np || vpy_np == vpy_old) return vpy_np;
    pthread_mutex_lock(&vpy_reg_mu);
    for (int64_t vpy_i = 0; vpy_i < vpy_reg_len; vpy_i++) {
        if (vpy_reg_ents[vpy_i].vpy_cur == vpy_old) { vpy_reg_ents[vpy_i].vpy_cur = vpy_np; break; }
    }
    pthread_mutex_unlock(&vpy_reg_mu);
    return vpy_np;
}
static void vpy_free_tracked(void* vpy_p) {
    void* vpy_cur = vpy_p;
    pthread_mutex_lock(&vpy_reg_mu);
    for (int64_t vpy_i = 0; vpy_i < vpy_reg_len; vpy_i++) {
        if (vpy_reg_ents[vpy_i].vpy_orig == vpy_p) {
            vpy_cur = vpy_reg_ents[vpy_i].vpy_cur;
            vpy_reg_ents[vpy_i] = vpy_reg_ents[--vpy_reg_len];
            break;
        }
    }
    pthread_mutex_unlock(&vpy_reg_mu);
    free(vpy_cur);
}
// VPyCtx tracks every allocation the conversions copy across the boundary
// (freed reverse-order at call exit) and every Py_buffer view borrowed for
// zero-copy numeric arguments (released at call exit).
// Per-callable trampoline state (see the fn-type helpers): the callable,
// the conversion context it must use, and a captured Python exception
// (__PyErr_Fetch triple) to re-raise on the calling thread after the
// Vanta call returns.
typedef struct VPyCtx VPyCtx;
typedef struct {
    PyObject* vpy_callable;
    VPyCtx* vpy_ctx;
    PyObject* vpy_et; PyObject* vpy_ev; PyObject* vpy_etb;
} VPyCbState;
struct VPyCtx {
    void** owned; int64_t nowned, capowned;
    Py_buffer* views; int64_t nviews, capviews;
    int vpy_borrow_ok; // 0 while converting an argument the Vanta side may grow: force copies
    PyObject** vpy_refs; int64_t vpy_nrefs, vpy_caprefs; // incref'd callables, decref'd at cleanup
    VPyCbState** vpy_cbs; int64_t vpy_ncbs, vpy_capcbs; // trampoline states, for exception propagation
};
static inline int vpy_track(VPyCtx* vpy_ctx, void* vpy_p) {
    if (vpy_ctx->nowned == vpy_ctx->capowned) {
        int64_t vpy_nc = vpy_ctx->capowned ? vpy_ctx->capowned * 2 : 16;
        void** vpy_ni = (void**)realloc(vpy_ctx->owned, (size_t)vpy_nc * sizeof(void*));
        if (!vpy_ni) return -1;
        vpy_ctx->owned = vpy_ni; vpy_ctx->capowned = vpy_nc;
    }
    vpy_ctx->owned[vpy_ctx->nowned++] = vpy_p;
    (void)vpy_reg_add(vpy_p);
    return 0;
}
static inline int vpy_track_ref(VPyCtx* vpy_ctx, PyObject* vpy_o) {
    if (vpy_ctx->vpy_nrefs == vpy_ctx->vpy_caprefs) {
        int64_t vpy_nc = vpy_ctx->vpy_caprefs ? vpy_ctx->vpy_caprefs * 2 : 8;
        PyObject** vpy_ni = (PyObject**)realloc(vpy_ctx->vpy_refs, (size_t)vpy_nc * sizeof(PyObject*));
        if (!vpy_ni) return -1;
        vpy_ctx->vpy_refs = vpy_ni; vpy_ctx->vpy_caprefs = vpy_nc;
    }
    vpy_ctx->vpy_refs[vpy_ctx->vpy_nrefs++] = vpy_o;
    return 0;
}
static inline int vpy_track_cb(VPyCtx* vpy_ctx, VPyCbState* vpy_st) {
    if (vpy_ctx->vpy_ncbs == vpy_ctx->vpy_capcbs) {
        int64_t vpy_nc = vpy_ctx->vpy_capcbs ? vpy_ctx->vpy_capcbs * 2 : 8;
        VPyCbState** vpy_ni = (VPyCbState**)realloc(vpy_ctx->vpy_cbs, (size_t)vpy_nc * sizeof(VPyCbState*));
        if (!vpy_ni) return -1;
        vpy_ctx->vpy_cbs = vpy_ni; vpy_ctx->vpy_capcbs = vpy_nc;
    }
    vpy_ctx->vpy_cbs[vpy_ctx->vpy_ncbs++] = vpy_st;
    return 0;
}
static inline Py_buffer* vpy_view_slot(VPyCtx* vpy_ctx) {
    if (vpy_ctx->nviews == vpy_ctx->capviews) {
        int64_t vpy_nc = vpy_ctx->capviews ? vpy_ctx->capviews * 2 : 8;
        Py_buffer* vpy_nv = (Py_buffer*)realloc(vpy_ctx->views, (size_t)vpy_nc * sizeof(Py_buffer));
        if (!vpy_nv) return NULL;
        vpy_ctx->views = vpy_nv; vpy_ctx->capviews = vpy_nc;
    }
    return &vpy_ctx->views[vpy_ctx->nviews++];
}
static inline void vpy_view_drop(VPyCtx* vpy_ctx) {
    vpy_ctx->nviews--;
    PyBuffer_Release(&vpy_ctx->views[vpy_ctx->nviews]);
}
static inline void vpy_ctx_cleanup(VPyCtx* vpy_ctx) {
    for (int64_t vpy_i = vpy_ctx->vpy_nrefs - 1; vpy_i >= 0; vpy_i--) Py_DECREF(vpy_ctx->vpy_refs[vpy_i]);
    free(vpy_ctx->vpy_refs);
    for (int64_t vpy_i = vpy_ctx->nowned - 1; vpy_i >= 0; vpy_i--) vpy_free_tracked(vpy_ctx->owned[vpy_i]);
    free(vpy_ctx->vpy_cbs);
    free(vpy_ctx->owned);
    for (int64_t vpy_i = 0; vpy_i < vpy_ctx->nviews; vpy_i++) PyBuffer_Release(&vpy_ctx->views[vpy_i]);
    free(vpy_ctx->views);
    vpy_ctx->owned = NULL; vpy_ctx->views = NULL; vpy_ctx->nowned = 0; vpy_ctx->nviews = 0;
}

static inline int vpy_i64scalar_from_py(PyObject* vpy_obj, int64_t* vpy_out, const char* vpy_what) {
    long long vpy_v = PyLong_AsLongLong(vpy_obj);
    if (vpy_v == -1 && PyErr_Occurred()) return -1;
    (void)vpy_what;
    *vpy_out = (int64_t)vpy_v;
    return 0;
}
static inline int vpy_f64scalar_from_py(PyObject* vpy_obj, double* vpy_out, const char* vpy_what) {
    double vpy_v = PyFloat_AsDouble(vpy_obj);
    if (vpy_v == -1.0 && PyErr_Occurred()) return -1;
    (void)vpy_what;
    *vpy_out = vpy_v;
    return 0;
}
static inline int vpy_bool_from_py(PyObject* vpy_obj, bool* vpy_out, const char* vpy_what) {
    int vpy_t = PyObject_IsTrue(vpy_obj);
    if (vpy_t < 0) return -1;
    (void)vpy_what;
    *vpy_out = vpy_t != 0;
    return 0;
}
static inline int vpy_vstr_from_py(PyObject* vpy_obj, VStr* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    const char* vpy_s = NULL; Py_ssize_t vpy_n = 0;
    if (PyUnicode_Check(vpy_obj)) {
        vpy_s = PyUnicode_AsUTF8AndSize(vpy_obj, &vpy_n);
        if (!vpy_s) return -1;
    } else if (PyBytes_Check(vpy_obj)) {
        if (PyBytes_AsStringAndSize(vpy_obj, (char**)&vpy_s, &vpy_n) < 0) return -1;
    } else {
        PyErr_Format(PyExc_TypeError, "%s: expected str or bytes", vpy_what);
        return -1;
    }
    char* vpy_copy = (char*)malloc((size_t)vpy_n + 1);
    if (!vpy_copy) { PyErr_NoMemory(); return -1; }
    if (vpy_n > 0) memcpy(vpy_copy, vpy_s, (size_t)vpy_n);
    vpy_copy[vpy_n] = '\0';
    if (vpy_track(vpy_ctx, vpy_copy) < 0) { free(vpy_copy); PyErr_NoMemory(); return -1; }
    vpy_out->data = vpy_copy; vpy_out->len = vpy_n;
    return 0;
}
static inline PyObject* vpy_unicode_from_vstr(VStr vpy_v) {
    if (vpy_v.len <= 0 || !vpy_v.data) return PyUnicode_FromString("");
    return PyUnicode_DecodeUTF8(vpy_v.data, (Py_ssize_t)vpy_v.len, "surrogateescape");
}

// Numeric sequences/buffers -> VVec_* views. A contiguous buffer with the
// exact dtype (PEP 3118 format) is viewed in place (zero copy, view held
// in ctx until the call returns); a non-contiguous matching buffer is
// gathered into a tracked copy; anything else falls back to copying a
// Python sequence element by element.
typedef int (*vpy_conv_fn)(PyObject*, void*);
static inline int vpy_conv_f64(PyObject* vpy_o, void* vpy_slot) {
    double vpy_v = PyFloat_AsDouble(vpy_o);
    if (vpy_v == -1.0 && PyErr_Occurred()) return -1;
    *(double*)vpy_slot = vpy_v; return 0;
}
static inline int vpy_conv_i64(PyObject* vpy_o, void* vpy_slot) {
    long long vpy_v = PyLong_AsLongLong(vpy_o);
    if (vpy_v == -1 && PyErr_Occurred()) return -1;
    *(int64_t*)vpy_slot = (int64_t)vpy_v; return 0;
}
static inline int vpy_conv_u8(PyObject* vpy_o, void* vpy_slot) {
    long long vpy_v = PyLong_AsLongLong(vpy_o);
    if (vpy_v == -1 && PyErr_Occurred()) return -1;
    if (vpy_v < 0 || vpy_v > 255) { PyErr_SetString(PyExc_OverflowError, "value out of range for unsigned byte"); return -1; }
    *(uint8_t*)vpy_slot = (uint8_t)vpy_v; return 0;
}
static inline int vpy_fmt_match(const char* vpy_fmt, const char* vpy_want) {
    if (!vpy_fmt) return 0;
    while (*vpy_fmt == '@' || *vpy_fmt == '=' || *vpy_fmt == '<' || *vpy_fmt == '>' || *vpy_fmt == '!') vpy_fmt++;
    return vpy_fmt[0] != '\0' && vpy_fmt[1] == '\0' && strchr(vpy_want, vpy_fmt[0]) != NULL;
}
static inline int vpy_numeric_from_py(PyObject* vpy_obj, void** vpy_data, int64_t* vpy_len, int64_t vpy_itemsize, const char* vpy_fmts, vpy_conv_fn vpy_conv, const char* vpy_expect, VPyCtx* vpy_ctx, const char* vpy_what) {
    *vpy_data = NULL; *vpy_len = 0;
    Py_buffer* vpy_view = vpy_view_slot(vpy_ctx);
    if (!vpy_view) { PyErr_NoMemory(); return -1; }
    if (PyObject_GetBuffer(vpy_obj, vpy_view, PyBUF_STRIDES | PyBUF_FORMAT) == 0) {
        if (vpy_view->ndim == 1 && vpy_view->itemsize == vpy_itemsize && vpy_fmt_match(vpy_view->format, vpy_fmts)) {
            int64_t vpy_n = vpy_view->shape ? vpy_view->shape[0] : (vpy_view->len / vpy_itemsize);
            if (PyBuffer_IsContiguous(vpy_view, 'C') && vpy_ctx->vpy_borrow_ok) {
                *vpy_data = vpy_view->buf; *vpy_len = vpy_n;
                return 0; // zero-copy view; released by ctx cleanup after the call
            }
            if (vpy_n > 0) {
                char* vpy_copy = (char*)malloc((size_t)vpy_n * (size_t)vpy_itemsize);
                if (!vpy_copy) { vpy_view_drop(vpy_ctx); PyErr_NoMemory(); return -1; }
                const char* vpy_base = (const char*)vpy_view->buf;
                Py_ssize_t vpy_stride = vpy_view->strides ? vpy_view->strides[0] : vpy_itemsize;
                for (int64_t vpy_i = 0; vpy_i < vpy_n; vpy_i++) memcpy(vpy_copy + vpy_i * vpy_itemsize, vpy_base + vpy_i * vpy_stride, (size_t)vpy_itemsize);
                if (vpy_track(vpy_ctx, vpy_copy) < 0) { free(vpy_copy); vpy_view_drop(vpy_ctx); PyErr_NoMemory(); return -1; }
                *vpy_data = vpy_copy; *vpy_len = vpy_n;
            }
            vpy_view_drop(vpy_ctx);
            return 0;
        }
        vpy_view_drop(vpy_ctx);
    } else {
        // No buffer (a plain list, say): give the slot back unreleased.
        // It was never filled, so cleanup must not PyBuffer_Release it
        // (its garbage obj pointer segfaulted on Linux).
        vpy_ctx->nviews--;
        PyErr_Clear();
    }
    PyObject* vpy_seq = PySequence_Fast(vpy_obj, "");
    if (!vpy_seq) {
        PyErr_Clear();
        PyErr_Format(PyExc_TypeError, "%s: expected %s (a 1-D buffer or a sequence of numbers)", vpy_what, vpy_expect);
        return -1;
    }
    Py_ssize_t vpy_n = PySequence_Fast_GET_SIZE(vpy_seq);
    char* vpy_copy = NULL;
    if (vpy_n > 0) {
        vpy_copy = (char*)malloc((size_t)vpy_n * (size_t)vpy_itemsize);
        if (!vpy_copy) { Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
        for (Py_ssize_t vpy_i = 0; vpy_i < vpy_n; vpy_i++) {
            if (vpy_conv(PySequence_Fast_GET_ITEM(vpy_seq, vpy_i), vpy_copy + vpy_i * vpy_itemsize) < 0) { free(vpy_copy); Py_DECREF(vpy_seq); return -1; }
        }
        if (vpy_track(vpy_ctx, vpy_copy) < 0) { free(vpy_copy); Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
    }
    Py_DECREF(vpy_seq);
    *vpy_data = vpy_copy; *vpy_len = (int64_t)vpy_n;
    return 0;
}
static inline int vpy_f64_from_py(PyObject* vpy_obj, VVec_f64* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    void* vpy_d = NULL; int64_t vpy_n = 0;
    if (vpy_numeric_from_py(vpy_obj, &vpy_d, &vpy_n, 8, "d", vpy_conv_f64, "a 1-D float64 buffer or a sequence of floats", vpy_ctx, vpy_what) < 0) return -1;
    vpy_out->data = (double*)vpy_d; vpy_out->len = vpy_n; vpy_out->cap = vpy_n;
    return 0;
}
static inline int vpy_i64_from_py(PyObject* vpy_obj, VVec_i64* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    void* vpy_d = NULL; int64_t vpy_n = 0;
    if (vpy_numeric_from_py(vpy_obj, &vpy_d, &vpy_n, 8, "ql", vpy_conv_i64, "a 1-D int64 buffer or a sequence of ints", vpy_ctx, vpy_what) < 0) return -1;
    vpy_out->data = (int64_t*)vpy_d; vpy_out->len = vpy_n; vpy_out->cap = vpy_n;
    return 0;
}
static inline int vpy_u8_from_py(PyObject* vpy_obj, VVec_u8* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    void* vpy_d = NULL; int64_t vpy_n = 0;
    if (vpy_numeric_from_py(vpy_obj, &vpy_d, &vpy_n, 1, "Bc", vpy_conv_u8, "a 1-D uint8 buffer or a sequence of ints in 0..255", vpy_ctx, vpy_what) < 0) return -1;
    vpy_out->data = (uint8_t*)vpy_d; vpy_out->len = vpy_n; vpy_out->cap = vpy_n;
    return 0;
}
static inline int vpy_boolvec_from_py(PyObject* vpy_obj, VVec_bool* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    PyObject* vpy_seq = PySequence_Fast(vpy_obj, "");
    if (!vpy_seq) { PyErr_Clear(); PyErr_Format(PyExc_TypeError, "%s: expected a sequence of bool", vpy_what); return -1; }
    Py_ssize_t vpy_n = PySequence_Fast_GET_SIZE(vpy_seq);
    uint8_t* vpy_data = NULL;
    if (vpy_n > 0) {
        vpy_data = (uint8_t*)malloc((size_t)vpy_n);
        if (!vpy_data) { Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
        for (Py_ssize_t vpy_i = 0; vpy_i < vpy_n; vpy_i++) {
            int vpy_t = PyObject_IsTrue(PySequence_Fast_GET_ITEM(vpy_seq, vpy_i));
            if (vpy_t < 0) { free(vpy_data); Py_DECREF(vpy_seq); return -1; }
            vpy_data[vpy_i] = vpy_t ? 1 : 0;
        }
        if (vpy_track(vpy_ctx, vpy_data) < 0) { free(vpy_data); Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
    }
    Py_DECREF(vpy_seq);
    vpy_out->data = vpy_data; vpy_out->len = (int64_t)vpy_n; vpy_out->cap = (int64_t)vpy_n;
    return 0;
}
static inline int vpy_strvec_from_py(PyObject* vpy_obj, VVec_str* vpy_out, VPyCtx* vpy_ctx, const char* vpy_what) {
    PyObject* vpy_seq = PySequence_Fast(vpy_obj, "");
    if (!vpy_seq) { PyErr_Clear(); PyErr_Format(PyExc_TypeError, "%s: expected a sequence of str", vpy_what); return -1; }
    Py_ssize_t vpy_n = PySequence_Fast_GET_SIZE(vpy_seq);
    VStr* vpy_data = NULL;
    if (vpy_n > 0) {
        vpy_data = (VStr*)malloc((size_t)vpy_n * sizeof(VStr));
        if (!vpy_data) { Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
        if (vpy_track(vpy_ctx, vpy_data) < 0) { free(vpy_data); Py_DECREF(vpy_seq); PyErr_NoMemory(); return -1; }
        for (Py_ssize_t vpy_i = 0; vpy_i < vpy_n; vpy_i++) {
            if (vpy_vstr_from_py(PySequence_Fast_GET_ITEM(vpy_seq, vpy_i), &vpy_data[vpy_i], vpy_ctx, vpy_what) < 0) { Py_DECREF(vpy_seq); return -1; }
        }
    }
    Py_DECREF(vpy_seq);
    vpy_out->data = vpy_data; vpy_out->len = (int64_t)vpy_n; vpy_out->cap = (int64_t)vpy_n;
    return 0;
}

// C -> Python outputs: always fresh objects copied out of Vanta memory.
static inline PyObject* vpy_list_i64(VVec_i64 vpy_v) {
    PyObject* vpy_l = PyList_New(vpy_v.len);
    if (!vpy_l) return NULL;
    for (int64_t vpy_i = 0; vpy_i < vpy_v.len; vpy_i++) {
        PyObject* vpy_o = PyLong_FromLongLong(vpy_v.data[vpy_i]);
        if (!vpy_o) { Py_DECREF(vpy_l); return NULL; }
        PyList_SET_ITEM(vpy_l, vpy_i, vpy_o);
    }
    return vpy_l;
}
static inline PyObject* vpy_list_f64(VVec_f64 vpy_v) {
    PyObject* vpy_l = PyList_New(vpy_v.len);
    if (!vpy_l) return NULL;
    for (int64_t vpy_i = 0; vpy_i < vpy_v.len; vpy_i++) {
        PyObject* vpy_o = PyFloat_FromDouble(vpy_v.data[vpy_i]);
        if (!vpy_o) { Py_DECREF(vpy_l); return NULL; }
        PyList_SET_ITEM(vpy_l, vpy_i, vpy_o);
    }
    return vpy_l;
}
static inline PyObject* vpy_list_bool(VVec_bool vpy_v) {
    PyObject* vpy_l = PyList_New(vpy_v.len);
    if (!vpy_l) return NULL;
    for (int64_t vpy_i = 0; vpy_i < vpy_v.len; vpy_i++) {
        PyObject* vpy_o = PyBool_FromLong(vpy_v.data[vpy_i] ? 1 : 0);
        if (!vpy_o) { Py_DECREF(vpy_l); return NULL; }
        PyList_SET_ITEM(vpy_l, vpy_i, vpy_o);
    }
    return vpy_l;
}
static inline PyObject* vpy_list_str(VVec_str vpy_v) {
    PyObject* vpy_l = PyList_New(vpy_v.len);
    if (!vpy_l) return NULL;
    for (int64_t vpy_i = 0; vpy_i < vpy_v.len; vpy_i++) {
        PyObject* vpy_o = vpy_unicode_from_vstr(vpy_v.data[vpy_i]);
        if (!vpy_o) { Py_DECREF(vpy_l); return NULL; }
        PyList_SET_ITEM(vpy_l, vpy_i, vpy_o);
    }
    return vpy_l;
}
static inline PyObject* vpy_make_array(const char* vpy_code, const void* vpy_data, int64_t vpy_nbytes) {
    PyObject* vpy_bytes = PyBytes_FromStringAndSize(vpy_nbytes > 0 ? (const char*)vpy_data : "", (Py_ssize_t)vpy_nbytes);
    if (!vpy_bytes) return NULL;
    PyObject* vpy_mod = PyImport_ImportModule("array");
    if (!vpy_mod) { Py_DECREF(vpy_bytes); return NULL; }
    PyObject* vpy_ctor = PyObject_GetAttrString(vpy_mod, "array");
    Py_DECREF(vpy_mod);
    if (!vpy_ctor) { Py_DECREF(vpy_bytes); return NULL; }
    PyObject* vpy_o = PyObject_CallFunction(vpy_ctor, "sO", vpy_code, vpy_bytes);
    Py_DECREF(vpy_ctor); Py_DECREF(vpy_bytes);
    return vpy_o;
}
static inline PyObject* vpy_array_f64(VVec_f64 vpy_v) { return vpy_make_array("d", vpy_v.data, vpy_v.len * 8); }
static inline PyObject* vpy_array_i64(VVec_i64 vpy_v) { return vpy_make_array("q", vpy_v.data, vpy_v.len * 8); }
static inline PyObject* vpy_array_u8(VVec_u8 vpy_v) { return vpy_make_array("B", vpy_v.data, vpy_v.len); }

`
