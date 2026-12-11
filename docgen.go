// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ---------------------------------------------------------------------------
// `vanta docgen`: machine-readable language knowledge (P0).
//
// Single source of truth: the checker's own registries
// (builtinCheckSigs, stdlibModuleType, builtinMemberNames/methodTypeOn,
// mutatingMethods/builtinMutates in checker.go, and the VANTA code table
// in diag.go). `vanta docgen [dir]` (re)writes docs/stdlib.json,
// docs/diagnostics.json, docs/capabilities.json and docs/examples.jsonl;
// docgen_test.go fails if the committed files drift from this generator.
//
// Backend support values are booleans per backend. Exceptions that the
// capability matrix records as partial (◐) collapse to true/false with
// the caveat spelled out in the record's "notes" field.
// ---------------------------------------------------------------------------

var docgenBackends = []string{"interp", "vm", "native", "opt", "freestanding"}

func allBackends() map[string]bool {
	m := map[string]bool{}
	for _, b := range docgenBackends {
		m[b] = true
	}
	return m
}

type docgenParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Variadic bool   `json:"variadic,omitempty"`
}

type stdlibRecord struct {
	Name            string          `json:"name"`
	Qualified       string          `json:"qualified"`
	Kind            string          `json:"kind"` // global-function|global-value|module-function|module-value|method|field
	Module          string          `json:"module,omitempty"`
	Receiver        string          `json:"receiver,omitempty"`
	Signature       string          `json:"signature"`
	Params          []docgenParam   `json:"params"`
	Return          string          `json:"return"`
	Variadic        bool            `json:"variadic,omitempty"`
	MutatesReceiver bool            `json:"mutatesReceiver,omitempty"`
	Effects         []string        `json:"effects"`
	ExampleRef      string          `json:"exampleRef,omitempty"`
	Backends        map[string]bool `json:"backends"`
	Notes           string          `json:"notes,omitempty"`
}

// paramNames gives readable parameter names for well-known signatures;
// anything else gets arg1..argN. The types always come from the checker.
var paramNames = map[string][]string{
	"print": {"values"}, "eprint": {"values"},
	"len": {"x"}, "str": {"x"}, "int": {"x"}, "float": {"x"}, "bool": {"x"},
	"type": {"x"}, "abs": {"x"}, "copy": {"x"}, "dbg": {"x"},
	"bigint": {"x"}, "decimal": {"x"},
	"int8": {"x"}, "int16": {"x"}, "int32": {"x"}, "int64": {"x"},
	"uint8": {"x"}, "uint16": {"x"}, "uint32": {"x"}, "uint64": {"x"},
	"wrapping_add": {"a", "b"}, "wrapping_sub": {"a", "b"}, "wrapping_mul": {"a", "b"},
	"min": {"values"}, "max": {"values"}, "sum": {"xs"}, "set": {"values"},
	"map": {"xs", "f"}, "filter": {"xs", "f"}, "reduce": {"xs", "f", "init"},
	"sorted": {"xs"}, "keys": {"m"}, "values": {"m"}, "enumerate": {"xs"},
	"zip": {"a", "b"}, "contains": {"xs", "v"}, "push": {"xs", "v"}, "pop": {"xs"},
	"join": {"xs", "sep"}, "split": {"s", "sep"}, "exit": {"code"},
	"assert": {"cond", "msg"}, "assert_eq": {"got", "want", "msg"}, "assert_ne": {"got", "want", "msg"},
	"input": {"prompt"}, "memo_stats": {"f"}, "memo_clear": {"f"},
	"cptr": {"addr"},
	"some": {"v"}, "Some": {"v"}, "ok": {"v"}, "Ok": {"v"}, "err": {"e"}, "Err": {"e"},
	"range": {"a", "b"},
}

