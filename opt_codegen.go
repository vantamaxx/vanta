// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Zero-GC Optimizing C11/LLVM-Clang AOT Backend (`vanta build --opt`, `vanta run --opt`).
// Compiles statically typed Vanta programs directly to zero-GC C11 with:
// - Stack-allocated value structs, tagged-union enums, and tuples
// - Unboxed contiguous typed vectors (int64_t, double, uint8_t, VStr, structs/enums)
// - Bump-arena fast string formatting & single-allocation join
// - Hardware-vectorized SIMD loops (#pragma clang loop vectorize(enable))
// - Deterministic RAII scope-exit drops
// - Compiled via clang -O3 -mcpu=native (or cc -O3)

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
#include <setjmp.h>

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
typedef struct VTry { jmp_buf jb; struct VTry* prev; } VTry;
static _Thread_local VTry* vrt_try_top = NULL;
static _Thread_local VStr v_exc_msg;
static _Thread_local const char* vrt_exc_kind = "uncaught exception: ";
// Locals mutated inside a try body have their address published here so the C
// compiler must keep them in memory across setjmp/longjmp (no stale registers).
static _Thread_local void* volatile vrt_escape_sink;
#define V_KEEP(p) (vrt_escape_sink = (void*)(p))

__attribute__((noinline, cold, noreturn))
static void vrt_raise(VStr msg, const char* uncaught_prefix) {
    VTry* t = vrt_try_top;
    if (t) {
        v_exc_msg = msg;
        vrt_exc_kind = uncaught_prefix;
        vrt_try_top = t->prev;
        longjmp(t->jb, 1);
    }
    fflush(stdout);
    fprintf(stderr, "%s%.*s\n", uncaught_prefix, (int)msg.len, msg.data);
    exit(1);
}
__attribute__((noinline, cold, noreturn))
static void v_throw_str(VStr msg) { vrt_raise(msg, "uncaught exception: "); }
__attribute__((noinline, cold, noreturn))
static void vrt_rt_error(const char* msg) { vrt_raise(v_str_lit(msg, (int64_t)strlen(msg)), "runtime error: "); }
__attribute__((noinline, cold, noreturn))
static void vrt_contract_fail(const char* msg, int64_t len) { vrt_raise(v_str_lit(msg, len), ""); }
__attribute__((noinline, cold, noreturn))
static void vrt_die(const char* msg) {
    fflush(stdout);
    fprintf(stderr, "%s\n", msg);
    exit(1);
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

// ---- Defined integer semantics (wrapping; checked division and shifts) ----
static inline int64_t vrt_idiv(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("division by zero");
    if (__builtin_expect(b == -1, 0)) return (int64_t)(0u - (uint64_t)a);
    return a / b;
}
static inline int64_t vrt_imod(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) vrt_rt_error("modulo by zero");
    if (__builtin_expect(b == -1, 0)) return 0;
    return a % b;
}
static inline int64_t vrt_shl(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) {
        if (b < 0) vrt_rt_error("negative shift count");
        return 0;
    }
    return (int64_t)((uint64_t)a << b);
}
static inline int64_t vrt_shr(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) {
        if (b < 0) vrt_rt_error("negative shift count");
        return a < 0 ? -1 : 0;
    }
    return a >> b;
}
static inline int64_t vrt_iabs(int64_t a) { return a < 0 ? (int64_t)(0u - (uint64_t)a) : a; }
// float -> int: truncates, saturates at the int64 range, NaN -> 0.
static inline int64_t vrt_f2i(double d) {
    if (d != d) return 0;
    if (d >= 9223372036854775808.0) return INT64_MAX;
    if (d <= -9223372036854775808.0) return INT64_MIN;
    return (int64_t)d;
}

// ---- Bump arena for ultra-fast zero-free string & buffer allocations ----
typedef struct VChunk {
    struct VChunk* next;
    size_t cap;
    size_t used;
    char data[];
} VChunk;

typedef struct {
    VChunk* cur;
    bool freed;
} VArena;

static VArena v_str_arena = {NULL, false};

static inline void* v_arena_alloc_raw(VArena* a, size_t n) {
    if (a->freed) vrt_rt_error("use of freed arena");
    size_t align_n = (n + 7u) & ~7u;
    if (!a->cur || a->cur->used + align_n > a->cur->cap) {
        size_t cap = align_n > (4u * 1024u * 1024u) ? align_n : (4u * 1024u * 1024u);
        VChunk* ch = (VChunk*)malloc(sizeof(VChunk) + cap);
        if (!ch) vrt_die("out of memory");
        ch->next = a->cur;
        ch->cap = cap;
        ch->used = 0;
        a->cur = ch;
    }
    void* p = a->cur->data + a->cur->used;
    a->cur->used += align_n;
    return p;
}

static inline VArena* v_arena_new(void) {
    VArena* a = (VArena*)calloc(1, sizeof(VArena));
    return a;
}

static inline void v_arena_free(VArena* a) {
    if (!a || a->freed) return;
    VChunk* c = a->cur;
    while (c) {
        VChunk* nx = c->next;
        free(c);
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

static inline VStr v_str_upper(VStr s) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)s.len + 1);
    for (int64_t i = 0; i < s.len; i++) p[i] = (char)toupper((unsigned char)s.data[i]);
    p[s.len] = '\0';
    return v_str_lit(p, s.len);
}

static inline VStr v_str_lower(VStr s) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)s.len + 1);
    for (int64_t i = 0; i < s.len; i++) p[i] = (char)tolower((unsigned char)s.data[i]);
    p[s.len] = '\0';
    return v_str_lit(p, s.len);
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

static inline bool v_str_starts_with(VStr s, VStr sub) {
    return sub.len <= s.len && memcmp(s.data, sub.data, (size_t)sub.len) == 0;
}

static inline bool v_str_ends_with(VStr s, VStr sub) {
    return sub.len <= s.len && memcmp(s.data + s.len - sub.len, sub.data, (size_t)sub.len) == 0;
}

// ---- Unboxed Contiguous Typed Vectors ----
#define DEFINE_VVEC(NAME, T) \
typedef struct { T* data; int64_t len; int64_t cap; } NAME; \
static inline NAME NAME##_new(void) { NAME v = {NULL, 0, 0}; return v; } \
static inline void NAME##_grow(NAME* v, int64_t min_cap) { \
    int64_t nc = v->cap ? v->cap * 2 : 16; \
    if (nc < min_cap) nc = min_cap; \
    v->data = (T*)realloc(v->data, (size_t)nc * sizeof(T)); \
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

static inline double v_simd_dot(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.dot: length mismatch");
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    int64_t i = 0, n = av.len;
    double s0 = 0, s1 = 0, s2 = 0, s3 = 0;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (; i + 3 < n; i += 4) {
        s0 += a[i] * b[i];
        s1 += a[i+1] * b[i+1];
        s2 += a[i+2] * b[i+2];
        s3 += a[i+3] * b[i+3];
    }
    double t = (s0 + s1) + (s2 + s3);
    for (; i < n; i++) t += a[i] * b[i];
    return t;
}

static inline double v_simd_sum(VVec_f64 av) { return v_vec_f64_sum(av); }

static inline VVec_f64 v_simd_add(VVec_f64 av, VVec_f64 bv) {
    if (av.len != bv.len) vrt_rt_error("simd.add: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)malloc((size_t)n * sizeof(double)), n, n};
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
    VVec_f64 out = {(double*)malloc((size_t)n * sizeof(double)), n, n};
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
    VVec_f64 out = {(double*)malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] * b[i];
    return out;
}

static inline VVec_f64 v_simd_scale(VVec_f64 av, double k) {
    int64_t n = av.len;
    VVec_f64 out = {(double*)malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] * k;
    return out;
}

static inline VVec_f64 v_simd_fma(VVec_f64 av, VVec_f64 bv, VVec_f64 cv) {
    if (av.len != bv.len || av.len != cv.len) vrt_rt_error("simd.fma: length mismatch");
    int64_t n = av.len;
    VVec_f64 out = {(double*)malloc((size_t)n * sizeof(double)), n, n};
    const double* restrict a = av.data;
    const double* restrict b = bv.data;
    const double* restrict c = cv.data;
    double* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] * b[i] + c[i];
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
    VVec_i64 out = {(int64_t*)malloc((size_t)n * sizeof(int64_t)), n, n};
    const int64_t* restrict a = av.data;
    const int64_t* restrict b = bv.data;
    int64_t* restrict o = out.data;
    #pragma clang loop vectorize(enable) interleave(enable)
    for (int64_t i = 0; i < n; i++) o[i] = a[i] + b[i];
    return out;
}

// ---- Raw Byte Buffers ----
typedef struct {
    uint8_t* data;
    int64_t len;
    VArena* arena;
} VRawBuf;

