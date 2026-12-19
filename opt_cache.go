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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Cache hit/miss/store counters (process-lifetime), observable via
// optCacheStats and, per event, on stderr with VANTA_CACHE_DEBUG=1.
var (
	optCacheStatHits   atomic.Int64
	optCacheStatMisses atomic.Int64
	optCacheStatStores atomic.Int64
)

func optCacheStats() (hits, misses, stores int64) {
	return optCacheStatHits.Load(), optCacheStatMisses.Load(), optCacheStatStores.Load()
}

func optCacheLog(format string, args ...interface{}) {
	if os.Getenv("VANTA_CACHE_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "vanta cache: "+format+"\n", args...)
	}
}

// optDepHash hashes the transitive non-stdlib import graph of mainFile:
// every reachable imported file's absolute path plus its content hash,
// sorted. The generated C already inlines imports, so this is
// belt-and-braces dependency awareness for the cache key (e.g. an
// imported file whose contents change without changing generated C via
// dead-code elision still invalidates). Unreadable files contribute a
// <missing> marker. The main file itself is excluded (its content is
// already in cSrc).
func optDepHash(mainFile string) string {
	if mainFile == "" || strings.HasPrefix(mainFile, "<") {
		return ""
	}
	seen := map[string]bool{}
	var entries []string
	queue := []string{mainFile}
	isMain := true
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			entries = append(entries, path+"<missing>")
			isMain = false
			continue
		}
		if !isMain {
			sum := sha256.Sum256(data)
			entries = append(entries, path+"="+hex.EncodeToString(sum[:]))
		}
		isMain = false
		prog, perr := ParseSource(string(data), path)
		if perr != nil {
			continue
		}
		dir := filepath.Dir(path)
		for _, st := range prog {
			imp, ok := st.(*ImportStmt)
			if !ok || stdlibNames[imp.Path] {
				continue
			}
			queue = append(queue, resolveImportPath(imp.Path, dir))
		}
	}
	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------------------
// Content-addressed cache for `vanta build --opt` (and every caller of
// compileOptArtifact: `vanta run --opt`, `vanta test --opt`, bench).
//
// Design
//   - Location: $VANTA_CACHE_DIR if set, else
//     os.UserCacheDir()/vanta/optcache (e.g. ~/Library/Caches/vanta/optcache
//     on macOS, $XDG_CACHE_HOME/vanta/optcache or ~/.cache/vanta/optcache
//     on Linux).
//   - VANTA_NO_CACHE=1 (any value other than "" or "0") disables the cache
//     entirely: no lookups, no stores, builds compile straight to outPath
//     exactly as before the cache existed.
//   - Key: SHA-256 over length-prefixed fields — generated C source,
//     generated header (lib/freestanding), compiler path + first line of
//     `cc --version`, vanta version + commit, GOOS/GOARCH, artifact kind
//     (exe / lib-static / lib-shared / freestanding-obj), debug/lib/
//     freestanding/TSan flags, the --target triple and reproducible /
//     SOURCE_DATE_EPOCH configuration (opt_target.go), measured-tuning
//     flags (--lto/--vec/--pgo-generate path/--pgo-use path + profile
//     content hash; see opt_flags.go), working
//     DWARF comp_dir depends on it), effective FFI + OpenSSL cflags/ldflags,
//     and the contents of any local files those flags reference (linked
//     .a/.o/.so, headers under non-system -I dirs). A toolchain or Vanta
//     upgrade therefore cannot be served a stale artifact.
//   - Entry: the final artifact bytes in a file named by the key hex, plus
//     a `<key>.sha256` sidecar holding the hex SHA-256 of the artifact.
//     Both are installed with temp-file + rename, so concurrent readers
//     only ever see complete entries. A lookup verifies the artifact hash
//     against the sidecar; any mismatch/missing piece is treated as a miss
//     and the build falls back to compiling (then overwrites the entry).
//   - On a hit the cached bytes are installed to outPath with the same
//     temp-file-beside-output + rename used for bytecode builds, so a
//     failed build never leaves a truncated executable. On a miss the
//     compiler writes to a staging file which is then stored and installed
//     the same way.
//   - Growth cap: after each store, if the cache directory exceeds
//     optCacheMaxBytes (2 GiB by default), oldest entries (by mtime,
//     artifact + sidecar together) are deleted until it is back under.
//     Eviction is best-effort and never fails a build.
//   - The cache is strictly an optimisation: every failure path (no cache
//     dir, unwritable dir, corrupt entry, probe failure) falls back to a
//     normal compile. Nothing here can make a build fail that would
//     otherwise succeed, except installing to an unwritable output
//     directory, which fails exactly like `cc -o <out>` would.
//
// Known limits: system libraries/headers reached via -l/-L or system -I
// prefixes (/usr, /opt/homebrew, /usr/local) are covered only by the
// compiler-version component of the key, not by content hashing.