// backendsFor returns the support map for a record, applying the
// documented backend gaps (docs/capability-matrix.md, AGENTS.md pitfalls).
func backendsFor(qualified string) map[string]bool {
	m := allBackends()
	switch qualified {
	case "keys", "values", "split", "pop", "bool":
		m["opt"] = false
		m["freestanding"] = false
	case "random.choice", "random.shuffle":
		m["opt"] = false
		m["freestanding"] = false
	case "math.pow":
		// Checker declares pow with 1 parameter: checked calls are
		// rejected on every backend (runtime works under --no-check).
		for _, b := range docgenBackends {
			m[b] = false
		}
	case "bigint", "decimal":
		m["freestanding"] = false
	}
	if strings.HasPrefix(qualified, "json.") || strings.HasPrefix(qualified, "net.") ||
		strings.HasPrefix(qualified, "http.") || strings.HasPrefix(qualified, "re.") ||
		strings.HasPrefix(qualified, "crypto.") || strings.HasPrefix(qualified, "url.") ||
		strings.HasPrefix(qualified, "datetime.") || strings.HasPrefix(qualified, "strings.") {
		m["freestanding"] = false
	}
	return m
}

func notesFor(qualified, kind string) string {
	switch qualified {
	case "keys", "values":
		return "Free form missing in --opt (undefined variable); use m.keys()/m.values()."
	case "split":
		return "Free form missing in --opt; use s.split(sep)."
	case "pop":
		return "Free form missing in --opt; use xs.pop(). Needs let mut xs."
	case "bool":
		return "Free form missing in --opt."
	case "random.choice", "random.shuffle":
		return "Unsupported in --opt (not yet supported in --opt (use --native)); plain vanta build falls back."
	case "math.pow":
		return "Checker declares 1 parameter and rejects checked calls on all backends; use the ** operator (2.0 ** 10.0)."
	case "len":
		return "Free len(set) throws on interp/VM but works on native/opt; use s.len() everywhere."
	case "push":
		return "Needs a let mut list."
	case "range":
		return "range(a, b) builds a list; a..b / a..=b ranges in loops do not."
	case "join":
		return "join(list, sep); the inverse is split(s, sep)."
	case "simd.backend":
		return "Backend-dependent value (go-runtime/native-go/llvm-simd); informational only."
	}
	return ""
}

// effectsFor derives observable effects. Mutating-receiver effects come
// from the checker's mutatingMethods/builtinMutates registries; the
// module-level classes below are the only other statically derivable
// effects (stdout, filesystem, network, subprocess, environment, time,
// randomness). Everything else has no derivable effect and reports [].
func effectsFor(rec *stdlibRecord) []string {
	var eff []string
	if rec.MutatesReceiver {
		eff = append(eff, "mutates-receiver")
	}
	q := rec.Qualified
	switch {
	case q == "print" || q == "eprint" || q == "dbg" || q == "io.print" || q == "io.eprint":
		eff = append(eff, "writes-stdout")
	case q == "exit" || q == "os.exit":
		eff = append(eff, "terminates-process")
	case q == "input" || q == "io.readline":
		eff = append(eff, "reads-stdin")
	case q == "io.read_file" || q == "os.list_dir" || q == "os.exists" || q == "os.is_dir":
		eff = append(eff, "reads-filesystem")
	case q == "io.write_file" || q == "os.mkdir_all" || q == "os.remove":
		eff = append(eff, "writes-filesystem")
	case strings.HasPrefix(q, "net.") || strings.HasPrefix(q, "http."):
		eff = append(eff, "network")
	case strings.HasPrefix(q, "proc."):
		eff = append(eff, "spawns-subprocess")
	case q == "os.getenv" || q == "os.env" || q == "os.cwd":
		eff = append(eff, "reads-environment")
	case q == "time.now" || q == "time.time" || q == "time.sleep" || q == "datetime.now":
		eff = append(eff, "reads-clock")
	case strings.HasPrefix(q, "random."):
		eff = append(eff, "uses-randomness")
	case q == "crypto.random_bytes":
		eff = append(eff, "uses-randomness")
	}
	if eff == nil {
		eff = []string{}
	}
	sort.Strings(eff)
	return eff
}