static inline void v_check_raw_arena(VRawBuf b) {
    if (b.arena && b.arena->freed) vrt_rt_error("use of arena value after free");
}
static inline VRawBuf v_raw_alloc(int64_t n) {
    if (n < 0) n = 0;
    VRawBuf b = {(uint8_t*)calloc((size_t)(n > 0 ? n : 1), 1), n, NULL};
    return b;
}
static inline VRawBuf v_raw_from_str(VStr s) {
    VRawBuf b = {(uint8_t*)malloc((size_t)(s.len > 0 ? s.len : 1)), s.len, NULL};
    if (s.len > 0) memcpy(b.data, s.data, (size_t)s.len);
    return b;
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
    int64_t res = 1;
    while (exp > 0) {
        if (exp & 1) res *= base;
        base *= base;
        exp >>= 1;
    }
    return res;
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
    char* p = (char*)malloc((size_t)path.len + 1);
    memcpy(p, path.data, (size_t)path.len); p[path.len] = '\0';
    FILE* f = fopen(p, "wb");
    free(p);
    if (!f) vrt_rt_error("io.write_file: failed to open file");
    if (content.len > 0) fwrite(content.data, 1, (size_t)content.len, f);
    fclose(f);
}
static inline VStr v_io_read_file(VStr path) {
    char* p = (char*)malloc((size_t)path.len + 1);
    memcpy(p, path.data, (size_t)path.len); p[path.len] = '\0';
    FILE* f = fopen(p, "rb");
    free(p);
    if (!f) vrt_rt_error("io.read_file: failed to open file");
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
static inline VVec_i64 v_vec_i64_sort(VVec_i64 v) {
    if (v.len > 1) qsort(v.data, (size_t)v.len, sizeof(int64_t), v_cmp_i64);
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
        for (long i = 0; i < n - 1; i++) {
            pthread_t th;
            if (pthread_create(&th, NULL, v_pool_worker, (void*)(intptr_t)spawned) == 0) {
                pthread_detach(th);
                spawned++;
            }
        }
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
    K* nk = (K*)malloc((size_t)ncap * sizeof(K)); \
    V* nv = (V*)malloc((size_t)ncap * sizeof(V)); \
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
    int64_t* ord = (int64_t*)malloc((size_t)(m.len > 0 ? m.len : 1) * sizeof(int64_t)); \
    if (!ord) vrt_die("out of memory"); \
    int64_t n = 0; \
    for (int64_t i = 0; i < m.cap; i++) { if (m.states[i] == 1) ord[n++] = i; } \
    if (n > 1) { vrt_sort_ctx = &m; qsort(ord, (size_t)n, sizeof(int64_t), NAME##_ordcmp); } \
    return ord; \
} \
/* Snapshot of the keys in sorted order (safe to mutate the map while iterating); caller frees. */ \
static K* NAME##_keys_sorted(NAME m) { \
    int64_t* ord = NAME##_order(m); \
    K* ks = (K*)malloc((size_t)(m.len > 0 ? m.len : 1) * sizeof(K)); \
    if (!ks) vrt_die("out of memory"); \
    for (int64_t i = 0; i < m.len; i++) ks[i] = m.keys[ord[i]]; \
    free(ord); \
    return ks; \
}
`

type optVar struct {
	cName     string
	typ       *VType
	isMod     string
	movedAway bool
}

// optTryFrame is one enclosing protected region: leaving it early (return /
// break / continue / `?`) must pop its handler frame and run its finally block.
type optTryFrame struct {
	frameVar string // C name of the live VTry frame ("" when none is installed)
	finally  []Stmt
}

type optCodegen struct {
	prog     []Stmt
	types    map[Expr]*VType
	patTypes map[Pattern]*VType
	chk      *Checker

	typeDecls  strings.Builder
	fnDecls    strings.Builder
	fnDefs     strings.Builder
	parDefs    strings.Builder
	parSeq     int
	globals    strings.Builder
	cur        *strings.Builder
	scopes     []map[string]*optVar
	dropScopes [][]string
	retType    *VType
	tmpN       int

	emittedOpts   map[string]string // ctype -> opt struct name
	emittedRes    map[string]string // okC|errC -> res struct name
	emittedTuples map[string]string // key -> tuple struct name
	emittedVecs   map[string]string // elemC -> vec struct name
	emittedMaps   map[string]string // keyC|valC -> map struct name
	emittedFns    map[string]string // sigKey -> fn pointer typedef name
	tryFrames     []optTryFrame     // enclosing try / catch regions of the function being emitted
	loopTryBase   []int             // len(tryFrames) at entry of each enclosing loop
	lamSeq        int
	debugInfo     bool
	srcFile       string
	structDrops   map[string]bool
	fnSigs        map[string]*VType
	enumInfos     map[string]*enumInfo
	structInfos   map[string]*structInfo
	curRequires   []Expr
	curEnsures    []Expr
	curFnName     string
	genericFns    map[string]*FnDecl
	monoDone      map[string]bool
	monoSubst     map[string]*VType
	topConsts     map[string]bool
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
		if v != nil && !v.movedAway && v.typ != nil && v.typ.Kind == "struct" && g.structDrops[v.typ.Name] {
			g.emit(fmt.Sprintf("S_%s_drop(%s);", v.typ.Name, v.cName))
		}
	}
}

func (g *optCodegen) emitAllScopeDrops() {
	for i := len(g.dropScopes) - 1; i >= 0; i-- {
		g.emitScopeDrops(g.dropScopes[i])
	}
}

func (g *optCodegen) popScope() {
	if len(g.dropScopes) > 0 {
		top := g.dropScopes[len(g.dropScopes)-1]
		g.emitScopeDrops(top)
		g.dropScopes = g.dropScopes[:len(g.dropScopes)-1]
	}
	if len(g.scopes) > 0 {
		g.scopes = g.scopes[:len(g.scopes)-1]
	}
}

func (g *optCodegen) defineVar(name string, v *optVar) {
	g.scopes[len(g.scopes)-1][name] = v
	if v.typ != nil && v.typ.Kind == "struct" && g.structDrops[v.typ.Name] {
		g.dropScopes[len(g.dropScopes)-1] = append(g.dropScopes[len(g.dropScopes)-1], name)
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
		return substTypeVars(res, g.monoSubst)
	}
	return res
}

func (g *optCodegen) typeOfRaw(e Expr) *VType {
	// int ** <negative literal> is a float, as in the interpreter (2 ** -1 == 0.5).
	if be, ok := e.(*BinaryExpr); ok && be.Op == "**" {
		if cv, isConst := optIntConst(be.Right); isConst && cv < 0 {
			return tFloat
		}
	}
	if ce, ok := e.(*CallExpr); ok {
		if ve, ok2 := ce.Fn.(*VarExpr); ok2 {
			if gd, isGen := g.genericFns[ve.Name]; isGen {
				subst := g.inferGenericSubst(gd, ce)
				savedGen := g.chk.generics
				g.chk.generics = gd.Generics
				sig := g.chk.fnSigOfDecl(gd, "")
				g.chk.generics = savedGen
				if sig.Ret != nil {
					return substTypeVars(sig.Ret, subst)
				}
			}
			if (ve.Name == "min" || ve.Name == "max") && len(ce.Args) >= 2 {
				t0, t1 := g.typeOf(ce.Args[0]), g.typeOf(ce.Args[1])
				if t0.Kind == "float" || t1.Kind == "float" {
					return tFloat
				}
				return t0
			}
		}
		if fe, ok2 := ce.Fn.(*FieldExpr); ok2 {
			if fe.Name == "abs" && len(ce.Args) == 1 {
				at := g.typeOf(ce.Args[0])
				if at.Kind == "int" || at.Kind == "float" {
					return at
				}
				return tFloat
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
		if ot.Kind == "struct" {
			if info := g.structInfos[ot.Name]; info != nil {
				if ft, ok2 := info.fields[fe.Name]; ok2 {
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
	case "rawbuf":
		return "VRawBuf"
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
		if t.Elem == nil || t.Elem.Kind == "any" {
			g.fail(span, "untyped list<any> is not supported in --opt (push a typed element or annotate list<T>, or use --native)")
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
			vt = tInt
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
			pCs = append(pCs, g.cType(p, span))
		}
		sigKey := retC + "(" + strings.Join(pCs, ",") + ")"
		if name, ok := g.emittedFns[sigKey]; ok {
			return name
		}
		name := fmt.Sprintf("VFn_%d", len(g.emittedFns)+1)
		g.emittedFns[sigKey] = name
		plist := "void"
		if len(pCs) > 0 {
			plist = strings.Join(pCs, ", ")
		}
		fmt.Fprintf(&g.typeDecls, "typedef %s (*%s)(%s);\n", retC, name, plist)
		return name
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
	g.fail(span, "type %s is not yet supported in --opt (use --native)", t.String())
	return "int64_t"
}

func (g *optCodegen) zeroC(t *VType, span Span) string {
	switch t.Kind {
	case "int":
		return "0LL"
	case "float":
		return "0.0"
	case "bool":
		return "false"
	case "string":
		return `v_str_lit("", 0)`
	case "arena":
		return "NULL"
	case "ref":
		return "NULL"
	case "rawbuf":
		return "v_raw_alloc(0)"
	case "list", "array", "map":
		return g.cType(t, span) + "_new()"
	case "fn":
		return "NULL"
	case "struct", "enum", "tuple", "option", "result":
		return fmt.Sprintf("(%s){0}", g.cType(t, span))
	}
	return "0"
}

func (g *optCodegen) convertC(code string, from, to *VType, span Span) string {
	if to == nil || from == nil || to.Kind == "void" || to.Kind == "any" {
		return code
	}
	if from.Kind == "int" && to.Kind == "float" {
		return "((double)(" + code + "))"
	}
	if to.Kind == "option" && from.Kind == "none" {
		return fmt.Sprintf("(%s){.some = false}", g.cType(to, span))
	}
	if to.Kind == "option" && from.Kind != "option" {
		return fmt.Sprintf("(%s){.some = true, .val = %s}", g.cType(to, span), g.convertC(code, from, to.Elem, span))
	}
	return code
}

type optBuildOpts struct {
	Debug        bool
	Lib          bool
	Freestanding bool
}

const optFreestandingHeader = `#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>

// Zero-libc build: there is no unwinder or stderr, so runtime faults trap.
static inline void vrt_contract_fail(const char* msg, int64_t len) { (void)msg; (void)len; __builtin_trap(); }
static inline int64_t vrt_idiv(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) __builtin_trap();
    if (__builtin_expect(b == -1, 0)) return (int64_t)(0u - (uint64_t)a);
    return a / b;
}
static inline int64_t vrt_imod(int64_t a, int64_t b) {
    if (__builtin_expect(b == 0, 0)) __builtin_trap();
    if (__builtin_expect(b == -1, 0)) return 0;
    return a % b;
}
static inline int64_t vrt_shl(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) { if (b < 0) __builtin_trap(); return 0; }
    return (int64_t)((uint64_t)a << b);
}
static inline int64_t vrt_shr(int64_t a, int64_t b) {
    if (__builtin_expect((uint64_t)b >= 64u, 0)) { if (b < 0) __builtin_trap(); return a < 0 ? -1 : 0; }
    return a >> b;
}
static inline int64_t vrt_iabs(int64_t a) { return a < 0 ? (int64_t)(0u - (uint64_t)a) : a; }
static inline int64_t vrt_f2i(double d) {
    if (d != d) return 0;
    if (d >= 9223372036854775808.0) return INT64_MAX;
    if (d <= -9223372036854775808.0) return INT64_MIN;
    return (int64_t)d;
}

