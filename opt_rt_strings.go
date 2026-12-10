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
    for (int64_t i = from; i + sub.len <= s.len; i++) {
        if (s.data[i] == sub.data[0] && memcmp(s.data + i, sub.data, (size_t)sub.len) == 0) return i;
    }
    return -1;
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
    int64_t start = 0;
    for (;;) {
        int64_t j = v_strs_index(s, sep, start);
        if (j < 0) break;
        VVec_str_push(&out, v_str_lit(s.data + start, j - start));
        start = j + sep.len;
    }
    VVec_str_push(&out, v_str_lit(s.data + start, s.len - start));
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
