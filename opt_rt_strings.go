// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// optRTDataTrim is Go's strings.TrimSpace (Unicode White_Space on both ends,
// decoding UTF-8 exactly like the Go runtime) and the string-to-number
// conversions the interpreter's int()/float() builtins perform.
const optRTDataTrim = `
// ---- Go strings.TrimSpace + strconv conversions (opt_rt_strings.go) ----
static VStr vgo_trim_space(VStr s) {
    const unsigned char* p = (const unsigned char*)s.data;
    int64_t lo = 0, hi = s.len;
    while (lo < hi) {
        int sz;
        int32_t r = p[lo] < 0x80 ? (sz = 1, (int32_t)p[lo]) : vgo_rune(p + lo, hi - lo, &sz);
        if (!vgo_is_space(r)) break;
        lo += sz;
    }
    while (hi > lo) {
        int sz;
        int32_t r = vgo_last_rune(p + lo, hi - lo, &sz);
        if (!vgo_is_space(r)) break;
        hi -= sz;
    }
    return v_str_lit(s.data + lo, hi - lo);
}
// strconv.ParseFloat acceptance on top of strtod: Go rejects hex mantissas
// without a 'p' exponent and any leading/trailing junk.
static bool vgo_parse_float(VStr t, double* out) {
    if (t.len == 0) return false;
    bool hex = false, pexp = false, named = false;
    for (int64_t i = 0; i < t.len; i++) {
        char c = t.data[i];
        if (c == 'x' || c == 'X') hex = true;
        if (c == 'p' || c == 'P') pexp = true;
        if (c == 'n' || c == 'N') named = true;
        if (c == '_' || c == '(' || c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f') return false;
    }
    if (hex && !pexp) return false;
    char sbuf[64];
    char* buf = t.len < 63 ? sbuf : (char*)malloc((size_t)t.len + 1);
    memcpy(buf, t.data, (size_t)t.len);
    buf[t.len] = '\0';
    char* end = NULL;
    double d = strtod(buf, &end);
    bool ok = end == buf + t.len;
    if (buf != sbuf) free(buf);
    // Go reports overflow to +-Inf as a range error (the conversion fails).
    if (ok && !named && (d == __builtin_huge_val() || d == -__builtin_huge_val())) ok = false;
    *out = d;
    return ok;
}
// int(string) exactly as the interpreter: TrimSpace, ParseInt, then ParseFloat.
static int64_t vgo_str_to_int(VStr s) {
    VStr t = vgo_trim_space(s);
    int64_t pos = 0;
    bool neg = false;
    if (t.len > 0 && (t.data[0] == '+' || t.data[0] == '-')) { neg = t.data[0] == '-'; pos = 1; }
    bool digits = pos < t.len;
    for (int64_t i = pos; i < t.len; i++) if (t.data[i] < '0' || t.data[i] > '9') { digits = false; break; }
    if (digits) {
        uint64_t lim = neg ? (uint64_t)INT64_MAX + 1u : (uint64_t)INT64_MAX;
        uint64_t acc = 0;
        for (int64_t i = pos; i < t.len; i++) {
            uint64_t d = (uint64_t)(t.data[i] - '0');
            if (acc > (lim - d) / 10u) vrt_rt_error("integer overflow");
            acc = acc * 10u + d;
        }
        return neg ? (int64_t)(0u - acc) : (int64_t)acc;
    }
    double d;
    if (vgo_parse_float(t, &d)) return vrt_f2i(d);
    VSb m = {0};
    vsb_cstr(&m, "cannot convert ");
    vgo_quote_str(&m, s);
    vsb_cstr(&m, " to int");
    vsb_raise(&m);
}
static double vgo_str_to_float(VStr s) {
    double d;
    if (vgo_parse_float(vgo_trim_space(s), &d)) return d;
    VSb m = {0};
    vsb_cstr(&m, "cannot convert ");
    vgo_quote_str(&m, s);
    vsb_cstr(&m, " to float");
    vsb_raise(&m);
}
`