static inline int64_t v_ipow(int64_t base, int64_t exp) {
    if (exp < 0) __builtin_trap();
    int64_t res = 1;
    while (exp > 0) {
        if (exp & 1) res *= base;
        base *= base;
        exp >>= 1;
    }
    return res;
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
		emittedMaps:   map[string]string{},
		emittedFns:    map[string]string{},
		structDrops:   chk.drops,
		fnSigs:        map[string]*VType{},
		enumInfos:     chk.enums,
		structInfos:   chk.structs,
		genericFns:    map[string]*FnDecl{},
		monoDone:      map[string]bool{},
		topConsts:     map[string]bool{},
		debugInfo:     opts.Debug,
		srcFile:       absSrc,
	}
	g.pushScope()

	// 1. Emit struct and enum type declarations
	for _, st := range prog {
		switch d := st.(type) {
		case *StructDecl:
			if len(d.Generics) > 0 {
				g.fail(d.GetSpan(), "generic structs are not yet supported in --opt (use --native)")
			}
			info := g.structInfos[d.Name]
			fmt.Fprintf(&g.typeDecls, "typedef struct S_%s {\n", d.Name)
			for _, fname := range info.fieldOrder {
				ft := info.fields[fname]
				fmt.Fprintf(&g.typeDecls, "    %s %s;\n", g.cType(ft, d.GetSpan()), cIdent(fname))
			}
			fmt.Fprintf(&g.typeDecls, "} S_%s;\n", d.Name)
			// print helper for struct
			fmt.Fprintf(&g.fnDefs, "static inline void v_print_S_%s(S_%s s) {\n    fputs(\"%s(\", stdout);\n", d.Name, d.Name, d.Name)
			for i, fname := range info.fieldOrder {
				if i > 0 {
					fmt.Fprintf(&g.fnDefs, "    fputs(\", \", stdout);\n")
				}
				fmt.Fprintf(&g.fnDefs, "    fputs(\"%s: \", stdout);\n", fname)
				g.emitPrintValue(&g.fnDefs, "s."+cIdent(fname), info.fields[fname], d.GetSpan(), true)
			}
			fmt.Fprintf(&g.fnDefs, "    putchar(')');\n}\n")
		case *EnumDecl:
			info := g.enumInfos[d.Name]
			fmt.Fprintf(&g.typeDecls, "typedef struct E_%s {\n    int tag;\n    union {\n", d.Name)
			for vi, vname := range info.variantOrder {
				fts := info.variants[vname]
				if len(fts) == 0 {
					continue
				}
				fmt.Fprintf(&g.typeDecls, "        struct { ")
				for fi, ft := range fts {
					fmt.Fprintf(&g.typeDecls, "%s f%d; ", g.cType(ft, d.GetSpan()), fi)
				}
				fmt.Fprintf(&g.typeDecls, "} v%d;\n", vi)
			}
			fmt.Fprintf(&g.typeDecls, "        int _pad;\n    } u;\n} E_%s;\n", d.Name)
			// print & equality helpers for enum
			fmt.Fprintf(&g.fnDefs, "static inline void v_print_E_%s(E_%s e) {\n    switch (e.tag) {\n", d.Name, d.Name)
			for vi, vname := range info.variantOrder {
				fts := info.variants[vname]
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
			fmt.Fprintf(&g.fnDefs, "static inline bool v_eq_E_%s(E_%s a, E_%s b) {\n    if (a.tag != b.tag) return false;\n    switch (a.tag) {\n", d.Name, d.Name, d.Name)
			for vi, vname := range info.variantOrder {
				fts := info.variants[vname]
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
				g.fail(d.GetSpan(), "module %q is not yet supported in --opt (use --native)", d.Path)
			}
		case *LetStmt:
			if d.Const && d.Value != nil {
				var vt *VType
				if d.Type != nil {
					vt = chk.resolveType(d.Type)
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
			sig := chk.fnSigOfDecl(d, "")
			// Infer unannotated parameter types from call sites if available
			for i, p := range d.Params {
				if p.Type == nil && sig.Params[i].Kind == "any" {
					if inf := g.inferParamFromCalls(d.Name, i); inf != nil {
						sig.Params[i] = inf
					}
				}
			}
			if d.RetType == nil {
				sig.Ret = g.inferRetType(d.Body)
			}
			g.fnSigs[d.Name] = sig
			g.defineVar(d.Name, &optVar{cName: "fn_" + d.Name, typ: sig})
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
			for _, m := range d.Methods {
				sig := chk.fnSigOfDecl(m, d.TypeName)
				if m.RetType == nil {
					sig.Ret = g.inferRetType(m.Body)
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

	// 3. Emit function and method bodies
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl:
			if len(d.Generics) > 0 {
				continue // monomorphized on demand at call sites
			}
			g.curRequires, g.curEnsures, g.curFnName = d.Requires, d.Ensures, d.Name
			if d.Memo {
				g.emitMemoFnDef("fn_"+d.Name, d.Params, g.fnSigs[d.Name], d.Body, d.GetSpan())
			} else {
				g.emitFnDef("fn_"+d.Name, d.Params, g.fnSigs[d.Name], d.Body, d.GetSpan(), false)
			}
			g.curRequires, g.curEnsures, g.curFnName = nil, nil, ""
		case *ImplDecl:
			isEnum := g.enumInfos[d.TypeName] != nil
			pfx := "S_"
			var selfT *VType = &VType{Kind: "struct", Name: d.TypeName}
			if isEnum {
				pfx = "E_"
				selfT = &VType{Kind: "enum", Name: d.TypeName}
			}
			for _, m := range d.Methods {
				sig := chk.fnSigOfDecl(m, d.TypeName)
				if m.RetType == nil {
					sig.Ret = g.inferRetType(m.Body)
				}
				sig.Params[0] = selfT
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
	for _, st := range prog {
		switch d := st.(type) {
		case *FnDecl, *StructDecl, *EnumDecl, *ImplDecl, *ImportStmt, *InterfaceDecl:
			continue
		case *LetStmt:
			if g.topConsts[d.Name] {
				continue
			}
			g.genStmt(st)
		default:
			g.genStmt(st)
		}
	}
	g.popScope()

	var out strings.Builder
	if opts.Freestanding {
		out.WriteString(optFreestandingHeader)
	} else {
		out.WriteString(optRuntimeHeader)
	}
	out.WriteString("\n// ---- User types ----\n")
	out.WriteString(g.typeDecls.String())
	out.WriteString("\n// ---- Forward declarations ----\n")
	out.WriteString(g.fnDecls.String())
	out.WriteString("\n// ---- Globals ----\n")
	out.WriteString(g.globals.String())
	out.WriteString("\n// ---- Function definitions ----\n")
	out.WriteString(g.fnDefs.String())
	if !opts.Freestanding {
		out.WriteString("\n// ---- Parallel loop workers ----\n")
		out.WriteString(g.parDefs.String())
	}

	var hdr strings.Builder
	if opts.Lib || opts.Freestanding {
		guard := "VANTA_EXPORTED_H"
		fmt.Fprintf(&hdr, "#ifndef %s\n#define %s\n#include <stdint.h>\n#include <stdbool.h>\n#ifdef __cplusplus\nextern \"C\" {\n#endif\n\n", guard, guard)
		out.WriteString("\n// ---- C-ABI Exported Symbols ----\n")
		for _, st := range prog {
			fn, ok := st.(*FnDecl)
			if !ok || len(fn.Generics) > 0 || fn.Extern {
				continue
			}
			sig := g.fnSigs[fn.Name]
			if sig == nil || !isCABIType(sig.Ret) {
				continue
			}
			allOk := true
			for _, p := range sig.Params {
				if !isCABIType(p) {
					allOk = false
					break
				}
			}
			if !allOk {
				continue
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
			fmt.Fprintf(&hdr, "%s;\n", proto)
			if sig.Ret.Kind == "void" {
				fmt.Fprintf(&out, "%s { fn_%s(%s); }\n", proto, fn.Name, strings.Join(as, ", "))
			} else {
				fmt.Fprintf(&out, "%s { return fn_%s(%s); }\n", proto, fn.Name, strings.Join(as, ", "))
			}
		}
		hdr.WriteString("\n#ifdef __cplusplus\n}\n#endif\n#endif\n")
	} else {
		out.WriteString("\nint main(int argc, char** argv) {\n    (void)argc; (void)argv;\n")
		out.WriteString(mainBody.String())
		out.WriteString("    return 0;\n}\n")
	}
	return out.String(), hdr.String(), nil
}

func (g *optCodegen) inferParamFromCalls(fnName string, idx int) *VType {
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

func (g *optCodegen) inferRetType(body []Stmt) *VType {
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
			}
		}
		return nil
	}
	if r := walk(body); r != nil {
		return r
	}
	if len(body) > 0 {
		if es, ok := body[len(body)-1].(*ExprStmt); ok {
			return g.typeOf(es.Expr)
		}
	}
	return tVoid
}

func (g *optCodegen) emitFnDef(cName string, params []Param, sig *VType, body []Stmt, span Span, isDrop bool) {
	var b strings.Builder
	savedCur := g.cur
	savedRet := g.retType
	savedFrames, savedLoops := g.tryFrames, g.loopTryBase
	g.tryFrames, g.loopTryBase = nil, nil
	defer func() { g.tryFrames, g.loopTryBase = savedFrames, savedLoops }()
	g.cur = &b
	g.retType = sig.Ret

	retC := g.cType(sig.Ret, span)
	var ps []string
	g.pushScope()
	for i, p := range params {
		pt := sig.Params[i]
		ps = append(ps, g.cType(pt, p.Pos)+" "+cIdent(p.Name))
		v := &optVar{cName: cIdent(p.Name), typ: pt}
		if isDrop && i == 0 {
			// do not auto-drop self inside drop()
			g.scopes[len(g.scopes)-1][p.Name] = v
		} else {
			g.defineVar(p.Name, v)
		}
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	for _, req := range g.curRequires {
		msg := fmt.Sprintf("contract violation in %s: requires failed: %s", g.curFnName, contractExprText(req))
		g.emit(fmt.Sprintf("    if (__builtin_expect(!(%s), 0)) vrt_contract_fail(%s, %dLL);", g.genCond(req), cQuote(msg), len(msg)))
	}
	for idx, st := range body {
		// Implicit return of final expression statement in non-void functions
		if idx == len(body)-1 && sig.Ret != nil && sig.Ret.Kind != "void" {
			if es, ok := st.(*ExprStmt); ok {
				val := g.convertC(g.genExpr(es.Expr), g.typeOf(es.Expr), sig.Ret, es.GetSpan())
				g.markMoved(es.Expr)
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", retC, tmp, val))
				g.emitOptEnsures(tmp, sig.Ret)
				g.emitAllScopeDrops()
				g.emit(fmt.Sprintf("    return %s;", tmp))
				continue
			}
		}
		g.genStmt(st)
	}
	g.popScope()
	g.cur = savedCur
	g.retType = savedRet
	fmt.Fprintf(&g.fnDefs, "static %s %s(%s) {\n%s}\n\n", retC, cName, strings.Join(ps, ", "), b.String())
}

func (g *optCodegen) genLambda(ex *FnExpr, span Span) string {
	g.lamSeq++
	cName := fmt.Sprintf("v_lam_%d", g.lamSeq)
	ft := g.typeOf(ex)
	var params []*VType
	for i, prm := range ex.Params {
		var pt *VType
		if prm.Type != nil {
			pt = g.chk.resolveType(prm.Type)
		} else if ft != nil && ft.Kind == "fn" && i < len(ft.Params) {
			pt = ft.Params[i]
		}
		if pt == nil || pt.Kind == "any" {
			pt = tInt
		}
		params = append(params, pt)
	}
	var retT *VType
	if ex.RetType != nil {
		retT = g.chk.resolveType(ex.RetType)
	} else if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
		retT = ft.Ret
	} else {
		retT = g.inferRetType(ex.Body)
	}
	if retT == nil || retT.Kind == "any" {
		retT = tVoid
	}
	sig := fnType(params, retT)
	var ps []string
	for i, p := range ex.Params {
		ps = append(ps, g.cType(sig.Params[i], p.Pos)+" "+cIdent(p.Name))
	}
	if len(ps) == 0 {
		ps = []string{"void"}
	}
	fmt.Fprintf(&g.fnDecls, "static %s %s(%s);\n", g.cType(sig.Ret, span), cName, strings.Join(ps, ", "))
	savedReq, savedEns, savedName := g.curRequires, g.curEnsures, g.curFnName
	g.curRequires, g.curEnsures, g.curFnName = nil, nil, cName
	g.emitFnDef(cName, ex.Params, sig, ex.Body, span, false)
	g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedName
	return cName
}

func (g *optCodegen) emitMemoFnDef(cName string, params []Param, sig *VType, body []Stmt, span Span) {
	implName := cName + "__impl"
	g.emitFnDef(implName, params, sig, body, span, false)
	retC := g.cType(sig.Ret, span)
	var ps, args, entryFields, cmpParts, hashParts, storeParts []string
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
		case "bool":
			hashParts = append(hashParts, fmt.Sprintf("h ^= (uint64_t)(%s ? 1 : 0) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);", cn))
		case "float":
			hashParts = append(hashParts, fmt.Sprintf("{ uint64_t _b = 0; memcpy(&_b, &%s, 8); h ^= _b + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2); }", cn))
		case "string":
			hashParts = append(hashParts, fmt.Sprintf("for (int64_t _i = 0; _i < %s.len; _i++) h = h * 1099511628211ULL ^ (uint8_t)%s.data[_i];", cn, cn))
		default:
			hashParts = append(hashParts, fmt.Sprintf("h ^= (uint64_t)sizeof(%s);", cn))
		}
	}
	if len(ps) == 0 {
		ps = []string{"void"}
		cmpParts = []string{"true"}
	}
	tblType := cName + "__MEntry"
	fmt.Fprintf(&g.fnDefs, `typedef struct { uint8_t used; %s %s val; } %s;
static %s* %s__tbl = NULL;
static size_t %s__cap = 0;
static size_t %s__len = 0;
static void %s__rehash(size_t ncap) {
    %s* nt = (%s*)calloc(ncap, sizeof(%s));
    if (%s__tbl) {
        for (size_t i = 0; i < %s__cap; i++) {
            if (!%s__tbl[i].used) continue;
            uint64_t h = 1469598103934665603ULL;
            %s* src = &%s__tbl[i];
            (void)src;
`, strings.Join(entryFields, " "), retC, tblType,
		tblType, cName, cName, cName, cName,
		tblType, tblType, tblType, cName, cName, cName, tblType, cName)
	for i, p := range params {
		pt := sig.Params[i]
		_ = p
		switch pt.Kind {
		case "int":
			fmt.Fprintf(&g.fnDefs, "            h ^= (uint64_t)(src->k%d) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);\n", i)
		case "bool":
			fmt.Fprintf(&g.fnDefs, "            h ^= (uint64_t)(src->k%d ? 1 : 0) + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2);\n", i)
		case "float":
			fmt.Fprintf(&g.fnDefs, "            { uint64_t _b = 0; memcpy(&_b, &src->k%d, 8); h ^= _b + 0x9e3779b97f4a7c15ULL + (h << 6) + (h >> 2); }\n", i)
		case "string":
			fmt.Fprintf(&g.fnDefs, "            for (int64_t _i = 0; _i < src->k%d.len; _i++) h = h * 1099511628211ULL ^ (uint8_t)src->k%d.data[_i];\n", i, i)
		}
	}
	fmt.Fprintf(&g.fnDefs, `            size_t idx = (size_t)(h & (ncap - 1));
            while (nt[idx].used) idx = (idx + 1) & (ncap - 1);
            nt[idx] = *src;
        }
        free(%s__tbl);
    }
    %s__tbl = nt;
    %s__cap = ncap;
}
static %s %s(%s) {
    if (%s__cap == 0) %s__rehash(1024);
    uint64_t h = 1469598103934665603ULL;
    %s
    size_t mask = %s__cap - 1;
    size_t idx = (size_t)(h & mask);
    while (%s__tbl[idx].used) {
        %s* e = &%s__tbl[idx];
        if (%s) return e->val;
        idx = (idx + 1) & mask;
    }
    %s res = %s(%s);
    if ((%s__len + 1) * 2 >= %s__cap) %s__rehash(%s__cap * 2);
    mask = %s__cap - 1;
    idx = (size_t)(h & mask);
    while (%s__tbl[idx].used) idx = (idx + 1) & mask;
    %s* e = &%s__tbl[idx];
    e->used = 1;
    %s
    e->val = res;
    %s__len++;
    return res;
}
`, cName, cName, cName,
		retC, cName, strings.Join(ps, ", "),
		cName, cName,
		strings.Join(hashParts, "\n    "),
		cName, cName, tblType, cName, strings.Join(cmpParts, " && "),
		retC, implName, strings.Join(args, ", "),
		cName, cName, cName, cName,
		cName, cName, tblType, cName,
		strings.Join(storeParts, " "),
		cName)
}

func (g *optCodegen) emitOptEnsures(tmp string, retT *VType) {
	if len(g.curEnsures) == 0 {
		return
	}
	g.pushScope()
	g.scopes[len(g.scopes)-1]["result"] = &optVar{cName: tmp, typ: retT}
	for _, ens := range g.curEnsures {
		msg := fmt.Sprintf("contract violation in %s: ensures failed: %s", g.curFnName, contractExprText(ens))
		g.emit(fmt.Sprintf("    if (__builtin_expect(!(%s), 0)) vrt_contract_fail(%s, %dLL);", g.genCond(ens), cQuote(msg), len(msg)))
	}
	g.popScope()
}

func (g *optCodegen) markMoved(e Expr) {
	if ve, ok := e.(*VarExpr); ok {
		if v := g.lookupVar(ve.Name); v != nil && v.typ != nil && v.typ.Kind == "struct" && g.structDrops[v.typ.Name] {
			v.movedAway = true
		}
	}
}

func (g *optCodegen) genStmt(st Stmt) {
	span := st.GetSpan()
	if g.debugInfo && span.Line > 0 {
		g.emit(fmt.Sprintf("#line %d %q", span.Line, g.srcFile))
	}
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
		code := g.genExpr(d.Expr)
		if code != "" {
			g.emit("    " + code + ";")
		}
	case *LetStmt:
		var vt *VType
		if d.Type != nil {
			vt = g.chk.resolveType(d.Type)
		} else if d.Value != nil {
			vt = g.typeOf(d.Value)
		} else {
			vt = tInt
		}
		ct := g.cType(vt, span)
		cn := cIdent(d.Name)
		// Avoid C shadowing collision in same block
		if _, exists := g.scopes[len(g.scopes)-1][d.Name]; exists {
			cn = g.temp() + "_" + d.Name
		}
		var initCode string
		if d.Value != nil {
			initCode = g.genExprAs(d.Value, vt, span)
			g.markMoved(d.Value)
		} else {
			initCode = g.zeroC(vt, span)
		}
		g.emit(fmt.Sprintf("    %s %s = %s;", ct, cn, initCode))
		g.defineVar(d.Name, &optVar{cName: cn, typ: vt})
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
			g.emit(fmt.Sprintf("    %s %s = %s.f%d;", g.cType(et, span), cn, tmp, i))
			g.defineVar(name, &optVar{cName: cn, typ: et})
		}
	case *ReturnStmt:
		if d.Value == nil || g.retType == nil || g.retType.Kind == "void" {
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
			g.emit("    return;")
			return
		}
		val := g.convertC(g.genExpr(d.Value), g.typeOf(d.Value), g.retType, span)
		g.markMoved(d.Value)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(g.retType, span), tmp, val))
		g.emitOptEnsures(tmp, g.retType)
		g.emitTryUnwind(0)
		g.emitAllScopeDrops()
		g.emit(fmt.Sprintf("    return %s;", tmp))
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
				op := "<"
				if ve.Name == "__range_incl" {
					op = "<="
				}
				cn := cIdent(d.Var)
				if d.Var == "_" {
					cn = g.temp()
				}
				if d.Parallel {
					g.genParRange(d, lo, hi, ve.Name == "__range_incl", span)
					return
				}
				g.emit(fmt.Sprintf("    { int64_t %s = %s; for (int64_t %s = %s; %s %s %s; %s++) {", hiTmp, hi, cn, lo, cn, op, hiTmp, cn))
				g.genLoopBody(d.Body, func() {
					if d.Var != "_" {
						g.defineVar(d.Var, &optVar{cName: cn, typ: tInt})
					}
				})
				g.emit("    } }")
				return
			}
		}
		// Map key iteration: for k in m
		itT := g.typeOf(d.Iter)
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
		// General vector iteration: for x in vec
		if itT.Kind != "list" && itT.Kind != "array" {
			g.fail(span, "for-loop over %s is not yet supported in --opt", itT)
		}
		var elemT *VType
		if itT.Kind == "list" {
			elemT = itT.Elem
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
		g.emit("    } }")
	case *BreakStmt:
		g.emitTryUnwind(g.loopBase())
		g.emit("    break;")
	case *ContinueStmt:
		g.emitTryUnwind(g.loopBase())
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

// genLoopBody emits a loop body in its own scope; bind (optional) declares the
// loop variable inside that scope first.
func (g *optCodegen) genLoopBody(body []Stmt, bind func()) {
	g.loopTryBase = append(g.loopTryBase, len(g.tryFrames))
	g.pushScope()
	if bind != nil {
		bind()
	}
	for _, s := range body {
		g.genStmt(s)
	}
	g.popScope()
	g.loopTryBase = g.loopTryBase[:len(g.loopTryBase)-1]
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
		if v == nil || v.isMod != "" || v.typ == nil || v.typ.Kind == "fn" || g.topConsts[name] {
			continue
		}
		g.emit(fmt.Sprintf("    V_KEEP(&%s);", v.cName))
		if v.typ.Kind == "ref" {
			g.emit(fmt.Sprintf("    V_KEEP(%s);", v.cName))
		}
	}
	g.emit(fmt.Sprintf("    VTry %s; %s.prev = vrt_try_top; vrt_try_top = &%s;", frame, frame, frame))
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
	g.pushScope()
	if d.CatchVar != "" && d.CatchVar != "_" {
		cn := cIdent(d.CatchVar)
		g.emit(fmt.Sprintf("        VStr %s = v_exc_msg;", cn))
		g.defineVar(d.CatchVar, &optVar{cName: cn, typ: tString})
	}
	if len(d.Finally) == 0 {
		for _, s := range d.CatchBody {
			g.genStmt(s)
		}
	} else {
		// Protect the catch body so finally still runs if it throws.
		cframe := g.temp() + "_try"
		g.emit(fmt.Sprintf("    VTry %s; %s.prev = vrt_try_top; vrt_try_top = &%s;", cframe, cframe, cframe))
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
		g.emit(fmt.Sprintf("        VStr %s = v_exc_msg; const char* %s = vrt_exc_kind;", mTmp, kTmp))
		g.emit("        {")
		g.pushScope()
		for _, s := range d.Finally {
			g.genStmt(s)
		}
		g.popScope()
		g.emit("        }")
		g.emit(fmt.Sprintf("        vrt_raise(%s, %s);", mTmp, kTmp))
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
func cQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\t':
			b.WriteString("\\t")
		case c < 0x20 || c >= 0x7f || c == '?':
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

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
				if v := g.lookupVar(ex.Name); v != nil && v.isMod == "" && (v.typ == nil || v.typ.Kind != "fn") {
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
	structFields = append(structFields, "int64_t lo;", "int64_t hi;")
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
	g.tryFrames, g.loopTryBase = nil, nil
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

	fmt.Fprintf(&g.parDefs, "static void* %s(void* __arg) {\n    %s* __ctx = (%s*)__arg;\n%s    return NULL;\n}\n\n",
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
	g.emit(fmt.Sprintf("            %s[%s].lo = __a; %s[%s].hi = __b;", ctxsT, thsT, ctxsT, thsT))
	for i, name := range caps {
		g.emit(fmt.Sprintf("            %s[%s].%s = %s;", ctxsT, thsT, cIdent(name), capVars[i].cName))
	}
	g.emit(fmt.Sprintf("            %s++;", thsT))
	g.emit("        }")
	g.emit(fmt.Sprintf("        v_par_run(%s, %s, sizeof(%s), %s);", fnName, ctxsT, ctxName, thsT))
	g.emit("      } }")
}

func (g *optCodegen) genIfStmt(ie *IfExpr) {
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
	val := g.genExpr(ae.Value)
	switch tgt := ae.Target.(type) {
	case *VarExpr:
		v := g.lookupVar(tgt.Name)
		if v == nil {
			g.fail(span, "undefined variable %q", tgt.Name)
		}
		if ae.Op == "=" {
			g.emit(fmt.Sprintf("    %s = %s;", v.cName, g.convertC(val, g.typeOf(ae.Value), v.typ, span)))
			g.markMoved(ae.Value)
		} else {
			g.emitCompoundAssign(v.cName, v.typ, ae, val, span)
		}
	case *UnaryExpr:
		if tgt.Op == "*" {
			rc := g.genExpr(tgt.Expr)
			tt := g.typeOf(tgt.Expr)
			if tt.Kind == "ref" {
				tt = tt.Elem
			}
			if ae.Op == "=" {
				g.emit(fmt.Sprintf("    (*(%s)) = %s;", rc, g.convertC(val, g.typeOf(ae.Value), tt, span)))
			} else {
				g.emitCompoundAssign("(*("+rc+"))", tt, ae, val, span)
			}
			return
		}
	case *IndexExpr:
		ot := g.typeOf(tgt.Obj)
		oc := g.genExpr(tgt.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
			ot = ot.Elem
		}
		ic := g.genExpr(tgt.Index)
		if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "rawbuf" {
			// Bounds-checked element place; evaluated exactly once via a pointer.
			if !optPure(tgt.Obj) {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot, span), tmp, oc))
				oc = tmp
			}
			elemT := optElemType(ot)
			place := fmt.Sprintf("%s.data[vrt_idx(%s, %s.len, %d)]", oc, ic, oc, optIdxKind(ot))
			if ot.Kind == "rawbuf" {
				g.emit(fmt.Sprintf("    v_check_raw_arena(%s);", oc))
			}
			if ae.Op == "=" {
				rhs := val
				switch {
				case ot.Kind == "rawbuf" || (ot.Kind == "array" && ot.Name == "u8"):
					rhs = "(uint8_t)(" + val + ")"
				case elemT.Kind == "bool":
					rhs = "(uint8_t)(" + val + ")"
				default:
					rhs = g.convertC(val, g.typeOf(ae.Value), elemT, span)
				}
				g.emit(fmt.Sprintf("    %s = %s;", place, rhs))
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
			kc := g.convertC(ic, g.typeOf(tgt.Index), ot.Key, span)
			if ae.Op == "=" {
				vc := g.convertC(val, g.typeOf(ae.Value), ot.Val, span)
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
		g.fail(span, "index assignment on %s not supported in --opt", ot)
	case *FieldExpr:
		ot := g.typeOf(tgt.Obj)
		oc := g.genExpr(tgt.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
		}
		place := fmt.Sprintf("%s.%s", oc, cIdent(tgt.Name))
		if ae.Op == "=" {
			g.emit(fmt.Sprintf("    %s = %s;", place, g.convertC(val, g.typeOf(ae.Value), g.typeOf(tgt), span)))
		} else if optPure(tgt.Obj) {
			g.emitCompoundAssign(place, g.typeOf(tgt), ae, val, span)
		} else {
			pt := g.temp()
			g.emit(fmt.Sprintf("    { __typeof__(%s)* %s = &%s;", place, pt, place))
			g.emitCompoundAssign("(*"+pt+")", g.typeOf(tgt), ae, val, span)
			g.emit("    }")
		}
	default:
		g.fail(span, "unsupported assignment target")
	}
}

// optElemType is the element type of an indexable container.
func optElemType(t *VType) *VType {
	switch t.Kind {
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
	if placeT != nil && placeT.Kind == "int" && vt != nil && vt.Kind == "int" {
		g.emit(fmt.Sprintf("    %s = %s;", place, g.arithC(op, place, val, placeT, vt, ae.Value, span)))
		return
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
		return fmt.Sprintf("((%s) %s (%s))", lc, op, rc)
	case "**":
		if lt != nil && rt != nil && lt.Kind == "int" && rt.Kind == "int" {
			if isConst && cv < 0 {
				return fmt.Sprintf("pow((double)(%s), (double)(%s))", lc, rc)
			}
			return fmt.Sprintf("v_ipow(%s, %s)", lc, rc)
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
	t := g.typeOf(e)
	c := g.genExpr(e)
	if t.Kind == "bool" {
		return c
	}
	if t.Kind == "int" || t.Kind == "float" {
		return "(" + c + " != 0)"
	}
	return c
}

func (g *optCodegen) eqExpr(lc, rc string, t *VType, span Span) string {
	switch t.Kind {
	case "int", "float", "bool":
		return "(" + lc + " == " + rc + ")"
	case "string":
		return "v_str_eq(" + lc + ", " + rc + ")"
	case "enum":
		return fmt.Sprintf("v_eq_E_%s(%s, %s)", t.Name, lc, rc)
	case "tuple":
		parts := make([]string, len(t.Params))
		for i, p := range t.Params {
			parts[i] = g.eqExpr(fmt.Sprintf("%s.f%d", lc, i), fmt.Sprintf("%s.f%d", rc, i), p, span)
		}
		return "(" + strings.Join(parts, " && ") + ")"
	}
	g.fail(span, "equality on %s not yet supported in --opt", t)
	return "false"
}

func (g *optCodegen) genExpr(e Expr) string {
	span := e.GetSpan()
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
		return v.cName
	case *ListLit:
		lt := g.typeOf(ex)
		ct := g.cType(lt, span)
		if len(ex.Elems) == 0 {
			return ct + "_new()"
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, tmp, ct))
		for _, el := range ex.Elems {
			ec := g.convertC(g.genExpr(el), g.typeOf(el), lt.Elem, span)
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
			kc := g.convertC(g.genExpr(ex.Keys[i]), g.typeOf(ex.Keys[i]), mt.Key, span)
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
			return "(-(" + ec + "))"
		case "!":
			return "(!(" + g.genCond(ex.Expr) + "))"
		case "~":
			return "(~(" + ec + "))"
		}
	case *BinaryExpr:
		return g.genBinary(ex, span)
	case *AssignExpr:
		g.genAssign(ex)
		return g.genExpr(ex.Target)
	case *IndexExpr:
		ot := g.typeOf(ex.Obj)
		oc := g.genExpr(ex.Obj)
		if ot.Kind == "ref" {
			oc = "(*(" + oc + "))"
			ot = ot.Elem
		}
		ic := g.genExpr(ex.Index)
		if ot.Kind == "list" || ot.Kind == "array" || ot.Kind == "rawbuf" {
			// The container's C text is used twice (data + len); copy it to a
			// temporary first unless repeating it is free of side effects.
			if !optPure(ex.Obj) {
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(ot, span), tmp, oc))
				oc = tmp
			}
			acc := fmt.Sprintf("(%s.data[vrt_idx(%s, %s.len, %d)])", oc, ic, oc, optIdxKind(ot))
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
		if ot.Kind == "map" {
			mc := g.cType(ot, span)
			kc := g.convertC(ic, g.typeOf(ex.Index), ot.Key, span)
			return fmt.Sprintf("%s_get(%s, %s, %s)", mc, oc, kc, g.zeroC(ot.Val, span))
		}
		g.fail(span, "indexing %s not yet supported in --opt", ot)
	case *FieldExpr:
		return g.genField(ex, span)
	case *CallExpr:
		return g.genCall(ex, span)
	case *IfExpr:
		rt := g.typeOf(ex)
		if rt.Kind == "void" {
			g.genIfStmt(ex)
			return ""
		}
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, g.zeroC(rt, span)))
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
	case *TryPropExpr:
		et := g.typeOf(ex.Expr)
		resT := g.typeOf(ex)
		tmp := g.temp()
		g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(et, span), tmp, g.genExpr(ex.Expr)))
		if et.Kind == "result" {
			g.emit(fmt.Sprintf("    if (!%s.ok) {", tmp))
			g.emitTryUnwind(0)
			g.emitAllScopeDrops()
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
	if want != nil {
		switch lit := e.(type) {
		case *ListLit:
			if len(lit.Elems) == 0 && (want.Kind == "list" || want.Kind == "array") {
				return g.cType(want, span) + "_new()"
			}
		case *DictLit:
			if len(lit.Keys) == 0 && want.Kind == "map" {
				return g.cType(want, span) + "_new()"
			}
		}
	}
	return g.convertC(g.genExpr(e), g.typeOf(e), want, span)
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
		v := g.convertC(g.genExpr(es.Expr), g.typeOf(es.Expr), targetT, es.GetSpan())
		g.emit(fmt.Sprintf("        %s = %s;", target, v))
		return
	}
	g.genStmt(last)
}

