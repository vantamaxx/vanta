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
	"sync"
	"unicode"
)

// Zero-GC Optimizing C11/LLVM-Clang AOT Backend (`vanta build --opt`, `vanta run --opt`).
// Compiles statically typed Vanta programs directly to zero-GC C11 with:
// - Stack-allocated value structs, tagged-union enums, and tuples
// - Unboxed contiguous typed vectors (int64_t, double, uint8_t, VStr, structs/enums)
// - Bump-arena fast string formatting & single-allocation join
// - Hardware-vectorized SIMD loops (#pragma clang loop vectorize(enable))
// - Deterministic RAII scope-exit drops
// - Compiled via clang -O3 -mcpu=native / -march=native (or cc -O3)

type optError struct{ msg string }

func (e optError) Error() string { return e.msg }

const optRuntimeHeader = `#if defined(__APPLE__)
#ifndef _DARWIN_C_SOURCE
#define _DARWIN_C_SOURCE
#endif
#elif !defined(_POSIX_C_SOURCE)
#define _POSIX_C_SOURCE 200809L
#endif
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <stdbool.h>
#include <string.h>
#include <math.h>
#include <time.h>
#include <ctype.h>
#include <pthread.h>
#include <unistd.h>

// Forward declarations: LSan-ignore allocation wrappers (defined by the
// vec-grow section below; declared here so every assembly order sees
// them before first use).
static inline void* v_lsan_malloc(size_t vlt_n);
static inline void* v_lsan_realloc(void* vlt_p, size_t vlt_n);
#include <setjmp.h>
#include <errno.h>
#include <signal.h>
#include <sys/mman.h>

// One print statement writes its whole line at once when fibers run in parallel.
#ifdef VRT_FIBERS
#define VRT_PRINT_LOCK() flockfile(stdout)
#define VRT_PRINT_UNLOCK() funlockfile(stdout)
#else
#define VRT_PRINT_LOCK() ((void)0)
#define VRT_PRINT_UNLOCK() ((void)0)
#endif

// ---- Strings (value slice: zero-copy pass & O(1) byte len) ----
typedef struct {
    const char* data;
    int64_t len;
} VStr;

static inline VStr v_str_lit(const char* s, int64_t len) {
    VStr r = {s, len};
    return r;
}

// ---- Zero-GC Exception Stack (try / catch / throw) ----
// Handler frames live on the C stack of the function containing the try and
// are chained per thread, so nesting depth is unbounded and a throw on a
// par-for worker thread can never jump into another thread's frame.
#define VRT_MAX_CALL_DEPTH 4096
// The program body runs on a big-stack thread (see the generated main)
// which sets vrt_deep_ok, raising the effective limit there to match the
// interpreter/VM; auxiliary threads keep the conservative bound so a
// deep recursion inside a fiber/par-for worker errors cleanly instead of
// overflowing a small C stack.
static _Thread_local int vrt_deep_ok = 0;
#define VRT_DEPTH_LIMIT (vrt_deep_ok ? 262144 : VRT_MAX_CALL_DEPTH)
static int vrt_argc = 0;
static char** vrt_argv = NULL;
typedef struct VTry { jmp_buf jb; struct VTry* prev; int64_t call_depth; } VTry;
static _Thread_local VTry* vrt_try_top = NULL;
static _Thread_local int64_t vrt_call_depth = 0;
static _Thread_local VStr v_exc_msg;
static _Thread_local const char* vrt_exc_kind = "uncaught exception: ";
// Thrown-payload side channel: the typed (VJson) form of the in-flight
// exception, next to its message text above. VJson is defined by the data
// runtime emitted after this header, so only the string setter is declared
// here; its definition (and v_exc_json itself) follows the data runtime, or
// is an empty stub when that runtime is absent. vrt_raise resets the side
// channel to the message string; v_throw_json (post-data-runtime) sets the
// real payload and re-raises through vrt_raise_keep, which preserves it.
static void vrt_exc_json_str(VStr msg);
// Locals mutated inside a try body have their address published here so the C
// compiler must keep them in memory across setjmp/longjmp (no stale registers).
static _Thread_local void* volatile vrt_escape_sink;
#define V_KEEP(p) (vrt_escape_sink = (void*)(p))

__attribute__((noinline, cold, noreturn))
static void vrt_raise(VStr msg, const char* uncaught_prefix) {
    VTry* t = vrt_try_top;
    if (t) {
        v_exc_msg = msg;
        vrt_exc_json_str(msg);
        vrt_exc_kind = uncaught_prefix;
        vrt_call_depth = t->call_depth;
        vrt_try_top = t->prev;
        longjmp(t->jb, 1);
    }
    fflush(stdout);
    fprintf(stderr, "%s%.*s\n", uncaught_prefix, (int)msg.len, msg.data);
    exit(1);
}
__attribute__((noinline, cold, noreturn))
static void v_throw_str(VStr msg) { vrt_raise(msg, "uncaught exception: "); }
// Re-raise that leaves the typed payload side channel untouched (the caller
// has already set it, or saved and restored it across finally/defer code).
// The exit block below must stay byte-identical to vrt_raise's so the
// covHeader uncaught-report rewrite patches both.
__attribute__((noinline, cold, noreturn))
static void vrt_raise_keep(VStr msg, const char* uncaught_prefix) {
    VTry* t = vrt_try_top;
    if (t) {
        v_exc_msg = msg;
        vrt_exc_kind = uncaught_prefix;
        vrt_call_depth = t->call_depth;
        vrt_try_top = t->prev;
        longjmp(t->jb, 1);
    }
    fflush(stdout);
    fprintf(stderr, "%s%.*s\n", uncaught_prefix, (int)msg.len, msg.data);
    exit(1);
}
__attribute__((noinline, cold, noreturn))
static void vrt_rt_error(const char* msg) { vrt_raise(v_str_lit(msg, (int64_t)strlen(msg)), "runtime error: "); }
__attribute__((noinline, cold, noreturn))
static void vrt_contract_fail(const char* msg, int64_t len) { vrt_raise(v_str_lit(msg, len), ""); }
__attribute__((noinline, cold, noreturn))
static void vrt_die(const char* msg) {
#ifdef VRT_SANDBOX_MEM_BYTES
    // Under --sandbox --mem-limit an allocation failure IS the limit: where
    // the kernel enforces RLIMIT_AS (Linux) malloc/mmap fail before the
    // arena accounting trips, so report it with the sandbox's own message.
    if (strcmp(msg, "out of memory") == 0) msg = "sandbox: memory limit exceeded";
#endif
    fflush(stdout);
    fprintf(stderr, "%s\n", msg);
    exit(1);
}

// ---- Per-function defer stack (LIFO on normal return, ?, or throw unwind) ----
typedef struct VDeferNode {
    void (*fn)(void*);
    void* arg;
    struct VDeferNode* prev;
} VDeferNode;
static inline void vrt_defer_push(VDeferNode** top, void (*fn)(void*), void* arg) {
    VDeferNode* n = (VDeferNode*)malloc(sizeof(VDeferNode));
    if (!n) vrt_die("out of memory");
    n->fn = fn;
    n->arg = arg;
    n->prev = *top;
    *top = n;
}
static inline void vrt_defer_run(VDeferNode** top) {
    while (*top) {
        VDeferNode* n = *top;
        *top = n->prev;
        void (*fn)(void*) = n->fn;
        void* arg = n->arg;
        free(n);
        if (fn) fn(arg);
    }
}
// Run nodes pushed after stop was saved (try/catch unwinding to a
// handler inside the same function), preserving everything below it.
static inline void vrt_defer_run_to(VDeferNode** top, VDeferNode* stop) {
    while (*top && *top != stop) {
        VDeferNode* n = *top;
        *top = n->prev;
        void (*fn)(void*) = n->fn;
        void* arg = n->arg;
        free(n);
        if (fn) fn(arg);
    }
}

// ---- Checked indexing: one unsigned compare on the hot path ----
__attribute__((noinline, cold))
static int64_t vrt_idx_slow(int64_t i, int64_t len, int kind) {
    if (i < 0 && i + len >= 0) return i + len; // negative index counts from the end
    static const char* const names[3] = {"list", "array", "bytes"};
    char* p = (char*)malloc(80);
    if (!p) vrt_die("out of memory");
    int n = snprintf(p, 80, "%s index out of range (len %lld)", names[kind], (long long)len);
    vrt_raise(v_str_lit(p, n), "runtime error: ");
}
static inline int64_t vrt_idx(int64_t i, int64_t len, int kind) {
    if (__builtin_expect((uint64_t)i >= (uint64_t)len, 0)) return vrt_idx_slow(i, len, kind);
    return i;
}
// Byte-range check for raw buffer multi-byte accessors (no negative offsets).
static inline int64_t vrt_raw_off(int64_t off, int64_t width, int64_t len) {
    if (__builtin_expect(off < 0 || off > len - width, 0)) (void)vrt_idx_slow(len, len, 2);
    return off;
}

// ---- Defined integer semantics (checked overflow, division, and shifts; explicit wrapping) ----
static inline int64_t vrt_iadd(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_add_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_isub(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_sub_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_imul(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_mul_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_ineg(int64_t a) {
    if (__builtin_expect(a == INT64_MIN, 0)) vrt_rt_error("integer overflow");
    return -a;
}
static inline int64_t vrt_wadd(int64_t a, int64_t b) { return (int64_t)((uint64_t)a + (uint64_t)b); }
static inline int64_t vrt_wsub(int64_t a, int64_t b) { return (int64_t)((uint64_t)a - (uint64_t)b); }
static inline int64_t vrt_wmul(int64_t a, int64_t b) { return (int64_t)((uint64_t)a * (uint64_t)b); }
static inline int64_t vrt_idiv(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("division by zero");
    if (__builtin_expect(a == INT64_MIN && b == -1, 0)) vrt_rt_error("integer overflow");
    return a / b;
}
static inline int64_t vrt_imod(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("modulo by zero");
    if (__builtin_expect(a == INT64_MIN && b == -1, 0)) vrt_rt_error("integer overflow");
    return a % b;
}
static inline int64_t vrt_shl(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) {
        if (b < 0) vrt_rt_error("negative shift count");
        vrt_rt_error("shift count out of range");
    }
    return (int64_t)((uint64_t)a << b);
}
static inline int64_t vrt_shr(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) {
        if (b < 0) vrt_rt_error("negative shift count");
        vrt_rt_error("shift count out of range");
    }
    return a >> b;
}
static inline int64_t vrt_iabs(int64_t a) {
    if (__builtin_expect(a == INT64_MIN, 0)) vrt_rt_error("integer overflow");
    return a < 0 ? -a : a;
}
// checked float -> int64 conversion: errors on NaN, Inf, and out-of-range.
static inline int64_t vrt_f2i(double d) {
    if (__builtin_expect(d != d, 0)) vrt_rt_error("cannot convert NaN to int");
    if (__builtin_expect(d == __builtin_huge_val() || d == -__builtin_huge_val(), 0)) vrt_rt_error("cannot convert inf to int");
    if (__builtin_expect(d >= 9223372036854775808.0 || d < -9223372036854775808.0, 0)) vrt_rt_error("integer overflow");
    return (int64_t)d;
}
// checked string -> int64 conversion matching Go/VM int(string) semantics.
static inline int64_t vrt_s2i(VStr s) {
    const char* p = s.data;
    int64_t n = s.len;
    while (n > 0 && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r' || *p == '\v' || *p == '\f')) { p++; n--; }
    while (n > 0 && (p[n-1] == ' ' || p[n-1] == '\t' || p[n-1] == '\n' || p[n-1] == '\r' || p[n-1] == '\v' || p[n-1] == '\f')) { n--; }
    if (n == 0) vrt_rt_error("cannot convert \"\" to int");
    bool neg = false;
    int64_t pos = 0;
    if (p[0] == '-') { neg = true; pos = 1; }
    else if (p[0] == '+') { pos = 1; }
    bool all_digits = pos < n;
    for (int64_t i = pos; i < n; i++) {
        if (p[i] < '0' || p[i] > '9') { all_digits = false; break; }
    }
    if (all_digits) {
        uint64_t limit = neg ? ((uint64_t)INT64_MAX + 1ULL) : (uint64_t)INT64_MAX;
        uint64_t acc = 0;
        for (int64_t i = pos; i < n; i++) {
            uint64_t d = (uint64_t)(p[i] - '0');
            if (__builtin_expect(acc > (limit - d) / 10ULL, 0)) vrt_rt_error("integer overflow");
            acc = acc * 10ULL + d;
        }
        if (neg) {
            if (acc == ((uint64_t)INT64_MAX + 1ULL)) return INT64_MIN;
            return -(int64_t)acc;
        }
        return (int64_t)acc;
    }
    if (n < 127) {
        char buf[128];
        memcpy(buf, p, (size_t)n);
        buf[n] = '\0';
        char* end = NULL;
        double dv = strtod(buf, &end);
        if (end == buf + n) return vrt_f2i(dv);
    }
    vrt_rt_error("cannot convert string to int");
    return 0;
}

// ---- Bump arena for ultra-fast zero-free string & buffer allocations ----
typedef struct VChunk {
    struct VChunk* next;
    size_t cap;
    size_t used;
    size_t total;
    char data[];
} VChunk;

typedef struct {
    VChunk* cur;
    bool freed;
} VArena;

#ifdef VRT_FIBERS
static _Thread_local VArena v_str_arena = {NULL, false}; // one arena per worker thread
#else
static VArena v_str_arena = {NULL, false};
#endif

// Freed arena chunks stay mapped but PROT_NONE: a read of freed arena
// memory faults, and the SIGSEGV handler below reports it as the
// interpreter's "use after arena free" error instead of crashing.
static struct { uintptr_t lo, hi; } vrt_freed_ranges[8192];
static int vrt_freed_count = 0;
static void vrt_segv_handler(int sig, siginfo_t* info, void* uctx) {
    (void)sig; (void)uctx;
    uintptr_t addr = (uintptr_t)info->si_addr;
    for (int i = 0; i < vrt_freed_count; i++) {
        if (addr >= vrt_freed_ranges[i].lo && addr < vrt_freed_ranges[i].hi) {
            char buf[1024];
            const char* pos = vrt_pos;
            int n;
            if (pos && pos[0]) {
                n = snprintf(buf, sizeof(buf), "%s: use after arena free\n", pos);
            } else {
                n = snprintf(buf, sizeof(buf), "use after arena free\n");
            }
            if (n > 0) { ssize_t w = write(2, buf, (size_t)n < sizeof(buf) ? (size_t)n : sizeof(buf) - 1); (void)w; }
            _exit(1);
        }
    }
    signal(sig, SIG_DFL);
    raise(sig);
    _exit(139);
}
static inline void vrt_check_alive(void* p, const char* pos) {
    if (!vrt_freed_count) return;
    uintptr_t a = (uintptr_t)p;
    for (int i = 0; i < vrt_freed_count; i++) {
        if (a >= vrt_freed_ranges[i].lo && a < vrt_freed_ranges[i].hi) {
            char buf[1024];
            int n = (pos && pos[0]) ? snprintf(buf, sizeof(buf), "%s: use after arena free\n", pos) : snprintf(buf, sizeof(buf), "use after arena free\n");
            if (n > 0) { ssize_t w = write(2, buf, (size_t)n < sizeof(buf) ? (size_t)n : sizeof(buf) - 1); (void)w; }
            _exit(1);
        }
    }
}
static void vrt_install_segv(void) {
    static int once = 0;
    if (once) return;
    once = 1;
    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_sigaction = vrt_segv_handler;
    sa.sa_flags = SA_SIGINFO;
    sigaction(SIGSEGV, &sa, NULL);
#ifdef SIGBUS
    sigaction(SIGBUS, &sa, NULL);
#endif
}

#ifdef VRT_SANDBOX_MEM_BYTES
// Cumulative arena allocation accounting for --sandbox --mem-limit: a
// backstop for platforms whose kernel ignores RLIMIT_AS (macOS). Counts
// logical arena bytes handed out; direct malloc() vec buffers are covered
// by RLIMIT_AS where the kernel enforces it.
static int64_t vrt_sandbox_mem_used = 0;
#endif
static inline void* v_arena_alloc_raw(VArena* a, size_t n) {
    if (a->freed) vrt_rt_error("allocation from freed arena");
    size_t align_n = (n + 7u) & ~7u;
#ifdef VRT_SANDBOX_MEM_BYTES
    vrt_sandbox_mem_used += (int64_t)align_n;
    if (vrt_sandbox_mem_used > (int64_t)VRT_SANDBOX_MEM_BYTES) vrt_die("sandbox: memory limit exceeded");
#endif
    if (!a->cur || a->cur->used + align_n > a->cur->cap) {
        size_t cap = align_n > (4u * 1024u * 1024u) ? align_n : (4u * 1024u * 1024u);
        size_t total = sizeof(VChunk) + cap;
        long ps = sysconf(_SC_PAGESIZE);
        if (ps <= 0) ps = 4096;
        total = (total + (size_t)ps - 1) & ~((size_t)ps - 1);
        VChunk* ch = (VChunk*)mmap(NULL, total, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
        if (ch == MAP_FAILED) vrt_die("out of memory");
        ch->next = a->cur;
        ch->cap = cap;
        ch->used = 0;
        ch->total = total;
        a->cur = ch;
    }
    void* p = a->cur->data + a->cur->used;
    a->cur->used += align_n;
    return p;
}

static inline VArena* v_arena_new(void) {
    vrt_install_segv();
    VArena* a = (VArena*)calloc(1, sizeof(VArena));
    return a;
}

static inline void v_arena_free(VArena* a) {
    if (!a || a->freed) return;
    VChunk* c = a->cur;
    while (c) {
        VChunk* nx = c->next;
        if (vrt_freed_count < 8192) {
            vrt_freed_ranges[vrt_freed_count].lo = (uintptr_t)c;
            vrt_freed_ranges[vrt_freed_count].hi = (uintptr_t)c + c->total;
            vrt_freed_count++;
        }
        mprotect(c, c->total, PROT_NONE);
        c = nx;
    }
    a->cur = NULL;
    a->freed = true;
}

static const char v_digits200[201] =
    "0001020304050607080910111213141516171819"
    "2021222324252627282930313233343536373839"
    "4041424344454647484950515253545556575859"
    "6061626364656667686970717273747576777879"
    "8081828384858687888990919293949596979899";

static inline int v_i64_to_buf(int64_t v, char* out) {
    char tmp[24];
    char* p = tmp + 24;
    uint64_t u;
    bool neg = v < 0;
    u = neg ? (uint64_t)(-(v + 1)) + 1u : (uint64_t)v;
    while (u >= 100u) {
        uint64_t r = (u % 100u) * 2u;
        u /= 100u;
        p -= 2;
        p[0] = v_digits200[r];
        p[1] = v_digits200[r + 1];
    }
    if (u < 10u) {
        *--p = (char)('0' + u);
    } else {
        uint64_t r = u * 2u;
        p -= 2;
        p[0] = v_digits200[r];
        p[1] = v_digits200[r + 1];
    }
    if (neg) *--p = '-';
    int n = (int)((tmp + 24) - p);
    memcpy(out, p, (size_t)n);
    return n;
}

static inline VStr v_i64_str(int64_t v) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, 24);
    int n = v_i64_to_buf(v, p);
    p[n] = '\0';
    return v_str_lit(p, n);
}

// Shortest round-trip float formatting, identical to the interpreter
// (Go strconv 'g' with precision -1): exponent form when exp < -4 || exp >= 6.
static int vrt_f64_to_buf(double v, char* out) {
    if (v != v) { memcpy(out, "nan", 3); return 3; }
    if (v > 1.7976931348623157e308) { memcpy(out, "inf", 3); return 3; }
    if (v < -1.7976931348623157e308) { memcpy(out, "-inf", 4); return 4; }
    char e[48];
    if (v != 0 && v > -2.2250738585072014e-308 && v < 2.2250738585072014e-308) {
        // Subnormals carry fewer than 15 significant digits: search upwards.
        for (int p = 0; p <= 16; p++) {
            snprintf(e, sizeof e, "%.*e", p, v);
            if (strtod(e, NULL) == v) break;
        }
    } else {
        // Normal doubles: a 15-digit rendering that round-trips is the shortest
        // one once trailing zeros are trimmed; otherwise 16 or 17 digits.
        snprintf(e, sizeof e, "%.14e", v);
        if (strtod(e, NULL) != v) {
            snprintf(e, sizeof e, "%.15e", v);
            if (strtod(e, NULL) != v) snprintf(e, sizeof e, "%.16e", v);
        }
    }
    const char* s = e;
    char* o = out;
    if (*s == '-') { *o++ = '-'; s++; }
    char dig[24];
    int nd = 0;
    for (; *s && *s != 'e'; s++) {
        if (*s >= '0' && *s <= '9') dig[nd++] = *s;
    }
    int ex = (*s == 'e') ? atoi(s + 1) : 0;
    while (nd > 1 && dig[nd - 1] == '0') nd--;
    if (ex < -4 || ex >= 6) {
        *o++ = dig[0];
        if (nd > 1) { *o++ = '.'; memcpy(o, dig + 1, (size_t)(nd - 1)); o += nd - 1; }
        *o++ = 'e';
        *o++ = ex < 0 ? '-' : '+';
        int ax = ex < 0 ? -ex : ex;
        if (ax >= 100) { *o++ = (char)('0' + ax / 100); ax %= 100; }
        *o++ = (char)('0' + ax / 10);
        *o++ = (char)('0' + ax % 10);
    } else if (ex >= 0) {
        for (int i = 0; i <= ex; i++) *o++ = i < nd ? dig[i] : '0';
        if (nd > ex + 1) { *o++ = '.'; memcpy(o, dig + ex + 1, (size_t)(nd - ex - 1)); o += nd - ex - 1; }
    } else {
        *o++ = '0'; *o++ = '.';
        for (int i = 0; i < -ex - 1; i++) *o++ = '0';
        memcpy(o, dig, (size_t)nd); o += nd;
    }
    return (int)(o - out);
}

static inline VStr v_f64_str(double v) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, 48);
    int n = vrt_f64_to_buf(v, p);
    p[n] = '\0';
    return v_str_lit(p, n);
}

// Strings are indexed and measured in Unicode code points, like the interpreter.
static inline int64_t vrt_str_rune_len(VStr s) {
    int64_t n = 0;
    for (int64_t i = 0; i < s.len; i++) n += ((unsigned char)s.data[i] & 0xC0) != 0x80;
    return n;
}
static VStr vrt_str_at(VStr s, int64_t i) {
    int64_t n = vrt_str_rune_len(s);
    if (i < 0) i += n;
    if (i < 0 || i >= n) vrt_rt_error("string index out of range");
    int64_t pos = 0, k = 0;
    if (n == s.len) {
        pos = i;
    } else {
        for (; pos < s.len; pos++) {
            if (((unsigned char)s.data[pos] & 0xC0) != 0x80) { if (k == i) break; k++; }
        }
    }
    int64_t end = pos + 1;
    while (end < s.len && ((unsigned char)s.data[end] & 0xC0) == 0x80) end++;
    return v_str_lit(s.data + pos, end - pos);
}
static VStr vrt_str_slice(VStr s, int64_t lo, int64_t hi, bool has_lo, bool has_hi) {
    int64_t n = vrt_str_rune_len(s);
    if (!has_lo) lo = 0; else if (lo < 0) lo += n;
    if (!has_hi) hi = n; else if (hi < 0) hi += n;
    if (lo < 0) lo = 0;
    if (hi > n) hi = n;
    if (lo >= hi) return v_str_lit("", 0);
    int64_t b_lo = 0, b_hi = s.len;
    if (n == s.len) {
        b_lo = lo; b_hi = hi;
    } else {
        int64_t k = 0;
        for (int64_t p = 0; p <= s.len; p++) {
            if (p == s.len || (((unsigned char)s.data[p] & 0xC0) != 0x80)) {
                if (k == lo) b_lo = p;
                if (k == hi) { b_hi = p; break; }
                k++;
            }
        }
    }
    return v_str_lit(s.data + b_lo, b_hi - b_lo);
}
static inline VStr vrt_utf8_next(VStr s, int64_t* pos) {
    int64_t p = *pos;
    int64_t e = p + 1;
    while (e < s.len && (((unsigned char)s.data[e] & 0xC0) == 0x80)) e++;
    *pos = e;
    return v_str_lit(s.data + p, e - p);
}

static inline VStr v_bool_str(bool v) {
    return v ? v_str_lit("true", 4) : v_str_lit("false", 5);
}

static inline VStr v_str_concat(VStr a, VStr b) {
    int64_t n = a.len + b.len;
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)n + 1);
    if (a.len > 0) memcpy(p, a.data, (size_t)a.len);
    if (b.len > 0) memcpy(p + a.len, b.data, (size_t)b.len);
    p[n] = '\0';
    return v_str_lit(p, n);
}

// Fast-path for "prefix${int}" interpolation: single bump allocation, no malloc!
static inline VStr v_str_fmt_si(const char* prefix, int64_t plen, int64_t val) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)plen + 24);
    if (plen > 0) memcpy(p, prefix, (size_t)plen);
    int n = v_i64_to_buf(val, p + plen);
    p[plen + n] = '\0';
    return v_str_lit(p, plen + n);
}

static inline bool v_str_eq(VStr a, VStr b) {
    return a.len == b.len && (a.len == 0 || memcmp(a.data, b.data, (size_t)a.len) == 0);
}

static inline int v_str_cmp(VStr a, VStr b) {
    int64_t m = a.len < b.len ? a.len : b.len;
    int r = m > 0 ? memcmp(a.data, b.data, (size_t)m) : 0;
    if (r != 0) return r;
    return (a.len > b.len) - (a.len < b.len);
}

static inline VStr v_str_trim(VStr s) {
    int64_t lo = 0, hi = s.len;
    while (lo < hi && isspace((unsigned char)s.data[lo])) lo++;
    while (hi > lo && isspace((unsigned char)s.data[hi - 1])) hi--;
    return v_str_lit(s.data + lo, hi - lo);
}

static inline bool v_str_contains(VStr s, VStr sub) {
    if (sub.len == 0) return true;
    if (sub.len > s.len) return false;
    for (int64_t i = 0; i <= s.len - sub.len; i++) {
        if (memcmp(s.data + i, sub.data, (size_t)sub.len) == 0) return true;
    }
    return false;
}

// string.find / rfind / count: byte search (like Go's strings package)
// reported as rune indexes, matching the interpreter's rune indexing.
static inline int64_t v_str_runes_before(VStr s, int64_t byteIdx) {
    int64_t n = 0;
    for (int64_t i = 0; i < byteIdx; i++) {
        if (((unsigned char)s.data[i] & 0xC0) != 0x80) n++;
    }
    return n;
}
static inline int64_t v_str_rune_len(VStr s) { return v_str_runes_before(s, s.len); }
static inline int64_t v_str_find(VStr s, VStr sub) {
    if (sub.len == 0) return 0;
    if (sub.len > s.len) return -1;
    for (int64_t i = 0; i <= s.len - sub.len; i++) {
        if (memcmp(s.data + i, sub.data, (size_t)sub.len) == 0) return v_str_runes_before(s, i);
    }
    return -1;
}
static inline int64_t v_str_rfind(VStr s, VStr sub) {
    if (sub.len == 0) return v_str_rune_len(s);
    if (sub.len > s.len) return -1;
    for (int64_t i = s.len - sub.len; i >= 0; i--) {
        if (memcmp(s.data + i, sub.data, (size_t)sub.len) == 0) return v_str_runes_before(s, i);
    }
    return -1;
}
static inline int64_t v_str_count(VStr s, VStr sub) {
    if (sub.len == 0) return v_str_rune_len(s) + 1;
    if (sub.len > s.len) return 0;
    int64_t n = 0;
    for (int64_t i = 0; i <= s.len - sub.len; i++) {
        if (memcmp(s.data + i, sub.data, (size_t)sub.len) == 0) { n++; i += sub.len - 1; }
    }
    return n;
}

static inline bool v_str_starts_with(VStr s, VStr sub) {
    return sub.len <= s.len && memcmp(s.data, sub.data, (size_t)sub.len) == 0;
}

static inline bool v_str_ends_with(VStr s, VStr sub) {
    return sub.len <= s.len && memcmp(s.data + s.len - sub.len, sub.data, (size_t)sub.len) == 0;
}

// ---- Unboxed Contiguous Typed Vectors ----
#ifdef VPY_TRACK_GROW
// Python-extension builds (pyext.go) define this: vector growth goes
// through a registry-aware realloc so wrapper-tracked input copies can
// be freed at their current base even after Vanta code grew them.
static void* vpy_grow_realloc(void* vpy_old, size_t vpy_n);
#endif
#ifdef VPY_TRACK_GROW
#define _VPY_GROW(v, T, nc) ((v)->data = (T*)vpy_grow_realloc((v)->data, (size_t)(nc) * sizeof(T)))
#else
#define _VPY_GROW(v, T, nc) ((v)->data = (T*)v_lsan_realloc((v)->data, (size_t)(nc) * sizeof(T)))
#endif
// Vec/string-builder buffers are process-lifetime allocations (arena
// design: never freed), so LeakSanitizer would report them as leaks at
// exit. Mark them ignore-object under ASan; real leaks elsewhere in the
// runtime are still reported. Defined outside the VPY_TRACK_GROW
// conditional: pyext builds include the vec sections (their slice/simd
// mallocs use v_lsan_malloc) without this grow branch.
#if defined(__SANITIZE_ADDRESS__)
void __lsan_ignore_object(void*);
#define V_LSAN_IGNORE(p) __lsan_ignore_object(p)
#else
#define V_LSAN_IGNORE(p) ((void)0)
#endif
static inline void* v_lsan_malloc(size_t n) { void* p = malloc(n); if (p) V_LSAN_IGNORE(p); return p; }
static inline void* v_lsan_realloc(void* p, size_t n) { void* np = realloc(p, n); if (np) V_LSAN_IGNORE(np); return np; }
#define DEFINE_VVEC(NAME, T) \
typedef struct { T* data; int64_t len; int64_t cap; } NAME; \
static inline NAME NAME##_new(void) { NAME v = {NULL, 0, 0}; return v; } \
static inline void NAME##_grow(NAME* v, int64_t min_cap) { \
    int64_t nc = v->cap ? v->cap * 2 : 16; \
    if (nc < min_cap) nc = min_cap; \
    _VPY_GROW(v, T, nc); \
    v->cap = nc; \
} \
static inline NAME NAME##_push(NAME* v, T x) { \
    if (__builtin_expect(v->len == v->cap, 0)) NAME##_grow(v, v->len + 1); \
    v->data[v->len++] = x; \
    return *v; \
} \
static inline T NAME##_pop(NAME* v) { \
    if (v->len == 0) vrt_rt_error("pop from empty list"); \
    return v->data[--v->len]; \
} \
static inline NAME NAME##_slice(NAME v, int64_t lo, int64_t hi, bool has_lo, bool has_hi) { \
    if (!has_lo) lo = 0; else if (lo < 0) lo += v.len; \
    if (!has_hi) hi = v.len; else if (hi < 0) hi += v.len; \
    if (lo < 0) lo = 0; \
    if (hi > v.len) hi = v.len; \
    NAME o = NAME##_new(); \
    if (hi > lo) { \
        int64_t cnt = hi - lo; \
        o.data = (T*)v_lsan_malloc((size_t)cnt * sizeof(T)); \
        if (!o.data) vrt_die("out of memory"); \
        memcpy(o.data, v.data + lo, (size_t)cnt * sizeof(T)); \
        o.len = cnt; \
        o.cap = cnt; \
    } \
    return o; \
}

DEFINE_VVEC(VVec_i64, int64_t)
DEFINE_VVEC(VVec_f64, double)
DEFINE_VVEC(VVec_bool, uint8_t)
DEFINE_VVEC(VVec_u8, uint8_t)
DEFINE_VVEC(VVec_str, VStr)

static inline int64_t v_vec_i64_sum(VVec_i64 v) {
    int64_t s = 0;
    const int64_t* restrict d = v.data;
    int64_t n = v.len;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) s += d[i];
    return s;
}

static inline double v_vec_f64_sum(VVec_f64 v) {
    double s0 = 0, s1 = 0, s2 = 0, s3 = 0;
    const double* restrict d = v.data;
    int64_t i = 0, n = v.len;
    for (; i + 3 < n; i += 4) {
        s0 += d[i]; s1 += d[i+1]; s2 += d[i+2]; s3 += d[i+3];
    }
    double s = (s0 + s1) + (s2 + s3);
    for (; i < n; i++) s += d[i];
    return s;
}

static inline VStr v_vec_str_join(VVec_str v, VStr sep) {
    if (v.len == 0) return v_str_lit("", 0);
    int64_t total = sep.len * (v.len - 1);
    for (int64_t i = 0; i < v.len; i++) total += v.data[i].len;
    char* out = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)total + 1);
    char* dst = out;
    for (int64_t i = 0; i < v.len; i++) {
        if (i > 0 && sep.len > 0) {
            memcpy(dst, sep.data, (size_t)sep.len);
            dst += sep.len;
        }
        int64_t l = v.data[i].len;
        if (l > 0) {
            memcpy(dst, v.data[i].data, (size_t)l);
            dst += l;
        }
    }
    *dst = '\0';
    return v_str_lit(out, total);
}

// ---- Hardware-Vectorized SIMD Kernels ----
static inline VVec_f64 v_simd_f64x4(double a, double b, double c, double d) {
    VVec_f64 r = VVec_f64_new();
    VVec_f64_grow(&r, 4);
    r.data[0] = a; r.data[1] = b; r.data[2] = c; r.data[3] = d;
    r.len = 4;
    return r;
}

static inline VVec_i64 v_simd_i64x4(int64_t a, int64_t b, int64_t c, int64_t d) {
    VVec_i64 r = VVec_i64_new();
    VVec_i64_grow(&r, 4);
    r.data[0] = a; r.data[1] = b; r.data[2] = c; r.data[3] = d;
    r.len = 4;
    return r;
}

// The accumulation kernels below use fma() explicitly: the Go implementations
// behind --interp/--fast/--native fuse a mul-add accumulator update into a
// single-rounding FMA on FMA-capable targets, while this C is compiled with
// -ffp-contract=off (so user Vanta arithmetic never fuses, matching the
// interpreter's separate op evaluation). Explicit fma() makes both sides
// bit-identical everywhere.
static inline double v_simd_dot(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.dot: length mismatch");
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    int64_t i = 0, n = av.len;
    double s0 = 0, s1 = 0, s2 = 0, s3 = 0;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (; i + 3 < n; i += 4) {
        s0 = fma(a[i], b[i], s0);
        s1 = fma(a[i+1], b[i+1], s1);
        s2 = fma(a[i+2], b[i+2], s2);
        s3 = fma(a[i+3], b[i+3], s3);
    }
    double t = (s0 + s1) + (s2 + s3);
    for (; i < n; i++) t = fma(a[i], b[i], t);
    return t;
}

static inline double v_simd_sum(VVec_f64 av) { return v_vec_f64_sum(av); }

static inline VVec_f64 v_simd_add(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.add: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] + b[i];
    return out;
}

static inline VVec_f64 v_simd_sub(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.sub: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] - b[i];
    return out;
}

static inline VVec_f64 v_simd_mul(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.mul: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] * b[i];
    return out;
}

static inline VVec_f64 v_simd_scale(VVec_f64 av, double k) {
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] * k;
    return out;
}

static inline VVec_f64 v_simd_fma(VVec_f64 av, VVec_f64 bv, VVec_f64 cv) {
    if (av.len != bv.len || av.len != cv.len) vrt_rt_error("simd.fma: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    const double* restrict c = cv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = fma(a[i], b[i], c[i]);
    return out;
}

static inline int64_t v_simd_dot_i64(VVec_i64 av, VVec_i64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.dot_i64: length mismatch");
    const int64_t* restrict a = av.data;
    const int64_t* restrict b = bv.data;
    int64_t n = av.len, s = 0;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) s += a[i] * b[i];
    return s;
}

static inline VVec_i64 v_simd_add_i64(VVec_i64 av, VVec_i64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.add_i64: length mismatch");
    int64_t n = av.len;
    VVec_i64 out = {(int64_t*)v_lsan_malloc((size_t)n * sizeof(int64_t)), n, n};
    const int64_t* restrict a = av.data;
    const int64_t* restrict b = bv.data;
    int64_t* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] + b[i];
    return out;
}

static inline VVec_f64 v_simd_div(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.div: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] / b[i];
    return out;
}

static inline VVec_f64 v_simd_min(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.min: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] < b[i] ? a[i] : b[i];
    return out;
}

static inline VVec_f64 v_simd_max(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.max: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] > b[i] ? a[i] : b[i];
    return out;
}

static inline VVec_f64 v_simd_sqrt(VVec_f64 av) {
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = sqrt(a[i]);
    return out;
}

static inline VVec_f64 v_simd_exp(VVec_f64 av) {
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = exp(a[i]);
    return out;
}

static inline VVec_f64 v_simd_relu(VVec_f64 av) {
    int64_t n = av.len;
    VVec_f64 out = {(double*)v_lsan_malloc((size_t)(n > 0 ? n : 1) * sizeof(double)), n, n};
    const double* restrict a = av.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] > 0.0 ? a[i] : 0.0;
    return out;
}

static inline VVec_f64 v_simd_matmul(VVec_f64 av, VVec_f64 bv, int64_t m, int64_t k, int64_t n) {
    int64_t mk, kn, sz;
    if (m < 0 || k < 0 || n < 0 || __builtin_mul_overflow(m, k, &mk) || __builtin_mul_overflow(k, n, &kn) ||
        __builtin_mul_overflow(m, n, &sz) || av.len != mk || bv.len != kn || sz > ((int64_t)1 << 40))
        vrt_rt_error("simd.matmul: shape mismatch");
    VVec_f64 out = {(double*)calloc((size_t)(sz > 0 ? sz : 1), sizeof(double)), sz, sz};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict c = out.data;
    for (int64_t i = 0; i < m; i++) {
        const double* restrict ar = a + i * k;
        double* restrict cr = c + i * n;
        for (int64_t p = 0; p < k; p++) {
            double aval = ar[p];
            if (aval == 0.0) continue;
            const double* restrict br = b + p * n;
            #pragma clang loop vectorize(enable) interleave(enable)
            for (int64_t j = 0; j < n; j++) {
                cr[j] = fma(aval, br[j], cr[j]);
            }
        }
    }
    return out;
}

static inline VStr v_simd_backend(void) {
#ifdef V_GPU_METAL
    return v_str_lit("metal-gpu", 9);
#else
    return v_str_lit("llvm-simd", 9);
#endif
}

static inline bool v_simd_gpu_available(void) {
#ifdef V_GPU_METAL
    return v_metal_available();
#else
    return false;
#endif
}

// ---- Raw Byte Buffers ----
typedef struct {
    uint8_t* data;
    int64_t len;
    VArena* arena;
} VRawBuf;

static inline void v_check_raw_arena(VRawBuf b) {
    if (b.arena && b.arena->freed) vrt_rt_error("use after arena free");
}
static inline VRawBuf v_raw_alloc(int64_t n) {
    if (n < 0) n = 0;
    VRawBuf b = {(uint8_t*)calloc((size_t)(n > 0 ? n : 1), 1), n, NULL};
    return b;
}
typedef struct { VRawBuf buf; int64_t off; } VRawPtr;
static inline void v_rawptr_check(VRawPtr p, int64_t size) {
    v_check_raw_arena(p.buf);
    if (p.off < 0 || p.off + size > p.buf.len) { char buf[128]; snprintf(buf, sizeof(buf), "raw pointer out of bounds (offset %lld, len %lld)", (long long)p.off, (long long)p.buf.len); buf[127] = 0; vrt_rt_error(buf); }
}
static inline VRawPtr v_raw_ptr(VRawBuf b, int64_t off) {
    v_check_raw_arena(b);
    if (off < 0 || off > b.len) { char buf[96]; snprintf(buf, sizeof(buf), "raw.ptr offset out of range (len %lld)", (long long)b.len); buf[95] = 0; vrt_rt_error(buf); }
    VRawPtr p; p.buf = b; p.off = off; return p;
}
static inline int64_t v_rawptr_get_u8(VRawPtr p) { v_rawptr_check(p, 1); return (int64_t)p.buf.data[p.off]; }
static inline int64_t v_rawptr_set_u8(VRawPtr p, int64_t v) { v_rawptr_check(p, 1); p.buf.data[p.off] = (uint8_t)v; return (int64_t)p.buf.data[p.off]; }
static inline int64_t v_rawptr_get_u32(VRawPtr p) { v_rawptr_check(p, 4); uint32_t x; memcpy(&x, p.buf.data + p.off, 4); return (int64_t)x; }
static inline int64_t v_rawptr_set_u32(VRawPtr p, int64_t v) { v_rawptr_check(p, 4); uint32_t x = (uint32_t)v; memcpy(p.buf.data + p.off, &x, 4); return v; }
static inline double v_rawptr_get_f64(VRawPtr p) { v_rawptr_check(p, 8); double d; memcpy(&d, p.buf.data + p.off, 8); return d; }
static inline double v_rawptr_set_f64(VRawPtr p, double v) { v_rawptr_check(p, 8); memcpy(p.buf.data + p.off, &v, 8); return v; }
static inline VRawBuf v_raw_from_str(VStr s) {
    VRawBuf b = {(uint8_t*)v_lsan_malloc((size_t)(s.len > 0 ? s.len : 1)), s.len, NULL};
    if (s.len > 0) memcpy(b.data, s.data, (size_t)s.len);
    return b;
}
static inline VStr v_raw_to_str(VRawBuf b) {
    v_check_raw_arena(b);
    return v_str_lit((const char*)b.data, b.len);
}
static inline VRawBuf v_raw_slice(VRawBuf b, int64_t lo, int64_t hi, bool has_lo, bool has_hi) {
    v_check_raw_arena(b);
    if (!has_lo) lo = 0; else if (lo < 0) lo += b.len;
    if (!has_hi) hi = b.len; else if (hi < 0) hi += b.len;
    if (lo < 0) lo = 0;
    if (hi > b.len) hi = b.len;
    if (hi <= lo) return v_raw_alloc(0);
    int64_t cnt = hi - lo;
    VRawBuf o = v_raw_alloc(cnt);
    memcpy(o.data, b.data + lo, (size_t)cnt);
    return o;
}
static inline int64_t v_raw_u32_at(VRawBuf b, int64_t off) {
    v_check_raw_arena(b);
    uint32_t v; memcpy(&v, b.data + vrt_raw_off(off, 4, b.len), 4); return (int64_t)v;
}
static inline int64_t v_raw_put_u32(VRawBuf b, int64_t off, int64_t val) {
    v_check_raw_arena(b);
    uint32_t v = (uint32_t)val; memcpy(b.data + vrt_raw_off(off, 4, b.len), &v, 4); return val;
}
static inline int64_t v_raw_u16_at(VRawBuf b, int64_t off) {
    v_check_raw_arena(b);
    uint16_t v; memcpy(&v, b.data + vrt_raw_off(off, 2, b.len), 2); return (int64_t)v;
}
static inline int64_t v_raw_put_u16(VRawBuf b, int64_t off, int64_t val) {
    v_check_raw_arena(b);
    uint16_t v = (uint16_t)val; memcpy(b.data + vrt_raw_off(off, 2, b.len), &v, 2); return val;
}
static inline int64_t v_raw_u64_at(VRawBuf b, int64_t off) {
    v_check_raw_arena(b);
    uint64_t v; memcpy(&v, b.data + vrt_raw_off(off, 8, b.len), 8); return (int64_t)v;
}
static inline int64_t v_raw_put_u64(VRawBuf b, int64_t off, int64_t val) {
    v_check_raw_arena(b);
    uint64_t v = (uint64_t)val; memcpy(b.data + vrt_raw_off(off, 8, b.len), &v, 8); return val;
}
static inline double v_raw_f64_at(VRawBuf b, int64_t off) {
    v_check_raw_arena(b);
    double v; memcpy(&v, b.data + vrt_raw_off(off, 8, b.len), 8); return v;
}
static inline double v_raw_put_f64(VRawBuf b, int64_t off, double val) {
    v_check_raw_arena(b);
    memcpy(b.data + vrt_raw_off(off, 8, b.len), &val, 8); return val;
}

// ---- Print helpers ----
static inline void v_print_i64(int64_t v) { printf("%lld", (long long)v); }
static inline void v_print_f64(double v) { char b[48]; int n = vrt_f64_to_buf(v, b); fwrite(b, 1, (size_t)n, stdout); }
static inline void v_print_bool(bool v) { fputs(v ? "true" : "false", stdout); }
static inline void v_print_str(VStr s) { if (s.len > 0) fwrite(s.data, 1, (size_t)s.len, stdout); }
// Quoted form used inside lists / maps / structs (escapes like the interpreter).
static void vrt_print_str_q(VStr s) {
    putchar('"');
    for (int64_t i = 0; i < s.len; i++) {
        unsigned char c = (unsigned char)s.data[i];
        switch (c) {
        case '"': fputs("\\\"", stdout); break;
        case '\\': fputs("\\\\", stdout); break;
        case '\n': fputs("\\n", stdout); break;
        case '\r': fputs("\\r", stdout); break;
        case '\t': fputs("\\t", stdout); break;
        case '\a': fputs("\\a", stdout); break;
        case '\b': fputs("\\b", stdout); break;
        case '\f': fputs("\\f", stdout); break;
        case '\v': fputs("\\v", stdout); break;
        default:
            if (c < 0x20 || c == 0x7f) printf("\\x%02x", c);
            else putchar(c);
        }
    }
    putchar('"');
}
static inline void v_print_vec_i64(VVec_i64 v) {
    putchar('[');
    for (int64_t i = 0; i < v.len; i++) { if (i > 0) fputs(", ", stdout); v_print_i64(v.data[i]); }
    putchar(']');
}
static inline void v_print_vec_f64(VVec_f64 v) {
    putchar('[');
    for (int64_t i = 0; i < v.len; i++) { if (i > 0) fputs(", ", stdout); v_print_f64(v.data[i]); }
    putchar(']');
}
static inline void v_print_vec_bool(VVec_bool v) {
    putchar('[');
    for (int64_t i = 0; i < v.len; i++) { if (i > 0) fputs(", ", stdout); v_print_bool(v.data[i] != 0); }
    putchar(']');
}
static inline void v_print_vec_str(VVec_str v) {
    putchar('[');
    for (int64_t i = 0; i < v.len; i++) {
        if (i > 0) fputs(", ", stdout);
        vrt_print_str_q(v.data[i]);
    }
    putchar(']');
}

static inline double v_time_now(void) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    return (double)ts.tv_sec + (double)ts.tv_nsec * 1e-9;
}

static inline int64_t v_ipow(int64_t base, int64_t exp) {
    if (__builtin_expect(exp < 0, 0)) vrt_rt_error("negative integer exponent (use a float base for fractional results)");
    if (exp == 0 || base == 1) return 1;
    if (base == -1) return (exp & 1) ? -1 : 1;
    if (base == 0) return 0;
    int64_t res = 1;
    while (exp > 0) {
        if (exp & 1) {
            if (__builtin_mul_overflow(res, base, &res)) vrt_rt_error("integer overflow");
        }
        exp >>= 1;
        if (exp > 0) {
            if (__builtin_mul_overflow(base, base, &base)) vrt_rt_error("integer overflow");
        }
    }
    return res;
}
// Dynamic int pow: a negative exponent yields a float, matching the
// interpreter (checkedPow64 path). Used when the exponent's sign is not
// known at compile time; the C type is double and int contexts truncate
// exactly like the const-negative case above.
static inline double v_pow_dyn(int64_t base, int64_t exp) {
    if (exp < 0) return pow((double)base, (double)exp);
    return (double)v_ipow(base, exp);
}

// ---- Fast SplitMix64 + Xoshiro256** PRNG ----
static uint64_t v_rng_s[4] = {
    0x9e3779b97f4a7c15ULL, 0xbf58476d1ce4e5b9ULL,
    0x94d049bb133111ebULL, 0x2545f4914f6cdd1dULL
};
static inline uint64_t v_rotl64(uint64_t x, int k) { return (x << k) | (x >> (64 - k)); }
static inline void v_rand_seed(int64_t seed) {
    uint64_t z = (uint64_t)seed;
    for (int i = 0; i < 4; i++) {
        z += 0x9e3779b97f4a7c15ULL;
        uint64_t x = z;
        x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9ULL;
        x = (x ^ (x >> 27)) * 0x94d049bb133111ebULL;
        v_rng_s[i] = x ^ (x >> 31);
    }
}
static inline uint64_t v_rand_u64(void) {
    uint64_t res = v_rotl64(v_rng_s[1] * 5ULL, 7) * 9ULL;
    uint64_t t = v_rng_s[1] << 17;
    v_rng_s[2] ^= v_rng_s[0]; v_rng_s[3] ^= v_rng_s[1];
    v_rng_s[1] ^= v_rng_s[2]; v_rng_s[0] ^= v_rng_s[3];
    v_rng_s[2] ^= t; v_rng_s[3] = v_rotl64(v_rng_s[3], 45);
    return res;
}
static inline double v_rand_f64(void) {
    return (double)(v_rand_u64() >> 11) * (1.0 / 9007199254740992.0);
}
static inline int64_t v_rand_int(int64_t lo, int64_t hi) {
    if (hi <= lo) return lo;
    uint64_t span = (uint64_t)hi - (uint64_t)lo + 1u;
    if (span == 0) return (int64_t)v_rand_u64();
    return (int64_t)((uint64_t)lo + v_rand_u64() % span);
}

// ---- File I/O ----
static inline void v_io_write_file(VStr path, VStr content) {
#ifdef VRT_SANDBOX_NO_WRITE
    vrt_rt_error("sandbox: filesystem write denied");
#endif
    char* p = (char*)v_lsan_malloc((size_t)path.len + 1);
    memcpy(p, path.data, (size_t)path.len); p[path.len] = '\0';
    FILE* f = fopen(p, "wb");
    int __e = errno;
    free(p);
    if (!f) { const char* rs = strerror(__e); char fb[128]; size_t rl = strlen(rs); if (rl >= sizeof(fb)) rl = sizeof(fb)-1; memcpy(fb, rs, rl); fb[rl] = 0; if (rl && fb[0] >= 'A' && fb[0] <= 'Z') fb[0] = (char)(fb[0] - 'A' + 'a'); char* msg = (char*)v_lsan_malloc((size_t)path.len + 128); int n = snprintf(msg, (size_t)path.len + 128, "io.write_file: open %.*s: " "%s", (int)path.len, path.data, fb); VStr m; m.data = msg; m.len = n; vrt_raise(m, "runtime error: "); }
    if (content.len > 0) fwrite(content.data, 1, (size_t)content.len, f);
    fclose(f);
}
static inline VStr v_io_read_file(VStr path) {
    char* p = (char*)v_lsan_malloc((size_t)path.len + 1);
    memcpy(p, path.data, (size_t)path.len); p[path.len] = '\0';
    FILE* f = fopen(p, "rb");
    int __e = errno;
    free(p);
    if (!f) { const char* rs = strerror(__e); char fb[128]; size_t rl = strlen(rs); if (rl >= sizeof(fb)) rl = sizeof(fb)-1; memcpy(fb, rs, rl); fb[rl] = 0; if (rl && fb[0] >= 'A' && fb[0] <= 'Z') fb[0] = (char)(fb[0] - 'A' + 'a'); char* msg = (char*)v_lsan_malloc((size_t)path.len + 128); int n = snprintf(msg, (size_t)path.len + 128, "io.read_file: open %.*s: " "%s", (int)path.len, path.data, fb); VStr m; m.data = msg; m.len = n; vrt_raise(m, "runtime error: "); }
    fseek(f, 0, SEEK_END);
    long sz = ftell(f);
    fseek(f, 0, SEEK_SET);
    char* buf = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)(sz > 0 ? sz : 0) + 1);
    if (sz > 0) fread(buf, 1, (size_t)sz, f);
    buf[sz > 0 ? sz : 0] = '\0';
    fclose(f);
    return v_str_lit(buf, (int64_t)(sz > 0 ? sz : 0));
}

// ---- Sorting ----
static int v_cmp_i64(const void* a, const void* b) {
    int64_t x = *(const int64_t*)a, y = *(const int64_t*)b;
    return (x > y) - (x < y);
}
static int v_cmp_f64(const void* a, const void* b) {
    double x = *(const double*)a, y = *(const double*)b;
    return (x > y) - (x < y);
}
// Integers sort by LSD radix (8 byte passes, skipping passes where every
// key shares the byte): equal ints are indistinguishable, so the result
// is exactly what any comparison sort gives, in O(n) instead of qsort's
// O(n log n) indirect comparator calls. Small inputs use insertion sort;
// if the scratch buffer cannot be allocated, qsort.
static void v_sort_i64(int64_t* a, int64_t n) {
    if (n < 2) return;
    if (n < 64) {
        for (int64_t i = 1; i < n; i++) {
            int64_t x = a[i], j = i - 1;
            while (j >= 0 && a[j] > x) { a[j + 1] = a[j]; j--; }
            a[j + 1] = x;
        }
        return;
    }
    uint64_t* tmp = (uint64_t*)malloc((size_t)n * sizeof(uint64_t));
    if (!tmp) { qsort(a, (size_t)n, sizeof(int64_t), v_cmp_i64); return; }
    static _Thread_local size_t cnt[8][256];
    memset(cnt, 0, sizeof cnt);
    const uint64_t flip = (uint64_t)1 << 63; // signed order = unsigned order of k ^ flip
    uint64_t* from = (uint64_t*)a;
    for (int64_t i = 0; i < n; i++) {
        uint64_t k = from[i] ^ flip;
        for (int b = 0; b < 8; b++) cnt[b][(k >> (8 * b)) & 255]++;
    }
    uint64_t* to = tmp;
    for (int b = 0; b < 8; b++) {
        size_t* c = cnt[b];
        if (c[((from[0] ^ flip) >> (8 * b)) & 255] == (size_t)n) continue; // byte constant
        size_t off = 0;
        for (int d = 0; d < 256; d++) { size_t t = c[d]; c[d] = off; off += t; }
        for (int64_t i = 0; i < n; i++) {
            uint64_t v = from[i];
            to[c[((v ^ flip) >> (8 * b)) & 255]++] = v;
        }
        uint64_t* s = from; from = to; to = s;
    }
    if (from != (uint64_t*)a) memcpy(a, from, (size_t)n * sizeof(uint64_t));
    free(tmp);
}
static inline VVec_i64 v_vec_i64_sort(VVec_i64 v) {
    v_sort_i64(v.data, v.len);
    return v;
}
static inline VVec_f64 v_vec_f64_sort(VVec_f64 v) {
    if (v.len > 1) qsort(v.data, (size_t)v.len, sizeof(double), v_cmp_f64);
    return v;
}

// ---- Reusable Persistent Thread Pool for par for ----
static pthread_mutex_t v_pool_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t v_pool_cv_start = PTHREAD_COND_INITIALIZER;
static pthread_cond_t v_pool_cv_done = PTHREAD_COND_INITIALIZER;
static int v_pool_inited = 0;
static int v_pool_busy = 0;
static long v_pool_nthreads = 1;
static uint64_t v_pool_gen = 0;
static void* (*v_pool_fn)(void*) = NULL;
static char* v_pool_ctxs = NULL;
static size_t v_pool_stride = 0;
static long v_pool_active = 0;
static long v_pool_rem = 0;

static void* v_pool_worker(void* arg) {
    long tid = (long)(intptr_t)arg;
    uint64_t my_gen = 0;
    for (;;) {
        pthread_mutex_lock(&v_pool_mu);
        while (v_pool_gen == my_gen) pthread_cond_wait(&v_pool_cv_start, &v_pool_mu);
        my_gen = v_pool_gen;
        void* (*fn)(void*) = v_pool_fn;
        char* ctx = (tid < v_pool_active) ? (v_pool_ctxs + (size_t)tid * v_pool_stride) : NULL;
        pthread_mutex_unlock(&v_pool_mu);
        if (ctx) {
            fn(ctx);
            pthread_mutex_lock(&v_pool_mu);
            if (--v_pool_rem == 0) pthread_cond_signal(&v_pool_cv_done);
            pthread_mutex_unlock(&v_pool_mu);
        }
    }
    return NULL;
}

static long v_par_num_threads(void) {
    pthread_mutex_lock(&v_pool_mu);
    if (!v_pool_inited) {
        long n = sysconf(_SC_NPROCESSORS_ONLN);
        if (n < 1) n = 1;
        if (n > 64) n = 64;
        long spawned = 0;
        pthread_attr_t __pattr;
        pthread_attr_init(&__pattr);
        pthread_attr_setstacksize(&__pattr, 4u * 1024u * 1024u);
        for (long i = 0; i < n - 1; i++) {
            pthread_t th;
            if (pthread_create(&th, &__pattr, v_pool_worker, (void*)(intptr_t)spawned) == 0) {
                pthread_detach(th);
                spawned++;
            }
        }
        pthread_attr_destroy(&__pattr);
        v_pool_nthreads = spawned + 1;
        v_pool_inited = 1;
    }
    long n = v_pool_nthreads;
    pthread_mutex_unlock(&v_pool_mu);
    return n;
}

static void v_par_run(void* (*fn)(void*), void* ctxs, size_t stride, long count) {
    if (count <= 0) return;
    if (count == 1) { fn(ctxs); return; }
    pthread_mutex_lock(&v_pool_mu);
    if (v_pool_busy) {
        pthread_mutex_unlock(&v_pool_mu);
        for (long i = 0; i < count; i++) fn((char*)ctxs + (size_t)i * stride);
        return;
    }
    v_pool_busy = 1;
    long bg = count - 1;
    v_pool_fn = fn;
    v_pool_ctxs = (char*)ctxs;
    v_pool_stride = stride;
    v_pool_active = bg;
    v_pool_rem = bg;
    v_pool_gen++;
    pthread_cond_broadcast(&v_pool_cv_start);
    pthread_mutex_unlock(&v_pool_mu);
    fn((char*)ctxs + (size_t)bg * stride);
    pthread_mutex_lock(&v_pool_mu);
    while (v_pool_rem > 0) pthread_cond_wait(&v_pool_cv_done, &v_pool_mu);
    v_pool_busy = 0;
    pthread_mutex_unlock(&v_pool_mu);
}

// ---- Zero-GC Generic Open-Addressed Hash Maps ----
static inline uint64_t v_hash_i64(int64_t k) {
    uint64_t x = (uint64_t)k;
    x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9ULL;
    x = (x ^ (x >> 27)) * 0x94d049bb133111ebULL;
    return x ^ (x >> 31);
}
static inline bool v_eq_i64(int64_t a, int64_t b) { return a == b; }
static inline uint64_t v_hash_f64(double k) {
    uint64_t x = 0; memcpy(&x, &k, sizeof(x));
    return v_hash_i64((int64_t)x);
}
static inline bool v_eq_f64(double a, double b) { return a == b; }
static inline uint64_t v_hash_bool(bool k) { return k ? 0x9e3779b97f4a7c15ULL : 1ULL; }
static inline bool v_eq_bool(bool a, bool b) { return a == b; }
static inline uint64_t v_hash_str(VStr s) {
    uint64_t h = 14695981039346656037ULL;
    for (int64_t i = 0; i < s.len; i++) {
        h ^= (uint8_t)s.data[i];
        h *= 1099511628211ULL;
    }
    return h;
}
static inline bool v_eq_str(VStr a, VStr b) { return v_str_eq(a, b); }
// Key ordering used by keys()/values()/entries()/print: by printed form, like the interpreter.
static inline int vrt_kcmp_str(VStr a, VStr b) { return v_str_cmp(a, b); }
static inline int vrt_kcmp_i64(int64_t a, int64_t b) {
    char x[24], y[24];
    int nx = v_i64_to_buf(a, x), ny = v_i64_to_buf(b, y);
    int r = memcmp(x, y, (size_t)(nx < ny ? nx : ny));
    return r != 0 ? r : nx - ny;
}
static inline int vrt_kcmp_f64(double a, double b) {
    char x[48], y[48];
    int nx = vrt_f64_to_buf(a, x), ny = vrt_f64_to_buf(b, y);
    int r = memcmp(x, y, (size_t)(nx < ny ? nx : ny));
    return r != 0 ? r : nx - ny;
}
static inline int vrt_kcmp_bool(bool a, bool b) { return (int)a - (int)b; }
static _Thread_local const void* vrt_sort_ctx;

#define DEFINE_VMAP(NAME, K, V, HASH, EQ, KCMP) \
typedef struct { K* keys; V* vals; uint8_t* states; int64_t len; int64_t cap; } NAME; \
static inline NAME NAME##_new(void) { NAME m = {NULL, NULL, NULL, 0, 0}; return m; } \
static inline void NAME##_rehash(NAME* m, int64_t ncap) { \
    K* nk = (K*)v_lsan_malloc((size_t)ncap * sizeof(K)); \
    V* nv = (V*)v_lsan_malloc((size_t)ncap * sizeof(V)); \
    uint8_t* ns = (uint8_t*)calloc((size_t)ncap, 1); \
    uint64_t mask = (uint64_t)(ncap - 1); \
    for (int64_t i = 0; i < m->cap; i++) { \
        if (m->states[i] == 1) { \
            uint64_t idx = HASH(m->keys[i]) & mask; \
            while (ns[idx] == 1) idx = (idx + 1) & mask; \
            nk[idx] = m->keys[i]; nv[idx] = m->vals[i]; ns[idx] = 1; \
        } \
    } \
    free(m->keys); free(m->vals); free(m->states); \
    m->keys = nk; m->vals = nv; m->states = ns; m->cap = ncap; \
} \
static inline void NAME##_set(NAME* m, K k, V v) { \
    if ((m->len + 1) * 10 >= m->cap * 7) NAME##_rehash(m, m->cap ? m->cap * 2 : 16); \
    uint64_t mask = (uint64_t)(m->cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    int64_t tomb = -1; \
    for (;;) { \
        if (m->states[idx] == 0) { \
            uint64_t dst = tomb >= 0 ? (uint64_t)tomb : idx; \
            m->keys[dst] = k; m->vals[dst] = v; m->states[dst] = 1; m->len++; return; \
        } \
        if (m->states[idx] == 1 && EQ(m->keys[idx], k)) { m->vals[idx] = v; return; } \
        if (m->states[idx] == 2 && tomb < 0) tomb = (int64_t)idx; \
        idx = (idx + 1) & mask; \
    } \
} \
/* slot: k's index (*found = true), or the free slot inserting k would \
   use (room is made first), for a read-modify-write with one probe. */ \
static inline int64_t NAME##_slot(NAME* m, K k, bool* found) { \
    if ((m->len + 1) * 10 >= m->cap * 7) NAME##_rehash(m, m->cap ? m->cap * 2 : 16); \
    uint64_t mask = (uint64_t)(m->cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    int64_t tomb = -1; \
    for (;;) { \
        if (m->states[idx] == 0) { *found = false; return tomb >= 0 ? tomb : (int64_t)idx; } \
        if (m->states[idx] == 1 && EQ(m->keys[idx], k)) { *found = true; return (int64_t)idx; } \
        if (m->states[idx] == 2 && tomb < 0) tomb = (int64_t)idx; \
        idx = (idx + 1) & mask; \
    } \
} \
static inline void NAME##_fill(NAME* m, int64_t i, K k, V v) { \
    m->keys[i] = k; m->vals[i] = v; m->states[i] = 1; m->len++; \
} \
static inline bool NAME##_has(NAME m, K k) { \
    if (m.cap == 0) return false; \
    uint64_t mask = (uint64_t)(m.cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    for (int64_t probe = 0; probe < m.cap; probe++) { \
        if (m.states[idx] == 0) return false; \
        if (m.states[idx] == 1 && EQ(m.keys[idx], k)) return true; \
        idx = (idx + 1) & mask; \
    } \
    return false; \
} \
static inline V NAME##_get(NAME m, K k, V defv) { \
    if (m.cap == 0) return defv; \
    uint64_t mask = (uint64_t)(m.cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    for (int64_t probe = 0; probe < m.cap; probe++) { \
        if (m.states[idx] == 0) return defv; \
        if (m.states[idx] == 1 && EQ(m.keys[idx], k)) return m.vals[idx]; \
        idx = (idx + 1) & mask; \
    } \
    return defv; \
} \
static inline V NAME##_get_checked(NAME m, K k) { \
    if (m.cap == 0) vrt_rt_error("map key not found"); \
    uint64_t mask = (uint64_t)(m.cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    for (int64_t probe = 0; probe < m.cap; probe++) { \
        if (m.states[idx] == 0) vrt_rt_error("map key not found"); \
        if (m.states[idx] == 1 && EQ(m.keys[idx], k)) return m.vals[idx]; \
        idx = (idx + 1) & mask; \
    } \
    vrt_rt_error("map key not found"); \
} \
static inline bool NAME##_del(NAME* m, K k) { \
    if (m->cap == 0) return false; \
    uint64_t mask = (uint64_t)(m->cap - 1); \
    uint64_t idx = HASH(k) & mask; \
    for (int64_t probe = 0; probe < m->cap; probe++) { \
        if (m->states[idx] == 0) return false; \
        if (m->states[idx] == 1 && EQ(m->keys[idx], k)) { m->states[idx] = 2; m->len--; return true; } \
        idx = (idx + 1) & mask; \
    } \
    return false; \
} \
static int NAME##_ordcmp(const void* a, const void* b) { \
    const NAME* m = (const NAME*)vrt_sort_ctx; \
    return KCMP(m->keys[*(const int64_t*)a], m->keys[*(const int64_t*)b]); \
} \
/* Slot indices of the live entries, sorted by key; caller frees. */ \
static int64_t* NAME##_order(NAME m) { \
    int64_t* ord = (int64_t*)v_lsan_malloc((size_t)(m.len > 0 ? m.len : 1) * sizeof(int64_t)); \
    if (!ord) vrt_die("out of memory"); \
    int64_t n = 0; \
    for (int64_t i = 0; i < m.cap; i++) { if (m.states[i] == 1) ord[n++] = i; } \
    if (n > 1) { vrt_sort_ctx = &m; qsort(ord, (size_t)n, sizeof(int64_t), NAME##_ordcmp); } \
    return ord; \
} \
/* Snapshot of the keys in sorted order (safe to mutate the map while iterating); caller frees. */ \
static K* NAME##_keys_sorted(NAME m) { \
    int64_t* ord = NAME##_order(m); \
    K* ks = (K*)v_lsan_malloc((size_t)(m.len > 0 ? m.len : 1) * sizeof(K)); \
    if (!ks) vrt_die("out of memory"); \
    for (int64_t i = 0; i < m.len; i++) ks[i] = m.keys[ord[i]]; \
    free(ord); \
    return ks; \
}
`

type optVar struct {
	cName      string
	typ        *VType
	isMod      string
	movedAway  bool
	isDirectFn bool
	boxed      bool
	dropPushed bool // a drop node for this variable is on __vdrop_top
	paramRoot  bool // parameter (or a let alias of one): may alias caller state
}

// optTryFrame is one enclosing protected region: leaving it early (return /
// break / continue / `?`) must pop its handler frame and run its finally block.
type optTryFrame struct {
	frameVar string // C name of the live VTry frame ("" when none is installed)
	finally  []Stmt
	runDefer bool
}

type optCodegen struct {
	// upsertNode/upsertC: while compiling the value of a counting update
	// (see mapUpsert), the `m[k] ?? d` node and the C for its value read
	// from the already-probed slot.
	upsertNode *BinaryExpr
	upsertC    string
	prog       []Stmt
	types      map[Expr]*VType
	patTypes   map[Pattern]*VType
	chk        *Checker

	typeDecls  strings.Builder
	fnDecls    strings.Builder
	fnDefs     strings.Builder
	parDefs    strings.Builder
	copyDefs   strings.Builder   // generated deep-copy helpers for copy(x)
	copyFns    map[string]string // C type -> deep-copy helper name
	optHelpers map[string]string // option equality / lifting helpers (opt_option.go)
	parSeq     int
	globals    strings.Builder
	cur        *strings.Builder
	scopes     []map[string]*optVar
	dropScopes [][]string
	retType    *VType
	tmpN       int

	emittedOpts     map[string]string // ctype -> opt struct name
	emittedRes      map[string]string // okC|errC -> res struct name
	emittedTuples   map[string]string // key -> tuple struct name
	emittedVecs     map[string]string // elemC -> vec struct name
	selfByRef       map[string]bool   // "Type.method" -> self is passed by pointer (the method modifies it)
	emittedMaps     map[string]string // keyC|valC -> map struct name
	emittedFns      map[string]string // sigKey -> fn closure struct name
	emittedThunks   map[string]string // direct fn C name -> thunk C name
	emittedGens     map[string]string // elemC -> VGen struct name
	tryFrames       []optTryFrame     // enclosing try / catch regions of the function being emitted
	loopTryBase     []int             // len(tryFrames) at entry of each enclosing loop
	loopDropBase    []int             // dropScopes index of each enclosing loop body scope
	fnHasDrops      bool              // current function declared __vdrop_top (throw-time drops)
	dropHelpers     map[string]bool   // struct name -> __drop_S_<name> helper emitted
	inGuardedFn     bool              // current function increments/decrements vrt_call_depth
	tcoFnName       string            // active function name eligible for self-TCO
	tcoCName        string            // active C function name eligible for self-TCO
	tcoParams       []Param           // active parameter list for self-TCO
	tcoParamTypes   []*VType          // active parameter types for self-TCO
	tcoParamScope   int               // dropScopes index at parameter scope
	tcoUsed         bool              // whether __v_tco label was referenced in body
	lamSigOverride  *VType            // expected fn signature for the next lambda
	lamSeq          int
	defSeq          int
	envSeq          int
	debugInfo       bool
	srcFile         string
	opts            optBuildOpts
	structDrops     map[string]bool
	fnSigs          map[string]*VType
	enumInfos       map[string]*enumInfo
	structInfos     map[string]*structInfo
	curRequires     []Expr
	curEnsures      []Expr
	curFnName       string
	genericFns      map[string]*FnDecl
	monoDone        map[string]bool
	monoSubst       map[string]*VType
	topConsts       map[string]bool
	boxLocals       map[string]bool
	inGenerator     bool
	genStructName   string
	usesUnicodeCase bool
	ffi             *optFFIState  // C interop (opt_ffi.go)
	gen             *optGenState  // monomorphized generics (opt_generics.go)
	usesFibers      bool          // spawn / chan / fiber: run main on the fiber scheduler (opt_fiber.go)
	usesBigInt      bool          // bigint/decimal used: emit the runtime (opt_bigint.go)
	data            *optDataState // json / strings / datetime / url / crypto (opt_stdlib_data.go)
	sys             *optSys       // re / net / http / proc state (opt_sys_codegen.go)
	cov             *optCovState  // builtins / equality / sets / str() coverage (opt_cover*.go)
}

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extern": true, "float": true, "for": true, "goto": true,
	"if": true, "inline": true, "int": true, "long": true, "register": true,
	"restrict": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "struct": true, "switch": true, "typedef": true, "union": true,
	"unsigned": true, "void": true, "volatile": true, "while": true, "main": true,
}

func cIdent(name string) string {
	if cKeywords[name] {
		return "v_" + name
	}
	return "v_" + name
}

func (g *optCodegen) fail(span Span, format string, args ...interface{}) {
	panic(optError{fmt.Sprintf("%s: --opt backend: %s", span.String(), fmt.Sprintf(format, args...))})
}

func (g *optCodegen) temp() string {
	g.tmpN++
	return fmt.Sprintf("__t%d", g.tmpN)
}

func (g *optCodegen) emit(s string) {
	g.cur.WriteString(s)
	g.cur.WriteString("\n")
}

func (g *optCodegen) pushScope() {
	g.scopes = append(g.scopes, map[string]*optVar{})
	g.dropScopes = append(g.dropScopes, nil)
}

func (g *optCodegen) emitScopeDrops(names []string) {
	for i := len(names) - 1; i >= 0; i-- {
		v := g.lookupVar(names[i])
		if v != nil && !v.movedAway && v.typ != nil && v.typ.Kind == "iface" && g.ifaceAnyDrop(v.typ.Name) {
			box := g.ifaceBoxOf(v.typ, Span{})
			arg := v.cName
			if v.boxed {
				arg = "(*(" + arg + "))"
			}
			g.emit(fmt.Sprintf("    { %s __dv = %s; switch (__dv.tag) {", box.cName, arg))
			for i, conc := range box.concretes {
				if g.structDrops[conc] {
					g.emit(fmt.Sprintf("    case %d: S_%s_drop(*__dv.v%d); break;", i, conc, i))
				}
			}
			g.emit("    } }")
			continue
		}
		if v != nil && !v.movedAway && v.typ != nil && v.typ.Kind == "struct" && g.structDrops[v.typ.Name] {
			arg := v.cName
			if v.boxed {
				arg = "(*(" + arg + "))"
			}
			g.emit(fmt.Sprintf("S_%s_drop(%s);", v.typ.Name, arg))
		}
	}
}

func (g *optCodegen) emitAllScopeDrops() {
	for i := len(g.dropScopes) - 1; i >= 0; i-- {
		g.emitScopeDrops(g.dropScopes[i])
	}
	if g.fnHasDrops {
		g.emit("    __vdrop_top = NULL;")
	}
}

// emitScopeDropPops pops the drop nodes pushed for names (in reverse
// declaration order) without running them: the matching inline drops are
// emitted separately, and on a throw the fn-level handler runs whatever
// nodes remain.
func (g *optCodegen) emitScopeDropPops(names []string) {
	if !g.fnHasDrops {
		return
	}
	for i := len(names) - 1; i >= 0; i-- {
		if v := g.lookupVar(names[i]); v != nil && v.dropPushed {
			g.emit("    __vdrop_top = __vdrop_top->prev;")
		}
	}
}

func (g *optCodegen) popScope() {
	if len(g.dropScopes) > 0 {
		top := g.dropScopes[len(g.dropScopes)-1]
		g.emitScopeDropPops(top)
		g.emitScopeDrops(top)
		g.dropScopes = g.dropScopes[:len(g.dropScopes)-1]
	}
	if len(g.scopes) > 0 {
		g.scopes = g.scopes[:len(g.scopes)-1]
	}
}

func (g *optCodegen) defineVar(name string, v *optVar) {
	v.typ = g.genLower(v.typ)
	g.scopes[len(g.scopes)-1][name] = v
	isIface := v.typ != nil && v.typ.Kind == "iface" && g.ifaceAnyDrop(v.typ.Name)
	if v.typ != nil && ((v.typ.Kind == "struct" && g.structDrops[v.typ.Name]) || isIface) {
		g.dropScopes[len(g.dropScopes)-1] = append(g.dropScopes[len(g.dropScopes)-1], name)
		if g.fnHasDrops {
			// Push a drop node so a throw unwinding through this scope
			// still runs the destructor (see the __vdrop_try handler in
			// emitFnDefWithCaps). Popped without running at normal
			// scope exit, where emitScopeDrops runs the drop inline.
			if g.dropHelpers == nil {
				g.dropHelpers = map[string]bool{}
			}
			helper := ""
			if isIface {
				helper = g.ifaceDropHelper(v.typ)
			} else {
				helper = "__drop_S_" + v.typ.Name
				if !g.dropHelpers[v.typ.Name] {
					g.dropHelpers[v.typ.Name] = true
					fmt.Fprintf(&g.fnDecls, "static void __drop_S_%s(void* p) { S_%s_drop(*(S_%s*)p); }\n", v.typ.Name, v.typ.Name, v.typ.Name)
				}
			}
			arg := "&" + v.cName
			if v.boxed {
				arg = v.cName
			}
			g.emit(fmt.Sprintf("    vrt_defer_push(&__vdrop_top, %s, %s);", helper, arg))
			v.dropPushed = true
		}
	}
}

func (g *optCodegen) lookupVar(name string) *optVar {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		if v, ok := g.scopes[i][name]; ok {
			return v
		}
	}
	return nil
}

func (g *optCodegen) typeOf(e Expr) *VType {
	res := g.typeOfRaw(e)
	if len(g.monoSubst) > 0 && res != nil {
		res = substTypeVars(res, g.monoSubst)
	}
	return g.genRefine(e, res)
}

func (g *optCodegen) typeOfRaw(e Expr) *VType {
	if t := g.optDataTypeOf(e); t != nil {
		return t
	}
	if t := g.sysTypeOf(e); t != nil {
		return t
	}
	if be, ok := e.(*BinaryExpr); ok && be.Op == "??" {
		lt := g.typeOf(be.Left)
		rt := g.typeOf(be.Right)
		if lt != nil && lt.Kind == "option" && lt.Elem != nil {
			if optConvOK(rt, lt.Elem) {
				if rt != nil && rt.Kind == "float" && lt.Elem.Kind == "int" {
					return tFloat
				}
				return lt.Elem
			}
			return tJSON
		}
	}
	// int ** <negative literal> is a float, as in the interpreter (2 ** -1 == 0.5).
	if be, ok := e.(*BinaryExpr); ok && be.Op == "**" {
		if cv, isConst := optIntConst(be.Right); isConst && cv < 0 {
			return tFloat
		}
	}
	if ce, ok := e.(*CallExpr); ok {
		if ve, isVar := ce.Fn.(*VarExpr); isVar {
			if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "fn" && v.typ.Ret != nil && v.typ.Ret.Kind != "any" && v.typ.Ret.Kind != "typevar" {
				return v.typ.Ret
			}
		}
		if _, isVar := ce.Fn.(*VarExpr); !isVar {
			if ft := g.typeOf(ce.Fn); ft != nil && ft.Kind == "fn" && ft.Ret != nil {
				return ft.Ret
			}
		}
		if ve, ok2 := ce.Fn.(*VarExpr); ok2 {
			if (ve.Name == "ok" || ve.Name == "Ok") && len(ce.Args) == 1 {
				if at := g.typeOf(ce.Args[0]); at != nil && at.Kind != "any" && at.Kind != "typevar" {
					errT := tString
					if ct := g.types[ce]; ct != nil && ct.Kind == "result" && ct.Val != nil && ct.Val.Kind != "any" {
						errT = ct.Val
					}
					return resultOf(at, errT)
				}
			}
			if (ve.Name == "err" || ve.Name == "Err") && len(ce.Args) == 1 {
				if at := g.typeOf(ce.Args[0]); at != nil && at.Kind != "any" && at.Kind != "typevar" {
					okT := tInt
					if ct := g.types[ce]; ct != nil && ct.Kind == "result" && ct.Elem != nil && ct.Elem.Kind != "any" {
						okT = ct.Elem
					}
					return resultOf(okT, at)
				}
			}
			if g.lookupVar(ve.Name) == nil && g.genericFns[ve.Name] == nil && len(ce.Args) == 1 {
				switch ve.Name {
				case "bigint":
					return &VType{Kind: "bigint"}
				case "decimal":
					return &VType{Kind: "decimal"}
				case "int", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
					if at := g.covDeref(g.typeOf(ce.Args[0])); at != nil && optIsBigDecKind(at.Kind) {
						return tInt
					}
				case "float":
					if at := g.covDeref(g.typeOf(ce.Args[0])); at != nil && optIsBigDecKind(at.Kind) {
						return tFloat
					}
				case "bool":
					if at := g.covDeref(g.typeOf(ce.Args[0])); at != nil && optIsBigDecKind(at.Kind) {
						return tBool
					}
				case "abs":
					if at := g.covDeref(g.typeOf(ce.Args[0])); at != nil && (optIsBigDecKind(at.Kind) || at.Kind == "int" || at.Kind == "float") {
						return at
					}
				}
			}
			if gd, isGen := g.genericFns[ve.Name]; isGen {
				subst := g.inferGenericSubst(gd, ce)
				savedGen := g.chk.Generics
				g.chk.Generics = gd.Generics
				sig := g.chk.FnSigOfDecl(gd, "")
				g.chk.Generics = savedGen
				if sig.Ret != nil {
					return substTypeVars(sig.Ret, subst)
				}
			}
			if (ve.Name == "min" || ve.Name == "max") && len(ce.Args) >= 1 && g.lookupVar(ve.Name) == nil {
				if len(ce.Args) == 1 {
					ot := g.typeOf(ce.Args[0])
					if ot.Kind == "ref" {
						ot = ot.Elem
					}
					if ot.Kind == "list" || ot.Kind == "array" {
						return optElemType(ot)
					}
					return ot
				}
				res := tInt
				hasBig, hasDec, hasFloat := false, false, false
				for _, a := range ce.Args {
					switch g.covDeref(g.typeOf(a)).Kind {
					case "float":
						hasFloat = true
					case "bigint":
						hasBig = true
					case "decimal":
						hasBig, hasDec = true, true
					}
				}
				if hasFloat {
					res = tFloat
				} else if hasDec {
					res = &VType{Kind: "decimal"}
				} else if hasBig {
					res = &VType{Kind: "bigint"}
				}
				return res
			}
			if ve.Name == "set" && g.lookupVar(ve.Name) == nil {
				if len(ce.Args) == 1 {
					if at := g.covDeref(g.typeOf(ce.Args[0])); at.Kind == "list" && at.Elem != nil && at.Elem.Kind != "any" {
						return &VType{Kind: "set", Elem: at.Elem}
					}
				}
				if len(ce.Args) > 0 {
					if at := g.covDeref(g.typeOf(ce.Args[0])); at != nil && at.Kind != "any" && at.Kind != "typevar" {
						return &VType{Kind: "set", Elem: at}
					}
				}
				if et := g.covInferSetElemFor(ce); et != nil {
					return &VType{Kind: "set", Elem: et}
				}
			}
			if ve.Name == "sum" && len(ce.Args) == 1 && g.lookupVar(ve.Name) == nil {
				ot := g.typeOf(ce.Args[0])
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" || ot.Kind == "array" {
					return optElemType(ot)
				}
			}
			if ve.Name == "sorted" && len(ce.Args) == 1 && g.lookupVar(ve.Name) == nil {
				if ot := g.covDeref(g.typeOf(ce.Args[0])); ot != nil && ot.Kind == "list" {
					return ot
				}
			}
			if ve.Name == "push" && len(ce.Args) == 2 && g.lookupVar(ve.Name) == nil {
				ot := g.typeOf(ce.Args[0])
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" {
					return ot
				}
			}
			if ve.Name == "enumerate" && len(ce.Args) == 1 && g.lookupVar(ve.Name) == nil {
				ot := g.typeOf(ce.Args[0])
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" && ot.Elem != nil {
					return listOf(&VType{Kind: "tuple", Params: []*VType{tInt, ot.Elem}})
				}
			}
			if ve.Name == "filter" && len(ce.Args) == 2 {
				ot := g.typeOf(ce.Args[0])
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" {
					return ot
				}
			}
			if ve.Name == "map" && len(ce.Args) == 2 {
				ot := g.typeOf(ce.Args[0])
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" {
					ft := g.typeOf(ce.Args[1])
					if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
						return listOf(ft.Ret)
					}
					return ot
				}
			}
			if ve.Name == "reduce" && len(ce.Args) >= 3 {
				ft := g.typeOf(ce.Args[1])
				if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
					return ft.Ret
				}
				return g.typeOf(ce.Args[2])
			}
		}
		if fe, ok2 := ce.Fn.(*FieldExpr); ok2 {
			if ot := g.typeOf(fe.Obj); ot != nil {
				rt := ot
				if rt.Kind == "ref" && rt.Elem != nil {
					rt = rt.Elem
				}
				if rt.Kind == "iface" {
					if r := g.ifaceMethodRetOf(rt, fe.Name, ce); r != nil {
						return r
					}
				}
			}
			if mr := g.genMethodRetType(ce); mr != nil {
				return mr
			}
			if len(ce.Args) == 0 && (fe.Name == "sort" || fe.Name == "sorted" || fe.Name == "reverse" || fe.Name == "reversed") {
				if ot := g.covDeref(g.typeOf(fe.Obj)); ot != nil && ot.Kind == "list" {
					return ot
				}
			}
			{
				ot := g.typeOf(fe.Obj)
				if ve, ok := fe.Obj.(*VarExpr); ok {
					if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "set" {
						ot = v.typ
					}
				}
				if ot != nil && ot.Kind == "set" && ot.Elem != nil && ot.Elem.Kind != "any" {
					switch fe.Name {
					case "has", "contains", "is_empty", "remove", "discard", "delete":
						return tBool
					case "len":
						return tInt
					case "to_list":
						return listOf(ot.Elem)
					case "add", "clear", "union", "intersect", "difference":
						return ot
					}
				}
			}
			if fe.Name == "alloc" && len(ce.Args) == 1 {
				if ot := g.typeOf(fe.Obj); ot != nil && ot.Kind == "arena" {
					return g.typeOf(ce.Args[0])
				}
			}
			if fe.Name == "get" && len(ce.Args) == 1 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot != nil && ot.Kind == "map" && ot.Val != nil {
					if ot.Val.Kind == "option" {
						return ot.Val
					}
					return optionOf(ot.Val)
				}
			}
			if len(ce.Args) == 0 && (fe.Name == "keys" || fe.Name == "values" || fe.Name == "entries") {
				ot := g.typeOf(fe.Obj)
				if ot != nil && ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot != nil && ot.Kind == "map" && ot.Key != nil && ot.Val != nil {
					switch fe.Name {
					case "keys":
						return listOf(ot.Key)
					case "values":
						return listOf(ot.Val)
					case "entries":
						return listOf(tupleOf([]*VType{ot.Key, ot.Val}))
					}
				}
			}
			if fe.Name == "addr" && len(ce.Args) == 0 {
				ot := g.typeOf(fe.Obj)
				if ot != nil && ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot != nil && (ot.Kind == "http-server" || ot.Kind == "listener") {
					return tString
				}
			}
			if len(ce.Args) == 0 && (fe.Name == "first" || fe.Name == "last") {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" || ot.Kind == "array" {
					return optionOf(optElemType(ot))
				}
			}
			if ve2, ok3 := fe.Obj.(*VarExpr); ok3 && (fe.Name == "min" || fe.Name == "max") && len(ce.Args) >= 1 {
				if v := g.lookupVar(ve2.Name); v != nil && v.isMod == "math" {
					if len(ce.Args) == 1 {
						ot := g.typeOf(ce.Args[0])
						if ot.Kind == "ref" {
							ot = ot.Elem
						}
						if ot.Kind == "list" || ot.Kind == "array" {
							return optElemType(ot)
						}
						return ot
					}
					res := tInt
					for _, a := range ce.Args {
						if g.typeOf(a).Kind == "float" {
							res = tFloat
						}
					}
					return res
				}
			}
			if fe.Name == "map" && len(ce.Args) == 1 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "option" {
					ft := g.typeOf(ce.Args[0])
					if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
						return optionOf(ft.Ret)
					}
					return ot
				}
			}
			if fe.Name == "abs" && len(ce.Args) == 1 {
				at := g.covDeref(g.typeOf(ce.Args[0]))
				if at.Kind == "int" || at.Kind == "float" || optIsBigDecKind(at.Kind) {
					return at
				}
				return tFloat
			}
			if len(ce.Args) == 0 && (fe.Name == "abs" || fe.Name == "to_int") {
				if ot := g.covDeref(g.typeOf(fe.Obj)); ot != nil && optIsBigDecKind(ot.Kind) {
					if fe.Name == "to_int" {
						return tInt
					}
					return ot
				}
			}
			if fe.Name == "filter" && len(ce.Args) == 1 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" {
					return ot
				}
			}
			if fe.Name == "map" && len(ce.Args) == 1 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" {
					ft := g.typeOf(ce.Args[0])
					if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
						return listOf(ft.Ret)
					}
					return ot
				}
			}
			if fe.Name == "next" && len(ce.Args) == 0 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "generator" {
					el := ot.Elem
					if el == nil || el.Kind == "any" {
						el = tInt
					}
					return optionOf(el)
				}
			}
			if fe.Name == "reduce" && len(ce.Args) >= 2 {
				ft := g.typeOf(ce.Args[0])
				if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
					return ft.Ret
				}
				return g.typeOf(ce.Args[1])
			}
			if fe.Name == "sum" && len(ce.Args) == 0 {
				ot := g.typeOf(fe.Obj)
				if ot.Kind == "ref" {
					ot = ot.Elem
				}
				if ot.Kind == "list" && ot.Elem != nil && ot.Elem.Kind != "any" {
					return ot.Elem
				}
				if ot.Kind == "array" {
					if ot.Name == "f64" {
						return tFloat
					}
					return tInt
				}
			}
		}
	}
	if re, ok := e.(*RecvExpr); ok {
		ct := g.typeOf(re.Ch)
		if ct != nil && ct.Kind == "ref" {
			ct = ct.Elem
		}
		if ct != nil && ct.Kind == "chan" && ct.Elem != nil {
			return ct.Elem
		}
	}
	if ll, ok := e.(*ListLit); ok && len(ll.Elems) > 0 {
		if first := g.typeOf(ll.Elems[0]); first != nil && first.Kind != "any" && first.Kind != "typevar" {
			for _, el := range ll.Elems[1:] {
				if et := g.typeOf(el); et != nil {
					u := unify(first, et)
					if u == nil || u.Kind == "any" || !optConvOK(et, u) {
						return listOf(tAny)
					}
				}
			}
		}
	}
	if fe, ok := e.(*FieldExpr); ok && fe.Optional {
		if ot := g.typeOf(fe.Obj); ot != nil && ot.Kind == "none" {
			if rt := g.types[fe]; rt != nil && rt.Kind == "option" && rt.Elem != nil && rt.Elem.Kind != "any" && rt.Elem.Kind != "typevar" {
				return rt
			}
			return optionOf(tInt)
		}
	}
	if me, ok := e.(*MatchExpr); ok {
		// Heterogeneous arm types box to json (the interpreter is
		// dynamic here); uniform arms take their common type.
		var acc *VType
		uniform := true
		anyFloat := false
		for _, arm := range me.Arms {
			var at *VType
			if be, ok := arm.Body.(*BlockExpr); ok {
				if len(be.Stmts) > 0 {
					if es, ok := be.Stmts[len(be.Stmts)-1].(*ExprStmt); ok {
						at = g.typeOf(es.Expr)
					}
				}
			} else {
				at = g.typeOf(arm.Body)
			}
			if at == nil || at.Kind == "any" || at.Kind == "typevar" || at.Kind == "void" {
				uniform = false
				break
			}
			if at.Kind == "float" {
				anyFloat = true
			}
			if acc == nil {
				acc = at
			} else if acc.String() != at.String() {
				if (acc.Kind == "int" || acc.Kind == "float") && (at.Kind == "int" || at.Kind == "float") {
					continue
				}
				uniform = false
				break
			}
		}
		if uniform && acc != nil {
			if anyFloat && (acc.Kind == "int" || acc.Kind == "float") {
				return tFloat
			}
			return acc
		}
		if acc != nil {
			return tJSON
		}
	}
	if t := g.covTypeOf(e); t != nil {
		return t
	}
	if ve, ok := e.(*VarExpr); ok {
		// A lambda variable whose checker-recorded signature still has an
		// any (e.g. its body calls a method on an interface-typed
		// parameter, which the checker types as any): prefer the
		// signature --opt inferred for the variable.
		if ct, ok2 := g.types[e]; ok2 && ct != nil && ct.Kind == "fn" && fnSigHasAny(ct) {
			if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "fn" && !fnSigHasAny(v.typ) {
				return v.typ
			}
		}
	}
	if t, ok := g.types[e]; ok && t != nil && t.Kind != "any" && !(t.Kind == "list" && (t.Elem == nil || t.Elem.Kind == "any")) {
		return t
	}
	if ve, ok := e.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind != "any" {
			return v.typ
		}
	}
	if ue, ok := e.(*UnaryExpr); ok {
		if ue.Op == "!" {
			return tBool
		}
		if ut := g.typeOf(ue.Expr); ut != nil && ut.Kind != "any" {
			return ut
		}
	}
	if be, ok := e.(*BinaryExpr); ok {
		switch be.Op {
		case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
			return tBool
		default:
			lt := g.typeOf(be.Left)
			rt := g.typeOf(be.Right)
			if lt.Kind == "string" || rt.Kind == "string" {
				return tString
			}
			if lt.Kind == "float" || rt.Kind == "float" {
				return tFloat
			}
			if lt.Kind == "decimal" || rt.Kind == "decimal" {
				return &VType{Kind: "decimal"}
			}
			if lt.Kind == "bigint" || rt.Kind == "bigint" {
				return &VType{Kind: "bigint"}
			}
			if lt != nil && lt.Kind != "any" {
				return lt
			}
			if rt != nil && rt.Kind != "any" {
				return rt
			}
		}
	}
	if ie, ok := e.(*IfExpr); ok && len(ie.Then) > 0 {
		if es, ok2 := ie.Then[len(ie.Then)-1].(*ExprStmt); ok2 {
			if tt := g.typeOf(es.Expr); tt != nil && tt.Kind != "any" {
				return tt
			}
		}
	}
	if fe, ok := e.(*FieldExpr); ok {
		ot := g.typeOf(fe.Obj)
		if ot.Kind == "ref" && ot.Elem != nil {
			ot = ot.Elem
		}
		if ot.Kind == "iface" {
			if ft := g.ifaceFieldTypeOf(ot, fe.Name); ft != nil {
				return ft
			}
		}
		if ot.Kind == "struct" {
			if info := g.structInfos[ot.Name]; info != nil {
				if ft, ok2 := info.Fields[fe.Name]; ok2 {
					return ft
				}
			}
		}
	}
	if t, ok := g.types[e]; ok && t != nil {
		return t
	}
	return tAny
}

func (g *optCodegen) cType(t *VType, span Span) string {
	if t == nil {
		g.fail(span, "missing static type (annotate or use --native)")
	}
	if c := g.optDataCType(t); c != "" {
		return c
	}
	if c := g.sysCType(t); c != "" {
		return c
	}
	if g.gen != nil && (t.Kind == "struct" || t.Kind == "enum" || t.Kind == "typevar") {
		t = g.genLower(t)
		if t.Kind == "typevar" || (t.Kind == "struct" && g.gen.structs[t.Name] != nil) || (t.Kind == "enum" && g.gen.enums[t.Name] != nil) {
			g.fail(span, "cannot determine the concrete type of %s in --opt (annotate it)", t)
		}
	}
	switch t.Kind {
	case "int":
		return "int64_t"
	case "float":
		return "double"
	case "bool":
		return "bool"
	case "string":
		return "VStr"
	case "void":
		return "void"
	case "arena":
		return "VArena*"
	case "cptr":
		return "void*"
	case "rawptr":
		return "VRawPtr"
	case "rawbuf":
		return "VRawBuf"
	case "bigint":
		g.bigNeed(span)
		return "VBigInt*"
	case "decimal":
		g.bigNeed(span)
		return "VDecimal*"
	case "fixedarray":
		return g.cType(listOf(t.Elem), span)
	case "array":
		switch t.Name {
		case "f64":
			return "VVec_f64"
		case "u8":
			return "VVec_u8"
		default:
			return "VVec_i64"
		}
	case "list":
		if t.Elem == nil {
			g.fail(span, "untyped list<any> is not supported in --opt (push a typed element or annotate list<T>, or use --native)")
		}
		if t.Elem.Kind == "any" {
			if g.opts.Freestanding {
				g.fail(span, "untyped list<any> is not supported in --freestanding mode")
			}
			g.dataInit()
			ec := "VJson"
			if name, ok := g.emittedVecs[ec]; ok {
				return name
			}
			name := fmt.Sprintf("VVec_T%d", len(g.emittedVecs)+1)
			g.emittedVecs[ec] = name
			fmt.Fprintf(&g.typeDecls, "DEFINE_VVEC(%s, %s)\n", name, ec)
			return name
		}
		switch t.Elem.Kind {
		case "int":
			return "VVec_i64"
		case "float":
			return "VVec_f64"
		case "bool":
			return "VVec_bool"
		case "string":
			return "VVec_str"
		default:
			ec := g.cType(t.Elem, span)
			if name, ok := g.emittedVecs[ec]; ok {
				return name
			}
			name := fmt.Sprintf("VVec_T%d", len(g.emittedVecs)+1)
			g.emittedVecs[ec] = name
			if g.genVecOfIncomplete(name, ec, g.genLower(t.Elem)) {
				return name
			}
			fmt.Fprintf(&g.typeDecls, "DEFINE_VVEC(%s, %s)\n", name, ec)
			return name
		}
	case "struct":
		return "S_" + t.Name
	case "enum":
		return "E_" + t.Name
	case "ref":
		inner := g.cType(t.Elem, span)
		if t.Mutable {
			return inner + "*"
		}
		return "const " + inner + "*"
	case "map":
		kt := t.Key
		vt := t.Val
		if kt == nil || kt.Kind == "any" {
			kt = tString
		}
		if vt == nil || vt.Kind == "any" {
			if g.opts.Freestanding {
				g.fail(span, "untyped map values are not supported in --freestanding mode")
			}
			g.dataInit()
			vt = tJSON
		}
		kc := g.cType(kt, span)
		vc := g.cType(vt, span)
		key := kc + "|" + vc
		if name, ok := g.emittedMaps[key]; ok {
			return name
		}
		var hashFn, eqFn string
		switch kt.Kind {
		case "string":
			hashFn, eqFn = "v_hash_str", "v_eq_str"
		case "int":
			hashFn, eqFn = "v_hash_i64", "v_eq_i64"
		case "float":
			hashFn, eqFn = "v_hash_f64", "v_eq_f64"
		case "bool":
			hashFn, eqFn = "v_hash_bool", "v_eq_bool"
		default:
			g.fail(span, "map key type %s is not supported in --opt", kt)
		}
		name := fmt.Sprintf("VMap_%d", len(g.emittedMaps)+1)
		g.emittedMaps[key] = name
		if g.covMapOfIncomplete(name, kc, vc, vt, fmt.Sprintf("%s, %s, %s, %s, %s, %s", name, kc, vc, hashFn, eqFn, strings.Replace(hashFn, "v_hash_", "vrt_kcmp_", 1))) {
			return name
		}
		fmt.Fprintf(&g.typeDecls, "DEFINE_VMAP(%s, %s, %s, %s, %s, %s)\n", name, kc, vc, hashFn, eqFn, strings.Replace(hashFn, "v_hash_", "vrt_kcmp_", 1))
		return name
	case "fn":
		retT := t.Ret
		if retT == nil || retT.Kind == "any" {
			retT = tVoid
		}
		retC := g.cType(retT, span)
		var pCs []string
		for _, p := range t.Params {
			if p.Kind == "any" {
				if g.opts.Freestanding {
					g.fail(span, "fn with any parameter is not supported in --freestanding mode")
				}
				g.dataInit()
				pCs = append(pCs, "VJson")
				continue
			}
			pCs = append(pCs, g.cType(p, span))
		}
		sigKey := retC + "(" + strings.Join(pCs, ",") + ")"
		if name, ok := g.emittedFns[sigKey]; ok {
			return name
		}
		name := fmt.Sprintf("VFn_%d", len(g.emittedFns)+1)
		g.emittedFns[sigKey] = name
		plist := "void*"
		if len(pCs) > 0 {
			plist = "void*, " + strings.Join(pCs, ", ")
		}
		fmt.Fprintf(&g.typeDecls, "typedef struct { %s (*fn)(%s); void* env; } %s;\n", retC, plist, name)
		return name
	case "generator":
		if g.opts.Freestanding {
			g.fail(span, "generators are not supported in --freestanding mode")
		}
		et := t.Elem
		if et == nil || et.Kind == "any" {
			et = tInt
		}
		ec := g.cType(et, span)
		optC := g.cType(optionOf(et), span)
		if name, ok := g.emittedGens[ec]; ok {
			return name + "*"
		}
		name := fmt.Sprintf("VGen_%d", len(g.emittedGens)+1)
		g.emittedGens[ec] = name
		fmt.Fprintf(&g.typeDecls, `typedef struct %s {
    pthread_t th;
    pthread_mutex_t mu;
    pthread_cond_t cv;
    int state;
    bool closed;
    bool joined;
    bool has_err;
    VStr err_msg;
    const char* err_kind;
    %s val;
    void* args;
} %s;
static inline void %s_close(%s* g) {
    if (!g) return;
    pthread_mutex_lock(&g->mu);
    g->closed = true;
    pthread_cond_broadcast(&g->cv);
    bool do_join = !g->joined;
    if (do_join) g->joined = true;
    pthread_mutex_unlock(&g->mu);
    if (do_join) pthread_join(g->th, NULL);
}
static inline bool %s_await(%s* g) {
    pthread_mutex_lock(&g->mu);
    while (g->state == 0 && !g->closed) pthread_cond_wait(&g->cv, &g->mu);
    bool go = !g->closed;
    pthread_mutex_unlock(&g->mu);
    return go;
}
static inline bool %s_yield(%s* g, %s v) {
    pthread_mutex_lock(&g->mu);
    if (g->closed) { pthread_mutex_unlock(&g->mu); return false; }
    g->val = v;
    g->state = 2;
    pthread_cond_broadcast(&g->cv);
    while ((g->state == 2 || g->state == 0) && !g->closed) pthread_cond_wait(&g->cv, &g->mu);
    bool go = !g->closed;
    pthread_mutex_unlock(&g->mu);
    return go;
}
static inline %s %s_next(%s* g) {
    if (!g) return (%s){.some = false};
    pthread_mutex_lock(&g->mu);
    if (g->closed || g->state == 3) {
        bool he = g->has_err; VStr m = g->err_msg; const char* k = g->err_kind;
        g->has_err = false;
        pthread_mutex_unlock(&g->mu);
        if (g->state == 3) %s_close(g);
        if (he) vrt_raise(m, k);
        return (%s){.some = false};
    }
    g->state = 1;
    pthread_cond_broadcast(&g->cv);
    while (g->state == 1 && !g->closed) pthread_cond_wait(&g->cv, &g->mu);
    if (g->state == 2 && !g->closed) {
        %s v = g->val;
        g->state = 0;
        pthread_mutex_unlock(&g->mu);
        return (%s){.some = true, .val = v};
    }
    bool he = g->has_err; VStr m = g->err_msg; const char* k = g->err_kind;
    g->has_err = false;
    pthread_mutex_unlock(&g->mu);
    %s_close(g);
    if (he) vrt_raise(m, k);
    return (%s){.some = false};
}
`, name, ec, name, name, name, name, name, name, name, ec, optC, name, name, optC, name, optC, ec, optC, name, optC)
		return name + "*"
	case "chan", "fiber":
		return g.fiberCType(t, span)
	case "tuple":
		var elems []string
		for _, p := range t.Params {
			elems = append(elems, g.cType(p, span))
		}
		key := strings.Join(elems, "|")
		if name, ok := g.emittedTuples[key]; ok {
			return name
		}
		name := fmt.Sprintf("VTup_%d", len(g.emittedTuples)+1)
		g.emittedTuples[key] = name
		fmt.Fprintf(&g.typeDecls, "typedef struct { ")
		for i, ec := range elems {
			fmt.Fprintf(&g.typeDecls, "%s f%d; ", ec, i)
		}
		fmt.Fprintf(&g.typeDecls, "} %s;\n", name)
		return name
	case "option":
		et := t.Elem
		if et == nil || et.Kind == "any" {
			et = tInt
		}
		ec := g.cType(et, span)
		if name, ok := g.emittedOpts[ec]; ok {
			return name
		}
		name := fmt.Sprintf("VOpt_%d", len(g.emittedOpts)+1)
		g.emittedOpts[ec] = name
		fmt.Fprintf(&g.typeDecls, "typedef struct { bool some; %s val; } %s;\n", ec, name)
		return name
	case "result":
		okT := t.Elem
		errT := t.Val
		if okT == nil || okT.Kind == "any" {
			okT = tInt
		}
		if errT == nil || errT.Kind == "any" {
			errT = tString
		}
		okC := g.cType(okT, span)
		errC := g.cType(errT, span)
		key := okC + "|" + errC
		if name, ok := g.emittedRes[key]; ok {
			return name
		}
		name := fmt.Sprintf("VRes_%d", len(g.emittedRes)+1)
		g.emittedRes[key] = name
		fmt.Fprintf(&g.typeDecls, "typedef struct { bool ok; %s ok_val; %s err_val; } %s;\n", okC, errC, name)
		return name
	}
	if c := g.covCType(t, span); c != "" {
		return c
	}
	g.fail(span, "type %s is not yet supported in --opt (use --native)", t.String())
	return "int64_t"
}

// refAwareType is typeOf(e) except that a variable whose opt-internal
// type is a reference (a by-ref `self`, where the checker still records
// the struct type) reports the reference type, so field/index/method
// codegen dereferences it.
func (g *optCodegen) refAwareType(e Expr) *VType {
	if ve, ok := e.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "ref" {
			return v.typ
		}
	}
	return g.typeOf(e)
}

// optConvOK reports whether a value of type from can be converted to
// type to with convertC (same kind, or numeric int/float widening, or an
// unresolved source type that convertC passes through).
func optConvOK(from, to *VType) bool {
	if from == nil || to == nil {
		return true
	}
	if from.Kind == "any" || from.Kind == "typevar" || to.Kind == "any" || to.Kind == "typevar" {
		return true
	}
	if from.Kind == to.Kind {
		return true
	}
	num := func(k string) bool { return k == "int" || k == "float" }
	if num(from.Kind) && num(to.Kind) {
		return true
	}
	// Exact-numeric widenings convertC performs (checker compatible()).
	if from.Kind == "int" && (to.Kind == "bigint" || to.Kind == "decimal") {
		return true
	}
	return from.Kind == "bigint" && to.Kind == "decimal"
}

// arenaAllocParts recognizes `arena.alloc(x)` (non-rawbuf): the call and
// its field expression, or nil.
func (g *optCodegen) arenaAllocParts(e Expr) (*CallExpr, *FieldExpr) {
	ce, ok := e.(*CallExpr)
	if !ok || len(ce.Args) != 1 {
		return nil, nil
	}
	fe, ok := ce.Fn.(*FieldExpr)
	if !ok || fe.Name != "alloc" {
		return nil, nil
	}
	if ot := g.typeOf(fe.Obj); ot == nil || ot.Kind != "arena" {
		return nil, nil
	}
	if at := g.typeOf(ce.Args[0]); at != nil && at.Kind == "rawbuf" {
		return nil, nil
	}
	return ce, fe
}

// optAddrPlace reports whether e is a variable, field or list-element path
// (an expression whose address can be taken in the generated C).
func (g *optCodegen) optAddrPlace(e Expr) bool {
	switch x := e.(type) {
	case *VarExpr:
		return true
	case *FieldExpr:
		return g.optAddrPlace(x.Obj)
	case *IndexExpr:
		return g.optMapOf(x.Obj) == nil && g.optAddrPlace(x.Obj)
	case *UnaryExpr:
		return x.Op == "*" && g.optAddrPlace(x.Expr)
	}
	return false
}

// mapKeyType is the C key type of map type mt: untyped maps are
// string-keyed in C (keys convert through their printed form).
func (g *optCodegen) mapKeyType(mt *VType) *VType {
	if mt != nil && mt.Key != nil && mt.Key.Kind == "any" {
		return tString
	}
	if mt == nil {
		return tString
	}
	return mt.Key
}

// optMapOf returns the map type of e (looking through a reference), or nil.
func (g *optCodegen) optMapOf(e Expr) *VType {
	t := g.typeOf(e)
	if t != nil && t.Kind == "ref" {
		t = t.Elem
	}
	if t != nil && t.Kind == "map" {
		return t
	}
	return nil
}

// copyFn returns the name of a C function that deep-copies a value of type t
// (the implementation of copy(x)); helpers are generated on demand, one per
// C type.
func (g *optCodegen) copyFn(t *VType, span Span) string {
	t = g.genLower(t)
	ct := g.cType(t, span)
	if g.copyFns == nil {
		g.copyFns = map[string]string{}
	}
	if name, ok := g.copyFns[ct]; ok {
		return name
	}
	name := fmt.Sprintf("vrt_copy_%d", len(g.copyFns)+1)
	g.copyFns[ct] = name // registered first: recursive types refer to themselves
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s v);\n", ct, name, ct)
	var b strings.Builder
	fmt.Fprintf(&b, "static %s %s(%s v) {\n", ct, name, ct)
	plain := func(et *VType) bool {
		if et == nil {
			return true
		}
		switch et.Kind {
		case "int", "float", "bool", "string", "fn", "rawbuf", "arena", "any":
			return true
		}
		return false
	}
	switch t.Kind {
	case "list", "array":
		et := t.Elem
		fmt.Fprintf(&b, "    %s o = v;\n    if (v.data != NULL) {\n", ct)
		fmt.Fprintf(&b, "        int64_t n = v.cap > v.len ? v.cap : v.len; if (n < 1) n = 1;\n")
		fmt.Fprintf(&b, "        o.data = v_lsan_malloc((size_t)n * sizeof(*v.data));\n        o.cap = n;\n")
		if t.Kind == "array" || plain(et) {
			fmt.Fprintf(&b, "        for (int64_t i = 0; i < v.len; i++) o.data[i] = v.data[i];\n")
		} else {
			fmt.Fprintf(&b, "        for (int64_t i = 0; i < v.len; i++) o.data[i] = %s(v.data[i]);\n", g.copyFn(et, span))
		}
		fmt.Fprintf(&b, "    }\n    return o;\n")
	case "map":
		fmt.Fprintf(&b, "    %s o = v;\n    if (v.cap > 0) {\n", ct)
		fmt.Fprintf(&b, "        o.keys = v_lsan_malloc((size_t)v.cap * sizeof(*v.keys));\n")
		fmt.Fprintf(&b, "        o.vals = v_lsan_malloc((size_t)v.cap * sizeof(*v.vals));\n")
		fmt.Fprintf(&b, "        o.states = v_lsan_malloc((size_t)v.cap);\n")
		val := "v.vals[i]"
		if !plain(t.Val) {
			val = g.copyFn(t.Val, span) + "(v.vals[i])"
		}
		fmt.Fprintf(&b, "        for (int64_t i = 0; i < v.cap; i++) {\n            o.states[i] = v.states[i];\n")
		fmt.Fprintf(&b, "            if (v.states[i] == 1) { o.keys[i] = v.keys[i]; o.vals[i] = %s; }\n        }\n", val)
		fmt.Fprintf(&b, "    }\n    return o;\n")
	case "struct":
		fmt.Fprintf(&b, "    %s o = v;\n", ct)
		if info := g.structInfos[t.Name]; info != nil {
			for _, fname := range info.FieldOrder {
				if ft := info.Fields[fname]; !plain(ft) {
					fmt.Fprintf(&b, "    o.%s = %s(v.%s);\n", cIdent(fname), g.copyFn(ft, span), cIdent(fname))
				}
			}
		}
		fmt.Fprintf(&b, "    return o;\n")
	case "enum":
		fmt.Fprintf(&b, "    %s o = v;\n    switch (v.tag) {\n", ct)
		if info := g.enumInfos[t.Name]; info != nil {
			for vi, vname := range info.VariantOrder {
				var lines []string
				for fi, ft := range info.Variants[vname] {
					if !plain(ft) {
						lines = append(lines, fmt.Sprintf("o.u.v%d.f%d = %s(v.u.v%d.f%d);", vi, fi, g.copyFn(ft, span), vi, fi))
					}
				}
				if len(lines) > 0 {
					fmt.Fprintf(&b, "    case %d: %s break;\n", vi, strings.Join(lines, " "))
				}
			}
		}
		fmt.Fprintf(&b, "    default: break;\n    }\n    return o;\n")
	case "tuple":
		fmt.Fprintf(&b, "    %s o = v;\n", ct)
		for i, pt := range t.Params {
			if !plain(pt) {
				fmt.Fprintf(&b, "    o.f%d = %s(v.f%d);\n", i, g.copyFn(pt, span), i)
			}
		}
		fmt.Fprintf(&b, "    return o;\n")
	case "option":
		fmt.Fprintf(&b, "    %s o = v;\n", ct)
		if !plain(t.Elem) {
			fmt.Fprintf(&b, "    if (v.some) o.val = %s(v.val);\n", g.copyFn(t.Elem, span))
		}
		fmt.Fprintf(&b, "    return o;\n")
	case "result":
		fmt.Fprintf(&b, "    %s o = v;\n", ct)
		if !plain(t.Elem) {
			fmt.Fprintf(&b, "    if (v.ok) o.ok_val = %s(v.ok_val);\n", g.copyFn(t.Elem, span))
		}
		if !plain(t.Val) {
			fmt.Fprintf(&b, "    if (!v.ok) o.err_val = %s(v.err_val);\n", g.copyFn(t.Val, span))
		}
		fmt.Fprintf(&b, "    return o;\n")
	case "set":
		sname := g.covSetType(t.Elem, span)
		fmt.Fprintf(&b, "    %s* o = %s_new();\n", sname, sname)
		fmt.Fprintf(&b, "    for (int64_t i = 0; i < (v ? v->items.len : 0); i++) %s_add(o, v->items.data[i]);\n", sname)
		fmt.Fprintf(&b, "    return o;\n")
	case "iface":
		g.ifaceCopyBody(&b, t, ct, span)
	default:
		fmt.Fprintf(&b, "    return v;\n")
	}
	b.WriteString("}\n")
	g.copyDefs.WriteString(b.String())
	return name
}

func (g *optCodegen) zeroC(t *VType, span Span) string {
	if c := g.optDataZero(t); c != "" {
		return c
	}
	switch t.Kind {
	case "int":
		return "0LL"
	case "float":
		return "0.0"
	case "bool":
		return "false"
	case "string":
		return `v_str_lit("", 0)`
	case "rawptr":
		return "((VRawPtr){v_raw_alloc(0), 0})"
	case "arena", "cptr":
		return "NULL"
	case "ref":
		return "NULL"
	case "rawbuf":
		return "v_raw_alloc(0)"
	case "list", "array", "map", "fixedarray":
		return g.cType(t, span) + "_new()"
	case "generator":
		return "NULL"
	case "fn":
		return fmt.Sprintf("(%s){NULL, NULL}", g.cType(t, span))
	case "struct", "enum", "tuple", "option", "result", "iface":
		return fmt.Sprintf("(%s){0}", g.cType(t, span))
	case "set":
		return g.covSetZero(t, span)
	case "bigint":
		g.bigNeed(span)
		return "vb_zero()"
	case "decimal":
		g.bigNeed(span)
		return "vd_zero()"
	}
	return "0"
}

func (g *optCodegen) convertC(code string, from, to *VType, span Span) string {
	if to == nil || from == nil || to.Kind == "void" {
		return code
	}
	if to.Kind == "iface" {
		if c, ok := g.ifaceBoxConvert(code, from, to, span); ok {
			return c
		}
	}
	if from.Kind == "fixedarray" && to.Kind == "fixedarray" {
		// Fixed arrays are value types: copy on assignment/parameter/
		// return boundaries (the vec backing is copied).
		ct := g.cType(to, span)
		return fmt.Sprintf("%s_slice(%s, 0, 0, false, false)", ct, code)
	}
	if c, ok := g.optDataConvert(code, from, to, span); ok {
		return c
	}
	if to.Kind == "any" {
		return code
	}
	if c, ok := g.sysConvert(code, from, to, span); ok {
		return c
	}
	if from.Kind == "ref" && to.Kind != "ref" && from.Elem != nil && (to.Kind == "struct" || to.Kind == "enum") && from.Elem.String() == to.String() {
		return "(*(" + code + "))" // a by-reference receiver copied into a value
	}
	if from.Kind == "int" && to.Kind == "float" {
		return "((double)(" + code + "))"
	}
	if to.Kind == "string" && (from.Kind == "int" || from.Kind == "float" || from.Kind == "bool") {
		switch from.Kind {
		case "int":
			return "v_i64_str(" + code + ")"
		case "float":
			return "v_f64_str(" + code + ")"
		default:
			return "v_bool_str(" + code + ")"
		}
	}
	if c, ok := g.optLiftConv(code, from, to, span); ok {
		return c
	}
	if c, ok := g.bigConvertC(code, from, to, span); ok {
		return c
	}
	if to.Kind == "option" && from.Kind == "none" {
		return fmt.Sprintf("(%s){.some = false}", g.cType(to, span))
	}
	if to.Kind == "cptr" && from.Kind == "none" {
		return "((void*)0)"
	}
	if to.Kind == "option" && from.Kind != "option" {
		return fmt.Sprintf("(%s){.some = true, .val = %s}", g.cType(to, span), g.convertC(code, from, to.Elem, span))
	}
	return code
}

type optBuildOpts struct {
	Debug        bool
	Lib          bool
	Python       bool // build a CPython extension (implies Lib; see pyext.go)
	Freestanding bool
	// Measured optimization flags (opt_flags.go), all threaded into the
	// artifact cache key and never combined with fast-math: generated
	// output must stay byte-identical to a plain --opt build.
	LTO         bool      // --lto: ThinLTO when the compiler accepts it, else full LTO
	Vec         bool      // --vec: vectorizer width hint (prefer-, else force-vector-width)
	PGOGenerate string    // --pgo-generate=<dir>: -fprofile-instr-generate into dir
	PGOUse      string    // --pgo-use=<profdata>: -fprofile-instr-use the merged profile
	PGOUseHash  string    // SHA-256 of PGOUse contents; filled in compileOptArtifact
	LTOFlag     string    // resolved LTO flag ("-flto=thin"/"-flto"); set on cache miss
	VecFlag     string    // resolved -mllvm vector-width spelling; set on cache miss
	MonoReport  *[]string // when set, receives the generic instantiations (opt_generics.go)
	// ExportSigs, when non-nil, receives every top-level function that is a
	// C-ABI / Python-extension export candidate (non-extern), with its
	// inferred signature (generic functions marked), whether or not its
	// types are supported. pyext.go uses it to validate types and generate
	// CPython wrappers.
	ExportSigs *[]pyExportSig
	// ExportCTypes, when non-nil, is filled with VType.String() -> C type
	// name for every supported type reachable from exported signatures
	// (including struct fields and container elements), so pyext.go can
	// name generated typedefs (VOpt_N, VTup_N, VVec_TN, VMap_N, ...) that
	// it cannot recompute deterministically.
	ExportCTypes map[string]string
	Sandbox      *SandboxConfig
	// DepHash is the transitive import-graph hash (optDepHash) mixed
	// into the artifact cache key; computed in compileOptArtifact when
	// empty.
	DepHash string
	// Target is an optional clang --target triple (e.g.
	// "x86_64-unknown-linux-gnu"); compileOptArtifact canonicalizes and
	// validates it (see opt_target.go). Empty means a host build.
	Target string
	// Reproducible requests byte-identical artifacts across build
	// directories/hosts (same compiler): path prefix maps, -Wdate-time,
	// SOURCE_DATE_EPOCH handling, no -march=native, stripped links.
	Reproducible bool
	// SourceDateEpoch, when non-empty, overrides the SOURCE_DATE_EPOCH
	// environment variable for reproducible builds.
	SourceDateEpoch string
}

const optFreestandingHeader = `#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>


// Zero-libc build: there is no unwinder or stderr, so runtime faults trap.
#define VRT_MAX_CALL_DEPTH 2048
#define VRT_DEPTH_LIMIT VRT_MAX_CALL_DEPTH
static int64_t vrt_call_depth = 0;
static inline void vrt_rt_error(const char* msg) { (void)msg; __builtin_trap(); }
static inline void vrt_contract_fail(const char* msg, int64_t len) { (void)msg; (void)len; __builtin_trap(); }
static inline int64_t vrt_iadd(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_add_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_isub(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_sub_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_imul(int64_t a, int64_t b) {
    int64_t r = 0;
    if (__builtin_expect(__builtin_mul_overflow(a, b, &r), 0)) vrt_rt_error("integer overflow");
    return r;
}
static inline int64_t vrt_ineg(int64_t a) {
    if (__builtin_expect(a == INT64_MIN, 0)) vrt_rt_error("integer overflow");
    return -a;
}
static inline int64_t vrt_wadd(int64_t a, int64_t b) { return (int64_t)((uint64_t)a + (uint64_t)b); }
static inline int64_t vrt_wsub(int64_t a, int64_t b) { return (int64_t)((uint64_t)a - (uint64_t)b); }
static inline int64_t vrt_wmul(int64_t a, int64_t b) { return (int64_t)((uint64_t)a * (uint64_t)b); }
static inline int64_t vrt_idiv(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("division by zero");
    if (__builtin_expect(a == INT64_MIN && b == -1, 0)) vrt_rt_error("integer overflow");
    return a / b;
}
static inline int64_t vrt_imod(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("modulo by zero");
    if (__builtin_expect(a == INT64_MIN && b == -1, 0)) vrt_rt_error("integer overflow");
    return a % b;
}
static inline int64_t vrt_shl(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) __builtin_trap();
    return (int64_t)((uint64_t)a << b);
}
static inline int64_t vrt_shr(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) __builtin_trap();
    return a >> b;
}
static inline int64_t vrt_iabs(int64_t a) {
    if (__builtin_expect(a == INT64_MIN, 0)) vrt_rt_error("integer overflow");
    return a < 0 ? -a : a;
}
static inline int64_t vrt_f2i(double d) {
    if (__builtin_expect(d != d || d == __builtin_huge_val() || d == -__builtin_huge_val() || d >= 9223372036854775808.0 || d < -9223372036854775808.0, 0)) __builtin_trap();
    return (int64_t)d;
}

static inline int64_t v_ipow(int64_t base, int64_t exp) {
    if (exp < 0) __builtin_trap();
    if (exp == 0 || base == 1) return 1;
    if (base == -1) return (exp & 1) ? -1 : 1;
    if (base == 0) return 0;
    int64_t res = 1;
    while (exp > 0) {
        if (exp & 1) {
            if (__builtin_mul_overflow(res, base, &res)) __builtin_trap();
        }
        exp >>= 1;
        if (exp > 0) {
            if (__builtin_mul_overflow(base, base, &base)) __builtin_trap();
        }
    }
    return res;
}
static inline double v_pow_dyn(int64_t base, int64_t exp) {
    if (exp < 0) __builtin_trap();
    return (double)v_ipow(base, exp);
}
`

func isCABIType(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "int", "float", "bool", "void":
		return true
	}
	return false
}

// cabiSupportedType reports whether t can cross the extended C-ABI library
// boundary (and therefore the Python extension boundary in pyext.go):
// scalars, string, bigint/decimal, lists and fixed arrays of supported
// elements, array<i64|f64|u8>, option/tuple/result/map/fn of supported
// types, and structs/enums whose fields/payloads are all (recursively)
// supported. A type that contains itself BY VALUE (struct/enum through
// struct/enum/option/tuple/result fields) is rejected: C cannot lay it
// out. Cycles through indirection (list/fixed-array/map values, fn
// signatures) are fine: those hold pointers. byVal carries "S:<name>"/
// "E:<name>" keys along the current by-value path; active carries every
// type string on the current path for termination.
func cabiSupportedType(t *VType, structs map[string]*structInfo, enums map[string]*enumInfo, byVal, active map[string]bool) bool {
	if t == nil {
		return false
	}
	// Struct/enum entry: a by-value cycle is rejected even if the type is
	// also active; an active but not by-value re-entry came through an
	// indirection boundary and is fine.
	if t.Kind == "struct" || t.Kind == "enum" {
		prefix := "S:"
		if t.Kind == "enum" {
			prefix = "E:"
		}
		bkey := prefix + t.Name
		if byVal[bkey] {
			return false
		}
		key := t.String()
		if active[key] {
			return true
		}
		byVal[bkey] = true
		active[key] = true
		defer delete(byVal, bkey)
		defer delete(active, key)
		if t.Kind == "struct" {
			info := structs[t.Name]
			if info == nil {
				return false
			}
			for _, fname := range info.FieldOrder {
				if !cabiSupportedType(info.Fields[fname], structs, enums, byVal, active) {
					return false
				}
			}
			return true
		}
		info := enums[t.Name]
		if info == nil {
			return false
		}
		for _, vname := range info.VariantOrder {
			for _, e := range info.Variants[vname] {
				if !cabiSupportedType(e, structs, enums, byVal, active) {
					return false
				}
			}
		}
		return true
	}
	key := t.String()
	if active[key] {
		return true
	}
	active[key] = true
	defer delete(active, key)
	nonVoid := func(e *VType) bool {
		return e != nil && e.Kind != "void" && cabiSupportedType(e, structs, enums, byVal, active)
	}
	indirect := func(e *VType) bool {
		// Through a pointer-holding container a fresh by-value path starts.
		return e != nil && e.Kind != "void" && cabiSupportedType(e, structs, enums, map[string]bool{}, active)
	}
	switch t.Kind {
	case "int", "float", "bool", "void", "string", "bigint", "decimal":
		return true
	case "list", "fixedarray":
		return indirect(t.Elem)
	case "option":
		return nonVoid(t.Elem)
	case "tuple":
		if len(t.Params) == 0 {
			return false
		}
		for _, e := range t.Params {
			if !nonVoid(e) {
				return false
			}
		}
		return true
	case "result":
		return nonVoid(t.Elem) && nonVoid(t.Val)
	case "map":
		if t.Key == nil || t.Val == nil {
			return false
		}
		switch t.Key.Kind {
		case "int", "float", "bool", "string":
		default:
			return false
		}
		return indirect(t.Val)
	case "array":
		switch t.Name {
		case "f64", "i64", "int", "u8", "":
			return true
		}
		return false
	case "fn":
		if t.Ret == nil || !cabiSupportedType(t.Ret, structs, enums, map[string]bool{}, active) {
			return false
		}
		for _, e := range t.Params {
			if e == nil || e.Kind == "void" || !cabiSupportedType(e, structs, enums, map[string]bool{}, active) {
				return false
			}
		}
		return true
	}
	return false
}

// recordPyCType records C type names for supported types reachable from t
// into opts.ExportCTypes (see its comment). seen guards recursive types.
func (g *optCodegen) recordPyCType(t *VType, seen map[string]bool) {
	if t == nil || g.opts.ExportCTypes == nil {
		return
	}
	key := t.String()
	if seen[key] {
		return
	}
	seen[key] = true
	if cabiSupportedType(t, g.structInfos, g.enumInfos, map[string]bool{}, map[string]bool{}) {
		if _, ok := g.opts.ExportCTypes[key]; !ok {
			g.opts.ExportCTypes[key] = g.cType(t, Span{})
		}
	}
	switch t.Kind {
	case "list", "fixedarray", "option":
		g.recordPyCType(t.Elem, seen)
	case "tuple", "fn":
		g.recordPyCType(t.Ret, seen)
		for _, e := range t.Params {
			g.recordPyCType(e, seen)
		}
	case "result":
		g.recordPyCType(t.Elem, seen)
		g.recordPyCType(t.Val, seen)
	case "map":
		g.recordPyCType(t.Key, seen)
		g.recordPyCType(t.Val, seen)
	case "struct":
		if info := g.structInfos[t.Name]; info != nil {
			for _, fname := range info.FieldOrder {
				g.recordPyCType(info.Fields[fname], seen)
			}
		}
	case "enum":
		if info := g.enumInfos[t.Name]; info != nil {
			for _, vname := range info.VariantOrder {
				for _, e := range info.Variants[vname] {
					g.recordPyCType(e, seen)
				}
			}
		}
	}
}

// cabiHeaderCollect gathers the type definitions an extended C-ABI header
// needs for a set of exported signatures: VStr, the fixed VVec_* views,
// and generated typedefs for compound types (VOpt_N/VTup_N/VRes_N/VMap_N/
// VVec_TN) and structs/enums, all in dependency (post-order) order.
// Layouts mirror the generated C exactly.
type cabiHeaderCollect struct {
	vstr   bool
	vecs   map[string]bool
	bodies map[string]string
	order  []string
	seen   map[string]bool
}

func (c *cabiHeaderCollect) addDef(name, body string) {
	if c.bodies == nil {
		c.bodies = map[string]string{}
	}
	if _, ok := c.bodies[name]; !ok {
		c.bodies[name] = body
		c.order = append(c.order, name)
	}
}

func (c *cabiHeaderCollect) add(g *optCodegen, t *VType, structs map[string]*structInfo, enums map[string]*enumInfo) {
	if t == nil {
		return
	}
	if c.vecs == nil {
		c.vecs = map[string]bool{}
	}
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	markVec := func(elemKind string) bool {
		switch elemKind {
		case "int":
			c.vecs["VVec_i64"] = true
		case "float":
			c.vecs["VVec_f64"] = true
		case "bool":
			c.vecs["VVec_bool"] = true
		case "string":
			c.vecs["VVec_str"] = true
			c.vstr = true
		default:
			return false
		}
		return true
	}
	switch t.Kind {
	case "string":
		c.vstr = true
	case "bigint":
		c.addDef("VBigInt", "typedef struct VBigInt VBigInt;\n")
	case "decimal":
		c.addDef("VDecimal", "typedef struct VDecimal VDecimal;\n")
	case "list", "fixedarray":
		if t.Elem == nil || markVec(t.Elem.Kind) {
			return
		}
		c.add(g, t.Elem, structs, enums)
		cname := g.cType(t, Span{})
		c.addDef(cname, fmt.Sprintf("typedef struct { %s* data; int64_t len; int64_t cap; } %s;\n", g.cType(t.Elem, Span{}), cname))
	case "array":
		switch t.Name {
		case "f64":
			c.vecs["VVec_f64"] = true
		case "u8":
			c.vecs["VVec_u8"] = true
		default:
			c.vecs["VVec_i64"] = true
		}
	case "option":
		c.add(g, t.Elem, structs, enums)
		cname := g.cType(t, Span{})
		c.addDef(cname, fmt.Sprintf("typedef struct { bool some; %s val; } %s;\n", g.cType(t.Elem, Span{}), cname))
	case "tuple":
		for _, e := range t.Params {
			c.add(g, e, structs, enums)
		}
		cname := g.cType(t, Span{})
		var b strings.Builder
		fmt.Fprintf(&b, "typedef struct { ")
		for i, e := range t.Params {
			fmt.Fprintf(&b, "%s f%d; ", g.cType(e, Span{}), i)
		}
		fmt.Fprintf(&b, "} %s;\n", cname)
		c.addDef(cname, b.String())
	case "result":
		c.add(g, t.Elem, structs, enums)
		c.add(g, t.Val, structs, enums)
		cname := g.cType(t, Span{})
		c.addDef(cname, fmt.Sprintf("typedef struct { bool ok; %s ok_val; %s err_val; } %s;\n", g.cType(t.Elem, Span{}), g.cType(t.Val, Span{}), cname))
	case "map":
		c.add(g, t.Key, structs, enums)
		c.add(g, t.Val, structs, enums)
		cname := g.cType(t, Span{})
		c.addDef(cname, fmt.Sprintf("typedef struct { %s* keys; %s* vals; uint8_t* states; int64_t len; int64_t cap; } %s;\n", g.cType(t.Key, Span{}), g.cType(t.Val, Span{}), cname))
	case "fn":
		c.add(g, t.Ret, structs, enums)
		for _, e := range t.Params {
			c.add(g, e, structs, enums)
		}
		cname := g.cType(t, Span{})
		plist := "void*"
		if len(t.Params) > 0 {
			parts := make([]string, len(t.Params))
			for i, e := range t.Params {
				parts[i] = g.cType(e, Span{})
			}
			plist = "void*, " + strings.Join(parts, ", ")
		}
		c.addDef(cname, fmt.Sprintf("typedef struct { %s (*fn)(%s); void* env; } %s;\n", g.cType(t.Ret, Span{}), plist, cname))
	case "struct":
		key := "S:" + t.Name
		if c.seen[key] {
			return
		}
		c.seen[key] = true
		info := structs[t.Name]
		if info == nil {
			return
		}
		// Forward declaration first: a recursive-through-pointer field
		// (e.g. list<Self>) names this type before its definition below.
		c.addDef("S_"+t.Name+"#fwd", "typedef struct S_"+t.Name+" S_"+t.Name+";\n")
		for _, fname := range info.FieldOrder {
			c.add(g, info.Fields[fname], structs, enums)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "typedef struct S_%s S_%s;\nstruct S_%s {\n", t.Name, t.Name, t.Name)
		for _, fname := range info.FieldOrder {
			fmt.Fprintf(&b, "    %s %s;\n", g.cType(info.Fields[fname], Span{}), cIdent(fname))
		}
		b.WriteString("};\n")
		c.addDef("S_"+t.Name, b.String())
	case "enum":
		key := "E:" + t.Name
		if c.seen[key] {
			return
		}
		c.seen[key] = true
		info := enums[t.Name]
		if info == nil {
			return
		}
		c.addDef("E_"+t.Name+"#fwd", "typedef struct E_"+t.Name+" E_"+t.Name+";\n")
		for _, vname := range info.VariantOrder {
			for _, e := range info.Variants[vname] {
				c.add(g, e, structs, enums)
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "typedef struct E_%s E_%s;\nstruct E_%s {\n    int tag;\n    union {\n", t.Name, t.Name, t.Name)
		for vi, vname := range info.VariantOrder {
			fts := info.Variants[vname]
			if len(fts) == 0 {
				continue
			}
			b.WriteString("        struct { ")
			for fi, ft := range fts {
				fmt.Fprintf(&b, "%s f%d; ", g.cType(ft, Span{}), fi)
			}
			fmt.Fprintf(&b, "} v%d;\n", vi)
		}
		b.WriteString("        int _pad;\n    } u;\n};\n")
		c.addDef("E_"+t.Name, b.String())
	}
}

func (c *cabiHeaderCollect) empty() bool {
	return !c.vstr && len(c.vecs) == 0 && len(c.order) == 0
}

// defs renders the collected definitions for a C-ABI header.
func (c *cabiHeaderCollect) defs(g *optCodegen) string {
	if c.empty() {
		return ""
	}
	var b strings.Builder
	if c.vstr {
		b.WriteString("typedef struct { const char* data; int64_t len; } VStr;\n")
	}
	vecElem := map[string]string{
		"VVec_i64":  "int64_t",
		"VVec_f64":  "double",
		"VVec_bool": "uint8_t",
		"VVec_u8":   "uint8_t",
		"VVec_str":  "VStr",
	}
	for _, name := range []string{"VVec_i64", "VVec_f64", "VVec_bool", "VVec_u8", "VVec_str"} {
		if c.vecs[name] {
			fmt.Fprintf(&b, "typedef struct { %s* data; int64_t len; int64_t cap; } %s;\n", vecElem[name], name)
		}
	}
	for _, name := range c.order {
		b.WriteString(c.bodies[name])
	}
	return b.String()
}

// TranspileOptC compiles a Vanta AST to standalone zero-GC C11 source.
func TranspileOptC(prog []Stmt, file string) (string, error) {
	cSrc, _, err := TranspileOptCEx(prog, file, optBuildOpts{})
	return cSrc, err
}

// TranspileOptCWithOpts compiles a Vanta AST to zero-GC C11, optionally emitting
// `#line` directives so Clang/LLVM generates DWARF debug info mapping back to Vanta source.
func TranspileOptCWithOpts(prog []Stmt, file string, debugInfo bool) (string, error) {
	cSrc, _, err := TranspileOptCEx(prog, file, optBuildOpts{Debug: debugInfo})
	return cSrc, err
}

// TranspileOptCEx compiles Vanta AST to C11 with optional DWARF debug info,
// C-ABI library export wrappers + header, or zero-libc freestanding mode.
func TranspileOptCEx(prog []Stmt, file string, opts optBuildOpts) (cSrc string, headerSrc string, err error) {
	defer func() {
		if r := recover(); r != nil {
			cSrc = ""
			headerSrc = ""
			if oe, ok := r.(optError); ok {
				err = oe
				return
			}
			// Never surface a Go stack trace for a program the checker accepted.
			err = optError{fmt.Sprintf("%s: internal compiler error in --opt: %v (please report this; `vanta build --native` may work as a fallback)", file, r)}
		}
	}()
	if flat, ferr := optFlattenImports(prog, file); ferr != nil {
		return "", "", optError{ferr.Error()}
	} else {
		prog = flat
	}
	if opts.Sandbox.Active() && !opts.Sandbox.AllowFFI {
		if name := sandboxExternName(prog); name != "" {
			return "", "", optError{fmt.Sprintf("%s: extern fn %q (rebuild with --allow-ffi to permit)", sandboxErrFFI, name)}
		}
	}
	errs, types, patTypes, _, chk := CheckAndCollect(prog, file)
	if len(errs) > 0 {
		return "", "", optError{strings.Join(errs, "\n")}
	}
	absSrc := file
	if a, aerr := filepath.Abs(file); aerr == nil {
		absSrc = a
	}
	g := &optCodegen{
		prog:          prog,
		types:         types,
		patTypes:      patTypes,
		chk:           chk,
		emittedOpts:   map[string]string{},
		emittedRes:    map[string]string{},
		emittedTuples: map[string]string{},
		emittedVecs:   map[string]string{},
		selfByRef:     map[string]bool{},
		emittedMaps:   map[string]string{},
		emittedFns:    map[string]string{},
		emittedThunks: map[string]string{},
		emittedGens:   map[string]string{},
		opts:          opts,
		structDrops:   chk.Drops,
		fnSigs:        map[string]*VType{},
		enumInfos:     chk.Enums,
		structInfos:   chk.Structs,
		genericFns:    map[string]*FnDecl{},
		monoDone:      map[string]bool{},
		topConsts:     map[string]bool{},
		debugInfo:     opts.Debug,
		srcFile:       absSrc,
	}
	g.pushScope()
	g.genInit()
	g.ffiInit(prog)

	// 1. Emit struct and enum type declarations
	for _, st := range g.covTypeDeclOrder(prog) {
		switch d := st.(type) {
		case *StructDecl:
			if len(d.Generics) > 0 {
				continue // monomorphized per instance (opt_generics.go)
			}
			info := g.structInfos[d.Name]
			for _, fname := range info.FieldOrder {
				// declare the field types first: a container type seen here
				// for the first time emits its own definition
				g.cType(info.Fields[fname], d.GetSpan())
			}
			g.covTypeComplete(d.Name)
			fmt.Fprintf(&g.typeDecls, "struct S_%s {\n", d.Name)
			for _, fname := range info.FieldOrder {
				ft := info.Fields[fname]
				fmt.Fprintf(&g.typeDecls, "    %s %s;\n", g.cType(ft, d.GetSpan()), cIdent(fname))
			}
			fmt.Fprintf(&g.typeDecls, "};\n")
			g.genFlushVecFns(d.Name)
			// print helper for struct (a no-op stub in freestanding mode:
			// there is no libc stdout, and print statements are elided)
			if g.opts.Freestanding {
				fmt.Fprintf(&g.fnDefs, "static inline void v_print_S_%s(S_%s s) { (void)s; }\n", d.Name, d.Name)
			} else {
				fmt.Fprintf(&g.fnDefs, "static inline void v_print_S_%s(S_%s s) {\n    fputs(\"%s(\", stdout);\n", d.Name, d.Name, d.Name)
				for i, fname := range info.FieldOrder {
					if i > 0 {
						fmt.Fprintf(&g.fnDefs, "    fputs(\", \", stdout);\n")
					}
					fmt.Fprintf(&g.fnDefs, "    fputs(\"%s: \", stdout);\n", fname)
					g.emitPrintValue(&g.fnDefs, "s."+cIdent(fname), info.Fields[fname], d.GetSpan(), true)
				}
				fmt.Fprintf(&g.fnDefs, "    putchar(')');\n}\n")
			}
		case *EnumDecl:
			if len(d.Generics) > 0 {
				continue // monomorphized per instance (opt_generics.go)
			}
			info := g.enumInfos[d.Name]
			for _, vname := range info.VariantOrder {
				for _, ft := range info.Variants[vname] {
					g.cType(ft, d.GetSpan())
				}
			}
			g.covTypeComplete(d.Name)
			fmt.Fprintf(&g.typeDecls, "struct E_%s {\n    int tag;\n    union {\n", d.Name)
			for vi, vname := range info.VariantOrder {
				fts := info.Variants[vname]
				if len(fts) == 0 {
					continue
				}
				fmt.Fprintf(&g.typeDecls, "        struct { ")
				for fi, ft := range fts {
					fmt.Fprintf(&g.typeDecls, "%s f%d; ", g.cType(ft, d.GetSpan()), fi)
				}
				fmt.Fprintf(&g.typeDecls, "} v%d;\n", vi)
			}
			fmt.Fprintf(&g.typeDecls, "        int _pad;\n    } u;\n};\n")
			g.genFlushVecFns(d.Name)
			// print & equality helpers for enum (print is a no-op stub
			// in freestanding mode, as for structs above)
			if g.opts.Freestanding {
				fmt.Fprintf(&g.fnDefs, "static inline void v_print_E_%s(E_%s e) { (void)e; }\n", d.Name, d.Name)
			} else {
				fmt.Fprintf(&g.fnDefs, "static inline void v_print_E_%s(E_%s e) {\n    switch (e.tag) {\n", d.Name, d.Name)
				for vi, vname := range info.VariantOrder {
					fts := info.Variants[vname]
					fmt.Fprintf(&g.fnDefs, "    case %d: fputs(\"%s.%s\", stdout);", vi, d.Name, vname)
					if len(fts) > 0 {
						fmt.Fprintf(&g.fnDefs, " putchar('(');")
						for fi, ft := range fts {
							if fi > 0 {
								fmt.Fprintf(&g.fnDefs, " fputs(\", \", stdout);")
							}
							g.emitPrintValue(&g.fnDefs, fmt.Sprintf("e.u.v%d.f%d", vi, fi), ft, d.GetSpan(), true)
						}
						fmt.Fprintf(&g.fnDefs, " putchar(')');")
					}
					fmt.Fprintf(&g.fnDefs, " break;\n")
				}
				fmt.Fprintf(&g.fnDefs, "    }\n}\n")
			}
			fmt.Fprintf(&g.fnDefs, "static inline bool v_eq_E_%s(E_%s a, E_%s b) {\n    if (a.tag != b.tag) return false;\n    switch (a.tag) {\n", d.Name, d.Name, d.Name)
			for vi, vname := range info.VariantOrder {
				fts := info.Variants[vname]
				fmt.Fprintf(&g.fnDefs, "    case %d: return ", vi)
				if len(fts) == 0 {
					fmt.Fprintf(&g.fnDefs, "true;\n")
				} else {
					parts := make([]string, len(fts))
					for fi, ft := range fts {
						parts[fi] = g.eqExpr(fmt.Sprintf("a.u.v%d.f%d", vi, fi), fmt.Sprintf("b.u.v%d.f%d", vi, fi), ft, d.GetSpan())
					}
					fmt.Fprintf(&g.fnDefs, "%s;\n", strings.Join(parts, " && "))
				}
			}
			fmt.Fprintf(&g.fnDefs, "    default: return true;\n    }\n}\n")
		}
	}

	// 2. Pre-register imports, functions, and impl methods
	for _, st := range prog {
		switch d := st.(type) {
		case *ImportStmt:
			alias := d.Alias
			if alias == "" {
				base := filepath.Base(d.Path)
				alias = strings.TrimSuffix(base, filepath.Ext(base))
			}
			switch d.Path {
			case "math", "simd", "raw", "arena", "time", "os", "io", "array", "random":
				g.defineVar(alias, &optVar{cName: alias, isMod: d.Path})
			default:
				if g.sysUseModule(d) {
					g.defineVar(alias, &optVar{cName: alias, isMod: d.Path})
				} else if !g.optDataImport(alias, d.Path, d.GetSpan()) {
					g.fail(d.GetSpan(), "module %q is not yet supported in --opt (use --native)", d.Path)
				}
			}
		case *LetStmt:
			if d.Const && d.Value != nil {
				var vt *VType
				if d.Type != nil {
					vt = chk.ResolveType(d.Type)
				} else {
					vt = g.typeOf(d.Value)
				}
				if vt.Kind == "int" || vt.Kind == "float" || vt.Kind == "bool" {
					g.cur = &g.globals
					valC := g.convertC(g.genExpr(d.Value), g.typeOf(d.Value), vt, d.GetSpan())
					fmt.Fprintf(&g.globals, "static const %s %s = %s;\n", g.cType(vt, d.GetSpan()), cIdent(d.Name), valC)
					g.defineVar(d.Name, &optVar{cName: cIdent(d.Name), typ: vt})
					g.topConsts[d.Name] = true
				}
			}
		case *FnDecl:
			if len(d.Generics) > 0 {
				g.genericFns[d.Name] = d
				continue
			}
			if g.covPolyDecl(d, prog) {
				continue
			}
			sig := chk.FnSigOfDecl(d, "")
			// Infer unannotated parameter types from call sites if available
			for i, p := range d.Params {
				if p.Type == nil && sig.Params[i].Kind == "any" {
					if inf := g.inferParamFromCalls(d.Name, i); inf != nil {
						sig.Params[i] = inf
					} else if inf := g.inferParamFromValueUses(d.Name, i); inf != nil {
						sig.Params[i] = inf
					}
				}
			}
			if d.RetType == nil || (sig.Ret != nil && sig.Ret.Kind == "any" && ContainsYield(d.Body)) {
				sig.Ret = g.genInferRet(d.Body)
			}
			g.fnSigs[d.Name] = sig
			g.defineVar(d.Name, &optVar{cName: "fn_" + d.Name, typ: sig, isDirectFn: true})
			retC := g.cType(sig.Ret, d.GetSpan())
			var ps []string
			for i, p := range d.Params {
				ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
			}
			if len(ps) == 0 {
				ps = []string{"void"}
			}
			fmt.Fprintf(&g.fnDecls, "static %s fn_%s(%s);\n", retC, d.Name, strings.Join(ps, ", "))
		case *ImplDecl:
			if g.genSkipImpl(d) {
				continue
			}
			for _, m := range d.Methods {
				if len(m.Generics) > 0 {
					continue
				}
				sig := chk.FnSigOfDecl(m, d.TypeName)
				if m.RetType == nil {
					sig.Ret = g.genInferRet(m.Body)
				}
				var selfT *VType
				if _, isE := g.enumInfos[d.TypeName]; isE {
					selfT = &VType{Kind: "enum", Name: d.TypeName}
				} else {
					selfT = &VType{Kind: "struct", Name: d.TypeName}
				}
				sig.Params[0] = selfT
				pfx := "S_"
				if selfT.Kind == "enum" {
					pfx = "E_"
				} else if m.Name != "drop" && chk.ParamMutated(m, 0) {
					// a method that modifies self receives it by pointer, so the
					// receiver sees the change (as on every other backend)
					sig.Params[0] = refOf(selfT, true)
					g.selfByRef[d.TypeName+"."+m.Name] = true
				}
				if g.covPolyMethodDecl(d.TypeName, m, sig, prog) {
					continue
				}
				retC := g.cType(sig.Ret, m.GetSpan())
				var ps []string
				for i, p := range m.Params {
					ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
				}
				fmt.Fprintf(&g.fnDecls, "static %s %s%s_%s(%s);\n", retC, pfx, d.TypeName, m.Name, strings.Join(ps, ", "))
			}
		}
	}

	g.covHoistGlobals(prog)

	// 3. Emit function and method bodies
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			if len(d.Generics) > 0 || g.covIsPoly(d) {
				continue // monomorphized on demand at call sites
			}
			if isCExtern(d) {
				g.emitExternWrapper(d)
				continue
			}
			g.curRequires, g.curEnsures, g.curFnName = d.Requires, d.Ensures, d.Name
			if d.Memo {
				g.emitMemoFnDef("fn_"+d.Name, d.Params, g.fnSigs[d.Name], d.Body, d.GetSpan(), d.MemoLimit, d.MemoPolicy)
			} else {
				g.emitFnDef("fn_"+d.Name, d.Params, g.fnSigs[d.Name], d.Body, d.GetSpan(), false)
			}
			g.curRequires, g.curEnsures, g.curFnName = nil, nil, ""
		case *ImplDecl:
			if g.genSkipImpl(d) {
				continue
			}
			isEnum := g.enumInfos[d.TypeName] != nil
			pfx := "S_"
			var selfT *VType = &VType{Kind: "struct", Name: d.TypeName}
			if isEnum {
				pfx = "E_"
				selfT = &VType{Kind: "enum", Name: d.TypeName}
			}
			for _, m := range d.Methods {
				if len(m.Generics) > 0 || g.covIsPolyMethod(d.TypeName, m) {
					continue
				}
				sig := chk.FnSigOfDecl(m, d.TypeName)
				if m.RetType == nil {
					sig.Ret = g.genInferRet(m.Body)
				}
				sig.Params[0] = selfT
				if g.selfByRef[d.TypeName+"."+m.Name] {
					sig.Params[0] = refOf(selfT, true)
				}
				g.curRequires, g.curEnsures, g.curFnName = m.Requires, m.Ensures, d.TypeName+"."+m.Name
				g.emitFnDef(pfx+d.TypeName+"_"+m.Name, m.Params, sig, m.Body, m.GetSpan(), m.Name == "drop")
				g.curRequires, g.curEnsures, g.curFnName = nil, nil, ""
			}
		}
	}

	// 4. Emit main()
	var mainBody strings.Builder
	g.cur = &mainBody
	g.retType = tVoid
	g.pushScope()
	var mainStmts []Stmt
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl, *StructDecl, *EnumDecl, *ImplDecl, *ImportStmt, *InterfaceDecl, *LinkDirectiveStmt:
			continue
		case *LetStmt:
			if g.topConsts[d.Name] {
				continue
			}
			mainStmts = append(mainStmts, st)
		default:
			mainStmts = append(mainStmts, st)
		}
	}
	savedBox := g.boxLocals
	_, mainMut := optCollectCaptureInfo(nil, mainStmts)
	_, g.boxLocals = optFreeVarsAndBoxes(nil, mainStmts, mainMut)
	mainHasDefer := optBodyHasDefer(mainStmts)
	savedFrames, savedLoops := g.tryFrames, g.loopTryBase
	g.tryFrames, g.loopTryBase = nil, nil
	if mainHasDefer {
		if opts.Freestanding {
			g.fail(Span{}, "defer is not supported in --freestanding mode")
		}
		g.emit("    VDeferNode* __vdef_top = NULL; V_KEEP(&__vdef_top);")
		g.emit("    VTry __vdef_try; __vdef_try.prev = vrt_try_top; __vdef_try.call_depth = vrt_call_depth; vrt_try_top = &__vdef_try;")
		g.emit("    if (setjmp(__vdef_try.jb) != 0) { VStr __dm = v_exc_msg; const char* __dk = vrt_exc_kind; vrt_defer_run(&__vdef_top); vrt_raise_keep(__dm, __dk); }")
		g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: "__vdef_try", runDefer: true})
	}
	for _, st := range mainStmts {
		g.genStmt(st)
	}
	if mainHasDefer {
		g.emitTryUnwind(0)
	}
	g.tryFrames, g.loopTryBase = savedFrames, savedLoops
	g.boxLocals = savedBox
	g.popScope()
	g.genFinish()

	var out strings.Builder
	if opts.Freestanding {
		out.WriteString(optFreestandingHeader)
	} else {
		if g.usesFibers {
			out.WriteString(optFiberPrologue)
		}
		out.WriteString(g.covHeader())
		if g.usesUnicodeCase {
			out.WriteString(emitUnicodeCaseRuntime())
		}
		if g.usesFibers {
			out.WriteString(optFiberRuntime)
		}
		out.WriteString(g.covRuntime(mainBody.String()))
		out.WriteString(g.bigIntRuntime())
		out.WriteString(g.optDataRuntime())
		out.WriteString(g.optThrowJSONRuntime())
		out.WriteString(g.sysRuntimeC())
	}
	out.WriteString("\n// ---- User types ----\n")
	out.WriteString(g.typeDecls.String())
	out.WriteString("\n// ---- Forward declarations ----\n")
	out.WriteString(g.fnDecls.String())
	out.WriteString("\n// ---- Globals ----\n")
	out.WriteString(g.globals.String())
	out.WriteString("\n// ---- Function definitions ----\n")
	out.WriteString(g.fnDefs.String())
	out.WriteString(g.copyDefs.String())
	if !opts.Freestanding {
		out.WriteString("\n// ---- Parallel loop workers ----\n")
		out.WriteString(g.parDefs.String())
		out.WriteString(g.covTrailer())
	}

	var hdr strings.Builder
	if opts.Lib || opts.Freestanding {
		guard := "VANTA_EXPORTED_H"
		fmt.Fprintf(&hdr, "#ifndef %s\n#define %s\n#include <stdint.h>\n#include <stdbool.h>\n#ifdef __cplusplus\nextern \"C\" {\n#endif\n\n", guard, guard)
		out.WriteString("\n// ---- C-ABI Exported Symbols ----\n")
		var hdrProtos strings.Builder
		var hdrCollect cabiHeaderCollect
		for _, st := range prog {
			fn, ok := st.(*FnDecl)
			if !ok || fn.Extern {
				continue
			}
			sig := g.fnSigs[fn.Name]
			if opts.ExportSigs != nil {
				names := make([]string, len(fn.Params))
				for i, p := range fn.Params {
					names[i] = p.Name
				}
				rec := pyExportSig{
					Name:       fn.Name,
					ParamNames: names,
					Generic:    len(fn.Generics) > 0,
				}
				if sig != nil {
					rec.Params = append([]*VType(nil), sig.Params...)
					rec.Ret = sig.Ret
					if !rec.Generic {
						rec.CRet = g.cType(sig.Ret, fn.GetSpan())
						for i, cp := range sig.Params {
							rec.CParams = append(rec.CParams, g.cType(cp, fn.Params[i].Pos))
						}
						g.recordPyCType(sig.Ret, map[string]bool{})
						for _, cp := range sig.Params {
							g.recordPyCType(cp, map[string]bool{})
						}
					}
				}
				*opts.ExportSigs = append(*opts.ExportSigs, rec)
			}
			if len(fn.Generics) > 0 || sig == nil {
				continue
			}
			// A polymorphic/inferred function may exist only as
			// fn_<name>__pN variants with no plain fn_<name> definition;
			// exporting it would emit a wrapper calling a missing symbol.
			if !strings.Contains(g.fnDefs.String(), "fn_"+fn.Name+"(") {
				continue
			}
			// Freestanding exports stay scalar-only (zero-libc); the
			// hosted --lib boundary also carries string/list/array/struct.
			supported := func(t *VType) bool {
				if opts.Freestanding {
					return isCABIType(t)
				}
				return cabiSupportedType(t, g.structInfos, g.enumInfos, map[string]bool{}, map[string]bool{})
			}
			if !supported(sig.Ret) {
				continue
			}
			allOk := true
			for _, p := range sig.Params {
				if !supported(p) {
					allOk = false
					break
				}
			}
			if !allOk {
				continue
			}
			if !opts.Freestanding {
				hdrCollect.add(g, sig.Ret, g.structInfos, g.enumInfos)
				for _, p := range sig.Params {
					hdrCollect.add(g, p, g.structInfos, g.enumInfos)
				}
			}
			retC := g.cType(sig.Ret, fn.GetSpan())
			var ps, as []string
			for i, p := range fn.Params {
				ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
				as = append(as, cIdent(p.Name))
			}
			plist := "void"
			if len(ps) > 0 {
				plist = strings.Join(ps, ", ")
			}
			proto := fmt.Sprintf("%s vanta_%s(%s)", retC, fn.Name, plist)
			fmt.Fprintf(&hdrProtos, "%s;\n", proto)
			if sig.Ret.Kind == "void" {
				fmt.Fprintf(&out, "%s { fn_%s(%s); }\n", proto, fn.Name, strings.Join(as, ", "))
			} else {
				fmt.Fprintf(&out, "%s { return fn_%s(%s); }\n", proto, fn.Name, strings.Join(as, ", "))
			}
		}
		if opts.Lib && !opts.Freestanding {
			// Hosted libraries run the program's top-level statements
			// exactly once, when the host calls vanta_init (the Python
			// extension does so at import). Without this, top-level
			// `let mut` initializers and statements were silently dropped.
			hdrProtos.WriteString("// Call once before any other export to run top-level statements.\nvoid vanta_init(void);\n")
			out.WriteString("\n// ---- Library initialization (top-level statements, run once) ----\n")
			out.WriteString("void vanta_init(void) {\n    static int vanta_init_done = 0;\n    if (vanta_init_done) return;\n    vanta_init_done = 1;\n")
			out.WriteString(mainBody.String())
			out.WriteString("}\n")
		}
		if defs := hdrCollect.defs(g); defs != "" {
			hdr.WriteString("// Value types carried across the C-ABI boundary (borrowed views;\n// see docs/python-interop.md for the ownership rules).\n")
			hdr.WriteString(defs)
			hdr.WriteString("\n")
		}
		hdr.WriteString(hdrProtos.String())
		hdr.WriteString("\n#ifdef __cplusplus\n}\n#endif\n#endif\n")
	} else if g.usesFibers {
		out.WriteString(optFiberMain(mainBody.String(), sandboxRlimitsC(opts.Sandbox)))
	} else {
		// Run the program body on a thread with a deep stack so plain
		// recursion depth matches the interpreter/VM (whose frames are
		// heap-allocated); fall back to running inline if the thread
		// cannot be created.
		out.WriteString(sandboxRlimitsC(opts.Sandbox))
		out.WriteString("\nstatic void vrt_main_body(void) {\n")
		out.WriteString(mainBody.String())
		out.WriteString("}\n")
		out.WriteString("static void* vrt_main_thread(void* __u) { (void)__u; vrt_deep_ok = 1; vrt_main_body(); return NULL; }\n")
		out.WriteString("int main(int argc, char** argv) {\n    vrt_argc = argc; vrt_argv = argv;\n")
		if opts.Sandbox.Active() {
			out.WriteString("    vrt_sandbox_rlimits();\n")
		}
		out.WriteString("    pthread_attr_t __a; pthread_t __th;\n")
		out.WriteString("    if (pthread_attr_init(&__a) == 0) {\n")
		out.WriteString("        pthread_attr_setstacksize(&__a, 512u * 1024u * 1024u);\n")
		out.WriteString("        int __ok = pthread_create(&__th, &__a, vrt_main_thread, NULL) == 0;\n")
		out.WriteString("        pthread_attr_destroy(&__a);\n")
		out.WriteString("        if (__ok) { pthread_join(__th, NULL); return 0; }\n")
		out.WriteString("    }\n")
		out.WriteString("    vrt_deep_ok = 1;\n    vrt_main_body();\n    return 0;\n}\n")
	}
	bceFlushReport(chk.Verify, "--opt")
	return out.String(), hdr.String(), nil
}

func (g *optCodegen) inferParamFromCalls(fnName string, idx int) *VType {
	if t := g.sysParamType(fnName, idx); t != nil {
		return t
	}
	var found *VType
	var walkE func(Expr)
	var walkS func([]Stmt)
	walkE = func(e Expr) {
		if e == nil || found != nil {
			return
		}
		switch ex := e.(type) {
		case *CallExpr:
			if ve, ok := ex.Fn.(*VarExpr); ok && ve.Name == fnName && idx < len(ex.Args) {
				if at := g.types[ex.Args[idx]]; at != nil && at.Kind != "any" {
					found = at
					return
				}
			}
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *RecvExpr:
			walkE(ex.Ch)
		case *SpawnExpr:
			walkS(ex.Body)
		case *FieldExpr:
			walkE(ex.Obj)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			if found != nil {
				return
			}
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *FnDecl:
				walkS(d.Body)
			}
		}
	}
	walkS(g.prog)
	return found
}

// inferParamFromValueUses infers parameter idx of fnName when fnName is
// passed as a value to a call q(...) and q's body calls its corresponding
// parameter with an argument derived from one of q's other parameters (or
// a literal): apply(inc, 1) with apply's body `f(x)` gives inc's n the
// type of the x argument at this call site. Only checker types at the
// call sites are used (ground truth, available before any emission).
func (g *optCodegen) inferParamFromValueUses(fnName string, idx int) *VType {
	// fnName must be a single top-level declaration.
	decls := map[string]*FnDecl{}
	count := 0
	for _, st := range g.prog {
		if fd, ok := st.(*FnDecl); ok {
			if fd.Name == fnName {
				count++
			}
			if _, dup := decls[fd.Name]; !dup {
				decls[fd.Name] = fd
			}
		}
	}
	if count != 1 {
		return nil
	}
	var found *VType
	var walkE func(Expr)
	var walkS func([]Stmt)
	walkE = func(e Expr) {
		if e == nil || found != nil {
			return
		}
		switch ex := e.(type) {
		case *CallExpr:
			if ve, ok := ex.Fn.(*VarExpr); ok {
				if q := decls[ve.Name]; q != nil {
					for ai, a := range ex.Args {
						av, isVar := a.(*VarExpr)
						if !isVar || av.Name != fnName || ai >= len(q.Params) {
							continue
						}
						pname := q.Params[ai].Name
						optWalkExprs(q.Body, func(be Expr) {
							if found != nil {
								return
							}
							bce, isCall := be.(*CallExpr)
							if !isCall || idx >= len(bce.Args) {
								return
							}
							bve, isVar2 := bce.Fn.(*VarExpr)
							if !isVar2 || bve.Name != pname {
								return
							}
							ba := bce.Args[idx]
							if bv, isVar3 := ba.(*VarExpr); isVar3 {
								for pj, prm := range q.Params {
									if prm.Name == bv.Name && pj < len(ex.Args) {
										if at := g.types[ex.Args[pj]]; at != nil && at.Kind != "any" && at.Kind != "typevar" {
											found = at
										}
										return
									}
								}
								return
							}
							if at := g.types[ba]; at != nil && at.Kind != "any" && at.Kind != "typevar" {
								found = at
							}
						})
						if found != nil {
							return
						}
					}
				}
			}
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *RecvExpr:
			walkE(ex.Ch)
		case *SpawnExpr:
			walkS(ex.Body)
		case *FieldExpr:
			walkE(ex.Obj)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *FnExpr:
			walkS(ex.Body)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, arm := range ex.Arms {
				walkE(arm.Guard)
				walkE(arm.Body)
			}
		}
	}
	walkS = func(stmts []Stmt) {
		for _, st := range stmts {
			if found != nil {
				return
			}
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *FnDecl:
				walkS(d.Body)
			case *UnsafeStmt:
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(g.prog)
	return found
}

func optBodyHasDefer(stmts []Stmt) bool {
	found := false
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil || found {
			return
		}
		switch ex := e.(type) {
		case *FnExpr:
			return
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *UnaryExpr:
			walkE(ex.Expr)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, arm := range ex.Arms {
				walkE(arm.Guard)
				walkE(arm.Body)
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			if found {
				return
			}
			switch d := st.(type) {
			case *DeferStmt:
				found = true
				return
			case *FnDecl:
				continue
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *YieldStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
	return found
}

// optCollectCaptureInfo returns every variable name mutated inside stmts
// (descending through nested closures so closures mutating an outer variable
// force that variable into a heap box).
func optCollectCaptureInfo(params []Param, stmts []Stmt) (map[string]bool, map[string]bool) {
	mutated := map[string]bool{}
	var walkS func([]Stmt)
	var walkE func(Expr)
	noteRoot := func(e Expr) {
		if n := optPlaceRoot(e); n != "" {
			mutated[n] = true
		}
	}
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *FnExpr:
			walkS(ex.Body)
		case *SpawnExpr:
			walkS(ex.Body)
		case *RecvExpr:
			walkE(ex.Ch)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *UnaryExpr:
			if ex.Op == "&" || ex.Op == "&mut" {
				noteRoot(ex.Expr)
			}
			walkE(ex.Expr)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *AssignExpr:
			noteRoot(ex.Target)
			walkE(ex.Target)
			walkE(ex.Value)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *CallExpr:
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				switch fe.Name {
				case "push", "append", "pop", "set", "delete", "remove", "sort", "reverse", "next", "close":
					noteRoot(fe.Obj)
				default:
					if ve, isV := fe.Obj.(*VarExpr); isV {
						_ = ve
						// Conservative for arbitrary user struct/mod methods on receivers.
						noteRoot(fe.Obj)
					} else {
						noteRoot(fe.Obj)
					}
				}
			}
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, arm := range ex.Arms {
				walkE(arm.Guard)
				walkE(arm.Body)
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *FnDecl:
				walkS(d.Body)
			case *DeferStmt:
				walkE(d.Expr)
			case *YieldStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
	_ = params
	return nil, mutated
}

// optFreeVarsAndBoxes computes free variable names referenced in (params, body)
// and the subset of locally declared names captured by nested functions/lambdas
// that are mutated anywhere (which therefore must be heap-boxed).
func optFreeVarsAndBoxes(params []Param, body []Stmt, mutated map[string]bool) (free map[string]bool, boxes map[string]bool) {
	free = map[string]bool{}
	boxes = map[string]bool{}
	innerCap := map[string]bool{}
	scopes := []map[string]bool{{}}
	for _, p := range params {
		scopes[0][p.Name] = true
	}
	isBound := func(name string) bool {
		for i := len(scopes) - 1; i >= 0; i-- {
			if scopes[i][name] {
				return true
			}
		}
		return false
	}
	bind := func(name string) {
		if name != "" && name != "_" {
			scopes[len(scopes)-1][name] = true
		}
	}
	var bindPat func(p Pattern)
	bindPat = func(p Pattern) {
		if p == nil {
			return
		}
		switch pp := p.(type) {
		case *PatVar:
			bind(pp.Name)
		case *PatSome:
			bindPat(pp.Inner)
		case *PatOk:
			bindPat(pp.Inner)
		case *PatErr:
			bindPat(pp.Inner)
		case *PatTuple:
			for _, el := range pp.Elems {
				bindPat(el)
			}
		case *PatList:
			for _, el := range pp.Elems {
				bindPat(el)
			}
		case *PatEnum:
			for _, a := range pp.Args {
				bindPat(a)
			}
		case *PatStruct:
			for _, f := range pp.Fields {
				if f.Pat != nil {
					bindPat(f.Pat)
				} else {
					bind(f.Name)
				}
			}
		}
	}
	var walkS func([]Stmt)
	var walkE func(Expr)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *VarExpr:
			if !isBound(ex.Name) {
				free[ex.Name] = true
			}
		case *FnExpr:
			subFree, _ := optFreeVarsAndBoxes(ex.Params, ex.Body, mutated)
			for k := range subFree {
				innerCap[k] = true
				if !isBound(k) {
					free[k] = true
				}
			}
		case *SpawnExpr:
			subFree, _ := optFreeVarsAndBoxes(nil, ex.Body, mutated)
			for k := range subFree {
				innerCap[k] = true
				if !isBound(k) {
					free[k] = true
				}
			}
		case *RecvExpr:
			walkE(ex.Ch)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *UnaryExpr:
			walkE(ex.Expr)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *IfExpr:
			walkE(ex.Cond)
			scopes = append(scopes, map[string]bool{})
			walkS(ex.Then)
			scopes = scopes[:len(scopes)-1]
			if ex.Else != nil {
				scopes = append(scopes, map[string]bool{})
				walkS(ex.Else)
				scopes = scopes[:len(scopes)-1]
			}
		case *BlockExpr:
			scopes = append(scopes, map[string]bool{})
			walkS(ex.Stmts)
			scopes = scopes[:len(scopes)-1]
		case *MatchExpr:
			walkE(ex.Scr)
			for _, arm := range ex.Arms {
				scopes = append(scopes, map[string]bool{})
				for _, pat := range arm.Patterns {
					bindPat(pat)
				}
				walkE(arm.Guard)
				walkE(arm.Body)
				scopes = scopes[:len(scopes)-1]
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
				bind(d.Name)
			case *LetTupleStmt:
				walkE(d.Value)
				for _, n := range d.Names {
					bind(n)
				}
			case *ReturnStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				scopes = append(scopes, map[string]bool{})
				walkS(d.Body)
				scopes = scopes[:len(scopes)-1]
			case *ForStmt:
				walkE(d.Iter)
				scopes = append(scopes, map[string]bool{})
				bind(d.Var)
				walkS(d.Body)
				scopes = scopes[:len(scopes)-1]
			case *BlockStmt:
				scopes = append(scopes, map[string]bool{})
				walkS(d.Stmts)
				scopes = scopes[:len(scopes)-1]
			case *UnsafeStmt:
				scopes = append(scopes, map[string]bool{})
				walkS(d.Body)
				scopes = scopes[:len(scopes)-1]
			case *FnDecl:
				bind(d.Name)
				subFree, _ := optFreeVarsAndBoxes(d.Params, d.Body, mutated)
				for k := range subFree {
					innerCap[k] = true
					if k == d.Name {
						boxes[d.Name] = true
					} else if !isBound(k) {
						free[k] = true
					}
				}
			case *DeferStmt:
				walkE(d.Expr)
			case *YieldStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *TryStmt:
				scopes = append(scopes, map[string]bool{})
				walkS(d.Body)
				scopes = scopes[:len(scopes)-1]
				if d.HasCatchClause() {
					scopes = append(scopes, map[string]bool{})
					bind(d.CatchVar)
					walkS(d.CatchBody)
					scopes = scopes[:len(scopes)-1]
				}
				if d.HasFinallyClause() {
					scopes = append(scopes, map[string]bool{})
					walkS(d.Finally)
					scopes = scopes[:len(scopes)-1]
				}
			}
		}
	}
	walkS(body)
	for k := range innerCap {
		if mutated[k] {
			boxes[k] = true
		}
	}
	return free, boxes
}

func (g *optCodegen) optMapIndexExpr(e Expr) (*IndexExpr, *VType) {
	ie, ok := e.(*IndexExpr)
	if !ok {
		return nil, nil
	}
	mt := g.optMapOf(ie.Obj)
	if mt == nil {
		return nil, nil
	}
	return ie, mt
}

func (g *optCodegen) fnThunk(v *optVar, span Span) string {
	fnC := g.cType(v.typ, span)
	if tn, ok := g.emittedThunks[v.cName]; ok {
		return fmt.Sprintf("(%s){%s, NULL}", fnC, tn)
	}
	tn := v.cName + "__thunk"
	g.emittedThunks[v.cName] = tn
	retT := v.typ.Ret
	if retT == nil || retT.Kind == "any" {
		retT = tVoid
	}
	retC := g.cType(retT, span)
	ps := []string{"void* __env"}
	var as []string
	for i, pt := range v.typ.Params {
		an := fmt.Sprintf("__a%d", i)
		ps = append(ps, g.cType(pt, span)+" "+an)
		as = append(as, an)
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", retC, tn, strings.Join(ps, ", "))
	callExpr := fmt.Sprintf("%s(%s)", v.cName, strings.Join(as, ", "))
	if retT.Kind == "void" {
		fmt.Fprintf(&g.fnDefs, "static %s %s(%s) {\n    (void)__env;\n    %s;\n}\n\n", retC, tn, strings.Join(ps, ", "), callExpr)
	} else {
		fmt.Fprintf(&g.fnDefs, "static %s %s(%s) {\n    (void)__env;\n    return %s;\n}\n\n", retC, tn, strings.Join(ps, ", "), callExpr)
	}
	return fmt.Sprintf("(%s){%s, NULL}", fnC, tn)
}

// genBuiltinFnValue materializes a conversion builtin (str/int/float)
// used as a function value where a concrete fn type is expected,
// emitting an adapter thunk with the wanted signature.
func (g *optCodegen) genBuiltinFnValue(name string, want *VType, span Span) (string, bool) {
	if len(want.Params) != 1 {
		return "", false
	}
	pt := want.Params[0]
	var body string
	switch name {
	case "str":
		switch pt.Kind {
		case "int":
			body = "v_i64_str(__a0)"
		case "float":
			body = "v_f64_str(__a0)"
		case "bool":
			body = "v_bool_str(__a0)"
		case "string":
			body = "__a0"
		case "bigint":
			body = "vb_to_str(__a0)"
		case "decimal":
			body = "vd_to_str(__a0)"
		default:
			return "", false
		}
	case "bigint", "decimal":
		dec := name == "decimal"
		switch pt.Kind {
		case "int":
			if dec {
				body = "vd_from_i64(__a0)"
			} else {
				body = "vb_from_i64(__a0)"
			}
		case "float":
			if dec {
				body = "vd_from_f64(__a0)"
			} else {
				body = "vb_from_f64(__a0)"
			}
		case "string":
			if dec {
				body = "vd_from_str(__a0)"
			} else {
				body = "vb_from_str(__a0)"
			}
		case "bigint":
			if dec {
				body = "vd_from_bigint(__a0)"
			} else {
				body = "vb_clone(__a0)"
			}
		case "decimal":
			if dec {
				body = "vd_clone(__a0)"
			} else {
				body = "vb_bad_bigint(__a0, \"decimal\")"
			}
		case "bool":
			if dec {
				body = "vd_bad_decimal(__a0, \"bool\")"
			} else {
				body = "vb_from_i64((int64_t)(__a0))"
			}
		default:
			return "", false
		}
	case "abs":
		switch pt.Kind {
		case "bigint":
			body = "vb_abs(__a0)"
		case "decimal":
			body = "vd_abs(__a0)"
		case "int":
			body = "vrt_iabs(__a0)"
		case "float":
			body = "fabs(__a0)"
		default:
			return "", false
		}
	case "int":
		switch pt.Kind {
		case "float":
			body = "vrt_f2i(__a0)"
		case "string":
			if g.opts.Freestanding {
				return "", false
			}
			body = "vrt_s2i(__a0)"
		case "int":
			body = "__a0"
		case "bool":
			body = "((int64_t)(__a0))"
		case "bigint":
			body = "vb_to_i64(__a0)"
		case "decimal":
			body = "vd_to_i64(__a0)"
		default:
			return "", false
		}
	case "float":
		switch pt.Kind {
		case "string":
			if g.opts.Freestanding {
				return "", false
			}
			body = "vrt_s2f(__a0)"
		case "int":
			body = "((double)(__a0))"
		case "float":
			body = "__a0"
		case "bool":
			body = "((__a0) ? 1.0 : 0.0)"
		case "bigint":
			body = "vf_bad_float(\"bigint\")"
		case "decimal":
			body = "vf_bad_float(\"decimal\")"
		default:
			return "", false
		}
	default:
		return "", false
	}
	fnC := g.cType(want, span)
	retC := g.cType(want.Ret, span)
	key := "builtin:" + name + ":" + fnC
	if tn, ok := g.emittedThunks[key]; ok {
		return fmt.Sprintf("(%s){%s, NULL}", fnC, tn), true
	}
	tn := "__builtin_" + name + "_" + fnC
	g.emittedThunks[key] = tn
	ps := []string{"void* __env", g.cType(pt, span) + " __a0"}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", retC, tn, strings.Join(ps, ", "))
	fmt.Fprintf(&g.fnDefs, "static %s %s(%s) {\n    (void)__env;\n    return %s;\n}\n\n", retC, tn, strings.Join(ps, ", "), body)
	return fmt.Sprintf("(%s){%s, NULL}", fnC, tn), true
}

func emitUnicodeCaseRuntime() string {
	var b strings.Builder
	b.WriteString(`
// ---- UTF-8 Unicode Case Mapping (mirrors Go unicode.CaseRanges) ----
typedef struct { uint32_t lo, hi; int32_t d0, d1; } VCaseRange;
static const VCaseRange v_case_ranges[] = {
`)
	for _, cr := range unicode.CaseRanges {
		if cr.Hi < 0x80 {
			continue
		}
		fmt.Fprintf(&b, "    {0x%xU, 0x%xU, %d, %d},\n", cr.Lo, cr.Hi, int32(cr.Delta[unicode.UpperCase]), int32(cr.Delta[unicode.LowerCase]))
	}
	b.WriteString(`};
static inline uint32_t vrt_utf8_dec(const char* s, int64_t n, int64_t* i) {
    unsigned char c = (unsigned char)s[*i];
    if (c < 0x80) { (*i)++; return c; }
    if ((c & 0xE0) == 0xC0 && *i + 1 < n && ((unsigned char)s[*i+1] & 0xC0) == 0x80) {
        uint32_t cp = ((uint32_t)(c & 0x1F) << 6) | ((uint32_t)s[*i+1] & 0x3F);
        if (cp >= 0x80) { (*i) += 2; return cp; }
    }
    if ((c & 0xF0) == 0xE0 && *i + 2 < n && ((unsigned char)s[*i+1] & 0xC0) == 0x80 && ((unsigned char)s[*i+2] & 0xC0) == 0x80) {
        uint32_t cp = ((uint32_t)(c & 0x0F) << 12) | (((uint32_t)s[*i+1] & 0x3F) << 6) | ((uint32_t)s[*i+2] & 0x3F);
        if (cp >= 0x800) { (*i) += 3; return cp; }
    }
    if ((c & 0xF8) == 0xF0 && *i + 3 < n && ((unsigned char)s[*i+1] & 0xC0) == 0x80 && ((unsigned char)s[*i+2] & 0xC0) == 0x80 && ((unsigned char)s[*i+3] & 0xC0) == 0x80) {
        uint32_t cp = ((uint32_t)(c & 0x07) << 18) | (((uint32_t)s[*i+1] & 0x3F) << 12) | (((uint32_t)s[*i+2] & 0x3F) << 6) | ((uint32_t)s[*i+3] & 0x3F);
        if (cp >= 0x10000 && cp <= 0x10FFFF) { (*i) += 4; return cp; }
    }
    (*i)++;
    return 0xFFFD;
}
static inline int vrt_utf8_enc(uint32_t cp, char* out) {
    if (cp < 0x80) { out[0] = (char)cp; return 1; }
    if (cp < 0x800) { out[0] = (char)(0xC0 | (cp >> 6)); out[1] = (char)(0x80 | (cp & 0x3F)); return 2; }
    if (cp < 0x10000) { out[0] = (char)(0xE0 | (cp >> 12)); out[1] = (char)(0x80 | ((cp >> 6) & 0x3F)); out[2] = (char)(0x80 | (cp & 0x3F)); return 3; }
    out[0] = (char)(0xF0 | (cp >> 18)); out[1] = (char)(0x80 | ((cp >> 12) & 0x3F)); out[2] = (char)(0x80 | ((cp >> 6) & 0x3F)); out[3] = (char)(0x80 | (cp & 0x3F)); return 4;
}
static uint32_t vrt_case_rune(uint32_t cp, int which) {
    if (cp < 0x80) {
        if (which == 0) return (cp >= 'a' && cp <= 'z') ? (cp - 32) : cp;
        return (cp >= 'A' && cp <= 'Z') ? (cp + 32) : cp;
    }
    int lo = 0, hi = (int)(sizeof(v_case_ranges) / sizeof(v_case_ranges[0])) - 1;
    while (lo <= hi) {
        int mid = lo + (hi - lo) / 2;
        const VCaseRange r = v_case_ranges[mid];
        if (cp < r.lo) hi = mid - 1;
        else if (cp > r.hi) lo = mid + 1;
        else {
            int32_t delta = which == 0 ? r.d0 : r.d1;
            if (delta > 0x10FFFF) return r.lo + (((cp - r.lo) & ~1U) | (uint32_t)(which & 1));
            return (uint32_t)((int32_t)cp + delta);
        }
    }
    return cp;
}
static VStr v_str_case(VStr s, int which) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)s.len * 3 + 4);
    int64_t i = 0, out = 0;
    while (i < s.len) {
        unsigned char c = (unsigned char)s.data[i];
        if (c < 0x80) {
            i++;
            p[out++] = (char)vrt_case_rune(c, which);
            continue;
        }
        uint32_t cp = vrt_utf8_dec(s.data, s.len, &i);
        out += vrt_utf8_enc(vrt_case_rune(cp, which), p + out);
    }
    p[out] = '\0';
    return v_str_lit(p, out);
}
static inline VStr v_str_upper(VStr s) { return v_str_case(s, 0); }
static inline VStr v_str_lower(VStr s) { return v_str_case(s, 1); }
`)
	return b.String()
}

func (g *optCodegen) inferRetType(body []Stmt) *VType {
	if t := g.sysRetType(body); t != nil {
		return t
	}
	if ContainsYield(body) {
		var elem *VType
		var walkY func([]Stmt)
		var walkYE func(Expr)
		walkYE = func(e Expr) {
			if e == nil {
				return
			}
			switch ex := e.(type) {
			case *FnExpr:
				return
			case *IfExpr:
				walkY(ex.Then)
				walkY(ex.Else)
			case *BlockExpr:
				walkY(ex.Stmts)
			case *MatchExpr:
				for _, arm := range ex.Arms {
					walkYE(arm.Body)
				}
			}
		}
		walkY = func(stmts []Stmt) {
			for _, st := range stmts {
				switch d := st.(type) {
				case *FnDecl:
					continue
				case *YieldStmt:
					yt := g.typeOf(d.Value)
					if yt != nil && yt.Kind != "any" {
						if elem == nil {
							elem = yt
						} else {
							elem = unify(elem, yt)
						}
					}
				case *ExprStmt:
					walkYE(d.Expr)
				case *WhileStmt:
					walkY(d.Body)
				case *ForStmt:
					walkY(d.Body)
				case *BlockStmt:
					walkY(d.Stmts)
				case *UnsafeStmt:
					walkY(d.Body)
				case *TryStmt:
					walkY(d.Body)
					walkY(d.CatchBody)
					walkY(d.Finally)
				}
			}
		}
		walkY(body)
		if elem == nil {
			elem = tAny
		}
		return &VType{Kind: "generator", Elem: elem}
	}
	var walk func([]Stmt) *VType
	walk = func(stmts []Stmt) *VType {
		for _, st := range stmts {
			switch d := st.(type) {
			case *ReturnStmt:
				if d.Value != nil {
					return g.typeOf(d.Value)
				}
				return tVoid
			case *ExprStmt:
				if ie, ok := d.Expr.(*IfExpr); ok {
					if r := walk(ie.Then); r != nil {
						return r
					}
					if r := walk(ie.Else); r != nil {
						return r
					}
				}
				if me, ok := d.Expr.(*MatchExpr); ok {
					for _, arm := range me.Arms {
						if be, ok := arm.Body.(*BlockExpr); ok {
							if r := walk(be.Stmts); r != nil {
								return r
							}
						}
					}
				}
				if be, ok := d.Expr.(*BlockExpr); ok {
					if r := walk(be.Stmts); r != nil {
						return r
					}
				}
			case *WhileStmt:
				if r := walk(d.Body); r != nil {
					return r
				}
			case *ForStmt:
				if r := walk(d.Body); r != nil {
					return r
				}
			case *BlockStmt:
				if r := walk(d.Stmts); r != nil {
					return r
				}
			case *UnsafeStmt:
				if r := walk(d.Body); r != nil {
					return r
				}
			case *TryStmt:
				if r := walk(d.Body); r != nil {
					return r
				}
				if r := walk(d.CatchBody); r != nil {
					return r
				}
				if r := walk(d.Finally); r != nil {
					return r
				}
			}
		}
		return nil
	}
	if r := walk(body); r != nil {
		return r
	}
	if len(body) > 0 {
		if es, ok := body[len(body)-1].(*ExprStmt); ok {
			if _, isAssign := es.Expr.(*AssignExpr); isAssign {
				// a trailing assignment statement returns nothing
				return tVoid
			}
			// a trailing statement with no value (`if c { f() }`, `x += 1`) is
			// typed any by the checker: the function returns nothing
			if t := g.typeOf(es.Expr); t == nil || t.Kind != "any" {
				return t
			}
		}
	}
	return tVoid
}

func (g *optCodegen) tryEmitSelfTailCall(expr Expr, span Span) bool {
	if g.tcoFnName == "" {
		return false
	}
	// User try frames (with finally blocks) block TCO; the per-function
	// drop-handler frame does not: it stays installed across the goto,
	// and the scope drops below are emitted explicitly.
	for _, f := range g.tryFrames {
		if f.frameVar != "__vdrop_try" {
			return false
		}
	}
	ce, ok := expr.(*CallExpr)
	if !ok {
		return false
	}
	ve, ok := ce.Fn.(*VarExpr)
	if !ok || ve.Name != g.tcoFnName || len(ce.Args) != len(g.tcoParams) {
		return false
	}
	for _, an := range ce.ArgNames {
		if an != "" {
			return false
		}
	}
	v := g.lookupVar(ve.Name)
	if v == nil || !v.isDirectFn || v.cName != g.tcoCName {
		return false
	}
	tmps := make([]string, len(ce.Args))
	for i, arg := range ce.Args {
		val := g.genExprAs(arg, g.tcoParamTypes[i], arg.GetSpan())
		g.markMoved(arg)
		t := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(g.tcoParamTypes[i], arg.GetSpan()), t, val))
		tmps[i] = t
	}
	for i := len(g.dropScopes) - 1; i >= g.tcoParamScope; i-- {
		g.emitScopeDropPops(g.dropScopes[i])
		g.emitScopeDrops(g.dropScopes[i])
	}
	for i := range ce.Args {
		g.emit(fmt.Sprintf("    %s = %s;", cIdent(g.tcoParams[i].Name), tmps[i]))
	}
	g.tcoUsed = true
	g.emit("    goto __v_tco;")
	return true
}

func (g *optCodegen) emitFnDef(cName string, params []Param, sig *VType, body []Stmt, span Span, isDrop bool) {
	g.emitFnDefWithCaps(cName, params, sig, body, span, isDrop, "", nil, "", false)
}

type optCapture struct {
	name    string
	typ     *VType
	fieldC  string // e.g. "T*" (boxed) or "T"
	boxed   bool
	valExpr string
}

func (g *optCodegen) optBodyCanCall(body []Stmt) bool {
	if optBodyHasDefer(body) || len(g.structDrops) > 0 {
		return true
	}
	found := false
	optWalkExprs(body, func(e Expr) {
		if found {
			return
		}
		ce, ok := e.(*CallExpr)
		if !ok {
			return
		}
		if ve, ok2 := ce.Fn.(*VarExpr); ok2 {
			switch ve.Name {
			case "int", "float", "bool", "str", "len", "abs", "min", "max", "copy", "wrapping_add", "wrapping_sub", "wrapping_mul":
				return
			}
		}
		if fe, ok2 := ce.Fn.(*FieldExpr); ok2 {
			if ot := g.typeOf(fe.Obj); ot != nil && ot.Kind == "module" && (ot.Name == "math" || ot.Name == "array" || ot.Name == "simd") {
				return
			}
		}
		found = true
	})
	return found
}

// optFnHasDrops reports whether the function binds any value of a struct
// type with a drop method (parameter, let, loop variable or pattern
// variable), so emitFnDefWithCaps installs the throw-time drop stack.
// Misses fail safe: defineVar only pushes nodes when this returns true.
func (g *optCodegen) optFnHasDrops(params []Param, sig *VType, body []Stmt, isDrop bool) bool {
	if isDrop || g.opts.Freestanding {
		return false
	}
	isDropT := func(t *VType) bool {
		t = g.genLower(t)
		return t != nil && ((t.Kind == "struct" && g.structDrops[t.Name]) || (t.Kind == "iface" && g.ifaceAnyDrop(t.Name)))
	}
	for i, p := range params {
		if i >= len(sig.Params) {
			break
		}
		if i == 0 && p.Name == "self" && strings.Contains(g.curFnName, ".") {
			continue // method receivers are not auto-dropped
		}
		if isDropT(sig.Params[i]) {
			return true
		}
	}
	found := false
	// Read checker-recorded types directly: g.typeOf has side effects
	// (generic-call inference can fail the whole compile when called
	// speculatively before this function's scopes exist).
	rawType := func(e Expr) *VType {
		if e == nil {
			return nil
		}
		return g.types[e]
	}
	var walkStmts func([]Stmt)
	walkStmts = func(stmts []Stmt) {
		for _, st := range stmts {
			if found {
				return
			}
			switch d := st.(type) {
			case *FnDecl:
				// nested function: its own emitFnDefWithCaps decides
			case *LetStmt:
				var t *VType
				if d.Type != nil {
					t = g.chk.ResolveType(d.Type)
				} else if d.Value != nil {
					t = rawType(d.Value)
				}
				if isDropT(t) {
					found = true
					return
				}
			case *LetTupleStmt:
				if d.Value != nil {
					if tt := rawType(d.Value); tt != nil {
						for _, et := range tt.Params {
							if isDropT(et) {
								found = true
								return
							}
						}
					}
				}
			case *ForStmt:
				if it := rawType(d.Iter); it != nil {
					var et *VType
					switch it.Kind {
					case "list", "array", "fixedarray":
						et = it.Elem
					case "map":
						et = it.Key
					}
					if isDropT(et) {
						found = true
						return
					}
				}
				walkStmts(d.Body)
			case *WhileStmt:
				walkStmts(d.Body)
			case *BlockStmt:
				walkStmts(d.Stmts)
			case *UnsafeStmt:
				walkStmts(d.Body)
			case *TryStmt:
				walkStmts(d.Body)
				walkStmts(d.CatchBody)
				walkStmts(d.Finally)
			}
		}
	}
	walkStmts(body)
	if found {
		return true
	}
	optWalkExprs(body, func(e Expr) {
		if found {
			return
		}
		me, ok := e.(*MatchExpr)
		if !ok {
			return
		}
		for _, arm := range me.Arms {
			for _, pat := range arm.Patterns {
				if pv, ok := pat.(*PatVar); ok {
					if pt, ok2 := g.patTypes[pv]; ok2 && isDropT(pt) {
						found = true
						return
					}
				}
			}
		}
	})
	return found
}

func (g *optCodegen) emitFnDefWithCaps(cName string, params []Param, sig *VType, body []Stmt, span Span, isDrop bool, envStruct string, caps []optCapture, firstArg string, resetScope bool) {
	var b strings.Builder
	savedCur := g.cur
	savedRet := g.retType
	savedFrames, savedLoops := g.tryFrames, g.loopTryBase
	savedBox := g.boxLocals
	savedScopes, savedDrops := g.scopes, g.dropScopes
	savedInGen, savedGenName := g.inGenerator, g.genStructName
	savedGuarded := g.inGuardedFn
	savedTcoFn, savedTcoC := g.tcoFnName, g.tcoCName
	savedTcoParams, savedTcoTypes := g.tcoParams, g.tcoParamTypes
	savedTcoScope, savedTcoUsed := g.tcoParamScope, g.tcoUsed
	savedHasDrops := g.fnHasDrops
	g.fnHasDrops = false
	g.tryFrames, g.loopTryBase = nil, nil
	g.inGuardedFn = false
	g.tcoFnName, g.tcoCName = "", ""
	g.tcoParams, g.tcoParamTypes = nil, nil
	g.tcoParamScope, g.tcoUsed = 0, false
	defer func() {
		g.cur = savedCur
		g.retType = savedRet
		g.tryFrames, g.loopTryBase = savedFrames, savedLoops
		g.boxLocals = savedBox
		g.scopes, g.dropScopes = savedScopes, savedDrops
		g.inGenerator, g.genStructName = savedInGen, savedGenName
		g.inGuardedFn = savedGuarded
		g.tcoFnName, g.tcoCName = savedTcoFn, savedTcoC
		g.tcoParams, g.tcoParamTypes = savedTcoParams, savedTcoTypes
		g.tcoParamScope, g.tcoUsed = savedTcoScope, savedTcoUsed
		g.fnHasDrops = savedHasDrops
	}()

	_, mut := optCollectCaptureInfo(params, body)
	_, g.boxLocals = optFreeVarsAndBoxes(params, body, mut)

	if resetScope {
		g.scopes = []map[string]*optVar{g.scopes[0]}
		g.dropScopes = [][]string{nil}
	}

	isGen := sig.Ret != nil && sig.Ret.Kind == "generator"
	if sig.Ret != nil && sig.Ret.Kind == "any" && ContainsYield(body) {
		// Declared `-> any` generator: infer the generator type.
		sig2 := *sig
		sig = &sig2
		sig.Ret = g.genInferRet(body)
		isGen = sig.Ret != nil && sig.Ret.Kind == "generator"
	}
	retC := g.cType(sig.Ret, span)
	if isGen {
		if g.opts.Freestanding {
			g.fail(span, "generators are not supported in --freestanding mode")
		}
		genBase := strings.TrimSuffix(retC, "*")
		g.inGenerator = true
		g.genStructName = genBase

		g.cur = &b
		g.retType = tVoid
		g.pushScope()
		if envStruct != "" {
			g.emit(fmt.Sprintf("    %s* __env = (%s*)__args_env; (void)__env;", envStruct, envStruct))
			for _, cap := range caps {
				g.scopes[len(g.scopes)-1][cap.name] = &optVar{
					cName: fmt.Sprintf("(__env->%s)", cIdent(cap.name)),
					typ:   cap.typ,
					boxed: cap.boxed,
				}
			}
		}
		for i, p := range params {
			pt := sig.Params[i]
			pc := g.cType(pt, p.Pos)
			cn := cIdent(p.Name)
			if g.boxLocals[p.Name] {
				if g.opts.Freestanding {
					g.fail(p.Pos, "boxed closure captures are not supported in --freestanding mode")
				}
				boxN := g.temp() + "_" + p.Name
				g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s)); *%s = __args->%s;", pc, boxN, pc, pc, boxN, cn))
				g.defineVar(p.Name, &optVar{cName: boxN, typ: pt, boxed: true, paramRoot: true})
			} else {
				g.emit(fmt.Sprintf("    %s %s = __args->%s; (void)%s;", pc, cn, cn, cn))
				g.defineVar(p.Name, &optVar{cName: cn, typ: pt, paramRoot: true})
			}
		}
		var bodyB strings.Builder
		g.cur = &bodyB
		hasDefer := optBodyHasDefer(body)
		if hasDefer {
			g.emit("        VDeferNode* __vdef_top = NULL; V_KEEP(&__vdef_top);")
			g.emit("        VTry __vdef_try; __vdef_try.prev = vrt_try_top; __vdef_try.call_depth = vrt_call_depth; vrt_try_top = &__vdef_try;")
			g.emit("        if (setjmp(__vdef_try.jb) != 0) { VStr __dm = v_exc_msg; const char* __dk = vrt_exc_kind; vrt_defer_run(&__vdef_top); vrt_raise_keep(__dm, __dk); }")
			g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: "__vdef_try", runDefer: true})
		}
		for _, req := range g.curRequires {
			msg := fmt.Sprintf("contract violation in %s: requires failed: %s", g.curFnName, contractExprText(req))
			g.emit(fmt.Sprintf("        if (__builtin_expect(!(%s), 0)) { %svrt_contract_fail(%s, %dLL); }", g.genCond(req), g.covPosSet(req.GetSpan()), cQuote(msg), len(msg)))
		}
		for _, st := range body {
			g.genStmt(st)
		}
		if hasDefer {
			g.emitTryUnwind(0)
		}
		g.popScope()
		g.cur = &b

		// Build worker & launcher
		argsStruct := ""
		if len(params) > 0 || envStruct != "" {
			argsStruct = cName + "__GArgs"
			var fs []string
			for i, p := range params {
				fs = append(fs, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name)+";")
			}
			if envStruct != "" {
				fs = append(fs, "void* __env;")
			}
			fmt.Fprintf(&g.typeDecls, "typedef struct { %s } %s;\n", strings.Join(fs, " "), argsStruct)
		}
		workerName := cName + "__worker"
		var wSrc strings.Builder
		fmt.Fprintf(&wSrc, "static void* %s(void* __raw) {\n    %s* __gen = (%s*)__raw;\n", workerName, genBase, genBase)
		if argsStruct != "" {
			fmt.Fprintf(&wSrc, "    %s* __args = (%s*)__gen->args;\n", argsStruct, argsStruct)
			if envStruct != "" {
				wSrc.WriteString("    void* __args_env = __args->__env;\n")
			}
		}
		wSrc.WriteString(b.String())
		if argsStruct != "" {
			wSrc.WriteString("    free(__args); __gen->args = NULL;\n")
		}
		fmt.Fprintf(&wSrc, "    VTry __gtry; __gtry.prev = vrt_try_top; __gtry.call_depth = vrt_call_depth; vrt_try_top = &__gtry;\n")
		fmt.Fprintf(&wSrc, "    if (setjmp(__gtry.jb) == 0) {\n")
		fmt.Fprintf(&wSrc, "        if (!%s_await(__gen)) { goto __gen_exit; }\n", genBase)
		wSrc.WriteString(bodyB.String())
		fmt.Fprintf(&wSrc, "    __gen_exit:\n        vrt_try_top = __gtry.prev;\n")
		fmt.Fprintf(&wSrc, "    } else {\n")
		fmt.Fprintf(&wSrc, "        pthread_mutex_lock(&__gen->mu);\n")
		fmt.Fprintf(&wSrc, "        __gen->has_err = true; __gen->err_msg = v_exc_msg; __gen->err_kind = vrt_exc_kind;\n")
		fmt.Fprintf(&wSrc, "        pthread_mutex_unlock(&__gen->mu);\n    }\n")
		fmt.Fprintf(&wSrc, "    pthread_mutex_lock(&__gen->mu);\n    __gen->state = 3;\n    pthread_cond_broadcast(&__gen->cv);\n    pthread_mutex_unlock(&__gen->mu);\n    return NULL;\n}\n\n")
		g.fnDefs.WriteString(wSrc.String())

		var ps []string
		if firstArg != "" {
			ps = append(ps, firstArg)
		}
		for i, p := range params {
			ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
		}
		if len(ps) == 0 {
			ps = []string{"void"}
		}
		var lSrc strings.Builder
		fmt.Fprintf(&lSrc, "static %s %s(%s) {\n", retC, cName, strings.Join(ps, ", "))
		if envStruct == "" && firstArg != "" {
			lSrc.WriteString("    (void)__raw;\n")
		}
		fmt.Fprintf(&lSrc, "    %s* __gen = (%s*)calloc(1, sizeof(%s));\n", genBase, genBase, genBase)
		fmt.Fprintf(&lSrc, "    if (!__gen) vrt_die(\"out of memory\");\n")
		fmt.Fprintf(&lSrc, "    pthread_mutex_init(&__gen->mu, NULL); pthread_cond_init(&__gen->cv, NULL);\n")
		if argsStruct != "" {
			fmt.Fprintf(&lSrc, "    %s* __args = (%s*)malloc(sizeof(%s));\n", argsStruct, argsStruct, argsStruct)
			for _, p := range params {
				cn := cIdent(p.Name)
				fmt.Fprintf(&lSrc, "    __args->%s = %s;\n", cn, cn)
			}
			if envStruct != "" {
				lSrc.WriteString("    __args->__env = __raw;\n")
			}
			lSrc.WriteString("    __gen->args = __args;\n")
		}
		lSrc.WriteString("    pthread_attr_t __gattr; pthread_attr_init(&__gattr); pthread_attr_setstacksize(&__gattr, 4u * 1024u * 1024u);\n")
		fmt.Fprintf(&lSrc, "    pthread_create(&__gen->th, &__gattr, %s, __gen);\n", workerName)
		lSrc.WriteString("    pthread_attr_destroy(&__gattr);\n")
		lSrc.WriteString("    return __gen;\n}\n\n")
		g.fnDefs.WriteString(lSrc.String())
		return
	}

	g.cur = &b
	g.retType = sig.Ret
	// Throw-time drop stack (see optFnHasDrops): declared before the
	// parameter definitions so their drop nodes can push onto it. The
	// handler frame itself is installed with the defer setup below.
	g.fnHasDrops = g.optFnHasDrops(params, sig, body, isDrop)
	if g.fnHasDrops {
		g.emit("    VDeferNode* __vdrop_top = NULL; V_KEEP(&__vdrop_top);")
	}
	var ps []string
	if firstArg != "" {
		ps = append(ps, firstArg)
	}
	g.pushScope()
	if envStruct != "" {
		g.emit(fmt.Sprintf("    %s* __env = (%s*)__raw; (void)__env;", envStruct, envStruct))
		for _, cap := range caps {
			g.scopes[len(g.scopes)-1][cap.name] = &optVar{
				cName: fmt.Sprintf("(__env->%s)", cIdent(cap.name)),
				typ:   cap.typ,
				boxed: cap.boxed,
			}
		}
	}
	for i, p := range params {
		pt := sig.Params[i]
		pc := g.cType(pt, p.Pos)
		cn := cIdent(p.Name)
		ps = append(ps, pc+" "+cn)
		if g.boxLocals[p.Name] && !(isDrop && i == 0) {
			if g.opts.Freestanding {
				g.fail(p.Pos, "boxed closure captures are not supported in --freestanding mode")
			}
			boxN := g.temp() + "_" + p.Name
			g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s;", pc, boxN, pc, pc, boxN, cn))
			g.defineVar(p.Name, &optVar{cName: boxN, typ: pt, boxed: true, paramRoot: true})
		} else {
			v := &optVar{cName: cn, typ: pt, paramRoot: true}
			if i == 0 && (isDrop || (p.Name == "self" && strings.Contains(g.curFnName, "."))) {
				// do not auto-drop self inside drop(), nor in any other method:
				// a method call does not move the receiver, its owner drops it
				g.scopes[len(g.scopes)-1][p.Name] = v
			} else {
				g.defineVar(p.Name, v)
			}
		}
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	if envStruct == "" && firstArg != "" {
		g.emit("    (void)__raw;")
	}
	if g.optBodyCanCall(body) {
		g.inGuardedFn = true
		if g.opts.Freestanding {
			g.emit("    if (__builtin_expect(++vrt_call_depth > VRT_DEPTH_LIMIT, 0)) { vrt_call_depth--; vrt_rt_error(\"stack overflow (call depth exceeded)\"); }")
		} else {
			// Report the call-site span (vrt_call_pos, set by the caller's
			// covCallPosWrap) like the interpreter, not the last inner
			// operator span argument evaluation left in vrt_pos. Clear it
			// on entry so no stale span survives into this frame.
			g.emit("    if (__builtin_expect(++vrt_call_depth > VRT_DEPTH_LIMIT, 0)) { vrt_call_depth--; if (vrt_call_pos) vrt_pos = vrt_call_pos; vrt_call_pos = NULL; vrt_rt_error(\"stack overflow (call depth exceeded)\"); }")
			g.emit("    vrt_call_pos = NULL;")
		}
	}
	hasDefer := optBodyHasDefer(body)
	if hasDefer {
		if g.opts.Freestanding {
			g.fail(span, "defer is not supported in --freestanding mode")
		}
		g.emit("    VDeferNode* __vdef_top = NULL; V_KEEP(&__vdef_top);")
		g.emit("    VTry __vdef_try; __vdef_try.prev = vrt_try_top; __vdef_try.call_depth = vrt_call_depth; vrt_try_top = &__vdef_try;")
		g.emit("    if (setjmp(__vdef_try.jb) != 0) { VStr __dm = v_exc_msg; const char* __dk = vrt_exc_kind; vrt_defer_run(&__vdef_top); vrt_raise_keep(__dm, __dk); }")
		g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: "__vdef_try", runDefer: true})
	}
	if g.fnHasDrops {
		// Inner to the defer frame: on a throw, drops run first (scope
		// unwinding), then defers, matching the interpreter's order.
		g.emit("    VTry __vdrop_try; __vdrop_try.prev = vrt_try_top; __vdrop_try.call_depth = vrt_call_depth; vrt_try_top = &__vdrop_try;")
		g.emit("    if (setjmp(__vdrop_try.jb) != 0) { VStr __dm = v_exc_msg; const char* __dk = vrt_exc_kind; vrt_defer_run(&__vdrop_top); vrt_raise_keep(__dm, __dk); }")
		g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: "__vdrop_try"})
	}
	if !resetScope && envStruct == "" && firstArg == "" && !isDrop && !hasDefer && len(g.curEnsures) == 0 && !g.inGenerator && g.curFnName != "" && sig.Ret != nil && sig.Ret.Kind != "void" && len(g.dropScopes[len(g.dropScopes)-1]) == 0 {
		anyBoxed := false
		for _, p := range params {
			if g.boxLocals[p.Name] {
				anyBoxed = true
				break
			}
		}
		if !anyBoxed {
			if v := g.lookupVar(g.curFnName); v != nil && v.isDirectFn && v.cName == cName {
				g.tcoFnName = g.curFnName
				g.tcoCName = cName
				g.tcoParams = params
				g.tcoParamTypes = sig.Params
				g.tcoParamScope = len(g.dropScopes) - 1
				g.tcoUsed = false
			}
		}
	}
	var bodyBuf strings.Builder
	g.cur = &bodyBuf
	for _, req := range g.curRequires {
		msg := fmt.Sprintf("contract violation in %s: requires failed: %s", g.curFnName, contractExprText(req))
		g.emit(fmt.Sprintf("    if (__builtin_expect(!(%s), 0)) { %svrt_contract_fail(%s, %dLL); }", g.genCond(req), g.covPosSet(req.GetSpan()), cQuote(msg), len(msg)))
	}
	endedWithReturn := false
	for idx, st := range body {
		// Implicit return of final expression statement in non-void functions
		if idx == len(body)-1 && sig.Ret != nil && sig.Ret.Kind != "void" {
			if es, ok := st.(*ExprStmt); ok {
				if g.tryEmitSelfTailCall(es.Expr, es.GetSpan()) {
					endedWithReturn = true
					continue
				}
				val := g.genExprAs(es.Expr, sig.Ret, es.GetSpan())
				g.markMoved(es.Expr)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", retC, tmp, val))
				g.emitOptEnsures(tmp, sig.Ret)
				g.emitTryUnwind(0)
				g.emitAllScopeDrops()
				if g.inGuardedFn {
					g.emit("    vrt_call_depth--;")
				}
				g.emit(fmt.Sprintf("    return %s;", tmp))
				endedWithReturn = true
				continue
			}
		}
		if idx == len(body)-1 {
			if _, isRet := st.(*ReturnStmt); isRet {
				endedWithReturn = true
			}
		}
		g.genStmt(st)
	}
	g.cur = &b
	if g.tcoUsed {
		g.emit("__v_tco:;")
	}
	b.WriteString(bodyBuf.String())
	if hasDefer && !endedWithReturn {
		g.emitTryUnwind(0)
	}
	g.popScope()
	if g.inGuardedFn && !endedWithReturn {
		g.emit("    vrt_call_depth--;")
	}
	fmt.Fprintf(&g.fnDefs, "static %s %s(%s) {\n%s}\n\n", retC, cName, strings.Join(ps, ", "), b.String())
}

func (g *optCodegen) collectCaptures(params []Param, body []Stmt, extraExclude string, span Span) (envStruct string, caps []optCapture, setupCode string) {
	free, _ := optFreeVarsAndBoxes(params, body, map[string]bool{})
	if len(free) == 0 {
		return "", nil, ""
	}
	var names []string
	for k := range free {
		if k == extraExclude {
			continue
		}
		// Only capture variables from local enclosing scopes (g.scopes[1:]),
		// never top-level builtins/functions/modules/constants in g.scopes[0].
		var found *optVar
		inLocal := false
		for i := len(g.scopes) - 1; i >= 1; i-- {
			if v, ok := g.scopes[i][k]; ok {
				found = v
				inLocal = true
				break
			}
		}
		if !inLocal || found == nil || found.isMod != "" || found.isDirectFn {
			continue
		}
		names = append(names, k)
	}
	if len(names) == 0 {
		return "", nil, ""
	}
	sort.Strings(names)
	if g.opts.Freestanding {
		g.fail(span, "capturing closures are not supported in --freestanding mode")
	}
	g.envSeq++
	envStruct = fmt.Sprintf("VEnv_%d", g.envSeq)
	var fields []string
	for _, k := range names {
		var v *optVar
		for i := len(g.scopes) - 1; i >= 1; i-- {
			if lv, ok := g.scopes[i][k]; ok {
				v = lv
				break
			}
		}
		ct := g.cType(v.typ, span)
		fieldC := ct
		if v.boxed {
			fieldC = ct + "*"
		}
		fields = append(fields, fmt.Sprintf("%s %s;", fieldC, cIdent(k)))
		caps = append(caps, optCapture{name: k, typ: v.typ, fieldC: fieldC, boxed: v.boxed, valExpr: v.cName})
	}
	fmt.Fprintf(&g.typeDecls, "typedef struct { %s } %s;\n", strings.Join(fields, " "), envStruct)
	envTmp := g.temp()
	g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s));", envStruct, envTmp, envStruct, envStruct))
	for _, cap := range caps {
		g.emit(fmt.Sprintf("    %s->%s = %s;", envTmp, cIdent(cap.name), cap.valExpr))
	}
	return envStruct, caps, envTmp
}

// lamSigOf computes a lambda signature without emitting it (for curried
// lambdas whose result type is another lambda).
func (g *optCodegen) lamSigOf(ex *FnExpr) *VType {
	ft := g.typeOf(ex)
	var params []*VType
	for i, prm := range ex.Params {
		var pt *VType
		if prm.Type != nil {
			pt = g.genResolveType(prm.Type)
		} else if ft != nil && ft.Kind == "fn" && i < len(ft.Params) {
			pt = ft.Params[i]
		}
		if pt == nil || pt.Kind == "any" || pt.Kind == "typevar" {
			pt = tInt
		}
		params = append(params, pt)
	}
	var retT *VType
	if ex.RetType != nil {
		retT = g.genResolveType(ex.RetType)
	} else {
		savedScopes := g.scopes
		g.scopes = append(append([]map[string]*optVar{}, savedScopes...), map[string]*optVar{})
		for i, prm := range ex.Params {
			g.scopes[len(g.scopes)-1][prm.Name] = &optVar{cName: cIdent(prm.Name), typ: params[i]}
		}
		retT = g.inferRetType(ex.Body)
		if (retT == nil || retT.Kind == "any" || (retT.Kind == "fn" && fnSigHasAny(retT))) && len(ex.Body) == 1 {
			var innerE Expr
			switch st := ex.Body[0].(type) {
			case *ExprStmt:
				innerE = st.Expr
			case *ReturnStmt:
				innerE = st.Value
			}
			if inner, ok := innerE.(*FnExpr); ok {
				retT = g.lamSigOf(inner)
			}
		}
		g.scopes = savedScopes
	}
	if (retT == nil || retT.Kind == "any" || (retT.Kind == "fn" && fnSigHasAny(retT))) && len(ex.Body) == 1 {
		if es, ok := ex.Body[0].(*ExprStmt); ok {
			if inner, ok := es.Expr.(*FnExpr); ok {
				retT = g.lamSigOf(inner)
			}
		}
	}
	if retT == nil || retT.Kind == "any" {
		retT = tVoid
	}
	return fnType(params, retT)
}

func (g *optCodegen) genLambda(ex *FnExpr, span Span) string {
	g.lamSeq++
	cName := fmt.Sprintf("v_lam_%d", g.lamSeq)
	ft := g.typeOf(ex)
	var params []*VType
	for i, prm := range ex.Params {
		var pt *VType
		fromOverride := false
		if prm.Type != nil {
			pt = g.genResolveType(prm.Type)
		} else if g.lamSigOverride != nil && i < len(g.lamSigOverride.Params) {
			pt = g.lamSigOverride.Params[i]
			fromOverride = true
		} else if g.gen != nil {
			if w := g.gen.want[ex]; w != nil && w.Kind == "fn" && i < len(w.Params) {
				pt = w.Params[i]
				fromOverride = true
			}
		}
		if pt == nil && ft != nil && ft.Kind == "fn" && i < len(ft.Params) {
			pt = ft.Params[i]
		}
		if pt != nil && pt.Kind == "any" && fromOverride && !g.opts.Freestanding {
			pt = tJSON
		}
		if pt == nil || pt.Kind == "any" {
			pt = tInt
		}
		params = append(params, pt)
	}
	var retT *VType
	if ex.RetType != nil {
		retT = g.genResolveType(ex.RetType)
	} else if g.lamSigOverride != nil && g.lamSigOverride.Ret != nil {
		retT = g.lamSigOverride.Ret
	} else if g.gen != nil {
		if w := g.gen.want[ex]; w != nil && w.Kind == "fn" && w.Ret != nil && w.Ret.Kind != "any" {
			retT = w.Ret
		} else if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
			retT = ft.Ret
		} else {
			retT = g.inferRetType(ex.Body)
		}
	} else if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
		retT = ft.Ret
	} else {
		retT = g.inferRetType(ex.Body)
	}
	if (retT == nil || retT.Kind == "any" || (retT.Kind == "fn" && fnSigHasAny(retT))) && len(ex.Body) == 1 {
		var innerE Expr
		switch st := ex.Body[0].(type) {
		case *ExprStmt:
			innerE = st.Expr
		case *ReturnStmt:
			innerE = st.Value
		}
		if inner, ok := innerE.(*FnExpr); ok {
			retT = g.lamSigOf(inner)
		}
	}
	if retT == nil || retT.Kind == "any" {
		retT = tVoid
	}
	sig := fnType(params, retT)
	fnC := g.cType(sig, span)
	envStruct, caps, envTmp := g.collectCaptures(ex.Params, ex.Body, "", span)
	if envTmp == "" {
		envTmp = "NULL"
	}
	ps := []string{"void* __raw"}
	for i, p := range ex.Params {
		ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", g.cType(sig.Ret, span), cName, strings.Join(ps, ", "))
	savedReq, savedEns, savedName := g.curRequires, g.curEnsures, g.curFnName
	g.curRequires, g.curEnsures, g.curFnName = nil, nil, cName
	g.emitFnDefWithCaps(cName, ex.Params, sig, ex.Body, span, false, envStruct, caps, "void* __raw", true)
	g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedName
	return fmt.Sprintf("(%s){%s, %s}", fnC, cName, envTmp)
}

func (g *optCodegen) emitMemoFnDef(cName string, params []Param, sig *VType, body []Stmt, span Span, limit int, policy string) {
	if policy == "arena" && limit <= 0 {
		limit = 4096
	}
	implName := cName + "__impl"
	g.emitFnDef(implName, params, sig, body, span, false)
	retC := g.cType(sig.Ret, span)
	var ps, args, entryFields, cmpParts, hashParts, storeParts, rehashParts []string
	for i, p := range params {
		pt := sig.Params[i]
		pc := g.cType(pt, p.Pos)
		cn := cIdent(p.Name)
		ps = append(ps, pc+" "+cn)
		args = append(args, cn)
		entryFields = append(entryFields, fmt.Sprintf("%s k%d;", pc, i))
		cmpParts = append(cmpParts, g.eqExpr(fmt.Sprintf("e->k%d", i), cn, pt, span))
		storeParts = append(storeParts, fmt.Sprintf("e->k%d = %s;", i, cn))
		switch pt.Kind {
		case "int":
			hashParts = append(hashParts, fmt.Sprintf("h ^= (uint64_t)(%s) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);", cn))
			rehashParts = append(rehashParts, fmt.Sprintf("h ^= (uint64_t)(src->k%d) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);", i))
		case "bool":
			hashParts = append(hashParts, fmt.Sprintf("h ^= (uint64_t)(%s ? 1 : 0) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);", cn))
			rehashParts = append(rehashParts, fmt.Sprintf("h ^= (uint64_t)(src->k%d ? 1 : 0) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);", i))
		case "float":
			hashParts = append(hashParts, fmt.Sprintf("{ uint64_t _b = 0; memcpy(&_b, &%s, 8); h ^= _b + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2); }", cn))
			rehashParts = append(rehashParts, fmt.Sprintf("{ uint64_t _b = 0; memcpy(&_b, &src->k%d, 8); h ^= _b + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2); }", i))
		case "string":
			hashParts = append(hashParts, fmt.Sprintf("for (int64_t _i = 0; _i < %s.len; _i++) h = h * 1099511628211ULL ^ (uint8_t)%s.data[_i];", cn, cn))
			rehashParts = append(rehashParts, fmt.Sprintf("for (int64_t _i = 0; _i < src->k%d.len; _i++) h = h * 1099511628211ULL ^ (uint8_t)src->k%d.data[_i];", i, i))
		default:
			hashParts = append(hashParts, fmt.Sprintf("h ^= (uint64_t)sizeof(%s);", cn))
		}
	}
	if len(ps) == 0 {
		ps = []string{"void"}
		cmpParts = []string{"true"}
	}
	tblType := cName + "__MEntry"
	muLock, muUnlock, muDecl := "", "", ""
	if !g.opts.Freestanding {
		muDecl = fmt.Sprintf("static pthread_mutex_t %s__mu = PTHREAD_MUTEX_INITIALIZER;\n", cName)
		muLock = fmt.Sprintf("pthread_mutex_lock(&%s__mu);", cName)
		muUnlock = fmt.Sprintf("pthread_mutex_unlock(&%s__mu);", cName)
	}
	fmt.Fprintf(&g.fnDefs, `static int64_t %s__hits = 0;
static int64_t %s__misses = 0;
static int64_t %s__evictions = 0;
static int64_t %s__len = 0;
static int64_t %s__limit = %d;
%s`, cName, cName, cName, cName, cName, limit, muDecl)

	htCap := 16
	for htCap < limit*4 {
		htCap *= 2
	}
	repl := strings.NewReplacer(
		"@FN@", cName,
		"@IMPL@", implName,
		"@RET@", retC,
		"@TBL@", tblType,
		"@FIELDS@", strings.Join(entryFields, " "),
		"@PS@", strings.Join(ps, ", "),
		"@ARGS@", strings.Join(args, ", "),
		"@HASH@", strings.Join(hashParts, "\n    "),
		"@REHASH@", strings.Join(rehashParts, "\n            "),
		"@CMP@", strings.Join(cmpParts, " && "),
		"@STORE@", strings.Join(storeParts, " "),
		"@LIMIT@", fmt.Sprintf("%d", limit),
		"@HTCAP@", fmt.Sprintf("%d", htCap),
		"@LOCK@", muLock,
		"@UNLOCK@", muUnlock,
	)

	if limit > 0 && policy != "arena" {
		g.fnDefs.WriteString(repl.Replace(`typedef struct { uint8_t used; @FIELDS@ @RET@ val; uint64_t hash; int64_t prev; int64_t next; } @TBL@;
static @TBL@* @FN@__nodes = NULL;
static int64_t* @FN@__ht = NULL;
static int64_t @FN@__head = -1;
static int64_t @FN@__tail = -1;
static int64_t @FN@__tombs = 0;
static const size_t @FN@__htcap = @HTCAP@;
static void @FN@__init(void) {
    if (@FN@__nodes) return;
    @FN@__nodes = (@TBL@*)calloc((size_t)@LIMIT@, sizeof(@TBL@));
    @FN@__ht = (int64_t*)calloc(@FN@__htcap, sizeof(int64_t));
}
static void @FN@__rehash_ht(void) {
    memset(@FN@__ht, 0, @FN@__htcap * sizeof(int64_t));
    @FN@__tombs = 0;
    size_t mask = @FN@__htcap - 1;
    for (int64_t i = 0; i < @LIMIT@; i++) {
        if (!@FN@__nodes[i].used) continue;
        size_t idx = (size_t)(@FN@__nodes[i].hash & mask);
        while (@FN@__ht[idx] > 0) idx = (idx + 1) & mask;
        @FN@__ht[idx] = i + 1;
    }
}
static void @FN@__move_front(int64_t slot) {
    if (@FN@__head == slot) return;
    int64_t p = @FN@__nodes[slot].prev, n = @FN@__nodes[slot].next;
    if (p >= 0) @FN@__nodes[p].next = n;
    if (n >= 0) @FN@__nodes[n].prev = p;
    if (@FN@__tail == slot) @FN@__tail = p;
    @FN@__nodes[slot].prev = -1;
    @FN@__nodes[slot].next = @FN@__head;
    if (@FN@__head >= 0) @FN@__nodes[@FN@__head].prev = slot;
    @FN@__head = slot;
    if (@FN@__tail < 0) @FN@__tail = slot;
}
static void @FN@__clear(void) {
    @LOCK@
    if (@FN@__nodes) memset(@FN@__nodes, 0, (size_t)@LIMIT@ * sizeof(@TBL@));
    if (@FN@__ht) memset(@FN@__ht, 0, @FN@__htcap * sizeof(int64_t));
    @FN@__len = 0; @FN@__tombs = 0; @FN@__head = -1; @FN@__tail = -1;
    @UNLOCK@
}
static @RET@ @FN@(@PS@) {
    uint64_t h = 1469598103934665603ULL;
    @HASH@
    @LOCK@
    @FN@__init();
    size_t mask = @FN@__htcap - 1;
    size_t idx = (size_t)(h & mask);
    for (size_t probe = 0; probe < @FN@__htcap; probe++) {
        int64_t hv = @FN@__ht[idx];
        if (hv == 0) break;
        if (hv > 0) {
            @TBL@* e = &@FN@__nodes[hv - 1];
            if (@CMP@) {
                @RET@ val = e->val;
                @FN@__hits++;
                @FN@__move_front(hv - 1);
                @UNLOCK@
                return val;
            }
        }
        idx = (idx + 1) & mask;
    }
    @FN@__misses++;
    @UNLOCK@
    @RET@ res = @IMPL@(@ARGS@);
    @LOCK@
    @FN@__init();
    idx = (size_t)(h & mask);
    for (size_t probe = 0; probe < @FN@__htcap; probe++) {
        int64_t hv = @FN@__ht[idx];
        if (hv == 0) break;
        if (hv > 0) {
            @TBL@* e = &@FN@__nodes[hv - 1];
            if (@CMP@) {
                e->val = res;
                @FN@__move_front(hv - 1);
                @UNLOCK@
                return res;
            }
        }
        idx = (idx + 1) & mask;
    }
    int64_t slot = -1;
    if (@FN@__len < @LIMIT@) {
        slot = @FN@__len++;
    } else {
        slot = @FN@__tail;
        if (slot < 0) slot = 0;
        if (@FN@__nodes[slot].used) {
            size_t eidx = (size_t)(@FN@__nodes[slot].hash & mask);
            for (size_t probe = 0; probe < @FN@__htcap; probe++) {
                if (@FN@__ht[eidx] == slot + 1) { @FN@__ht[eidx] = -1; @FN@__tombs++; break; }
                eidx = (eidx + 1) & mask;
            }
            int64_t p = @FN@__nodes[slot].prev, n = @FN@__nodes[slot].next;
            if (p >= 0) @FN@__nodes[p].next = n; else @FN@__head = n;
            if (n >= 0) @FN@__nodes[n].prev = p; else @FN@__tail = p;
            @FN@__evictions++;
        }
    }
    if ((size_t)(@FN@__len + @FN@__tombs) * 4 >= @FN@__htcap * 3) @FN@__rehash_ht();
    @TBL@* e = &@FN@__nodes[slot];
    e->used = 1; e->hash = h; e->prev = -1; e->next = @FN@__head;
    @STORE@
    e->val = res;
    if (@FN@__head >= 0) @FN@__nodes[@FN@__head].prev = slot;
    @FN@__head = slot;
    if (@FN@__tail < 0) @FN@__tail = slot;
    idx = (size_t)(h & mask);
    while (@FN@__ht[idx] > 0) idx = (idx + 1) & mask;
    if (@FN@__ht[idx] < 0 && @FN@__tombs > 0) @FN@__tombs--;
    @FN@__ht[idx] = slot + 1;
    @UNLOCK@
    return res;
}
`))
		return
	}

	g.fnDefs.WriteString(repl.Replace(`typedef struct { uint8_t used; @FIELDS@ @RET@ val; } @TBL@;
static @TBL@* @FN@__tbl = NULL;
static size_t @FN@__cap = 0;
static void @FN@__rehash(size_t ncap) {
    @TBL@* nt = (@TBL@*)calloc(ncap, sizeof(@TBL@));
    if (@FN@__tbl) {
        for (size_t i = 0; i < @FN@__cap; i++) {
            if (!@FN@__tbl[i].used) continue;
            uint64_t h = 1469598103934665603ULL;
            @TBL@* src = &@FN@__tbl[i];
            (void)src;
            @REHASH@
            size_t idx = (size_t)(h & (ncap - 1));
            while (nt[idx].used) idx = (idx + 1) & (ncap - 1);
            nt[idx] = *src;
        }
        free(@FN@__tbl);
    }
    @FN@__tbl = nt;
    @FN@__cap = ncap;
}
static void @FN@__clear(void) {
    @LOCK@
    if (@FN@__tbl) memset(@FN@__tbl, 0, @FN@__cap * sizeof(@TBL@));
    @FN@__len = 0;
    @UNLOCK@
}
static @RET@ @FN@(@PS@) {
    uint64_t h = 1469598103934665603ULL;
    @HASH@
    @LOCK@
    if (@FN@__cap == 0) @FN@__rehash(1024);
    size_t mask = @FN@__cap - 1;
    size_t idx = (size_t)(h & mask);
    while (@FN@__tbl[idx].used) {
        @TBL@* e = &@FN@__tbl[idx];
        if (@CMP@) {
            @RET@ val = e->val;
            @FN@__hits++;
            @UNLOCK@
            return val;
        }
        idx = (idx + 1) & mask;
    }
    @FN@__misses++;
    @UNLOCK@
    @RET@ res = @IMPL@(@ARGS@);
    @LOCK@
    if (@FN@__cap == 0) @FN@__rehash(1024);
    if (@FN@__limit > 0 && @FN@__len >= @FN@__limit) {
        memset(@FN@__tbl, 0, @FN@__cap * sizeof(@TBL@));
        @FN@__evictions += @FN@__len;
        @FN@__len = 0;
    }
    if ((size_t)(@FN@__len + 1) * 2 >= @FN@__cap) @FN@__rehash(@FN@__cap * 2);
    mask = @FN@__cap - 1;
    idx = (size_t)(h & mask);
    while (@FN@__tbl[idx].used) {
        @TBL@* e = &@FN@__tbl[idx];
        if (@CMP@) { e->val = res; @UNLOCK@ return res; }
        idx = (idx + 1) & mask;
    }
    @TBL@* e = &@FN@__tbl[idx];
    e->used = 1;
    @STORE@
    e->val = res;
    @FN@__len++;
    @UNLOCK@
    return res;
}
`))
}

func (g *optCodegen) emitOptEnsures(tmp string, retT *VType) {
	if len(g.curEnsures) == 0 {
		return
	}
	g.pushScope()
	g.scopes[len(g.scopes)-1]["result"] = &optVar{cName: tmp, typ: retT}
	for _, ens := range g.curEnsures {
		msg := fmt.Sprintf("contract violation in %s: ensures failed: %s", g.curFnName, contractExprText(ens))
		g.emit(fmt.Sprintf("    if (__builtin_expect(!(%s), 0)) { %svrt_contract_fail(%s, %dLL); }", g.genCond(ens), g.covPosSet(ens.GetSpan()), cQuote(msg), len(msg)))
	}
	g.popScope()
}

func (g *optCodegen) markMoved(e Expr) {
	if ve, ok := e.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && ((v.typ.Kind == "struct" && g.structDrops[v.typ.Name]) || (v.typ.Kind == "iface" && g.ifaceAnyDrop(v.typ.Name))) {
			v.movedAway = true
		}
	}
}

func (g *optCodegen) genStmt(st Stmt) {
	span := st.GetSpan()
	if g.debugInfo && span.Line > 0 {
		g.emit(fmt.Sprintf("#line %d %q", span.Line, g.srcFile))
	}
	g.covStmtPos(st)
	switch d := st.(type) {
	case *ExprStmt:
		if ae, ok := d.Expr.(*AssignExpr); ok {
			g.genAssign(ae)
			return
		}
		if ie, ok := d.Expr.(*IfExpr); ok {
			g.genIfStmt(ie)
			return
		}
		if se, ok := d.Expr.(*SpawnExpr); ok {
			g.emit("    " + g.genSpawn(se, true) + ";")
			return
		}
		code := g.genExpr(d.Expr)
		if code != "" {
			g.emit("    " + code + ";")
		}
	case *LetStmt:
		if g.covGlobalLet(d, span) || g.covNoneLet(d, span) || g.covTypeLet(d, span) {
			return
		}
		var vt *VType
		if d.Type != nil {
			vt = g.genResolveType(d.Type)
		} else if d.Value != nil {
			vt = g.typeOf(d.Value)
		} else {
			vt = tInt
		}
		if fe, ok := d.Value.(*FnExpr); ok && (vt == nil || vt.Kind != "fn" || fnSigHasAny(vt)) {
			vt = g.lamSigOf(fe)
		}
		if vt != nil && (vt.Kind == "any" || (vt.Kind == "set" && (vt.Elem == nil || vt.Elem.Kind == "any"))) {
			isSetCtor := false
			if ce, ok := d.Value.(*CallExpr); ok {
				if ve, ok2 := ce.Fn.(*VarExpr); ok2 && ve.Name == "set" && g.lookupVar("set") == nil {
					isSetCtor = true
				}
			}
			if isSetCtor {
				if et := g.covInferSetElem(d.Name); et != nil {
					vt = &VType{Kind: "set", Elem: et}
				}
			}
		}
		ct := g.cType(vt, span)
		cn := cIdent(d.Name)
		// Avoid C shadowing collisions: in the same block, and with an outer
		// variable of the same name, which C would put in scope in the
		// initializer (`int64_t v_x = v_x;` reads the new, uninitialized x).
		if optShadows(g.scopes, d.Name) {
			cn = g.temp() + "_" + d.Name
		}
		// An arena-allocated initialization stays arena-backed (boxed
		// pointer into the chunk) so reads after free fault like the
		// interpreter's use-after-free error.
		var allocCall *CallExpr
		if !g.opts.Freestanding && d.Value != nil {
			if ce, _ := g.arenaAllocParts(d.Value); ce != nil {
				allocCall = ce
			}
		}
		var initCode string
		if allocCall == nil {
			if d.Value != nil {
				initCode = g.genExprAs(d.Value, vt, span)
				g.markMoved(d.Value)
			} else {
				initCode = g.zeroC(vt, span)
			}
		}
		if allocCall != nil {
			fe := allocCall.Fn.(*FieldExpr)
			arc := g.genExpr(fe.Obj)
			if !optPure(fe.Obj) {
				atmp := g.temp()
				g.emit(fmt.Sprintf("    VArena* %s = %s;", atmp, arc))
				arc = atmp
			}
			g.emit(fmt.Sprintf("    %s* %s = (%s*)v_arena_alloc_raw(%s, sizeof(%s));", ct, cn, ct, arc, ct))
			g.emit(fmt.Sprintf("    *%s = %s;", cn, g.genExprAs(allocCall.Args[0], vt, span)))
			g.markMoved(d.Value)
			g.defineVar(d.Name, &optVar{cName: cn, typ: vt, boxed: true})
		} else if g.boxLocals[d.Name] {
			if g.opts.Freestanding {
				g.fail(span, "boxed closure captures are not supported in --freestanding mode")
			}
			initTmp := g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s;", ct, initTmp, initCode))
			g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s;", ct, cn, ct, ct, cn, initTmp))
			g.defineVar(d.Name, &optVar{cName: cn, typ: vt, boxed: true})
		} else {
			g.emit(fmt.Sprintf("    %s %s = %s;", ct, cn, initCode))
			g.defineVar(d.Name, &optVar{cName: cn, typ: vt})
		}
		if ve, ok := d.Value.(*VarExpr); ok {
			if src := g.lookupVar(ve.Name); src != nil && src.paramRoot {
				if nv := g.lookupVar(d.Name); nv != nil {
					nv.paramRoot = true
				}
			}
		}
	case *LetTupleStmt:
		vt := g.typeOf(d.Value)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(vt, span), tmp, g.genExpr(d.Value)))
		for i, name := range d.Names {
			if name == "_" {
				continue
			}
			var et *VType = tInt
			if vt.Kind == "tuple" && i < len(vt.Params) {
				et = vt.Params[i]
			}
			cn := cIdent(name)
			if _, exists := g.scopes[len(g.scopes)-1][name]; exists {
				cn = g.temp() + "_" + name
			}
			ec := g.cType(et, span)
			if g.boxLocals[name] {
				if g.opts.Freestanding {
					g.fail(span, "boxed closure captures are not supported in --freestanding mode")
				}
				g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s.f%d;", ec, cn, ec, ec, cn, tmp, i))
				g.defineVar(name, &optVar{cName: cn, typ: et, boxed: true})
			} else {
				g.emit(fmt.Sprintf("    %s %s = %s.f%d;", ec, cn, tmp, i))
				g.defineVar(name, &optVar{cName: cn, typ: et})
			}
		}
	case *ReturnStmt:
		if g.inGenerator {
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
			g.emit("        goto __gen_exit;")
			return
		}
		if d.Value == nil || g.retType == nil || g.retType.Kind == "void" {
			// A value returned from a void-typed function is dropped,
			// but it must still be evaluated (it may throw or print).
			if d.Value != nil && !optPure(d.Value) {
				if vc := g.genExpr(d.Value); vc != "" {
					g.emit("    " + vc + ";")
				}
			}
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
			if g.inGuardedFn {
				g.emit("    vrt_call_depth--;")
			}
			g.emit("    return;")
			return
		}
		if g.tryEmitSelfTailCall(d.Value, span) {
			return
		}
		val := g.genExprAs(d.Value, g.retType, span)
		g.markMoved(d.Value)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(g.retType, span), tmp, val))
		g.emitOptEnsures(tmp, g.retType)
		g.emitTryUnwind(0)
		g.emitAllScopeDrops()
		if g.inGuardedFn {
			g.emit("    vrt_call_depth--;")
		}
		g.emit(fmt.Sprintf("    return %s;", tmp))
	case *FnDecl:
		sig := g.chk.FnSigOfDecl(d, "")
		for i, p := range d.Params {
			if p.Type == nil && sig.Params[i].Kind == "any" {
				if inf := g.inferParamFromCalls(d.Name, i); inf != nil {
					sig.Params[i] = inf
				} else if inf := g.inferParamFromValueUses(d.Name, i); inf != nil {
					sig.Params[i] = inf
				} else {
					sig.Params[i] = tInt
				}
			}
		}
		if d.RetType == nil {
			sig.Ret = g.genInferRet(d.Body)
		}
		fnC := g.cType(sig, span)
		free, _ := optFreeVarsAndBoxes(d.Params, d.Body, map[string]bool{})
		isRec := free[d.Name] || g.boxLocals[d.Name]
		g.lamSeq++
		implName := fmt.Sprintf("v_fn_%d_%s", g.lamSeq, cIdent(d.Name))
		cn := cIdent(d.Name)
		if _, exists := g.scopes[len(g.scopes)-1][d.Name]; exists {
			cn = g.temp() + "_" + d.Name
		}
		if isRec {
			if g.opts.Freestanding {
				g.fail(span, "nested closures are not supported in --freestanding mode")
			}
			g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s));", fnC, cn, fnC, fnC))
			g.defineVar(d.Name, &optVar{cName: cn, typ: sig, boxed: true})
		}
		envStruct, caps, envTmp := g.collectCaptures(d.Params, d.Body, "", span)
		if envTmp == "" {
			envTmp = "NULL"
		}
		ps := []string{"void* __raw"}
		for i, p := range d.Params {
			ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
		}
		fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", g.cType(sig.Ret, span), implName, strings.Join(ps, ", "))
		savedReq, savedEns, savedName := g.curRequires, g.curEnsures, g.curFnName
		g.curRequires, g.curEnsures, g.curFnName = d.Requires, d.Ensures, d.Name
		g.emitFnDefWithCaps(implName, d.Params, sig, d.Body, span, false, envStruct, caps, "void* __raw", true)
		g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedName
		if isRec {
			g.emit(fmt.Sprintf("    *%s = (%s){%s, %s};", cn, fnC, implName, envTmp))
		} else {
			g.emit(fmt.Sprintf("    %s %s = (%s){%s, %s};", fnC, cn, fnC, implName, envTmp))
			g.defineVar(d.Name, &optVar{cName: cn, typ: sig})
		}
	case *DeferStmt:
		if g.opts.Freestanding {
			g.fail(span, "defer is not supported in --freestanding mode")
		}
		call, ok := d.Expr.(*CallExpr)
		if !ok {
			g.fail(span, "defer requires a call expression")
		}
		g.defSeq++
		defFn := fmt.Sprintf("v_def_%d", g.defSeq)
		type defField struct {
			fieldName string
			localName string
			cType     string
			typ       *VType
			expr      string
		}
		var dfs []defField
		var synthFn Expr
		if fe, isField := call.Fn.(*FieldExpr); isField && !fe.Optional {
			modCall := false
			if ve, isV := fe.Obj.(*VarExpr); isV {
				if mv := g.lookupVar(ve.Name); mv != nil && mv.isMod != "" {
					modCall = true
				}
			}
			if !modCall {
				recvT := g.typeOf(fe.Obj)
				if recvT.Kind == "none" {
					recvT = optionOf(tInt)
				}
				var recvCaptureExpr string
				var capT *VType
				if recvT.Kind != "ref" && g.optAddrPlace(fe.Obj) && (recvT.Kind == "list" || recvT.Kind == "map" || recvT.Kind == "array" || recvT.Kind == "struct") {
					capT = refOf(recvT, true)
					recvCaptureExpr = "&(" + g.genExpr(fe.Obj) + ")"
				} else {
					capT = recvT
					recvCaptureExpr = g.genExpr(fe.Obj)
				}
				dfs = append(dfs, defField{
					fieldName: "recv",
					localName: "__def_recv",
					cType:     g.cType(capT, span),
					typ:       capT,
					expr:      recvCaptureExpr,
				})
				synthFn = &FieldExpr{BaseExpr: fe.BaseExpr, Obj: &VarExpr{BaseExpr: fe.BaseExpr, Name: "__def_recv"}, Name: fe.Name}
			} else {
				synthFn = call.Fn
			}
		} else if ve, isV := call.Fn.(*VarExpr); isV {
			lv := g.lookupVar(ve.Name)
			if lv != nil && !lv.isDirectFn {
				ft := g.typeOf(call.Fn)
				dfs = append(dfs, defField{
					fieldName: "fn",
					localName: "__def_fn",
					cType:     g.cType(ft, span),
					typ:       ft,
					expr:      g.genExpr(call.Fn),
				})
				synthFn = &VarExpr{BaseExpr: ve.BaseExpr, Name: "__def_fn"}
			} else {
				synthFn = call.Fn
			}
		} else {
			ft := g.typeOf(call.Fn)
			dfs = append(dfs, defField{
				fieldName: "fn",
				localName: "__def_fn",
				cType:     g.cType(ft, span),
				typ:       ft,
				expr:      g.genExpr(call.Fn),
			})
			synthFn = &VarExpr{BaseExpr: BaseExpr{Pos: call.GetSpan()}, Name: "__def_fn"}
		}
		var synthArgs []Expr
		for i, a := range call.Args {
			at := g.typeOf(a)
			if at == nil || at.Kind == "none" {
				at = optionOf(tInt)
			}
			ln := fmt.Sprintf("__def_a%d", i)
			dfs = append(dfs, defField{
				fieldName: fmt.Sprintf("a%d", i),
				localName: ln,
				cType:     g.cType(at, span),
				typ:       at,
				expr:      g.genExpr(a),
			})
			synthArgs = append(synthArgs, &VarExpr{BaseExpr: BaseExpr{Pos: a.GetSpan()}, Name: ln})
		}
		synthCall := &CallExpr{BaseExpr: call.BaseExpr, Fn: synthFn, Args: synthArgs, ArgNames: call.ArgNames}

		envPtr := "NULL"
		var envType string
		if len(dfs) > 0 {
			envType = fmt.Sprintf("VDefEnv_%d", g.defSeq)
			var structFields []string
			for _, f := range dfs {
				structFields = append(structFields, fmt.Sprintf("%s %s;", f.cType, f.fieldName))
			}
			fmt.Fprintf(&g.typeDecls, "typedef struct { %s } %s;\n", strings.Join(structFields, " "), envType)
			et := g.temp()
			g.emit(fmt.Sprintf("    %s* %s = (%s*)malloc(sizeof(%s));", envType, et, envType, envType))
			for _, f := range dfs {
				g.emit(fmt.Sprintf("    %s->%s = %s;", et, f.fieldName, f.expr))
			}
			envPtr = et
		}
		fmt.Fprintf(&g.fnDecls, "static void %s(void* __raw);\n", defFn)
		var defBody strings.Builder
		savedCur, savedScopes, savedDrops := g.cur, g.scopes, g.dropScopes
		savedFrames, savedLoops, savedRet := g.tryFrames, g.loopTryBase, g.retType
		g.cur = &defBody
		g.scopes = []map[string]*optVar{g.scopes[0], {}}
		g.dropScopes = [][]string{nil, nil}
		g.tryFrames, g.loopTryBase, g.retType = nil, nil, tVoid
		if envType != "" {
			g.emit(fmt.Sprintf("    %s* __env = (%s*)__raw;", envType, envType))
			for _, f := range dfs {
				cn := cIdent(f.localName)
				g.emit(fmt.Sprintf("    %s %s = __env->%s;", f.cType, cn, f.fieldName))
				g.scopes[len(g.scopes)-1][f.localName] = &optVar{cName: cn, typ: f.typ}
			}
			g.emit("    free(__raw);")
		} else {
			g.emit("    (void)__raw;")
		}
		callCode := g.genCall(synthCall, span)
		if callCode != "" {
			g.emit("    (void)(" + callCode + ");")
		}
		g.popScope()
		g.cur, g.scopes, g.dropScopes = savedCur, savedScopes, savedDrops
		g.tryFrames, g.loopTryBase, g.retType = savedFrames, savedLoops, savedRet
		fmt.Fprintf(&g.fnDefs, "static void %s(void* __raw) {\n%s}\n\n", defFn, defBody.String())
		g.emit(fmt.Sprintf("    vrt_defer_push(&__vdef_top, %s, %s);", defFn, envPtr))
	case *YieldStmt:
		if !g.inGenerator {
			g.fail(span, "'yield' outside a generator function")
		}
		yc := g.genExpr(d.Value)
		g.markMoved(d.Value)
		g.emit(fmt.Sprintf("    if (!%s_yield(__gen, %s)) {", g.genStructName, yc))
		g.emitTryUnwind(0)
		g.emitAllScopeDrops()
		g.emit("        goto __gen_exit;")
		g.emit("    }")
	case *WhileStmt:
		// The condition is re-evaluated inside the loop so statements hoisted
		// while generating it (temporaries, checked calls) run on every iteration.
		g.emit("    for (;;) {")
		g.emit("    if (!(" + g.genCond(d.Cond) + ")) break;")
		g.genLoopBody(d.Body, nil)
		g.emit("    }")
	case *ForStmt:
		// Fast-path: for i in lo..hi / lo..=hi (desugared as __range / __range_incl)
		if ce, ok := d.Iter.(*CallExpr); ok {
			if ve, ok2 := ce.Fn.(*VarExpr); ok2 && (ve.Name == "__range" || ve.Name == "__range_incl") && len(ce.Args) == 2 {
				lo := g.genExpr(ce.Args[0])
				hi := g.genExpr(ce.Args[1])
				hiTmp := g.temp()
				cn := cIdent(d.Var)
				if d.Var == "_" {
					cn = g.temp()
				}
				if d.Parallel {
					g.genParRange(d, lo, hi, ve.Name == "__range_incl", span)
					return
				}
				if !g.opts.Freestanding && g.optRangePushFill(d, lo, hi, ve.Name == "__range_incl", span) {
					return
				}
				if ve.Name == "__range_incl" {
					// Count k = 0..(hi-lo) in uint64 so hi == INT64_MAX needs no
					// end flag (the old form kept one, which blocked
					// vectorization); the loop variable is immutable.
					loTmp, kTmp, lastTmp := g.temp(), g.temp(), g.temp()
					g.emit(fmt.Sprintf("    { int64_t %s = %s; int64_t %s = %s; uint64_t %s = (uint64_t)%s - (uint64_t)%s; if (%s <= %s) for (uint64_t %s = 0; %s <= %s; %s++) { int64_t %s = (int64_t)((uint64_t)%s + %s);", hiTmp, hi, loTmp, lo, lastTmp, hiTmp, loTmp, loTmp, hiTmp, kTmp, kTmp, lastTmp, kTmp, cn, loTmp, kTmp))
				} else {
					g.emit(fmt.Sprintf("    { int64_t %s = %s; for (int64_t %s = %s; %s < %s; %s++) {", hiTmp, hi, cn, lo, cn, hiTmp, cn))
				}
				g.genLoopBody(d.Body, func() {
					if d.Var != "_" {
						g.defineVar(d.Var, &optVar{cName: cn, typ: tInt})
					}
				})
				g.emit("    } }")
				return
			}
		}
		if g.optForThroughRef(d) {
			return
		}
		if g.optDataFor(d) {
			return
		}
		// Map key iteration: for k in m
		itT := g.typeOf(d.Iter)
		if itT.Kind == "chan" {
			g.genChanFor(d, span)
			return
		}
		if itT.Kind == "map" {
			// Iterate a sorted snapshot of the keys: deterministic, and the body
			// may insert into / delete from the map without invalidating the loop.
			mc := g.cType(itT, span)
			kc := g.cType(itT.Key, span)
			mapTmp, keysTmp, nTmp, idxTmp := g.temp(), g.temp(), g.temp(), g.temp()
			g.emit(fmt.Sprintf("    { %s %s = %s; int64_t %s = %s.len; %s* %s = %s_keys_sorted(%s);", mc, mapTmp, g.genExpr(d.Iter), nTmp, mapTmp, kc, keysTmp, mc, mapTmp))
			g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s; %s++) {", idxTmp, idxTmp, nTmp, idxTmp))
			g.genLoopBody(d.Body, func() {
				if d.Var != "_" {
					cn := cIdent(d.Var)
					g.emit(fmt.Sprintf("        %s %s = %s[%s];", kc, cn, keysTmp, idxTmp))
					g.defineVar(d.Var, &optVar{cName: cn, typ: itT.Key})
				}
			})
			g.emit(fmt.Sprintf("    } free(%s); }", keysTmp))
			return
		}
		// String rune iteration: for ch in s
		if itT.Kind == "string" {
			sTmp, pTmp := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    { VStr %s = %s; int64_t %s = 0;", sTmp, g.genExpr(d.Iter), pTmp))
			g.emit(fmt.Sprintf("    while (%s < %s.len) {", pTmp, sTmp))
			g.genLoopBody(d.Body, func() {
				chExpr := fmt.Sprintf("vrt_utf8_next(%s, &%s)", sTmp, pTmp)
				if d.Var != "_" {
					cn := cIdent(d.Var)
					if g.boxLocals[d.Var] {
						g.emit(fmt.Sprintf("        VStr %s_v = %s; VStr* %s = (VStr*)malloc(sizeof(VStr)); *%s = %s_v;", cn, chExpr, cn, cn, cn))
						g.defineVar(d.Var, &optVar{cName: cn, typ: tString, boxed: true})
					} else {
						g.emit(fmt.Sprintf("        VStr %s = %s;", cn, chExpr))
						g.defineVar(d.Var, &optVar{cName: cn, typ: tString})
					}
				} else {
					g.emit("        (void)" + chExpr + ";")
				}
			})
			g.emit("    } }")
			return
		}
		// Generator iteration: for x in gen()
		if itT.Kind == "generator" {
			genC := g.cType(itT, span)
			elemT := itT.Elem
			if elemT == nil || elemT.Kind == "any" {
				elemT = tInt
			}
			optC := g.cType(optionOf(elemT), span)
			genBase := strings.TrimSuffix(genC, "*")
			gTmp, oTmp := g.temp(), g.temp()
			g.emit(fmt.Sprintf("    { %s %s = %s; %s %s;", genC, gTmp, g.genExpr(d.Iter), optC, oTmp))
			g.emit(fmt.Sprintf("    while ((%s = %s_next(%s)).some) {", oTmp, genBase, gTmp))
			g.genLoopBody(d.Body, func() {
				if d.Var != "_" {
					cn := cIdent(d.Var)
					ec := g.cType(elemT, span)
					if g.boxLocals[d.Var] {
						g.emit(fmt.Sprintf("        %s* %s = (%s*)malloc(sizeof(%s)); *%s = %s.val;", ec, cn, ec, ec, cn, oTmp))
						g.defineVar(d.Var, &optVar{cName: cn, typ: elemT, boxed: true})
					} else {
						g.emit(fmt.Sprintf("        %s %s = %s.val;", ec, cn, oTmp))
						g.defineVar(d.Var, &optVar{cName: cn, typ: elemT})
					}
				}
			})
			g.emit("    } }")
			return
		}
		// General vector iteration: for x in vec
		if itT.Kind != "list" && itT.Kind != "array" {
			g.fail(span, "for-loop over %s is not yet supported in --opt", itT)
		}
		var elemT *VType
		if itT.Kind == "list" {
			elemT = itT.Elem
			if elemT != nil && elemT.Kind == "any" {
				// list<any> is a VVec of VJson in --opt; the loop
				// variable is a json value.
				elemT = tJSON
			}
		} else if itT.Name == "f64" {
			elemT = tFloat
		} else {
			elemT = tInt
		}
		// Iterate the live vector, re-reading data/len on every step exactly like
		// the interpreter: the body may push (reallocating the buffer) or pop
		// without the loop ever touching freed or out-of-range memory.
		vecTmp := g.temp()
		idxTmp := g.temp()
		vecC := g.cType(itT, span)
		iterC := g.genExpr(d.Iter)
		// `for w in s.split(sep)`: the list is a fresh allocation that only
		// this loop can reach (its strings point into s, not into the list),
		// so it is freed when the loop ends normally. Without this a
		// per-line split leaks every line's list for the whole run.
		ownsIter := false
		if _, isCall := d.Iter.(*CallExpr); isCall && strings.HasPrefix(iterC, "v_strs_split(") && !optIsPlace(d.Iter) {
			ownsIter = true
		}
		if optIsPlace(d.Iter) {
			g.emit(fmt.Sprintf("    { %s* %s = &(%s);", vecC, vecTmp, iterC))
		} else {
			g.emit(fmt.Sprintf("    { %s %s_v = %s; %s* %s = &%s_v;", vecC, vecTmp, iterC, vecC, vecTmp, vecTmp))
		}
		g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s->len; %s++) {", idxTmp, idxTmp, vecTmp, idxTmp))
		g.genLoopBody(d.Body, func() {
			if d.Var != "_" {
				cn := cIdent(d.Var)
				elemExpr := fmt.Sprintf("%s->data[%s]", vecTmp, idxTmp)
				if elemT.Kind == "bool" {
					elemExpr = "(" + elemExpr + " != 0)"
				}
				g.emit(fmt.Sprintf("        %s %s = %s;", g.cType(elemT, span), cn, elemExpr))
				g.defineVar(d.Var, &optVar{cName: cn, typ: elemT})
			}
		})
		if ownsIter {
			g.emit(fmt.Sprintf("    }\n    free(%s_v.data); }", vecTmp))
		} else {
			g.emit("    } }")
		}
	case *BreakStmt:
		g.emitTryUnwind(g.loopBase())
		g.emitLoopDropPops()
		g.emit("    break;")
	case *ContinueStmt:
		g.emitTryUnwind(g.loopBase())
		g.emitLoopDropPops()
		g.emit("    continue;")
	case *BlockStmt:
		g.emit("    {")
		g.pushScope()
		for _, s := range d.Stmts {
			g.genStmt(s)
		}
		g.popScope()
		g.emit("    }")
	case *UnsafeStmt:
		g.emit("    {")
		g.pushScope()
		for _, s := range d.Body {
			g.genStmt(s)
		}
		g.popScope()
		g.emit("    }")
	case *ThrowStmt:
		vt := g.typeOf(d.Value)
		vc := g.genExpr(d.Value)
		if !g.opts.Freestanding {
			if dl, ok := d.Value.(*DictLit); ok && len(dl.Keys) == 0 {
				// An empty map literal's key type is unresolved (any);
				// throw the empty json map directly.
				g.dataInit()
				g.emit("    v_throw_json(vj_map(vj_obj_new(0)));")
				break
			}
		}
		if !g.opts.Freestanding && vt != nil && vt.Kind != "string" && optThrowJSONOK(vt) {
			// Preserve the payload type: the catch variable receives the
			// json form, and the uncaught message is its print form
			// (v_json_to_str) inside v_throw_json.
			g.dataInit()
			encT := vt
			if vt.Kind == "fixedarray" {
				encT = listOf(vt.Elem)
			}
			g.emit(fmt.Sprintf("    v_throw_json(%s);", g.jsonEncode(vc, encT, d.GetSpan())))
			break
		}
		msg := vc
		switch vt.Kind {
		case "int":
			msg = "v_i64_str(" + vc + ")"
		case "float":
			msg = "v_f64_str(" + vc + ")"
		case "bool":
			msg = "v_bool_str(" + vc + ")"
		case "string":
			msg = vc
		default:
			msg = `v_str_lit("exception", 9)`
		}
		g.emit(fmt.Sprintf("    v_throw_str(%s);", msg))
	case *TryStmt:
		g.genTry(d)
	default:
		g.fail(span, "statement %T is not yet supported in --opt (use --native)", st)
	}
}

// loopBase is the number of try frames that were open when the innermost
// enclosing loop started; break / continue unwind down to it.
func (g *optCodegen) loopBase() int {
	if n := len(g.loopTryBase); n > 0 {
		return g.loopTryBase[n-1]
	}
	return len(g.tryFrames)
}

// emitLoopDropPops pops drop nodes for scopes from the innermost loop body
// outward, for break/continue which skip the scopes' normal popScope.
func (g *optCodegen) emitLoopDropPops() {
	if !g.fnHasDrops || len(g.loopDropBase) == 0 {
		return
	}
	base := g.loopDropBase[len(g.loopDropBase)-1]
	for i := len(g.dropScopes) - 1; i >= base; i-- {
		g.emitScopeDropPops(g.dropScopes[i])
	}
}

// genLoopBody emits a loop body in its own scope; bind (optional) declares the
// loop variable inside that scope first.
func (g *optCodegen) genLoopBody(body []Stmt, bind func()) {
	g.loopTryBase = append(g.loopTryBase, len(g.tryFrames))
	g.pushScope()
	g.loopDropBase = append(g.loopDropBase, len(g.dropScopes)-1)
	if bind != nil {
		bind()
	}
	for _, s := range body {
		g.genStmt(s)
	}
	g.popScope()
	g.loopTryBase = g.loopTryBase[:len(g.loopTryBase)-1]
	g.loopDropBase = g.loopDropBase[:len(g.loopDropBase)-1]
}

// emitTryUnwind leaves every protected region above `to` (innermost first):
// pops its handler frame and runs its finally block. Used before return,
// break, continue and `?` so no stale handler survives and finally always runs.
func (g *optCodegen) emitTryUnwind(to int) {
	if to >= len(g.tryFrames) {
		return
	}
	saved := g.tryFrames
	for i := len(saved) - 1; i >= to; i-- {
		f := saved[i]
		if f.frameVar != "" {
			g.emit(fmt.Sprintf("    vrt_try_top = %s.prev;", f.frameVar))
		}
		if f.runDefer {
			g.emit("    vrt_defer_run(&__vdef_top);")
		}
		if len(f.finally) > 0 {
			g.tryFrames = saved[:i]
			g.emit("    {")
			g.pushScope()
			for _, s := range f.finally {
				g.genStmt(s)
			}
			g.popScope()
			g.emit("    }")
		}
	}
	g.tryFrames = saved
}

// optThrowJSONOK reports whether a thrown payload of static type t can be
// carried through the json side channel faithfully: scalars, none, dynamic
// json/any values, and lists/maps (string keys) built from those. Anything
// else (structs, options, tuples, fns, sets, ...) keeps the old string-only
// throw, whose message and catch value stay byte-identical to before.
func optThrowJSONOK(t *VType) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case "int", "float", "bool", "json", "any", "none":
		return true
	case "ref":
		return optThrowJSONOK(t.Elem)
	case "list", "fixedarray":
		return t.Elem == nil || optThrowJSONOK(t.Elem)
	case "map":
		if t.Key != nil && t.Key.Kind != "string" {
			return false
		}
		return t.Val == nil || optThrowJSONOK(t.Val)
	}
	return false
}

// optThrowJSONRuntimeC is emitted after the data runtime (which defines
// VJson): the typed thrown-payload side channel and the json throw/re-raise
// helpers. It is only emitted when the data runtime is active, which every
// typed catch binding and every json-encoded throw activates via dataInit.
const optThrowJSONRuntimeC = `
// ---- thrown payload types (opt_codegen.go) ----
static _Thread_local VJson v_exc_json;
static void vrt_exc_json_str(VStr msg) { v_exc_json = vj_str(msg); }
__attribute__((noinline, cold, noreturn))
static void vrt_raise_json(VStr msg, const char* uncaught_prefix, VJson j) {
    v_exc_json = j;
    vrt_raise_keep(msg, uncaught_prefix);
}
__attribute__((noinline, cold, noreturn))
static void v_throw_json(VJson v) { vrt_raise_json(v_json_to_str(v), "uncaught exception: ", v); }

`

func (g *optCodegen) optThrowJSONRuntime() string {
	if g.data == nil || g.opts.Freestanding {
		return ""
	}
	return optThrowJSONRuntimeC
}

// genTry emits try / catch / finally on the per-thread handler chain.
//
//   - the handler frame is a C local, pushed before setjmp and popped on every
//     exit path (normal completion, throw, return, break, continue, `?`);
//   - finally runs on every exit path, including when the catch body itself
//     throws (the exception is re-raised after finally);
//   - locals mutated inside the try are pinned to memory (V_KEEP) so their
//     values survive the longjmp into the catch block.
func (g *optCodegen) genTry(d *TryStmt) {
	frame := g.temp() + "_try"
	g.emit("    {")
	for _, name := range optMutatedVars(append(append([]Stmt{}, d.Body...), d.CatchBody...)) {
		v := g.lookupVar(name)
		if v == nil || v.isMod != "" || v.typ == nil || (v.typ.Kind == "fn" && !v.boxed) || g.topConsts[name] {
			continue
		}
		if v.boxed {
			g.emit(fmt.Sprintf("    V_KEEP(%s);", v.cName))
		} else {
			g.emit(fmt.Sprintf("    V_KEEP(&%s);", v.cName))
			if v.typ.Kind == "ref" {
				g.emit(fmt.Sprintf("    V_KEEP(%s);", v.cName))
			}
		}
	}
	g.emit(fmt.Sprintf("    VTry %s; %s.prev = vrt_try_top; %s.call_depth = vrt_call_depth; vrt_try_top = &%s;", frame, frame, frame, frame))
	dropSave := ""
	if g.fnHasDrops {
		dropSave = g.temp() + "_dsave"
		g.emit(fmt.Sprintf("    VDeferNode* %s = __vdrop_top;", dropSave))
	}
	g.emit(fmt.Sprintf("    if (setjmp(%s.jb) == 0) {", frame))
	g.pushScope()
	g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: frame, finally: d.Finally})
	for _, s := range d.Body {
		g.genStmt(s)
	}
	g.tryFrames = g.tryFrames[:len(g.tryFrames)-1]
	g.popScope()
	g.emit(fmt.Sprintf("        vrt_try_top = %s.prev;", frame))
	g.emit("    } else {")
	if dropSave != "" {
		// Drops for locals declared in the try body run before the
		// catch body, exactly the nodes pushed since entry.
		g.emit(fmt.Sprintf("        vrt_defer_run_to(&__vdrop_top, %s);", dropSave))
	}
	g.pushScope()
	if d.CatchVar != "" && d.CatchVar != "_" {
		cn := cIdent(d.CatchVar)
		if g.opts.Freestanding {
			g.emit(fmt.Sprintf("        VStr %s = v_exc_msg;", cn))
			g.defineVar(d.CatchVar, &optVar{cName: cn, typ: tString})
		} else if g.boxLocals[d.CatchVar] {
			g.dataInit()
			g.emit(fmt.Sprintf("        VJson* %s = (VJson*)malloc(sizeof(VJson)); *%s = v_exc_json;", cn, cn))
			g.defineVar(d.CatchVar, &optVar{cName: cn, typ: tJSON, boxed: true})
		} else {
			// Typed payload: strings and runtime errors arrive as json
			// strings (see vrt_raise), thrown values keep their type.
			g.dataInit()
			g.emit(fmt.Sprintf("        VJson %s = v_exc_json;", cn))
			g.defineVar(d.CatchVar, &optVar{cName: cn, typ: tJSON})
		}
	}
	if len(d.Finally) == 0 {
		for _, s := range d.CatchBody {
			g.genStmt(s)
		}
	} else {
		// Protect the catch body so finally still runs if it throws.
		cframe := g.temp() + "_try"
		g.emit(fmt.Sprintf("    VTry %s; %s.prev = vrt_try_top; %s.call_depth = vrt_call_depth; vrt_try_top = &%s;", cframe, cframe, cframe, cframe))
		g.emit(fmt.Sprintf("    if (setjmp(%s.jb) == 0) {", cframe))
		g.pushScope()
		g.tryFrames = append(g.tryFrames, optTryFrame{frameVar: cframe, finally: d.Finally})
		for _, s := range d.CatchBody {
			g.genStmt(s)
		}
		g.tryFrames = g.tryFrames[:len(g.tryFrames)-1]
		g.popScope()
		g.emit(fmt.Sprintf("        vrt_try_top = %s.prev;", cframe))
		g.emit("    } else {")
		mTmp, kTmp := g.temp(), g.temp()
		jTmp := ""
		if g.opts.Freestanding {
			g.emit(fmt.Sprintf("        VStr %s = v_exc_msg; const char* %s = vrt_exc_kind;", mTmp, kTmp))
		} else {
			// Save the typed payload too: finally may itself catch a
			// throw internally, which would overwrite v_exc_json.
			g.dataInit()
			jTmp = g.temp()
			g.emit(fmt.Sprintf("        VStr %s = v_exc_msg; const char* %s = vrt_exc_kind; VJson %s = v_exc_json;", mTmp, kTmp, jTmp))
		}
		g.emit("        {")
		g.pushScope()
		for _, s := range d.Finally {
			g.genStmt(s)
		}
		g.popScope()
		g.emit("        }")
		if jTmp != "" {
			g.emit(fmt.Sprintf("        vrt_raise_json(%s, %s, %s);", mTmp, kTmp, jTmp))
		} else {
			g.emit(fmt.Sprintf("        vrt_raise(%s, %s);", mTmp, kTmp))
		}
		g.emit("    }")
	}
	g.popScope()
	g.emit("    }")
	if len(d.Finally) > 0 {
		g.emit("    {")
		g.pushScope()
		for _, s := range d.Finally {
			g.genStmt(s)
		}
		g.popScope()
		g.emit("    }")
	}
	g.emit("    }")
}

// optWalkExprs calls visit on every expression nested in stmts (pre-order),
// without descending into lambda bodies (they are separate C functions).
func optWalkExprs(stmts []Stmt, visit func(Expr)) {
	var walkE func(Expr)
	var walkS func([]Stmt)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		visit(e)
		switch ex := e.(type) {
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *DictLit:
			for i := range ex.Keys {
				walkE(ex.Keys[i])
				walkE(ex.Values[i])
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *RecvExpr:
			walkE(ex.Ch)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *SliceExpr:
			walkE(ex.Obj)
			walkE(ex.Lo)
			walkE(ex.Hi)
		case *FieldExpr:
			walkE(ex.Obj)
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, a := range ex.Arms {
				walkE(a.Guard)
				walkE(a.Body)
			}
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
			case *LetTupleStmt:
				walkE(d.Value)
			case *ReturnStmt:
				walkE(d.Value)
			case *ThrowStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			case *TryStmt:
				walkS(d.Body)
				walkS(d.CatchBody)
				walkS(d.Finally)
			}
		}
	}
	walkS(stmts)
}

// optPlaceRoot returns the variable at the root of a place expression
// (x, x.f, x[i], *x and combinations), or "".
func optPlaceRoot(e Expr) string {
	for {
		switch ex := e.(type) {
		case *VarExpr:
			return ex.Name
		case *FieldExpr:
			e = ex.Obj
		case *IndexExpr:
			e = ex.Obj
		case *UnaryExpr:
			if ex.Op != "*" {
				return ""
			}
			e = ex.Expr
		default:
			return ""
		}
	}
}

// optIsPlace reports whether e denotes addressable storage built only from
// variables, fields and derefs (so its C form is an lvalue free of side effects).
func optIsPlace(e Expr) bool {
	switch ex := e.(type) {
	case *VarExpr:
		return true
	case *FieldExpr:
		return optIsPlace(ex.Obj)
	case *UnaryExpr:
		return ex.Op == "*" && optIsPlace(ex.Expr)
	}
	return false
}

// optPure reports whether evaluating e twice is indistinguishable from
// evaluating it once (no calls, no assignments), so its C text may be repeated.
// optSimpleOperand reports a literal or a variable: evaluating it cannot
// fail or change anything.
func optSimpleOperand(e Expr) bool {
	switch e.(type) {
	case *IntLit, *FloatLit, *BoolLit, *StringLit, *VarExpr:
		return true
	}
	return false
}

// optSameSimple reports two simple operands that denote the same value.
func optSameSimple(a, b Expr) bool {
	switch x := a.(type) {
	case *VarExpr:
		y, ok := b.(*VarExpr)
		return ok && x.Name == y.Name
	case *IntLit:
		y, ok := b.(*IntLit)
		return ok && x.Val == y.Val
	case *StringLit:
		y, ok := b.(*StringLit)
		return ok && x.Val == y.Val
	}
	return false
}

// mapUpsert compiles the counting idiom `m[k] = (m[k] ?? d) op e` (m a
// map<K, int|float> variable; k, d, e literals or variables other than
// m; op + - *) with one hash probe instead of three. The new value is
// computed before anything is inserted, so an overflow leaves the map
// unchanged, as in the interpreter.
func (g *optCodegen) mapUpsert(ae *AssignExpr, tgt *IndexExpr, span Span) bool {
	if ae.Op != "=" || g.upsertNode != nil {
		return false
	}
	mv, ok := tgt.Obj.(*VarExpr)
	if !ok || !optSimpleOperand(tgt.Index) {
		return false
	}
	be, ok := ae.Value.(*BinaryExpr)
	if !ok || (be.Op != "+" && be.Op != "-" && be.Op != "*") {
		return false
	}
	co, ok := be.Left.(*BinaryExpr)
	if !ok || co.Op != "??" {
		return false
	}
	ie, ok := co.Left.(*IndexExpr)
	if !ok {
		return false
	}
	if iv, ok := ie.Obj.(*VarExpr); !ok || iv.Name != mv.Name || !optSameSimple(ie.Index, tgt.Index) {
		return false
	}
	for _, op := range []Expr{co.Right, be.Right} {
		if !optSimpleOperand(op) {
			return false
		}
		if v, ok := op.(*VarExpr); ok && v.Name == mv.Name {
			return false
		}
	}
	if v, ok := tgt.Index.(*VarExpr); ok && v.Name == mv.Name {
		return false
	}
	ot := g.refAwareType(tgt.Obj)
	isRef := ot != nil && ot.Kind == "ref"
	if isRef {
		ot = ot.Elem
	}
	if ot == nil || ot.Kind != "map" || ot.Val == nil || (ot.Val.Kind != "int" && ot.Val.Kind != "float") {
		return false
	}
	for _, op := range []Expr{co.Right, be.Right} {
		if t := g.typeOf(op); t == nil || t.Kind != ot.Val.Kind {
			return false
		}
	}
	mc := g.cType(ot, span)
	oc := g.genExpr(tgt.Obj)
	mapPtr := "(&" + oc + ")"
	if isRef {
		mapPtr = "(" + oc + ")"
	}
	kct := g.cType(g.mapKeyType(ot), span)
	kc := g.convertC(g.genExpr(tgt.Index), g.typeOf(tgt.Index), g.mapKeyType(ot), span)
	kt, found, slot := g.temp(), g.temp(), g.temp()
	g.emit(fmt.Sprintf("    { %s %s = %s; bool %s; int64_t %s = %s_slot(%s, %s, &%s);", kct, kt, kc, found, slot, mc, mapPtr, kt, found))
	dc := g.convertC(g.genExpr(co.Right), g.typeOf(co.Right), ot.Val, span)
	g.upsertNode = co
	g.upsertC = fmt.Sprintf("(%s ? %s->vals[%s] : (%s))", found, mapPtr, slot, dc)
	val := g.genExprAs(ae.Value, ot.Val, span)
	g.upsertNode, g.upsertC = nil, ""
	nv := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot.Val, span), nv, val))
	g.emit(fmt.Sprintf("    if (%s) %s->vals[%s] = %s; else %s_fill(%s, %s, %s, %s); }", found, mapPtr, slot, nv, mc, mapPtr, slot, kt, nv))
	return true
}

func optPure(e Expr) bool {
	switch ex := e.(type) {
	case *IntLit, *FloatLit, *BoolLit, *StringLit, *VarExpr:
		return true
	case *FieldExpr:
		return optPure(ex.Obj)
	case *IndexExpr:
		return optPure(ex.Obj) && optPure(ex.Index)
	case *UnaryExpr:
		return optPure(ex.Expr)
	case *BinaryExpr:
		return ex.Op != "??" && optPure(ex.Left) && optPure(ex.Right)
	}
	return false
}

// optMutatedVars lists (in first-use order) the variables that stmts may
// modify in place: assignment targets, method-call receivers and operands of
// & / &mut.
func optMutatedVars(stmts []Stmt) []string {
	seen := map[string]bool{}
	var out []string
	add := func(e Expr) {
		if n := optPlaceRoot(e); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	optWalkExprs(stmts, func(e Expr) {
		switch ex := e.(type) {
		case *AssignExpr:
			add(ex.Target)
		case *CallExpr:
			if fe, ok := ex.Fn.(*FieldExpr); ok {
				add(fe.Obj)
			}
		case *UnaryExpr:
			if ex.Op == "&" || ex.Op == "&mut" {
				add(ex.Expr)
			}
		}
	})
	return out
}

// cQuote renders s as a C string literal. Every byte that is not plain
// printable ASCII becomes a 3-digit octal escape, which (unlike \x) cannot
// absorb following characters; '?' is escaped to rule out trigraphs.
func (g *optCodegen) collectOptCaptures(stmts []Stmt, loopVar string) []string {
	seen := map[string]bool{}
	defined := map[string]bool{loopVar: true}
	var out []string
	var walkE func(Expr)
	var walkS func([]Stmt)
	walkE = func(e Expr) {
		if e == nil {
			return
		}
		switch ex := e.(type) {
		case *VarExpr:
			if !defined[ex.Name] && !seen[ex.Name] {
				// Direct functions stay reachable through the top scope;
				// a closure-valued variable (e.g. a fn-typed parameter
				// of the enclosing clone) must be captured by value.
				if v := g.lookupVar(ex.Name); v != nil && v.isMod == "" && (v.typ == nil || v.typ.Kind != "fn" || !v.isDirectFn) {
					seen[ex.Name] = true
					out = append(out, ex.Name)
				}
			}
		case *BinaryExpr:
			walkE(ex.Left)
			walkE(ex.Right)
		case *UnaryExpr:
			walkE(ex.Expr)
		case *CallExpr:
			walkE(ex.Fn)
			for _, a := range ex.Args {
				walkE(a)
			}
		case *IndexExpr:
			walkE(ex.Obj)
			walkE(ex.Index)
		case *FieldExpr:
			walkE(ex.Obj)
		case *AssignExpr:
			walkE(ex.Target)
			walkE(ex.Value)
		case *ListLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *TupleLit:
			for _, el := range ex.Elems {
				walkE(el)
			}
		case *IfExpr:
			walkE(ex.Cond)
			walkS(ex.Then)
			walkS(ex.Else)
		case *BlockExpr:
			walkS(ex.Stmts)
		case *MatchExpr:
			walkE(ex.Scr)
			for _, a := range ex.Arms {
				walkE(a.Guard)
				walkE(a.Body)
			}
		case *TryPropExpr:
			walkE(ex.Expr)
		case *RecvExpr:
			walkE(ex.Ch)
		case *SpawnExpr:
			walkS(ex.Body)
		}
	}
	walkS = func(list []Stmt) {
		for _, st := range list {
			switch d := st.(type) {
			case *ExprStmt:
				walkE(d.Expr)
			case *LetStmt:
				walkE(d.Value)
				defined[d.Name] = true
			case *LetTupleStmt:
				walkE(d.Value)
				for _, n := range d.Names {
					defined[n] = true
				}
			case *ReturnStmt:
				walkE(d.Value)
			case *WhileStmt:
				walkE(d.Cond)
				walkS(d.Body)
			case *ForStmt:
				walkE(d.Iter)
				defined[d.Var] = true
				walkS(d.Body)
			case *BlockStmt:
				walkS(d.Stmts)
			case *UnsafeStmt:
				walkS(d.Body)
			}
		}
	}
	walkS(stmts)
	return out
}

func (g *optCodegen) genParRange(d *ForStmt, lo, hi string, incl bool, span Span) {
	g.parSeq++
	id := g.parSeq
	ctxName := fmt.Sprintf("VParCtx_%d", id)
	fnName := fmt.Sprintf("v_par_worker_%d", id)

	caps := g.collectOptCaptures(d.Body, d.Var)
	var structFields []string
	structFields = append(structFields, "int64_t lo;", "int64_t hi;", "VStr err_msg;", "const char* err_kind;", "int err_flag;")
	capVars := make([]*optVar, len(caps))
	for i, name := range caps {
		v := g.lookupVar(name)
		capVars[i] = v
		structFields = append(structFields, fmt.Sprintf("%s %s;", g.cType(v.typ, span), cIdent(name)))
	}
	fmt.Fprintf(&g.fnDecls, "typedef struct { %s } %s;\nstatic void* %s(void* __arg);\n",
		strings.Join(structFields, " "), ctxName, fnName)

	// Generate worker body in isolated scope with captured variables
	var wb strings.Builder
	savedCur := g.cur
	savedScopes := g.scopes
	savedDrops := g.dropScopes
	savedFrames, savedLoops := g.tryFrames, g.loopTryBase
	savedGuarded := g.inGuardedFn
	savedTcoFn := g.tcoFnName
	savedHasDrops := g.fnHasDrops
	g.fnHasDrops = false
	g.tryFrames, g.loopTryBase = nil, nil
	g.inGuardedFn = false
	g.tcoFnName = ""
	g.cur = &wb
	// Keep top-level scope (functions & modules) + worker scope
	g.scopes = []map[string]*optVar{savedScopes[0], {}}
	g.dropScopes = [][]string{nil, nil}
	cn := cIdent(d.Var)
	if d.Var == "_" {
		cn = g.temp()
	}
	for i, name := range caps {
		v := capVars[i]
		g.emit(fmt.Sprintf("    %s %s = __ctx->%s;", g.cType(v.typ, span), cIdent(name), cIdent(name)))
		g.scopes[1][name] = &optVar{cName: cIdent(name), typ: v.typ}
	}
	g.emit(fmt.Sprintf("    for (int64_t %s = __ctx->lo; %s < __ctx->hi; %s++) {", cn, cn, cn))
	g.genLoopBody(d.Body, func() {
		if d.Var != "_" {
			g.defineVar(d.Var, &optVar{cName: cn, typ: tInt})
		}
	})
	g.emit("    }")
	g.cur = savedCur
	g.scopes = savedScopes
	g.dropScopes = savedDrops
	g.tryFrames, g.loopTryBase = savedFrames, savedLoops
	g.inGuardedFn = savedGuarded
	g.tcoFnName = savedTcoFn
	g.fnHasDrops = savedHasDrops

	// The worker installs its own try frame: a raise inside the body is
	// recorded into this chunk's ctx slot instead of exiting the process,
	// and the launcher re-raises it on the main thread after the join.
	fmt.Fprintf(&g.parDefs, "static void* %s(void* __arg) {\n    %s* __ctx = (%s*)__arg;\n    VTry __ptry; __ptry.prev = vrt_try_top; __ptry.call_depth = vrt_call_depth; vrt_try_top = &__ptry;\n    if (setjmp(__ptry.jb) == 0) {\n%s        vrt_try_top = __ptry.prev;\n        return NULL;\n    }\n    __ctx->err_msg = v_exc_msg; __ctx->err_kind = vrt_exc_kind; __ctx->err_flag = 1;\n    return NULL;\n}\n\n",
		fnName, ctxName, ctxName, wb.String())

	// Emit launcher at call site
	loT := g.temp()
	endT := g.temp()
	totT := g.temp()
	nwT := g.temp()
	chkT := g.temp()
	ctxsT := g.temp()
	thsT := g.temp()
	endExpr := hi
	if incl {
		endExpr = "(" + hi + " + 1LL)"
	}
	g.emit(fmt.Sprintf("    { int64_t %s = %s; int64_t %s = %s; int64_t %s = %s - %s;", loT, lo, endT, endExpr, totT, endT, loT))
	g.emit(fmt.Sprintf("      if (%s > 0) {", totT))
	g.emit(fmt.Sprintf("        long %s = v_par_num_threads(); if (%s > %s) %s = (long)%s;", nwT, nwT, totT, nwT, totT))
	g.emit(fmt.Sprintf("        int64_t %s = (%s + %s - 1) / %s;", chkT, totT, nwT, nwT))
	g.emit(fmt.Sprintf("        %s %s[64]; long %s = 0;", ctxName, ctxsT, thsT))
	g.emit(fmt.Sprintf("        for (long __w = 0; __w < %s; __w++) {", nwT))
	g.emit(fmt.Sprintf("            int64_t __a = %s + __w * %s; int64_t __b = __a + %s; if (__b > %s) __b = %s; if (__a >= __b) break;", loT, chkT, chkT, endT, endT))
	g.emit(fmt.Sprintf("            %s[%s].lo = __a; %s[%s].hi = __b; %s[%s].err_flag = 0;", ctxsT, thsT, ctxsT, thsT, ctxsT, thsT))
	for i, name := range caps {
		g.emit(fmt.Sprintf("            %s[%s].%s = %s;", ctxsT, thsT, cIdent(name), capVars[i].cName))
	}
	g.emit(fmt.Sprintf("            %s++;", thsT))
	g.emit("        }")
	g.emit(fmt.Sprintf("        v_par_run(%s, %s, sizeof(%s), %s);", fnName, ctxsT, ctxName, thsT))
	g.emit(fmt.Sprintf("        for (long __w = 0; __w < %s; __w++) { if (%s[__w].err_flag) vrt_raise(%s[__w].err_msg, %s[__w].err_kind); }", thsT, ctxsT, ctxsT, ctxsT))
	g.emit("      } }")
}

func (g *optCodegen) genIfStmt(ie *IfExpr) {
	if g.covStaticIf(ie) {
		return
	}
	if g.optCondIncrement(ie) {
		return
	}
	g.emit("    if (" + g.genCond(ie.Cond) + ") {")
	g.pushScope()
	for _, s := range ie.Then {
		g.genStmt(s)
	}
	g.popScope()
	if ie.Else != nil {
		g.emit("    } else {")
		g.pushScope()
		for _, s := range ie.Else {
			g.genStmt(s)
		}
		g.popScope()
	}
	g.emit("    }")
}

func (g *optCodegen) genAssign(ae *AssignExpr) {
	span := ae.GetSpan()
	switch tgt := ae.Target.(type) {
	case *VarExpr:
		v := g.lookupVar(tgt.Name)
		if v == nil {
			g.fail(span, "undefined variable %q", tgt.Name)
		}
		place := v.cName
		if v.boxed {
			place = "(*(" + v.cName + "))"
		}
		if ae.Op == "=" {
			g.emit(fmt.Sprintf("    %s = %s;", place, g.genExprAs(ae.Value, v.typ, span)))
			g.markMoved(ae.Value)
		} else {
			g.emitCompoundAssign(place, v.typ, ae, g.genExpr(ae.Value), span)
		}
	case *UnaryExpr:
		val := g.genExpr(ae.Value)
		if tgt.Op == "*" {
			rc := g.genExpr(tgt.Expr)
			tt := g.typeOf(tgt.Expr)
			if tt.Kind == "ref" {
				tt = tt.Elem
			}
			if ae.Op == "=" {
				g.emit(fmt.Sprintf("    (*(%s)) = %s;", rc, g.genExprAs(ae.Value, tt, span)))
			} else {
				g.emitCompoundAssign("(*("+rc+"))", tt, ae, val, span)
			}
			return
		}
	case *IndexExpr:
		if g.mapUpsert(ae, tgt, span) {
			return
		}
		val := g.genExpr(ae.Value)
		ot := g.refAwareType(tgt.Obj)
		oc := g.genExpr(tgt.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
			ot = ot.Elem
		}
		ic := g.genExpr(tgt.Index)
		if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "rawbuf" || ot.Kind == "fixedarray" {
			// Bounds-checked element place; evaluated exactly once via a pointer.
			if !optPure(tgt.Obj) {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot, span), tmp, oc))
				oc = tmp
			}
			elemT := optElemType(ot)
			val = g.optElemAssignValue(ae, ot, elemT, val, span)
			place := fmt.Sprintf("%s.data[%s]", oc, g.optIndexC(tgt, ot, oc, ic))
			if ot.Kind == "rawbuf" {
				g.emit(fmt.Sprintf("    v_check_raw_arena(%s);", oc))
			}
			if ae.Op == "=" {
				g.emit(fmt.Sprintf("    %s = %s;", place, val))
				return
			}
			pt := g.temp()
			g.emit(fmt.Sprintf("    { __typeof__(%s.data) %s = &%s;", oc, pt, place))
			g.emitCompoundAssign("(*"+pt+")", elemT, ae, val, span)
			g.emit("    }")
			return
		}
		if ot.Kind == "map" {
			mc := g.cType(ot, span)
			mapPtr := "&" + oc
			if g.typeOf(tgt.Obj).Kind == "ref" {
				mapPtr = g.genExpr(tgt.Obj)
			}
			kc := g.convertC(ic, g.typeOf(tgt.Index), g.mapKeyType(ot), span)
			if ae.Op == "=" {
				vc := g.genExprAs(ae.Value, ot.Val, span)
				g.emit(fmt.Sprintf("    %s_set(%s, %s, %s);", mc, mapPtr, kc, vc))
			} else {
				op := ae.Op[:len(ae.Op)-1]
				kt := g.temp()
				cur := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot.Key, span), kt, kc))
				if ot.Val != nil && (ot.Val.Kind == "int" || ot.Val.Kind == "float") {
					// The interpreter reads a missing key as none, and none <op> n is an error.
					rk := "int"
					if rvt := g.typeOf(ae.Value); rvt != nil && rvt.Kind == "float" {
						rk = "float"
					}
					g.emit(fmt.Sprintf("    if (__builtin_expect(!%s_has(*(%s), %s), 0)) vrt_rt_error(\"operator %s requires numbers, got none and %s\");", mc, mapPtr, kt, op, rk))
				}
				g.emit(fmt.Sprintf("    %s %s = %s_get(*(%s), %s, %s);", g.cType(ot.Val, span), cur, mc, mapPtr, kt, g.zeroC(ot.Val, span)))
				g.emit(fmt.Sprintf("    %s_set(%s, %s, %s);", mc, mapPtr, kt, g.arithC(op, cur, val, ot.Val, g.typeOf(ae.Value), ae.Value, span)))
			}
			return
		}
		if ot.Kind == "tuple" {
			g.emit("    vrt_rt_error(\"cannot assign index on tuple\");")
			return
		}
		g.fail(span, "index assignment on %s not supported in --opt", ot)
	case *FieldExpr:
		if ve, ok := tgt.Obj.(*VarExpr); ok && !g.opts.Freestanding {
			if v := g.lookupVar(ve.Name); v != nil && v.boxed {
				g.emit(fmt.Sprintf("    vrt_check_alive(%s, %s);", v.cName, cQuote(ae.GetSpan().String())))
			}
		}
		if ie, isIdx := tgt.Obj.(*IndexExpr); isIdx {
			if mt := g.covDeref(g.typeOf(ie.Obj)); mt.Kind == "map" {
				// m[k].f = v: copy the element out, mutate, set back
				// (a get result is not an assignable place in C).
				mc := g.cType(mt, span)
				moc := g.genExpr(ie.Obj)
				mapVal := moc
				mapPtr := "&" + moc
				if g.typeOf(ie.Obj).Kind == "ref" {
					mapVal = "(*(" + moc + "))"
					mapPtr = moc
				}
				kt := g.temp()
				et := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(g.mapKeyType(mt), span), kt, g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)))
				g.emit(fmt.Sprintf("    %s %s = %s_get_checked(%s, %s);", g.cType(mt.Val, span), et, mc, mapVal, kt))
				place := fmt.Sprintf("%s.%s", et, cIdent(tgt.Name))
				if ae.Op == "=" {
					g.emit(fmt.Sprintf("    %s = %s;", place, g.genExprAs(ae.Value, g.typeOf(tgt), span)))
				} else {
					g.emitCompoundAssign(place, g.typeOf(tgt), ae, g.genExpr(ae.Value), span)
				}
				g.emit(fmt.Sprintf("    %s_set(%s, %s, %s);", mc, mapPtr, kt, et))
				return
			}
		}
		ot := g.refAwareType(tgt.Obj)
		if ot.Kind == "iface" {
			g.ifaceFieldAssign(tgt, ae, ot, span)
			return
		}
		oc := g.genExpr(tgt.Obj)
		if ot.Kind == "ref" {
			ot = ot.Elem
			oc = "(*(" + oc + "))"
		}
		switch ot.Kind {
		case "int", "float", "bool", "string", "list", "array", "map", "rawbuf":
			// Field assignment on a scalar clone: evaluate the RHS,
			// then the interpreter's runtime error.
			vt2 := g.typeOf(tgt)
			var vc string
			if vt2 != nil && vt2.Kind != "any" && vt2.Kind != "void" {
				vc = g.genExprAs(ae.Value, vt2, span)
			} else {
				vc = g.genExpr(ae.Value)
			}
			g.emit(fmt.Sprintf("    { __typeof__(%s) __v = %s; (void)__v; }", vc, vc))
			g.emit(fmt.Sprintf("    vrt_rt_error(\"%s has no field '%s'\");", optTypeName(ot), tgt.Name))
			return
		}
		place := fmt.Sprintf("%s.%s", oc, cIdent(tgt.Name))
		if ae.Op == "=" {
			g.emit(fmt.Sprintf("    %s = %s;", place, g.genExprAs(ae.Value, g.typeOf(tgt), span)))
		} else if optPure(tgt.Obj) {
			g.emitCompoundAssign(place, g.typeOf(tgt), ae, g.genExpr(ae.Value), span)
		} else {
			pt := g.temp()
			g.emit(fmt.Sprintf("    { __typeof__(%s)* %s = &%s;", place, pt, place))
			g.emitCompoundAssign("(*"+pt+")", g.typeOf(tgt), ae, g.genExpr(ae.Value), span)
			g.emit("    }")
		}
	default:
		g.fail(span, "unsupported assignment target")
	}
}

// optElemType is the element type of an indexable container.
func optElemType(t *VType) *VType {
	switch t.Kind {
	case "fixedarray":
		if t.Elem != nil {
			return t.Elem
		}
	case "list":
		if t.Elem != nil {
			return t.Elem
		}
	case "array":
		if t.Name == "f64" {
			return tFloat
		}
	}
	return tInt
}

// optIdxKind selects the runtime's out-of-range message (list / array / bytes).
func optIdxKind(t *VType) int {
	switch t.Kind {
	case "array":
		return 1
	case "rawbuf":
		return 2
	}
	return 0
}

// emitCompoundAssign emits `place op= val` (place must be a side-effect-free
// C lvalue) with the same defined semantics as the binary operator.
func (g *optCodegen) emitCompoundAssign(place string, placeT *VType, ae *AssignExpr, val string, span Span) {
	op := strings.TrimSuffix(ae.Op, "=")
	vt := g.typeOf(ae.Value)
	if placeT != nil && placeT.Kind == "string" && op == "+" {
		g.emit(fmt.Sprintf("    %s = v_str_concat(%s, %s);", place, place, val))
		return
	}
	if placeT != nil && placeT.Kind == "list" && op == "+" {
		ct := g.cType(placeT, span)
		rtmp := g.temp()
		idx := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", ct, rtmp, val))
		g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) %s_push(&(%s), %s.data[%s]);", idx, idx, rtmp, idx, ct, place, rtmp, idx))
		return
	}
	if placeT != nil && placeT.Kind == "int" && vt != nil && vt.Kind == "int" {
		g.emit(fmt.Sprintf("    %s = %s;", place, g.arithC(op, place, val, placeT, vt, ae.Value, span)))
		return
	}
	if (placeT != nil && optIsBigDecKind(placeT.Kind)) || (vt != nil && optIsBigDecKind(vt.Kind)) {
		if c, ok := g.bigArithC(op, place, val, placeT, vt, ae.Value, span); ok {
			g.emit(fmt.Sprintf("    %s = %s;", place, c))
			return
		}
	}
	switch op {
	case "+", "-", "*", "/":
		g.emit(fmt.Sprintf("    %s %s= %s;", place, op, val))
	default:
		g.emit(fmt.Sprintf("    %s = %s;", place, g.arithC(op, place, val, placeT, vt, ae.Value, span)))
	}
}

// optIntConst returns the value of an integer literal (optionally negated).
func optIntConst(e Expr) (int64, bool) {
	switch ex := e.(type) {
	case *IntLit:
		return ex.Val, true
	case *UnaryExpr:
		if ex.Op == "-" {
			if v, ok := optIntConst(ex.Expr); ok {
				return -v, true
			}
		}
	}
	return 0, false
}

// arithC emits lc <op> rc for arithmetic / bitwise operators with fully
// defined behaviour: + - * wrap (the C is compiled with -fwrapv), / and % by
// zero raise a catchable error, INT64_MIN / -1 wraps, shifts by >= 64 or by a
// negative count behave like the interpreter. rightE (may be nil) is the
// right operand's AST, used to skip checks for safe literal operands.
func (g *optCodegen) arithC(op, lc, rc string, lt, rt *VType, rightE Expr, span Span) string {
	if c, ok := g.bigArithC(op, lc, rc, lt, rt, rightE, span); ok {
		return c
	}
	// Only reject operands that are definitely not numbers; unresolved (any /
	// type-variable) operands are left to the C compiler as before.
	isNum := func(t *VType) bool {
		if t == nil {
			return true
		}
		switch t.Kind {
		case "list", "array", "map", "struct", "enum", "tuple", "option", "result", "fn", "string", "none", "rawbuf", "arena":
			return false
		}
		return true
	}
	isFloat := (lt != nil && lt.Kind == "float") || (rt != nil && rt.Kind == "float")
	cv, isConst := int64(0), false
	if rightE != nil {
		cv, isConst = optIntConst(rightE)
	}
	switch op {
	case "+", "-", "*", "/", "%":
		if !isNum(lt) || !isNum(rt) {
			g.fail(span, "operator %s requires numbers, got %s and %s", op, lt, rt)
		}
		if isFloat {
			if op == "%" {
				return fmt.Sprintf("fmod((double)(%s), (double)(%s))", lc, rc)
			}
			return fmt.Sprintf("((double)(%s) %s (double)(%s))", lc, op, rc)
		}
		if op == "/" || op == "%" {
			if isConst && cv != 0 && cv != -1 {
				return fmt.Sprintf("((%s) %s (%s))", lc, op, rc)
			}
			if op == "/" {
				return fmt.Sprintf("vrt_idiv(%s, %s)", lc, rc)
			}
			return fmt.Sprintf("vrt_imod(%s, %s)", lc, rc)
		}
		switch op {
		case "+":
			return fmt.Sprintf("vrt_iadd(%s, %s)", lc, rc)
		case "-":
			return fmt.Sprintf("vrt_isub(%s, %s)", lc, rc)
		case "*":
			return fmt.Sprintf("vrt_imul(%s, %s)", lc, rc)
		}
		return fmt.Sprintf("((%s) %s (%s))", lc, op, rc)
	case "**":
		if lt != nil && rt != nil && lt.Kind == "int" && rt.Kind == "int" {
			if isConst && cv < 0 {
				return fmt.Sprintf("pow((double)(%s), (double)(%s))", lc, rc)
			}
			if isConst {
				return fmt.Sprintf("v_ipow(%s, %s)", lc, rc)
			}
			// Sign unknown: a negative exponent yields a float at run
			// time, like the interpreter. v_pow_dyn returns double;
			// int contexts truncate via the usual C conversion.
			return fmt.Sprintf("v_pow_dyn(%s, %s)", lc, rc)
		}
		return fmt.Sprintf("pow((double)(%s), (double)(%s))", lc, rc)
	case "&", "|", "^":
		return fmt.Sprintf("((%s) %s (%s))", lc, op, rc)
	case "<<":
		if isConst && cv >= 0 && cv < 64 {
			return fmt.Sprintf("((int64_t)((uint64_t)(%s) << %d))", lc, cv)
		}
		return fmt.Sprintf("vrt_shl(%s, %s)", lc, rc)
	case ">>":
		if isConst && cv >= 0 && cv < 64 {
			return fmt.Sprintf("((int64_t)(%s) >> %d)", lc, cv)
		}
		return fmt.Sprintf("vrt_shr(%s, %s)", lc, rc)
	}
	g.fail(span, "operator %q not supported in --opt", op)
	return "0"
}

func (g *optCodegen) genCond(e Expr) string {
	if c, ok := g.optDataCond(e); ok {
		return c
	}
	if ie, mt := g.optMapIndexExpr(e); mt != nil {
		span := e.GetSpan()
		mc := g.cType(mt, span)
		oc := g.genExpr(ie.Obj)
		if g.typeOf(ie.Obj).Kind == "ref" {
			oc = "(*(" + oc + "))"
		}
		kc := g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)
		mTmp, kTmp := g.temp(), g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", mc, mTmp, oc, g.cType(g.mapKeyType(mt), span), kTmp, kc))
		hasExpr := fmt.Sprintf("%s_has(%s, %s)", mc, mTmp, kTmp)
		if mt.Val != nil && mt.Val.Kind == "bool" {
			return fmt.Sprintf("(%s && %s_get(%s, %s, false))", hasExpr, mc, mTmp, kTmp)
		}
		if mt.Val != nil && (mt.Val.Kind == "int" || mt.Val.Kind == "float") {
			return fmt.Sprintf("(%s && %s_get(%s, %s, 0) != 0)", hasExpr, mc, mTmp, kTmp)
		}
		if mt.Val != nil && mt.Val.Kind == "option" {
			return fmt.Sprintf("(%s && %s_get(%s, %s, %s).some)", hasExpr, mc, mTmp, kTmp, g.zeroC(mt.Val, span))
		}
		return hasExpr
	}
	t := g.typeOf(e)
	c := g.genExpr(e)
	if t.Kind == "bool" {
		return c
	}
	if t.Kind == "int" || t.Kind == "float" {
		return "(" + c + " != 0)"
	}
	if t.Kind == "bigint" {
		g.bigNeed(e.GetSpan())
		return "(!vb_is_zero(" + c + "))"
	}
	if t.Kind == "decimal" {
		g.bigNeed(e.GetSpan())
		return "(!vd_is_zero(" + c + "))"
	}
	if t.Kind == "option" {
		return "(" + c + ").some"
	}
	// truthy() semantics for the remaining kinds (see value.go).
	switch t.Kind {
	case "none":
		return "false"
	case "string":
		return "(" + c + ".len != 0)"
	case "list", "array", "map", "set":
		return "(" + c + ".len != 0)"
	case "struct", "tuple", "enum", "iface":
		return "true"
	}
	return c
}

func (g *optCodegen) eqExpr(lc, rc string, t *VType, span Span) string {
	t = g.genEqType(t, span)
	switch t.Kind {
	case "int", "float", "bool", "cptr":
		return "(" + lc + " == " + rc + ")"
	case "string":
		return "v_str_eq(" + lc + ", " + rc + ")"
	case "bigint":
		g.bigNeed(span)
		return "(vb_cmp(" + lc + ", " + rc + ") == 0)"
	case "decimal":
		g.bigNeed(span)
		return "(vd_cmp(" + lc + ", " + rc + ") == 0)"
	case "json":
		return "vj_eq(" + lc + ", " + rc + ")"
	case "enum":
		return fmt.Sprintf("v_eq_E_%s(%s, %s)", t.Name, lc, rc)
	case "tuple":
		parts := make([]string, len(t.Params))
		for i, p := range t.Params {
			parts[i] = g.eqExpr(fmt.Sprintf("%s.f%d", lc, i), fmt.Sprintf("%s.f%d", rc, i), p, span)
		}
		return "(" + strings.Join(parts, " && ") + ")"
	}
	if c, ok := g.covEq(lc, rc, t, span); ok {
		return c
	}
	g.fail(span, "equality on %s not yet supported in --opt", t)
	return "false"
}

func (g *optCodegen) genExpr(e Expr) string {
	if c, ok := g.optDataExpr(e); ok {
		return c
	}
	span := e.GetSpan()
	if c, ok := g.sysGenExpr(e); ok {
		return c
	}
	switch ex := e.(type) {
	case *IntLit:
		return strconv.FormatInt(ex.Val, 10) + "LL"
	case *FloatLit:
		s := strconv.FormatFloat(ex.Val, 'g', 17, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	case *BoolLit:
		if ex.Val {
			return "true"
		}
		return "false"
	case *StringLit:
		return fmt.Sprintf("v_str_lit(%s, %dLL)", cQuote(ex.Val), len(ex.Val))
	case *NilLit:
		return fmt.Sprintf("(%s){.some = false}", g.cType(optionOf(tInt), span))
	case *VarExpr:
		v := g.lookupVar(ex.Name)
		if v == nil {
			g.fail(span, "undefined variable %q", ex.Name)
		}
		if v.isDirectFn {
			return g.fnThunk(v, span)
		}
		code := v.cName
		if v.boxed {
			if !g.opts.Freestanding {
				// Whole-variable reads report no span, like the interpreter.
				g.emit(fmt.Sprintf("    vrt_check_alive(%s, \"\");", v.cName))
			}
			code = fmt.Sprintf("(*(%s))", v.cName)
		}
		if nc, ok := g.optNarrowedVar(ex, v, code); ok {
			return nc
		}
		return code
	case *ListLit:
		lt := g.typeOf(ex)
		ct := g.cType(lt, span)
		if len(ex.Elems) == 0 {
			return ct + "_new()"
		}
		if lt.Elem != nil && lt.Elem.Kind != "any" {
			mixed := false
			for _, el := range ex.Elems {
				if et := g.typeOf(el); et != nil && !optConvOK(et, lt.Elem) {
					mixed = true
					break
				}
			}
			if mixed {
				if g.opts.Freestanding {
					g.fail(span, "mixed-type list literal is not supported in --freestanding mode")
				}
				g.dataInit()
				jct := g.cType(listOf(tAny), span)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s_new();", jct, tmp, jct))
				for _, el := range ex.Elems {
					g.emit(fmt.Sprintf("    %s_push(&%s, %s);", jct, tmp, g.genExprAs(el, tJSON, span)))
				}
				return tmp
			}
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
		for _, el := range ex.Elems {
			ec := g.genFnArgFor(el, lt.Elem, span)
			if lt.Elem != nil && lt.Elem.Kind == "bool" {
				ec = "(uint8_t)(" + ec + ")"
			}
			g.emit(fmt.Sprintf("    %s_push(&%s, %s);", ct, tmp, ec))
		}
		return tmp
	case *TupleLit:
		tt := g.typeOf(ex)
		ct := g.cType(tt, span)
		parts := make([]string, len(ex.Elems))
		for i, el := range ex.Elems {
			parts[i] = fmt.Sprintf(".f%d = %s", i, g.genExpr(el))
		}
		return fmt.Sprintf("(%s){%s}", ct, strings.Join(parts, ", "))
	case *DictLit:
		mt := g.typeOf(ex)
		mc := g.cType(mt, span)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s_new();", mc, tmp, mc))
		for i := range ex.Keys {
			kc := g.convertC(g.genExpr(ex.Keys[i]), g.typeOf(ex.Keys[i]), g.mapKeyType(mt), span)
			vc := g.convertC(g.genExpr(ex.Values[i]), g.typeOf(ex.Values[i]), mt.Val, span)
			g.emit(fmt.Sprintf("    %s_set(&%s, %s, %s);", mc, tmp, kc, vc))
		}
		return tmp
	case *FnExpr:
		return g.genLambda(ex, span)
	case *UnaryExpr:
		if ex.Op == "&" || ex.Op == "&mut" {
			ec := g.genExpr(ex.Expr)
			return "(&(" + ec + "))"
		}
		ec := g.genExpr(ex.Expr)
		switch ex.Op {
		case "*":
			return "(*(" + ec + "))"
		case "-":
			if at := g.typeOf(ex.Expr); at != nil && at.Kind == "int" {
				if _, isLit := ex.Expr.(*IntLit); isLit {
					return "(-(" + ec + "))"
				}
				return fmt.Sprintf("vrt_ineg(%s)", ec)
			}
			if at := g.covDeref(g.typeOf(ex.Expr)); at != nil && optIsBigDecKind(at.Kind) {
				g.bigNeed(span)
				ec = g.covDerefCode(ec, g.typeOf(ex.Expr))
				if at.Kind == "decimal" {
					return fmt.Sprintf("vd_neg(%s)", ec)
				}
				return fmt.Sprintf("vb_neg(%s)", ec)
			}
			return "(-(" + ec + "))"
		case "!":
			return "(!(" + g.genCond(ex.Expr) + "))"
		case "~":
			if at := g.covDeref(g.typeOf(ex.Expr)); at != nil && optIsBigDecKind(at.Kind) {
				g.bigNeed(span)
				g.emit(fmt.Sprintf("    (void)(%s);", ec))
				msg := fmt.Sprintf("operator ~ requires an int operand, got %s", optTypeName(at))
				g.emit(fmt.Sprintf("    vrt_rt_error(%s);", cQuote(msg)))
				return g.zeroC(at, span)
			}
			return "(~(" + ec + "))"
		}
	case *BinaryExpr:
		return g.genBinary(ex, span)
	case *AssignExpr:
		g.genAssign(ex)
		return g.genExpr(ex.Target)
	case *IndexExpr:
		if ve, ok := ex.Obj.(*VarExpr); ok && !g.opts.Freestanding {
			if v := g.lookupVar(ve.Name); v != nil && v.boxed {
				g.emit(fmt.Sprintf("    vrt_check_alive(%s, %s);", v.cName, cQuote(ex.GetSpan().String())))
			}
		}
		ot := g.typeOf(ex.Obj)
		oc := g.genExpr(ex.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
			ot = ot.Elem
		}
		ic := g.genExpr(ex.Index)
		if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "string" || ot.Kind == "rawbuf" {
			it := g.typeOf(ex.Index)
			if it != nil && it.Kind == "ref" {
				it = it.Elem
			}
			if it != nil && it.Kind != "int" && it.Kind != "any" && it.Kind != "typevar" {
				// Dynamic index of the wrong type: a runtime error like
				// the interpreter (reachable through any-typed clones).
				g.emit(fmt.Sprintf("    vrt_rt_error(\"%s index must be int, got %s\");", ot.Kind, optTypeName(it)))
				if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
					return g.zeroC(zt, span)
				}
				return "0"
			}
		}
		if ps := g.covPosSet(ex.GetSpan()); ps != "" {
			g.emit("    " + ps)
		}
		if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "rawbuf" || ot.Kind == "fixedarray" {
			// The container's C text is used twice (data + len); copy it to a
			// temporary first unless repeating it is free of side effects.
			if !optPure(ex.Obj) {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot, span), tmp, oc))
				oc = tmp
			}
			acc := fmt.Sprintf("(%s.data[%s])", oc, g.optIndexC(ex, ot, oc, ic))
			if ot.Kind == "rawbuf" {
				return fmt.Sprintf("(v_check_raw_arena(%s), (int64_t)%s)", oc, acc)
			}
			if ot.Kind == "list" && ot.Elem != nil && ot.Elem.Kind == "bool" {
				return "(" + acc + " != 0)"
			}
			return acc
		}
		if ot.Kind == "string" {
			return fmt.Sprintf("vrt_str_at(%s, %s)", oc, ic)
		}
		if ot.Kind == "rawptr" {
			if !optPure(ex.Obj) {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    VRawPtr %s = %s;", tmp, oc))
				oc = tmp
			}
			return fmt.Sprintf("v_rawptr_get_u8((VRawPtr){%s.buf, %s.off + (%s)})", oc, oc, ic)
		}
		if ot.Kind == "map" {
			mc := g.cType(ot, span)
			kc := g.convertC(ic, g.typeOf(ex.Index), g.mapKeyType(ot), span)
			if ot.Val != nil && ot.Val.Kind == "option" {
				return fmt.Sprintf("%s_get(%s, %s, %s)", mc, oc, kc, g.zeroC(ot.Val, span))
			}
			return fmt.Sprintf("%s_get_checked(%s, %s)", mc, oc, kc)
		}
		if ot.Kind == "tuple" {
			// The interpreter rejects indexing a tuple outright (elements
			// are reached with .0/.1); reachable here through a clone
			// whose any parameter was specialized to a tuple type.
			g.emit("    vrt_rt_error(\"cannot index tuple\");")
			if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
				return g.zeroC(zt, span)
			}
			if !g.opts.Freestanding {
				g.dataInit()
				return g.zeroC(tJSON, span)
			}
			return "0"
		}
		g.fail(span, "indexing %s not yet supported in --opt", ot)
	case *SliceExpr:
		ot := g.typeOf(ex.Obj)
		oc := g.genExpr(ex.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
			ot = ot.Elem
		}
		loC, hasLo := "0LL", "false"
		if ex.Lo != nil {
			loC = g.genExpr(ex.Lo)
			hasLo = "true"
		}
		hiC, hasHi := "0LL", "false"
		if ex.Hi != nil {
			hiC = g.genExpr(ex.Hi)
			hasHi = "true"
		}
		if ot.Kind == "string" {
			return fmt.Sprintf("vrt_str_slice(%s, %s, %s, %s, %s)", oc, loC, hiC, hasLo, hasHi)
		}
		if ot.Kind == "list" || ot.Kind == "array" {
			ct := g.cType(ot, span)
			return fmt.Sprintf("%s_slice(%s, %s, %s, %s, %s)", ct, oc, loC, hiC, hasLo, hasHi)
		}
		if ot.Kind == "rawbuf" {
			return fmt.Sprintf("v_raw_slice(%s, %s, %s, %s, %s)", oc, loC, hiC, hasLo, hasHi)
		}
		if ot.Kind == "tuple" {
			g.emit("    vrt_rt_error(\"cannot index tuple\");")
			if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
				return g.zeroC(zt, span)
			}
			if !g.opts.Freestanding {
				g.dataInit()
				return g.zeroC(tJSON, span)
			}
			return "0"
		}
		g.fail(span, "slicing %s is not yet supported in --opt", ot)
	case *FieldExpr:
		return g.genField(ex, span)
	case *CallExpr:
		code := g.genCall(ex, span)
		// Record the call-site span for user-function calls (direct,
		// generic, method and function-valued) so a callee depth-guard
		// overflow reports it like the interpreter. Builtin calls keep the
		// statement position; statement-shaped results (assert) are never
		// wrapped.
		if !strings.HasPrefix(code, "if (") && g.covIsUserCall(ex) {
			code = g.covCallPosWrap(code, span)
		}
		return code
	case *IfExpr:
		rt := g.typeOf(ex)
		if rt.Kind == "void" {
			g.genIfStmt(ex)
			return ""
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, g.zeroC(rt, span)))
		if g.covStaticIfValue(ex, tmp, rt) {
			return tmp
		}
		g.emit("    if (" + g.genCond(ex.Cond) + ") {")
		g.pushScope()
		g.genStmtsAssign(ex.Then, tmp, rt)
		g.popScope()
		if ex.Else != nil {
			g.emit("    } else {")
			g.pushScope()
			g.genStmtsAssign(ex.Else, tmp, rt)
			g.popScope()
		}
		g.emit("    }")
		return tmp
	case *BlockExpr:
		rt := g.typeOf(ex)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, g.zeroC(rt, span)))
		g.emit("    {")
		g.pushScope()
		g.genStmtsAssign(ex.Stmts, tmp, rt)
		g.popScope()
		g.emit("    }")
		return tmp
	case *MatchExpr:
		return g.genMatch(ex, span)
	case *SpawnExpr:
		return g.genSpawn(ex, false)
	case *RecvExpr:
		return g.genRecv(ex, span)
	case *TryPropExpr:
		et := g.typeOf(ex.Expr)
		resT := g.typeOf(ex)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(et, span), tmp, g.genExpr(ex.Expr)))
		if et.Kind == "result" {
			g.emit(fmt.Sprintf("    if (!%s.ok) {", tmp))
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
			if g.inGuardedFn {
				g.emit("        vrt_call_depth--;")
			}
			retC := g.cType(g.retType, span)
			g.emit(fmt.Sprintf("        return (%s){.ok = false, .err_val = %s.err_val};", retC, tmp))
			g.emit("    }")
			_ = resT
			return tmp + ".ok_val"
		}
		if et.Kind == "option" {
			g.emit(fmt.Sprintf("    if (!%s.some) {", tmp))
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
			if g.inGuardedFn {
				g.emit("        vrt_call_depth--;")
			}
			retC := g.cType(g.retType, span)
			g.emit(fmt.Sprintf("        return (%s){.some = false};", retC))
			g.emit("    }")
			return tmp + ".val"
		}
		g.fail(span, "operator '?' requires Result or Option")
	default:
		g.fail(span, "expression %T is not yet supported in --opt (use --native)", e)
	}
	return "0"
}

// genExprAs generates e converted to the expected type want. Empty list / map
// literals carry no element type of their own and take it from want.
func (g *optCodegen) genExprAs(e Expr, want *VType, span Span) string {
	g.genSetWant(e, want)
	if want != nil && want.Kind == "fn" {
		if ve, ok := e.(*VarExpr); ok && g.lookupVar(ve.Name) == nil {
			if c, ok := g.genBuiltinFnValue(ve.Name, want, span); ok {
				return c
			}
		}
	}
	if want != nil {
		switch lit := e.(type) {
		case *ListLit:
			if len(lit.Elems) == 0 && (want.Kind == "list" || want.Kind == "array") {
				return g.cType(want, span) + "_new()"
			}
			if want.Kind == "list" && want.Elem != nil && want.Elem.Kind == "iface" && len(lit.Elems) > 0 {
				ct := g.cType(want, span)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
				for _, el := range lit.Elems {
					g.emit(fmt.Sprintf("    %s_push(&%s, %s);", ct, tmp, g.genExprAs(el, want.Elem, span)))
				}
				return tmp
			}
			if lt := g.typeOf(lit); want.Kind == "list" && want.Elem != nil && lt.Kind == "list" && (lt.Elem == nil || lt.Elem.Kind == "any" || lt.Elem.Kind == "typevar") && len(lit.Elems) > 0 {
				// Elements take the expected element type (e.g. the
				// Tree<int> inside [Tree.Leaf(1), Tree.Node([])]).
				ct := g.cType(want, span)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
				for _, el := range lit.Elems {
					g.emit(fmt.Sprintf("    %s_push(&%s, %s);", ct, tmp, g.genExprAs(el, want.Elem, span)))
				}
				return tmp
			}
			if lt := g.typeOf(lit); want.Kind == "list" && want.Elem != nil && want.Elem.Kind == "option" && lt.Kind == "list" && (lt.Elem == nil || lt.Elem.Kind != "option") {
				// [1, none, 3] as list<int?>: build the option list directly
				ct := g.cType(want, span)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
				for _, el := range lit.Elems {
					g.emit(fmt.Sprintf("    %s_push(&%s, %s);", ct, tmp, g.genExprAs(el, want.Elem, span)))
				}
				return tmp
			}
		case *DictLit:
			if len(lit.Keys) == 0 && want.Kind == "map" {
				return g.cType(want, span) + "_new()"
			}
		}
		if want.Kind == "option" {
			if ie, mt := g.optMapIndexExpr(e); mt != nil && (mt.Val == nil || mt.Val.Kind != "option") {
				mc := g.cType(mt, span)
				oc := g.genExpr(ie.Obj)
				if g.typeOf(ie.Obj).Kind == "ref" {
					oc = "(*(" + oc + "))"
				}
				kc := g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)
				mTmp, kTmp, rTmp := g.temp(), g.temp(), g.temp()
				optC := g.cType(want, span)
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s; %s %s = {.some = false};", mc, mTmp, oc, g.cType(g.mapKeyType(mt), span), kTmp, kc, optC, rTmp))
				g.emit(fmt.Sprintf("    if (%s_has(%s, %s)) { %s.some = true; %s.val = %s; }", mc, mTmp, kTmp, rTmp, rTmp, g.convertC(fmt.Sprintf("%s_get(%s, %s, %s)", mc, mTmp, kTmp, g.zeroC(mt.Val, span)), mt.Val, want.Elem, span)))
				return rTmp
			}
		}
	}
	code := g.genExpr(e)
	from := g.typeOf(e)
	// A method's `self` is recorded by the checker as the struct value
	// type, but its C representation is a pointer (S_T* v_self): converting
	// it to the value type must dereference (`let mut c: C = self`).
	if ve, ok := e.(*VarExpr); ok && want != nil {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "ref" && !v.boxed {
			from = v.typ
		}
	}
	// A lambda literal was already specialized by genLambda to the wanted
	// signature (genSetWant above), so its code already has the wanted C
	// type even when the checker's recorded signature differs (any return).
	// Not when the lambda declares its own return type: genLambda honors
	// that over the want, leaving the adapter below to re-sign.
	fe2, isLam := e.(*FnExpr)
	lamWant := isLam && fe2.RetType == nil && want != nil && want.Ret != nil && want.Ret.Kind != "any" && want.Ret.Kind != "typevar"
	if want != nil && !lamWant && want.Kind == "fn" && from != nil && from.Kind == "fn" && len(want.Params) == len(from.Params) {
		wantC := g.cType(want, span)
		fromC := g.cType(from, span)
		if wantC != fromC {
			// Re-sign the function pointer (e.g. fn(int) -> int used
			// where fn(int) is expected; the extra return value is
			// discarded by the caller convention).
			tmp := g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s;", fromC, tmp, code))
			retC := "void"
			if want.Ret != nil && want.Ret.Kind != "void" {
				retC = g.cType(want.Ret, span)
			}
			var pCs []string
			for _, pt := range want.Params {
				pCs = append(pCs, g.cType(pt, span))
			}
			plist := "void*"
			if len(pCs) > 0 {
				plist = "void*, " + strings.Join(pCs, ", ")
			}
			return fmt.Sprintf("((%s){(%s (*)(%s))%s.fn, %s.env})", wantC, retC, plist, tmp, tmp)
		}
	}
	return g.convertC(code, from, want, span)
}

func (g *optCodegen) genStmtsAssign(stmts []Stmt, target string, targetT *VType) {
	if len(stmts) == 0 {
		return
	}
	for _, s := range stmts[:len(stmts)-1] {
		g.genStmt(s)
	}
	last := stmts[len(stmts)-1]
	if es, ok := last.(*ExprStmt); ok && targetT.Kind != "void" {
		v := g.genExprAs(es.Expr, targetT, es.GetSpan())
		g.emit(fmt.Sprintf("        %s = %s;", target, v))
		return
	}
	g.genStmt(last)
}

func (g *optCodegen) genBinary(ex *BinaryExpr, span Span) string {
	if ex.Op == "<-" {
		return g.genSend(ex, span)
	}
	if c, ok := g.covBinary(ex, span); ok {
		return c
	}
	lt := g.typeOf(ex.Left)
	rt := g.typeOf(ex.Right)
	if ex.Op == "==" || ex.Op == "!=" {
		_, nilL := ex.Left.(*NilLit)
		_, nilR := ex.Right.(*NilLit)
		if nilL || nilR {
			other := ex.Right
			ot := rt
			if nilR {
				other = ex.Left
				ot = lt
			}
			if ie, mt := g.optMapIndexExpr(other); mt != nil {
				mc := g.cType(mt, span)
				oc := g.genExpr(ie.Obj)
				if g.typeOf(ie.Obj).Kind == "ref" {
					oc = "(*(" + oc + "))"
				}
				kc := g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)
				mTmp, kTmp := g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", mc, mTmp, oc, g.cType(g.mapKeyType(mt), span), kTmp, kc))
				isNone := fmt.Sprintf("(!%s_has(%s, %s))", mc, mTmp, kTmp)
				if mt.Val != nil && mt.Val.Kind == "option" {
					isNone = fmt.Sprintf("(!%s_has(%s, %s) || !%s_get(%s, %s, %s).some)", mc, mTmp, kTmp, mc, mTmp, kTmp, g.zeroC(mt.Val, span))
				}
				if ex.Op == "==" {
					return isNone
				}
				return "(!" + isNone + ")"
			}
			if ot != nil && ot.Kind == "option" {
				cond := "(!(" + g.genExpr(other) + ").some)"
				if ex.Op == "==" {
					return cond
				}
				return "(!" + cond + ")"
			}
			if ot != nil && ot.Kind == "none" {
				if ex.Op == "==" {
					return "true"
				}
				return "false"
			}
		}
	}
	// Fast-path string interpolation: "prefix" + __vanta_str(intExpr) -> v_str_fmt_si!
	if ex.Op == "+" && lt.Kind == "string" && rt.Kind == "string" {
		if sl, ok := ex.Left.(*StringLit); ok {
			if ce, ok2 := ex.Right.(*CallExpr); ok2 {
				if ve, ok3 := ce.Fn.(*VarExpr); ok3 && ve.Name == "__vanta_str" && len(ce.Args) == 1 && g.typeOf(ce.Args[0]).Kind == "int" {
					return fmt.Sprintf("v_str_fmt_si(%s, %dLL, %s)", cQuote(sl.Val), len(sl.Val), g.genExpr(ce.Args[0]))
				}
			}
		}
		return fmt.Sprintf("v_str_concat(%s, %s)", g.genExpr(ex.Left), g.genExpr(ex.Right))
	}
	if ex.Op == "+" && lt.Kind == "list" && rt.Kind == "list" {
		ct := g.cType(lt, span)
		lc := g.genExpr(ex.Left)
		if !optPure(ex.Left) {
			lc = g.covTmp(lt, lc, span)
		}
		rc := g.genExprAs(ex.Right, lt, span)
		if !optPure(ex.Right) {
			rc = g.covTmp(lt, rc, span)
		}
		tmp := g.temp()
		idx := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s_slice(%s, 0, 0, false, false);", ct, tmp, ct, lc))
		g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) %s_push(&%s, %s.data[%s]);", idx, idx, rc, idx, ct, tmp, rc, idx))
		return tmp
	}
	if ex.Op == "??" {
		if ex == g.upsertNode {
			return g.upsertC
		}
		// m[k] ?? d on a typed map: the default applies when the key is absent.
		if ie, ok := ex.Left.(*IndexExpr); ok {
			mt := g.typeOf(ie.Obj)
			moc := g.genExpr(ie.Obj)
			if mt.Kind == "ref" {
				moc = "(*(" + moc + "))"
				mt = mt.Elem
			}
			if mt.Kind == "map" {
				mc := g.cType(mt, span)
				mTmp, kTmp := g.temp(), g.temp()
				kc := g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", mc, mTmp, moc, g.cType(g.mapKeyType(mt), span), kTmp, kc))
				if mt.Val != nil && mt.Val.Kind == "option" {
					// map<K, V?>: the default also applies to a stored none
					oTmp := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s_has(%s, %s) ? %s_get(%s, %s, %s) : %s;", g.cType(mt.Val, span), oTmp, mc, mTmp, kTmp, mc, mTmp, kTmp, g.zeroC(mt.Val, span), g.zeroC(mt.Val, span)))
					return fmt.Sprintf("(%s.some ? %s.val : (%s))", oTmp, oTmp, g.genExprAs(ex.Right, mt.Val.Elem, span))
				}
				dc := g.convertC(g.genExpr(ex.Right), rt, mt.Val, span)
				if optSimpleOperand(ex.Right) {
					// A literal or variable default is safe to evaluate
					// eagerly: one probe instead of has + get.
					return fmt.Sprintf("%s_get(%s, %s, %s)", mc, mTmp, kTmp, dc)
				}
				return fmt.Sprintf("(%s_has(%s, %s) ? %s_get(%s, %s, %s) : (%s))", mc, mTmp, kTmp, mc, mTmp, kTmp, g.zeroC(mt.Val, span), dc)
			}
		}
		if lt.Kind != "option" {
			if lt.Kind == "none" {
				return g.genExpr(ex.Right)
			}
			// A non-optional value is never none: the default is unreachable.
			return g.genExpr(ex.Left)
		}
		tmp := g.temp()
		optT := lt
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(optT, span), tmp, g.genExpr(ex.Left)))
		if !optConvOK(rt, lt.Elem) {
			// Heterogeneous branches: the result is dynamically typed,
			// boxed as json like the heterogeneous-match rule.
			if g.opts.Freestanding {
				g.fail(span, "?? with mismatched branch types is not supported in --freestanding mode")
			}
			g.dataInit()
			rc := g.genExpr(ex.Right)
			if !optPure(ex.Right) {
				rc = g.covTmp(rt, rc, span)
			}
			return fmt.Sprintf("(%s.some ? %s : %s)", tmp, g.jsonEncode(tmp+".val", lt.Elem, span), g.jsonEncode(rc, rt, span))
		}
		return fmt.Sprintf("(%s.some ? %s.val : %s)", tmp, tmp, g.genExprAs(ex.Right, lt.Elem, span))
	}
	if (ex.Op == "==" || ex.Op == "!=") && (lt.Kind == "option" || rt.Kind == "option") && lt.Kind != "none" && rt.Kind != "none" {
		eq := g.optOptEq(ex.Left, ex.Right, lt, rt, span)
		if ex.Op == "!=" {
			return "(!" + eq + ")"
		}
		return eq
	}
	if (ex.Op == "==" || ex.Op == "!=") && ((lt.Kind == "list" && rt.Kind == "json") || (rt.Kind == "list" && lt.Kind == "json")) {
		// One side is a boxed json list (clone parameter), the other a
		// concrete list: decode the json side to the concrete type.
		lt2 := lt
		if lt.Kind == "json" {
			lt2 = rt
		}
		lc2 := g.genExprAs(ex.Left, lt2, span)
		rc2 := g.genExprAs(ex.Right, lt2, span)
		eq := g.eqExpr(lc2, rc2, lt2, span)
		if ex.Op == "!=" {
			return "(!" + eq + ")"
		}
		return eq
	}
	lc := g.genExpr(ex.Left)
	rc := g.genExpr(ex.Right)
	switch ex.Op {
	case "==", "!=", "<", "<=", ">", ">=":
		if code, ok := g.bigCmpExpr(ex.Op, lc, rc, lt, rt, span); ok {
			return code
		}
	}
	switch ex.Op {
	case "+", "-", "*", "/", "%", "**":
		code := g.arithC(ex.Op, lc, rc, lt, rt, ex.Right, span)
		if ps := g.covPosSet(span); ps != "" {
			return "((" + strings.TrimSuffix(ps, "; ") + ", 0), " + code + ")"
		}
		return code
	case "==":
		if lt.Kind == "iface" && rt.Kind == "struct" {
			return g.eqExpr(lc, g.convertC(rc, rt, lt, span), lt, span)
		}
		if rt.Kind == "iface" && lt.Kind == "struct" {
			return g.eqExpr(g.convertC(lc, lt, rt, span), rc, rt, span)
		}
		return g.eqExpr(lc, rc, lt, span)
	case "!=":
		eqT := lt
		if lt.Kind == "iface" && rt.Kind == "struct" {
			rc = g.convertC(rc, rt, lt, span)
		} else if rt.Kind == "iface" && lt.Kind == "struct" {
			lc = g.convertC(lc, lt, rt, span)
			eqT = rt
		}
		return "(!" + g.eqExpr(lc, rc, eqT, span) + ")"
	case "<", "<=", ">", ">=":
		if lt.Kind == "string" && rt.Kind == "string" {
			return fmt.Sprintf("(v_str_cmp(%s, %s) %s 0)", lc, rc, ex.Op)
		}
		return fmt.Sprintf("((%s) %s (%s))", lc, ex.Op, rc)
	case "&&", "||":
		return fmt.Sprintf("((%s) %s (%s))", g.genCond(ex.Left), ex.Op, g.genCond(ex.Right))
	case "&", "|", "^", "<<", ">>":
		code := g.arithC(ex.Op, lc, rc, lt, rt, ex.Right, span)
		if ps := g.covPosSet(span); ps != "" {
			return "((" + strings.TrimSuffix(ps, "; ") + ", 0), " + code + ")"
		}
		return code
	case "in":
		if rt.Kind == "map" {
			mc := g.cType(rt, span)
			return fmt.Sprintf("%s_has(%s, %s)", mc, rc, g.convertC(lc, lt, rt.Key, span))
		}
	}
	g.fail(span, "operator %q not supported in --opt", ex.Op)
	return "0"
}

func (g *optCodegen) genField(ex *FieldExpr, span Span) string {
	if ve, ok := ex.Obj.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.isMod == "math" {
			switch ex.Name {
			case "pi":
				return "3.14159265358979323846"
			case "e":
				return "2.71828182845904523536"
			}
		}
		if v := g.lookupVar(ve.Name); v != nil && v.isMod == "os" && ex.Name == "args" {
			if g.opts.Freestanding || g.opts.Lib {
				g.fail(span, "os.args is not supported in --freestanding/--lib mode")
			}
			lt := listOf(tString)
			ct := g.cType(lt, span)
			tmp := g.temp()
			idx := g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
			g.emit(fmt.Sprintf("    for (int64_t %s = 1; %s < vrt_argc; %s++) %s_push(&%s, v_str_lit(vrt_argv[%s], (int64_t)strlen(vrt_argv[%s])));", idx, idx, idx, ct, tmp, idx, idx))
			return tmp
		}
	}
	rt := g.refAwareType(ex.Obj)
	if rt.Kind == "enumtype" {
		rt = &VType{Kind: "enumtype", Name: g.genEnumInstName(ex, rt.Name)}
		info := g.enumInfos[rt.Name]
		vi := enumVariantIndex(info, ex.Name)
		return fmt.Sprintf("(E_%s){.tag = %d}", rt.Name, vi)
	}
	if ve, ok := ex.Obj.(*VarExpr); ok && !g.opts.Freestanding {
		if v := g.lookupVar(ve.Name); v != nil && v.boxed {
			// Attribute a possible arena fault to this field access
			// (the interpreter reports the field's span).
			g.emit(fmt.Sprintf("    vrt_check_alive(%s, %s);", v.cName, cQuote(ex.GetSpan().String())))
		}
	}
	oc := g.genExpr(ex.Obj)
	if rt.Kind == "ref" {
		oc = "(*(" + oc + "))"
		rt = rt.Elem
	}
	if ex.Optional && rt.Kind == "none" {
		// b?.f where b is none: always none (the element type is
		// unknowable statically and irrelevant when printing none).
		resT := g.typeOf(ex)
		if resT == nil || resT.Kind != "option" || resT.Elem == nil || resT.Elem.Kind == "any" || resT.Elem.Kind == "typevar" {
			resT = optionOf(tInt)
		}
		return fmt.Sprintf("(%s){.some = false}", g.cType(resT, span))
	}
	if rt.Kind == "tuple" {
		miss := func(msg string) string {
			if ps := g.covPosSet(ex.GetSpan()); ps != "" {
				g.emit("    " + ps)
			}
			g.emit(fmt.Sprintf("    vrt_rt_error(%s);", cQuote(msg)))
			if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
				return g.zeroC(zt, span)
			}
			g.dataInit()
			return g.zeroC(tJSON, span)
		}
		if idx, err := strconv.Atoi(ex.Name); err == nil && strconv.Itoa(idx) == ex.Name {
			if idx < 0 || idx >= len(rt.Params) {
				return miss(fmt.Sprintf("tuple index %d out of range", idx))
			}
			return fmt.Sprintf("(%s.f%s)", oc, ex.Name)
		}
		return miss("tuple has no field '" + ex.Name + "'")
	}
	if rt.Kind == "iface" {
		return g.ifaceFieldAccess(ex, rt, oc, span)
	}
	if rt.Kind == "struct" {
		if info := g.structInfos[rt.Name]; info == nil || info.Fields[ex.Name] == nil {
			if ps := g.covPosSet(ex.GetSpan()); ps != "" {
				g.emit("    " + ps)
			}
			g.emit(fmt.Sprintf("    vrt_rt_error(\"struct %s has no field or method '%s'\");", rt.Name, ex.Name))
			if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
				return g.zeroC(zt, span)
			}
			g.dataInit()
			return g.zeroC(tJSON, span)
		}
		return fmt.Sprintf("(%s.%s)", oc, cIdent(ex.Name))
	}
	if c, ok := g.optOptionalField(ex, oc, rt, span); ok {
		return c
	}
	switch rt.Kind {
	case "int", "float", "bool", "string", "list", "array", "map", "rawbuf":
		// Dynamic field access on a scalar clone: runtime error like
		// the interpreter instead of invalid C.
		if ps := g.covPosSet(ex.GetSpan()); ps != "" {
			g.emit("    " + ps)
		}
		g.emit(fmt.Sprintf("    vrt_rt_error(\"%s has no field or method '%s'\");", optTypeName(rt), ex.Name))
		if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
			return g.zeroC(zt, span)
		}
		g.dataInit()
		return g.zeroC(tJSON, span)
	}
	g.fail(span, "field access .%s on %s not supported in --opt", ex.Name, rt)
	return "0"
}

func enumVariantIndex(info *enumInfo, name string) int {
	for i, vn := range info.VariantOrder {
		if vn == name {
			return i
		}
	}
	return 0
}

func (g *optCodegen) genCall(ex *CallExpr, span Span) string {
	if ve, ok := ex.Fn.(*VarExpr); ok && ve.Name == "__make_chan" {
		return g.genMakeChan(ex, span)
	}
	if c, ok := g.sysGenCall(ex, span); ok {
		return c
	}
	if c, ok := g.bigGenCall(ex, span); ok {
		return c
	}
	if c, ok := g.covGenCall(ex, span); ok {
		return c
	}
	// Method / module / enum variant constructor calls
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
			if v := g.lookupVar(ve.Name); v != nil && v.isMod != "" {
				return g.genModCall(v.isMod, fe.Name, ex, span)
			}
		}
		if c, ok := g.optOptionalCall(ex, fe, span); ok {
			return c
		}
		if ve, ok := fe.Obj.(*VarExpr); ok && !g.opts.Freestanding {
			if v := g.lookupVar(ve.Name); v != nil && v.boxed {
				g.emit(fmt.Sprintf("    vrt_check_alive(%s, %s);", v.cName, cQuote(ex.GetSpan().String())))
			}
		}
		rt := g.refAwareType(fe.Obj)
		isRefRecv := false
		rawRecv := ""
		if rt.Kind == "ref" {
			isRefRecv = true
			rawRecv = g.genExpr(fe.Obj)
			rt = rt.Elem
		}
		recvVal := func() string {
			if isRefRecv {
				return "(*(" + rawRecv + "))"
			}
			return g.genExpr(fe.Obj)
		}
		recvPtr := func() string {
			if isRefRecv {
				return rawRecv
			}
			return "&" + g.genExpr(fe.Obj)
		}
		if rt.Kind == "rawptr" {
			return g.genRawPtrMethod(fe.Name, recvVal(), fe.Obj, ex, span)
		}
		if rt.Kind == "cptr" {
			return g.genCPtrMethod(fe.Name, recvVal(), len(ex.Args), span)
		}
		if rt.Kind == "chan" || rt.Kind == "fiber" {
			return g.genFiberMethod(rt, recvVal(), fe.Name, ex, span)
		}
		if rt.Kind == "enumtype" {
			rt = &VType{Kind: "enumtype", Name: g.genEnumInstName(ex, rt.Name)}
			info := g.enumInfos[rt.Name]
			vi := enumVariantIndex(info, fe.Name)
			fts := info.Variants[fe.Name]
			if len(ex.Args) == 0 {
				return fmt.Sprintf("(E_%s){.tag = %d}", rt.Name, vi)
			}
			parts := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				parts[i] = fmt.Sprintf(".f%d = %s", i, g.genExprAs(a, fts[i], span))
			}
			return fmt.Sprintf("(E_%s){.tag = %d, .u = {.v%d = {%s}}}", rt.Name, vi, vi, strings.Join(parts, ", "))
		}
		if code, ok := g.genGenericMethodCall(rt, fe, ex, span, recvVal, recvPtr, isRefRecv); ok {
			return code
		}
		if rt.Kind == "iface" {
			if c, ok := g.ifaceMethodCall(rt, fe, ex, recvVal, isRefRecv, span); ok {
				return c
			}
		}
		if rt.Kind == "enum" {
			g.genPrepareMethod(rt, fe.Name, span)
			info := g.enumInfos[rt.Name]
			sig := info.Methods[fe.Name]
			args := []string{recvVal()}
			for i, a := range ex.Args {
				var pt *VType = tAny
				if sig != nil && i+1 < len(sig.Params) {
					pt = sig.Params[i+1]
				}
				args = append(args, g.genExprAs(a, pt, span))
			}
			return fmt.Sprintf("E_%s_%s(%s)", rt.Name, fe.Name, strings.Join(args, ", "))
		}
		if rt.Kind == "struct" {
			g.genPrepareMethod(rt, fe.Name, span)
			info := g.structInfos[rt.Name]
			if sig := info.Methods[fe.Name]; sig != nil {
				args := []string{""}
				setBack := ""
				// recvTmp: materialized temporary receiver of a drop
				// type, dropped right after the call (the interpreter
				// drops temporaries at the end of the full expression).
				recvTmp := ""
				recvIsTempDrop := !isRefRecv && g.structDrops[rt.Name] && !g.optAddrPlace(fe.Obj)
				if g.selfByRef[rt.Name+"."+fe.Name] {
					if isRefRecv || g.optAddrPlace(fe.Obj) {
						args[0] = recvPtr()
					} else if ie, isIdx := fe.Obj.(*IndexExpr); isIdx && g.optMapOf(ie.Obj) != nil && g.optAddrPlace(ie.Obj) {
						// element of a map: call on a copy and store it back
						mt := g.optMapOf(ie.Obj)
						mapPtr := "&" + g.genExpr(ie.Obj)
						if g.typeOf(ie.Obj).Kind == "ref" {
							mapPtr = g.genExpr(ie.Obj)
						}
						kTmp, tmp := g.temp(), g.temp()
						g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(g.mapKeyType(mt), span), kTmp, g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), g.mapKeyType(mt), span)))
						g.emit(fmt.Sprintf("    S_%s %s = %s_get(*(%s), %s, (S_%s){0});", rt.Name, tmp, g.cType(mt, span), mapPtr, kTmp, rt.Name))
						args[0] = "&" + tmp
						setBack = fmt.Sprintf("    %s_set(%s, %s, %s);", g.cType(mt, span), mapPtr, kTmp, tmp)
					} else {
						tmp := g.temp()
						g.emit(fmt.Sprintf("    S_%s %s = %s;", rt.Name, tmp, recvVal()))
						args[0] = "&" + tmp
						if recvIsTempDrop {
							recvTmp = tmp
						}
					}
				} else if recvIsTempDrop {
					recvTmp = g.temp()
					g.emit(fmt.Sprintf("    S_%s %s = %s;", rt.Name, recvTmp, recvVal()))
					args[0] = recvTmp
				} else {
					args[0] = recvVal()
				}
				// finishCall evaluates the call into a temp (when the
				// receiver is a drop-typed temporary) and drops the
				// receiver before the surrounding expression continues.
				finishCall := func(call string, retT *VType) string {
					if recvTmp == "" {
						return call
					}
					// The call runs as an emitted statement here, before the
					// returned temp is read, so the dispatch-level wrap cannot
					// set the call span in time; record it explicitly. (The
					// dispatch wrap of the returned temp is harmless.)
					if ps := g.covCallPosSet(span); ps != "" {
						g.emit("    " + ps)
					}
					drop := fmt.Sprintf("S_%s_drop(%s);", rt.Name, recvTmp)
					if retT == nil || retT.Kind == "void" {
						g.emit("    " + call + ";")
						g.emit("    " + drop)
						return "((void)0)"
					}
					res := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(retT, span), res, call))
					g.emit("    " + drop)
					return res
				}
				if setBack == "" {
					if c, ok := g.covPolyMethodCall(rt.Name, fe.Name, args[0], ex, span); ok {
						if recvTmp != "" {
							if retT := g.covPolyTypeOf(ex); retT != nil {
								return finishCall(c, retT)
							}
						}
						return c
					}
				}
				for i, a := range ex.Args {
					var pt *VType = tAny
					if i+1 < len(sig.Params) {
						pt = sig.Params[i+1]
					}
					args = append(args, g.genExprAs(a, pt, span))
				}
				if setBack != "" {
					call := fmt.Sprintf("S_%s_%s(%s)", rt.Name, fe.Name, strings.Join(args, ", "))
					// Statement-emitted call: record the call span explicitly
					// (see finishCall above).
					if ps := g.covCallPosSet(span); ps != "" {
						g.emit("    " + ps)
					}
					if sig.Ret == nil || sig.Ret.Kind == "void" || sig.Ret.Kind == "any" {
						g.emit("    " + call + ";")
						g.emit(setBack)
						return "((void)0)"
					}
					res := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(sig.Ret, span), res, call))
					g.emit(setBack)
					return res
				}
				return finishCall(fmt.Sprintf("S_%s_%s(%s)", rt.Name, fe.Name, strings.Join(args, ", ")), sig.Ret)
			}
			// Fallback to callable struct field (e.g. s.cb(x))
			if fty := g.typeOf(ex.Fn); fty != nil && fty.Kind == "fn" {
				goto indirectFnCall
			}
		}
		if rt.Kind == "list" || rt.Kind == "array" || rt.Kind == "fixedarray" {
			ct := g.cType(rt, span)
			switch fe.Name {
			case "push", "append":
				argC := g.genExprAs(ex.Args[0], optElemType(rt), span)
				if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
					argC = "(uint8_t)(" + argC + ")"
				}
				return fmt.Sprintf("%s_push(%s, %s)", ct, recvPtr(), argC)
			case "pop":
				return fmt.Sprintf("%s_pop(%s)", ct, recvPtr())
			case "len":
				return fmt.Sprintf("(%s.len)", recvVal())
			case "get", "set":
				if len(ex.Args) != map[string]int{"get": 1, "set": 2}[fe.Name] {
					g.fail(span, ".%s on %s: wrong number of arguments", fe.Name, rt)
				}
				rv := recvVal()
				if !optPure(fe.Obj) {
					tmp := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", ct, tmp, rv))
					rv = tmp
				}
				acc := fmt.Sprintf("(%s.data[vrt_idx(%s, %s.len, %d)])", rv, g.genExpr(ex.Args[0]), rv, optIdxKind(rt))
				if fe.Name == "set" {
					return fmt.Sprintf("(%s = %s)", acc, g.genExpr(ex.Args[1]))
				}
				if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
					return "(" + acc + " != 0)"
				}
				return acc
			case "join":
				return fmt.Sprintf("v_vec_str_join(%s, %s)", recvVal(), g.genExpr(ex.Args[0]))
			case "tally":
				// xs.tally(): map<T, int> of element counts, one probe per element.
				if rt.Kind != "list" || rt.Elem == nil || (rt.Elem.Kind != "int" && rt.Elem.Kind != "string" && rt.Elem.Kind != "bool") {
					g.fail(span, "tally() on %s is not supported in --opt (use --native)", rt)
				}
				mt := mapOf(rt.Elem, tInt)
				mc := g.cType(mt, span)
				kct := g.cType(rt.Elem, span)
				lT, mT, iT, kT, fT, sT := g.temp(), g.temp(), g.temp(), g.temp(), g.temp(), g.temp()
				kv := fmt.Sprintf("%s.data[%s]", lT, iT)
				if rt.Elem.Kind == "bool" {
					kv = "(" + kv + " != 0)"
				}
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s_new();", ct, lT, recvVal(), mc, mT, mc))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) { %s %s = %s; bool %s; int64_t %s = %s_slot(&%s, %s, &%s); if (%s) %s.vals[%s]++; else %s_fill(&%s, %s, %s, 1); }",
					iT, iT, lT, iT, kct, kT, kv, fT, sT, mc, mT, kT, fT, fT, mT, sT, mc, mT, sT, kT))
				return mT
			case "sum":
				if ct == "VVec_f64" {
					return fmt.Sprintf("v_vec_f64_sum(%s)", recvVal())
				}
				return fmt.Sprintf("v_vec_i64_sum(%s)", recvVal())
			case "sort", "sorted":
				if ct == "VVec_f64" {
					return fmt.Sprintf("v_vec_f64_sort(%s)", recvVal())
				}
				if ct == "VVec_i64" {
					return fmt.Sprintf("v_vec_i64_sort(%s)", recvVal())
				}
			case "slice":
				if len(ex.Args) == 2 {
					return fmt.Sprintf("%s_slice(%s, %s, %s, true, true)", ct, recvVal(), g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
				}
			case "map":
				return g.emitListMap(rt, ct, recvVal(), ex.Args[0], span)
			case "filter":
				return g.emitListFilter(rt, ct, recvVal(), ex.Args[0], span)
			case "reduce":
				if len(ex.Args) >= 2 {
					return g.emitListReduce(rt, ct, recvVal(), ex.Args[0], ex.Args[1], span)
				}
			}
		}
		if rt.Kind == "map" {
			mc := g.cType(rt, span)
			switch fe.Name {
			case "len":
				return fmt.Sprintf("(%s.len)", recvVal())
			case "has", "contains":
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), g.mapKeyType(rt), span)
				return fmt.Sprintf("%s_has(%s, %s)", mc, recvVal(), kc)
			case "get":
				// m.get(k) is an Option: some(v) when present, none otherwise.
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), g.mapKeyType(rt), span)
				optC := g.cType(optionOf(rt.Val), span)
				mTmp, kTmp, rTmp := g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s; %s %s = {.some = false};", mc, mTmp, recvVal(), g.cType(rt.Key, span), kTmp, kc, optC, rTmp))
				g.emit(fmt.Sprintf("    if (%s_has(%s, %s)) { %s.some = true; %s.val = %s_get(%s, %s, %s); }", mc, mTmp, kTmp, rTmp, rTmp, mc, mTmp, kTmp, g.zeroC(rt.Val, span)))
				return rTmp
			case "delete", "remove":
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), g.mapKeyType(rt), span)
				return fmt.Sprintf("%s_del(%s, %s)", mc, recvPtr(), kc)
			case "keys":
				outT := listOf(rt.Key)
				outC := g.cType(outT, span)
				mTmp, rTmp, iTmp, oTmp := g.temp(), g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s_new(); int64_t* %s = %s_order(%s);", mc, mTmp, recvVal(), outC, rTmp, outC, oTmp, mc, mTmp))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) { %s_push(&%s, %s.keys[%s[%s]]); } free(%s);", iTmp, iTmp, mTmp, iTmp, outC, rTmp, mTmp, oTmp, iTmp, oTmp))
				return rTmp
			case "values":
				outT := listOf(rt.Val)
				outC := g.cType(outT, span)
				mTmp, rTmp, iTmp, oTmp := g.temp(), g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s_new(); int64_t* %s = %s_order(%s);", mc, mTmp, recvVal(), outC, rTmp, outC, oTmp, mc, mTmp))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) { %s_push(&%s, %s.vals[%s[%s]]); } free(%s);", iTmp, iTmp, mTmp, iTmp, outC, rTmp, mTmp, oTmp, iTmp, oTmp))
				return rTmp
			case "entries":
				tupT := tupleOf([]*VType{rt.Key, rt.Val})
				tupC := g.cType(tupT, span)
				outT := listOf(tupT)
				outC := g.cType(outT, span)
				mTmp, rTmp, iTmp, oTmp := g.temp(), g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s_new(); int64_t* %s = %s_order(%s);", mc, mTmp, recvVal(), outC, rTmp, outC, oTmp, mc, mTmp))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) { %s_push(&%s, (%s){.f0 = %s.keys[%s[%s]], .f1 = %s.vals[%s[%s]]}); } free(%s);", iTmp, iTmp, mTmp, iTmp, outC, rTmp, tupC, mTmp, oTmp, iTmp, mTmp, oTmp, iTmp, oTmp))
				return rTmp
			}
		}
		if rt.Kind == "string" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "len":
				return fmt.Sprintf("vrt_str_rune_len(%s)", rc)
			case "upper":
				if g.opts.Freestanding {
					g.fail(span, "string.upper is not supported in --freestanding mode")
				}
				g.usesUnicodeCase = true
				return fmt.Sprintf("v_str_upper(%s)", rc)
			case "lower":
				if g.opts.Freestanding {
					g.fail(span, "string.lower is not supported in --freestanding mode")
				}
				g.usesUnicodeCase = true
				return fmt.Sprintf("v_str_lower(%s)", rc)
			case "slice":
				if len(ex.Args) == 2 {
					return fmt.Sprintf("vrt_str_slice(%s, %s, %s, true, true)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
				}
			case "trim":
				return fmt.Sprintf("v_str_trim(%s)", rc)
			case "contains":
				return fmt.Sprintf("v_str_contains(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "starts_with":
				return fmt.Sprintf("v_str_starts_with(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "ends_with":
				return fmt.Sprintf("v_str_ends_with(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "find":
				return fmt.Sprintf("v_str_find(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "rfind":
				return fmt.Sprintf("v_str_rfind(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "count":
				return fmt.Sprintf("v_str_count(%s, %s)", rc, g.genExpr(ex.Args[0]))
			}
		}
		if rt.Kind == "arena" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "free":
				return fmt.Sprintf("v_arena_free(%s)", rc)
			case "alloc":
				at := g.typeOf(ex.Args[0])
				ac := g.genExpr(ex.Args[0])
				if at.Kind == "rawbuf" {
					tmp := g.temp()
					g.emit(fmt.Sprintf("    VRawBuf %s = %s; %s.arena = %s;", tmp, ac, tmp, rc))
					return tmp
				}
				if g.opts.Freestanding {
					return ac
				}
				// Copy the value into the arena so later reads fault
				// (reported as "use after arena free") once freed.
				ct := g.cType(at, span)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s* %s = (%s*)v_arena_alloc_raw(%s, sizeof(%s));", ct, tmp, ct, rc, ct))
				g.emit(fmt.Sprintf("    *%s = %s;", tmp, ac))
				return "(*" + tmp + ")"
			}
		}
		if rt.Kind == "rawbuf" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "len":
				if !optPure(fe.Obj) {
					tmp := g.temp()
					g.emit(fmt.Sprintf("    VRawBuf %s = %s;", tmp, rc))
					rc = tmp
				}
				if ps := g.covPosSet(ex.GetSpan()); ps != "" {
					g.emit("    " + ps)
				}
				g.emit(fmt.Sprintf("    v_check_raw_arena(%s);", rc))
				return fmt.Sprintf("(%s.len)", rc)
			case "u16_at":
				return fmt.Sprintf("v_raw_u16_at(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "put_u16":
				return fmt.Sprintf("v_raw_put_u16(%s, %s, %s)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
			case "u32_at":
				return fmt.Sprintf("v_raw_u32_at(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "put_u32":
				return fmt.Sprintf("v_raw_put_u32(%s, %s, %s)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
			case "u64_at":
				return fmt.Sprintf("v_raw_u64_at(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "put_u64":
				return fmt.Sprintf("v_raw_put_u64(%s, %s, %s)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
			case "f64_at":
				return fmt.Sprintf("v_raw_f64_at(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "put_f64":
				return fmt.Sprintf("v_raw_put_f64(%s, %s, %s)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
			case "slice":
				if len(ex.Args) == 2 {
					return fmt.Sprintf("v_raw_slice(%s, %s, %s, true, true)", rc, g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
				}
			case "to_string":
				return fmt.Sprintf("v_raw_to_str(%s)", rc)
			}
		}
		if rt.Kind == "generator" {
			rc := g.genExpr(fe.Obj)
			genBase := strings.TrimSuffix(g.cType(rt, span), "*")
			switch fe.Name {
			case "next":
				return fmt.Sprintf("%s_next(%s)", genBase, rc)
			case "close":
				return fmt.Sprintf("%s_close(%s)", genBase, rc)
			}
		}
		if rt.Kind == "option" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "is_some":
				return fmt.Sprintf("(%s.some)", rc)
			case "is_none":
				return fmt.Sprintf("(!%s.some)", rc)
			case "unwrap":
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, rc))
				g.emit("    " + g.covPosSet(span) + fmt.Sprintf("if (__builtin_expect(!%s.some, 0)) vrt_rt_error(\"called unwrap on none\");", tmp))
				return tmp + ".val"
			case "unwrap_or":
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, rc))
				return fmt.Sprintf("(%s.some ? %s.val : %s)", tmp, tmp, g.genExpr(ex.Args[0]))
			case "map":
				ft := g.typeOf(ex.Args[0])
				if ft == nil || ft.Kind != "fn" {
					ft = fnType([]*VType{rt.Elem}, tInt)
				}
				outElem := ft.Ret
				if outElem == nil || outElem.Kind == "any" {
					outElem = tInt
				}
				outT := optionOf(outElem)
				outC := g.cType(outT, span)
				srcT, fnT, dstT := g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), srcT, rc))
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ft, span), fnT, g.genExpr(ex.Args[0])))
				g.emit(fmt.Sprintf("    %s %s = {.some = false};", outC, dstT))
				g.emit(fmt.Sprintf("    if (%s.some) { %s.some = true; %s.val = %s.fn(%s.env, %s.val); }", srcT, dstT, dstT, fnT, fnT, srcT))
				return dstT
			}
		}
		if rt.Kind == "result" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "is_ok":
				return fmt.Sprintf("(%s.ok)", rc)
			case "is_err":
				return fmt.Sprintf("(!%s.ok)", rc)
			case "unwrap":
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, rc))
				if g.opts.Freestanding {
					g.emit(fmt.Sprintf("    if (__builtin_expect(!%s.ok, 0)) vrt_rt_error(\"called unwrap on err\");", tmp))
				} else {
					errT := rt.Val
					errMsg := `v_str_lit("called unwrap on err", 20)`
					if errT != nil {
						switch errT.Kind {
						case "string":
							errMsg = tmp + ".err_val"
						case "int":
							errMsg = "v_i64_str(" + tmp + ".err_val)"
						case "float":
							errMsg = "v_f64_str(" + tmp + ".err_val)"
						case "bool":
							errMsg = "v_bool_str(" + tmp + ".err_val)"
						}
					}
					// The interpreter throws the err payload with no
					// source position; clear vrt_pos for this raise.
					g.emit(fmt.Sprintf("    if (__builtin_expect(!%s.ok, 0)) { vrt_pos = NULL; v_throw_str(%s); }", tmp, errMsg))
				}
				return tmp + ".ok_val"
			}
		}
		g.fail(span, "method .%s on %s not yet supported in --opt (use --native)", fe.Name, rt)
	}

	// Direct calls: builtins, struct constructors, user functions
	if ve, ok := ex.Fn.(*VarExpr); ok {
		name := ve.Name
		// Struct construction
		if g.lookupVar(name) == nil {
			name = g.genStructCtorName(ex, name)
		}
		if info, isS := g.structInfos[name]; isS {
			vals := map[string]string{}
			hasNamed := false
			for _, n := range ex.ArgNames {
				if n != "" {
					hasNamed = true
				}
			}
			if !hasNamed && len(ex.Args) != len(info.FieldOrder) {
				g.fail(span, "struct %s expects %d field(s), got %d", name, len(info.FieldOrder), len(ex.Args))
			}
			for i, a := range ex.Args {
				var fname string
				if hasNamed {
					if i >= len(ex.ArgNames) || ex.ArgNames[i] == "" {
						g.fail(span, "struct %s: cannot mix named and positional fields", name)
					}
					fname = ex.ArgNames[i]
				} else {
					fname = info.FieldOrder[i]
				}
				ft, known := info.Fields[fname]
				if !known {
					g.fail(span, "struct %s has no field '%s'", name, fname)
				}
				if _, dup := vals[fname]; dup {
					g.fail(span, "duplicate field '%s' for struct %s", fname, name)
				}
				vals[fname] = g.genExprAs(a, ft, span)
			}
			var parts []string
			for _, fn := range info.FieldOrder {
				if _, given := vals[fn]; !given {
					g.fail(span, "missing field '%s' for struct %s", fn, name)
				}
				parts = append(parts, fmt.Sprintf(".%s = %s", cIdent(fn), vals[fn]))
			}
			return fmt.Sprintf("(S_%s){%s}", name, strings.Join(parts, ", "))
		}
		if g.ffiIsExtern(name) {
			return g.genExternCall(name, ex, span)
		}
		// Builtins
		switch name {
		case "cptr":
			return g.genCPtrFromInt(ex, span)
		case "print":
			// Evaluate every argument before printing anything, so output produced
			// while evaluating a later argument cannot interleave with earlier ones.
			codes := make([]string, len(ex.Args))
			argTypes := make([]*VType, len(ex.Args))
			mapOpt := make([]*VType, len(ex.Args))
			for i, a := range ex.Args {
				if _, mt := g.optMapIndexExpr(a); mt != nil && (mt.Val == nil || mt.Val.Kind != "option") {
					optT := optionOf(mt.Val)
					tmp := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(optT, span), tmp, g.genExprAs(a, optT, span)))
					codes[i] = tmp
					mapOpt[i] = mt.Val
					argTypes[i] = optT
					continue
				}
				codes[i] = g.genExpr(a)
				argTypes[i] = g.typeOf(a)
				// (a lone argument too: a fiber must not park while it holds stdout)
				if at := argTypes[i]; !optPure(a) && codes[i] != "" && at != nil && at.Kind != "void" && at.Kind != "none" && at.Kind != "any" {
					tmp := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(at, span), tmp, codes[i]))
					codes[i] = tmp
				}
				// A void/none-typed argument prints as "none" without
				// touching its code string, so evaluate it for effect
				// first (a throwing void call must still throw).
				if at := argTypes[i]; at != nil && (at.Kind == "void" || at.Kind == "none") && codes[i] != "" && !optPure(a) {
					g.emit("    " + codes[i] + ";")
					codes[i] = ""
				}
			}
			g.emit("    VRT_PRINT_LOCK();")
			for i := range ex.Args {
				if i > 0 {
					g.emit("    putchar(' ');")
				}
				if mv := mapOpt[i]; mv != nil {
					g.emit(fmt.Sprintf("    if (!%s.some) { fputs(\"none\", stdout); } else {", codes[i]))
					g.emitPrintValue(g.cur, codes[i]+".val", mv, span, false)
					g.emit("    }")
				} else {
					g.emitPrintValue(g.cur, codes[i], argTypes[i], span, false)
				}
			}
			g.emit("    putchar('\\n');")
			g.emit("    VRT_PRINT_UNLOCK();")
			return ""
		case "__vanta_str", "str":
			if _, mt := g.optMapIndexExpr(ex.Args[0]); mt != nil && (mt.Val == nil || mt.Val.Kind != "option") {
				optT := optionOf(mt.Val)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(optT, span), tmp, g.genExprAs(ex.Args[0], optT, span)))
				valStr := ""
				switch mt.Val.Kind {
				case "int":
					valStr = "v_i64_str(" + tmp + ".val)"
				case "float":
					valStr = "v_f64_str(" + tmp + ".val)"
				case "bool":
					valStr = "v_bool_str(" + tmp + ".val)"
				case "string":
					valStr = tmp + ".val"
				case "bigint":
					valStr = "vb_to_str(" + tmp + ".val)"
				case "decimal":
					valStr = "vd_to_str(" + tmp + ".val)"
				}
				if valStr != "" {
					return fmt.Sprintf("(%s.some ? %s : v_str_lit(\"none\", 4))", tmp, valStr)
				}
			}
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if c, ok := g.optOptStr(ac, at, span); ok {
				return c
			}
			switch at.Kind {
			case "int":
				return "v_i64_str(" + ac + ")"
			case "float":
				return "v_f64_str(" + ac + ")"
			case "bool":
				return "v_bool_str(" + ac + ")"
			case "string":
				return ac
			case "bigint":
				g.bigNeed(span)
				return "vb_to_str(" + ac + ")"
			case "decimal":
				g.bigNeed(span)
				return "vd_to_str(" + ac + ")"
			}
		case "len":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "ref" {
				ac = "(*(" + ac + "))"
				at = at.Elem
			}
			if at.Kind == "string" {
				return fmt.Sprintf("vrt_str_rune_len(%s)", ac)
			}
			if at.Kind == "list" || at.Kind == "array" || at.Kind == "rawbuf" || at.Kind == "map" || at.Kind == "fixedarray" {
				return fmt.Sprintf("(%s.len)", ac)
			}
			if at.Kind == "any" {
				if g.opts.Freestanding {
					g.fail(span, "len of a dynamically typed value is not supported in --freestanding mode")
				}
				g.dataInit()
				return fmt.Sprintf("vj_len(%s)", ac)
			}
			if at.Kind == "set" {
				return fmt.Sprintf("(%s_len(%s))", g.covSetType(at.Elem, span), ac)
			}
			// Any other static type: a runtime error like the interpreter
			// (reachable only through clone/type-mismatch paths).
			g.emit(fmt.Sprintf("    vrt_rt_error(\"len expects string, list, map, set, or array, got %s\");", at.Kind))
			return "0"
		case "bool":
			if len(ex.Args) == 1 {
				return fmt.Sprintf("((%s) != 0)", g.genCond(ex.Args[0]))
			}
		case "keys", "values", "pop", "split":
			// Free-function forms desugar to the method forms, which are
			// fully implemented (m.keys(), xs.pop(), s.split(sep)).
			if g.lookupVar(name) == nil && len(ex.Args) >= 1 {
				fe := &FieldExpr{Obj: ex.Args[0], Name: name}
				fe.Pos = span
				synth := &CallExpr{Fn: fe, Args: ex.Args[1:]}
				synth.Pos = span
				return g.genExpr(synth)
			}
		case "int":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "float" {
				return fmt.Sprintf("vrt_f2i(%s)", ac)
			}
			if at.Kind == "string" {
				if g.opts.Freestanding {
					g.fail(span, "int(string) is not supported in --freestanding mode")
				}
				return fmt.Sprintf("vrt_s2i(%s)", ac)
			}
			if at.Kind == "int" || at.Kind == "bool" {
				return fmt.Sprintf("((int64_t)(%s))", ac)
			}
		case "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			iv := fmt.Sprintf("((int64_t)(%s))", ac)
			if at.Kind == "float" {
				iv = fmt.Sprintf("vrt_f2i(%s)", ac)
			} else if at.Kind == "string" {
				if g.opts.Freestanding {
					g.fail(span, "%s(string) is not supported in --freestanding mode", name)
				}
				iv = fmt.Sprintf("vrt_s2i(%s)", ac)
			}
			cCast := map[string]string{
				"int8": "int8_t", "int16": "int16_t", "int32": "int32_t", "int64": "int64_t",
				"uint8": "uint8_t", "uint16": "uint16_t", "uint32": "uint32_t", "uint64": "uint64_t",
			}[name]
			return fmt.Sprintf("((int64_t)((%s)%s))", cCast, iv)
		case "wrapping_add":
			return fmt.Sprintf("vrt_wadd(%s, %s)", g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
		case "wrapping_sub":
			return fmt.Sprintf("vrt_wsub(%s, %s)", g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
		case "wrapping_mul":
			return fmt.Sprintf("vrt_wmul(%s, %s)", g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]))
		case "float":
			return fmt.Sprintf("((double)(%s))", g.genExpr(ex.Args[0]))
		case "abs":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "float" {
				return fmt.Sprintf("fabs(%s)", ac)
			}
			return fmt.Sprintf("vrt_iabs(%s)", ac)
		case "copy":
			if len(ex.Args) != 1 {
				g.fail(span, "copy() takes exactly 1 argument")
			}
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "ref" && at.Elem != nil {
				return fmt.Sprintf("%s(*(%s))", g.copyFn(at.Elem, span), ac)
			}
			return fmt.Sprintf("%s(%s)", g.copyFn(at, span), ac)
		case "dbg":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			tmp := g.temp()
			g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(at, span), tmp, ac))
			switch at.Kind {
			case "int":
				g.emit(fmt.Sprintf("    fprintf(stderr, \"[dbg] %%lld\\n\", (long long)%s);", tmp))
			case "float":
				g.emit(fmt.Sprintf("    { char __b[48]; int __n = vrt_f64_to_buf(%s, __b); fprintf(stderr, \"[dbg] %%.*s\\n\", __n, __b); }", tmp))
			case "bool":
				g.emit(fmt.Sprintf("    fprintf(stderr, \"[dbg] %%s\\n\", %s ? \"true\" : \"false\");", tmp))
			case "string":
				g.emit(fmt.Sprintf("    fprintf(stderr, \"[dbg] %%.*s\\n\", (int)%s.len, %s.data);", tmp, tmp))
			default:
				g.emit(`    fprintf(stderr, "[dbg] <val>\n");`)
			}
			return tmp
		case "some", "Some":
			at := g.typeOf(ex.Args[0])
			ot := optionOf(at)
			return fmt.Sprintf("(%s){.some = true, .val = %s}", g.cType(ot, span), g.genExpr(ex.Args[0]))
		case "ok", "Ok":
			rt := g.retType
			if rt == nil || rt.Kind != "result" {
				rt = resultOf(g.typeOf(ex.Args[0]), tString)
			}
			return fmt.Sprintf("(%s){.ok = true, .ok_val = %s}", g.cType(rt, span), g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), rt.Elem, span))
		case "err", "Err":
			rt := g.retType
			if rt == nil || rt.Kind != "result" {
				rt = resultOf(tInt, g.typeOf(ex.Args[0]))
			}
			return fmt.Sprintf("(%s){.ok = false, .err_val = %s}", g.cType(rt, span), g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), rt.Val, span))
		case "assert":
			return fmt.Sprintf("if (!(%s)) vrt_rt_error(\"assertion failed\")", g.genCond(ex.Args[0]))
		case "assert_eq":
			eq := g.eqExpr(g.genExpr(ex.Args[0]), g.genExpr(ex.Args[1]), g.typeOf(ex.Args[0]), span)
			return fmt.Sprintf("if (!(%s)) vrt_rt_error(\"assert_eq failed\")", eq)
		case "min":
			if len(ex.Args) == 2 {
				t0 := g.typeOf(ex.Args[0])
				a0 := g.genExpr(ex.Args[0])
				a1 := g.genExpr(ex.Args[1])
				tA, tB := g.temp(), g.temp()
				ct := g.cType(t0, span)
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", ct, tA, a0, ct, tB, a1))
				return fmt.Sprintf("(%s < %s ? %s : %s)", tA, tB, tA, tB)
			}
		case "map":
			if len(ex.Args) == 2 {
				ot := g.typeOf(ex.Args[0])
				oc := g.genExpr(ex.Args[0])
				if ot.Kind == "ref" {
					oc = "(*(" + oc + "))"
					ot = ot.Elem
				}
				return g.emitListMap(ot, g.cType(ot, span), oc, ex.Args[1], span)
			}
		case "filter":
			if len(ex.Args) == 2 {
				ot := g.typeOf(ex.Args[0])
				oc := g.genExpr(ex.Args[0])
				if ot.Kind == "ref" {
					oc = "(*(" + oc + "))"
					ot = ot.Elem
				}
				return g.emitListFilter(ot, g.cType(ot, span), oc, ex.Args[1], span)
			}
		case "reduce":
			if len(ex.Args) == 3 {
				ot := g.typeOf(ex.Args[0])
				oc := g.genExpr(ex.Args[0])
				if ot.Kind == "ref" {
					oc = "(*(" + oc + "))"
					ot = ot.Elem
				}
				return g.emitListReduce(ot, g.cType(ot, span), oc, ex.Args[1], ex.Args[2], span)
			}
		case "max":
			if len(ex.Args) == 2 {
				t0 := g.typeOf(ex.Args[0])
				a0 := g.genExpr(ex.Args[0])
				a1 := g.genExpr(ex.Args[1])
				tA, tB := g.temp(), g.temp()
				ct := g.cType(t0, span)
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", ct, tA, a0, ct, tB, a1))
				return fmt.Sprintf("(%s > %s ? %s : %s)", tA, tB, tA, tB)
			}
		case "memo_stats":
			if len(ex.Args) == 1 {
				if ve, ok := ex.Args[0].(*VarExpr); ok {
					if v := g.lookupVar(ve.Name); v != nil && v.isDirectFn {
						mc := g.cType(mapOf(tString, tInt), span)
						mt := g.temp()
						g.emit(fmt.Sprintf("    %s %s = %s_new();", mc, mt, mc))
						for _, fld := range []struct{ k, sym string }{
							{"hits", v.cName + "__hits"},
							{"misses", v.cName + "__misses"},
							{"evictions", v.cName + "__evictions"},
							{"size", v.cName + "__len"},
							{"limit", v.cName + "__limit"},
						} {
							g.emit(fmt.Sprintf("    %s_set(&%s, v_str_lit(%q, %dLL), %s);", mc, mt, fld.k, len(fld.k), fld.sym))
						}
						return mt
					}
				}
			}
		case "memo_clear":
			if len(ex.Args) == 1 {
				if ve, ok := ex.Args[0].(*VarExpr); ok {
					if v := g.lookupVar(ve.Name); v != nil && v.isDirectFn {
						return fmt.Sprintf("%s__clear()", v.cName)
					}
				}
			}
		}
		// Generic function call -> compile-time monomorphization!
		if gd, isGen := g.genericFns[name]; isGen {
			return g.genMonoCall(gd, ex, span)
		}
		// User direct function call
		if v := g.lookupVar(name); v != nil && v.isDirectFn && v.typ != nil && v.typ.Kind == "fn" {
			args := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				var pt *VType = tAny
				if i < len(v.typ.Params) {
					pt = v.typ.Params[i]
				}
				args[i] = g.genExprAs(a, pt, span)
				g.markMoved(a)
			}
			return fmt.Sprintf("%s(%s)", v.cName, strings.Join(args, ", "))
		}
	}
indirectFnCall:
	if ft := g.typeOf(ex.Fn); ft != nil && ft.Kind == "fn" {
		fc := g.genExpr(ex.Fn)
		fnCT := g.cType(ft, span)
		fnTmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", fnCT, fnTmp, fc))
		args := []string{fnTmp + ".env"}
		for i, a := range ex.Args {
			var pt *VType = tAny
			if i < len(ft.Params) {
				pt = ft.Params[i]
			}
			args = append(args, g.genExprAs(a, pt, span))
			g.markMoved(a)
		}
		return fmt.Sprintf("%s.fn(%s)", fnTmp, strings.Join(args, ", "))
	}
	if ft := g.typeOf(ex.Fn); ft != nil && ft.Kind != "any" && ft.Kind != "json" && ft.Kind != "typevar" {
		// Calling a statically non-function value: evaluate callee and
		// arguments, then the interpreter's runtime error.
		fc := g.genExpr(ex.Fn)
		if !optPure(ex.Fn) {
			fc = g.covTmp(ft, fc, span)
		}
		_ = fc
		for _, a := range ex.Args {
			ac := g.genExpr(a)
			if !optPure(a) {
				ac = g.covTmp(g.typeOf(a), ac, span)
			}
			_ = ac
		}
		if ps := g.covPosSet(span); ps != "" {
			g.emit("    " + ps)
		}
		g.emit(fmt.Sprintf("    vrt_rt_error(\"cannot call %s\");", optTypeName(ft)))
		if zt := g.typeOf(ex); zt != nil && zt.Kind != "any" && zt.Kind != "void" {
			return g.zeroC(zt, span)
		}
		if !g.opts.Freestanding {
			g.dataInit()
			return g.zeroC(tJSON, span)
		}
		return "0"
	}
	if ve, ok := ex.Fn.(*VarExpr); ok {
		g.fail(span, "call to %s is not supported in --opt (use --native)", ve.Name)
	}
	g.fail(span, "calling a computed function value is not supported in --opt (bind it to a variable first, or use --native)")
	return "0"
}

// genFnArgFor generates a callback argument with the expected signature:
// lambdas are specialized to it, other values convert/re-sign to it.
func (g *optCodegen) genFnArgFor(fnArg Expr, fnSig *VType, span Span) string {
	if _, isLam := fnArg.(*FnExpr); isLam && fnSig != nil {
		saved := g.lamSigOverride
		g.lamSigOverride = fnSig
		c := g.genExpr(fnArg)
		g.lamSigOverride = saved
		return c
	}
	return g.genExprAs(fnArg, fnSig, span)
}

func fnSigHasAny(ft *VType) bool {
	if ft == nil || ft.Kind != "fn" {
		return true
	}
	if ft.Ret != nil && ft.Ret.Kind == "any" {
		return true
	}
	for _, p := range ft.Params {
		if p != nil && p.Kind == "any" {
			return true
		}
	}
	return false
}

func (g *optCodegen) emitListMap(rt *VType, ct, srcExpr string, fnArg Expr, span Span) string {
	ft := g.typeOf(fnArg)
	outElem := optElemType(rt)
	if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
		outElem = ft.Ret
	}
	fnSig := ft
	if fnSigHasAny(fnSig) {
		fnSig = fnType([]*VType{optElemType(rt)}, outElem)
	}
	fc := g.genFnArgFor(fnArg, fnSig, span)
	outT := listOf(outElem)
	outC := g.cType(outT, span)
	srcT, fnT, dstT, idxT := g.temp(), g.temp(), g.temp(), g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", ct, srcT, srcExpr))
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(fnSig, span), fnT, fc))
	g.emit(fmt.Sprintf("    %s %s = %s_new();", outC, dstT, outC))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idxT, idxT, srcT, idxT))
	elem := fmt.Sprintf("%s.data[%s]", srcT, idxT)
	if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
		elem = "(" + elem + " != 0)"
	}
	resVal := fmt.Sprintf("%s.fn(%s.env, %s)", fnT, fnT, elem)
	if outElem != nil && outElem.Kind == "bool" {
		resVal = "(uint8_t)(" + resVal + ")"
	}
	if ps := g.covCallPosSet(span); ps != "" {
		g.emit("        " + ps)
	}
	g.emit(fmt.Sprintf("        %s_push(&%s, %s);", outC, dstT, resVal))
	g.emit("    }")
	return dstT
}

func (g *optCodegen) emitListFilter(rt *VType, ct, srcExpr string, fnArg Expr, span Span) string {
	ft := g.typeOf(fnArg)
	elemT := optElemType(rt)
	fnSig := ft
	if fnSigHasAny(fnSig) {
		fnSig = fnType([]*VType{elemT}, tBool)
	}
	fc := g.genFnArgFor(fnArg, fnSig, span)
	srcT, fnT, dstT, idxT := g.temp(), g.temp(), g.temp(), g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", ct, srcT, srcExpr))
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(fnSig, span), fnT, fc))
	g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, dstT, ct))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idxT, idxT, srcT, idxT))
	rawEl := fmt.Sprintf("%s.data[%s]", srcT, idxT)
	argEl := rawEl
	if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
		argEl = "(" + argEl + " != 0)"
	}
	if ps := g.covCallPosSet(span); ps != "" {
		g.emit("        " + ps)
	}
	g.emit(fmt.Sprintf("        if (%s.fn(%s.env, %s)) %s_push(&%s, %s);", fnT, fnT, argEl, ct, dstT, rawEl))
	g.emit("    }")
	return dstT
}

func (g *optCodegen) emitListReduce(rt *VType, ct, srcExpr string, fnArg, initArg Expr, span Span) string {
	ft := g.typeOf(fnArg)
	elemT := optElemType(rt)
	accT := g.typeOf(initArg)
	if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
		accT = ft.Ret
	}
	if accT == nil || accT.Kind == "any" {
		accT = elemT
	}
	fnSig := ft
	if fnSigHasAny(fnSig) {
		fnSig = fnType([]*VType{accT, elemT}, accT)
	}
	srcT, fnT, accV, idxT := g.temp(), g.temp(), g.temp(), g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", ct, srcT, srcExpr))
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(fnSig, span), fnT, g.genFnArgFor(fnArg, fnSig, span)))
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(accT, span), accV, g.genExprAs(initArg, accT, span)))
	g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idxT, idxT, srcT, idxT))
	argEl := fmt.Sprintf("%s.data[%s]", srcT, idxT)
	if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
		argEl = "(" + argEl + " != 0)"
	}
	if ps := g.covCallPosSet(span); ps != "" {
		g.emit("        " + ps)
	}
	g.emit(fmt.Sprintf("        %s = %s.fn(%s.env, %s, %s);", accV, fnT, fnT, accV, argEl))
	g.emit("    }")
	return accV
}

func (g *optCodegen) inferGenericSubst(gd *FnDecl, ex *CallExpr) map[string]*VType {
	subst := map[string]*VType{}
	savedGen := g.chk.Generics
	g.chk.Generics = gd.Generics
	sig := g.chk.FnSigOfDecl(gd, "")
	g.chk.Generics = savedGen
	for i, pt := range sig.Params {
		if i < len(ex.Args) {
			// Lower through the enclosing instantiation first: inside
			// lift<T>, id(x) must bind T:=int, not the type variable T.
			g.genBind(pt, g.genLower(g.typeOf(ex.Args[i])), subst)
		}
	}
	for i, pt := range sig.Params {
		if i < len(ex.Args) {
			g.genBindLambda(pt, ex.Args[i], subst)
		}
	}
	if w := g.gen.want[ex]; w != nil {
		g.genBind(sig.Ret, w, subst)
	}
	for _, gn := range gd.Generics {
		if _, ok := subst[gn]; !ok {
			g.genUnboundTypeParam(gd, sig, gn, ex)
			subst[gn] = tInt // not in the signature: no value of it ever exists
		}
	}
	return subst
}

func (g *optCodegen) genMonoCall(gd *FnDecl, ex *CallExpr, span Span) string {
	subst := g.inferGenericSubst(gd, ex)
	savedGen := g.chk.Generics
	g.chk.Generics = gd.Generics
	rawSig := g.chk.FnSigOfDecl(gd, "")
	g.chk.Generics = savedGen

	concreteSig := &VType{Kind: "fn", Ret: g.genLower(substTypeVars(rawSig.Ret, subst))}
	for _, pt := range rawSig.Params {
		concreteSig.Params = append(concreteSig.Params, g.genLower(substTypeVars(pt, subst)))
	}
	if gd.RetType == nil {
		savedSubst := g.monoSubst
		g.monoSubst = subst
		concreteSig.Ret = g.genInferRet(gd.Body)
		g.monoSubst = savedSubst
	}
	mangled := g.genFnName(gd, subst)

	if !g.monoDone[mangled] {
		g.monoDone[mangled] = true
		retC := g.cType(concreteSig.Ret, gd.GetSpan())
		var ps []string
		for i, p := range gd.Params {
			ps = append(ps, g.cType(concreteSig.Params[i], p.Pos)+" "+cIdent(p.Name))
		}
		if len(ps) == 0 {
			ps = []string{"void"}
		}
		fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", retC, mangled, strings.Join(ps, ", "))

		savedSubst := g.monoSubst
		savedReq, savedEns, savedFnN := g.curRequires, g.curEnsures, g.curFnName
		savedScopes, savedDrops := g.scopes, g.dropScopes
		g.monoSubst = subst
		g.chk.Generics = gd.Generics
		savedWant := g.genEnterCtx()
		g.curRequires, g.curEnsures, g.curFnName = gd.Requires, gd.Ensures, gd.Name
		g.scopes = []map[string]*optVar{savedScopes[0]}
		g.dropScopes = [][]string{nil}
		g.emitFnDef(mangled, gd.Params, concreteSig, gd.Body, gd.GetSpan(), false)
		g.genLeaveCtx(savedWant)
		g.chk.Generics = savedGen
		g.scopes, g.dropScopes = savedScopes, savedDrops
		g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedFnN
		g.monoSubst = savedSubst
	}

	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		args[i] = g.genExprAs(a, concreteSig.Params[i], span)
		g.markMoved(a)
	}
	return fmt.Sprintf("%s(%s)", mangled, strings.Join(args, ", "))
}

func (g *optCodegen) genModCall(mod, name string, ex *CallExpr, span Span) string {
	arg := func(i int) string { return g.genExpr(ex.Args[i]) }
	switch mod {
	case "simd":
		switch name {
		case "f64x4":
			return fmt.Sprintf("v_simd_f64x4((double)(%s), (double)(%s), (double)(%s), (double)(%s))", arg(0), arg(1), arg(2), arg(3))
		case "i64x4":
			return fmt.Sprintf("v_simd_i64x4(%s, %s, %s, %s)", arg(0), arg(1), arg(2), arg(3))
		case "dot":
			return fmt.Sprintf("v_simd_dot(%s, %s)", arg(0), arg(1))
		case "sum":
			return fmt.Sprintf("v_simd_sum(%s)", arg(0))
		case "add":
			return fmt.Sprintf("v_simd_add(%s, %s)", arg(0), arg(1))
		case "sub":
			return fmt.Sprintf("v_simd_sub(%s, %s)", arg(0), arg(1))
		case "mul":
			return fmt.Sprintf("v_simd_mul(%s, %s)", arg(0), arg(1))
		case "scale":
			return fmt.Sprintf("v_simd_scale(%s, (double)(%s))", arg(0), arg(1))
		case "fma":
			return fmt.Sprintf("v_simd_fma(%s, %s, %s)", arg(0), arg(1), arg(2))
		case "dot_i64":
			return fmt.Sprintf("v_simd_dot_i64(%s, %s)", arg(0), arg(1))
		case "add_i64":
			return fmt.Sprintf("v_simd_add_i64(%s, %s)", arg(0), arg(1))
		case "div":
			return fmt.Sprintf("v_simd_div(%s, %s)", arg(0), arg(1))
		case "min":
			return fmt.Sprintf("v_simd_min(%s, %s)", arg(0), arg(1))
		case "max":
			return fmt.Sprintf("v_simd_max(%s, %s)", arg(0), arg(1))
		case "sqrt":
			return fmt.Sprintf("v_simd_sqrt(%s)", arg(0))
		case "exp":
			return fmt.Sprintf("v_simd_exp(%s)", arg(0))
		case "relu":
			return fmt.Sprintf("v_simd_relu(%s)", arg(0))
		case "matmul":
			return fmt.Sprintf("v_simd_matmul(%s, %s, %s, %s, %s)", arg(0), arg(1), arg(2), arg(3), arg(4))
		case "backend":
			return "v_simd_backend()"
		case "gpu_available":
			return "v_simd_gpu_available()"
		}
	case "array":
		switch name {
		case "f64":
			if ll, ok := ex.Args[0].(*ListLit); ok && len(ll.Elems) == 0 {
				return "VVec_f64_new()"
			}
			return arg(0)
		case "i64":
			if ll, ok := ex.Args[0].(*ListLit); ok && len(ll.Elems) == 0 {
				return "VVec_i64_new()"
			}
			return arg(0)
		case "u8":
			if ll, ok := ex.Args[0].(*ListLit); ok && len(ll.Elems) == 0 {
				return "VVec_u8_new()"
			}
			return arg(0)
		}
	case "arena":
		if name == "new" {
			return "v_arena_new()"
		}
	case "raw":
		switch name {
		case "alloc":
			return fmt.Sprintf("v_raw_alloc(%s)", arg(0))
		case "ptr":
			return fmt.Sprintf("v_raw_ptr(%s, %s)", arg(0), arg(1))
		case "from_string":
			return fmt.Sprintf("v_raw_from_str(%s)", arg(0))
		}
	case "math":
		switch name {
		case "max":
			c, _ := g.covMinMax(ex, span, false)
			return c
		case "min":
			c, _ := g.covMinMax(ex, span, true)
			return c
		case "sqrt":
			return fmt.Sprintf("sqrt((double)(%s))", arg(0))
		case "sin":
			return fmt.Sprintf("sin((double)(%s))", arg(0))
		case "cos":
			return fmt.Sprintf("cos((double)(%s))", arg(0))
		case "tan":
			return fmt.Sprintf("tan((double)(%s))", arg(0))
		case "floor":
			return fmt.Sprintf("vrt_f2i(floor((double)(%s)))", arg(0))
		case "ceil":
			return fmt.Sprintf("vrt_f2i(ceil((double)(%s)))", arg(0))
		case "pow":
			return fmt.Sprintf("pow((double)(%s), (double)(%s))", arg(0), arg(1))
		case "log":
			return fmt.Sprintf("log((double)(%s))", arg(0))
		case "log10":
			return fmt.Sprintf("log10((double)(%s))", arg(0))
		case "exp":
			return fmt.Sprintf("exp((double)(%s))", arg(0))
		case "atan2":
			return fmt.Sprintf("atan2((double)(%s), (double)(%s))", arg(0), arg(1))
		case "tanh":
			return fmt.Sprintf("tanh((double)(%s))", arg(0))
		case "sinh":
			return fmt.Sprintf("sinh((double)(%s))", arg(0))
		case "cosh":
			return fmt.Sprintf("cosh((double)(%s))", arg(0))
		case "abs":
			if g.typeOf(ex.Args[0]).Kind == "int" {
				return fmt.Sprintf("vrt_iabs((int64_t)(%s))", arg(0))
			}
			return fmt.Sprintf("fabs((double)(%s))", arg(0))
		case "round":
			return fmt.Sprintf("vrt_f2i(round((double)(%s)))", arg(0))
		}
	case "random":
		switch name {
		case "seed":
			return fmt.Sprintf("v_rand_seed(%s)", arg(0))
		case "rand":
			return "v_rand_f64()"
		case "randint":
			return fmt.Sprintf("v_rand_int(%s, %s)", arg(0), arg(1))
		}
	case "io":
		switch name {
		case "write_file":
			return fmt.Sprintf("v_io_write_file(%s, %s)", arg(0), arg(1))
		case "read_file":
			return fmt.Sprintf("v_io_read_file(%s)", arg(0))
		}
	case "time":
		if name == "now" || name == "time" {
			return "v_time_now()"
		}
	case "os":
		if name == "exit" {
			return fmt.Sprintf("exit((int)(%s))", arg(0))
		}
		if name == "basename" {
			return fmt.Sprintf("vrt_os_basename(%s)", arg(0))
		}
		if name == "dirname" {
			return fmt.Sprintf("vrt_os_dirname(%s)", arg(0))
		}
		if name == "extname" {
			return fmt.Sprintf("vrt_os_extname(%s)", arg(0))
		}
		if name == "exists" {
			return fmt.Sprintf("vrt_os_exists(%s)", arg(0))
		}
		if name == "is_dir" {
			return fmt.Sprintf("vrt_os_is_dir(%s)", arg(0))
		}
		if name == "cwd" {
			return "vrt_os_cwd()"
		}
		if name == "join" {
			parts := make([]string, len(ex.Args))
			for i := range ex.Args {
				parts[i] = arg(i)
			}
			return fmt.Sprintf("vrt_os_join(%d, %s)", len(ex.Args), strings.Join(parts, ", "))
		}
		if name == "stat" {
			if g.opts.Freestanding {
				g.fail(span, "os.stat is not supported in --freestanding mode")
			}
			g.dataInit()
			return fmt.Sprintf("v_os_stat_json(%s)", arg(0))
		}
		if name == "rename" {
			if g.opts.Freestanding {
				g.fail(span, "os.rename is not supported in --freestanding mode")
			}
			o := g.temp()
			g.emit(fmt.Sprintf("    VStr %s = %s;", o, arg(0)))
			return fmt.Sprintf("vrt_os_rename(%s, %s)", o, arg(1))
		}
		if name == "walk" {
			if g.opts.Freestanding {
				g.fail(span, "os.walk is not supported in --freestanding mode")
			}
			return fmt.Sprintf("vrt_os_walk(%s)", arg(0))
		}
	}
	g.fail(span, "stdlib call %s.%s not yet supported in --opt (use --native)", mod, name)
	return "0"
}

func (g *optCodegen) emitPrintValue(w *strings.Builder, code string, t *VType, span Span, quoted bool) {
	if t == nil || g.optDataPrint(w, code, t, quoted) {
		return
	}
	if g.sysPrint(w, code, t, span, quoted) {
		return
	}
	t = g.genPrintType(t)
	if g.covPrint(w, code, t, span, quoted) {
		return
	}
	switch t.Kind {
	case "ref":
		g.emitPrintValue(w, "(*("+code+"))", t.Elem, span, quoted)
	case "cptr":
		g.emitPrintCPtr(w, code, t)
	case "int":
		fmt.Fprintf(w, "    v_print_i64(%s);\n", code)
	case "float":
		fmt.Fprintf(w, "    v_print_f64(%s);\n", code)
	case "bool":
		fmt.Fprintf(w, "    v_print_bool(%s);\n", code)
	case "bigint":
		g.bigNeed(span)
		fmt.Fprintf(w, "    v_print_bigint(%s);\n", code)
	case "decimal":
		g.bigNeed(span)
		fmt.Fprintf(w, "    v_print_decimal(%s);\n", code)
	case "string":
		if quoted {
			fmt.Fprintf(w, "    vrt_print_str_q(%s);\n", code)
		} else {
			fmt.Fprintf(w, "    v_print_str(%s);\n", code)
		}
	case "list", "fixedarray":
		switch t.Elem.Kind {
		case "int":
			fmt.Fprintf(w, "    v_print_vec_i64(%s);\n", code)
		case "float":
			fmt.Fprintf(w, "    v_print_vec_f64(%s);\n", code)
		case "bool":
			fmt.Fprintf(w, "    v_print_vec_bool(%s);\n", code)
		case "string":
			fmt.Fprintf(w, "    v_print_vec_str(%s);\n", code)
		default:
			// Nested lists, lists of structs / enums / tuples / options / maps.
			tmp, idx := g.temp(), g.temp()
			fmt.Fprintf(w, "    { %s %s = %s; putchar('['); for (int64_t %s = 0; %s < %s.len; %s++) { if (%s > 0) fputs(\", \", stdout);\n", g.cType(t, span), tmp, code, idx, idx, tmp, idx, idx)
			g.emitPrintValue(w, fmt.Sprintf("%s.data[%s]", tmp, idx), t.Elem, span, true)
			fmt.Fprintf(w, "    } putchar(']'); }\n")
		}
	case "map":
		// Keys in sorted (printed-form) order, exactly like the interpreter.
		kt, vt := t.Key, t.Val
		if kt == nil || kt.Kind == "any" {
			kt = tString
		}
		if vt == nil || vt.Kind == "any" {
			if !g.opts.Freestanding {
				g.dataInit()
			}
			vt = tJSON
		}
		mc := g.cType(t, span)
		tmp, ord, idx := g.temp(), g.temp(), g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; int64_t* %s = %s_order(%s); putchar('{'); for (int64_t %s = 0; %s < %s.len; %s++) { if (%s > 0) fputs(\", \", stdout);\n", mc, tmp, code, ord, mc, tmp, idx, idx, tmp, idx, idx)
		g.emitPrintValue(w, fmt.Sprintf("%s.keys[%s[%s]]", tmp, ord, idx), kt, span, true)
		fmt.Fprintf(w, "    fputs(\": \", stdout);\n")
		g.emitPrintValue(w, fmt.Sprintf("%s.vals[%s[%s]]", tmp, ord, idx), vt, span, true)
		fmt.Fprintf(w, "    } putchar('}'); free(%s); }\n", ord)
	case "none":
		fmt.Fprintf(w, "    fputs(\"none\", stdout);\n")
	case "chan", "fiber":
		fmt.Fprintf(w, "    fputs(\"<%s>\", stdout);\n", t.Kind)
	case "array":
		if t.Name == "f64" {
			fmt.Fprintf(w, "    v_print_vec_f64(%s);\n", code)
		} else {
			fmt.Fprintf(w, "    v_print_vec_i64(%s);\n", code)
		}
	case "struct":
		fmt.Fprintf(w, "    v_print_S_%s(%s);\n", t.Name, code)
	case "enum":
		fmt.Fprintf(w, "    v_print_E_%s(%s);\n", t.Name, code)
	case "tuple":
		tmp := g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; putchar('(');\n", g.cType(t, span), tmp, code)
		for i, p := range t.Params {
			if i > 0 {
				fmt.Fprintf(w, "    fputs(\", \", stdout);\n")
			}
			g.emitPrintValue(w, fmt.Sprintf("%s.f%d", tmp, i), p, span, true)
		}
		if len(t.Params) == 1 {
			fmt.Fprintf(w, "    putchar(',');\n")
		}
		fmt.Fprintf(w, "    putchar(')'); }\n")
	case "option":
		tmp := g.temp()
		// a present option prints as the value it holds
		fmt.Fprintf(w, "    { %s %s = %s; if (!%s.some) { fputs(\"none\", stdout); } else { ", g.cType(t, span), tmp, code, tmp)
		g.emitPrintValue(w, tmp+".val", t.Elem, span, quoted)
		fmt.Fprintf(w, "    } }\n")
	case "result":
		tmp := g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; if (%s.ok) { fputs(\"Ok(\", stdout); ", g.cType(t, span), tmp, code, tmp)
		g.emitPrintValue(w, tmp+".ok_val", t.Elem, span, true)
		fmt.Fprintf(w, "    putchar(')'); } else { fputs(\"Err(\", stdout); ")
		g.emitPrintValue(w, tmp+".err_val", t.Val, span, true)
		fmt.Fprintf(w, "    putchar(')'); } }\n")
	default:
		if t.Kind == "any" && g.data != nil {
			// A dynamically typed value already boxed as json.
			g.emitPrintValue(w, code, tJSON, span, quoted)
			return
		}
		g.fail(span, "print of a value of type %s is not supported in --opt (annotate its type, or use --native)", t)
	}
}

// patHasOptLike reports whether a pattern contains a Some/Ok/Err
// sub-pattern (possibly nested in a tuple/list/enum pattern).
func patHasOptLike(p Pattern) bool {
	switch pp := p.(type) {
	case *PatSome, *PatOk, *PatErr:
		return true
	case *PatTuple:
		for _, el := range pp.Elems {
			if patHasOptLike(el) {
				return true
			}
		}
	case *PatList:
		for _, px := range pp.Elems {
			if patHasOptLike(px) {
				return true
			}
		}
	case *PatEnum:
		for _, ap := range pp.Args {
			if patHasOptLike(ap) {
				return true
			}
		}
	}
	return false
}

func (g *optCodegen) genMatch(ex *MatchExpr, span Span) string {
	st := g.typeOf(ex.Scr)
	rt := g.typeOf(ex)
	if st != nil && (st.Kind == "json" || st.Kind == "any") {
		for _, arm := range ex.Arms {
			for _, pat := range arm.Patterns {
				if patHasOptLike(pat) {
					// A json value has no .some/.ok field to test;
					// matching option/result patterns on dynamic
					// values is a --native/VM feature in --opt.
					g.fail(span, "matching Some/Ok/Err patterns on a dynamically typed (any/json) value is not supported in --opt (use --native)")
				}
			}
		}
	}
	if rt != nil && rt.Kind == "json" {
		if g.opts.Freestanding {
			g.fail(span, "match with heterogeneous arm types is not supported in --freestanding mode")
		}
		g.dataInit()
	}
	scrTmp := g.temp()
	resTmp := g.temp()
	matchedTmp := g.temp()
	g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(st, span), scrTmp, g.genExpr(ex.Scr)))
	if rt.Kind != "void" {
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), resTmp, g.zeroC(rt, span)))
	}
	g.emit(fmt.Sprintf("    bool %s = false;", matchedTmp))
	for _, arm := range ex.Arms {
		g.emit(fmt.Sprintf("    if (!%s) {", matchedTmp))
		for _, pat := range arm.Patterns {
			g.emit(fmt.Sprintf("        if (!%s) {", matchedTmp))
			g.pushScope()
			conds := g.genPatCheck(pat, scrTmp, st, span)
			if arm.Guard != nil {
				conds = append(conds, g.genCond(arm.Guard))
			}
			cond := "true"
			if len(conds) > 0 {
				cond = strings.Join(conds, " && ")
			}
			g.emit(fmt.Sprintf("            if (%s) {", cond))
			g.emit(fmt.Sprintf("                %s = true;", matchedTmp))
			if be, ok := arm.Body.(*BlockExpr); ok {
				g.genStmtsAssign(be.Stmts, resTmp, rt)
			} else if rt.Kind != "void" {
				bc := g.genExprAs(arm.Body, rt, span)
				g.emit(fmt.Sprintf("                %s = %s;", resTmp, bc))
			} else {
				g.emit("                " + g.genExpr(arm.Body) + ";")
			}
			g.emit("            }")
			g.popScope()
			g.emit("        }")
		}
		g.emit("    }")
	}
	// No arm matched: throw like the interpreter, naming the scrutinee.
	g.emit("    " + g.covPosSet(span) + fmt.Sprintf("if (!%s) {", matchedTmp))
	if g.opts.Freestanding || st == nil || st.Kind == "any" {
		g.emit(`        vrt_rt_error("match is non-exhaustive: no pattern matched");`)
	} else {
		valStr := g.covStrOf(scrTmp, st, span)
		g.emit(fmt.Sprintf("        vrt_raise(v_str_concat(v_str_lit(\"match is non-exhaustive: no pattern matched \", 44), %s), \"runtime error: \");", valStr))
	}
	g.emit("    }")
	if rt.Kind == "void" {
		return ""
	}
	return resTmp
}

func (g *optCodegen) genPatCheck(pat Pattern, cur string, curT *VType, span Span) []string {
	switch pp := pat.(type) {
	case *PatWildcard:
		return nil
	case *PatVar:
		cn := cIdent(pp.Name)
		g.emit(fmt.Sprintf("            %s %s = %s;", g.cType(curT, span), cn, cur))
		g.defineVar(pp.Name, &optVar{cName: cn, typ: curT})
		return nil
	case *PatLiteral:
		if _, isNone := pp.Value.(*NilLit); isNone && curT != nil && curT.Kind == "option" {
			return []string{"!" + cur + ".some"}
		}
		lc := g.genExpr(pp.Value)
		if curT != nil && curT.Kind == "json" && !g.opts.Freestanding {
			// eqExpr on a json value expects both sides boxed as json.
			g.dataInit()
			lc = g.jsonEncode(lc, g.typeOf(pp.Value), span)
		}
		return []string{g.eqExpr(cur, lc, curT, span)}
	case *PatSome:
		conds := []string{cur + ".some"}
		inner := g.genPatCheck(pp.Inner, cur+".val", curT.Elem, span)
		return append(conds, inner...)
	case *PatOk:
		conds := []string{cur + ".ok"}
		inner := g.genPatCheck(pp.Inner, cur+".ok_val", curT.Elem, span)
		return append(conds, inner...)
	case *PatErr:
		conds := []string{"!" + cur + ".ok"}
		inner := g.genPatCheck(pp.Inner, cur+".err_val", curT.Val, span)
		return append(conds, inner...)
	case *PatTuple:
		var conds []string
		for i, el := range pp.Elems {
			conds = append(conds, g.genPatCheck(el, fmt.Sprintf("%s.f%d", cur, i), curT.Params[i], span)...)
		}
		return conds
	case *PatEnum:
		info := g.enumInfos[g.genPatEnumName(pp.EnumName, curT)]
		vi := enumVariantIndex(info, pp.Variant)
		fts := info.Variants[pp.Variant]
		conds := []string{fmt.Sprintf("(%s.tag == %d)", cur, vi)}
		for i, ap := range pp.Args {
			conds = append(conds, g.genPatCheck(ap, fmt.Sprintf("%s.u.v%d.f%d", cur, vi, i), fts[i], span)...)
		}
		return conds
	case *PatList:
		elemT := tAny
		if curT != nil && curT.Kind == "list" {
			elemT = curT.Elem
		}
		conds := []string{fmt.Sprintf("(%s.len == %d)", cur, len(pp.Elems))}
		for i, el := range pp.Elems {
			conds = append(conds, g.genPatCheck(el, fmt.Sprintf("%s.data[%d]", cur, i), elemT, span)...)
		}
		return conds
	case *PatStruct:
		var conds []string
		info := g.structInfos[curT.Name]
		for _, f := range pp.Fields {
			var ft *VType = tAny
			if info != nil {
				ft = info.Fields[f.Name]
			}
			sub := f.Pat
			if sub == nil {
				sub = &PatVar{Name: f.Name}
			}
			conds = append(conds, g.genPatCheck(sub, fmt.Sprintf("%s.%s", cur, cIdent(f.Name)), ft, span)...)
		}
		return conds
	}
	return nil
}

// compileOptBinary compiles Vanta source through C11 + clang/cc -O3 into binPath.
func compileOptBinary(src, file, binPath string) error {
	return compileOptBinaryWithOpts(src, file, binPath, false)
}

// compileOptBinarySandbox is compileOptBinary with a sandbox config: the
// generated main installs rlimits, permission-denied entry points raise the
// sandbox errors, and extern decls are rejected unless FFI is allowed.
func compileOptBinarySandbox(src, file, binPath string, sb *SandboxConfig) error {
	return compileOptArtifact(src, file, binPath, optBuildOpts{Sandbox: sb})
}

// compileOptBinarySandboxTuning is compileOptBinarySandbox with measured
// tuning flags (--lto/--vec/--pgo-*) carried on tuning (see opt_flags.go).
func compileOptBinarySandboxTuning(src, file, binPath string, sb *SandboxConfig, tuning optBuildOpts) error {
	tuning.Sandbox = sb
	return compileOptArtifact(src, file, binPath, tuning)
}

// compileOptBinaryWithOpts compiles Vanta source through C11 + clang/cc into binPath.
// When debugInfo is true, emits `#line` mappings and compiles with `-g -O0` for LLDB/GDB DWARF debugging.
func compileOptBinaryWithOpts(src, file, binPath string, debugInfo bool) error {
	return compileOptArtifact(src, file, binPath, optBuildOpts{Debug: debugInfo})
}

// optOpenSSL is the result of probing for a usable OpenSSL (headers + libs).
type optOpenSSL struct {
	have    bool
	cflags  []string // -DVRT_HAVE_OPENSSL plus any -I flags
	ldflags []string // -L/-l flags for -lssl -lcrypto
}

var (
	optSSLProbeMu    sync.Mutex
	optSSLProbeCache = map[string]optOpenSSL{}
)

// optProbeOpenSSL compiles+links a tiny OpenSSL client snippet with cc and
// reports the flags that worked: first the default search paths, then
// pkg-config's, then well-known prefixes (/opt/homebrew, /usr/local, /usr).
// Results are cached per compiler. VANTA_OPT_NO_OPENSSL forces "unavailable".
func optProbeOpenSSL(cc string) optOpenSSL {
	if os.Getenv("VANTA_OPT_NO_OPENSSL") != "" {
		return optOpenSSL{}
	}
	optSSLProbeMu.Lock()
	defer optSSLProbeMu.Unlock()
	if v, ok := optSSLProbeCache[cc]; ok {
		return v
	}
	res := optProbeOpenSSLUncached(cc)
	optSSLProbeCache[cc] = res
	return res
}

func optProbeOpenSSLUncached(cc string) optOpenSSL {
	const snippet = "#include <openssl/ssl.h>\nint main(void) { SSL_CTX* c = SSL_CTX_new(TLS_client_method()); (void)c; return 0; }\n"
	dir, err := os.MkdirTemp("", "vanta-ssl-*")
	if err != nil {
		return optOpenSSL{}
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "probe.c")
	exe := filepath.Join(dir, "probe")
	if err := os.WriteFile(src, []byte(snippet), 0644); err != nil {
		return optOpenSSL{}
	}
	try := func(extra []string) bool {
		args := append([]string{"-std=c11"}, extra...)
		args = append(args, "-o", exe, src, "-lssl", "-lcrypto")
		return exec.Command(cc, args...).Run() == nil
	}
	mk := func(cflags, ldflags []string) optOpenSSL {
		return optOpenSSL{have: true,
			cflags:  append([]string{"-DVRT_HAVE_OPENSSL"}, cflags...),
			ldflags: append(append([]string{}, ldflags...), "-lssl", "-lcrypto")}
	}
	if try(nil) {
		return mk(nil, nil)
	}
	if pc, err := exec.LookPath("pkg-config"); err == nil {
		if out, err := exec.Command(pc, "--cflags", "--libs", "openssl").Output(); err == nil {
			var cflags, ldflags []string
			for _, f := range strings.Fields(string(out)) {
				switch {
				case strings.HasPrefix(f, "-I"):
					cflags = append(cflags, f)
				case strings.HasPrefix(f, "-L"), strings.HasPrefix(f, "-l"):
					ldflags = append(ldflags, f)
				}
			}
			if try(append(append([]string{}, cflags...), ldflags...)) {
				return mk(cflags, ldflags)
			}
		}
	}
	for _, p := range []string{"/opt/homebrew", "/usr/local", "/usr"} {
		if _, err := os.Stat(filepath.Join(p, "include", "openssl", "ssl.h")); err != nil {
			continue
		}
		cflags := []string{"-I" + filepath.Join(p, "include")}
		ldflags := []string{"-L" + filepath.Join(p, "lib")}
		if try(append(append([]string{}, cflags...), ldflags...)) {
			return mk(cflags, ldflags)
		}
	}
	return optOpenSSL{}
}

// compileOptArtifact builds an executable, C-ABI static/shared library (+ .h header),
// or zero-libc freestanding object file (+ .h header) via Clang/LLVM.
// opts.Target cross-compiles via clang --target (opt_target.go);
// opts.Reproducible / SOURCE_DATE_EPOCH make the output reproducible.
func compileOptArtifact(src, file, outPath string, opts optBuildOpts) error {
	// Validate the cross target and the reproducible epoch first, so
	// unsupported configurations fail with a clear structured error
	// (VANTA090 / exit 3) instead of a raw clang failure.
	canonicalTarget, terr := validateOptTarget(opts.Target)
	if terr != nil {
		return wrapBackendError(errKindUnsupported, terr)
	}
	opts.Target = canonicalTarget
	isCross := optIsCrossTarget(canonicalTarget)
	repro, rerr := optReproEffective(opts)
	if rerr != nil {
		return wrapBackendError(errKindUnsupported, fmt.Errorf("vanta --opt: %s", rerr.Error()))
	}
	prog, err := ParseSource(src, file)
	if err != nil {
		return err
	}
	if prog, err = optFlattenImports(prog, file); err != nil {
		return err
	}
	ffiCFlags, ffiLDFlags := optFFIFlags(prog, file)
	cSrc, hdrSrc, err := TranspileOptCEx(prog, file, opts)
	if err != nil {
		return err
	}
	if repro.enabled {
		// Strip absolute source paths from the generated C's embedded
		// "file:line:col" strings (clang prefix maps cannot rewrite
		// string literals) before the cache key and compilation.
		cSrc, hdrSrc = optNormalizeReproPaths(cSrc, hdrSrc, file)
	}
	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, err = exec.LookPath("cc")
		if err != nil {
			return fmt.Errorf("vanta --opt: neither `clang` nor `cc` found in PATH")
		}
	}
	if canonicalTarget != "" && !optIsClangDriver(cc) {
		return wrapBackendError(errKindUnsupported, fmt.Errorf("vanta --opt: --target=%s requires a clang driver (found %q); gcc/cc do not accept clang-style --target triples — install clang, or omit --target for a host build", canonicalTarget, cc))
	}
	// Measured tuning flags (opt_flags.go): absolutize PGO paths and hash
	// the --pgo-use profile before the cache key is computed, so the key
	// covers the exact profile contents consumed.
	if err := optNormalizeTuningFlags(&opts); err != nil {
		return wrapBackendError(errKindToolchain, err)
	}
	// Content-addressed artifact cache (opt_cache.go): keyed on the
	// generated C, compiler identity/version, and effective flags. On a
	// hit the clang invocation is skipped entirely; VANTA_NO_CACHE=1 or
	// any probe failure compiles exactly as before.
	kind := optArtifactKind(opts, outPath)
	// Executable builds link OpenSSL when the probe finds it, so https works;
	// lib/freestanding builds keep the runtime's "TLS unavailable" error.
	// Resolved before the cache key so the flags are part of the key.
	ccCFlags, ccLDFlags := ffiCFlags, ffiLDFlags
	// The OpenSSL probe links a host executable, so it is only valid
	// for host builds; cross builds keep the runtime's TLS-unavailable
	// path unless the user supplies cross flags via FFI annotations.
	if kind == "exe" && !isCross && strings.Contains(cSrc, "static VHttpResp* vrt_http_do") {
		if ssl := optProbeOpenSSL(cc); ssl.have {
			ccCFlags = append(append([]string{}, ffiCFlags...), ssl.cflags...)
			ccLDFlags = append(append([]string{}, ffiLDFlags...), ssl.ldflags...)
		}
	}
	if opts.DepHash == "" {
		opts.DepHash = optDepHash(file)
	}
	cacheDir, cacheKey := "", ""
	if optCacheEnabled() {
		if ver, ok := optCCVersion(cc); ok {
			if d, derr := optCacheDir(); derr == nil {
				keyC, keyLD := ffiCFlags, ffiLDFlags
				switch kind {
				case "freestanding-obj", "lib-static":
					keyLD = nil
				case "exe":
					keyC, keyLD = ccCFlags, ccLDFlags
				}
				cacheDir = d
				cacheKey = optCacheKey(cSrc, hdrSrc, opts, kind, cc, ver, keyC, keyLD)
			}
		}
	}
	if cacheKey != "" {
		if data, hit := optCacheLookup(cacheDir, cacheKey); hit {
			if os.Getenv("VANTA_KEEP_OPT") != "" {
				os.WriteFile(outPath+".c", []byte(cSrc), 0644)
			}
			if err := optCacheInstall(outPath, data, optCachePerm(kind)); err != nil {
				return err
			}
			if kind != "exe" {
				hdrPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".h"
				return os.WriteFile(hdrPath, []byte(hdrSrc), 0644)
			}
			return nil
		}
	}
	// Cache miss (or cache disabled): resolve --lto/--vec/--pgo-* against
	// this compiler. Probing happens here, after the lookup, so warm
	// builds never pay for it; an honored-flag failure is a hard error,
	// never a silent drop to a plain build.
	extraFlags, ferr := optExtraCompileFlags(cc, &opts)
	if ferr != nil {
		return wrapBackendError(errKindToolchain, ferr)
	}
	dir, err := os.MkdirTemp("", "vanta-opt-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cFile := filepath.Join(dir, "main.c")
	if err := os.WriteFile(cFile, []byte(cSrc), 0644); err != nil {
		return err
	}
	if os.Getenv("VANTA_KEEP_OPT") != "" {
		keep := outPath + ".c"
		os.WriteFile(keep, []byte(cSrc), 0644)
	}
	// Cross builds probe the target first (compile-only, so a missing
	// cross sysroot or target support is a clear VANTA090, exit 3).
	if isCross {
		if perr := optProbeCrossTarget(cc, canonicalTarget, opts.Freestanding); perr != nil {
			return wrapBackendError(errKindUnsupported, perr)
		}
	}
	// Flags applied to every compile below: --target plus reproducible
	// prefix maps (temp build dir, working dir, source dir).
	prefixDirs := []string{dir, filepath.Dir(file)}
	if wd, werr := os.Getwd(); werr == nil {
		prefixDirs = append(prefixDirs, wd)
	}
	prefix := optPrefixFlags(canonicalTarget, repro, prefixDirs)
	withPrefix := func(args []string) []string {
		return append(append([]string{}, prefix...), args...)
	}
	// Reproducible non-debug links are stripped (objects/archives are
	// never stripped: their symbol tables are the point).
	stripFlag := []string{}
	if repro.enabled && !opts.Debug {
		stripFlag = []string{"-s"}
	}
	// On a cache miss with the cache enabled, the compiler builds into a
	// staging file (extension preserved for lib kind detection); finish
	// stores it in the cache and installs it to outPath atomically. With
	// the cache disabled buildOut == outPath and finish only writes the
	// .h sidecar for lib/freestanding builds, as before.
	buildOut := outPath
	if cacheKey != "" {
		buildOut = filepath.Join(dir, "artifact"+filepath.Ext(outPath))
	}
	finish := func() error {
		if buildOut != outPath {
			data, rerr := os.ReadFile(buildOut)
			if rerr != nil {
				return rerr
			}
			optCacheStore(cacheDir, cacheKey, data)
			if ierr := optCacheInstall(outPath, data, optCachePerm(kind)); ierr != nil {
				return ierr
			}
		}
		if kind != "exe" {
			hdrPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".h"
			return os.WriteFile(hdrPath, []byte(hdrSrc), 0644)
		}
		return nil
	}
	if opts.Freestanding {
		args := []string{"-O3", "-std=c11", "-fwrapv", "-ffreestanding", "-fno-builtin", "-ffp-contract=off", "-DNDEBUG", "-c", "-o", buildOut, cFile}
		if opts.Debug {
			args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffreestanding", "-fno-builtin", "-ffp-contract=off", "-c", "-o", buildOut, cFile}
		}
		out, cerr := optCmd(repro, cc, optCCArgs(withPrefix(args), optWithExtraFlags(extraFlags, ffiCFlags), nil, false)...).CombinedOutput()
		if cerr != nil {
			return wrapBackendError(errKindToolchain, fmt.Errorf("freestanding C compilation failed:\n%s", string(out)))
		}
		return finish()
	}
	if opts.Lib {
		ext := filepath.Ext(outPath)
		if ext == ".dylib" || ext == ".so" {
			args := []string{"-O3", "-std=c11", "-fwrapv", "-shared", "-fPIC", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", buildOut, cFile, "-lm"}
			if opts.Debug {
				args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-shared", "-fPIC", "-ffp-contract=off", "-pthread", "-o", buildOut, cFile, "-lm"}
			}
			args = append(withPrefix(args), stripFlag...)
			out, cerr := optCmd(repro, cc, optCCArgs(args, optWithExtraFlags(extraFlags, ffiCFlags), ffiLDFlags, true)...).CombinedOutput()
			if cerr != nil {
				return wrapBackendError(errKindToolchain, fmt.Errorf("shared library compilation failed:\n%s", string(out)))
			}
		} else {
			objFile := filepath.Join(dir, "vanta_lib.o")
			args := []string{"-O3", "-std=c11", "-fwrapv", "-fPIC", "-ffp-contract=off", "-DNDEBUG", "-c", "-o", objFile, cFile}
			if opts.Debug {
				args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-fPIC", "-ffp-contract=off", "-c", "-o", objFile, cFile}
			}
			out, cerr := optCmd(repro, cc, optCCArgs(withPrefix(args), optWithExtraFlags(extraFlags, ffiCFlags), nil, false)...).CombinedOutput()
			if cerr != nil {
				return wrapBackendError(errKindToolchain, fmt.Errorf("static library compilation failed:\n%s", string(out)))
			}
			// Cross/reproducible archives prefer llvm-ar (deterministic
			// zero timestamps/uids, target-neutral archive format);
			// ZERO_AR_DATE=1 zeroes member timestamps on BSD ar.
			arBin := ""
			if isCross || repro.enabled {
				if p, aerr := exec.LookPath("llvm-ar"); aerr == nil {
					arBin = p
				}
			}
			if arBin == "" {
				p, aerr := exec.LookPath("ar")
				if aerr != nil {
					return wrapBackendError(errKindToolchain, fmt.Errorf("vanta build --opt --lib: `ar` not found in PATH"))
				}
				arBin = p
			}
			arCmd := exec.Command(arBin, "rcs", buildOut, objFile)
			if isCross || repro.enabled {
				arCmd.Env = append(os.Environ(), append([]string{"ZERO_AR_DATE=1"}, repro.env()...)...)
			}
			out2, cerr2 := arCmd.CombinedOutput()
			if cerr2 != nil {
				return wrapBackendError(errKindToolchain, fmt.Errorf("ar archive failed:\n%s", string(out2)))
			}
		}
		return finish()
	}
	// Sandbox -D guards last: the OpenSSL probe above rebuilds ccCFlags.
	if opts.Sandbox.Active() {
		if opts.Sandbox.MemLimitMB > 0 {
			ccCFlags = append(ccCFlags, fmt.Sprintf("-DVRT_SANDBOX_MEM_BYTES=%dLL", opts.Sandbox.MemLimitMB<<20))
		}
		if !opts.Sandbox.AllowNet {
			ccCFlags = append(ccCFlags, "-DVRT_SANDBOX_NO_NET=1")
		}
		if !opts.Sandbox.AllowProc {
			ccCFlags = append(ccCFlags, "-DVRT_SANDBOX_NO_PROC=1")
		}
		if !opts.Sandbox.AllowWrite {
			ccCFlags = append(ccCFlags, "-DVRT_SANDBOX_NO_WRITE=1")
		}
	}
	var args []string
	if opts.Debug {
		args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffp-contract=off", "-pthread", "-o", buildOut, cFile, "-lm"}
	} else if isCross || repro.enabled {
		// -march=native/-mcpu=native would bake in this host's CPU (and
		// is meaningless for a foreign target): generic code only.
		args = []string{"-O3", "-std=c11", "-fwrapv", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", buildOut, cFile, "-lm"}
	} else {
		args = []string{"-O3", "-std=c11", "-fwrapv", optNativeArchFlag(runtime.GOARCH), "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", buildOut, cFile, "-lm"}
	}
	// Sanitizer test builds (VANTA_OPT_TSAN / VANTA_OPT_ASAN / VANTA_OPT_UBSAN):
	// see optSanitizerArgs in opt_fiber.go. The retry below reuses the same
	// sanitizer arguments so a compile failure cannot silently degrade to a
	// non-sanitized binary. Tuning flags cannot combine with sanitizers
	// (optExtraCompileFlags rejects the combination), so extraFlags is
	// always empty on the sanitizer path; on the normal path the retry
	// below drops only the native-arch flag, never a requested tuning
	// flag (both attempts go through optWithExtraFlags).
	sanArgs := optSanitizerArgs(buildOut, cFile)
	if sanArgs != nil {
		args = sanArgs
	} else if len(stripFlag) > 0 {
		args = append(args, stripFlag...)
	}
	args = withPrefix(args)
	cmd := optCmd(repro, cc, optCCArgs(args, optWithExtraFlags(extraFlags, ccCFlags), ccLDFlags, true)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Retry without native arch flag for portable compilers (the
		// --target/reproducible prefix flags are kept in both attempts).
		var fallback []string
		if sanArgs != nil {
			fallback = sanArgs
		} else if opts.Debug {
			fallback = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffp-contract=off", "-pthread", "-o", buildOut, cFile, "-lm"}
		} else {
			fallback = []string{"-O3", "-std=c11", "-fwrapv", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", buildOut, cFile, "-lm"}
		}
		if sanArgs == nil && len(stripFlag) > 0 {
			fallback = append(fallback, stripFlag...)
		}
		cmd2 := optCmd(repro, cc, optCCArgs(withPrefix(fallback), optWithExtraFlags(extraFlags, ccCFlags), ccLDFlags, true)...)
		out2, err2 := cmd2.CombinedOutput()
		if err2 != nil {
			return wrapBackendError(errKindToolchain, fmt.Errorf("C compilation failed:\n%s\n%s", string(out), string(out2)))
		}
	}
	return finish()
}

func optNativeArchFlag(goarch string) string {
	switch goarch {
	case "arm64", "arm":
		return "-mcpu=native"
	default:
		return "-march=native"
	}
}

var _ = sort.Strings
