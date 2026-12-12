// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Cross-compilation (--target) and reproducible-build support for the
// --opt backend. See docs/reproducible-builds.md for the supported
// matrix and the determinism limits.

const optSupportedTargetsHelp = "x86_64-unknown-linux-gnu, aarch64-unknown-linux-gnu, " +
	"x86_64-unknown-linux-musl, aarch64-unknown-linux-musl, " +
	"aarch64-apple-darwin, x86_64-apple-darwin, " +
	"x86_64-pc-windows-gnu, aarch64-pc-windows-msvc, " +
	"x86_64-unknown-none, aarch64-unknown-none, arm-none-eabi"

// validateOptTarget canonicalizes a user-supplied clang triple and
// reports whether it is a supported cross target. Aliases (arm64-,
// amd64-, darwinNN version suffixes, pc/unknown linux vendor) normalize
// to the canonical forms in optSupportedTargetsHelp. Anything else is
// an unsupported-target error (the caller wraps it as VANTA090).
func validateOptTarget(triple string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(triple))
	if t == "" {
		return "", nil
	}
	unsupported := func() (string, error) {
		return "", fmt.Errorf("vanta --opt: unsupported --target %q: not a supported cross-compilation triple (supported: %s); omit --target for a host build, or use --opt --freestanding for a compile-only cross object",
			triple, optSupportedTargetsHelp)
	}
	for _, r := range t {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_') {
			return unsupported()
		}
	}
	if t == "arm-none-eabi" {
		return t, nil
	}
	parts := strings.Split(t, "-")
	if len(parts) < 3 {
		return unsupported()
	}
	arch := parts[0]
	switch arch {
	case "arm64":
		arch = "aarch64"
	case "amd64":
		arch = "x86_64"
	case "x86_64", "aarch64":
	default:
		return unsupported()
	}
	vendor := parts[1]
	rest := strings.Join(parts[2:], "-")
	switch {
	case (rest == "linux-gnu" || rest == "linux-musl" || rest == "linux-musleabi") &&
		(vendor == "unknown" || vendor == "pc"):
		return arch + "-unknown-" + rest, nil
	case vendor == "apple" && strings.HasPrefix(rest, "darwin") &&
		isDarwinVersionSuffix(strings.TrimPrefix(rest, "darwin")):
		return arch + "-apple-darwin", nil
	case vendor == "pc" && (rest == "windows-gnu" || rest == "windows-msvc"):
		return arch + "-pc-" + rest, nil
	case vendor == "unknown" && (rest == "none" || rest == "none-eabi" || rest == "eabi"):
		return arch + "-unknown-" + rest, nil
	}
	return unsupported()
}

func isDarwinVersionSuffix(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r == '.') {
			return false
		}
	}
	return true
}

// optHostTriple is the canonical clang triple of the host this vanta
// binary was built for (GOOS/GOARCH based, approximate for exotic
// hosts — it is only used to decide "is this --target a cross build?").
func optHostTriple() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/arm64":
		return "aarch64-apple-darwin"
	case "darwin/amd64":
		return "x86_64-apple-darwin"
	case "linux/amd64":
		return "x86_64-unknown-linux-gnu"
	case "linux/arm64":
		return "aarch64-unknown-linux-gnu"
	case "windows/amd64":
		return "x86_64-pc-windows-msvc"
	case "windows/arm64":
		return "aarch64-pc-windows-msvc"
	}
	arch := runtime.GOARCH
	switch arch {
	case "arm64":
		arch = "aarch64"
	case "amd64":
		arch = "x86_64"
	}
	return arch + "-unknown-" + runtime.GOOS
}

// optIsCrossTarget reports whether canonical is an explicit target
// different from the host triple.
func optIsCrossTarget(canonical string) bool {
	return canonical != "" && canonical != optHostTriple()
}

// optIsClangDriver reports whether cc is a clang driver (so it accepts
// clang-style --target triples): by basename, or by its --version line
// (e.g. a `cc` symlink to clang).
func optIsClangDriver(cc string) bool {
	if strings.Contains(filepath.Base(cc), "clang") {
		return true
	}
	if out, err := exec.Command(cc, "--version").Output(); err == nil {
		return strings.Contains(strings.ToLower(string(out)), "clang")
	}
	return false
}

// optReproInfo is the effective reproducible-build configuration:
// enabled by --reproducible or by a SOURCE_DATE_EPOCH in the
// environment/options (per the reproducible-builds.org convention).
type optReproInfo struct {
	enabled bool
	epoch   string // canonical decimal seconds; "0" when --reproducible without SOURCE_DATE_EPOCH
}

func optReproEffective(opts optBuildOpts) (optReproInfo, error) {
	raw := strings.TrimSpace(opts.SourceDateEpoch)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("SOURCE_DATE_EPOCH"))
	}
	info := optReproInfo{enabled: opts.Reproducible || raw != ""}
	if raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return info, fmt.Errorf("invalid SOURCE_DATE_EPOCH %q: want a non-negative integer (seconds since the epoch)", raw)
		}
		info.epoch = strconv.FormatInt(n, 10)
	}
	if info.enabled && info.epoch == "" {
		info.epoch = "0"
	}
	return info, nil
}