func (g *optCodegen) genBinary(ex *BinaryExpr, span Span) string {
	lt := g.typeOf(ex.Left)
	rt := g.typeOf(ex.Right)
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
	if ex.Op == "??" {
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
				kc := g.convertC(g.genExpr(ie.Index), g.typeOf(ie.Index), mt.Key, span)
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s;", mc, mTmp, moc, g.cType(mt.Key, span), kTmp, kc))
				dc := g.convertC(g.genExpr(ex.Right), rt, mt.Val, span)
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
		return fmt.Sprintf("(%s.some ? %s.val : %s)", tmp, tmp, g.genExpr(ex.Right))
	}
	lc := g.genExpr(ex.Left)
	rc := g.genExpr(ex.Right)
	switch ex.Op {
	case "+", "-", "*", "/", "%", "**":
		return g.arithC(ex.Op, lc, rc, lt, rt, ex.Right, span)
	case "==":
		return g.eqExpr(lc, rc, lt, span)
	case "!=":
		return "(!" + g.eqExpr(lc, rc, lt, span) + ")"
	case "<", "<=", ">", ">=":
		if lt.Kind == "string" && rt.Kind == "string" {
			return fmt.Sprintf("(v_str_cmp(%s, %s) %s 0)", lc, rc, ex.Op)
		}
		return fmt.Sprintf("((%s) %s (%s))", lc, ex.Op, rc)
	case "&&", "||":
		return fmt.Sprintf("((%s) %s (%s))", g.genCond(ex.Left), ex.Op, g.genCond(ex.Right))
	case "&", "|", "^", "<<", ">>":
		return g.arithC(ex.Op, lc, rc, lt, rt, ex.Right, span)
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
	}
	rt := g.typeOf(ex.Obj)
	if rt.Kind == "enumtype" {
		info := g.enumInfos[rt.Name]
		vi := enumVariantIndex(info, ex.Name)
		return fmt.Sprintf("(E_%s){.tag = %d}", rt.Name, vi)
	}
	oc := g.genExpr(ex.Obj)
	if rt.Kind == "ref" {
		oc = "(*(" + oc + "))"
		rt = rt.Elem
	}
	if rt.Kind == "tuple" {
		return fmt.Sprintf("(%s.f%s)", oc, ex.Name)
	}
	if rt.Kind == "struct" {
		return fmt.Sprintf("(%s.%s)", oc, cIdent(ex.Name))
	}
	g.fail(span, "field access .%s on %s not supported in --opt", ex.Name, rt)
	return "0"
}

