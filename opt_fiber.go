// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"strings"
)

// --opt code generation for spawn, fibers and typed channels. The runtime they
// call (scheduler, context switch, channels) is optFiberRuntime in
// opt_rt_fiber.go; opt_codegen.go only dispatches here.
//
//   - chan<T> is a VChan* (one shared channel, like every other backend);
//     values move through it by memcpy, so sending a value moves it (a
//     destructor runs once, in whichever fiber ends up owning it).
//   - fiber<T> is a VFiber*; the fiber writes its result into a buffer the
//     handle owns and join() reads it back (or raises the fiber's error).
//   - spawn { body } compiles the body like a closure with no parameters:
//     captured variables are copied into a heap environment the fiber frees
//     when it finishes.
//   - A program that uses any of these runs its main body as the first fiber
//     of the scheduler (see vrt_sched_main).

func (g *optCodegen) fiberCheckMode(span Span) {
	if g.opts.Freestanding {
		g.fail(span, "fibers and channels are not supported in --freestanding mode")
	}
	if g.opts.Lib {
		g.fail(span, "fibers and channels are not supported in a --lib build")
	}
	g.usesFibers = true
}

// fiberCType is cType for the chan and fiber kinds.
func (g *optCodegen) fiberCType(t *VType, span Span) string {
	g.fiberCheckMode(span)
	if t.Kind == "chan" {
		if t.Elem == nil || t.Elem.Kind == "any" || t.Elem.Kind == "typevar" {
			g.fail(span, "channel element type is unknown in --opt (create it as chan<T>(n))")
		}
		g.cType(t.Elem, span)
		return "VChan*"
	}
	return "VFiber*"
}

// chanElem returns the element type and C type of a channel-typed expression.
func (g *optCodegen) chanElem(e Expr, span Span) (*VType, string) {
	ct := g.typeOf(e)
	if ct != nil && ct.Kind == "ref" {
		ct = ct.Elem
	}
	if ct == nil || ct.Kind != "chan" {
		g.fail(span, "expected a channel, got %s", ct)
	}
	g.fiberCType(ct, span)
	return ct.Elem, g.cType(ct.Elem, span)
}

// chanExpr evaluates a channel expression once into a temporary.
func (g *optCodegen) chanExpr(e Expr) string {
	code := g.genExpr(e)
	if t := g.typeOf(e); t != nil && t.Kind == "ref" {
		code = "(*(" + code + "))"
	}
	if optPure(e) {
		return code
	}
	tmp := g.temp()
	g.emit(fmt.Sprintf("    VChan* %s = %s;", tmp, code))
	return tmp
}

// genMakeChan: chan<T>(cap) / chan[T](cap).
func (g *optCodegen) genMakeChan(ex *CallExpr, span Span) string {
	ct := g.typeOf(ex)
	if ct == nil || ct.Kind != "chan" {
		g.fail(span, "channel element type is unknown in --opt (create it as chan<T>(n))")
	}
	g.fiberCType(ct, span)
	capC := "0LL"
	if len(ex.Args) > 0 {
		capC = g.genExprAs(ex.Args[0], tInt, span)
	}
	return fmt.Sprintf("vrt_chan_new((int64_t)sizeof(%s), %s)", g.cType(ct.Elem, span), capC)
}

// genSend: ch <- v (a statement; the value is moved into the channel).
func (g *optCodegen) genSend(ex *BinaryExpr, span Span) string {
	elemT, elemC := g.chanElem(ex.Left, span)
	ch := g.chanExpr(ex.Left)
	val := g.genExprAs(ex.Right, elemT, span)
	g.markMoved(ex.Right)
	tmp := g.temp()
	g.emit(fmt.Sprintf("    { %s %s = %s; vrt_chan_send(%s, &%s); }", elemC, tmp, val, ch, tmp))
	return ""
}

// genRecv: <-ch.
func (g *optCodegen) genRecv(ex *RecvExpr, span Span) string {
	_, elemC := g.chanElem(ex.Ch, span)
	ch := g.chanExpr(ex.Ch)
	tmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s; vrt_chan_recv_val(%s, &%s);", elemC, tmp, ch, tmp))
	return tmp
}