func paramsOf(name string, ft *VType) []docgenParam {
	if ft == nil || ft.Kind != "fn" || len(ft.Params) == 0 {
		return []docgenParam{}
	}
	names := paramNames[name]
	out := make([]docgenParam, len(ft.Params))
	for i, p := range ft.Params {
		nm := fmt.Sprintf("arg%d", i+1)
		if i < len(names) {
			nm = names[i]
		}
		prm := docgenParam{Name: nm, Type: p.String()}
		if ft.Variadic && i == len(ft.Params)-1 {
			prm.Variadic = true
		}
		out[i] = prm
	}
	return out
}

func signatureOf(name string, ft *VType) string {
	if ft == nil || ft.Kind != "fn" {
		if ft == nil {
			return name
		}
		return name + ": " + ft.String()
	}
	var ps []string
	for _, p := range paramsOf(name, ft) {
		s := p.Type
		if p.Variadic {
			s += "..."
		}
		ps = append(ps, s)
	}
	return fmt.Sprintf("%s(%s) -> %s", name, strings.Join(ps, ", "), ft.Ret.String())
}

// receiverSamples gives a representative receiver type per kind so that
// methodTypeOn (checker.go) can derive each method signature.
func receiverSamples() map[string]*VType {
	return map[string]*VType{
		"list":          listOf(tInt),
		"chan":          chanOf(tInt),
		"string":        tString,
		"map":           mapOf(tString, tInt),
		"option":        optionOf(tInt),
		"result":        resultOf(tInt, tString),
		"set":           {Kind: "set", Elem: tInt},
		"regex":         {Kind: "regex"},
		"fiber":         {Kind: "fiber", Elem: tInt},
		"listener":      {Kind: "listener"},
		"conn":          {Kind: "conn"},
		"http-server":   {Kind: "http-server"},
		"http-request":  {Kind: "http-request"},
		"http-response": {Kind: "http-response"},
		"generator":     {Kind: "generator", Elem: tInt},
		"bigint":        {Kind: "bigint"},
		"decimal":       {Kind: "decimal"},
		"arena":         {Kind: "arena"},
		"rawptr":        {Kind: "rawptr"},
		"rawbuf":        {Kind: "rawbuf"},
		"fixedarray":    {Kind: "fixedarray", Elem: tInt, Len: 3},
		"array":         {Kind: "array", Name: "i64"},
		"datetime":      {Kind: "datetime"},
	}
}

// methodReceiverKinds is the receiver-kind set of builtinMemberNames
// (checker.go). docgen_test.go re-derives it from checker.go source so
// a new kind there cannot silently miss a record.
var methodReceiverKinds = []string{
	"list", "chan", "string", "map", "option", "result", "set", "regex",
	"fiber", "listener", "conn", "http-server", "generator", "bigint",
	"decimal", "arena", "rawptr", "rawbuf", "fixedarray", "array",
	"datetime", "http-request", "http-response",
}

var methodExampleRefs = map[string]string{
	"list.push": "collections", "list.pop": "collections", "list.map": "collections",
	"list.filter": "collections", "list.sorted": "collections",
	"string.split": "strings-methods", "string.upper": "strings-methods",
	"map.get": "collections", "map.keys": "collections",
	"option.unwrap": "options", "option.map": "options",
	"set.add": "collections", "set.union": "collections",
	"regex.find": "re-module", "regex.match": "re-module",
	"fiber.join": "fibers-channels", "chan.close": "fibers-channels",
	"datetime.format": "datetime-module", "datetime.timestamp": "datetime-module",
}

var globalExampleRefs = map[string]string{
	"print": "global-basics", "len": "global-basics", "str": "global-basics",
	"int": "global-basics", "float": "global-basics", "bool": "global-basics",
	"type": "global-basics", "abs": "global-basics", "min": "global-basics",
	"max": "global-basics", "sum": "collections", "range": "collections",
	"map": "collections", "filter": "collections", "reduce": "collections",
	"sorted": "collections", "enumerate": "collections", "zip": "collections",
	"contains": "collections", "set": "collections", "copy": "collections",
	"bigint": "numeric-checked", "decimal": "numeric-checked",
	"wrapping_add": "numeric-checked",
	"some":         "options", "Some": "options",
}

