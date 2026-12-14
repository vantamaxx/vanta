// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// C runtime shared by the --opt data modules (json, strings, datetime, url,
// crypto): a growable byte builder, Go-exact UTF-8 decoding and Go's
// strconv.Quote. Everything the interpreter delegates to the Go standard
// library is mirrored here byte for byte, so --opt output matches --interp.

const optRTDataCommon = `
// ==== stdlib data modules: shared helpers (opt_rt_data_common.go) ====
typedef struct { char* p; int64_t len; int64_t cap; } VSb;
static void vsb_reserve(VSb* b, int64_t extra) {
    if (b->len + extra <= b->cap) return;
    int64_t nc = b->cap ? b->cap * 2 : 64;
    while (nc < b->len + extra) nc *= 2;
    char* np = (char*)v_lsan_realloc(b->p, (size_t)nc);
    if (!np) vrt_die("out of memory");
    b->p = np;
    b->cap = nc;
}
static inline void vsb_putc(VSb* b, char c) {
    if (b->len == b->cap) vsb_reserve(b, 1);
    b->p[b->len++] = c;
}
static inline void vsb_put(VSb* b, const char* s, int64_t n) {
    if (n <= 0) return;
    vsb_reserve(b, n);
    memcpy(b->p + b->len, s, (size_t)n);
    b->len += n;
}
static inline void vsb_puts(VSb* b, VStr s) { vsb_put(b, s.data, s.len); }
static inline void vsb_cstr(VSb* b, const char* s) { vsb_put(b, s, (int64_t)strlen(s)); }
static inline void vsb_i64(VSb* b, int64_t v) { char t[24]; int n = v_i64_to_buf(v, t); vsb_put(b, t, n); }
static inline void vsb_f64(VSb* b, double v) { char t[48]; int n = vrt_f64_to_buf(v, t); vsb_put(b, t, n); }
static inline void vsb_free(VSb* b) { free(b->p); b->p = NULL; b->len = b->cap = 0; }
// Moves the built bytes into the (never freed) string arena.
static VStr vsb_str(VSb* b) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)b->len + 1);
    if (b->len > 0) memcpy(p, b->p, (size_t)b->len);
    p[b->len] = '\0';
    VStr r = v_str_lit(p, b->len);
    vsb_free(b);
    return r;
}
// Raises the built message as a catchable runtime error.
__attribute__((noinline, cold, noreturn))
static void vsb_raise(VSb* b) {
    VStr m = vsb_str(b);
    vrt_raise(m, "runtime error: ");
}
static inline VStr vdm_cstr(const char* s) { return v_str_lit(s, (int64_t)strlen(s)); }
static inline VStr vdm_copy(const char* s, int64_t n) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)n + 1);
    if (n > 0) memcpy(p, s, (size_t)n);
    p[n] = '\0';
    return v_str_lit(p, n);
}

// Go utf8.DecodeRune: invalid or truncated sequences decode as U+FFFD, width 1.
static inline int32_t vgo_rune(const unsigned char* s, int64_t n, int* size) {
    unsigned char c0 = s[0];
    if (c0 < 0x80) { *size = 1; return c0; }
    if (c0 < 0xC2 || c0 > 0xF4) { *size = 1; return 0xFFFD; }
    unsigned char lo = 0x80, hi = 0xBF;
    int sz;
    if (c0 < 0xE0) sz = 2;
    else if (c0 < 0xF0) { sz = 3; if (c0 == 0xE0) lo = 0xA0; else if (c0 == 0xED) hi = 0x9F; }
    else { sz = 4; if (c0 == 0xF0) lo = 0x90; else if (c0 == 0xF4) hi = 0x8F; }
    if (n < sz) { *size = 1; return 0xFFFD; }
    unsigned char b1 = s[1];
    if (b1 < lo || b1 > hi) { *size = 1; return 0xFFFD; }
    if (sz == 2) { *size = 2; return ((int32_t)(c0 & 0x1F) << 6) | (b1 & 0x3F); }
    unsigned char b2 = s[2];
    if (b2 < 0x80 || b2 > 0xBF) { *size = 1; return 0xFFFD; }
    if (sz == 3) { *size = 3; return ((int32_t)(c0 & 0x0F) << 12) | ((int32_t)(b1 & 0x3F) << 6) | (b2 & 0x3F); }
    unsigned char b3 = s[3];
    if (b3 < 0x80 || b3 > 0xBF) { *size = 1; return 0xFFFD; }
    *size = 4;
    return ((int32_t)(c0 & 0x07) << 18) | ((int32_t)(b1 & 0x3F) << 12) | ((int32_t)(b2 & 0x3F) << 6) | (b3 & 0x3F);
}
// Go utf8.DecodeLastRune.
static inline int32_t vgo_last_rune(const unsigned char* s, int64_t n, int* size) {
    if (n == 0) { *size = 0; return 0xFFFD; }
    int64_t start = n - 1;
    if (s[start] < 0x80) { *size = 1; return s[start]; }
    int64_t lim = n - 4;
    if (lim < 0) lim = 0;
    for (start--; start >= lim; start--) {
        if ((s[start] & 0xC0) != 0x80) break;
    }
    if (start < 0) start = 0;
    int sz = 0;
    int32_t r = vgo_rune(s + start, n - start, &sz);
    if (start + sz != n) { *size = 1; return 0xFFFD; }
    *size = sz;
    return r;
}
// Go utf8.EncodeRune (surrogates and out-of-range runes encode U+FFFD).
static inline int vgo_enc(int32_t r, char* out) {
    uint32_t cp = (uint32_t)r;
    if (cp < 0x80) { out[0] = (char)cp; return 1; }
    if (cp < 0x800) { out[0] = (char)(0xC0 | (cp >> 6)); out[1] = (char)(0x80 | (cp & 0x3F)); return 2; }
    if (cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) cp = 0xFFFD;
    if (cp < 0x10000) { out[0] = (char)(0xE0 | (cp >> 12)); out[1] = (char)(0x80 | ((cp >> 6) & 0x3F)); out[2] = (char)(0x80 | (cp & 0x3F)); return 3; }
    out[0] = (char)(0xF0 | (cp >> 18)); out[1] = (char)(0x80 | ((cp >> 12) & 0x3F)); out[2] = (char)(0x80 | ((cp >> 6) & 0x3F)); out[3] = (char)(0x80 | (cp & 0x3F)); return 4;
}
static inline void vsb_rune(VSb* b, int32_t r) { char t[4]; int n = vgo_enc(r, t); vsb_put(b, t, n); }
// Go utf8.RuneCountInString.
static inline int64_t vgo_rune_count(VStr s) {
    int64_t n = 0, i = 0;
    while (i < s.len) {
        if ((unsigned char)s.data[i] < 0x80) { i++; n++; continue; }
        int sz;
        (void)vgo_rune((const unsigned char*)s.data + i, s.len - i, &sz);
        i += sz;
        n++;
    }
    return n;
}
`