// optRTStrings is the `strings` module: Go's strings package semantics,
// including Unicode case mapping, rune-wise reverse and empty-separator split.
const optRTStrings = `
// ==== strings module (opt_rt_strings.go) ====
// strings.ToUpper / strings.ToLower (unicode.CaseRanges; invalid bytes -> U+FFFD).
static VStr v_strs_case(VStr s, int which) {
    bool ascii = true;
    for (int64_t i = 0; i < s.len; i++) if ((unsigned char)s.data[i] >= 0x80) { ascii = false; break; }
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)s.len * 3 + 4);
    int64_t out = 0;
    if (ascii) {
        for (int64_t i = 0; i < s.len; i++) {
            char c = s.data[i];
            if (which == 0 && c >= 'a' && c <= 'z') c = (char)(c - 32);
            else if (which == 1 && c >= 'A' && c <= 'Z') c = (char)(c + 32);
            p[out++] = c;
        }
    } else {
        int64_t i = 0;
        while (i < s.len) {
            int sz;
            int32_t r = vgo_rune((const unsigned char*)s.data + i, s.len - i, &sz);
            out += vgo_enc((int32_t)vrt_case_rune((uint32_t)r, which), p + out);
            i += sz;
        }
    }
    p[out] = '\0';
    return v_str_lit(p, out);
}
static inline VStr v_strs_upper(VStr s) { return v_strs_case(s, 0); }
static inline VStr v_strs_lower(VStr s) { return v_strs_case(s, 1); }
// strings.TrimLeft / TrimRight with the cutset " \t\r\n".
static inline bool v_strs_cut4(char c) { return c == ' ' || c == '\t' || c == '\r' || c == '\n'; }
static VStr v_strs_trim_left(VStr s) {
    int64_t lo = 0;
    while (lo < s.len && v_strs_cut4(s.data[lo])) lo++;
    return v_str_lit(s.data + lo, s.len - lo);
}
static VStr v_strs_trim_right(VStr s) {
    int64_t hi = s.len;
    while (hi > 0 && v_strs_cut4(s.data[hi - 1])) hi--;
    return v_str_lit(s.data, hi);
}
// strings.Fields: split on runs of Unicode White_Space (unicode.IsSpace),
// dropping empty pieces. One scanner counts (out == NULL) and then fills an
// exactly sized list. All-ASCII 8-byte chunks are classified at once (SWAR)
// and their word boundaries walked with ctz, so there is no mispredicted
// branch per byte; chunks with non-ASCII bytes decode rune by rune.
static inline bool v_strs_ws_at(const unsigned char* p, int64_t n, int* sz) {
    if (p[0] < 0x80) { *sz = 1; return p[0] == ' ' || (p[0] >= '\t' && p[0] <= '\r'); }
    return vgo_is_space(vgo_rune(p, n, sz));
}
#define VW_H 0x8080808080808080ULL
#define VW_L 0x0101010101010101ULL
// 0x80 in each byte of x (all bytes < 0x80) that is ' ' or '\t'..'\r'.
static inline uint64_t v_strs_wsmask8(uint64_t x) {
    uint64_t sp = x ^ (0x20 * VW_L);
    uint64_t eq = ~(((sp & ~VW_H) + ~VW_H) | sp | ~VW_H);
    uint64_t ge9 = (x | VW_H) - 0x09 * VW_L, ge14 = (x | VW_H) - 0x0E * VW_L;
    return (eq | (ge9 & ~ge14)) & VW_H;
}
static int64_t v_strs_words_scan(const unsigned char* p, int64_t n, VStr* out) {
    int64_t count = 0, i = 0, start = -1; // start >= 0 while inside a word
    while (i < n) {
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
        if (i + 8 <= n) {
            uint64_t x;
            memcpy(&x, p + i, 8);
            if (!(x & VW_H)) {
                uint64_t ws = v_strs_wsmask8(x), nw = ~ws & VW_H;
                uint64_t prev = (nw << 8) | (start >= 0 ? 0x80u : 0u);
                uint64_t starts = nw & ~prev;
                if (!out) {
                    count += __builtin_popcountll(starts);
                    start = (nw >> 63) ? i : -1;
                } else {
                    uint64_t t = starts | (ws & prev);
                    while (t) {
                        int64_t at = i + (__builtin_ctzll(t) >> 3);
                        if (start < 0) start = at;
                        else { out[count++] = v_str_lit((const char*)p + start, at - start); start = -1; }
                        t &= t - 1;
                    }
                }
                i += 8;
                continue;
            }
        }
#endif
        int sz;
        if (v_strs_ws_at(p + i, n - i, &sz)) {
            if (start >= 0) { if (out) out[count] = v_str_lit((const char*)p + start, i - start); count++; start = -1; }
        } else if (start < 0) {
            start = i;
        }
        i += sz;
    }
    if (start >= 0) { if (out) out[count] = v_str_lit((const char*)p + start, n - start); count++; }
    return count;
}
static VVec_str v_strs_words(VStr s) {
    VVec_str out = VVec_str_new();
    const unsigned char* p = (const unsigned char*)s.data;
    int64_t count = v_strs_words_scan(p, s.len, NULL);
    if (count == 0) return out;
    out.data = (VStr*)v_lsan_malloc((size_t)count * sizeof(VStr));
    if (!out.data) vrt_die("out of memory");
    out.cap = count;
    out.len = v_strs_words_scan(p, s.len, out.data);
    return out;
}
// string([]rune(s)) reversed.
static VStr v_strs_reverse(VStr s) {
    int64_t n = vgo_rune_count(s);
    int32_t* rs = (int32_t*)malloc((size_t)(n > 0 ? n : 1) * sizeof(int32_t));
    if (!rs) vrt_die("out of memory");
    int64_t i = 0, k = 0;
    while (i < s.len) {
        int sz;
        rs[k++] = vgo_rune((const unsigned char*)s.data + i, s.len - i, &sz);
        i += sz;
    }
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)n * 4 + 1);
    int64_t out = 0;
    for (int64_t j = n - 1; j >= 0; j--) out += vgo_enc(rs[j], p + out);
    p[out] = '\0';
    free(rs);
    return v_str_lit(p, out);
}
static int64_t v_strs_index(VStr s, VStr sub, int64_t from) {
    if (sub.len == 0) return from;
    if (from + sub.len > s.len) return -1;
    const char* base = s.data;
    const char* p = base + from;
    const char* last = base + s.len - sub.len;
    while (p <= last) {
        p = (const char*)memchr(p, (unsigned char)sub.data[0], (size_t)(last - p + 1));
        if (!p) return -1;
        if (sub.len == 1 || memcmp(p + 1, sub.data + 1, (size_t)sub.len - 1) == 0) return p - base;
        p++;
    }
    return -1;
}
// vrt_eqmask8: 0x80 in each byte of the 8 at p that equals the byte
// replicated in pat, 0 elsewhere (exact: no borrow crosses bytes).
static inline uint64_t vrt_eqmask8(const char* p, uint64_t pat) {
    uint64_t x;
    memcpy(&x, p, 8);
    x ^= pat;
    uint64_t y = (x & 0x7F7F7F7F7F7F7F7FULL) + 0x7F7F7F7F7F7F7F7FULL;
    return ~(y | x | 0x7F7F7F7F7F7F7F7FULL);
}
// strings.Split(s, sep): an empty sep splits into UTF-8 sequences.
static VVec_str v_strs_split(VStr s, VStr sep) {
    VVec_str out = VVec_str_new();
    if (sep.len == 0) {
        int64_t i = 0;
        while (i < s.len) {
            int sz;
            (void)vgo_rune((const unsigned char*)s.data + i, s.len - i, &sz);
            VVec_str_push(&out, v_str_lit(s.data + i, sz));
            i += sz;
        }
        return out;
    }
    if (sep.len == 1) {
        // One-byte separator (",", " ", "\n"): scan 8 bytes at a time for
        // separator bytes (SWAR) and walk the matches with ctz; avoids a
        // memchr call or a mispredicted branch per piece.
        const char c = sep.data[0];
        const char* d = s.data;
        int64_t n = s.len, pieces = 1, i = 0;
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
        const uint64_t pat = 0x0101010101010101ULL * (uint8_t)c;
        for (; i + 8 <= n; i += 8) pieces += __builtin_popcountll(vrt_eqmask8(d + i, pat));
#endif
        for (; i < n; i++) pieces += d[i] == c;
        out.data = (VStr*)v_lsan_malloc((size_t)pieces * sizeof(VStr));
        if (!out.data) vrt_die("out of memory");
        out.cap = pieces;
        int64_t start = 0;
        i = 0;
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
        for (; i + 8 <= n; i += 8) {
            uint64_t m = vrt_eqmask8(d + i, pat);
            while (m) {
                int64_t at = i + (__builtin_ctzll(m) >> 3);
                out.data[out.len++] = v_str_lit(d + start, at - start);
                start = at + 1;
                m &= m - 1;
            }
        }
#endif
        for (; i < n; i++) {
            if (d[i] == c) {
                out.data[out.len++] = v_str_lit(d + start, i - start);
                start = i + 1;
            }
        }
        out.data[out.len++] = v_str_lit(d + start, n - start);
        return out;
    }
    // Count the pieces first so the list is allocated exactly once at its
    // final size (a 2-field CSV line costs 32 bytes, not a 16-slot vector).
    int64_t pieces = 1;
    for (int64_t j = v_strs_index(s, sep, 0); j >= 0; j = v_strs_index(s, sep, j + sep.len)) pieces++;
    out.data = (VStr*)v_lsan_malloc((size_t)pieces * sizeof(VStr));
    if (!out.data) vrt_die("out of memory");
    out.cap = pieces;
    int64_t start = 0;
    for (;;) {
        int64_t j = v_strs_index(s, sep, start);
        if (j < 0) break;
        out.data[out.len++] = v_str_lit(s.data + start, j - start);
        start = j + sep.len;
    }
    out.data[out.len++] = v_str_lit(s.data + start, s.len - start);
    return out;
}
// strings.ReplaceAll.
static VStr v_strs_replace(VStr s, VStr old, VStr nw) {
    if (v_str_eq(old, nw)) return s;
    int64_t m = 0;
    if (old.len == 0) m = vgo_rune_count(s) + 1;
    else for (int64_t j = v_strs_index(s, old, 0); j >= 0; j = v_strs_index(s, old, j + old.len)) m++;
    if (m == 0) return s;
    VSb b = {0};
    vsb_reserve(&b, s.len + m * (nw.len - old.len) + 1);
    int64_t start = 0;
    for (int64_t i = 0; i < m; i++) {
        int64_t j = start;
        if (old.len == 0) {
            if (i > 0) {
                int sz;
                (void)vgo_rune((const unsigned char*)s.data + start, s.len - start, &sz);
                j += sz;
            }
        } else {
            j = v_strs_index(s, old, start);
        }
        vsb_put(&b, s.data + start, j - start);
        vsb_puts(&b, nw);
        start = j + old.len;
    }
    vsb_put(&b, s.data + start, s.len - start);
    return vsb_str(&b);
}
static VStr v_strs_repeat(VStr s, int64_t n) {
    if (n <= 0 || s.len == 0) return v_str_lit("", 0);
    if (s.len > INT64_MAX / n || s.len * n > ((int64_t)1 << 40)) vrt_rt_error("strings: Repeat output length overflow");
    int64_t total = s.len * n;
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)total + 1);
    for (int64_t i = 0; i < n; i++) memcpy(p + i * s.len, s.data, (size_t)s.len);
    p[total] = '\0';
    return v_str_lit(p, total);
}
`
