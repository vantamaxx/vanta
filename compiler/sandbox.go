// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package compiler

import (
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Sandbox permission model (Roadmap Milestone B): generated code is treated
// as untrusted. `--sandbox` enables the model with deny-all defaults;
// individual --allow-* flags carve out exceptions, and --mem-limit /
// --time-limit add resource limits. Specifying any sandbox flag enables the
// sandbox. Filesystem reads (io.read_file, os.exists, os.list_dir, ...) stay
// allowed; writes (io.write_file, os.mkdir_all, os.remove) need --allow-write.
//
// Exact denial messages (stable; tests match on these):
const (
	SandboxErrNetwork = "sandbox: network access denied"
	SandboxErrProc    = "sandbox: process execution denied"
	SandboxErrWrite   = "sandbox: filesystem write denied"
	SandboxErrFFI     = "sandbox: FFI access denied"
	SandboxErrTime    = "sandbox: execution time limit exceeded"
	SandboxErrMemory  = "sandbox: memory limit exceeded"
	sandboxErrOutput  = "sandbox: output limit exceeded"
	sandboxErrFSRead  = "sandbox: filesystem read denied"
	sandboxErrFSWrite = "sandbox: filesystem write denied for path"
)

// SandboxConfig is plain data so it can be gob-embedded in a bytecode
// standalone binary (Program.Sandbox). A nil *SandboxConfig, or Enabled ==
// false, means "no sandbox": every check passes.
type SandboxConfig struct {
	Enabled      bool
	AllowNet     bool
	AllowProc    bool
	AllowWrite   bool
	AllowFFI     bool
	MemLimitMB   int64   // 0 = unlimited
	TimeLimitSec float64 // 0 = unlimited
	// OutputLimitBytes caps total program stdout+stderr bytes (0 =
	// unlimited). Enforced by writers in interp/VM; in --opt it is a
	// compile-time diagnostic (see permissions.go / docs/sandbox.md).
	OutputLimitBytes int64
	// FSReadRoots/FSWriteRoots are the manifest-granted relative path
	// roots (see permissions.go). Nil means "no manifest restriction":
	// reads are allowed everywhere, writes follow AllowWrite. Non-nil
	// (even empty) means a manifest is in force and only paths under
	// one of the roots are permitted for that capability.
	FSReadRoots  []string
	FSWriteRoots []string
	// ManifestPresent records that an in-language permissions{} block
	// was present (possibly granting nothing), so an empty root list
	// still denies rather than falling back to unrestricted.
	ManifestPresent bool
	// BaseDir anchors relative FS roots: the directory of the source
	// file that declared the manifest ("" = process working
	// directory). Roots baked into compiled binaries are absolutized
	// against it at build time. See permissions.go.
	BaseDir string
}

func (c *SandboxConfig) Active() bool { return c != nil && c.Enabled }

// sandboxState is the mutable runtime side of a config (deadline, heap
// baseline). One instance is shared by a program's CallCtx and every child
// VM / fiber context derived from it.
type sandboxState struct {
	cfg      *SandboxConfig
	start    time.Time
	baseHeap uint64
	steps    atomic.Uint64
	outBytes atomic.Int64
}

func newSandboxState(cfg *SandboxConfig) *sandboxState {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return &sandboxState{cfg: cfg, start: time.Now(), baseHeap: m.HeapAlloc}
}

// sandboxLimitError is panicked (not returned as a catchable VantaError)
// when a resource limit fires, so user try/catch cannot swallow it and keep
// running. Top-level runners convert it to a plain error with the same text.
type sandboxLimitError struct{ msg string }

func (e sandboxLimitError) Error() string { return e.msg }

// checkLimits enforces the time and memory limits. In-process (interp/VM)
// the memory limit is additional heap growth above the baseline measured
// when the sandbox started; compiled binaries enforce an absolute
// RLIMIT_AS instead (see optSandboxRlimitsC).
func (s *sandboxState) checkLimits() error {
	if s == nil || !s.cfg.Active() {
		return nil
	}
	if s.cfg.TimeLimitSec > 0 && time.Since(s.start) > time.Duration(s.cfg.TimeLimitSec*float64(time.Second)) {
		return sandboxLimitError{SandboxErrTime}
	}
	if s.cfg.MemLimitMB > 0 {
		limit := uint64(s.cfg.MemLimitMB) << 20
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		if m.HeapAlloc > s.baseHeap && m.HeapAlloc-s.baseHeap > limit {
			return sandboxLimitError{SandboxErrMemory}
		}
	}
	return nil
}

// step is called from interpreter statement execution and the VM dispatch
// loop; it amortizes the (relatively expensive) limit checks.
func (s *sandboxState) step() error {
	if s == nil || !s.cfg.Active() {
		return nil
	}
	if s.cfg.TimeLimitSec <= 0 && s.cfg.MemLimitMB <= 0 {
		return nil
	}
	if s.steps.Add(1)%1024 != 0 {
		return nil
	}
	return s.checkLimits()
}

func (c *CallCtx) initSandbox() {
	if c != nil && c.Sandbox.Active() && c.sandboxSt == nil {
		c.sandboxSt = newSandboxState(c.Sandbox)
	}
}

func (c *CallCtx) sandboxState() *sandboxState {
	if c == nil || !c.Sandbox.Active() {
		return nil
	}
	c.initSandbox()
	return c.sandboxSt
}

// checkLimitsNow runs the limit checks immediately (VM dispatch loop).
func (c *CallCtx) checkLimitsNow() error {
	if s := c.sandboxState(); s != nil {
		return s.checkLimits()
	}
	return nil
}

// sandboxStep is the throttled limit check for execution loops; callers
// panic with the returned error. It is deliberately not a *VantaError, so
// user try/catch cannot catch it (see sandboxLimitError).
func (c *CallCtx) sandboxStep() error {
	if s := c.sandboxState(); s != nil {
		return s.step()
	}
	return nil
}

func (c *CallCtx) checkSandboxNet() error {
	if c == nil || !c.Sandbox.Active() || c.Sandbox.AllowNet {
		return nil
	}
	return RtErr(Span{}, "%s", SandboxErrNetwork)
}

func (c *CallCtx) checkSandboxProc() error {
	if c == nil || !c.Sandbox.Active() || c.Sandbox.AllowProc {
		return nil
	}
	return RtErr(Span{}, "%s", SandboxErrProc)
}

func (c *CallCtx) checkSandboxWrite() error {
	if c == nil || !c.Sandbox.Active() || c.Sandbox.AllowWrite {
		return nil
	}
	return RtErr(Span{}, "%s", SandboxErrWrite)
}

// checkSandboxOutput accounts n more bytes of program output against
// OutputLimitBytes (stdout+stderr combined, counted by the print/eprint
// builtins in the interpreter and VM). Exceeding the limit panics with
// sandboxLimitError, like the time/memory limits, so user try/catch
// cannot swallow it; builtins panic with the returned error.
func (c *CallCtx) checkSandboxOutput(n int) error {
	if c == nil || !c.Sandbox.Active() || c.Sandbox.OutputLimitBytes <= 0 {
		return nil
	}
	st := c.sandboxState()
	if st.outBytes.Add(int64(n)) > c.Sandbox.OutputLimitBytes {
		return sandboxLimitError{sandboxErrOutput}
	}
	return nil
}

// externError is the error a bodiless extern call reports: the sandbox FFI
// denial when the sandbox forbids FFI, else the historical message.
func (c *CallCtx) externError(name string) string {
	if c != nil && c.Sandbox.Active() && !c.Sandbox.AllowFFI {
		return SandboxErrFFI
	}
	return ExternNeedsCompiledBackend(name)
}

// ---- flag parsing ----

// parseSandboxArg consumes one sandbox flag at args[i]. Returns the number
// of arguments consumed (0 if a[i] is not a sandbox flag).
func ParseSandboxArg(cfg **SandboxConfig, args []string, i int) (int, error) {
	a := args[i]
	name, val, hasEq := a, "", false
	if eq := strings.IndexByte(a, '='); eq >= 0 {
		name, val, hasEq = a[:eq], a[eq+1:], true
	}
	ensure := func() *SandboxConfig {
		if *cfg == nil {
			*cfg = &SandboxConfig{}
		}
		(*cfg).Enabled = true
		return *cfg
	}
	boolVal := func() (bool, error) {
		if !hasEq {
			return true, nil
		}
		switch strings.ToLower(val) {
		case "true", "1", "yes":
			return true, nil
		case "false", "0", "no":
			return false, nil
		}
		return false, fmt.Errorf("vanta: %s expects a boolean, got %q", name, val)
	}
	switch name {
	case "--sandbox":
		v, err := boolVal()
		if err != nil {
			return 0, err
		}
		c := ensure()
		c.Enabled = v
		return 1, nil
	case "--allow-net", "--allow-proc", "--allow-write", "--allow-fs-write", "--allow-ffi":
		v, err := boolVal()
		if err != nil {
			return 0, err
		}
		c := ensure()
		switch name {
		case "--allow-net":
			c.AllowNet = v
		case "--allow-proc":
			c.AllowProc = v
		case "--allow-write", "--allow-fs-write":
			c.AllowWrite = v
		case "--allow-ffi":
			c.AllowFFI = v
		}
		return 1, nil
	case "--mem-limit", "--time-limit", "--cpu-limit", "--output-limit":
		v := val
		consumed := 1
		if !hasEq {
			if i+1 >= len(args) {
				return 0, fmt.Errorf("vanta: %s requires a value", name)
			}
			v = args[i+1]
			consumed = 2
		}
		c := ensure()
		if name == "--output-limit" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("vanta: --output-limit expects a positive integer (bytes), got %q", v)
			}
			c.OutputLimitBytes = n
		} else if name == "--mem-limit" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("vanta: --mem-limit expects a positive integer (MB), got %q", v)
			}
			c.MemLimitMB = n
		} else {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f <= 0 {
				return 0, fmt.Errorf("vanta: %s expects a positive number of seconds, got %q", name, v)
			}
			c.TimeLimitSec = f
		}
		return consumed, nil
	}
	return 0, nil
}