// optRTDataQuote is Go's strconv.Quote (used for quoted strings inside
// printed maps and lists, and inside error messages). It needs the
// strconv.IsPrint table, generated from the Go toolchain at compile time.
func optRTDataQuote() string {
	var b strings.Builder
	b.WriteString("\n// ---- Go strconv.Quote (printable ranges mirror strconv.IsPrint) ----\n")
	b.WriteString("static const uint32_t vgo_print_ranges[][2] = {\n")
	for _, r := range optGoPrintRanges() {
		fmt.Fprintf(&b, "    {0x%x, 0x%x},\n", r[0], r[1])
	}
	b.WriteString(`};
static bool vgo_is_print(int32_t r) {
    if (r < 0x80) return r >= 0x20 && r < 0x7F;
    int lo = 0, hi = (int)(sizeof(vgo_print_ranges) / sizeof(vgo_print_ranges[0])) - 1;
    uint32_t u = (uint32_t)r;
    while (lo <= hi) {
        int mid = lo + (hi - lo) / 2;
        if (u < vgo_print_ranges[mid][0]) hi = mid - 1;
        else if (u > vgo_print_ranges[mid][1]) lo = mid + 1;
        else return true;
    }
    return false;
}
static void vgo_quote_rune_body(VSb* b, int32_t r, char q) {
    static const char hx[] = "0123456789abcdef";
    if (r == q || r == '\\') { vsb_putc(b, '\\'); vsb_rune(b, r); return; }
    if (vgo_is_print(r)) { vsb_rune(b, r); return; }
    switch (r) {
    case '\a': vsb_cstr(b, "\\a"); return;
    case '\b': vsb_cstr(b, "\\b"); return;
    case '\f': vsb_cstr(b, "\\f"); return;
    case '\n': vsb_cstr(b, "\\n"); return;
    case '\r': vsb_cstr(b, "\\r"); return;
    case '\t': vsb_cstr(b, "\\t"); return;
    case '\v': vsb_cstr(b, "\\v"); return;
    }
    if (r < ' ' || r == 0x7F) {
        vsb_cstr(b, "\\x"); vsb_putc(b, hx[(r >> 4) & 0xF]); vsb_putc(b, hx[r & 0xF]);
    } else if (r < 0x10000) {
        vsb_cstr(b, "\\u");
        for (int s = 12; s >= 0; s -= 4) vsb_putc(b, hx[(r >> s) & 0xF]);
    } else {
        vsb_cstr(b, "\\U");
        for (int s = 28; s >= 0; s -= 4) vsb_putc(b, hx[(r >> s) & 0xF]);
    }
}
static void vgo_quote(VSb* b, const char* data, int64_t n) {
    static const char hx[] = "0123456789abcdef";
    const unsigned char* s = (const unsigned char*)data;
    vsb_putc(b, '"');
    int64_t i = 0;
    while (i < n) {
        int sz = 1;
        int32_t r = s[i];
        if (r >= 0x80) r = vgo_rune(s + i, n - i, &sz);
        if (sz == 1 && r == 0xFFFD) {
            vsb_cstr(b, "\\x"); vsb_putc(b, hx[s[i] >> 4]); vsb_putc(b, hx[s[i] & 0xF]);
            i++;
            continue;
        }
        vgo_quote_rune_body(b, r, '"');
        i += sz;
    }
    vsb_putc(b, '"');
}
static inline void vgo_quote_str(VSb* b, VStr s) { vgo_quote(b, s.data, s.len); }
`)
	return b.String()
}