func enumVariantIndex(info *enumInfo, name string) int {
	for i, vn := range info.variantOrder {
		if vn == name {
			return i
		}
	}
	return 0
}

func (g *optCodegen) genCall(ex *CallExpr, span Span) string {
	// Method / module / enum variant constructor calls
	if fe, ok := ex.Fn.(*FieldExpr); ok {
		if ve, ok2 := fe.Obj.(*VarExpr); ok2 {
			if v := g.lookupVar(ve.Name); v != nil && v.isMod != "" {
				return g.genModCall(v.isMod, fe.Name, ex, span)
			}
		}
		rt := g.typeOf(fe.Obj)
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
		if rt.Kind == "enumtype" {
			info := g.enumInfos[rt.Name]
			vi := enumVariantIndex(info, fe.Name)
			fts := info.variants[fe.Name]
			if len(ex.Args) == 0 {
				return fmt.Sprintf("(E_%s){.tag = %d}", rt.Name, vi)
			}
			parts := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				parts[i] = fmt.Sprintf(".f%d = %s", i, g.convertC(g.genExpr(a), g.typeOf(a), fts[i], span))
			}
			return fmt.Sprintf("(E_%s){.tag = %d, .u = {.v%d = {%s}}}", rt.Name, vi, vi, strings.Join(parts, ", "))
		}
		if rt.Kind == "enum" {
			info := g.enumInfos[rt.Name]
			sig := info.methods[fe.Name]
			args := []string{recvVal()}
			for i, a := range ex.Args {
				var pt *VType = tAny
				if sig != nil && i+1 < len(sig.Params) {
					pt = sig.Params[i+1]
				}
				args = append(args, g.convertC(g.genExpr(a), g.typeOf(a), pt, span))
			}
			return fmt.Sprintf("E_%s_%s(%s)", rt.Name, fe.Name, strings.Join(args, ", "))
		}
		if rt.Kind == "struct" {
			info := g.structInfos[rt.Name]
			sig := info.methods[fe.Name]
			args := []string{recvVal()}
			for i, a := range ex.Args {
				var pt *VType = tAny
				if sig != nil && i+1 < len(sig.Params) {
					pt = sig.Params[i+1]
				}
				args = append(args, g.convertC(g.genExpr(a), g.typeOf(a), pt, span))
			}
			return fmt.Sprintf("S_%s_%s(%s)", rt.Name, fe.Name, strings.Join(args, ", "))
		}
		if rt.Kind == "list" || rt.Kind == "array" {
			ct := g.cType(rt, span)
			switch fe.Name {
			case "push", "append":
				argC := g.genExpr(ex.Args[0])
				if rt.Kind == "list" && rt.Elem != nil && rt.Elem.Kind == "bool" {
					argC = "(uint8_t)(" + argC + ")"
				} else if rt.Kind == "list" && rt.Elem != nil {
					argC = g.convertC(argC, g.typeOf(ex.Args[0]), rt.Elem, span)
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
			case "map":
				ft := g.typeOf(ex.Args[0])
				fc := g.genExpr(ex.Args[0])
				outElem := rt.Elem
				if ft != nil && ft.Kind == "fn" && ft.Ret != nil && ft.Ret.Kind != "any" {
					outElem = ft.Ret
				}
				outT := listOf(outElem)
				outC := g.cType(outT, span)
				srcT := g.temp()
				dstT := g.temp()
				idxT := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", ct, srcT, recvVal()))
				g.emit(fmt.Sprintf("    %s %s = %s_new();", outC, dstT, outC))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idxT, idxT, srcT, idxT))
				g.emit(fmt.Sprintf("        %s_push(&%s, %s(%s.data[%s]));", outC, dstT, fc, srcT, idxT))
				g.emit("    }")
				return dstT
			case "filter":
				fc := g.genExpr(ex.Args[0])
				srcT := g.temp()
				dstT := g.temp()
				idxT := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", ct, srcT, recvVal()))
				g.emit(fmt.Sprintf("    %s %s = %s_new();", ct, dstT, ct))
				g.emit(fmt.Sprintf("    for (int64_t %s = 0; %s < %s.len; %s++) {", idxT, idxT, srcT, idxT))
				g.emit(fmt.Sprintf("        if (%s(%s.data[%s])) %s_push(&%s, %s.data[%s]);", fc, srcT, idxT, ct, dstT, srcT, idxT))
				g.emit("    }")
				return dstT
			}
		}
		if rt.Kind == "map" {
			mc := g.cType(rt, span)
			switch fe.Name {
			case "len":
				return fmt.Sprintf("(%s.len)", recvVal())
			case "has", "contains":
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), rt.Key, span)
				return fmt.Sprintf("%s_has(%s, %s)", mc, recvVal(), kc)
			case "get":
				// m.get(k) is an Option: some(v) when present, none otherwise.
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), rt.Key, span)
				optC := g.cType(optionOf(rt.Val), span)
				mTmp, kTmp, rTmp := g.temp(), g.temp(), g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s; %s %s = %s; %s %s = {.some = false};", mc, mTmp, recvVal(), g.cType(rt.Key, span), kTmp, kc, optC, rTmp))
				g.emit(fmt.Sprintf("    if (%s_has(%s, %s)) { %s.some = true; %s.val = %s_get(%s, %s, %s); }", mc, mTmp, kTmp, rTmp, rTmp, mc, mTmp, kTmp, g.zeroC(rt.Val, span)))
				return rTmp
			case "delete", "remove":
				kc := g.convertC(g.genExpr(ex.Args[0]), g.typeOf(ex.Args[0]), rt.Key, span)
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
				return fmt.Sprintf("v_str_upper(%s)", rc)
			case "lower":
				return fmt.Sprintf("v_str_lower(%s)", rc)
			case "trim":
				return fmt.Sprintf("v_str_trim(%s)", rc)
			case "contains":
				return fmt.Sprintf("v_str_contains(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "starts_with":
				return fmt.Sprintf("v_str_starts_with(%s, %s)", rc, g.genExpr(ex.Args[0]))
			case "ends_with":
				return fmt.Sprintf("v_str_ends_with(%s, %s)", rc, g.genExpr(ex.Args[0]))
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
				return ac
			}
		}
		if rt.Kind == "rawbuf" {
			rc := g.genExpr(fe.Obj)
			switch fe.Name {
			case "len":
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
				return fmt.Sprintf("(%s.val)", rc)
			case "unwrap_or":
				tmp := g.temp()
				g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(rt, span), tmp, rc))
				return fmt.Sprintf("(%s.some ? %s.val : %s)", tmp, tmp, g.genExpr(ex.Args[0]))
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
				return fmt.Sprintf("(%s.ok_val)", rc)
			}
		}
		g.fail(span, "method .%s on %s not yet supported in --opt (use --native)", fe.Name, rt)
	}

	// Direct calls: builtins, struct constructors, user functions
	if ve, ok := ex.Fn.(*VarExpr); ok {
		name := ve.Name
		// Struct construction
		if info, isS := g.structInfos[name]; isS {
			vals := map[string]string{}
			hasNamed := false
			for _, n := range ex.ArgNames {
				if n != "" {
					hasNamed = true
				}
			}
			if !hasNamed && len(ex.Args) != len(info.fieldOrder) {
				g.fail(span, "struct %s expects %d field(s), got %d", name, len(info.fieldOrder), len(ex.Args))
			}
			for i, a := range ex.Args {
				var fname string
				if hasNamed {
					if i >= len(ex.ArgNames) || ex.ArgNames[i] == "" {
						g.fail(span, "struct %s: cannot mix named and positional fields", name)
					}
					fname = ex.ArgNames[i]
				} else {
					fname = info.fieldOrder[i]
				}
				ft, known := info.fields[fname]
				if !known {
					g.fail(span, "struct %s has no field '%s'", name, fname)
				}
				if _, dup := vals[fname]; dup {
					g.fail(span, "duplicate field '%s' for struct %s", fname, name)
				}
				vals[fname] = g.genExprAs(a, ft, span)
			}
			var parts []string
			for _, fn := range info.fieldOrder {
				if _, given := vals[fn]; !given {
					g.fail(span, "missing field '%s' for struct %s", fn, name)
				}
				parts = append(parts, fmt.Sprintf(".%s = %s", cIdent(fn), vals[fn]))
			}
			return fmt.Sprintf("(S_%s){%s}", name, strings.Join(parts, ", "))
		}
		// Builtins
		switch name {
		case "print":
			// Evaluate every argument before printing anything, so output produced
			// while evaluating a later argument cannot interleave with earlier ones.
			codes := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				codes[i] = g.genExpr(a)
				if at := g.typeOf(a); len(ex.Args) > 1 && !optPure(a) && codes[i] != "" && at != nil && at.Kind != "void" && at.Kind != "none" && at.Kind != "any" {
					tmp := g.temp()
					g.emit(fmt.Sprintf("    %s %s = %s;", g.cType(at, span), tmp, codes[i]))
					codes[i] = tmp
				}
			}
			for i, a := range ex.Args {
				if i > 0 {
					g.emit("    putchar(' ');")
				}
				g.emitPrintValue(g.cur, codes[i], g.typeOf(a), span, false)
			}
			g.emit("    putchar('\\n');")
			return ""
		case "__vanta_str", "str":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			switch at.Kind {
			case "int":
				return "v_i64_str(" + ac + ")"
			case "float":
				return "v_f64_str(" + ac + ")"
			case "bool":
				return "v_bool_str(" + ac + ")"
			case "string":
				return ac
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
			if at.Kind == "list" || at.Kind == "array" || at.Kind == "rawbuf" || at.Kind == "map" {
				return fmt.Sprintf("(%s.len)", ac)
			}
		case "int":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "float" {
				return fmt.Sprintf("vrt_f2i(%s)", ac)
			}
			if at.Kind == "int" || at.Kind == "bool" {
				return fmt.Sprintf("((int64_t)(%s))", ac)
			}
		case "float":
			return fmt.Sprintf("((double)(%s))", g.genExpr(ex.Args[0]))
		case "abs":
			at := g.typeOf(ex.Args[0])
			ac := g.genExpr(ex.Args[0])
			if at.Kind == "float" {
				return fmt.Sprintf("fabs(%s)", ac)
			}
			return fmt.Sprintf("vrt_iabs(%s)", ac)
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
		}
		// Generic function call -> compile-time monomorphization!
		if gd, isGen := g.genericFns[name]; isGen {
			return g.genMonoCall(gd, ex, span)
		}
		// User function call
		if v := g.lookupVar(name); v != nil && v.typ != nil && v.typ.Kind == "fn" {
			args := make([]string, len(ex.Args))
			for i, a := range ex.Args {
				var pt *VType = tAny
				if i < len(v.typ.Params) {
					pt = v.typ.Params[i]
				}
				args[i] = g.convertC(g.genExpr(a), g.typeOf(a), pt, span)
				g.markMoved(a)
			}
			return fmt.Sprintf("%s(%s)", v.cName, strings.Join(args, ", "))
		}
	}
	if ve, ok := ex.Fn.(*VarExpr); ok {
		g.fail(span, "call to %s is not supported in --opt (use --native)", ve.Name)
	}
	g.fail(span, "calling a computed function value is not supported in --opt (bind it to a variable first, or use --native)")
	return "0"
}