// extractSandboxFlags pulls sandbox flags out of a build argument list
// (stopping at `--`, skipping the value of `-o`). Returns the config (nil
// when no sandbox flag was present) and the remaining arguments.
func ExtractSandboxFlags(args []string) (*SandboxConfig, []string, error) {
	var cfg *SandboxConfig
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if a == "-o" {
			rest = append(rest, a)
			if i+1 < len(args) {
				rest = append(rest, args[i+1])
				i++
			}
			continue
		}
		n, err := ParseSandboxArg(&cfg, args, i)
		if err != nil {
			return nil, nil, err
		}
		if n > 0 {
			i += n - 1
			continue
		}
		rest = append(rest, a)
	}
	if cfg != nil && !cfg.Enabled {
		cfg = nil
	}
	return cfg, rest, nil
}

// SandboxExternName returns the name of the first extern fn declaration in
// prog, or "" if there is none.
func SandboxExternName(prog []Stmt) string {
	name := ""
	OptWalkAllStmts(prog, func(st Stmt) {
		if name == "" {
			if fd, ok := st.(*FnDecl); ok && fd.Extern {
				name = fd.Name
			}
		}
	})
	return name
}

// sandboxRlimitsC emits the C helper installed at the top of a sandboxed
// --opt main(): best-effort RLIMIT_CPU (whole seconds, rounded up) and
// RLIMIT_AS (mem-limit MiB). Empty when no sandbox is active.
func SandboxRlimitsC(sb *SandboxConfig) string {
	if !sb.Active() {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n#include <sys/resource.h>\n")
	b.WriteString("static void vrt_sandbox_rlimits(void) {\n    struct rlimit rl;\n")
	if sb.TimeLimitSec > 0 {
		cpu := int64(math.Ceil(sb.TimeLimitSec))
		fmt.Fprintf(&b, "    if (getrlimit(RLIMIT_CPU, &rl) == 0) { rlim_t lim = (rlim_t)%dULL; if (rl.rlim_max != RLIM_INFINITY && lim > rl.rlim_max) lim = rl.rlim_max; rl.rlim_cur = lim; setrlimit(RLIMIT_CPU, &rl); }\n", cpu)
	}
	if sb.MemLimitMB > 0 {
		bytes := sb.MemLimitMB << 20
		fmt.Fprintf(&b, "    if (getrlimit(RLIMIT_AS, &rl) == 0) { rlim_t lim = (rlim_t)%dULL; if (rl.rlim_max != RLIM_INFINITY && lim > rl.rlim_max) lim = rl.rlim_max; rl.rlim_cur = lim; setrlimit(RLIMIT_AS, &rl); }\n", bytes)
	}
	b.WriteString("}\n")
	return b.String()
}

const NativeSandboxLimitsUnix = `//go:build !windows

package compiler

import "syscall"

// vrtApplySandboxRlimits installs best-effort RLIMIT_CPU / RLIMIT_AS for a
// sandboxed native binary. Values <= 0 leave that limit alone.
func vrtApplySandboxRlimits(memMB, cpuSec int64) {
	if cpuSec > 0 {
		var rl syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_CPU, &rl); err == nil {
			lim := uint64(cpuSec)
			if rl.Max != ^uint64(0) && lim > rl.Max {
				lim = rl.Max
			}
			rl.Cur = lim
			syscall.Setrlimit(syscall.RLIMIT_CPU, &rl)
		}
	}
	if memMB > 0 {
		var rl syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_AS, &rl); err == nil {
			lim := uint64(memMB) << 20
			if rl.Max != ^uint64(0) && lim > rl.Max {
				lim = rl.Max
			}
			rl.Cur = lim
			syscall.Setrlimit(syscall.RLIMIT_AS, &rl)
		}
	}
}
`

const NativeSandboxLimitsWindows = `//go:build windows

package main

// Windows has no setrlimit: rlimits are not installed for Windows native
// builds (the watchdog in vanta_sandbox_watchdog.go still applies).
func vrtApplySandboxRlimits(memMB, cpuSec int64) {}
`

// NativeSandboxWatchdog is the cross-platform backstop for native builds:
// the Go runtime absorbs SIGXCPU on some platforms (observed on darwin), so
// RLIMIT_CPU alone may not stop a spinning Go program. A watchdog goroutine
// enforces the time limit by wall clock and the memory limit by live heap.
const NativeSandboxWatchdog = `package main

import (
	"fmt"
	"os"
	"runtime"
	"time"
)

// vrtApplySandboxLimits installs rlimits (where the OS supports them) and
// starts the watchdog goroutines. Values <= 0 leave that limit alone.
func vrtApplySandboxLimits(memMB, cpuSec int64) {
	vrtApplySandboxRlimits(memMB, cpuSec)
	if cpuSec > 0 {
		go func() {
			time.Sleep(time.Duration(cpuSec) * time.Second)
			fmt.Fprintln(os.Stderr, "sandbox: execution time limit exceeded")
			os.Exit(1)
		}()
	}
	if memMB > 0 {
		limit := uint64(memMB) << 20
		go func() {
			t := time.NewTicker(100 * time.Millisecond)
			defer t.Stop()
			for range t.C {
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > limit {
					fmt.Fprintln(os.Stderr, "sandbox: memory limit exceeded")
					os.Exit(1)
				}
			}
		}()
	}
}
`

func sandboxUsageText() string {
	return `Sandbox flags (also on 'vanta build'):
  --sandbox            deny network, process execution, filesystem writes and FFI
  --allow-net          permit network access (net/http clients and servers)
  --allow-proc         permit process execution (proc.run / proc.run_shell)
  --allow-write        permit filesystem writes (io.write_file, os.mkdir_all, os.remove)
  --allow-ffi          permit extern (FFI) calls in compiled builds
  --mem-limit <MB>     memory limit in MiB (interp/VM: heap growth; compiled: RLIMIT_AS)
  --time-limit <sec>   wall/CPU time limit in seconds (--cpu-limit is an alias)
  --output-limit <B>   cap total stdout+stderr bytes (interp/VM enforced; --opt builds reject it)
Any sandbox flag enables the sandbox; without the flag nothing is restricted.
`
}