// optRTDataSpace is Go's unicode.IsSpace, generated from the toolchain's tables.
func optRTDataSpace() string {
	optGoSpaceOnce.Do(func() { optGoSpaceSrc = optBuildSpaceFn() })
	return optGoSpaceSrc
}

func optBuildSpaceFn() string {
	var conds []string
	for _, r := range optGoRanges(func(r rune) bool { return unicode.IsSpace(r) }) {
		if r[0] == r[1] {
			conds = append(conds, fmt.Sprintf("r == 0x%x", r[0]))
		} else {
			conds = append(conds, fmt.Sprintf("(r >= 0x%x && r <= 0x%x)", r[0], r[1]))
		}
	}
	return "\n// Go unicode.IsSpace\nstatic inline bool vgo_is_space(int32_t r) { return " + strings.Join(conds, " || ") + "; }\n"
}

var (
	optGoSpaceOnce sync.Once
	optGoSpaceSrc  string
	optGoPrintOnce sync.Once
	optGoPrintTab  [][2]rune
)

func optGoPrintRanges() [][2]rune {
	optGoPrintOnce.Do(func() {
		optGoPrintTab = optGoRanges(func(r rune) bool { return r >= 0x80 && strconv.IsPrint(r) })
	})
	return optGoPrintTab
}

// optGoRanges collects the maximal rune ranges for which pred holds.
func optGoRanges(pred func(rune) bool) [][2]rune {
	var out [][2]rune
	start := rune(-1)
	for r := rune(0); r <= unicode.MaxRune+1; r++ {
		ok := r <= unicode.MaxRune && pred(r)
		if ok && start < 0 {
			start = r
		} else if !ok && start >= 0 {
			out = append(out, [2]rune{start, r - 1})
			start = -1
		}
	}
	return out
}
