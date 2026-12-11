// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// In-language capability manifest (Roadmap P0 step 2): a program may
// declare, as its first statement,
//
//	permissions {
//	    fs.read("./data");
//	    fs.write("./output");
//	    network.none;
//	    subprocess.none;
//	    ffi.none;
//	}
//
// The block is parsed into a PermissionsStmt (see ast.go) so the []Stmt
// program API is unchanged; every backend treats it as a no-op statement
// and the effective sandbox is derived from it at each entry point
// (interpreter Run, VM CompileProgram, bytecode/native/opt builds).
// Only the entry file's block counts: a block in an imported module is
// parsed and validated but does not widen or narrow the entry program's
// rights (see docs/sandbox.md).
//
// Effective rights are manifest ∩ CLI SandboxConfig: the manifest can
// only narrow what --sandbox flags grant, and when no CLI sandbox flag
// is present the manifest alone activates restriction. A capability a
// block does not mention defaults to denied (fs roots empty, network /
// subprocess / ffi off). No block = no manifest = unchanged behaviour.

// permissionCapabilities are the directive names a permissions block may
// use, in diagnostic order.
var permissionCapabilities = []string{"fs.read", "fs.write", "network", "subprocess", "ffi"}

// validatePermissionPath reports why a manifest path root is invalid, or
// "" when it is acceptable. Roots must be relative, forward-slash paths
// with no ".." element: the block declares roots relative to the source
// file's directory, and an escape would silently widen them.
func validatePermissionPath(capability, p string) string {
	if p == "" {
		return fmt.Sprintf("permissions: %s requires a non-empty relative path", capability)
	}
	if strings.ContainsRune(p, '\x00') {
		return fmt.Sprintf("permissions: %s path %q must not contain NUL bytes", capability, p)
	}
	if strings.Contains(p, "\\") {
		return fmt.Sprintf("permissions: %s path %q must use forward slashes, not backslashes", capability, p)
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':' && isASCIILetter(p[0])) {
		return fmt.Sprintf("permissions: %s path %q must be a relative path, not an absolute path", capability, p)
	}
	for _, elem := range strings.Split(p, "/") {
		if elem == ".." {
			return fmt.Sprintf("permissions: %s path %q must not contain \"..\" escapes", capability, p)
		}
	}
	return ""
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// sandboxBaseDirForFile is the directory manifest roots are anchored to:
// the directory containing the source file, or the working directory for
// pseudo-files (<eval>, <stdin>, <repl>, "").
func sandboxBaseDirForFile(file string) string {
	if file == "" || file == "<stdin>" || file == "<repl>" || file == "<eval>" {
		if wd, err := os.Getwd(); err == nil {
			return wd
		}
		return ""
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return filepath.Dir(file)
	}
	return filepath.Dir(abs)
}

// manifestSandboxConfig derives the sandbox config a program's
// permissions block declares, or nil when the program has no block in
// its entry file. dirFile is the entry file the block must belong to;
// "" means "the file of the first PermissionsStmt in prog" (used by the
// interpreter, whose Run receives only a directory).
func manifestSandboxConfig(prog []Stmt, dirFile string) *SandboxConfig {
	mainFile := dirFile
	var blocks []*PermissionsStmt
	for _, st := range prog {
		ps, ok := st.(*PermissionsStmt)
		if !ok {
			continue
		}
		if mainFile == "" {
			mainFile = ps.Pos.File
		}
		if ps.Pos.File == mainFile || ps.Pos.File == "" || mainFile == "" {
			blocks = append(blocks, ps)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	readRoots := []string{}
	writeRoots := []string{}
	netAll, procAll, ffiAll := true, true, true
	for _, ps := range blocks {
		bNet, bProc, bFFI := false, false, false
		for _, d := range ps.Directives {
			switch d.Capability {
			case "fs.read":
				for _, p := range d.Paths {
					if validatePermissionPath(d.Capability, p) == "" {
						readRoots = append(readRoots, filepath.Clean(p))
					}
				}
			case "fs.write":
				for _, p := range d.Paths {
					if validatePermissionPath(d.Capability, p) == "" {
						writeRoots = append(writeRoots, filepath.Clean(p))
					}
				}
			case "network":
				bNet = d.Mode == "all"
			case "subprocess":
				bProc = d.Mode == "all"
			case "ffi":
				bFFI = d.Mode == "all"
			}
		}
		// Absent scalar directives deny; blocks intersect (AND).
		netAll = netAll && bNet
		procAll = procAll && bProc
		ffiAll = ffiAll && bFFI
	}
	return &SandboxConfig{
		Enabled:         true,
		AllowNet:        netAll,
		AllowProc:       procAll,
		AllowFFI:        ffiAll,
		AllowWrite:      len(writeRoots) > 0,
		FSReadRoots:     readRoots,
		FSWriteRoots:    Club(writeRoots),
		ManifestPresent: true,
		BaseDir:         sandboxBaseDirForFile(mainFile),
	}
}

// Club returns a copy of roots that is non-nil even when empty, so a
// manifest granting no roots of a capability is distinguishable from
// "no restriction" before gob round-trips (ManifestPresent is the
// durable marker; see fsReadRestricted).
func Club(roots []string) []string {
	out := make([]string, len(roots))
	copy(out, roots)
	return out
}

func cloneSandboxConfig(c *SandboxConfig) *SandboxConfig {
	if c == nil {
		return nil
	}
	out := *c
	if c.FSReadRoots != nil {
		out.FSReadRoots = Club(c.FSReadRoots)
	}
	if c.FSWriteRoots != nil {
		out.FSWriteRoots = Club(c.FSWriteRoots)
	}
	return &out
}

// fsReadRestricted reports whether reads are root-restricted: a manifest
// is in force (ManifestPresent survives gob even when a root list
// round-trips to nil) or roots were set directly.
func (c *SandboxConfig) fsReadRestricted() bool {
	return c.active() && (c.ManifestPresent || c.FSReadRoots != nil)
}

func (c *SandboxConfig) fsWriteRestricted() bool {
	return c.active() && (c.ManifestPresent || c.FSWriteRoots != nil)
}

// anchorSandboxRoot resolves a root against its config's base directory
// (or the working directory) into a cleaned absolute path.
func anchorSandboxRoot(root, base string) string {
	if filepath.IsAbs(root) {
		return filepath.Clean(root)
	}
	// Roots anchor at the process working directory, exactly like the
	// program-supplied paths in sandboxAbsPath (the OS resolution).
	// Anchoring roots at the source file's directory instead would
	// silently shift the granted tree whenever cwd != source dir.
	_ = base
	dir, _ := os.Getwd()
	return filepath.Join(dir, root)
}

// sandboxAbsPath resolves a program-supplied path the way the OS will:
// relative paths are against the process working directory. The check
// is lexical (filepath.Clean semantics); symlink components are not
// resolved — see the honest limits in docs/sandbox.md.
func sandboxAbsPath(p, base string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	dir, err := os.Getwd()
	if err != nil || dir == "" {
		dir = base
	}
	if dir == "" {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

func sandboxPathUnderRoot(absPath, absRoot string) bool {
	if absPath == absRoot {
		return true
	}
	sep := string(filepath.Separator)
	if absRoot == sep {
		return strings.HasPrefix(absPath, sep)
	}
	return strings.HasPrefix(absPath, absRoot+sep)
}

// sandboxPathUnderRoots reports whether path (resolved OS-style) lies at
// or under any root (resolved against base).
func sandboxPathUnderRoots(path string, roots []string, base string) bool {
	abs := sandboxAbsPath(path, base)
	for _, r := range roots {
		if sandboxPathUnderRoot(abs, anchorSandboxRoot(r, base)) {
			return true
		}
	}
	return false
}

// intersectRootSets computes the root set whose paths satisfy both
// sides' restrictions. Restricted means "only paths under these roots"
// (empty = none). The result is anchored absolute paths when both sides
// restrict; when only one side restricts, its roots and base pass
// through unchanged.
func intersectRootSets(aRoots []string, aRestricted bool, aBase string, bRoots []string, bRestricted bool, bBase string) (roots []string, restricted bool, base string) {
	if !aRestricted && !bRestricted {
		return nil, false, ""
	}
	if aRestricted && !bRestricted {
		return Club(aRoots), true, aBase
	}
	if bRestricted && !aRestricted {
		return Club(bRoots), true, bBase
	}
	out := []string{}
	for _, ar := range aRoots {
		absA := anchorSandboxRoot(ar, aBase)
		for _, br := range bRoots {
			absB := anchorSandboxRoot(br, bBase)
			switch {
			case absA == absB, sandboxPathUnderRoot(absA, absB):
				out = append(out, absA)
			case sandboxPathUnderRoot(absB, absA):
				out = append(out, absB)
			}
		}
	}
	return dedupeStrings(out), true, ""
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func minPositiveInt64(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

func minPositiveFloat(a, b float64) float64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

// intersectSandbox narrows two configs to their intersection: a
// capability is granted only when both sides grant it, resource limits
// take the tighter (smaller positive) value, and filesystem roots must
// satisfy both sides. Either side inactive yields a copy of the other;
// both inactive yields nil. Inputs are never mutated.
func intersectSandbox(a, b *SandboxConfig) *SandboxConfig {
	aOn, bOn := a.active(), b.active()
	if !aOn && !bOn {
		return nil
	}
	if !aOn {
		return cloneSandboxConfig(b)
	}
	if !bOn {
		return cloneSandboxConfig(a)
	}
	out := &SandboxConfig{
		Enabled:          true,
		AllowNet:         a.AllowNet && b.AllowNet,
		AllowProc:        a.AllowProc && b.AllowProc,
		AllowFFI:         a.AllowFFI && b.AllowFFI,
		MemLimitMB:       minPositiveInt64(a.MemLimitMB, b.MemLimitMB),
		TimeLimitSec:     minPositiveFloat(a.TimeLimitSec, b.TimeLimitSec),
		OutputLimitBytes: minPositiveInt64(a.OutputLimitBytes, b.OutputLimitBytes),
		ManifestPresent:  a.ManifestPresent || b.ManifestPresent,
	}
	var readBase, writeBase string
	out.FSReadRoots, _, readBase = intersectRootSets(a.FSReadRoots, a.fsReadRestricted(), a.BaseDir, b.FSReadRoots, b.fsReadRestricted(), b.BaseDir)
	out.FSWriteRoots, _, writeBase = intersectRootSets(a.FSWriteRoots, a.fsWriteRestricted(), a.BaseDir, b.FSWriteRoots, b.fsWriteRestricted(), b.BaseDir)
	// One base directory survives only when every surviving root list
	// was anchored to it; intersectRootSets already absolutized roots
	// when both sides restricted, so a non-empty base here belongs to
	// the single restricted side. If the two sides disagree (possible
	// only for hand-built configs), absolutize both lists now.
	switch {
	case readBase != "" && writeBase != "" && readBase != writeBase:
		out.FSReadRoots = absolutizeRoots(out.FSReadRoots, readBase)
		out.FSWriteRoots = absolutizeRoots(out.FSWriteRoots, writeBase)
	case readBase != "":
		out.BaseDir = readBase
		if writeBase != "" && writeBase != readBase {
			out.FSWriteRoots = absolutizeRoots(out.FSWriteRoots, writeBase)
		}
	case writeBase != "":
		out.BaseDir = writeBase
	}
	writeAllowed := a.AllowWrite && b.AllowWrite
	if out.ManifestPresent || a.fsWriteRestricted() || b.fsWriteRestricted() {
		if !writeAllowed {
			// A side forbids writes outright: no root can rescue them.
			if out.FSWriteRoots != nil {
				out.FSWriteRoots = []string{}
			}
			out.AllowWrite = false
		} else {
			out.AllowWrite = out.FSWriteRoots != nil && len(out.FSWriteRoots) > 0 || out.FSWriteRoots == nil
		}
	} else {
		out.AllowWrite = writeAllowed
	}
	return out
}

func absolutizeRoots(roots []string, base string) []string {
	if roots == nil {
		return nil
	}
	out := make([]string, len(roots))
	for i, r := range roots {
		out[i] = anchorSandboxRoot(r, base)
	}
	return out
}

// checkSandboxFSRead denies a read outside the manifest's read roots.
func (c *CallCtx) checkSandboxFSRead(path string) error {
	if c == nil || !c.Sandbox.active() || !c.Sandbox.fsReadRestricted() {
		return nil
	}
	if sandboxPathUnderRoots(path, c.Sandbox.FSReadRoots, c.Sandbox.BaseDir) {
		return nil
	}
	return rtErr(Span{}, "%s for path %q", sandboxErrFSRead, path)
}

// checkSandboxFSWritePath denies a write outside the manifest's write
// roots; without root restriction it falls back to the AllowWrite gate.
func (c *CallCtx) checkSandboxFSWritePath(path string) error {
	if c == nil || !c.Sandbox.active() {
		return nil
	}
	sb := c.Sandbox
	if sb.fsWriteRestricted() {
		if sandboxPathUnderRoots(path, sb.FSWriteRoots, sb.BaseDir) {
			return nil
		}
		return rtErr(Span{}, "%s %q", sandboxErrFSWrite, path)
	}
	if !sb.AllowWrite {
		return rtErr(Span{}, "%s", sandboxErrWrite)
	}
	return nil
}

// sandboxFSGuardC emits the opt-backend filesystem guard helpers: a
// lexical-clean + prefix check against roots baked in as absolute
// literals, compiled only when the matching -D guard define is passed
// (see compileOptArtifact). Empty string when neither side restricts.
func sandboxFSGuardC(sb *SandboxConfig) string {
	if sb == nil || !sb.active() {
		return ""
	}
	readR, writeR := sb.fsReadRestricted(), sb.fsWriteRestricted()
	if !readR && !writeR {
		return ""
	}
	var b strings.Builder
	b.WriteString("#include <unistd.h>\n")
	guardList := func(name, define string, roots []string) {
		fmt.Fprintf(&b, "#ifdef %s\n", define)
		fmt.Fprintf(&b, "static const char* %s[] = {", name)
		for _, r := range roots {
			b.WriteString(cQuote(anchorSandboxRoot(r, sb.BaseDir)))
			b.WriteString(", ")
		}
		b.WriteString("0};\n")
		fmt.Fprintf(&b, "static int %s_ok(VStr p);\n", name)
		b.WriteString("#endif\n")
	}
	if readR {
		guardList("vrt_sb_read_roots", "VRT_SANDBOX_FS_READ_GUARD", sb.FSReadRoots)
	}
	if writeR {
		guardList("vrt_sb_write_roots", "VRT_SANDBOX_FS_WRITE_GUARD", sb.FSWriteRoots)
	}
	b.WriteString(`
static int vrt_sb_path_under(const char* cand, const char* root) {
    size_t rl = strlen(root);
    if (strcmp(cand, root) == 0) return 1;
    if (rl == 1 && root[0] == '/') return cand[0] == '/';
    return strncmp(cand, root, rl) == 0 && cand[rl] == '/';
}
static int vrt_sb_cand_ok(const char* joined, const char* const* roots, int nroots) {
    char out[8192];
    size_t offs[512];
    int ncomp = 0;
    size_t olen = 0;
    out[0] = 0;
    const char* p = joined;
    while (*p) {
        while (*p == '/') p++;
        if (!*p) break;
        const char* s = p;
        while (*p && *p != '/') p++;
        size_t clen = (size_t)(p - s);
        if (clen == 1 && s[0] == '.') continue;
        if (clen == 2 && s[0] == '.' && s[1] == '.') {
            if (ncomp > 0) { ncomp--; olen = offs[ncomp]; out[olen] = 0; }
            continue;
        }
        if (ncomp >= 512 || olen + 1 + clen >= sizeof(out)) return 0;
        offs[ncomp++] = olen;
        out[olen++] = '/';
        memcpy(out + olen, s, clen);
        olen += clen;
        out[olen] = 0;
    }
    if (olen == 0) { out[0] = '/'; out[1] = 0; }
    for (int i = 0; i < nroots; i++) {
        if (vrt_sb_path_under(out, roots[i])) return 1;
    }
    return 0;
}
static int vrt_sb_resolve_ok(VStr pv, const char* const* roots, int nroots) {
    static VRT_COV_TLS char joined[16384];
    if (pv.len > 0 && pv.data[0] == '/') {
        if ((size_t)pv.len >= sizeof(joined)) return 0;
        memcpy(joined, pv.data, (size_t)pv.len);
        joined[pv.len] = 0;
    } else {
        char cwd[4096];
        if (!getcwd(cwd, sizeof(cwd))) return 0;
        int n = snprintf(joined, sizeof(joined), "%s/%.*s", cwd, (int)pv.len, pv.data);
        if (n < 0 || (size_t)n >= sizeof(joined)) return 0;
    }
    return vrt_sb_cand_ok(joined, roots, nroots);
}
`)
	if readR {
		fmt.Fprintf(&b, "#ifdef VRT_SANDBOX_FS_READ_GUARD\nstatic int vrt_sb_read_roots_ok(VStr p) { return vrt_sb_resolve_ok(p, vrt_sb_read_roots, %d); }\n#endif\n", len(sb.FSReadRoots))
	}
	if writeR {
		fmt.Fprintf(&b, "#ifdef VRT_SANDBOX_FS_WRITE_GUARD\nstatic int vrt_sb_write_roots_ok(VStr p) { return vrt_sb_resolve_ok(p, vrt_sb_write_roots, %d); }\n#endif\n", len(sb.FSWriteRoots))
	}
	return b.String()
}
