// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Measured --opt optimization flags: `--lto`, `--vec`, and the two-phase
// clang instrumentation PGO (`--pgo-generate=<dir>` / `--pgo-use=<profdata>`).
// All three are threaded through optBuildOpts into compileOptArtifact's
// clang invocation AND into optCacheKey, so different flags never share a
// cached artifact. None of them may change program semantics: no
// -ffast-math (or any reassociation-enabling flag) is ever added — the
// existing -ffp-contract=off + checked-arithmetic runtime stays in force
// and generated program output must remain byte-identical.
//
// Feature spellings are probed against the actual compiler (results cached
// per process): ThinLTO is tried before full LTO; LLVM's
// -prefer-vector-width is tried before -force-vector-width (Apple clang
// 21's LLVM has no prefer-vector-width option — verified; see
// docs/perf-foundation.md). Probing happens only on a cache miss, so warm
// builds keep skipping the compiler entirely. If the compiler accepts
// none of the spellings for a requested flag the build fails loudly
// instead of silently dropping the flag.

// optTuningFlagsRequested reports whether any measured flag is set.
func optTuningFlagsRequested(opts optBuildOpts) bool {
	return opts.LTO || opts.Vec || opts.PGOGenerate != "" || opts.PGOUse != ""
}

// consumeOptTuningFlag parses one --lto/--vec/--pgo-generate/--pgo-use
// token at args[i] into opts. handled=false means the token is not a
// tuning flag. consumed is the number of tokens the flag occupied (1 or
// 2). errMsg is a usage error (missing/empty value) when non-empty.
func consumeOptTuningFlag(args []string, i int, opts *optBuildOpts) (handled bool, consumed int, errMsg string) {
	a := args[i]
	switch {
	case a == "--lto":
		opts.LTO = true
		return true, 1, ""
	case a == "--vec":
		opts.Vec = true
		return true, 1, ""
	case a == "--pgo-generate" || strings.HasPrefix(a, "--pgo-generate="):
		v, n, msg := tuningFlagValue(args, i, "--pgo-generate")
		if msg != "" {
			return true, n, msg
		}
		opts.PGOGenerate = v
		return true, n, ""
	case a == "--pgo-use" || strings.HasPrefix(a, "--pgo-use="):
		v, n, msg := tuningFlagValue(args, i, "--pgo-use")
		if msg != "" {
			return true, n, msg
		}
		opts.PGOUse = v
		return true, n, ""
	}
	return false, 0, ""
}

func tuningFlagValue(args []string, i int, name string) (string, int, string) {
	a := args[i]
	if strings.HasPrefix(a, name+"=") {
		v := strings.TrimPrefix(a, name+"=")
		if v == "" {
			return "", 1, fmt.Sprintf("vanta: %s requires a non-empty value", name)
		}
		return v, 1, ""
	}
	if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
		return "", 1, fmt.Sprintf("vanta: %s requires a value", name)
	}
	return args[i+1], 2, ""
}

// validateOptTuningFlags returns a usage error message, or "".
func validateOptTuningFlags(opts optBuildOpts) string {
	if opts.PGOGenerate != "" && opts.PGOUse != "" {
		return "vanta: --pgo-generate and --pgo-use cannot be combined (two-phase PGO: generate, train, merge, then use)"
	}
	return ""
}

// optFileContentHash returns the hex SHA-256 of a file's contents.
func optFileContentHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// optPGOUseKeyHash is the profile content hash mixed into the artifact
// cache key: the precomputed opts.PGOUseHash when present, else a fresh
// hash of the --pgo-use file (so direct optCacheKey callers still get
// content sensitivity). An unreadable profile contributes a distinct
// marker; compileOptArtifact rejects unreadable profiles before any
// cache lookup, so the marker only matters for direct key computations.
func optPGOUseKeyHash(opts optBuildOpts) string {
	if opts.PGOUseHash != "" {
		return opts.PGOUseHash
	}
	if opts.PGOUse == "" {
		return ""
	}
	if h, err := optFileContentHash(opts.PGOUse); err == nil {
		return h
	}
	return "<unreadable:" + opts.PGOUse + ">"
}