var moduleExampleRefs = map[string]string{
	"math.sqrt": "math-module", "math.floor": "math-module",
	"strings.upper": "math-module", "strings.split": "math-module",
	"json.parse": "json-module", "json.stringify": "json-module",
	"os.basename": "os-io", "io.read_file": "os-io", "io.write_file": "os-io",
	"time.now": "time-random", "time.sleep": "time-random",
	"random.randint": "time-random", "random.seed": "time-random",
	"re.compile": "re-module", "re.match": "re-module", "re.find": "re-module",
	"re.replace":   "re-module",
	"datetime.now": "datetime-module", "datetime.parse": "datetime-module",
	"array.i64": "array-raw-arena", "raw.alloc": "array-raw-arena",
	"arena.new":         "array-raw-arena",
	"crypto.sha256_hex": "crypto-url-proc", "url.parse": "crypto-url-proc",
	"proc.run_shell": "crypto-url-proc",
	"simd.f64x4":     "simd-kernels", "simd.dot": "simd-kernels", "simd.backend": "simd-kernels",
	"net.listen": "net-http-loopback", "http.listen": "net-http-loopback",
	"http.get": "net-http-loopback",
}

// generateStdlibRecords builds the searchable API records from the
// checker registries. Output order is deterministic.
func generateStdlibRecords() []stdlibRecord {
	var recs []stdlibRecord
	add := func(r stdlibRecord) {
		if r.Params == nil {
			r.Params = []docgenParam{}
		}
		if r.Backends == nil {
			r.Backends = backendsFor(r.Qualified)
		}
		r.Notes = notesFor(r.Qualified, r.Kind)
		r.Effects = effectsFor(&r)
		recs = append(recs, r)
	}

	// Globals from builtinCheckSigs (checker.go init).
	names := make([]string, 0, len(builtinCheckSigs))
	for n := range builtinCheckSigs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ft := builtinCheckSigs[n]
		if ft.Kind == "fn" {
			add(stdlibRecord{
				Name: n, Qualified: n, Kind: "global-function",
				Signature: signatureOf(n, ft), Params: paramsOf(n, ft),
				Return: ft.Ret.String(), Variadic: ft.Variadic,
				ExampleRef: globalExampleRefs[n],
			})
		} else {
			add(stdlibRecord{
				Name: n, Qualified: n, Kind: "global-value",
				Signature: n + ": " + ft.String(), Return: ft.String(),
			})
		}
	}

	// Option/result constructors: special-cased in the checker
	// (checkCall, checker.go), not in builtinCheckSigs.
	for _, n := range []string{"some", "Some", "ok", "Ok", "err", "Err"} {
		vn := "v"
		if n == "err" || n == "Err" {
			vn = "e"
		}
		ft := fnType([]*VType{tAny}, tAny)
		add(stdlibRecord{
			Name: n, Qualified: n, Kind: "global-function",
			Signature: fmt.Sprintf("%s(%s) -> %s", n, vn, map[string]string{
				"some": "T?", "Some": "T?", "ok": "Result<T, any>", "Ok": "Result<T, any>",
				"err": "Result<any, E>", "Err": "Result<any, E>",
			}[n]),
			Params:     []docgenParam{{Name: vn, Type: "any"}},
			Return:     map[string]string{"some": "T?", "Some": "T?", "ok": "Result<T, any>", "Ok": "Result<T, any>", "err": "Result<any, E>", "Err": "Result<any, E>"}[n],
			ExampleRef: globalExampleRefs[n],
		})
		_ = ft
	}

	// Modules from stdlibModuleType (checker.go).
	modNames := make([]string, 0, len(stdlibNames))
	for n := range stdlibNames {
		modNames = append(modNames, n)
	}
	sort.Strings(modNames)
	for _, mod := range modNames {
		mt := stdlibModuleType(mod)
		members := make([]string, 0, len(mt.Members))
		for n := range mt.Members {
			members = append(members, n)
		}
		sort.Strings(members)
		for _, n := range members {
			ft := mt.Members[n]
			q := mod + "." + n
			if ft.Kind == "fn" {
				add(stdlibRecord{
					Name: n, Qualified: q, Kind: "module-function", Module: mod,
					Signature: signatureOf(q, ft), Params: paramsOf(n, ft),
					Return: ft.Ret.String(), Variadic: ft.Variadic,
					ExampleRef: moduleExampleRefs[q],
				})
			} else {
				add(stdlibRecord{
					Name: n, Qualified: q, Kind: "module-value", Module: mod,
					Signature: q + ": " + ft.String(), Return: ft.String(),
				})
			}
		}
	}

	// Methods from builtinMemberNames + methodTypeOn (checker.go);
	// mutates-receiver from mutatingMethods/builtinMutates.
	chk := &Checker{}
	samples := receiverSamples()
	for _, kind := range methodReceiverKinds {
		rt := samples[kind]
		for _, n := range builtinMemberNames(kind) {
			q := kind + "." + n
			ft := chk.methodTypeOn(rt, n)
			rec := stdlibRecord{
				Name: n, Qualified: q, Kind: "method", Receiver: kind,
				ExampleRef: methodExampleRefs[q],
			}
			if ft != nil && ft.Kind == "fn" {
				rec.Params = paramsOf(n, ft)
				rec.Return = ft.Ret.String()
				rec.Variadic = ft.Variadic
				ps := make([]string, len(rec.Params))
				for i, p := range rec.Params {
					s := p.Type
					if p.Variadic {
						s += "..."
					}
					ps[i] = s
				}
				rec.Signature = fmt.Sprintf("%s.%s(%s) -> %s", kind, n, strings.Join(ps, ", "), ft.Ret.String())
			} else {
				// Field (http-request/http-response members) or a
				// member the checker resolves dynamically: no
				// callable signature is derivable here.
				rec.Kind = "field"
				rec.Signature = q
				rec.Return = "any"
				rec.Notes = "field access (no callable signature in methodTypeOn)"
			}
			if builtinMutates(rt, n) || mutatingMethods[n] {
				rec.MutatesReceiver = true
			}
			// Preserve the field note above notesFor.
			note := rec.Notes
			add(rec)
			if note != "" {
				recs[len(recs)-1].Notes = note
			}
		}
	}

	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].Qualified != recs[j].Qualified {
			return recs[i].Qualified < recs[j].Qualified
		}
		return recs[i].Kind < recs[j].Kind
	})
	return recs
}

