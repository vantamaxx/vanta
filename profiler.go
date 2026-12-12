// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type profStat struct {
	Name    string
	Calls   int64
	TotalNs int64
	SelfNs  int64
}

type profFrame struct {
	name    string
	startNs int64
	childNs int64
}

type chromeTraceEvent struct {
	Name string `json:"name"`
	Cat  string `json:"cat"`
	Ph   string `json:"ph"`
	Ts   int64  `json:"ts"`
	Pid  int    `json:"pid"`
	Tid  int    `json:"tid"`
}

// cmdProfile runs a Vanta program with function-level wall-clock profiling
// and optionally emits a Chrome Trace / Perfetto JSON file (--trace <out.json>).
func cmdProfile(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var file, traceOut string
	var progArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--trace" && i+1 < len(args) {
			traceOut = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--trace=") {
			traceOut = strings.TrimPrefix(a, "--trace=")
			continue
		}
		if file == "" {
			file = a
		} else {
			progArgs = append(progArgs, a)
		}
	}
	if file == "" {
		fmt.Fprint(stderr, "vanta profile: missing file\n\nUsage: vanta profile [--trace out.json] <file.vt> [args...]\n")
		return 2
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "vanta profile:", err)
		return 1
	}
	prog, err := ParseSource(string(data), file)
	if err != nil {
		fmt.Fprintln(stderr, FormatDiagnostic(err.Error(), string(data)))
		return 1
	}
	if errs := CheckProgram(prog, file); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(stderr, FormatDiagnostic(e, string(data)))
		}
		return 1
	}

	var mu sync.Mutex
	stats := map[string]*profStat{}
	var stack []profFrame
	var events []chromeTraceEvent
	t0 := time.Now()

	it := NewInterpreter(stdout, stderr, stdin, progArgs)
	it.CurDir = fileDirOf(file)
	it.ProfHook = func(enter bool, name string, span Span) {
		now := time.Since(t0).Nanoseconds()
		mu.Lock()
		defer mu.Unlock()
		if enter {
			stack = append(stack, profFrame{name: name, startNs: now})
			if traceOut != "" {
				events = append(events, chromeTraceEvent{Name: name, Cat: "fn", Ph: "B", Ts: now / 1000, Pid: 1, Tid: 1})
			}
			return
		}
		if len(stack) == 0 {
			return
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		elapsed := now - top.startNs
		if elapsed < 0 {
			elapsed = 0
		}
		self := elapsed - top.childNs
		if self < 0 {
			self = 0
		}
		if len(stack) > 0 {
			stack[len(stack)-1].childNs += elapsed
		}
		st := stats[top.name]
		if st == nil {
			st = &profStat{Name: top.name}
			stats[top.name] = st
		}
		st.Calls++
		st.TotalNs += elapsed
		st.SelfNs += self
		if traceOut != "" {
			events = append(events, chromeTraceEvent{Name: top.name, Cat: "fn", Ph: "E", Ts: now / 1000, Pid: 1, Tid: 1})
		}
	}

	if err := it.Run(prog, file); err != nil {
		fmt.Fprintln(stderr, formatErr(err))
		return 1
	}
	wallNs := time.Since(t0).Nanoseconds()

	var rows []*profStat
	var totalSelf int64
	for _, st := range stats {
		rows = append(rows, st)
		totalSelf += st.SelfNs
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].SelfNs != rows[j].SelfNs {
			return rows[i].SelfNs > rows[j].SelfNs
		}
		return rows[i].Calls > rows[j].Calls
	})

	fmt.Fprintf(stdout, "\n=== Vanta Profile (%s | wall %.3f ms) ===\n", file, float64(wallNs)/1e6)
	fmt.Fprintf(stdout, "%-28s %8s %10s %10s %7s %10s\n", "Function", "Calls", "Self (ms)", "Total (ms)", "% Self", "Avg (us)")
	fmt.Fprintf(stdout, "%s\n", strings.Repeat("-", 78))
	for _, r := range rows {
		pct := 0.0
		if totalSelf > 0 {
			pct = (float64(r.SelfNs) / float64(totalSelf)) * 100.0
		}
		avgUs := 0.0
		if r.Calls > 0 {
			avgUs = (float64(r.TotalNs) / float64(r.Calls)) / 1000.0
		}
		fmt.Fprintf(stdout, "%-28s %8d %10.3f %10.3f %6.1f%% %10.2f\n",
			r.Name, r.Calls, float64(r.SelfNs)/1e6, float64(r.TotalNs)/1e6, pct, avgUs)
	}
	if traceOut != "" {
		payload := map[string]any{"traceEvents": events}
		b, merr := json.MarshalIndent(payload, "", "  ")
		if merr != nil {
			fmt.Fprintln(stderr, "vanta profile: trace marshal:", merr)
			return 1
		}
		if werr := os.WriteFile(traceOut, b, 0644); werr != nil {
			fmt.Fprintln(stderr, "vanta profile: write trace:", werr)
			return 1
		}
		fmt.Fprintf(stdout, "wrote Chrome Trace (%d events) to %s\n", len(events), traceOut)
	}
	return 0
}