const optCacheMaxBytesDefault = int64(2 << 30) // 2 GiB

// optCacheMaxBytes is a var (not a const) so tests can shrink it.
var optCacheMaxBytes = optCacheMaxBytesDefault

func optCacheEnabled() bool {
	v := os.Getenv("VANTA_NO_CACHE")
	return v == "" || v == "0"
}

func optCacheDir() (string, error) {
	if d := os.Getenv("VANTA_CACHE_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "vanta", "optcache"), nil
}

// optArtifactKind classifies an --opt output the way compileOptArtifact's
// branches do, so the cache key distinguishes artifacts that merely share
// C source (executable vs static lib vs shared lib vs freestanding .o).
func optArtifactKind(opts optBuildOpts, outPath string) string {
	switch {
	case opts.Freestanding:
		return "freestanding-obj"
	case opts.Lib:
		if ext := filepath.Ext(outPath); ext == ".dylib" || ext == ".so" {
			return "lib-shared"
		}
		return "lib-static"
	default:
		return "exe"
	}
}

// optCachePerm is the mode installed artifacts get: executables and shared
// libraries are runnable/linkable directly, archives and objects are 0644.
func optCachePerm(kind string) os.FileMode {
	if kind == "exe" || kind == "lib-shared" {
		return 0755
	}
	return 0644
}

var (
	optCCVersionMu    sync.Mutex
	optCCVersionCache = map[string]string{} // cc path -> first --version line ("" = unusable)
)

// optCCVersion returns the first line of `cc --version`, cached per compiler
// path for the life of the process. ok=false means the probe failed and the
// cache must not be used for this build.
func optCCVersion(cc string) (string, bool) {
	optCCVersionMu.Lock()
	defer optCCVersionMu.Unlock()
	if v, seen := optCCVersionCache[cc]; seen {
		return v, v != ""
	}
	v := ""
	if out, err := exec.Command(cc, "--version").Output(); err == nil {
		line := string(out)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		v = strings.TrimSpace(line)
	}
	optCCVersionCache[cc] = v
	return v, v != ""
}

func optCacheWriteField(h interface{ Write([]byte) (int, error) }, s string) {
	fmt.Fprintf(h, "%d:", len(s))
	h.Write([]byte(s))
	h.Write([]byte{0})
}

// optCacheKey hashes every input that can change the artifact bytes.
func optCacheKey(cSrc, hdrSrc string, opts optBuildOpts, kind, cc, ccVersion string, cflags, ldflags []string) string {
	h := sha256.New()
	io_write := func(s string) { h.Write([]byte(s)) }
	// v2: tuning flags (--lto/--vec/PGO) joined the key; the format
	// change alone invalidates every v1 entry.
	io_write("vanta-opt-cache-v2\x00")
	optCacheWriteField(h, vantaVersion+"+"+vantaCommit)
	// Compiler identity: basename + version line (not the full path, so a
	// PATH reshuffle between two installs of the same compiler still hits;
	// a genuinely different compiler reports a different version line).
	optCacheWriteField(h, filepath.Base(cc))
	optCacheWriteField(h, ccVersion)
	optCacheWriteField(h, runtime.GOOS+"/"+runtime.GOARCH)
	optCacheWriteField(h, kind)
	// Cross-compilation target and reproducible-build configuration
	// change the artifact bytes (clang --target, prefix maps, epoch,
	// stripping, dropped -march=native), so they are key components.
	repro, _ := optReproEffective(opts)
	epoch := strings.TrimSpace(opts.SourceDateEpoch)
	if epoch == "" {
		epoch = strings.TrimSpace(os.Getenv("SOURCE_DATE_EPOCH"))
	}
	optCacheWriteField(h, "target="+opts.Target)
	fmt.Fprintf(h, "repro=%v epoch=%s\x00", repro.enabled, epoch)
	// -march=native/-mcpu=native is only passed for non-debug host
	// executable builds without --target/--reproducible; the key must
	// reflect whether it will actually be used.
	nativeArch := ""
	if kind == "exe" && !opts.Debug && opts.Target == "" && !repro.enabled {
		nativeArch = optNativeArchFlag(runtime.GOARCH)
	}
	optCacheWriteField(h, nativeArch)
	// Every sanitizer selector changes the compile flags (optSanitizerArgs):
	// keying only TSan served an ASan binary to a later UBSan run (whose
	// leak detection is on), failing CI with spurious LeakSanitizer reports.
	fmt.Fprintf(h, "debug=%v lib=%v freestanding=%v tsan=%v asan=%v ubsan=%v\x00",
		opts.Debug, opts.Lib, opts.Freestanding, os.Getenv("VANTA_OPT_TSAN") != "",
		os.Getenv("VANTA_OPT_ASAN") != "", os.Getenv("VANTA_OPT_UBSAN") != "")
	// Measured tuning flags (opt_flags.go): presence, resolved spelling
	// when known, PGO paths, and the PGO profile *content* hash — a
	// retrained profile must never be served a stale artifact.
	fmt.Fprintf(h, "lto=%v vec=%v pgoGenerate=%q pgoUse=%q\x00",
		opts.LTO, opts.Vec, opts.PGOGenerate, opts.PGOUse)
	optCacheWriteField(h, "ltoFlag="+opts.LTOFlag)
	optCacheWriteField(h, "vecFlag="+opts.VecFlag)
	optCacheWriteField(h, "pgoUseHash="+optPGOUseKeyHash(opts))
	// Sandbox config changes the artifact (rlimits helper in the C source
	// plus -DVRT_SANDBOX_* guards supplied at compile time, which are not
	// part of cSrc), so it must be part of the key — otherwise a denied
	// build could be served for an allowed one (and vice versa).
	if opts.Sandbox.Active() {
		sb := opts.Sandbox
		fmt.Fprintf(h, "sandbox=on net=%v proc=%v write=%v ffi=%v memMB=%d timeSec=%g outBytes=%d fsRead=%q fsWrite=%q\x00",
			sb.AllowNet, sb.AllowProc, sb.AllowWrite, sb.AllowFFI, sb.MemLimitMB, sb.TimeLimitSec, sb.OutputLimitBytes, sb.FSReadRoots, sb.FSWriteRoots)
	} else {
		h.Write([]byte("sandbox=off\x00"))
	}
	if opts.Debug {
		// DWARF comp_dir is the compiler's working directory.
		if wd, err := os.Getwd(); err == nil {
			optCacheWriteField(h, "cwd="+wd)
		}
	}
	optCacheWriteField(h, strings.Join(cflags, "\x00"))
	optCacheWriteField(h, strings.Join(ldflags, "\x00"))
	optCacheHashReferencedFiles(h, append(append([]string{}, cflags...), ldflags...))
	optCacheWriteField(h, "deps="+opts.DepHash)
	optCacheWriteField(h, hdrSrc)
	optCacheWriteField(h, cSrc)
	return hex.EncodeToString(h.Sum(nil))
}

// optCacheHashReferencedFiles folds the contents of local files named by
// linker/compiler flags into the key hash: files passed directly to the
// linker (local .a/.o/.so/.dylib) and regular files directly inside
// non-system -I directories. Missing paths contribute only their name, so
// a library appearing later still changes the key via the flag text itself.
func optCacheHashReferencedFiles(h interface{ Write([]byte) (int, error) }, flags []string) {
	hashFile := func(p string) {
		optCacheWriteField(h, "file="+p)
		data, err := os.ReadFile(p)
		if err != nil {
			return
		}
		sum := sha256.Sum256(data)
		optCacheWriteField(h, hex.EncodeToString(sum[:]))
	}
	for _, f := range flags {
		switch {
		case strings.HasPrefix(f, "-I"):
			dir := strings.TrimPrefix(f, "-I")
			if optCacheIsSystemDir(dir) {
				continue
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				optCacheWriteField(h, "idir="+dir+" (absent)")
				continue
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if e.Type().IsRegular() {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, n := range names {
				hashFile(filepath.Join(dir, n))
			}
		case strings.HasPrefix(f, "-"):
			// -L/-l/-D/... system resolution is covered by the compiler
			// version component of the key.
		default:
			if st, err := os.Stat(f); err == nil && st.Mode().IsRegular() {
				hashFile(f)
			}
		}
	}
}

func optCacheIsSystemDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	for _, p := range []string{"/usr", "/usr/local", "/opt/homebrew", "/opt"} {
		if abs == p || strings.HasPrefix(abs, p+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// optCacheLookup returns the cached artifact for key if a complete,
// hash-verified entry exists. Any problem (absent, unreadable, corrupt,
// sidecar mismatch) is a miss: ok=false.
func optCacheLookup(dir, key string) (data []byte, ok bool) {
	raw, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil || len(raw) == 0 {
		optCacheStatMisses.Add(1)
		optCacheLog("miss key=%s (absent)", key[:12])
		return nil, false
	}
	meta, err := os.ReadFile(filepath.Join(dir, key+".sha256"))
	if err != nil {
		optCacheStatMisses.Add(1)
		optCacheLog("miss key=%s (no sidecar)", key[:12])
		return nil, false
	}
	want := strings.TrimSpace(string(meta))
	sum := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
		optCacheStatMisses.Add(1)
		optCacheLog("miss key=%s (corrupt)", key[:12])
		return nil, false // corrupt or racing store: recompile
	}
	optCacheStatHits.Add(1)
	optCacheLog("hit key=%s", key[:12])
	return raw, true
}

// optCacheStore installs artifact bytes under key (temp file + rename for
// both the artifact and its sidecar) and then evicts oldest-first if the
// cache grew past optCacheMaxBytes. Best-effort: errors are swallowed
// because the caller already has a successfully built artifact installed.
func optCacheStore(dir, key string, data []byte) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	writeAtomic := func(dst string, b []byte, perm os.FileMode) error {
		f, err := os.CreateTemp(dir, ".tmp-*")
		if err != nil {
			return err
		}
		tmp := f.Name()
		if _, err := f.Write(b); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
		if err := f.Close(); err != nil {
			os.Remove(tmp)
			return err
		}
		os.Chmod(tmp, perm)
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return err
		}
		return nil
	}
	if err := writeAtomic(filepath.Join(dir, key), data, 0644); err != nil {
		return
	}
	sum := sha256.Sum256(data)
	// Sidecar last: a reader that sees a fresh artifact with a stale or
	// missing sidecar simply misses and recompiles.
	_ = writeAtomic(filepath.Join(dir, key+".sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0644)
	optCacheStatStores.Add(1)
	optCacheLog("store key=%s", key[:12])
	optCacheEvict(dir, optCacheMaxBytes)
}

func isOptCacheKeyName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, r := range name {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// optCacheEvict deletes oldest cache entries (artifact + sidecar pair)
// until the managed files in dir total at most maxBytes. Best-effort.
func optCacheEvict(dir string, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type ent struct {
		key     string
		size    int64
		modTime int64 // unixnano
	}
	var ents []ent
	var total int64
	for _, e := range entries {
		name := e.Name()
		isSide := strings.HasSuffix(name, ".sha256")
		key := strings.TrimSuffix(name, ".sha256")
		if !isOptCacheKeyName(key) {
			continue // temp files and anything foreign: leave alone
		}
		st, err := e.Info()
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		total += st.Size()
		if isSide {
			// bill sidecar bytes to its artifact entry
			for i := range ents {
				if ents[i].key == key {
					ents[i].size += st.Size()
				}
			}
			continue
		}
		ents = append(ents, ent{key: key, size: st.Size(), modTime: st.ModTime().UnixNano()})
	}
	if total <= maxBytes {
		return
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].modTime < ents[j].modTime })
	for _, e := range ents {
		if total <= maxBytes {
			break
		}
		os.Remove(filepath.Join(dir, e.key))
		os.Remove(filepath.Join(dir, e.key+".sha256"))
		total -= e.size
	}
}

// optCacheInstall writes data to outPath atomically: a temp file beside the
// destination (same filesystem) renamed into place, with perm applied.
func optCacheInstall(outPath string, data []byte, perm os.FileMode) error {
	abs := outPath
	if a, err := filepath.Abs(outPath); err == nil {
		abs = a
	}
	dir := filepath.Dir(abs)
	f, err := os.CreateTemp(dir, "."+filepath.Base(abs)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
