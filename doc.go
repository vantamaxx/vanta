// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// cmdDoc generates Markdown documentation from /// doc comments.
func cmdDoc(args []string, stdout, stderr io.Writer) int {
	var outFile string
	var files []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" && i+1 < len(args) {
			outFile = args[i+1]
			i++
			continue
		}
		files = append(files, a)
	}
	if len(files) == 0 {
		entries, err := os.ReadDir(".")
		if err != nil {
			fmt.Fprintln(stderr, "vanta doc:", err)
			return 1
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".vt") && !strings.HasSuffix(e.Name(), "_test.vt") {
				files = append(files, e.Name())
			}
		}
		sort.Strings(files)
	}
	if len(files) == 0 {
		fmt.Fprintln(stderr, "vanta doc: no .vt files found")
		return 1
	}
	var out strings.Builder
	rc := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(stderr, "vanta doc:", err)
			rc = 1
			continue
		}
		if rc2 := renderDoc(file, string(data), &out, stderr); rc2 != 0 {
			rc = rc2
		}
	}
	if outFile != "" {
		if err := os.WriteFile(outFile, []byte(out.String()), 0644); err != nil {
			fmt.Fprintln(stderr, "vanta doc:", err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %s from %d file(s)\n", outFile, len(files))
		return rc
	}
	fmt.Fprint(stdout, out.String())
	return rc
}

func docLinesAbove(lines []string, line int) []string {
	// line is 1-based decl line; collect contiguous /// lines above it.
	var docs []string
	for i := line - 2; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "///") {
			text := strings.TrimPrefix(t, "///")
			text = strings.TrimPrefix(text, " ")
			docs = append([]string{text}, docs...)
			continue
		}
		break
	}
	return docs
}

func renderDoc(file, src string, out *strings.Builder, stderr io.Writer) int {
	prog, err := ParseSource(src, file)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	lines := strings.Split(src, "\n")
	fmt.Fprintf(out, "# %s\n\n", filepath.Base(file))
	// module doc: leading /// block at file top
	var modDocs []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "///") {
			modDocs = append(modDocs, strings.TrimPrefix(strings.TrimPrefix(t, "///"), " "))
			continue
		}
		if t == "" {
			continue
		}
		break
	}
	if len(modDocs) > 0 {
		out.WriteString(strings.Join(modDocs, "\n") + "\n\n")
	}
	pr := &printer{}
	renderDecl := func(name, sig string, docs []string) {
		fmt.Fprintf(out, "## %s\n\n```vanta\n%s\n```\n\n", name, sig)
		if len(docs) > 0 {
			out.WriteString(strings.Join(docs, "\n") + "\n\n")
		}
	}
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			renderDecl(d.Name, pr.FnHeader(d.Name, d.Generics, d.Params, d.RetType), docLinesAbove(lines, d.GetSpan().Line))
		case *StructDecl:
			renderDecl(d.Name, renderStmtText(pr, st), docLinesAbove(lines, d.GetSpan().Line))
		case *InterfaceDecl:
			renderDecl(d.Name, renderStmtText(pr, st), docLinesAbove(lines, d.GetSpan().Line))
		case *ImplDecl:
			for _, m := range d.Methods {
				renderDecl(d.TypeName+"."+m.Name, pr.FnHeader(m.Name, m.Generics, m.Params, m.RetType), docLinesAbove(lines, m.GetSpan().Line))
			}
		}
	}
	out.WriteString("---\n\n")
	return 0
}

func renderStmtText(pr *printer, st Stmt) string {
	pr.Sb.Reset()
	pr.Stmt(st)
	return strings.TrimSpace(pr.Sb.String())
}