func (g *optCodegen) inferGenericSubst(gd *FnDecl, ex *CallExpr) map[string]*VType {
	subst := map[string]*VType{}
	savedGen := g.chk.generics
	g.chk.generics = gd.Generics
	sig := g.chk.fnSigOfDecl(gd, "")
	g.chk.generics = savedGen
	var matchT func(paramT, argT *VType)
	matchT = func(paramT, argT *VType) {
		if paramT == nil || argT == nil {
			return
		}
		if paramT.Kind == "typevar" {
			if _, ok := subst[paramT.Name]; !ok && argT.Kind != "any" && argT.Kind != "typevar" {
				subst[paramT.Name] = argT
			}
			return
		}
		if paramT.Kind == "list" && argT.Kind == "list" {
			matchT(paramT.Elem, argT.Elem)
		} else if paramT.Kind == "option" && argT.Kind == "option" {
			matchT(paramT.Elem, argT.Elem)
		}
	}
	for i, pt := range sig.Params {
		if i < len(ex.Args) {
			matchT(pt, g.typeOf(ex.Args[i]))
		}
	}
	for _, gn := range gd.Generics {
		if _, ok := subst[gn]; !ok {
			subst[gn] = tInt
		}
	}
	return subst
}

func mangleCType(ct string) string {
	r := strings.NewReplacer("*", "ptr", " ", "_")
	return r.Replace(ct)
}