// genChanFor: for v in ch { ... } receives until ch is closed and drained.
func (g *optCodegen) genChanFor(d *ForStmt, span Span) {
	elemT, elemC := g.chanElem(d.Iter, span)
	ch := g.chanExpr(d.Iter)
	cTmp, vTmp := g.temp(), g.temp()
	g.emit(fmt.Sprintf("    { VChan* %s = %s; %s %s;", cTmp, ch, elemC, vTmp))
	g.emit(fmt.Sprintf("    while (vrt_chan_recv(%s, &%s)) {", cTmp, vTmp))
	g.genLoopBody(d.Body, func() {
		if d.Var == "_" {
			return
		}
		cn := cIdent(d.Var)
		if g.boxLocals[d.Var] {
			g.emit(fmt.Sprintf("        %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s;", elemC, cn, elemC, elemC, cn, vTmp))
			g.defineVar(d.Var, &optVar{cName: cn, typ: elemT, boxed: true})
		} else {
			g.emit(fmt.Sprintf("        %s %s = %s;", elemC, cn, vTmp))
			g.defineVar(d.Var, &optVar{cName: cn, typ: elemT})
		}
	})
	g.emit("    } }")
}

// fiberResultType is the C-level result of a fiber type: its result type, or
// void when the spawn body produces no value or its type is unknown (an
// unannotated call as the body's last expression). Joining such a fiber
// yields none; using that as a value of another type fails in the code that
// uses it, which asks for a type annotation.
func (g *optCodegen) fiberResultType(ft *VType, span Span) *VType {
	if ft != nil && ft.Kind == "ref" {
		ft = ft.Elem
	}
	if ft == nil || ft.Kind != "fiber" || ft.Elem == nil {
		return tVoid
	}
	switch ft.Elem.Kind {
	case "void", "none", "any", "typevar":
		return tVoid
	}
	return ft.Elem
}