// optNormalizeTuningFlags absolutizes PGO paths and fills PGOUseHash.
// It runs before the cache key is computed so the key covers the exact
// profile contents that will be consumed.
func optNormalizeTuningFlags(opts *optBuildOpts) error {
	if msg := validateOptTuningFlags(*opts); msg != "" {
		return fmt.Errorf("%s", msg)
	}
	// Rejected here, before any cache lookup, so the combination can
	// never be served a cached artifact built without the sanitizer.
	if optTuningFlagsRequested(*opts) && optSanitizerEnvSelected() {
		return fmt.Errorf("vanta --opt: --lto/--vec/--pgo-* cannot be combined with sanitizer builds (VANTA_OPT_TSAN/VANTA_OPT_ASAN/VANTA_OPT_UBSAN)")
	}
	if opts.PGOGenerate != "" {
		abs, err := filepath.Abs(opts.PGOGenerate)
		if err != nil {
			return fmt.Errorf("vanta --opt: --pgo-generate %q: %v", opts.PGOGenerate, err)
		}
		opts.PGOGenerate = abs
	}
	if opts.PGOUse != "" {
		abs, err := filepath.Abs(opts.PGOUse)
		if err != nil {
			return fmt.Errorf("vanta --opt: --pgo-use %q: %v", opts.PGOUse, err)
		}
		opts.PGOUse = abs
		h, err := optFileContentHash(opts.PGOUse)
		if err != nil {
			return fmt.Errorf("vanta --opt: --pgo-use profile %q: %v", opts.PGOUse, err)
		}
		opts.PGOUseHash = h
	}
	return nil
}

// optVecWidthForArch is the preferred vector register width in bits:
// AVX2 width on x86-64, NEON width elsewhere. It only steers the LLVM
// loop vectorizer's width choice; without fast-math the vectorizer may
// not reassociate floating point, so results stay byte-identical.
func optVecWidthForArch(goarch string) int {
	if goarch == "amd64" {
		return 256
	}
	return 128
}

var (
	optFeatureProbeMu    sync.Mutex
	optFeatureProbeCache = map[string]bool{}
)

// optCompilerAcceptsFlags probes whether cc accepts extra as a
// compile+link flag set, by building a tiny program with it. Results
// are cached per (compiler, flags) for the life of the process.
func optCompilerAcceptsFlags(cc string, extra []string) bool {
	key := cc + "\x00" + strings.Join(extra, "\x00")
	optFeatureProbeMu.Lock()
	defer optFeatureProbeMu.Unlock()
	if v, seen := optFeatureProbeCache[key]; seen {
		return v
	}
	ok := optProbeCompile(cc, extra)
	optFeatureProbeCache[key] = ok
	return ok
}

func optProbeCompile(cc string, extra []string) bool {
	dir, err := os.MkdirTemp("", "vanta-opt-probe-*")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "probe.c")
	exe := filepath.Join(dir, "probe")
	body := "#include <stddef.h>\n" +
		"int main(void) { double s = 0; double a[64]; for (int i = 0; i < 64; i++) a[i] = (double)i;\n" +
		"for (int i = 0; i < 64; i++) s += a[i] * 1.5; return s > 0 ? 0 : 1; }\n"
	if err := os.WriteFile(src, []byte(body), 0644); err != nil {
		return false
	}
	args := []string{"-O2", "-std=c11"}
	args = append(args, extra...)
	args = append(args, "-o", exe, src, "-lm")
	return exec.Command(cc, args...).Run() == nil
}

// optResolveLTOFlag returns the first LTO spelling cc accepts:
// ThinLTO (-flto=thin) before full LTO (-flto), or "" when neither works.
func optResolveLTOFlag(cc string) string {
	for _, f := range []string{"-flto=thin", "-flto"} {
		if optCompilerAcceptsFlags(cc, []string{f}) {
			return f
		}
	}
	return ""
}