// optReproEnv returns the environment entries to set on compiler/archiver
// child processes so __DATE__/__TIME__ and timestamps follow the epoch.
func (r optReproInfo) env() []string {
	if !r.enabled {
		return nil
	}
	return []string{"SOURCE_DATE_EPOCH=" + r.epoch}
}

// optCmd builds a compiler command honoring the reproducible epoch.
func optCmd(repro optReproInfo, name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	if repro.enabled {
		cmd.Env = append(os.Environ(), repro.env()...)
	}
	return cmd
}

// optPrefixFlags returns the clang flags applied to every --opt compile:
// the --target triple (when given) plus, for reproducible builds, path
// prefix maps for each directory that could leak into DWARF/__FILE__
// (the temp build dir holding main.c, the working directory, and the
// source file's directory), -Wdate-time and -fno-ident.
func optPrefixFlags(canonicalTarget string, repro optReproInfo, dirs []string) []string {
	var out []string
	if canonicalTarget != "" {
		out = append(out, "--target="+canonicalTarget)
	}
	if repro.enabled {
		seen := map[string]bool{}
		for _, d0 := range dirs {
			if d0 == "" || d0 == "/" || d0 == "." {
				continue
			}
			variants := []string{d0}
			if abs, err := filepath.Abs(d0); err == nil {
				variants = append(variants, abs)
			}
			for _, d := range variants {
				if seen[d] {
					continue
				}
				seen[d] = true
				out = append(out,
					"-ffile-prefix-map="+d+"=.",
					"-fdebug-prefix-map="+d+"=.",
					"-fmacro-prefix-map="+d+"=.",
				)
			}
		}
		out = append(out, "-Wdate-time", "-fno-ident")
	}
	return out
}

// optNormalizeReproPaths rewrites absolute source paths embedded as
// string literals in the generated C (the vrt_pos / vrt_call_pos
// "file:line:col" strings carry the input path verbatim, so clang
// prefix maps alone cannot remove them). The source file's directory
// and then the working directory are stripped (longest first), leaving
// the basename-relative "file:line:col" form, which is identical
// across build directories.
func optNormalizeReproPaths(cSrc, hdrSrc, file string) (string, string) {
	var dirs []string
	add := func(d string) {
		if d == "" || d == "/" {
			return
		}
		// Keep both the raw form (a path spelled with ".." segments
		// embeds verbatim) and the cleaned absolute form.
		variants := []string{d}
		if abs, err := filepath.Abs(d); err == nil {
			variants = append(variants, abs)
		}
		for _, v := range variants {
			if v == "" || v == "/" {
				continue
			}
			dup := false
			for _, e := range dirs {
				if e == v {
					dup = true
					break
				}
			}
			if !dup {
				dirs = append(dirs, v)
			}
		}
	}
	add(filepath.Dir(file))
	if wd, err := os.Getwd(); err == nil {
		add(wd)
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		// Paths embedded in C string literals use forward slashes.
		p := filepath.ToSlash(d)
		cSrc = strings.ReplaceAll(cSrc, p+"/", "")
		hdrSrc = strings.ReplaceAll(hdrSrc, p+"/", "")
	}
	return cSrc, hdrSrc
}

// optProbeCrossTarget verifies this clang can actually compile for the
// canonical cross triple on this host: a tiny compile-only probe (with
// libc headers included for hosted builds, so a missing cross sysroot
// is reported here rather than as a confusing link failure). A failed
// probe is an unsupported-target/host error (VANTA090), not a toolchain
// failure of the user's program.
func optProbeCrossTarget(cc, canonical string, freestanding bool) error {
	dir, err := os.MkdirTemp("", "vanta-target-probe-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	snippet := "#include <stddef.h>\n#include <stdint.h>\n#include <stdbool.h>\n"
	if !freestanding {
		snippet += "#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n#include <math.h>\n#include <pthread.h>\n"
	}
	snippet += "int vanta_target_probe(void) { return 0; }\n"
	srcPath := filepath.Join(dir, "probe.c")
	objPath := filepath.Join(dir, "probe.o")
	if err := os.WriteFile(srcPath, []byte(snippet), 0644); err != nil {
		return err
	}
	args := []string{"--target=" + canonical, "-std=c11"}
	if freestanding {
		args = append(args, "-ffreestanding", "-fno-builtin")
	}
	args = append(args, "-c", srcPath, "-o", objPath)
	out, cerr := exec.Command(cc, args...).CombinedOutput()
	if cerr != nil {
		kind := "compile-only"
		advice := "this clang has no codegen support for the target"
		if !freestanding {
			kind = "hosted"
			advice = "the cross libc/sysroot headers for this target are not installed for this clang (compile-only objects still work via --opt --freestanding)"
		}
		return fmt.Errorf("vanta --opt: --target=%s is not usable on this host for a %s build: %s; clang said: %s",
			canonical, kind, advice, strings.TrimSpace(string(out)))
	}
	return nil
}
