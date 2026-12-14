// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

// C runtime for the --opt `json` module and for the dynamic JSON value
// (VJson) that json.parse / url.parse / url.decode_query return.
//
// VJson is a tagged union. Objects keep their entries sorted by key (byte
// order), which is exactly the order the interpreter uses when it prints a
// map, iterates it, or returns keys()/values(). Nodes are allocated once and
// never freed (zero-GC, like --opt strings).
//
// json.parse mirrors Go's encoding/json: the input is first validated (so
// syntax errors carry Go's exact message) with a port of either the classic
// scanner state machine or, when the toolchain enables GOEXPERIMENT=jsonv2
// (the Go 1.27 default), jsontext's validator plus json's error rewording;
// VJ_JSONV2 selects the one matching the interpreter in this binary. It is then
// decoded; numbers go through a correctly rounded strtod and
// overflow reports Go's UnmarshalTypeError text. json.stringify mirrors
// json.Marshal: sorted keys, HTML-safe escaping, ES6 float formatting.

const optRTJSON = `
// ==== json: dynamic value (opt_rt_json.go) ====
enum { VJ_NULL = 0, VJ_BOOL, VJ_INT, VJ_FLOAT, VJ_STR, VJ_LIST, VJ_MAP };
struct VJArr;
struct VJObj;
typedef struct VJson {
    int32_t tag;
    union { bool b; int64_t i; double f; VStr s; struct VJArr* a; struct VJObj* o; } u;
} VJson;
typedef struct VJArr { int64_t len, cap; VJson* data; } VJArr;
typedef struct VJObj { int64_t len, cap; VStr* keys; VJson* vals; } VJObj;

static inline VJson vj_null(void) { VJson v; memset(&v, 0, sizeof v); return v; }
static inline VJson vj_bool(bool b) { VJson v = vj_null(); v.tag = VJ_BOOL; v.u.b = b; return v; }
static inline VJson vj_int(int64_t i) { VJson v = vj_null(); v.tag = VJ_INT; v.u.i = i; return v; }
static inline VJson vj_float(double f) { VJson v = vj_null(); v.tag = VJ_FLOAT; v.u.f = f; return v; }
static inline VJson vj_str(VStr s) { VJson v = vj_null(); v.tag = VJ_STR; v.u.s = s; return v; }
static VJArr* vj_arr_new(int64_t cap) {
    VJArr* a = (VJArr*)malloc(sizeof(VJArr));
    if (!a) vrt_die("out of memory");
    a->len = 0; a->cap = cap > 0 ? cap : 0;
    a->data = a->cap ? (VJson*)malloc((size_t)a->cap * sizeof(VJson)) : NULL;
    return a;
}
static void vj_arr_push(VJArr* a, VJson v) {
    if (a->len == a->cap) {
        a->cap = a->cap ? a->cap * 2 : 8;
        a->data = (VJson*)realloc(a->data, (size_t)a->cap * sizeof(VJson));
        if (!a->data) vrt_die("out of memory");
    }
    a->data[a->len++] = v;
}
static inline VJson vj_list(VJArr* a) { VJson v = vj_null(); v.tag = VJ_LIST; v.u.a = a; return v; }
static VJObj* vj_obj_new(int64_t cap) {
    VJObj* o = (VJObj*)malloc(sizeof(VJObj));
    if (!o) vrt_die("out of memory");
    o->len = 0; o->cap = cap > 0 ? cap : 0;
    o->keys = o->cap ? (VStr*)malloc((size_t)o->cap * sizeof(VStr)) : NULL;
    o->vals = o->cap ? (VJson*)malloc((size_t)o->cap * sizeof(VJson)) : NULL;
    return o;
}
static inline VJson vj_map(VJObj* o) { VJson v = vj_null(); v.tag = VJ_MAP; v.u.o = o; return v; }
// Binary search; returns the slot of k, or -(insertion point)-1.
static int64_t vj_obj_search(const VJObj* o, VStr k) {
    int64_t lo = 0, hi = o->len - 1;
    while (lo <= hi) {
        int64_t mid = lo + (hi - lo) / 2;
        int c = v_str_cmp(o->keys[mid], k);
        if (c == 0) return mid;
        if (c < 0) lo = mid + 1; else hi = mid - 1;
    }
    return -lo - 1;
}
static void vj_obj_put(VJObj* o, VStr k, VJson v) {
    int64_t at = vj_obj_search(o, k);
    if (at >= 0) { o->vals[at] = v; return; }
    at = -at - 1;
    if (o->len == o->cap) {
        o->cap = o->cap ? o->cap * 2 : 8;
        o->keys = (VStr*)realloc(o->keys, (size_t)o->cap * sizeof(VStr));
        o->vals = (VJson*)realloc(o->vals, (size_t)o->cap * sizeof(VJson));
        if (!o->keys || !o->vals) vrt_die("out of memory");
    }
    memmove(o->keys + at + 1, o->keys + at, (size_t)(o->len - at) * sizeof(VStr));
    memmove(o->vals + at + 1, o->vals + at, (size_t)(o->len - at) * sizeof(VJson));
    o->keys[at] = k;
    o->vals[at] = v;
    o->len++;
}
static const char* vj_type_name(VJson v) {
    switch (v.tag) {
    case VJ_BOOL: return "bool";
    case VJ_INT: return "int";
    case VJ_FLOAT: return "float";
    case VJ_STR: return "string";
    case VJ_LIST: return "list";
    case VJ_MAP: return "map";
    }
    return "none";
}
static inline VStr v_json_type(VJson v) { return vdm_cstr(vj_type_name(v)); }

// ---- printing (the interpreter's writeValueStr) ----
static void vj_write(VSb* b, VJson v, bool quoted) {
    switch (v.tag) {
    case VJ_NULL: vsb_cstr(b, "none"); return;
    case VJ_BOOL: vsb_cstr(b, v.u.b ? "true" : "false"); return;
    case VJ_INT: vsb_i64(b, v.u.i); return;
    case VJ_FLOAT: vsb_f64(b, v.u.f); return;
    case VJ_STR: if (quoted) vgo_quote_str(b, v.u.s); else vsb_puts(b, v.u.s); return;
    case VJ_LIST:
        vsb_putc(b, '[');
        for (int64_t i = 0; i < v.u.a->len; i++) {
            if (i > 0) vsb_cstr(b, ", ");
            vj_write(b, v.u.a->data[i], true);
        }
        vsb_putc(b, ']');
        return;
    case VJ_MAP:
        vsb_putc(b, '{');
        for (int64_t i = 0; i < v.u.o->len; i++) {
            if (i > 0) vsb_cstr(b, ", ");
            vgo_quote_str(b, v.u.o->keys[i]);
            vsb_cstr(b, ": ");
            vj_write(b, v.u.o->vals[i], true);
        }
        vsb_putc(b, '}');
        return;
    }
}
static VStr v_json_to_str(VJson v) {
    if (v.tag == VJ_STR) return v.u.s;
    VSb b = {0};
    vj_write(&b, v, false);
    return vsb_str(&b);
}
static void v_print_json(VJson v, bool quoted) {
    if (v.tag == VJ_STR && !quoted) { v_print_str(v.u.s); return; }
    VSb b = {0};
    vj_write(&b, v, quoted);
    if (b.len > 0) fwrite(b.p, 1, (size_t)b.len, stdout);
    vsb_free(&b);
}

// ---- json.parse: Go encoding/json scanner (syntax errors) ----
enum {
    VJS_BeginValueOrEmpty, VJS_BeginValue, VJS_BeginStringOrEmpty, VJS_BeginString, VJS_EndValue, VJS_EndTop,
    VJS_InString, VJS_InStringEsc, VJS_InStringEscU, VJS_InStringEscU1, VJS_InStringEscU12, VJS_InStringEscU123,
    VJS_Neg, VJS_1, VJS_0, VJS_Dot, VJS_Dot0, VJS_E, VJS_ESign, VJS_E0,
    VJS_T, VJS_Tr, VJS_Tru, VJS_F, VJS_Fa, VJS_Fal, VJS_Fals, VJS_N, VJS_Nu, VJS_Nul, VJS_Error
};
enum { VJS_PObjKey, VJS_PObjVal, VJS_PArrVal };
typedef struct {
    int step;
    bool end_top;
    int8_t* ps;
    int64_t nps, cap;
    bool err;
    bool eof_err;
    unsigned char err_c;
    const char* err_ctx;
} VJScan;
static int vjs_error(VJScan* s, unsigned char c, const char* ctx) {
    s->step = VJS_Error;
    if (!s->err) { s->err = true; s->err_c = c; s->err_ctx = ctx; }
    return -1;
}
static int vjs_push(VJScan* s, unsigned char c, int8_t st) {
    if (s->nps == s->cap) {
        s->cap = s->cap ? s->cap * 2 : 64;
        s->ps = (int8_t*)realloc(s->ps, (size_t)s->cap);
        if (!s->ps) vrt_die("out of memory");
    }
    s->ps[s->nps++] = st;
    if (s->nps <= 10000) return 0;
    return vjs_error(s, c, "exceeded max depth");
}
static void vjs_pop(VJScan* s) {
    s->nps--;
    if (s->nps == 0) { s->step = VJS_EndTop; s->end_top = true; }
    else s->step = VJS_EndValue;
}
static inline bool vjs_space(unsigned char c) { return c == ' ' || c == '\t' || c == '\r' || c == '\n'; }
static inline bool vjs_hex(unsigned char c) { return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'); }
// Returns -1 on error (scanError), 1 for scanEnd, 0 otherwise.
static int vjs_step(VJScan* s, unsigned char c) {
    for (;;) {
        switch (s->step) {
        case VJS_BeginValueOrEmpty:
            if (vjs_space(c)) return 0;
            if (c == ']') { s->step = VJS_EndValue; continue; }
            s->step = VJS_BeginValue;
            continue;
        case VJS_BeginValue:
            if (vjs_space(c)) return 0;
            switch (c) {
            case '{': s->step = VJS_BeginStringOrEmpty; return vjs_push(s, c, VJS_PObjKey);
            case '[': s->step = VJS_BeginValueOrEmpty; return vjs_push(s, c, VJS_PArrVal);
            case '"': s->step = VJS_InString; return 0;
            case '-': s->step = VJS_Neg; return 0;
            case '0': s->step = VJS_0; return 0;
            case 't': s->step = VJS_T; return 0;
            case 'f': s->step = VJS_F; return 0;
            case 'n': s->step = VJS_N; return 0;
            }
            if (c >= '1' && c <= '9') { s->step = VJS_1; return 0; }
            return vjs_error(s, c, "looking for beginning of value");
        case VJS_BeginStringOrEmpty:
            if (vjs_space(c)) return 0;
            if (c == '}') { s->ps[s->nps - 1] = VJS_PObjVal; s->step = VJS_EndValue; continue; }
            s->step = VJS_BeginString;
            continue;
        case VJS_BeginString:
            if (vjs_space(c)) return 0;
            if (c == '"') { s->step = VJS_InString; return 0; }
            return vjs_error(s, c, "looking for beginning of object key string");
        case VJS_EndValue: {
            int64_t n = s->nps;
            if (n == 0) { s->step = VJS_EndTop; s->end_top = true; continue; }
            if (vjs_space(c)) return 0;
            int ps = s->ps[n - 1];
            if (ps == VJS_PObjKey) {
                if (c == ':') { s->ps[n - 1] = VJS_PObjVal; s->step = VJS_BeginValue; return 0; }
                return vjs_error(s, c, "after object key");
            }
            if (ps == VJS_PObjVal) {
                if (c == ',') { s->ps[n - 1] = VJS_PObjKey; s->step = VJS_BeginString; return 0; }
                if (c == '}') { vjs_pop(s); return 0; }
                return vjs_error(s, c, "after object key:value pair");
            }
            if (c == ',') { s->step = VJS_BeginValue; return 0; }
            if (c == ']') { vjs_pop(s); return 0; }
            return vjs_error(s, c, "after array element");
        }
        case VJS_EndTop:
            if (!vjs_space(c)) (void)vjs_error(s, c, "after top-level value");
            return 1;
        case VJS_InString:
            if (c == '"') { s->step = VJS_EndValue; return 0; }
            if (c == '\\') { s->step = VJS_InStringEsc; return 0; }
            if (c < 0x20) return vjs_error(s, c, "in string literal");
            return 0;
        case VJS_InStringEsc:
            switch (c) {
            case 'b': case 'f': case 'n': case 'r': case 't': case '\\': case '/': case '"':
                s->step = VJS_InString; return 0;
            case 'u': s->step = VJS_InStringEscU; return 0;
            }
            return vjs_error(s, c, "in string escape code");
        case VJS_InStringEscU: case VJS_InStringEscU1: case VJS_InStringEscU12: case VJS_InStringEscU123:
            if (vjs_hex(c)) { s->step = s->step == VJS_InStringEscU123 ? VJS_InString : s->step + 1; return 0; }
            return vjs_error(s, c, "in \\u hexadecimal character escape");
        case VJS_Neg:
            if (c == '0') { s->step = VJS_0; return 0; }
            if (c >= '1' && c <= '9') { s->step = VJS_1; return 0; }
            return vjs_error(s, c, "in numeric literal");
        case VJS_1:
            if (c >= '0' && c <= '9') return 0;
            s->step = VJS_0;
            continue;
        case VJS_0:
            if (c == '.') { s->step = VJS_Dot; return 0; }
            if (c == 'e' || c == 'E') { s->step = VJS_E; return 0; }
            s->step = VJS_EndValue;
            continue;
        case VJS_Dot:
            if (c >= '0' && c <= '9') { s->step = VJS_Dot0; return 0; }
            return vjs_error(s, c, "after decimal point in numeric literal");
        case VJS_Dot0:
            if (c >= '0' && c <= '9') return 0;
            if (c == 'e' || c == 'E') { s->step = VJS_E; return 0; }
            s->step = VJS_EndValue;
            continue;
        case VJS_E:
            if (c == '+' || c == '-') { s->step = VJS_ESign; return 0; }
            s->step = VJS_ESign;
            continue;
        case VJS_ESign:
            if (c >= '0' && c <= '9') { s->step = VJS_E0; return 0; }
            return vjs_error(s, c, "in exponent of numeric literal");
        case VJS_E0:
            if (c >= '0' && c <= '9') return 0;
            s->step = VJS_EndValue;
            continue;
        case VJS_T: if (c == 'r') { s->step = VJS_Tr; return 0; } return vjs_error(s, c, "in literal true (expecting 'r')");
        case VJS_Tr: if (c == 'u') { s->step = VJS_Tru; return 0; } return vjs_error(s, c, "in literal true (expecting 'u')");
        case VJS_Tru: if (c == 'e') { s->step = VJS_EndValue; return 0; } return vjs_error(s, c, "in literal true (expecting 'e')");
        case VJS_F: if (c == 'a') { s->step = VJS_Fa; return 0; } return vjs_error(s, c, "in literal false (expecting 'a')");
        case VJS_Fa: if (c == 'l') { s->step = VJS_Fal; return 0; } return vjs_error(s, c, "in literal false (expecting 'l')");
        case VJS_Fal: if (c == 's') { s->step = VJS_Fals; return 0; } return vjs_error(s, c, "in literal false (expecting 's')");
        case VJS_Fals: if (c == 'e') { s->step = VJS_EndValue; return 0; } return vjs_error(s, c, "in literal false (expecting 'e')");
        case VJS_N: if (c == 'u') { s->step = VJS_Nu; return 0; } return vjs_error(s, c, "in literal null (expecting 'u')");
        case VJS_Nu: if (c == 'l') { s->step = VJS_Nul; return 0; } return vjs_error(s, c, "in literal null (expecting 'l')");
        case VJS_Nul: if (c == 'l') { s->step = VJS_EndValue; return 0; } return vjs_error(s, c, "in literal null (expecting 'l')");
        default:
            return -1;
        }
    }
}
// Go's quoteChar: the offending byte as a quoted Go character literal.
static void vjs_quote_char(VSb* b, unsigned char c) {
    if (c == '\'') { vsb_cstr(b, "'\\''"); return; }
    if (c == '"') { vsb_cstr(b, "'\"'"); return; }
    vsb_putc(b, '\'');
    vgo_quote_rune_body(b, (int32_t)c, '"');
    vsb_putc(b, '\'');
}
// checkValid: returns true when s is one well-formed JSON value; otherwise
// leaves Go's error text in *msg.
static bool vjs_check(const unsigned char* p, int64_t n, VSb* msg) {
    VJScan s;
    memset(&s, 0, sizeof s);
    s.step = VJS_BeginValue;
    bool bad = false;
    for (int64_t i = 0; i < n; i++) {
        if (vjs_step(&s, p[i]) == -1) { bad = true; break; }
    }
    if (!bad && !s.err) {
        if (!s.end_top) {
            (void)vjs_step(&s, ' ');
            if (!s.end_top && !s.err) s.eof_err = true;
        }
    }
    free(s.ps);
    if (s.eof_err) { vsb_cstr(msg, "unexpected end of JSON input"); return false; }
    if (s.err) {
        vsb_cstr(msg, "invalid character ");
        vjs_quote_char(msg, s.err_c);
        vsb_putc(msg, ' ');
        vsb_cstr(msg, s.err_ctx);
        return false;
    }
    return true;
}

// ---- json.parse under GOEXPERIMENT=jsonv2 (Go 1.27+): encoding/json is
// backed by jsontext, whose CheckNextValue validates the document first and
// whose errors are reworded by json's transformSyntacticError. ----
static bool vj2_full_rune(const unsigned char* p, int64_t n) {
    if (n <= 0) return false;
    unsigned char c = p[0];
    int size, lo = 0x80, hi = 0xBF;
    if (c < 0xC2) return true;
    else if (c < 0xE0) size = 2;
    else if (c < 0xF0) { size = 3; if (c == 0xE0) lo = 0xA0; else if (c == 0xED) hi = 0x9F; }
    else if (c < 0xF5) { size = 4; if (c == 0xF0) lo = 0x90; else if (c == 0xF4) hi = 0x8F; }
    else return true;
    if (n >= size) return true;
    if (n > 1 && (p[1] < lo || hi < p[1])) return true;
    if (n > 2 && (p[2] < 0x80 || 0xBF < p[2])) return true;
    return false;
}
// jsonwire.QuoteRune
static void vj2_quote_rune(VSb* m, const unsigned char* p, int64_t n) {
    static const char hx[] = "0123456789abcdef";
    int sz = 1;
    int32_t r = p[0] < 0x80 ? (int32_t)p[0] : vgo_rune(p, n, &sz);
    if (r == 0xFFFD && sz == 1) {
        vsb_cstr(m, "'\\x");
        if (p[0] >= 16) vsb_putc(m, hx[p[0] >> 4]);
        vsb_putc(m, hx[p[0] & 15]);
        vsb_putc(m, '\'');
        return;
    }
    vsb_putc(m, '\'');
    vgo_quote_rune_body(m, r, '\'');
    vsb_putc(m, '\'');
}
enum { VJ2_OK = 0, VJ2_EOF = 1, VJ2_ERR = 2 };
typedef struct { const unsigned char* b; int64_t n; VSb* m; } VJ2;
static int vj2_char_err(VJ2* s, int64_t i, const char* where) {
    vsb_cstr(s->m, "invalid character ");
    vj2_quote_rune(s->m, s->b + i, s->n - i);
    vsb_putc(s->m, ' ');
    vsb_cstr(s->m, where);
    return VJ2_ERR;
}
// InvalidTextError{"escape sequence", what, "in string"}
static int vj2_esc_err(VJ2* s, int64_t i, int64_t k) {
    const unsigned char* w = s->b + i;
    vsb_cstr(s->m, "invalid escape sequence ");
    bool esc = false;
    int64_t runes = 0;
    for (int64_t j = 0; j < k;) {
        int sz = 1;
        int32_t r = w[j] < 0x80 ? (int32_t)w[j] : vgo_rune(w + j, k - j, &sz);
        if (r == 0x60 || r == 0xFFFD || vgo_is_space(r) || !vgo_is_print(r)) esc = true;
        runes++;
        j += sz;
    }
    if (runes == 1) vj2_quote_rune(s->m, w, k);
    else if (esc) vgo_quote(s->m, (const char*)w, k);
    else { vsb_putc(s->m, 0x60); vsb_put(s->m, (const char*)w, k); vsb_putc(s->m, 0x60); }
    vsb_cstr(s->m, " in string");
    return VJ2_ERR;
}
static inline int64_t vj2_ws(VJ2* s, int64_t i) {
    while (i < s->n && (s->b[i] == ' ' || s->b[i] == '\t' || s->b[i] == '\r' || s->b[i] == '\n')) i++;
    return i;
}
static inline bool vj2_digit(VJ2* s, int64_t i) { return i < s->n && s->b[i] >= '0' && s->b[i] <= '9'; }
static int vj2_string(VJ2* s, int64_t* pos) {
    const unsigned char* b = s->b;
    int64_t n = s->n, i = *pos;
    if (i >= n) return VJ2_EOF;
    if (b[i] != '"') return vj2_char_err(s, i, "looking for beginning of object key string");
    i++;
    for (;;) {
        while (i < n && b[i] < 0x80 && b[i] >= ' ' && b[i] != '\\' && b[i] != '"') i++;
        if (i >= n) return VJ2_EOF;
        if (b[i] == '"') { *pos = i + 1; return VJ2_OK; }
        int sz = 1;
        int32_t r = b[i] < 0x80 ? (int32_t)b[i] : vgo_rune(b + i, n - i, &sz);
        if (sz > 1) { i += sz; continue; }
        if (r == '\\') {
            if (n < i + 2) return VJ2_EOF;
            unsigned char c = b[i + 1];
            if (c == '/' || c == '"' || c == '\\' || c == 'b' || c == 'f' || c == 'n' || c == 'r' || c == 't') { i += 2; continue; }
            if (c == 'u') {
                if (n < i + 6) {
                    bool prefix = true;
                    for (int64_t j = 2; j < n - i; j++) if (!vjs_hex(b[i + j])) prefix = false;
                    if (prefix) return VJ2_EOF;
                    return vj2_esc_err(s, i, n - i);
                }
                for (int j = 2; j < 6; j++) if (!vjs_hex(b[i + j])) return vj2_esc_err(s, i, 6);
                i += 6;
                continue;
            }
            return vj2_esc_err(s, i, 2);
        }
        if (r == 0xFFFD) {
            if (!vj2_full_rune(b + i, n - i)) return VJ2_EOF;
            i++;
            continue;
        }
        return vj2_char_err(s, i, "in string");
    }
}
static int vj2_number(VJ2* s, int64_t* pos) {
    int64_t i = *pos;
    if (s->b[i] == '-') i++;
    if (i >= s->n) return VJ2_EOF;
    if (s->b[i] == '0') i++;
    else if (s->b[i] >= '1' && s->b[i] <= '9') { while (vj2_digit(s, i)) i++; }
    else return vj2_char_err(s, i, "in numeric literal");
    if (i < s->n && s->b[i] == '.') {
        i++;
        if (i >= s->n) return VJ2_EOF;
        if (!vj2_digit(s, i)) return vj2_char_err(s, i, "in numeric literal");
        while (vj2_digit(s, i)) i++;
    }
    if (i < s->n && (s->b[i] == 'e' || s->b[i] == 'E')) {
        i++;
        if (i < s->n && (s->b[i] == '-' || s->b[i] == '+')) i++;
        if (i >= s->n) return VJ2_EOF;
        if (!vj2_digit(s, i)) return vj2_char_err(s, i, "in numeric literal");
        while (vj2_digit(s, i)) i++;
    }
    *pos = i;
    return VJ2_OK;
}
static int vj2_literal(VJ2* s, int64_t* pos, const char* lit) {
    int64_t i = *pos, k = (int64_t)strlen(lit);
    for (int64_t j = 0; j < k && i + j < s->n; j++) {
        if (s->b[i + j] != (unsigned char)lit[j]) {
            char where[48];
            snprintf(where, sizeof where, "in literal %s (expecting '%c')", lit, lit[j]);
            return vj2_char_err(s, i + j, where);
        }
    }
    if (s->n - i < k) return VJ2_EOF;
    *pos = i + k;
    return VJ2_OK;
}
static int vj2_value(VJ2* s, int64_t* pos, int depth) {
    int64_t i = *pos;
    unsigned char c = s->b[i];
    switch (c) {
    case 'n': return vj2_literal(s, pos, "null");
    case 't': return vj2_literal(s, pos, "true");
    case 'f': return vj2_literal(s, pos, "false");
    case '"': return vj2_string(s, pos);
    case '{': case '[': {
        bool obj = c == '{';
        if (depth == 10001) { vsb_cstr(s->m, "exceeded max depth"); return VJ2_ERR; }
        i = vj2_ws(s, i + 1);
        if (i >= s->n) return VJ2_EOF;
        if (s->b[i] == (obj ? '}' : ']')) { *pos = i + 1; return VJ2_OK; }
        depth++;
        for (;;) {
            int r;
            i = vj2_ws(s, i);
            if (i >= s->n) return VJ2_EOF;
            if (obj) {
                if ((r = vj2_string(s, &i)) != VJ2_OK) return r;
                i = vj2_ws(s, i);
                if (i >= s->n) return VJ2_EOF;
                if (s->b[i] != ':') return vj2_char_err(s, i, "after object key");
                i = vj2_ws(s, i + 1);
                if (i >= s->n) return VJ2_EOF;
            }
            if ((r = vj2_value(s, &i, depth)) != VJ2_OK) return r;
            i = vj2_ws(s, i);
            if (i >= s->n) return VJ2_EOF;
            if (s->b[i] == ',') { i++; continue; }
            if (s->b[i] == (obj ? '}' : ']')) { *pos = i + 1; return VJ2_OK; }
            return vj2_char_err(s, i, obj ? "after object key:value pair" : "after array element");
        }
    }
    }
    if (c == '-' || (c >= '0' && c <= '9')) return vj2_number(s, pos);
    return vj2_char_err(s, i, "looking for beginning of value");
}
static bool vj2_check(const unsigned char* p, int64_t n, VSb* msg) {
    VJ2 s = {p, n, msg};
    int64_t i = vj2_ws(&s, 0);
    int r = VJ2_EOF;
    if (i < n) r = vj2_value(&s, &i, 1);
    if (r == VJ2_OK) {
        i = vj2_ws(&s, i);
        if (i < n) r = vj2_char_err(&s, i, "after top-level value");
    }
    if (r == VJ2_EOF) { msg->len = 0; vsb_cstr(msg, "unexpected end of JSON input"); }
    return r == VJ2_OK;
}

// ---- json.parse: decoding a validated document ----
typedef struct { const unsigned char* s; int64_t n; int64_t pos; VSb err; bool has_err; } VJP;
static inline void vjp_ws(VJP* p) { while (p->pos < p->n && vjs_space(p->s[p->pos])) p->pos++; }
static int32_t vjp_u4(const unsigned char* s, int64_t n) {
    if (n < 6 || s[0] != '\\' || s[1] != 'u') return -1;
    int32_t r = 0;
    for (int k = 2; k < 6; k++) {
        unsigned char c = s[k];
        int d;
        if (c >= '0' && c <= '9') d = c - '0';
        else if (c >= 'a' && c <= 'f') d = c - 'a' + 10;
        else if (c >= 'A' && c <= 'F') d = c - 'A' + 10;
        else return -1;
        r = r * 16 + d;
    }
    return r;
}
// Go's unquoteBytes on a validated string literal starting at p->pos ('"').
static VStr vjp_string(VJP* p) {
    int64_t start = ++p->pos;
    int64_t end = start;
    bool plain = true;
    while (p->s[end] != '"') {
        unsigned char c = p->s[end];
        if (c == '\\') { plain = false; end += 2; continue; }
        if (c >= 0x80) {
            int sz;
            int32_t r = vgo_rune(p->s + end, p->n - end, &sz);
            if (r == 0xFFFD && sz == 1) plain = false;
            end += sz;
            continue;
        }
        end++;
    }
    p->pos = end + 1;
    if (plain) return vdm_copy((const char*)p->s + start, end - start);
    VSb b = {0};
    const unsigned char* s = p->s;
    int64_t r = start;
    while (r < end) {
        unsigned char c = s[r];
        if (c == '\\') {
            r++;
            switch (s[r]) {
            case '"': case '\\': case '/': case '\'': vsb_putc(&b, (char)s[r]); r++; break;
            case 'b': vsb_putc(&b, '\b'); r++; break;
            case 'f': vsb_putc(&b, '\f'); r++; break;
            case 'n': vsb_putc(&b, '\n'); r++; break;
            case 'r': vsb_putc(&b, '\r'); r++; break;
            case 't': vsb_putc(&b, '\t'); r++; break;
            case 'u': {
                r--;
                int32_t rr = vjp_u4(s + r, end - r);
                r += 6;
                if (rr >= 0xD800 && rr < 0xE000) {
                    int32_t rr1 = vjp_u4(s + r, end - r);
                    if (rr < 0xDC00 && rr1 >= 0xDC00 && rr1 < 0xE000) {
                        r += 6;
                        vsb_rune(&b, (((rr - 0xD800) << 10) | (rr1 - 0xDC00)) + 0x10000);
                        break;
                    }
                    rr = 0xFFFD;
                }
                vsb_rune(&b, rr);
                break;
            }
            }
            continue;
        }
        if (c < 0x80) { vsb_putc(&b, (char)c); r++; continue; }
        int sz;
        int32_t rr = vgo_rune(s + r, end - r, &sz);
        vsb_rune(&b, rr);
        r += sz;
    }
    return vsb_str(&b);
}
static VJson vjp_value(VJP* p);
static VJson vjp_number(VJP* p) {
    int64_t start = p->pos;
    while (p->pos < p->n) {
        unsigned char c = p->s[p->pos];
        if ((c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E') p->pos++;
        else break;
    }
    int64_t len = p->pos - start;
    char sbuf[64];
    char* buf = len < 63 ? sbuf : (char*)malloc((size_t)len + 1);
    memcpy(buf, p->s + start, (size_t)len);
    buf[len] = '\0';
    double f = strtod(buf, NULL);
    if (buf != sbuf) free(buf);
    if (f > 1.7976931348623157e308 || f < -1.7976931348623157e308) {
        if (!p->has_err) {
            p->has_err = true;
            vsb_cstr(&p->err, "json: cannot unmarshal number ");
            vsb_put(&p->err, (const char*)p->s + start, len);
            vsb_cstr(&p->err, " into Go value of type float64");
        }
        return vj_null();
    }
    if (f == trunc(f) && fabs(f) < 9.007199254740992e15) return vj_int((int64_t)f);
    return vj_float(f);
}
typedef struct { VStr k; VJson v; int64_t idx; } VJKv;
static int vjp_kv_cmp(const void* a, const void* b) {
    const VJKv* x = (const VJKv*)a;
    const VJKv* y = (const VJKv*)b;
    int c = v_str_cmp(x->k, y->k);
    if (c != 0) return c;
    return (x->idx > y->idx) - (x->idx < y->idx);
}
static VJson vjp_value(VJP* p) {
    vjp_ws(p);
    unsigned char c = p->s[p->pos];
    switch (c) {
    case '{': {
        p->pos++;
        int64_t n = 0, cap = 8;
        VJKv* kv = (VJKv*)malloc((size_t)cap * sizeof(VJKv));
        if (!kv) vrt_die("out of memory");
        vjp_ws(p);
        if (p->s[p->pos] == '}') {
            p->pos++;
        } else {
            for (;;) {
                vjp_ws(p);
                VStr k = vjp_string(p);
                vjp_ws(p);
                p->pos++; // ':'
                VJson v = vjp_value(p);
                if (n == cap) {
                    cap *= 2;
                    kv = (VJKv*)realloc(kv, (size_t)cap * sizeof(VJKv));
                    if (!kv) vrt_die("out of memory");
                }
                kv[n].k = k; kv[n].v = v; kv[n].idx = n; n++;
                vjp_ws(p);
                if (p->s[p->pos++] == '}') break; // else ','
            }
        }
        if (n > 1) qsort(kv, (size_t)n, sizeof(VJKv), vjp_kv_cmp);
        VJObj* o = vj_obj_new(n);
        for (int64_t i = 0; i < n; i++) {
            if (i + 1 < n && v_str_eq(kv[i].k, kv[i + 1].k)) continue; // duplicate key: the last one wins
            o->keys[o->len] = kv[i].k;
            o->vals[o->len] = kv[i].v;
            o->len++;
        }
        free(kv);
        return vj_map(o);
    }
    case '[': {
        p->pos++;
        VJArr* a = vj_arr_new(0);
        vjp_ws(p);
        if (p->s[p->pos] == ']') { p->pos++; return vj_list(a); }
        for (;;) {
            vj_arr_push(a, vjp_value(p));
            vjp_ws(p);
            if (p->s[p->pos++] == ']') break;
        }
        return vj_list(a);
    }
    case '"': return vj_str(vjp_string(p));
    case 't': p->pos += 4; return vj_bool(true);
    case 'f': p->pos += 5; return vj_bool(false);
    case 'n': p->pos += 4; return vj_null();
    }
    return vjp_number(p);
}
static VJson v_json_parse(VStr src) {
    VSb msg = {0};
    if (!(VJ_JSONV2 ? vj2_check : vjs_check)((const unsigned char*)src.data, src.len, &msg)) {
        VSb e = {0};
        vsb_cstr(&e, "json.parse: ");
        vsb_put(&e, msg.p, msg.len);
        vsb_free(&msg);
        vsb_raise(&e);
    }
    vsb_free(&msg);
    VJP p;
    memset(&p, 0, sizeof p);
    p.s = (const unsigned char*)src.data;
    p.n = src.len;
    VJson v = vjp_value(&p);
    if (p.has_err) {
        VSb e = {0};
        vsb_cstr(&e, "json.parse: ");
        vsb_put(&e, p.err.p, p.err.len);
        vsb_free(&p.err);
        vsb_raise(&e);
    }
    return v;
}

// ---- json.stringify: Go json.Marshal output ----
static void vj_enc_str(VSb* b, const char* data, int64_t n) {
    static const char hx[] = "0123456789abcdef";
    const unsigned char* s = (const unsigned char*)data;
    vsb_putc(b, '"');
    int64_t start = 0, i = 0;
    while (i < n) {
        unsigned char c = s[i];
        if (c < 0x80) {
            if (c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&') { i++; continue; }
            vsb_put(b, data + start, i - start);
            switch (c) {
            case '\\': case '"': vsb_putc(b, '\\'); vsb_putc(b, (char)c); break;
            case '\b': vsb_cstr(b, "\\b"); break;
            case '\f': vsb_cstr(b, "\\f"); break;
            case '\n': vsb_cstr(b, "\\n"); break;
            case '\r': vsb_cstr(b, "\\r"); break;
            case '\t': vsb_cstr(b, "\\t"); break;
            default:
                vsb_cstr(b, "\\u00"); vsb_putc(b, hx[c >> 4]); vsb_putc(b, hx[c & 0xF]);
            }
            i++;
            start = i;
            continue;
        }
        int sz;
        int32_t r = vgo_rune(s + i, n - i, &sz);
        if (r == 0xFFFD && sz == 1) {
            vsb_put(b, data + start, i - start);
            vsb_cstr(b, "\\ufffd");
            i++;
            start = i;
            continue;
        }
        if (r == 0x2028 || r == 0x2029) {
            vsb_put(b, data + start, i - start);
            vsb_cstr(b, "\\u202");
            vsb_putc(b, hx[r & 0xF]);
            i += sz;
            start = i;
            continue;
        }
        i += sz;
    }
    vsb_put(b, data + start, n - start);
    vsb_putc(b, '"');
}
static inline void vj_enc_vstr(VSb* b, VStr s) { vj_enc_str(b, s.data, s.len); }
// Shortest round-trip decimal digits of a finite, non-zero |v| (as vrt_f64_to_buf).
static int vj_f64_digits(double v, char* dig, int* dp) {
    char e[48];
    if (v < 0) v = -v;
    if (v < 2.2250738585072014e-308) {
        for (int p = 0; p <= 16; p++) {
            snprintf(e, sizeof e, "%.*e", p, v);
            if (strtod(e, NULL) == v) break;
        }
    } else {
        snprintf(e, sizeof e, "%.14e", v);
        if (strtod(e, NULL) != v) {
            snprintf(e, sizeof e, "%.15e", v);
            if (strtod(e, NULL) != v) snprintf(e, sizeof e, "%.16e", v);
        }
    }
    int nd = 0;
    const char* s = e;
    for (; *s && *s != 'e'; s++) if (*s >= '0' && *s <= '9') dig[nd++] = *s;
    int ex = (*s == 'e') ? atoi(s + 1) : 0;
    while (nd > 1 && dig[nd - 1] == '0') nd--;
    *dp = ex + 1;
    return nd;
}
// Go encoding/json floatEncoder (ES6 number formatting).
static void vj_enc_f64(VSb* b, double f) {
    if (f == 0) { if (signbit(f)) vsb_putc(b, '-'); vsb_putc(b, '0'); return; }
    if (f < 0) vsb_putc(b, '-');
    double a = fabs(f);
    char dig[24];
    int dp = 0;
    int nd = vj_f64_digits(a, dig, &dp);
    if (a < 1e-6 || a >= 1e21) {
        vsb_putc(b, dig[0]);
        if (nd > 1) { vsb_putc(b, '.'); vsb_put(b, dig + 1, nd - 1); }
        vsb_putc(b, 'e');
        int ex = dp - 1;
        vsb_putc(b, ex < 0 ? '-' : '+');
        if (ex < 0) ex = -ex;
        if (ex >= 100) { vsb_putc(b, (char)('0' + ex / 100)); vsb_putc(b, (char)('0' + ex / 10 % 10)); vsb_putc(b, (char)('0' + ex % 10)); }
        else if (ex >= 10) { vsb_putc(b, (char)('0' + ex / 10)); vsb_putc(b, (char)('0' + ex % 10)); }
        else vsb_putc(b, (char)('0' + ex)); // json.Marshal trims e-07 to e-7 (e+NN always has two digits here)
        return;
    }
    if (dp > 0) {
        for (int i = 0; i < dp; i++) vsb_putc(b, i < nd ? dig[i] : '0');
        if (nd > dp) { vsb_putc(b, '.'); vsb_put(b, dig + dp, nd - dp); }
    } else {
        vsb_putc(b, '0');
        vsb_putc(b, '.');
        for (int i = 0; i < -dp; i++) vsb_putc(b, '0');
        vsb_put(b, dig, nd);
    }
}
// Encoding state: the first unsupported float (NaN/Inf) is reported after the
// whole value was walked, so a type error anywhere wins, as in the interpreter.
typedef struct { VSb out; const char* bad_float; } VJEnc;
static inline void vj_enc_float(VJEnc* e, double f) {
    if (f != f || f > 1.7976931348623157e308 || f < -1.7976931348623157e308) {
        if (!e->bad_float) e->bad_float = f != f ? "NaN" : (f > 0 ? "+Inf" : "-Inf");
        vsb_putc(&e->out, '0');
        return;
    }
    vj_enc_f64(&e->out, f);
}
__attribute__((noinline, cold, noreturn))
static void vj_enc_fail(VJEnc* e, const char* what, const char* tname) {
    vsb_free(&e->out);
    VSb m = {0};
    vsb_cstr(&m, what);
    vsb_cstr(&m, tname);
    vsb_raise(&m);
}
static VStr vj_enc_finish(VJEnc* e) {
    if (e->bad_float) {
        vsb_free(&e->out);
        VSb m = {0};
        vsb_cstr(&m, "json.stringify: json: unsupported value: ");
        vsb_cstr(&m, e->bad_float);
        vsb_raise(&m);
    }
    return vsb_str(&e->out);
}
static void vj_encode(VJEnc* e, VJson v) {
    switch (v.tag) {
    case VJ_NULL: vsb_cstr(&e->out, "null"); return;
    case VJ_BOOL: vsb_cstr(&e->out, v.u.b ? "true" : "false"); return;
    case VJ_INT: vsb_i64(&e->out, v.u.i); return;
    case VJ_FLOAT: vj_enc_float(e, v.u.f); return;
    case VJ_STR: vj_enc_vstr(&e->out, v.u.s); return;
    case VJ_LIST:
        vsb_putc(&e->out, '[');
        for (int64_t i = 0; i < v.u.a->len; i++) {
            if (i > 0) vsb_putc(&e->out, ',');
            vj_encode(e, v.u.a->data[i]);
        }
        vsb_putc(&e->out, ']');
        return;
    case VJ_MAP:
        vsb_putc(&e->out, '{');
        for (int64_t i = 0; i < v.u.o->len; i++) {
            if (i > 0) vsb_putc(&e->out, ',');
            vj_enc_vstr(&e->out, v.u.o->keys[i]);
            vsb_putc(&e->out, ':');
            vj_encode(e, v.u.o->vals[i]);
        }
        vsb_putc(&e->out, '}');
        return;
    }
}
static VStr v_json_stringify(VJson v) {
    VJEnc e;
    memset(&e, 0, sizeof e);
    vj_encode(&e, v);
    return vj_enc_finish(&e);
}

// ---- dynamic operations (the interpreter's rules for untyped values) ----
__attribute__((noinline, cold, noreturn))
static void vj_fail1(const char* pre, VJson v, const char* post) {
    VSb m = {0};
    vsb_cstr(&m, pre);
    vsb_cstr(&m, vj_type_name(v));
    vsb_cstr(&m, post);
    vsb_raise(&m);
}
__attribute__((noinline, cold, noreturn))
static void vj_fail2(const char* pre, VJson a, const char* mid, VJson b) {
    VSb m = {0};
    vsb_cstr(&m, pre);
    vsb_cstr(&m, vj_type_name(a));
    vsb_cstr(&m, mid);
    vsb_cstr(&m, vj_type_name(b));
    vsb_raise(&m);
}
static inline bool vj_is_num(VJson v) { return v.tag == VJ_INT || v.tag == VJ_FLOAT; }
static inline double vj_num(VJson v) { return v.tag == VJ_INT ? (double)v.u.i : v.u.f; }
static bool vj_truthy(VJson v) {
    switch (v.tag) {
    case VJ_NULL: return false;
    case VJ_BOOL: return v.u.b;
    case VJ_INT: return v.u.i != 0;
    case VJ_FLOAT: return v.u.f != 0;
    case VJ_STR: return v.u.s.len != 0;
    case VJ_LIST: return v.u.a->len > 0;
    case VJ_MAP: return v.u.o->len > 0;
    }
    return true;
}
static bool vj_eq(VJson a, VJson b) {
    if (vj_is_num(a) && vj_is_num(b)) return vj_num(a) == vj_num(b);
    if (a.tag != b.tag) return false;
    switch (a.tag) {
    case VJ_NULL: return true;
    case VJ_BOOL: return a.u.b == b.u.b;
    case VJ_STR: return v_str_eq(a.u.s, b.u.s);
    case VJ_LIST:
        if (a.u.a->len != b.u.a->len) return false;
        for (int64_t i = 0; i < a.u.a->len; i++) if (!vj_eq(a.u.a->data[i], b.u.a->data[i])) return false;
        return true;
    case VJ_MAP:
        if (a.u.o->len != b.u.o->len) return false;
        for (int64_t i = 0; i < a.u.o->len; i++) {
            if (!v_str_eq(a.u.o->keys[i], b.u.o->keys[i]) || !vj_eq(a.u.o->vals[i], b.u.o->vals[i])) return false;
        }
        return true;
    }
    return false;
}
// compareVals: numbers, strings and bools order; anything else is an error.
static int vj_cmp(VJson a, VJson b) {
    if (vj_is_num(a) && vj_is_num(b)) { double x = vj_num(a), y = vj_num(b); return (x > y) - (x < y); }
    if (a.tag == VJ_STR && b.tag == VJ_STR) { int c = v_str_cmp(a.u.s, b.u.s); return (c > 0) - (c < 0); }
    if (a.tag == VJ_BOOL && b.tag == VJ_BOOL) return (int)a.u.b - (int)b.u.b;
    vj_fail2("cannot compare ", a, " with ", b);
}
static VJson vj_arith(char op, VJson a, VJson b) {
    if (op == '+') {
        if (a.tag == VJ_STR) {
            if (b.tag == VJ_STR) return vj_str(v_str_concat(a.u.s, b.u.s));
            vj_fail1("cannot add string and ", b, "");
        }
        if (a.tag == VJ_LIST && b.tag == VJ_LIST) {
            VJArr* r = vj_arr_new(a.u.a->len + b.u.a->len);
            for (int64_t i = 0; i < a.u.a->len; i++) vj_arr_push(r, a.u.a->data[i]);
            for (int64_t i = 0; i < b.u.a->len; i++) vj_arr_push(r, b.u.a->data[i]);
            return vj_list(r);
        }
    }
    if (a.tag == VJ_INT && b.tag == VJ_INT) {
        int64_t x = a.u.i, y = b.u.i;
        switch (op) {
        case '+': return vj_int(vrt_iadd(x, y));
        case '-': return vj_int(vrt_isub(x, y));
        case '*': return vj_int(vrt_imul(x, y));
        case '/': return vj_int(vrt_idiv(x, y));
        case '%': return vj_int(vrt_imod(x, y));
        case '^':
            if (y < 0) return vj_float(pow((double)x, (double)y));
            return vj_int(v_ipow(x, y));
        }
    }
    if (!vj_is_num(a) || !vj_is_num(b)) {
        char opn[3] = {op, 0, 0};
        if (op == '^') { opn[0] = '*'; opn[1] = '*'; }
        VSb m = {0};
        vsb_cstr(&m, "operator ");
        vsb_cstr(&m, opn);
        vsb_cstr(&m, " requires numbers, got ");
        vsb_cstr(&m, vj_type_name(a));
        vsb_cstr(&m, " and ");
        vsb_cstr(&m, vj_type_name(b));
        vsb_raise(&m);
    }
    double x = vj_num(a), y = vj_num(b);
    switch (op) {
    case '+': return vj_float(x + y);
    case '-': return vj_float(x - y);
    case '*': return vj_float(x * y);
    case '/': return vj_float(x / y);
    case '%': return vj_float(fmod(x, y));
    }
    return vj_float(pow(x, y));
}
static VJson vj_neg(VJson a) {
    if (a.tag == VJ_INT) return vj_int(vrt_ineg(a.u.i));
    if (a.tag == VJ_FLOAT) return vj_float(-a.u.f);
    vj_fail1("cannot negate ", a, "");
}
// indexValue on a dynamic container.
static VJson vj_index(VJson o, VJson k) {
    switch (o.tag) {
    case VJ_LIST: {
        if (!vj_is_num(k)) vj_fail1("list index must be int, got ", k, "");
        int64_t i = k.tag == VJ_INT ? k.u.i : (int64_t)k.u.f;
        int64_t n = o.u.a->len;
        if (i < 0) i += n;
        if (i < 0 || i >= n) {
            VSb m = {0};
            vsb_cstr(&m, "list index out of range (len ");
            vsb_i64(&m, n);
            vsb_putc(&m, ')');
            vsb_raise(&m);
        }
        return o.u.a->data[i];
    }
    case VJ_STR: {
        if (!vj_is_num(k)) vj_fail1("string index must be int, got ", k, "");
        int64_t i = k.tag == VJ_INT ? k.u.i : (int64_t)k.u.f;
        VStr s = o.u.s;
        int64_t n = vgo_rune_count(s);
        if (i < 0) i += n;
        if (i < 0 || i >= n) vrt_rt_error("string index out of range");
        int64_t pos = 0;
        int sz = 1;
        int32_t r = 0;
        for (int64_t c = 0; c <= i; c++) { r = vgo_rune((const unsigned char*)s.data + pos, s.len - pos, &sz); if (c < i) pos += sz; }
        char t[4];
        int w = vgo_enc(r, t);
        return vj_str(vdm_copy(t, w));
    }
    case VJ_MAP: {
        if (k.tag == VJ_LIST || k.tag == VJ_MAP || k.tag == VJ_NULL) vj_fail1("unhashable dict key type ", k, "");
        if (k.tag != VJ_STR) return vj_null();
        int64_t at = vj_obj_search(o.u.o, k.u.s);
        return at >= 0 ? o.u.o->vals[at] : vj_null();
    }
    }
    vj_fail1("cannot index ", o, "");
}
static inline VJson vj_index_s(VJson o, VStr k) { return vj_index(o, vj_str(k)); }
static inline VJson vj_index_i(VJson o, int64_t k) { return vj_index(o, vj_int(k)); }
static int64_t vj_len(VJson v) {
    switch (v.tag) {
    case VJ_STR: return vgo_rune_count(v.u.s);
    case VJ_LIST: return v.u.a->len;
    case VJ_MAP: return v.u.o->len;
    }
    vj_fail1("len expects string, list, map, set, or array, got ", v, "");
}
static bool vj_has(VJson o, VJson k) {
    switch (o.tag) {
    case VJ_MAP:
        if (k.tag != VJ_STR) return false;
        return vj_obj_search(o.u.o, k.u.s) >= 0;
    case VJ_LIST:
        for (int64_t i = 0; i < o.u.a->len; i++) if (vj_eq(o.u.a->data[i], k)) return true;
        return false;
    case VJ_STR:
        if (k.tag != VJ_STR) vrt_rt_error("'in' for strings requires a string");
        return v_str_contains(o.u.s, k.u.s);
    }
    vj_fail1("'in' requires a list, map, or string, got ", o, "");
}
static VVec_str vj_keys(VJson o) {
    if (o.tag != VJ_MAP) vj_fail1("keys() requires a map, got ", o, "");
    VVec_str r = VVec_str_new();
    for (int64_t i = 0; i < o.u.o->len; i++) VVec_str_push(&r, o.u.o->keys[i]);
    return r;
}
// Iteration snapshot: the elements of a list, the keys of a map, the
// characters of a string.
static VJArr* vj_iter(VJson o) {
    VJArr* r = vj_arr_new(0);
    switch (o.tag) {
    case VJ_LIST:
        for (int64_t i = 0; i < o.u.a->len; i++) vj_arr_push(r, o.u.a->data[i]);
        return r;
    case VJ_MAP:
        for (int64_t i = 0; i < o.u.o->len; i++) vj_arr_push(r, vj_str(o.u.o->keys[i]));
        return r;
    case VJ_STR: {
        int64_t i = 0;
        while (i < o.u.s.len) {
            int sz;
            int32_t ch = vgo_rune((const unsigned char*)o.u.s.data + i, o.u.s.len - i, &sz);
            char t[4];
            int w = vgo_enc(ch, t);
            vj_arr_push(r, vj_str(vdm_copy(t, w)));
            i += sz;
        }
        return r;
    }
    }
    vj_fail1("cannot iterate over ", o, "");
}
// ---- conversions to static types (checked) ----
__attribute__((noinline, cold, noreturn))
static void vj_conv_fail(VJson v, const char* want) {
    VSb m = {0};
    vsb_cstr(&m, "expected ");
    vsb_cstr(&m, want);
    vsb_cstr(&m, " value, got ");
    vsb_cstr(&m, vj_type_name(v));
    vsb_raise(&m);
}
static inline int64_t vj_as_int(VJson v) { if (v.tag != VJ_INT) vj_conv_fail(v, "int"); return v.u.i; }
static inline double vj_as_float(VJson v) { if (!vj_is_num(v)) vj_conv_fail(v, "float"); return vj_num(v); }
static inline bool vj_as_bool(VJson v) { if (v.tag != VJ_BOOL) vj_conv_fail(v, "bool"); return v.u.b; }
static inline VStr vj_as_str(VJson v) { if (v.tag != VJ_STR) vj_conv_fail(v, "string"); return v.u.s; }
static inline VJArr* vj_as_list(VJson v) { if (v.tag != VJ_LIST) vj_conv_fail(v, "list"); return v.u.a; }
static inline VJObj* vj_as_map(VJson v) { if (v.tag != VJ_MAP) vj_conv_fail(v, "map"); return v.u.o; }
// int(x) / float(x) builtins on a dynamic value.
static int64_t vj_to_int(VJson v) {
    switch (v.tag) {
    case VJ_INT: return v.u.i;
    case VJ_FLOAT: return vrt_f2i(v.u.f);
    case VJ_BOOL: return v.u.b ? 1 : 0;
    case VJ_STR: return vgo_str_to_int(v.u.s);
    }
    vj_fail1("cannot convert ", v, " to int");
}
static double vj_to_float(VJson v) {
    switch (v.tag) {
    case VJ_INT: return (double)v.u.i;
    case VJ_FLOAT: return v.u.f;
    case VJ_BOOL: return v.u.b ? 1.0 : 0.0;
    case VJ_STR: return vgo_str_to_float(v.u.s);
    }
    vj_fail1("cannot convert ", v, " to float");
}
`