type stdlibDoc struct {
	Schema      string         `json:"schema"`
	Generated   string         `json:"generatedFrom"`
	Backends    []string       `json:"backends"`
	Conventions string         `json:"conventions"`
	Records     []stdlibRecord `json:"records"`
}

func generateStdlibJSON() ([]byte, error) {
	doc := stdlibDoc{
		Schema:    "vanta-stdlib/1",
		Generated: "checker.go registries: builtinCheckSigs, stdlibModuleType, builtinMemberNames/methodTypeOn, mutatingMethods/builtinMutates (via vanta docgen)",
		Backends:  docgenBackends,
		Conventions: "backends maps each backend (interp|vm|native|opt|freestanding) to supported=true/false; " +
			"partial (◐) capability-matrix cells collapse to a boolean with the caveat in notes. " +
			"effects lists only statically derivable effects ([] when none is derivable); " +
			"exampleRef is an examples.jsonl id or docs/api.md when no snippet was curated.",
		Records: generateStdlibRecords(),
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ---------------------------------------------------------------------------
// Diagnostics catalog (docs/diagnostics.json), from the VANTA code table
// in diag.go. fixable=true only where fix.go produces machine-applicable
// patches: VANTA006 (did-you-mean method/member rename), VANTA010
// (did-you-mean variable rename), VANTA012 (insert ` mut` after let).
// ---------------------------------------------------------------------------

type diagRecord struct {
	Code     string `json:"code"`
	Title    string `json:"title"`
	Category string `json:"category"`
	Fixable  bool   `json:"fixable"`
}

var diagCatalog = []diagRecord{
	{"VANTA001", "type mismatch", "type", false},
	{"VANTA002", "expected/got mismatch", "type", false},
	{"VANTA003", "arity mismatch", "arity", false},
	{"VANTA004", "missing return", "flow", false},
	{"VANTA005", "non-exhaustive match", "patterns", false},
	{"VANTA006", "no field/method/member", "members", true},
	{"VANTA007", "invalid target/op", "target", false},
	{"VANTA010", "undefined variable", "name", true},
	{"VANTA011", "unknown type", "name", false},
	{"VANTA012", "immutable assignment", "ownership", true},
	{"VANTA013", "break/continue/return outside loop/function", "flow", false},
	{"VANTA020", "static bounds violation", "proof", false},
	{"VANTA021", "static contract violation", "proof", false},
	{"VANTA030", "parse error", "parse", false},
	{"VANTA040", "borrow conflict", "borrow", false},
	{"VANTA041", "move/ownership", "ownership", false},
	{"VANTA042", "arena lifetime", "arena", false},
	{"VANTA050", "unsafe-block gating", "unsafe", false},
	{"VANTA060", "import/module error", "module", false},
	{"VANTA070", "runtime error", "runtime", false},
	{"VANTA071", "test failure", "test", false},
	{"VANTA080", "usage error", "usage", false},
	{"VANTA081", "I/O error", "io", false},
	{"VANTA090", "unsupported backend feature", "backend", false},
	{"VANTA091", "toolchain failure", "toolchain", false},
	{"VANTA092", "permission denied (sandbox/manifest)", "permission", false},
	{"VANTA099", "generic compile error", "generic", false},
}

type diagDoc struct {
	Schema      string       `json:"schema"`
	Generated   string       `json:"generatedFrom"`
	Conventions string       `json:"conventions"`
	Records     []diagRecord `json:"records"`
}

func generateDiagnosticsJSON() ([]byte, error) {
	recs := append([]diagRecord{}, diagCatalog...)
	sort.Slice(recs, func(i, j int) bool { return recs[i].Code < recs[j].Code })
	doc := diagDoc{
		Schema:    "vanta-diagnostics-catalog/1",
		Generated: "diag.go VANTA code table (vanta-diagnostics/1); fixable derived from fix.go machine-applicable patches (via vanta docgen)",
		Conventions: "code is stable and never renumbered (append only, diag.go). fixable=true means `vanta fix` can emit a " +
			"machine-applicable patch for this class in some cases (verified-source edits only); false means review-required.",
		Records: recs,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ---------------------------------------------------------------------------
// vanta docgen CLI
// ---------------------------------------------------------------------------

func cmdDocGen(args []string, stdout, stderr io.Writer) int {
	outDir := "docs"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" || a == "help" {
			fmt.Fprintln(stdout, "Usage: vanta docgen [outdir]\nRegenerate docs/stdlib.json, docs/diagnostics.json,\ndocs/capabilities.json and docs/examples.jsonl from the checker registries.")
			return 0
		}
		if strings.HasPrefix(a, "-") {
			fmt.Fprintf(stderr, "vanta docgen: unknown flag %q\n\nUsage: vanta docgen [outdir]\n", a)
			return 2
		}
		outDir = a
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		fmt.Fprintln(stderr, "vanta docgen:", err)
		return 1
	}
	files := []struct {
		name string
		gen  func() ([]byte, error)
	}{
		{"stdlib.json", generateStdlibJSON},
		{"diagnostics.json", generateDiagnosticsJSON},
		{"capabilities.json", generateCapabilitiesJSON},
		{"examples.jsonl", generateExamplesJSONL},
	}
	for _, f := range files {
		b, err := f.gen()
		if err != nil {
			fmt.Fprintln(stderr, "vanta docgen:", err)
			return 1
		}
		p := filepath.Join(outDir, f.name)
		if err := os.WriteFile(p, b, 0644); err != nil {
			fmt.Fprintln(stderr, "vanta docgen:", err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %s\n", p)
	}
	return 0
}