// optResolveVecArgs returns the -mllvm vector-width arguments cc
// accepts: prefer-vector-width (a hint) where supported, else
// force-vector-width, at this architecture's width. nil when neither.
func optResolveVecArgs(cc string) []string {
	w := fmt.Sprintf("%d", optVecWidthForArch(runtime.GOARCH))
	for _, spelling := range []string{"-prefer-vector-width=" + w, "-force-vector-width=" + w} {
		args := []string{"-mllvm", spelling}
		if optCompilerAcceptsFlags(cc, args) {
			return args
		}
	}
	return nil
}

// optSanitizerEnvSelected mirrors optSanitizerArgs' env selection.
func optSanitizerEnvSelected() bool {
	return os.Getenv("VANTA_OPT_TSAN") != "" ||
		os.Getenv("VANTA_OPT_ASAN") != "" ||
		os.Getenv("VANTA_OPT_UBSAN") != ""
}

// optExtraCompileFlags resolves and returns the clang flags for the
// requested tuning options, recording the resolved spellings on opts.
// It must only be called on a cache miss (probes cost a tiny compile).
// A requested flag the compiler cannot honor is an error, never a
// silent drop — the same posture as the sanitizer retry in
// compileOptArtifact.
func optExtraCompileFlags(cc string, opts *optBuildOpts) ([]string, error) {
	if !optTuningFlagsRequested(*opts) {
		return nil, nil
	}
	if optSanitizerEnvSelected() {
		return nil, fmt.Errorf("vanta --opt: --lto/--vec/--pgo-* cannot be combined with sanitizer builds (VANTA_OPT_TSAN/VANTA_OPT_ASAN/VANTA_OPT_UBSAN)")
	}
	var extra []string
	if opts.LTO {
		f := optResolveLTOFlag(cc)
		if f == "" {
			return nil, fmt.Errorf("vanta --opt: --lto: compiler %s accepts neither -flto=thin nor -flto", cc)
		}
		opts.LTOFlag = f
		extra = append(extra, f)
	}
	if opts.Vec {
		args := optResolveVecArgs(cc)
		if args == nil {
			return nil, fmt.Errorf("vanta --opt: --vec: compiler %s accepts neither -mllvm -prefer-vector-width nor -mllvm -force-vector-width", cc)
		}
		opts.VecFlag = strings.Join(args, " ")
		extra = append(extra, args...)
	}
	if opts.PGOGenerate != "" {
		if !optCompilerAcceptsFlags(cc, []string{"-fprofile-instr-generate"}) {
			return nil, fmt.Errorf("vanta --opt: --pgo-generate: compiler %s does not support -fprofile-instr-generate (clang with the profile runtime is required)", cc)
		}
		if err := os.MkdirAll(opts.PGOGenerate, 0755); err != nil {
			return nil, fmt.Errorf("vanta --opt: --pgo-generate dir %q: %v", opts.PGOGenerate, err)
		}
		profile := filepath.Join(opts.PGOGenerate, "vanta-%p.profraw")
		extra = append(extra, "-fprofile-instr-generate="+profile)
	}
	if opts.PGOUse != "" {
		if !optCompilerAcceptsFlags(cc, []string{"-fprofile-instr-generate"}) {
			return nil, fmt.Errorf("vanta --opt: --pgo-use: compiler %s does not support -fprofile-instr-use (clang with the profile runtime is required)", cc)
		}
		extra = append(extra, "-fprofile-instr-use="+opts.PGOUse)
	}
	return extra, nil
}

// optWithExtraFlags returns extra prepended to flags (extra first, so
// they appear as ordinary driver flags before the FFI/OpenSSL cflags).
func optWithExtraFlags(extra, flags []string) []string {
	if len(extra) == 0 {
		return flags
	}
	out := make([]string, 0, len(extra)+len(flags))
	out = append(out, extra...)
	out = append(out, flags...)
	return out
}