// genSpawn: spawn { body } -> a fiber handle. A spawn whose handle is
// discarded is detached: the runtime frees it when the fiber finishes.
func (g *optCodegen) genSpawn(ex *SpawnExpr, detached bool) string {
	span := ex.GetSpan()
	g.fiberCheckMode(span)
	resT := g.fiberResultType(g.typeOf(ex), span)
	g.lamSeq++
	cName := fmt.Sprintf("v_spawn_%d", g.lamSeq)
	sig := fnType(nil, resT)
	retC := g.cType(resT, span)
	envStruct, caps, envTmp := g.collectCaptures(nil, ex.Body, "", span)
	// a captured value with a destructor now belongs to the fiber
	for _, c := range caps {
		if !c.boxed && c.typ != nil && c.typ.Kind == "struct" && g.structDrops[c.typ.Name] {
			if v := g.lookupVar(c.name); v != nil {
				v.movedAway = true
			}
		}
	}
	if envTmp == "" {
		envTmp = "NULL"
	}
	bodyName := cName + "__body"
	fmt.Fprintf(&g.fnDecls, "static %s %s(void* __raw);\n", retC, bodyName)
	savedReq, savedEns, savedName := g.curRequires, g.curEnsures, g.curFnName
	g.curRequires, g.curEnsures, g.curFnName = nil, nil, cName
	g.emitFnDefWithCaps(bodyName, nil, sig, ex.Body, span, false, envStruct, caps, "void* __raw", true)
	g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedName

	var b strings.Builder
	fmt.Fprintf(&b, "static void %s(void* __env, void* __res) {\n", cName)
	if resT.Kind == "void" {
		fmt.Fprintf(&b, "    (void)__res;\n    %s(__env);\n", bodyName)
	} else {
		fmt.Fprintf(&b, "    *(%s*)__res = %s(__env);\n", retC, bodyName)
	}
	if envStruct != "" {
		b.WriteString("    free(__env);\n")
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(&g.fnDecls, "static void %s(void* __env, void* __res);\n", cName)
	g.fnDefs.WriteString(b.String())

	size := "0"
	if resT.Kind != "void" {
		size = "sizeof(" + retC + ")"
	}
	return fmt.Sprintf("vrt_spawn(%s, %s, %s, %v)", cName, envTmp, size, detached)
}

// genFiberMethod handles ch.close() and f.join() / await() / wait() / done().
func (g *optCodegen) genFiberMethod(rt *VType, recv string, name string, ex *CallExpr, span Span) string {
	if len(ex.Args) != 0 {
		g.fail(span, ".%s on %s takes no arguments", name, rt)
	}
	if rt.Kind == "chan" {
		if name == "close" {
			return fmt.Sprintf("vrt_chan_close(%s)", recv)
		}
		g.fail(span, "chan has no method '%s'", name)
	}
	switch name {
	case "join", "await", "wait":
		resT := g.fiberResultType(rt, span)
		if resT.Kind == "void" {
			// the value of joining a fiber without a result is none
			g.emit(fmt.Sprintf("    (void)vrt_fiber_join(%s);", recv))
			return fmt.Sprintf("(%s){.some = false}", g.cType(optionOf(tInt), span))
		}
		return fmt.Sprintf("(*(%s*)vrt_fiber_join(%s))", g.cType(resT, span), recv)
	case "done":
		return fmt.Sprintf("vrt_fiber_done(%s)", recv)
	}
	g.fail(span, "fiber has no method '%s'", name)
	return ""
}

// optFiberMain wraps the program body so it runs as the scheduler's first fiber.
// rlimitsC is the sandbox rlimit helper ("" when no sandbox limits apply).
func optFiberMain(mainBody, rlimitsC string) string {
	call := ""
	if rlimitsC != "" {
		call = "    vrt_sandbox_rlimits();\n"
	}
	return rlimitsC + "\nstatic void vrt_main_body(void) {\n" + mainBody + "}\n" +
		"\nint main(int argc, char** argv) {\n    vrt_argc = argc; vrt_argv = argv;\n" + call + "    vrt_sched_main(vrt_main_body);\n}\n"
}

// optTSanArgs are the clang arguments for a test build under ThreadSanitizer
// (VANTA_OPT_TSAN=1). The fiber runtime detects the sanitizer and announces
// every stack switch through its fiber API.
func optTSanArgs(outPath, cFile string) []string {
	return []string{"-g", "-O1", "-std=c11", "-fwrapv", "-ffp-contract=off", "-fsanitize=thread", "-fno-omit-frame-pointer", "-pthread", "-o", outPath, cFile, "-lm"}
}

// optASanArgs are the clang arguments for a test build under AddressSanitizer
// plus UndefinedBehaviorSanitizer (VANTA_OPT_ASAN=1). -fno-sanitize-recover=all
// makes UBSan abort on the first report so a gated test failure is unambiguous.
// ASan and TSan cannot be combined; compileOptArtifact prefers TSan when both
// VANTA_OPT_TSAN and VANTA_OPT_ASAN are set.
func optASanArgs(outPath, cFile string) []string {
	return []string{"-g", "-O1", "-std=c11", "-fwrapv", "-ffp-contract=off", "-fsanitize=address,undefined", "-fno-sanitize-recover=all", "-fno-omit-frame-pointer", "-pthread", "-o", outPath, cFile, "-lm"}
}

// optUBSanArgs are the clang arguments for a test build under
// UndefinedBehaviorSanitizer alone (VANTA_OPT_UBSAN=1). -fwrapv is kept (so
// the runtime's deliberate wrapping arithmetic is not flagged as signed
// overflow); the remaining checks (null, alignment, shift, bounds, invalid
// enum/bool values, ...) still fire and abort via -fno-sanitize-recover=all.
func optUBSanArgs(outPath, cFile string) []string {
	return []string{"-g", "-O1", "-std=c11", "-fwrapv", "-ffp-contract=off", "-fsanitize=undefined", "-fno-sanitize-recover=all", "-fno-omit-frame-pointer", "-pthread", "-o", outPath, cFile, "-lm"}
}

// optSanitizerArgs returns the clang arguments for the sanitizer selected by
// the VANTA_OPT_TSAN / VANTA_OPT_ASAN / VANTA_OPT_UBSAN environment variables
// (in that priority order), or nil when no sanitizer is selected. The retry
// in compileOptArtifact must reuse these arguments: silently falling back to
// a non-sanitized build would make a sanitizer test pass vacuously.
func optSanitizerArgs(outPath, cFile string) []string {
	switch {
	case os.Getenv("VANTA_OPT_TSAN") != "":
		return optTSanArgs(outPath, cFile)
	case os.Getenv("VANTA_OPT_ASAN") != "":
		return optASanArgs(outPath, cFile)
	case os.Getenv("VANTA_OPT_UBSAN") != "":
		return optUBSanArgs(outPath, cFile)
	}
	return nil
}
