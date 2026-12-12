// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

type dbgQuit struct{}

// cmdDebug launches Vanta's built-in interactive source-level step debugger.
func CmdDebug(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprint(stderr, "vanta debug: missing file\n\nUsage: vanta debug <file.vt> [args...]\n")
		return 2
	}
	file := args[0]
	progArgs := args[1:]
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta debug:", err)
		return 1
	}
	src := string(data)
	lines := strings.Split(src, "\n")
	prog, err := ParseSource(src, file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), src))
		return 1
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, src))
		}
		return 1
	}

	breakpoints := map[int]bool{}
	mode := "step" // "step", "next", "continue"
	nextDepth := int64(0)
	scanner := bufio.NewScanner(stdin)

	fmt.Fprintf(stdout, "Vanta Debugger — %s (type 'help' for commands)\n", file)

	it := NewInterpreter(stdout, stderr, stdin, progArgs)
	it.CurDir = FileDirOf(file)

	printLine := func(line int) {
		if line >= 1 && line <= len(lines) {
			fmt.Fprintf(stdout, "=> %4d | %s\n", line, lines[line-1])
		}
	}

	it.stepHook = func(st Stmt, env *Env) {
		// Skip pure declarations (fn/struct/enum/impl/import) so stepping hits executable statements
		switch st.(type) {
		case *FnDecl, *StructDecl, *EnumDecl, *ImplDecl, *InterfaceDecl, *ImportStmt:
			return
		}
		sp := st.GetSpan()
		line := sp.Line
		curDepth := it.depth.Load()
		shouldStop := false
		if breakpoints[line] {
			shouldStop = true
		} else if mode == "step" {
			shouldStop = true
		} else if mode == "next" && curDepth <= nextDepth {
			shouldStop = true
		}
		if !shouldStop {
			return
		}
		printLine(line)
		for {
			fmt.Fprint(stdout, "(vdb) ")
			if !scanner.Scan() {
				mode = "continue"
				return
			}
			cmdLine := strings.TrimSpace(scanner.Text())
			if cmdLine == "" {
				continue
			}
			parts := strings.Fields(cmdLine)
			cmd := parts[0]
			switch cmd {
			case "s", "step":
				mode = "step"
				return
			case "n", "next":
				mode = "next"
				nextDepth = curDepth
				return
			case "c", "continue":
				mode = "continue"
				return
			case "b", "break":
				if len(parts) < 2 {
					fmt.Fprintln(stdout, "usage: break <line>")
					continue
				}
				ln, perr := strconv.Atoi(parts[1])
				if perr != nil || ln < 1 || ln > len(lines) {
					fmt.Fprintf(stdout, "invalid line: %s\n", parts[1])
					continue
				}
				breakpoints[ln] = true
				fmt.Fprintf(stdout, "breakpoint set at %s:%d\n", file, ln)
			case "d", "delete":
				if len(parts) < 2 {
					fmt.Fprintln(stdout, "usage: delete <line>")
					continue
				}
				ln, _ := strconv.Atoi(parts[1])
				delete(breakpoints, ln)
				fmt.Fprintf(stdout, "breakpoint removed at line %d\n", ln)
			case "l", "list":
				lo := line - 3
				if lo < 1 {
					lo = 1
				}
				hi := line + 3
				if hi > len(lines) {
					hi = len(lines)
				}
				for i := lo; i <= hi; i++ {
					mark := "  "
					if i == line {
						mark = "=>"
					} else if breakpoints[i] {
						mark = "* "
					}
					fmt.Fprintf(stdout, "%s %4d | %s\n", mark, i, lines[i-1])
				}
			case "locals":
				snap := env.Snapshot()
				var names []string
				for k := range snap {
					names = append(names, k)
				}
				sort.Strings(names)
				for _, k := range names {
					fmt.Fprintf(stdout, "  %s = %s\n", k, VantaStr(snap[k]))
				}
			case "p", "print":
				exprSrc := strings.TrimSpace(strings.TrimPrefix(cmdLine, cmd))
				if exprSrc == "" {
					fmt.Fprintln(stdout, "usage: print <expr>")
					continue
				}
				ep, perr := ParseSource(exprSrc, "<vdb>")
				if perr != nil || len(ep) == 0 {
					fmt.Fprintf(stdout, "parse error: %v\n", perr)
					continue
				}
				if es, ok := ep[0].(*ExprStmt); ok {
					savedHook := it.stepHook
					it.stepHook = nil
					func() {
						defer func() {
							if r := recover(); r != nil {
								fmt.Fprintf(stdout, "eval error: %v\n", r)
							}
							it.stepHook = savedHook
						}()
						v := it.evalExpr(es.Expr, env)
						fmt.Fprintf(stdout, "%s\n", VantaStr(v))
					}()
				}
			case "bt", "backtrace":
				it.callMu.Lock()
				frames := append([]string(nil), it.callStack...)
				it.callMu.Unlock()
				if len(frames) == 0 {
					fmt.Fprintf(stdout, "  #0 <top-level> (%s:%d)\n", file, line)
				} else {
					for i := len(frames) - 1; i >= 0; i-- {
						fmt.Fprintf(stdout, "  #%d %s\n", len(frames)-1-i, frames[i])
					}
				}
			case "h", "help":
				fmt.Fprintln(stdout, "Commands: step(s), next(n), continue(c), break(b) <line>, delete(d) <line>, list(l), locals, print(p) <expr>, bt, quit(q)")
			case "q", "quit":
				panic(dbgQuit{})
			default:
				fmt.Fprintf(stdout, "unknown command %q (type 'help')\n", cmd)
			}
		}
	}

	quit := false
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(dbgQuit); ok {
					quit = true
					return
				}
				panic(r)
			}
		}()
		runErr = it.Run(prog, file)
	}()
	if quit {
		fmt.Fprintln(stdout, "debugger exited.")
		return 0
	}
	if runErr != nil {
		fmt.Fprintln(stderr, FormatErr(runErr))
		return 1
	}
	fmt.Fprintln(stdout, "program finished.")
	return 0
}