func (g *optCodegen) genMonoCall(gd *FnDecl, ex *CallExpr, span Span) string {
	subst := g.inferGenericSubst(gd, ex)
	savedGen := g.chk.generics
	g.chk.generics = gd.Generics
	rawSig := g.chk.fnSigOfDecl(gd, "")
	g.chk.generics = savedGen

	concreteSig := &VType{Kind: "fn", Ret: substTypeVars(rawSig.Ret, subst)}
	for _, pt := range rawSig.Params {
		concreteSig.Params = append(concreteSig.Params, substTypeVars(pt, subst))
	}
	var suffixParts []string
	for _, gn := range gd.Generics {
		suffixParts = append(suffixParts, mangleCType(g.cType(subst[gn], span)))
	}
	mangled := "fn_" + gd.Name + "__" + strings.Join(suffixParts, "_")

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
		g.curRequires, g.curEnsures, g.curFnName = gd.Requires, gd.Ensures, gd.Name
		g.scopes = []map[string]*optVar{savedScopes[0]}
		g.dropScopes = [][]string{nil}
		g.emitFnDef(mangled, gd.Params, concreteSig, gd.Body, gd.GetSpan(), false)
		g.scopes, g.dropScopes = savedScopes, savedDrops
		g.curRequires, g.curEnsures, g.curFnName = savedReq, savedEns, savedFnN
		g.monoSubst = savedSubst
	}

	args := make([]string, len(ex.Args))
	for i, a := range ex.Args {
		args[i] = g.convertC(g.genExpr(a), g.typeOf(a), concreteSig.Params[i], span)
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
		case "from_string":
			return fmt.Sprintf("v_raw_from_str(%s)", arg(0))
		}
	case "math":
		switch name {
		case "sqrt":
			return fmt.Sprintf("sqrt((double)(%s))", arg(0))
		case "sin":
			return fmt.Sprintf("sin((double)(%s))", arg(0))
		case "cos":
			return fmt.Sprintf("cos((double)(%s))", arg(0))
		case "tan":
			return fmt.Sprintf("tan((double)(%s))", arg(0))
		case "floor":
			return fmt.Sprintf("floor((double)(%s))", arg(0))
		case "ceil":
			return fmt.Sprintf("ceil((double)(%s))", arg(0))
		case "pow":
			return fmt.Sprintf("pow((double)(%s), (double)(%s))", arg(0), arg(1))
		case "log":
			return fmt.Sprintf("log((double)(%s))", arg(0))
		case "exp":
			return fmt.Sprintf("exp((double)(%s))", arg(0))
		case "atan2":
			return fmt.Sprintf("atan2((double)(%s), (double)(%s))", arg(0), arg(1))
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
	}
	g.fail(span, "stdlib call %s.%s not yet supported in --opt (use --native)", mod, name)
	return "0"
}

func (g *optCodegen) emitPrintValue(w *strings.Builder, code string, t *VType, span Span, quoted bool) {
	if t == nil {
		return
	}
	switch t.Kind {
	case "ref":
		g.emitPrintValue(w, "(*("+code+"))", t.Elem, span, quoted)
	case "int":
		fmt.Fprintf(w, "    v_print_i64(%s);\n", code)
	case "float":
		fmt.Fprintf(w, "    v_print_f64(%s);\n", code)
	case "bool":
		fmt.Fprintf(w, "    v_print_bool(%s);\n", code)
	case "string":
		if quoted {
			fmt.Fprintf(w, "    vrt_print_str_q(%s);\n", code)
		} else {
			fmt.Fprintf(w, "    v_print_str(%s);\n", code)
		}
	case "list":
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
			vt = tInt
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
		fmt.Fprintf(w, "    { %s %s = %s; if (!%s.some) { fputs(\"none\", stdout); } else { fputs(\"some(\", stdout); ", g.cType(t, span), tmp, code, tmp)
		g.emitPrintValue(w, tmp+".val", t.Elem, span, true)
		fmt.Fprintf(w, "    putchar(')'); } }\n")
	case "result":
		tmp := g.temp()
		fmt.Fprintf(w, "    { %s %s = %s; if (%s.ok) { fputs(\"Ok(\", stdout); ", g.cType(t, span), tmp, code, tmp)
		g.emitPrintValue(w, tmp+".ok_val", t.Elem, span, true)
		fmt.Fprintf(w, "    putchar(')'); } else { fputs(\"Err(\", stdout); ")
		g.emitPrintValue(w, tmp+".err_val", t.Val, span, true)
		fmt.Fprintf(w, "    putchar(')'); } }\n")
	default:
		g.fail(span, "print of a value of type %s is not supported in --opt (annotate its type, or use --native)", t)
	}
}

func (g *optCodegen) genMatch(ex *MatchExpr, span Span) string {
	st := g.typeOf(ex.Scr)
	rt := g.typeOf(ex)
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
				bc := g.convertC(g.genExpr(arm.Body), g.typeOf(arm.Body), rt, span)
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
		info := g.enumInfos[pp.EnumName]
		vi := enumVariantIndex(info, pp.Variant)
		fts := info.variants[pp.Variant]
		conds := []string{fmt.Sprintf("(%s.tag == %d)", cur, vi)}
		for i, ap := range pp.Args {
			conds = append(conds, g.genPatCheck(ap, fmt.Sprintf("%s.u.v%d.f%d", cur, vi, i), fts[i], span)...)
		}
		return conds
	}
	return nil
}

// compileOptBinary compiles Vanta source through C11 + clang/cc -O3 into binPath.
func compileOptBinary(src, file, binPath string) error {
	return compileOptBinaryWithOpts(src, file, binPath, false)
}

// compileOptBinaryWithOpts compiles Vanta source through C11 + clang/cc into binPath.
// When debugInfo is true, emits `#line` mappings and compiles with `-g -O0` for LLDB/GDB DWARF debugging.
func compileOptBinaryWithOpts(src, file, binPath string, debugInfo bool) error {
	return compileOptArtifact(src, file, binPath, optBuildOpts{Debug: debugInfo})
}

// compileOptArtifact builds an executable, C-ABI static/shared library (+ .h header),
// or zero-libc freestanding object file (+ .h header) via Clang/LLVM.
func compileOptArtifact(src, file, outPath string, opts optBuildOpts) error {
	prog, err := ParseSource(src, file)
	if err != nil {
		return err
	}
	cSrc, hdrSrc, err := TranspileOptCEx(prog, file, opts)
	if err != nil {
		return err
	}
	cc, err := exec.LookPath("clang")
	if err != nil {
		cc, err = exec.LookPath("cc")
		if err != nil {
			return fmt.Errorf("vanta --opt: neither `clang` nor `cc` found in PATH")
		}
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
	if opts.Freestanding {
		args := []string{"-O3", "-std=c11", "-fwrapv", "-ffreestanding", "-fno-builtin", "-ffp-contract=off", "-DNDEBUG", "-c", "-o", outPath, cFile}
		if opts.Debug {
			args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffreestanding", "-fno-builtin", "-ffp-contract=off", "-c", "-o", outPath, cFile}
		}
		out, cerr := exec.Command(cc, args...).CombinedOutput()
		if cerr != nil {
			return fmt.Errorf("freestanding C compilation failed:\n%s", string(out))
		}
		hdrPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".h"
		return os.WriteFile(hdrPath, []byte(hdrSrc), 0644)
	}
	if opts.Lib {
		ext := filepath.Ext(outPath)
		if ext == ".dylib" || ext == ".so" {
			args := []string{"-O3", "-std=c11", "-fwrapv", "-shared", "-fPIC", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", outPath, cFile, "-lm"}
			if opts.Debug {
				args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-shared", "-fPIC", "-ffp-contract=off", "-pthread", "-o", outPath, cFile, "-lm"}
			}
			out, cerr := exec.Command(cc, args...).CombinedOutput()
			if cerr != nil {
				return fmt.Errorf("shared library compilation failed:\n%s", string(out))
			}
		} else {
			objFile := filepath.Join(dir, "vanta_lib.o")
			args := []string{"-O3", "-std=c11", "-fwrapv", "-fPIC", "-ffp-contract=off", "-DNDEBUG", "-c", "-o", objFile, cFile}
			if opts.Debug {
				args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-fPIC", "-ffp-contract=off", "-c", "-o", objFile, cFile}
			}
			out, cerr := exec.Command(cc, args...).CombinedOutput()
			if cerr != nil {
				return fmt.Errorf("static library compilation failed:\n%s", string(out))
			}
			arBin, aerr := exec.LookPath("ar")
			if aerr != nil {
				return fmt.Errorf("vanta build --opt --lib: `ar` not found in PATH")
			}
			out2, cerr2 := exec.Command(arBin, "rcs", outPath, objFile).CombinedOutput()
			if cerr2 != nil {
				return fmt.Errorf("ar archive failed:\n%s", string(out2))
			}
		}
		hdrPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".h"
		return os.WriteFile(hdrPath, []byte(hdrSrc), 0644)
	}
	var args []string
	if opts.Debug {
		args = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffp-contract=off", "-pthread", "-o", outPath, cFile, "-lm"}
	} else {
		args = []string{"-O3", "-std=c11", "-fwrapv", "-mcpu=native", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", outPath, cFile, "-lm"}
	}
	cmd := exec.Command(cc, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Retry without -mcpu=native for portable compilers
		var fallback []string
		if opts.Debug {
			fallback = []string{"-g", "-O0", "-std=c11", "-fwrapv", "-ffp-contract=off", "-pthread", "-o", outPath, cFile, "-lm"}
		} else {
			fallback = []string{"-O3", "-std=c11", "-fwrapv", "-ffp-contract=off", "-DNDEBUG", "-pthread", "-o", outPath, cFile, "-lm"}
		}
		cmd2 := exec.Command(cc, fallback...)
		out2, err2 := cmd2.CombinedOutput()
		if err2 != nil {
			return fmt.Errorf("C compilation failed:\n%s\n%s", string(out), string(out2))
		}
	}
	return nil
}

var _ = sort.Strings
