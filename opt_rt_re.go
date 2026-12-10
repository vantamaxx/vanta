// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// The --opt regex runtime: a C port of Go's regexp/syntax parser, simplifier
// and compiler plus the Pike VM from regexp, so patterns, matches and error
// messages agree with the interpreter (RE2 syntax, linear time). The Unicode
// tables are generated from Go's own unicode package on first use.

var (
	optRegexRuntimeOnce sync.Once
	optRegexRuntimeSrc  string
)

// optRegexRuntime returns the C source of the regex engine with its tables.
func optRegexRuntime() string {
	optRegexRuntimeOnce.Do(func() {
		optRegexRuntimeSrc = strings.Replace(optRtRegexC, "//@@VRE_TABLES@@", optRegexTables(), 1)
	})
	return optRegexRuntimeSrc
}

// optRegexTables emits the Unicode range tables used by \p{...}, (?i) folding
// and \b/printing, mirroring regexp/syntax's unicodeTable lookup.
func optRegexTables() string {
	var b strings.Builder
	ids := map[*unicode.RangeTable]int{}
	var ranges []string
	var tabs []string
	tabID := func(t *unicode.RangeTable) int {
		if t == nil {
			return -1
		}
		if id, ok := ids[t]; ok {
			return id
		}
		off := len(ranges)
		for _, r := range t.R16 {
			ranges = append(ranges, fmt.Sprintf("{%d,%d,%d}", r.Lo, r.Hi, r.Stride))
		}
		for _, r := range t.R32 {
			ranges = append(ranges, fmt.Sprintf("{%d,%d,%d}", r.Lo, r.Hi, r.Stride))
		}
		id := len(tabs)
		tabs = append(tabs, fmt.Sprintf("{%d,%d}", off, len(ranges)-off))
		ids[t] = id
		return id
	}
	cands := map[string]bool{"Any": true, "Ascii": true, "Lc": true}
	for _, k := range optReNewNames() {
		cands[k] = true
	}
	for k := range unicode.Categories {
		cands[optReCanonicalName(k)] = true
	}
	for k := range unicode.Scripts {
		cands[optReCanonicalName(k)] = true
	}
	var names []string
	for k := range cands {
		names = append(names, k)
	}
	sort.Strings(names)
	special := []struct {
		name string
		tab  *unicode.RangeTable
	}{{"L", unicode.L}, {"ND", unicode.Nd}, {"M", unicode.M}, {"N", unicode.N}, {"P", unicode.P}, {"S", unicode.S}}
	var defines []string
	for _, s := range special {
		defines = append(defines, fmt.Sprintf("#define VRE_TAB_%s %d\n", s.name, tabID(s.tab)))
	}
	var nameRows []string
	for _, n := range names {
		t, f, s := optReLookup(n)
		if t == nil {
			continue
		}
		nameRows = append(nameRows, fmt.Sprintf("{%q,%d,%d,%d}", n, tabID(t), tabID(f), s))
	}
	var folds []string
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if f := unicode.SimpleFold(r); f != r {
			folds = append(folds, fmt.Sprintf("{%d,%d}", r, f))
		}
	}
	fmt.Fprintf(&b, "static const VReRange vre_ranges[%d] = {%s};\n", len(ranges), strings.Join(ranges, ","))
	fmt.Fprintf(&b, "static const VReTab vre_tabs[%d] = {%s};\n", len(tabs), strings.Join(tabs, ","))
	fmt.Fprintf(&b, "static const VReName vre_names[%d] = {%s};\n", len(nameRows), strings.Join(nameRows, ","))
	fmt.Fprintf(&b, "static const int32_t vre_folds[%d][2] = {%s};\n", len(folds), strings.Join(folds, ","))
	b.WriteString(strings.Join(defines, ""))
	return b.String()
}

func optReCanonicalName(name string) string {
	var b []byte
	first := true
	for i := range len(name) {
		c := name[i]
		switch {
		case c == '_' || c == '-' || c == ' ':
			c = ' '
		case first:
			if 'a' <= c && c <= 'z' {
				c -= 'a' - 'A'
			}
			first = false
		default:
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
		}
		if b == nil {
			if c == name[i] && c != ' ' {
				continue
			}
			b = make([]byte, i, len(name))
			copy(b, name[:i])
		}
		if c == ' ' {
			continue
		}
		b = append(b, c)
	}
	if b == nil {
		return name
	}
	return string(b)
}

var optReAnyTable = &unicode.RangeTable{
	R16: []unicode.Range16{{Lo: 0, Hi: 1<<16 - 1, Stride: 1}},
	R32: []unicode.Range32{{Lo: 1 << 16, Hi: unicode.MaxRune, Stride: 1}},
}
var optReASCIITable = &unicode.RangeTable{R16: []unicode.Range16{{Lo: 0, Hi: 0x7F, Stride: 1}}}
var optReASCIIFoldTable = &unicode.RangeTable{R16: []unicode.Range16{{Lo: 0, Hi: 0x7F, Stride: 1}, {Lo: 0x017F, Hi: 0x017F, Stride: 1}, {Lo: 0x212A, Hi: 0x212A, Stride: 1}}}

func optReLookup(name string) (tab, fold *unicode.RangeTable, sign int) {
	switch name {
	case "Any":
		return optReAnyTable, optReAnyTable, +1
	case "Ascii":
		return optReASCIITable, optReASCIIFoldTable, +1
	case "Lc":
		return unicode.Categories["LC"], unicode.FoldCategory["LC"], +1
	}
	if t := unicode.Categories[name]; t != nil {
		return t, unicode.FoldCategory[name], +1
	}
	if t := unicode.Scripts[name]; t != nil {
		return t, unicode.FoldScript[name], +1
	}
	if t, f, sign, ok := optReLookupNew(name); ok {
		return t, f, sign
	}
	for s := range unicode.Scripts {
		if optReCanonicalName(s) == name {
			return unicode.Scripts[s], unicode.FoldScript[s], +1
		}
	}
	return nil, nil, 0
}

const optRtRegexC = `// ---- Regular expressions: a C port of Go's regexp + regexp/syntax ----
// RE2 syntax, leftmost-first (Perl) semantics, UTF-8, linear-time Pike VM.
// The parser, simplifier and compiler follow Go's implementation step by step
// so that programs, matches and error messages agree with the interpreter.

#define VRE_RUNE_ERROR 0xFFFD
#define VRE_MAX_RUNE 0x10FFFF
#define VRE_MIN_FOLD 0x0041
#define VRE_MAX_FOLD 0x1e943

static int32_t vre_decode(const unsigned char* s, int64_t n, int* width) {
    if (n <= 0) { *width = 0; return VRE_RUNE_ERROR; }
    unsigned c0 = s[0];
    if (c0 < 0x80) { *width = 1; return (int32_t)c0; }
    int need;
    uint32_t r;
    unsigned lo = 0x80, hi = 0xBF;
    if (c0 < 0xC2) goto bad;
    else if (c0 < 0xE0) { need = 1; r = c0 & 0x1F; }
    else if (c0 < 0xF0) { need = 2; r = c0 & 0x0F; if (c0 == 0xE0) lo = 0xA0; else if (c0 == 0xED) hi = 0x9F; }
    else if (c0 < 0xF5) { need = 3; r = c0 & 0x07; if (c0 == 0xF0) lo = 0x90; else if (c0 == 0xF4) hi = 0x8F; }
    else goto bad;
    if (n < need + 1) {
        // an incomplete sequence is a single invalid byte
        if (n >= 2 && (s[1] < lo || s[1] > hi)) goto bad;
        goto bad;
    }
    if (s[1] < lo || s[1] > hi) goto bad;
    r = (r << 6) | (s[1] & 0x3F);
    for (int k = 2; k <= need; k++) {
        if (s[k] < 0x80 || s[k] > 0xBF) goto bad;
        r = (r << 6) | (s[k] & 0x3F);
    }
    *width = need + 1;
    return (int32_t)r;
bad:
    *width = 1;
    return VRE_RUNE_ERROR;
}

static int32_t vre_decode_last(const unsigned char* s, int64_t end, int* width) {
    if (end <= 0) { *width = 0; return VRE_RUNE_ERROR; }
    int64_t start = end - 1;
    if (s[start] < 0x80) { *width = 1; return s[start]; }
    int64_t lim = end - 4;
    if (lim < 0) lim = 0;
    for (start--; start >= lim; start--) {
        if ((s[start] & 0xC0) != 0x80) break;
    }
    if (start < 0) start = 0;
    int w = 0;
    int32_t r = vre_decode(s + start, end - start, &w);
    if (start + w != end) { *width = 1; return VRE_RUNE_ERROR; }
    *width = w;
    return r;
}

static int vre_encode(int32_t r, char* out) {
    if (r < 0 || r > VRE_MAX_RUNE || (r >= 0xD800 && r <= 0xDFFF)) r = VRE_RUNE_ERROR;
    if (r < 0x80) { out[0] = (char)r; return 1; }
    if (r < 0x800) { out[0] = (char)(0xC0 | (r >> 6)); out[1] = (char)(0x80 | (r & 0x3F)); return 2; }
    if (r < 0x10000) { out[0] = (char)(0xE0 | (r >> 12)); out[1] = (char)(0x80 | ((r >> 6) & 0x3F)); out[2] = (char)(0x80 | (r & 0x3F)); return 3; }
    out[0] = (char)(0xF0 | (r >> 18)); out[1] = (char)(0x80 | ((r >> 12) & 0x3F)); out[2] = (char)(0x80 | ((r >> 6) & 0x3F)); out[3] = (char)(0x80 | (r & 0x3F));
    return 4;
}

typedef struct { uint32_t lo, hi, stride; } VReRange;
typedef struct { int32_t off, n; } VReTab;
typedef struct { const char* name; int16_t tab; int16_t fold; int8_t sign; } VReName;

//@@VRE_TABLES@@

static int32_t vre_simple_fold(int32_t r) {
    if (r < 0 || r > VRE_MAX_RUNE) return r;
    int lo = 0, hi = (int)(sizeof(vre_folds) / sizeof(vre_folds[0]));
    while (lo < hi) {
        int m = (lo + hi) >> 1;
        if (vre_folds[m][0] == r) return vre_folds[m][1];
        if (vre_folds[m][0] < r) lo = m + 1; else hi = m;
    }
    return r;
}

static bool vre_in_tab(int tab, int32_t r) {
    const VReRange* rs = vre_ranges + vre_tabs[tab].off;
    int lo = 0, hi = vre_tabs[tab].n;
    while (lo < hi) {
        int m = (lo + hi) >> 1;
        if ((uint32_t)r < rs[m].lo) hi = m;
        else if ((uint32_t)r > rs[m].hi) lo = m + 1;
        else return rs[m].stride == 1 || ((uint32_t)r - rs[m].lo) % rs[m].stride == 0;
    }
    return false;
}

static inline bool vre_is_word(int32_t r) {
    return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_';
}

// ---- Parse tree ----
enum {
    VRE_NoMatch = 1, VRE_EmptyMatch, VRE_Literal, VRE_CharClass, VRE_AnyCharNotNL, VRE_AnyChar,
    VRE_BeginLine, VRE_EndLine, VRE_BeginText, VRE_EndText, VRE_WordBoundary, VRE_NoWordBoundary,
    VRE_Capture, VRE_Star, VRE_Plus, VRE_Quest, VRE_Repeat, VRE_Concat, VRE_Alternate,
    VRE_opPseudo = 128, VRE_opLeftParen = 128, VRE_opVerticalBar = 129
};
enum {
    VRE_FoldCase = 1, VRE_Literal_F = 2, VRE_ClassNL = 4, VRE_DotNL = 8, VRE_OneLine = 16,
    VRE_NonGreedy = 32, VRE_PerlX = 64, VRE_UnicodeGroups = 128, VRE_WasDollar = 256, VRE_Simple = 512
};
#define VRE_PERL (VRE_ClassNL | VRE_OneLine | VRE_PerlX | VRE_UnicodeGroups)

typedef struct { int32_t* p; int64_t n, cap; } VReRunes;

typedef struct VReNode {
    int op;
    int flags;
    struct VReNode** sub;
    int nsub, capsub;
    VReRunes rune;
    int min, max, cap;
    const char* name;
    int64_t namelen;
    int64_t size;
    int height;
    bool has_size, has_height;
} VReNode;

enum {
    VRE_E_OK = 0, VRE_E_InternalError, VRE_E_InvalidCharClass, VRE_E_InvalidCharRange, VRE_E_InvalidEscape,
    VRE_E_InvalidNamedCapture, VRE_E_InvalidPerlOp, VRE_E_InvalidRepeatOp, VRE_E_InvalidRepeatSize,
    VRE_E_InvalidUTF8, VRE_E_MissingBracket, VRE_E_MissingParen, VRE_E_MissingRepeatArgument,
    VRE_E_TrailingBackslash, VRE_E_UnexpectedParen, VRE_E_NestingDepth, VRE_E_Large
};
static const char* const vre_err_names[] = {
    "", "regexp/syntax: internal error", "invalid character class", "invalid character class range",
    "invalid escape sequence", "invalid named capture", "invalid or unsupported Perl syntax",
    "invalid nested repetition operator", "invalid repeat count", "invalid UTF-8", "missing closing ]",
    "missing closing )", "missing argument to repetition operator", "trailing backslash at end of expression",
    "unexpected )", "expression nests too deeply", "expression too large"
};

#define VRE_MAX_HEIGHT 1000
#define VRE_MAX_SIZE ((int64_t)((128 << 20) / 40))
#define VRE_MAX_RUNES ((int64_t)((128 << 20) / 4))


typedef struct {
    int flags;
    VReNode** stack;
    int64_t nstack, capstack;
    int num_cap;
    const char* whole;
    int64_t whole_len;
    VReRunes tmp;
    int64_t num_regexp;
    int64_t num_runes;
    int64_t repeats;
    bool track_size, track_height;
    VReNode** all;
    int64_t nall, capall;
    jmp_buf jb;
    int err;
    const char* err_expr;
    int64_t err_len;
} VReParser;

static void* vre_xrealloc(void* p, size_t n) {
    void* q = realloc(p, n ? n : 1);
    if (!q) vrt_die("out of memory");
    return q;
}

__attribute__((noreturn))
static void vre_fail(VReParser* p, int code, const char* expr, int64_t len) {
    p->err = code;
    p->err_expr = expr;
    p->err_len = len;
    longjmp(p->jb, 1);
}

static void vre_runes_push2(VReRunes* r, int32_t a, int32_t b) {
    if (r->n + 2 > r->cap) {
        r->cap = r->cap ? r->cap * 2 : 8;
        if (r->cap < r->n + 2) r->cap = r->n + 2;
        r->p = (int32_t*)vre_xrealloc(r->p, (size_t)r->cap * sizeof(int32_t));
    }
    r->p[r->n++] = a;
    r->p[r->n++] = b;
}
static void vre_runes_push1(VReRunes* r, int32_t a) {
    if (r->n + 1 > r->cap) {
        r->cap = r->cap ? r->cap * 2 : 8;
        r->p = (int32_t*)vre_xrealloc(r->p, (size_t)r->cap * sizeof(int32_t));
    }
    r->p[r->n++] = a;
}

static VReNode* vre_new(VReParser* p, int op) {
    VReNode* re = (VReNode*)calloc(1, sizeof(VReNode));
    if (!re) vrt_die("out of memory");
    re->op = op;
    if (p->nall == p->capall) {
        p->capall = p->capall ? p->capall * 2 : 64;
        p->all = (VReNode**)vre_xrealloc(p->all, (size_t)p->capall * sizeof(VReNode*));
    }
    p->all[p->nall++] = re;
    p->num_regexp++;
    return re;
}

static void vre_sub_push(VReNode* re, VReNode* s) {
    if (re->nsub == re->capsub) {
        re->capsub = re->capsub ? re->capsub * 2 : 2;
        re->sub = (VReNode**)vre_xrealloc(re->sub, (size_t)re->capsub * sizeof(VReNode*));
    }
    re->sub[re->nsub++] = s;
}

static void vre_parser_free(VReParser* p) {
    for (int64_t i = 0; i < p->nall; i++) {
        free(p->all[i]->sub);
        free(p->all[i]->rune.p);
        free(p->all[i]);
    }
    free(p->all);
    free(p->stack);
    free(p->tmp.p);
}

// ---- size / height limits (Go: checkLimits) ----
static int64_t vre_calc_size(VReParser* p, VReNode* re, bool force) {
    if (!force && re->has_size) return re->size;
    int64_t size = 0;
    switch (re->op) {
    case VRE_Literal: size = re->rune.n; break;
    case VRE_Capture: case VRE_Star: size = 2 + vre_calc_size(p, re->sub[0], false); break;
    case VRE_Plus: case VRE_Quest: size = 1 + vre_calc_size(p, re->sub[0], false); break;
    case VRE_Concat:
        for (int i = 0; i < re->nsub; i++) size += vre_calc_size(p, re->sub[i], false);
        break;
    case VRE_Alternate:
        for (int i = 0; i < re->nsub; i++) size += vre_calc_size(p, re->sub[i], false);
        if (re->nsub > 1) size += re->nsub - 1;
        break;
    case VRE_Repeat: {
        int64_t sub = vre_calc_size(p, re->sub[0], false);
        if (re->max == -1) {
            if (re->min == 0) size = 2 + sub; else size = 1 + (int64_t)re->min * sub;
            break;
        }
        size = (int64_t)re->max * sub + (int64_t)(re->max - re->min);
        break;
    }
    default: break;
    }
    if (size < 1) size = 1;
    re->size = size;
    re->has_size = true;
    return size;
}

static void vre_check_size(VReParser* p, VReNode* re) {
    if (!p->track_size) {
        if (p->repeats == 0) p->repeats = 1;
        if (re->op == VRE_Repeat) {
            int64_t n = re->max;
            if (n == -1) n = re->min;
            if (n <= 0) n = 1;
            if (n > VRE_MAX_SIZE / p->repeats) p->repeats = VRE_MAX_SIZE;
            else p->repeats *= n;
        }
        if (p->num_regexp < VRE_MAX_SIZE / p->repeats) return;
        p->track_size = true;
        for (int64_t i = 0; i < p->nstack; i++) vre_check_size(p, p->stack[i]);
    }
    if (vre_calc_size(p, re, true) > VRE_MAX_SIZE) vre_fail(p, VRE_E_Large, p->whole, p->whole_len);
}

static int vre_calc_height(VReParser* p, VReNode* re, bool force) {
    if (!force && re->has_height) return re->height;
    int h = 1;
    for (int i = 0; i < re->nsub; i++) {
        int hs = vre_calc_height(p, re->sub[i], false);
        if (h < 1 + hs) h = 1 + hs;
    }
    re->height = h;
    re->has_height = true;
    return h;
}

static void vre_check_height(VReParser* p, VReNode* re) {
    if (p->num_regexp < VRE_MAX_HEIGHT) return;
    if (!p->track_height) {
        p->track_height = true;
        for (int64_t i = 0; i < p->nstack; i++) vre_check_height(p, p->stack[i]);
    }
    if (vre_calc_height(p, re, true) > VRE_MAX_HEIGHT) vre_fail(p, VRE_E_NestingDepth, p->whole, p->whole_len);
}

static void vre_check_limits(VReParser* p, VReNode* re) {
    if (p->num_runes > VRE_MAX_RUNES) vre_fail(p, VRE_E_Large, p->whole, p->whole_len);
    vre_check_size(p, re);
    vre_check_height(p, re);
}

static void vre_stack_push(VReParser* p, VReNode* re) {
    if (p->nstack == p->capstack) {
        p->capstack = p->capstack ? p->capstack * 2 : 16;
        p->stack = (VReNode**)vre_xrealloc(p->stack, (size_t)p->capstack * sizeof(VReNode*));
    }
    p->stack[p->nstack++] = re;
}

// ---- char class helpers ----
static void vre_append_range(VReRunes* r, int32_t lo, int32_t hi) {
    int64_t n = r->n;
    for (int i = 2; i <= 4; i += 2) {
        if (n >= i) {
            int32_t rlo = r->p[n - i], rhi = r->p[n - i + 1];
            if (lo <= rhi + 1 && rlo <= hi + 1) {
                if (lo < rlo) r->p[n - i] = lo;
                if (hi > rhi) r->p[n - i + 1] = hi;
                return;
            }
        }
    }
    vre_runes_push2(r, lo, hi);
}

static void vre_append_folded_range(VReRunes* r, int32_t lo, int32_t hi) {
    if (lo <= VRE_MIN_FOLD && hi >= VRE_MAX_FOLD) { vre_append_range(r, lo, hi); return; }
    if (hi < VRE_MIN_FOLD || lo > VRE_MAX_FOLD) { vre_append_range(r, lo, hi); return; }
    if (lo < VRE_MIN_FOLD) { vre_append_range(r, lo, VRE_MIN_FOLD - 1); lo = VRE_MIN_FOLD; }
    if (hi > VRE_MAX_FOLD) { vre_append_range(r, VRE_MAX_FOLD + 1, hi); hi = VRE_MAX_FOLD; }
    for (int32_t c = lo; c <= hi; c++) {
        vre_append_range(r, c, c);
        for (int32_t f = vre_simple_fold(c); f != c; f = vre_simple_fold(f)) vre_append_range(r, f, f);
    }
}

static void vre_append_class(VReRunes* r, const int32_t* x, int64_t n) {
    for (int64_t i = 0; i + 1 < n; i += 2) vre_append_range(r, x[i], x[i + 1]);
}
static void vre_append_folded_class(VReRunes* r, const int32_t* x, int64_t n) {
    for (int64_t i = 0; i + 1 < n; i += 2) vre_append_folded_range(r, x[i], x[i + 1]);
}
static void vre_append_negated_class(VReRunes* r, const int32_t* x, int64_t n) {
    int32_t next_lo = 0;
    for (int64_t i = 0; i + 1 < n; i += 2) {
        int32_t lo = x[i], hi = x[i + 1];
        if (next_lo <= lo - 1) vre_append_range(r, next_lo, lo - 1);
        next_lo = hi + 1;
    }
    if (next_lo <= VRE_MAX_RUNE) vre_append_range(r, next_lo, VRE_MAX_RUNE);
}
static void vre_append_table(VReRunes* r, int tab) {
    const VReRange* rs = vre_ranges + vre_tabs[tab].off;
    for (int i = 0; i < vre_tabs[tab].n; i++) {
        int32_t lo = (int32_t)rs[i].lo, hi = (int32_t)rs[i].hi, st = (int32_t)rs[i].stride;
        if (st == 1) { vre_append_range(r, lo, hi); continue; }
        for (int32_t c = lo; c <= hi; c += st) vre_append_range(r, c, c);
    }
}
static void vre_append_negated_table(VReRunes* r, int tab) {
    const VReRange* rs = vre_ranges + vre_tabs[tab].off;
    int32_t next_lo = 0;
    for (int i = 0; i < vre_tabs[tab].n; i++) {
        int32_t lo = (int32_t)rs[i].lo, hi = (int32_t)rs[i].hi, st = (int32_t)rs[i].stride;
        if (st == 1) {
            if (next_lo <= lo - 1) vre_append_range(r, next_lo, lo - 1);
            next_lo = hi + 1;
            continue;
        }
        for (int32_t c = lo; c <= hi; c += st) {
            if (next_lo <= c - 1) vre_append_range(r, next_lo, c - 1);
            next_lo = c + 1;
        }
    }
    if (next_lo <= VRE_MAX_RUNE) vre_append_range(r, next_lo, VRE_MAX_RUNE);
}

static int vre_range_cmp(const void* a, const void* b) {
    const int32_t* x = (const int32_t*)a;
    const int32_t* y = (const int32_t*)b;
    if (x[0] != y[0]) return x[0] < y[0] ? -1 : 1;
    if (x[1] != y[1]) return x[1] > y[1] ? -1 : 1;
    return 0;
}

static void vre_clean_class(VReRunes* r) {
    if (r->n >= 4) qsort(r->p, (size_t)(r->n / 2), 2 * sizeof(int32_t), vre_range_cmp);
    if (r->n < 2) return;
    int64_t w = 2;
    for (int64_t i = 2; i < r->n; i += 2) {
        int32_t lo = r->p[i], hi = r->p[i + 1];
        if (lo <= r->p[w - 1] + 1) {
            if (hi > r->p[w - 1]) r->p[w - 1] = hi;
            continue;
        }
        r->p[w] = lo;
        r->p[w + 1] = hi;
        w += 2;
    }
    r->n = w;
}

static void vre_negate_class(VReRunes* r) {
    int32_t next_lo = 0;
    int64_t w = 0;
    for (int64_t i = 0; i < r->n; i += 2) {
        int32_t lo = r->p[i], hi = r->p[i + 1];
        if (next_lo <= lo - 1) { r->p[w] = next_lo; r->p[w + 1] = lo - 1; w += 2; }
        next_lo = hi + 1;
    }
    r->n = w;
    if (next_lo <= VRE_MAX_RUNE) vre_runes_push2(r, next_lo, VRE_MAX_RUNE);
}

static void vre_append_literal(VReRunes* r, int32_t x, int flags) {
    if (flags & VRE_FoldCase) vre_append_folded_range(r, x, x);
    else vre_append_range(r, x, x);
}

static bool vre_is_char_class(VReNode* re) {
    return (re->op == VRE_Literal && re->rune.n == 1) || re->op == VRE_CharClass ||
        re->op == VRE_AnyCharNotNL || re->op == VRE_AnyChar;
}

static bool vre_match_rune_node(VReNode* re, int32_t r) {
    switch (re->op) {
    case VRE_Literal: return re->rune.n == 1 && re->rune.p[0] == r;
    case VRE_CharClass:
        for (int64_t i = 0; i + 1 < re->rune.n; i += 2) if (re->rune.p[i] <= r && r <= re->rune.p[i + 1]) return true;
        return false;
    case VRE_AnyCharNotNL: return r != '\n';
    case VRE_AnyChar: return true;
    }
    return false;
}

static void vre_set_runes(VReNode* re, const int32_t* x, int64_t n) {
    re->rune.n = 0;
    for (int64_t i = 0; i < n; i++) vre_runes_push1(&re->rune, x[i]);
}

static bool vre_equal(VReNode* x, VReNode* y) {
    if (x == NULL || y == NULL) return x == y;
    if (x->op != y->op) return false;
    switch (x->op) {
    case VRE_EndText:
        if ((x->flags & VRE_WasDollar) != (y->flags & VRE_WasDollar)) return false;
        break;
    case VRE_Literal: case VRE_CharClass:
        if ((x->flags & VRE_FoldCase) != (y->flags & VRE_FoldCase) || x->rune.n != y->rune.n) return false;
        for (int64_t i = 0; i < x->rune.n; i++) if (x->rune.p[i] != y->rune.p[i]) return false;
        return true;
    case VRE_Alternate: case VRE_Concat:
        if (x->nsub != y->nsub) return false;
        for (int i = 0; i < x->nsub; i++) if (!vre_equal(x->sub[i], y->sub[i])) return false;
        return true;
    case VRE_Star: case VRE_Plus: case VRE_Quest:
        if ((x->flags & VRE_NonGreedy) != (y->flags & VRE_NonGreedy) || !vre_equal(x->sub[0], y->sub[0])) return false;
        break;
    case VRE_Repeat:
        if ((x->flags & VRE_NonGreedy) != (y->flags & VRE_NonGreedy) || x->min != y->min || x->max != y->max || !vre_equal(x->sub[0], y->sub[0])) return false;
        break;
    case VRE_Capture:
        if (x->cap != y->cap || x->namelen != y->namelen || (x->namelen > 0 && memcmp(x->name, y->name, (size_t)x->namelen) != 0) || !vre_equal(x->sub[0], y->sub[0])) return false;
        break;
    }
    return true;
}

static void vre_merge_char_class(VReNode* dst, VReNode* src) {
    switch (dst->op) {
    case VRE_AnyChar: break;
    case VRE_AnyCharNotNL:
        if (vre_match_rune_node(src, '\n')) dst->op = VRE_AnyChar;
        break;
    case VRE_CharClass:
        if (src->op == VRE_Literal) vre_append_literal(&dst->rune, src->rune.p[0], src->flags);
        else vre_append_class(&dst->rune, src->rune.p, src->rune.n);
        break;
    case VRE_Literal: {
        if (src->rune.p[0] == dst->rune.p[0] && src->flags == dst->flags) break;
        dst->op = VRE_CharClass;
        int32_t d0 = dst->rune.p[0];
        int dflags = dst->flags;
        dst->rune.n = 0;
        vre_append_literal(&dst->rune, d0, dflags);
        vre_append_literal(&dst->rune, src->rune.p[0], src->flags);
        break;
    }
    }
}

static void vre_clean_alt(VReNode* re) {
    if (re->op == VRE_CharClass) {
        vre_clean_class(&re->rune);
        if (re->rune.n == 2 && re->rune.p[0] == 0 && re->rune.p[1] == VRE_MAX_RUNE) {
            re->rune.n = 0;
            re->op = VRE_AnyChar;
            return;
        }
        if (re->rune.n == 4 && re->rune.p[0] == 0 && re->rune.p[1] == '\n' - 1 && re->rune.p[2] == '\n' + 1 && re->rune.p[3] == VRE_MAX_RUNE) {
            re->rune.n = 0;
            re->op = VRE_AnyCharNotNL;
            return;
        }
    }
}

// maybeConcat: incremental concatenation of literal runes into string nodes.
static bool vre_maybe_concat(VReParser* p, int32_t r, int flags) {
    int64_t n = p->nstack;
    if (n < 2) return false;
    VReNode* re1 = p->stack[n - 1];
    VReNode* re2 = p->stack[n - 2];
    if (re1->op != VRE_Literal || re2->op != VRE_Literal || (re1->flags & VRE_FoldCase) != (re2->flags & VRE_FoldCase)) return false;
    for (int64_t i = 0; i < re1->rune.n; i++) vre_runes_push1(&re2->rune, re1->rune.p[i]);
    if (r >= 0) {
        re1->rune.n = 0;
        vre_runes_push1(&re1->rune, r);
        re1->flags = flags;
        return true;
    }
    p->nstack--;
    return false;
}

static VReNode* vre_push(VReParser* p, VReNode* re) {
    p->num_runes += re->rune.n;
    if (re->op == VRE_CharClass && re->rune.n == 2 && re->rune.p[0] == re->rune.p[1]) {
        if (vre_maybe_concat(p, re->rune.p[0], p->flags & ~VRE_FoldCase)) return NULL;
        re->op = VRE_Literal;
        re->rune.n = 1;
        re->flags = p->flags & ~VRE_FoldCase;
    } else if ((re->op == VRE_CharClass && re->rune.n == 4 &&
                re->rune.p[0] == re->rune.p[1] && re->rune.p[2] == re->rune.p[3] &&
                vre_simple_fold(re->rune.p[0]) == re->rune.p[2] &&
                vre_simple_fold(re->rune.p[2]) == re->rune.p[0]) ||
               (re->op == VRE_CharClass && re->rune.n == 2 &&
                re->rune.p[0] + 1 == re->rune.p[1] &&
                vre_simple_fold(re->rune.p[0]) == re->rune.p[1] &&
                vre_simple_fold(re->rune.p[1]) == re->rune.p[0])) {
        if (vre_maybe_concat(p, re->rune.p[0], p->flags | VRE_FoldCase)) return NULL;
        re->op = VRE_Literal;
        re->rune.n = 1;
        re->flags = p->flags | VRE_FoldCase;
    } else {
        vre_maybe_concat(p, -1, 0);
    }
    vre_stack_push(p, re);
    vre_check_limits(p, re);
    return re;
}

static int32_t vre_min_fold_rune(int32_t r) {
    if (r < VRE_MIN_FOLD || r > VRE_MAX_FOLD) return r;
    int32_t m = r, r0 = r;
    for (r = vre_simple_fold(r); r != r0; r = vre_simple_fold(r)) if (r < m) m = r;
    return m;
}

static void vre_literal(VReParser* p, int32_t r) {
    VReNode* re = vre_new(p, VRE_Literal);
    re->flags = p->flags;
    if (p->flags & VRE_FoldCase) r = vre_min_fold_rune(r);
    vre_runes_push1(&re->rune, r);
    vre_push(p, re);
}

static VReNode* vre_op(VReParser* p, int op) {
    VReNode* re = vre_new(p, op);
    re->flags = p->flags;
    return vre_push(p, re);
}

static bool vre_repeat_is_valid(VReNode* re, int n) {
    if (re->op == VRE_Repeat) {
        int m = re->max;
        if (m == 0) return true;
        if (m < 0) m = re->min;
        if (m > n) return false;
        if (m > 0) n /= m;
    }
    for (int i = 0; i < re->nsub; i++) if (!vre_repeat_is_valid(re->sub[i], n)) return false;
    return true;
}

// repeat: before = start of the operator text, after = text following it.
static const char* vre_repeat(VReParser* p, int op, int min, int max, const char* before, const char* after, const char* end, const char* last_repeat) {
    int flags = p->flags;
    if (p->flags & VRE_PerlX) {
        if (after < end && *after == '?') {
            after++;
            flags ^= VRE_NonGreedy;
        }
        if (last_repeat != NULL) {
            vre_fail(p, VRE_E_InvalidRepeatOp, last_repeat, after - last_repeat);
        }
    }
    int64_t n = p->nstack;
    if (n == 0) vre_fail(p, VRE_E_MissingRepeatArgument, before, after - before);
    VReNode* sub = p->stack[n - 1];
    if (sub->op >= VRE_opPseudo) vre_fail(p, VRE_E_MissingRepeatArgument, before, after - before);
    VReNode* re = vre_new(p, op);
    re->min = min;
    re->max = max;
    re->flags = flags;
    vre_sub_push(re, sub);
    p->stack[n - 1] = re;
    vre_check_limits(p, re);
    if (op == VRE_Repeat && (min >= 2 || max >= 2) && !vre_repeat_is_valid(re, 1000)) {
        vre_fail(p, VRE_E_InvalidRepeatSize, before, after - before);
    }
    return after;
}

static VReNode* vre_collapse(VReParser* p, VReNode** subs, int64_t nsubs, int op);

// ---- alternation factoring (Go: parser.factor) ----
static const int32_t* vre_leading_string(VReNode* re, int64_t* n, int* flags) {
    if (re->op == VRE_Concat && re->nsub > 0) re = re->sub[0];
    if (re->op != VRE_Literal) { *n = 0; *flags = 0; return NULL; }
    *n = re->rune.n;
    *flags = re->flags & VRE_FoldCase;
    return re->rune.p;
}

static VReNode* vre_remove_leading_string(VReParser* p, VReNode* re, int64_t n) {
    if (re->op == VRE_Concat && re->nsub > 0) {
        VReNode* sub = vre_remove_leading_string(p, re->sub[0], n);
        re->sub[0] = sub;
        if (sub->op == VRE_EmptyMatch) {
            switch (re->nsub) {
            case 0: case 1:
                re->op = VRE_EmptyMatch;
                re->nsub = 0;
                break;
            case 2:
                re = re->sub[1];
                break;
            default:
                memmove(re->sub, re->sub + 1, (size_t)(re->nsub - 1) * sizeof(VReNode*));
                re->nsub--;
            }
        }
        return re;
    }
    if (re->op == VRE_Literal) {
        memmove(re->rune.p, re->rune.p + n, (size_t)(re->rune.n - n) * sizeof(int32_t));
        re->rune.n -= n;
        if (re->rune.n == 0) re->op = VRE_EmptyMatch;
    }
    return re;
}

static VReNode* vre_leading_regexp(VReNode* re) {
    if (re->op == VRE_EmptyMatch) return NULL;
    if (re->op == VRE_Concat && re->nsub > 0) {
        VReNode* sub = re->sub[0];
        if (sub->op == VRE_EmptyMatch) return NULL;
        return sub;
    }
    return re;
}

static VReNode* vre_remove_leading_regexp(VReParser* p, VReNode* re) {
    if (re->op == VRE_Concat && re->nsub > 0) {
        memmove(re->sub, re->sub + 1, (size_t)(re->nsub - 1) * sizeof(VReNode*));
        re->nsub--;
        switch (re->nsub) {
        case 0: re->op = VRE_EmptyMatch; break;
        case 1: re = re->sub[0]; break;
        }
        return re;
    }
    return vre_new(p, VRE_EmptyMatch);
}

static int64_t vre_factor(VReParser* p, VReNode** sub, int64_t nsub) {
    if (nsub < 2) return nsub;
    // Round 1: common literal prefixes.
    const int32_t* str = NULL;
    int64_t strn = 0;
    int strflags = 0;
    int64_t start = 0, nout = 0;
    for (int64_t i = 0; i <= nsub; i++) {
        const int32_t* istr = NULL;
        int64_t istrn = 0;
        int iflags = 0;
        if (i < nsub) {
            istr = vre_leading_string(sub[i], &istrn, &iflags);
            if (iflags == strflags) {
                int64_t same = 0;
                while (same < strn && same < istrn && str[same] == istr[same]) same++;
                if (same > 0) { strn = same; continue; }
            }
        }
        if (i == start) {
        } else if (i == start + 1) {
            sub[nout++] = sub[start];
        } else {
            VReNode* prefix = vre_new(p, VRE_Literal);
            prefix->flags = strflags;
            vre_set_runes(prefix, str, strn);
            for (int64_t j = start; j < i; j++) {
                sub[j] = vre_remove_leading_string(p, sub[j], strn);
                vre_check_limits(p, sub[j]);
            }
            VReNode* suffix = vre_collapse(p, sub + start, i - start, VRE_Alternate);
            VReNode* re = vre_new(p, VRE_Concat);
            vre_sub_push(re, prefix);
            vre_sub_push(re, suffix);
            sub[nout++] = re;
        }
        start = i;
        str = istr;
        strn = istrn;
        strflags = iflags;
    }
    nsub = nout;

    // Round 2: common simple prefixes (char classes).
    start = 0;
    nout = 0;
    VReNode* first = NULL;
    for (int64_t i = 0; i <= nsub; i++) {
        VReNode* ifirst = NULL;
        if (i < nsub) {
            ifirst = vre_leading_regexp(sub[i]);
            if (first != NULL && vre_equal(first, ifirst) &&
                (vre_is_char_class(first) || (first->op == VRE_Repeat && first->min == first->max && vre_is_char_class(first->sub[0])))) {
                continue;
            }
        }
        if (i == start) {
        } else if (i == start + 1) {
            sub[nout++] = sub[start];
        } else {
            VReNode* prefix = first;
            for (int64_t j = start; j < i; j++) {
                sub[j] = vre_remove_leading_regexp(p, sub[j]);
                vre_check_limits(p, sub[j]);
            }
            VReNode* suffix = vre_collapse(p, sub + start, i - start, VRE_Alternate);
            VReNode* re = vre_new(p, VRE_Concat);
            vre_sub_push(re, prefix);
            vre_sub_push(re, suffix);
            sub[nout++] = re;
        }
        start = i;
        first = ifirst;
    }
    nsub = nout;

    // Round 3: runs of single literals / classes become one class.
    start = 0;
    nout = 0;
    for (int64_t i = 0; i <= nsub; i++) {
        if (i < nsub && vre_is_char_class(sub[i])) continue;
        if (i == start) {
        } else if (i == start + 1) {
            sub[nout++] = sub[start];
        } else {
            int64_t mx = start;
            for (int64_t j = start + 1; j < i; j++) {
                if (sub[mx]->op < sub[j]->op || (sub[mx]->op == sub[j]->op && sub[mx]->rune.n < sub[j]->rune.n)) mx = j;
            }
            VReNode* t = sub[start]; sub[start] = sub[mx]; sub[mx] = t;
            for (int64_t j = start + 1; j < i; j++) vre_merge_char_class(sub[start], sub[j]);
            vre_clean_alt(sub[start]);
            sub[nout++] = sub[start];
        }
        if (i < nsub) sub[nout++] = sub[i];
        start = i + 1;
    }
    nsub = nout;

    // Round 4: collapse runs of empty matches.
    nout = 0;
    for (int64_t i = 0; i < nsub; i++) {
        if (i + 1 < nsub && sub[i]->op == VRE_EmptyMatch && sub[i + 1]->op == VRE_EmptyMatch) continue;
        sub[nout++] = sub[i];
    }
    return nout;
}

static VReNode* vre_collapse(VReParser* p, VReNode** subs, int64_t nsubs, int op) {
    if (nsubs == 1) return subs[0];
    VReNode* re = vre_new(p, op);
    for (int64_t i = 0; i < nsubs; i++) {
        VReNode* s = subs[i];
        if (s->op == op) {
            for (int j = 0; j < s->nsub; j++) vre_sub_push(re, s->sub[j]);
        } else {
            vre_sub_push(re, s);
        }
    }
    if (op == VRE_Alternate) {
        re->nsub = (int)vre_factor(p, re->sub, re->nsub);
        if (re->nsub == 1) re = re->sub[0];
    }
    return re;
}

static VReNode* vre_concat(VReParser* p) {
    vre_maybe_concat(p, -1, 0);
    int64_t i = p->nstack;
    while (i > 0 && p->stack[i - 1]->op < VRE_opPseudo) i--;
    int64_t n = p->nstack - i;
    p->nstack = i;
    if (n == 0) return vre_push(p, vre_new(p, VRE_EmptyMatch));
    return vre_push(p, vre_collapse(p, p->stack + i, n, VRE_Concat));
}

static VReNode* vre_alternate(VReParser* p) {
    int64_t i = p->nstack;
    while (i > 0 && p->stack[i - 1]->op < VRE_opPseudo) i--;
    int64_t n = p->nstack - i;
    p->nstack = i;
    if (n > 0) vre_clean_alt(p->stack[i + n - 1]);
    if (n == 0) return vre_push(p, vre_new(p, VRE_NoMatch));
    // copy subs out: vre_push may grow the stack while collapse runs.
    VReNode** subs = (VReNode**)vre_xrealloc(NULL, (size_t)n * sizeof(VReNode*));
    memcpy(subs, p->stack + i, (size_t)n * sizeof(VReNode*));
    VReNode* c = vre_collapse(p, subs, n, VRE_Alternate);
    free(subs);
    return vre_push(p, c);
}

static bool vre_swap_vertical_bar(VReParser* p) {
    int64_t n = p->nstack;
    if (n >= 3 && p->stack[n - 2]->op == VRE_opVerticalBar && vre_is_char_class(p->stack[n - 1]) && vre_is_char_class(p->stack[n - 3])) {
        VReNode* re1 = p->stack[n - 1];
        VReNode* re3 = p->stack[n - 3];
        if (re1->op > re3->op) {
            VReNode* t = re1; re1 = re3; re3 = t;
            p->stack[n - 3] = re3;
        }
        vre_merge_char_class(re3, re1);
        p->nstack = n - 1;
        return true;
    }
    if (n >= 2) {
        VReNode* re1 = p->stack[n - 1];
        VReNode* re2 = p->stack[n - 2];
        if (re2->op == VRE_opVerticalBar) {
            if (n >= 3) vre_clean_alt(p->stack[n - 3]);
            p->stack[n - 2] = re1;
            p->stack[n - 1] = re2;
            return true;
        }
    }
    return false;
}

static void vre_parse_vertical_bar(VReParser* p) {
    vre_concat(p);
    if (!vre_swap_vertical_bar(p)) vre_op(p, VRE_opVerticalBar);
}

static void vre_parse_right_paren(VReParser* p) {
    vre_concat(p);
    if (vre_swap_vertical_bar(p)) p->nstack--;
    vre_alternate(p);
    int64_t n = p->nstack;
    if (n < 2) vre_fail(p, VRE_E_UnexpectedParen, p->whole, p->whole_len);
    VReNode* re1 = p->stack[n - 1];
    VReNode* re2 = p->stack[n - 2];
    p->nstack = n - 2;
    if (re2->op != VRE_opLeftParen) vre_fail(p, VRE_E_UnexpectedParen, p->whole, p->whole_len);
    p->flags = re2->flags;
    if (re2->cap == 0) {
        vre_push(p, re1);
    } else {
        re2->op = VRE_Capture;
        re2->nsub = 0;
        vre_sub_push(re2, re1);
        vre_push(p, re2);
    }
}

static void vre_check_utf8(VReParser* p, const char* s, const char* end) {
    const char* t = s;
    while (t < end) {
        int w = 0;
        int32_t r = vre_decode((const unsigned char*)t, end - t, &w);
        if (r == VRE_RUNE_ERROR && w == 1) vre_fail(p, VRE_E_InvalidUTF8, t, end - t);
        t += w;
    }
}

static const char* vre_next_rune(VReParser* p, const char* t, const char* end, int32_t* c) {
    int w = 0;
    int32_t r = vre_decode((const unsigned char*)t, end - t, &w);
    if (r == VRE_RUNE_ERROR && w == 1) vre_fail(p, VRE_E_InvalidUTF8, t, end - t);
    *c = r;
    return t + w;
}

static bool vre_isalnum(int32_t c) {
    return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z');
}
static int32_t vre_unhex(int32_t c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

// parseInt: returns false if s does not start with a (non-leading-zero) number.
static bool vre_parse_int(const char** sp, const char* end, int* n) {
    const char* s = *sp;
    if (s >= end || *s < '0' || *s > '9') return false;
    if (end - s >= 2 && s[0] == '0' && s[1] >= '0' && s[1] <= '9') return false;
    const char* t = s;
    while (s < end && *s >= '0' && *s <= '9') s++;
    int v = 0;
    for (const char* q = t; q < s; q++) {
        if (v >= 100000000) { v = -1; break; }
        v = v * 10 + (*q - '0');
    }
    *n = v;
    *sp = s;
    return true;
}

static bool vre_parse_repeat(const char* s, const char* end, int* min, int* max, const char** rest) {
    if (s >= end || *s != '{') return false;
    s++;
    if (!vre_parse_int(&s, end, min)) return false;
    if (s >= end) return false;
    if (*s != ',') {
        *max = *min;
    } else {
        s++;
        if (s >= end) return false;
        if (*s == '}') {
            *max = -1;
        } else {
            if (!vre_parse_int(&s, end, max)) return false;
            if (*max < 0) *min = -1;
        }
    }
    if (s >= end || *s != '}') return false;
    *rest = s + 1;
    return true;
}

static const char* vre_parse_perl_flags(VReParser* p, const char* s, const char* end) {
    const char* t = s;
    bool starts_with_p = end - t > 4 && t[2] == 'P' && t[3] == '<';
    bool starts_with_name = end - t > 3 && t[2] == '<';
    if (starts_with_p || starts_with_name) {
        int64_t expr_start = starts_with_p ? 4 : 3;
        const char* gt = memchr(t, '>', (size_t)(end - t));
        if (gt == NULL) {
            vre_check_utf8(p, t, end);
            vre_fail(p, VRE_E_InvalidNamedCapture, s, end - s);
        }
        const char* name = t + expr_start;
        int64_t namelen = gt - name;
        vre_check_utf8(p, name, gt);
        bool ok = namelen > 0;
        for (const char* q = name; q < gt && ok; q++) {
            if (*q != '_' && !vre_isalnum((unsigned char)*q)) ok = false;
        }
        if (!ok) vre_fail(p, VRE_E_InvalidNamedCapture, t, gt + 1 - t);
        p->num_cap++;
        VReNode* re = vre_op(p, VRE_opLeftParen);
        re->cap = p->num_cap;
        re->name = name;
        re->namelen = namelen;
        return gt + 1;
    }
    int32_t c;
    t += 2;
    int flags = p->flags;
    int sign = +1;
    bool saw_flag = false;
    while (t < end) {
        t = vre_next_rune(p, t, end, &c);
        switch (c) {
        default: goto bad;
        case 'i': flags |= VRE_FoldCase; saw_flag = true; break;
        case 'm': flags &= ~VRE_OneLine; saw_flag = true; break;
        case 's': flags |= VRE_DotNL; saw_flag = true; break;
        case 'U': flags |= VRE_NonGreedy; saw_flag = true; break;
        case '-':
            if (sign < 0) goto bad;
            sign = -1;
            flags = ~flags;
            saw_flag = false;
            break;
        case ':': case ')':
            if (sign < 0) {
                if (!saw_flag) goto bad;
                flags = ~flags;
            }
            if (c == ':') vre_op(p, VRE_opLeftParen);
            p->flags = flags;
            return t;
        }
    }
bad:
    vre_fail(p, VRE_E_InvalidPerlOp, s, t - s);
    return NULL;
}

// parseEscape: s points at the backslash.
static const char* vre_parse_escape(VReParser* p, const char* s, const char* end, int32_t* out) {
    const char* t = s + 1;
    if (t >= end) vre_fail(p, VRE_E_TrailingBackslash, "", 0);
    int32_t c;
    t = vre_next_rune(p, t, end, &c);
    int32_t r;
    switch (c) {
    default:
        if (c < 0x80 && !vre_isalnum(c)) { *out = c; return t; }
        break;
    case '1': case '2': case '3': case '4': case '5': case '6': case '7':
        if (t >= end || *t < '0' || *t > '7') break;
        /* fallthrough */
    case '0':
        r = c - '0';
        for (int i = 1; i < 3; i++) {
            if (t >= end || *t < '0' || *t > '7') break;
            r = r * 8 + (*t - '0');
            t++;
        }
        *out = r;
        return t;
    case 'x': {
        if (t >= end) break;
        t = vre_next_rune(p, t, end, &c);
        if (c == '{') {
            int nhex = 0;
            r = 0;
            for (;;) {
                if (t >= end) goto bad;
                t = vre_next_rune(p, t, end, &c);
                if (c == '}') break;
                int32_t v = vre_unhex(c);
                if (v < 0) goto bad;
                r = r * 16 + v;
                if (r > VRE_MAX_RUNE) goto bad;
                nhex++;
            }
            if (nhex == 0) goto bad;
            *out = r;
            return t;
        }
        int32_t x = vre_unhex(c);
        t = vre_next_rune(p, t, end, &c);
        int32_t y = vre_unhex(c);
        if (x < 0 || y < 0) break;
        *out = x * 16 + y;
        return t;
    }
    case 'a': *out = '\a'; return t;
    case 'f': *out = '\f'; return t;
    case 'n': *out = '\n'; return t;
    case 'r': *out = '\r'; return t;
    case 't': *out = '\t'; return t;
    case 'v': *out = '\v'; return t;
    }
bad:
    vre_fail(p, VRE_E_InvalidEscape, s, t - s);
    return NULL;
}

static const char* vre_parse_class_char(VReParser* p, const char* s, const char* end, const char* whole_class, int32_t* out) {
    if (s >= end) vre_fail(p, VRE_E_MissingBracket, whole_class, end - whole_class);
    if (*s == '\\') return vre_parse_escape(p, s, end, out);
    return vre_next_rune(p, s, end, out);
}

typedef struct { const char* name; int sign; const int32_t* cls; int n; } VReGroup;
static const int32_t vre_code1[] = {0x30, 0x39};
static const int32_t vre_code2[] = {0x9, 0xa, 0xc, 0xd, 0x20, 0x20};
static const int32_t vre_code3[] = {0x30, 0x39, 0x41, 0x5a, 0x5f, 0x5f, 0x61, 0x7a};
static const int32_t vre_code4[] = {0x30, 0x39, 0x41, 0x5a, 0x61, 0x7a};
static const int32_t vre_code5[] = {0x41, 0x5a, 0x61, 0x7a};
static const int32_t vre_code6[] = {0x0, 0x7f};
static const int32_t vre_code7[] = {0x9, 0x9, 0x20, 0x20};
static const int32_t vre_code8[] = {0x0, 0x1f, 0x7f, 0x7f};
static const int32_t vre_code9[] = {0x30, 0x39};
static const int32_t vre_code10[] = {0x21, 0x7e};
static const int32_t vre_code11[] = {0x61, 0x7a};
static const int32_t vre_code12[] = {0x20, 0x7e};
static const int32_t vre_code13[] = {0x21, 0x2f, 0x3a, 0x40, 0x5b, 0x60, 0x7b, 0x7e};
static const int32_t vre_code14[] = {0x9, 0xd, 0x20, 0x20};
static const int32_t vre_code15[] = {0x41, 0x5a};
static const int32_t vre_code16[] = {0x30, 0x39, 0x41, 0x5a, 0x5f, 0x5f, 0x61, 0x7a};
static const int32_t vre_code17[] = {0x30, 0x39, 0x41, 0x46, 0x61, 0x66};
#define VRE_G(nm, sg, c) {nm, sg, c, (int)(sizeof(c) / sizeof(c[0]))}
static const VReGroup vre_perl_groups[] = {
    VRE_G("\\d", +1, vre_code1), VRE_G("\\D", -1, vre_code1),
    VRE_G("\\s", +1, vre_code2), VRE_G("\\S", -1, vre_code2),
    VRE_G("\\w", +1, vre_code3), VRE_G("\\W", -1, vre_code3),
};
static const VReGroup vre_posix_groups[] = {
    VRE_G("[:alnum:]", +1, vre_code4), VRE_G("[:^alnum:]", -1, vre_code4),
    VRE_G("[:alpha:]", +1, vre_code5), VRE_G("[:^alpha:]", -1, vre_code5),
    VRE_G("[:ascii:]", +1, vre_code6), VRE_G("[:^ascii:]", -1, vre_code6),
    VRE_G("[:blank:]", +1, vre_code7), VRE_G("[:^blank:]", -1, vre_code7),
    VRE_G("[:cntrl:]", +1, vre_code8), VRE_G("[:^cntrl:]", -1, vre_code8),
    VRE_G("[:digit:]", +1, vre_code9), VRE_G("[:^digit:]", -1, vre_code9),
    VRE_G("[:graph:]", +1, vre_code10), VRE_G("[:^graph:]", -1, vre_code10),
    VRE_G("[:lower:]", +1, vre_code11), VRE_G("[:^lower:]", -1, vre_code11),
    VRE_G("[:print:]", +1, vre_code12), VRE_G("[:^print:]", -1, vre_code12),
    VRE_G("[:punct:]", +1, vre_code13), VRE_G("[:^punct:]", -1, vre_code13),
    VRE_G("[:space:]", +1, vre_code14), VRE_G("[:^space:]", -1, vre_code14),
    VRE_G("[:upper:]", +1, vre_code15), VRE_G("[:^upper:]", -1, vre_code15),
    VRE_G("[:word:]", +1, vre_code16), VRE_G("[:^word:]", -1, vre_code16),
    VRE_G("[:xdigit:]", +1, vre_code17), VRE_G("[:^xdigit:]", -1, vre_code17),
};

static void vre_append_group(VReParser* p, VReRunes* r, const VReGroup* g) {
    if (!(p->flags & VRE_FoldCase)) {
        if (g->sign < 0) vre_append_negated_class(r, g->cls, g->n);
        else vre_append_class(r, g->cls, g->n);
    } else {
        p->tmp.n = 0;
        vre_append_folded_class(&p->tmp, g->cls, g->n);
        vre_clean_class(&p->tmp);
        if (g->sign < 0) vre_append_negated_class(r, p->tmp.p, p->tmp.n);
        else vre_append_class(r, p->tmp.p, p->tmp.n);
    }
}

// Returns the text after the escape, or NULL if s is not a Perl class escape.
static const char* vre_parse_perl_class_escape(VReParser* p, const char* s, const char* end, VReRunes* r) {
    if (!(p->flags & VRE_PerlX) || end - s < 2 || *s != '\\') return NULL;
    for (size_t i = 0; i < sizeof(vre_perl_groups) / sizeof(vre_perl_groups[0]); i++) {
        if (vre_perl_groups[i].name[1] == s[1]) {
            vre_append_group(p, r, &vre_perl_groups[i]);
            return s + 2;
        }
    }
    return NULL;
}

static const char* vre_parse_named_class(VReParser* p, const char* s, const char* end, VReRunes* r) {
    if (end - s < 2 || s[0] != '[' || s[1] != ':') return NULL;
    const char* q = NULL;
    for (const char* x = s + 2; x + 1 < end; x++) {
        if (x[0] == ':' && x[1] == ']') { q = x; break; }
    }
    if (q == NULL) return NULL;
    int64_t nlen = q + 2 - s;
    for (size_t i = 0; i < sizeof(vre_posix_groups) / sizeof(vre_posix_groups[0]); i++) {
        if ((int64_t)strlen(vre_posix_groups[i].name) == nlen && memcmp(vre_posix_groups[i].name, s, (size_t)nlen) == 0) {
            vre_append_group(p, r, &vre_posix_groups[i]);
            return q + 2;
        }
    }
    vre_fail(p, VRE_E_InvalidCharRange, s, nlen);
    return NULL;
}

// unicodeTable: canonicalize then look the name up in the generated index.
static const VReName* vre_unicode_table(const char* name, int64_t n) {
    char buf[128];
    if (n >= (int64_t)sizeof(buf)) return NULL;
    int64_t w = 0;
    bool first = true;
    for (int64_t i = 0; i < n; i++) {
        char c = name[i];
        if (c == '_' || c == '-' || c == ' ') continue;
        if (first) {
            if (c >= 'a' && c <= 'z') c = (char)(c - 'a' + 'A');
            first = false;
        } else if (c >= 'A' && c <= 'Z') {
            c = (char)(c - 'A' + 'a');
        }
        buf[w++] = c;
    }
    buf[w] = 0;
    int lo = 0, hi = (int)(sizeof(vre_names) / sizeof(vre_names[0]));
    while (lo < hi) {
        int m = (lo + hi) >> 1;
        int c = strcmp(vre_names[m].name, buf);
        if (c == 0) return &vre_names[m];
        if (c < 0) lo = m + 1; else hi = m;
    }
    return NULL;
}

// Returns text after the class, or NULL if s does not start a Unicode class.
static const char* vre_parse_unicode_class(VReParser* p, const char* s, const char* end, VReRunes* r) {
    if (!(p->flags & VRE_UnicodeGroups) || end - s < 2 || s[0] != '\\' || (s[1] != 'p' && s[1] != 'P')) return NULL;
    int sign = s[1] == 'P' ? -1 : +1;
    const char* t = s + 2;
    int32_t c;
    t = vre_next_rune(p, t, end, &c);
    const char *seq, *name, *seq_end, *name_end;
    if (c != '{') {
        seq = s;
        seq_end = t;
        name = s + 2;
        name_end = t;
    } else {
        const char* rb = memchr(s, '}', (size_t)(end - s));
        if (rb == NULL) {
            vre_check_utf8(p, s, end);
            vre_fail(p, VRE_E_InvalidCharRange, s, end - s);
        }
        seq = s;
        seq_end = rb + 1;
        t = rb + 1;
        name = s + 3;
        name_end = rb;
        vre_check_utf8(p, name, name_end);
    }
    if (name < name_end && *name == '^') {
        sign = -sign;
        name++;
    }
    const VReName* tb = vre_unicode_table(name, name_end - name);
    if (tb == NULL) vre_fail(p, VRE_E_InvalidCharRange, seq, seq_end - seq);
    if (tb->sign < 0) sign = -sign;
    if (!(p->flags & VRE_FoldCase) || tb->fold < 0) {
        if (sign > 0) vre_append_table(r, tb->tab);
        else vre_append_negated_table(r, tb->tab);
    } else {
        p->tmp.n = 0;
        vre_append_table(&p->tmp, tb->tab);
        vre_append_table(&p->tmp, tb->fold);
        vre_clean_class(&p->tmp);
        if (sign > 0) vre_append_class(r, p->tmp.p, p->tmp.n);
        else vre_append_negated_class(r, p->tmp.p, p->tmp.n);
    }
    return t;
}

static const char* vre_parse_class(VReParser* p, const char* s, const char* end) {
    const char* t = s + 1;
    VReNode* re = vre_new(p, VRE_CharClass);
    re->flags = p->flags;
    int sign = +1;
    if (t < end && *t == '^') {
        sign = -1;
        t++;
        if (!(p->flags & VRE_ClassNL)) vre_runes_push2(&re->rune, '\n', '\n');
    }
    bool first = true;
    while (t >= end || *t != ']' || first) {
        if (t < end && *t == '-' && !(p->flags & VRE_PerlX) && !first && (end - t == 1 || t[1] != ']')) {
            int w = 0;
            vre_decode((const unsigned char*)t + 1, end - t - 1, &w);
            vre_fail(p, VRE_E_InvalidCharRange, t, 1 + w);
        }
        first = false;
        if (end - t > 2 && t[0] == '[' && t[1] == ':') {
            const char* nt = vre_parse_named_class(p, t, end, &re->rune);
            if (nt != NULL) { t = nt; continue; }
        }
        const char* nt = vre_parse_unicode_class(p, t, end, &re->rune);
        if (nt != NULL) { t = nt; continue; }
        nt = vre_parse_perl_class_escape(p, t, end, &re->rune);
        if (nt != NULL) { t = nt; continue; }
        const char* rng = t;
        int32_t lo, hi;
        t = vre_parse_class_char(p, t, end, s, &lo);
        hi = lo;
        if (end - t >= 2 && t[0] == '-' && t[1] != ']') {
            t++;
            t = vre_parse_class_char(p, t, end, s, &hi);
            if (hi < lo) vre_fail(p, VRE_E_InvalidCharRange, rng, t - rng);
        }
        if (!(p->flags & VRE_FoldCase)) vre_append_range(&re->rune, lo, hi);
        else vre_append_folded_range(&re->rune, lo, hi);
    }
    t++;
    vre_clean_class(&re->rune);
    if (sign < 0) vre_negate_class(&re->rune);
    vre_push(p, re);
    return t;
}

// Parse: returns the tree or NULL with p->err set.
static VReNode* vre_parse(VReParser* p, const char* s, int64_t slen, int flags) {
    memset(p, 0, sizeof(*p));
    p->flags = flags;
    p->whole = s;
    p->whole_len = slen;
    if (setjmp(p->jb) != 0) return NULL;
    const char* t = s;
    const char* end = s + slen;
    const char* last_repeat = NULL;
    while (t < end) {
        const char* repeat = NULL;
        switch (*t) {
        default: {
            int32_t c;
            t = vre_next_rune(p, t, end, &c);
            vre_literal(p, c);
            break;
        }
        case '(':
            if ((p->flags & VRE_PerlX) && end - t >= 2 && t[1] == '?') {
                t = vre_parse_perl_flags(p, t, end);
                break;
            }
            p->num_cap++;
            vre_op(p, VRE_opLeftParen)->cap = p->num_cap;
            t++;
            break;
        case '|':
            vre_parse_vertical_bar(p);
            t++;
            break;
        case ')':
            vre_parse_right_paren(p);
            t++;
            break;
        case '^':
            vre_op(p, (p->flags & VRE_OneLine) ? VRE_BeginText : VRE_BeginLine);
            t++;
            break;
        case '$':
            if (p->flags & VRE_OneLine) vre_op(p, VRE_EndText)->flags |= VRE_WasDollar;
            else vre_op(p, VRE_EndLine);
            t++;
            break;
        case '.':
            vre_op(p, (p->flags & VRE_DotNL) ? VRE_AnyChar : VRE_AnyCharNotNL);
            t++;
            break;
        case '[':
            t = vre_parse_class(p, t, end);
            break;
        case '*': case '+': case '?': {
            const char* before = t;
            int op = *t == '*' ? VRE_Star : (*t == '+' ? VRE_Plus : VRE_Quest);
            t = vre_repeat(p, op, 0, 0, before, t + 1, end, last_repeat);
            repeat = before;
            break;
        }
        case '{': {
            const char* before = t;
            int min = 0, max = 0;
            const char* after = NULL;
            if (!vre_parse_repeat(t, end, &min, &max, &after)) {
                vre_literal(p, '{');
                t++;
                break;
            }
            if (min < 0 || min > 1000 || max > 1000 || (max >= 0 && min > max)) {
                vre_fail(p, VRE_E_InvalidRepeatSize, before, after - before);
            }
            t = vre_repeat(p, VRE_Repeat, min, max, before, after, end, last_repeat);
            repeat = before;
            break;
        }
        case '\\': {
            if ((p->flags & VRE_PerlX) && end - t >= 2) {
                bool handled = true;
                switch (t[1]) {
                case 'A': vre_op(p, VRE_BeginText); t += 2; break;
                case 'b': vre_op(p, VRE_WordBoundary); t += 2; break;
                case 'B': vre_op(p, VRE_NoWordBoundary); t += 2; break;
                case 'C': vre_fail(p, VRE_E_InvalidEscape, t, 2); break;
                case 'Q': {
                    const char* lit = t + 2;
                    const char* lit_end = end;
                    const char* after = end;
                    for (const char* q = lit; q + 1 < end; q++) {
                        if (q[0] == '\\' && q[1] == 'E') { lit_end = q; after = q + 2; break; }
                    }
                    while (lit < lit_end) {
                        int32_t c;
                        lit = vre_next_rune(p, lit, lit_end, &c);
                        vre_literal(p, c);
                    }
                    t = after;
                    break;
                }
                case 'z': vre_op(p, VRE_EndText); t += 2; break;
                default: handled = false;
                }
                if (handled) break;
            }
            VReNode* re = vre_new(p, VRE_CharClass);
            re->flags = p->flags;
            if (end - t >= 2 && (t[1] == 'p' || t[1] == 'P')) {
                const char* rest = vre_parse_unicode_class(p, t, end, &re->rune);
                if (rest != NULL) {
                    t = rest;
                    vre_push(p, re);
                    break;
                }
            }
            const char* rest = vre_parse_perl_class_escape(p, t, end, &re->rune);
            if (rest != NULL) {
                t = rest;
                vre_push(p, re);
                break;
            }
            p->num_regexp--; // Go reuses this node
            int32_t c;
            t = vre_parse_escape(p, t, end, &c);
            vre_literal(p, c);
            break;
        }
        }
        last_repeat = repeat;
    }
    vre_concat(p);
    if (vre_swap_vertical_bar(p)) p->nstack--;
    vre_alternate(p);
    if (p->nstack != 1) vre_fail(p, VRE_E_MissingParen, s, slen);
    return p->stack[0];
}

// ---- Simplify ----
static VReNode* vre_simplify1(VReParser* p, int op, int flags, VReNode* sub, VReNode* re) {
    if (sub->op == VRE_EmptyMatch) return sub;
    if (op == sub->op && (flags & VRE_NonGreedy) == (sub->flags & VRE_NonGreedy)) return sub;
    if (re != NULL && re->op == op && (re->flags & VRE_NonGreedy) == (flags & VRE_NonGreedy) && sub == re->sub[0]) return re;
    re = vre_new(p, op);
    re->flags = flags;
    vre_sub_push(re, sub);
    return re;
}

static VReNode* vre_simplify(VReParser* p, VReNode* re) {
    if (re == NULL) return NULL;
    switch (re->op) {
    case VRE_Capture: case VRE_Concat: case VRE_Alternate: {
        VReNode* nre = re;
        for (int i = 0; i < re->nsub; i++) {
            VReNode* sub = re->sub[i];
            VReNode* nsub = vre_simplify(p, sub);
            if (nre == re && nsub != sub) {
                nre = vre_new(p, re->op);
                nre->flags = re->flags;
                nre->cap = re->cap;
                nre->name = re->name;
                nre->namelen = re->namelen;
                nre->min = re->min;
                nre->max = re->max;
                for (int j = 0; j < i; j++) vre_sub_push(nre, re->sub[j]);
            }
            if (nre != re) vre_sub_push(nre, nsub);
        }
        return nre;
    }
    case VRE_Star: case VRE_Plus: case VRE_Quest: {
        VReNode* sub = vre_simplify(p, re->sub[0]);
        return vre_simplify1(p, re->op, re->flags, sub, re);
    }
    case VRE_Repeat: {
        if (re->min == 0 && re->max == 0) return vre_new(p, VRE_EmptyMatch);
        VReNode* sub = vre_simplify(p, re->sub[0]);
        if (re->max == -1) {
            if (re->min == 0) return vre_simplify1(p, VRE_Star, re->flags, sub, NULL);
            if (re->min == 1) return vre_simplify1(p, VRE_Plus, re->flags, sub, NULL);
            VReNode* nre = vre_new(p, VRE_Concat);
            for (int i = 0; i < re->min - 1; i++) vre_sub_push(nre, sub);
            vre_sub_push(nre, vre_simplify1(p, VRE_Plus, re->flags, sub, NULL));
            return nre;
        }
        if (re->min == 1 && re->max == 1) return sub;
        VReNode* prefix = NULL;
        if (re->min > 0) {
            prefix = vre_new(p, VRE_Concat);
            for (int i = 0; i < re->min; i++) vre_sub_push(prefix, sub);
        }
        if (re->max > re->min) {
            VReNode* suffix = vre_simplify1(p, VRE_Quest, re->flags, sub, NULL);
            for (int i = re->min + 1; i < re->max; i++) {
                VReNode* nre2 = vre_new(p, VRE_Concat);
                vre_sub_push(nre2, sub);
                vre_sub_push(nre2, suffix);
                suffix = vre_simplify1(p, VRE_Quest, re->flags, nre2, NULL);
            }
            if (prefix == NULL) return suffix;
            vre_sub_push(prefix, suffix);
        }
        if (prefix != NULL) return prefix;
        return vre_new(p, VRE_NoMatch);
    }
    }
    return re;
}

// ---- Program ----
enum { VRI_Alt = 0, VRI_AltMatch, VRI_Capture, VRI_EmptyWidth, VRI_Match, VRI_Fail, VRI_Nop, VRI_Rune, VRI_Rune1, VRI_RuneAny, VRI_RuneAnyNotNL };
enum { VRE_EmptyBeginLine = 1, VRE_EmptyEndLine = 2, VRE_EmptyBeginText = 4, VRE_EmptyEndText = 8, VRE_EmptyWordBoundary = 16, VRE_EmptyNoWordBoundary = 32 };

typedef struct {
    uint8_t op;
    bool fold;
    uint32_t out, arg;
    int32_t* rune;
    int64_t nrune;
} VReInst;

typedef struct VRegex {
    VStr expr;
    VReInst* inst;
    int64_t ninst, capinst;
    uint32_t start;
    int numcap;          // prog.NumCap
    int numsubexp;       // MaxCap of the parse tree
    VStr* capnames;      // numsubexp + 1 entries
} VRegex;

typedef struct { uint32_t head, tail; } VRePatch;
typedef struct { uint32_t i; VRePatch out; bool nullable; } VReFrag;

static void vre_patch(VRegex* pr, VRePatch l, uint32_t val) {
    uint32_t head = l.head;
    while (head != 0) {
        VReInst* i = &pr->inst[head >> 1];
        if ((head & 1) == 0) { head = i->out; i->out = val; }
        else { head = i->arg; i->arg = val; }
    }
}
static VRePatch vre_patch_append(VRegex* pr, VRePatch l1, VRePatch l2) {
    if (l1.head == 0) return l2;
    if (l2.head == 0) return l1;
    VReInst* i = &pr->inst[l1.tail >> 1];
    if ((l1.tail & 1) == 0) i->out = l2.head; else i->arg = l2.head;
    VRePatch r = {l1.head, l2.tail};
    return r;
}
static VReFrag vre_inst(VRegex* pr, int op) {
    if (pr->ninst == pr->capinst) {
        pr->capinst = pr->capinst ? pr->capinst * 2 : 16;
        pr->inst = (VReInst*)vre_xrealloc(pr->inst, (size_t)pr->capinst * sizeof(VReInst));
    }
    VReFrag f = {(uint32_t)pr->ninst, {0, 0}, true};
    memset(&pr->inst[pr->ninst], 0, sizeof(VReInst));
    pr->inst[pr->ninst].op = (uint8_t)op;
    pr->ninst++;
    return f;
}
static VRePatch vre_mkpatch(uint32_t n) { VRePatch l = {n, n}; return l; }
static VReFrag vre_c_nop(VRegex* pr) { VReFrag f = vre_inst(pr, VRI_Nop); f.out = vre_mkpatch(f.i << 1); return f; }
static VReFrag vre_c_fail(void) { VReFrag f = {0, {0, 0}, false}; return f; }
static VReFrag vre_c_cap(VRegex* pr, uint32_t arg) {
    VReFrag f = vre_inst(pr, VRI_Capture);
    f.out = vre_mkpatch(f.i << 1);
    pr->inst[f.i].arg = arg;
    if (pr->numcap < (int)arg + 1) pr->numcap = (int)arg + 1;
    return f;
}
static VReFrag vre_c_cat(VRegex* pr, VReFrag f1, VReFrag f2) {
    if (f1.i == 0 || f2.i == 0) return vre_c_fail();
    vre_patch(pr, f1.out, f2.i);
    VReFrag f = {f1.i, f2.out, f1.nullable && f2.nullable};
    return f;
}
static VReFrag vre_c_alt(VRegex* pr, VReFrag f1, VReFrag f2) {
    if (f1.i == 0) return f2;
    if (f2.i == 0) return f1;
    VReFrag f = vre_inst(pr, VRI_Alt);
    pr->inst[f.i].out = f1.i;
    pr->inst[f.i].arg = f2.i;
    f.out = vre_patch_append(pr, f1.out, f2.out);
    f.nullable = f1.nullable || f2.nullable;
    return f;
}
static VReFrag vre_c_quest(VRegex* pr, VReFrag f1, bool nongreedy) {
    VReFrag f = vre_inst(pr, VRI_Alt);
    if (nongreedy) { pr->inst[f.i].arg = f1.i; f.out = vre_mkpatch(f.i << 1); }
    else { pr->inst[f.i].out = f1.i; f.out = vre_mkpatch(f.i << 1 | 1); }
    f.out = vre_patch_append(pr, f.out, f1.out);
    return f;
}
static VReFrag vre_c_loop(VRegex* pr, VReFrag f1, bool nongreedy) {
    VReFrag f = vre_inst(pr, VRI_Alt);
    if (nongreedy) { pr->inst[f.i].arg = f1.i; f.out = vre_mkpatch(f.i << 1); }
    else { pr->inst[f.i].out = f1.i; f.out = vre_mkpatch(f.i << 1 | 1); }
    vre_patch(pr, f1.out, f.i);
    return f;
}
static VReFrag vre_c_plus(VRegex* pr, VReFrag f1, bool nongreedy) {
    VReFrag f = {f1.i, vre_c_loop(pr, f1, nongreedy).out, f1.nullable};
    return f;
}
static VReFrag vre_c_star(VRegex* pr, VReFrag f1, bool nongreedy) {
    if (f1.nullable) return vre_c_quest(pr, vre_c_plus(pr, f1, nongreedy), nongreedy);
    return vre_c_loop(pr, f1, nongreedy);
}
static VReFrag vre_c_empty(VRegex* pr, int op) {
    VReFrag f = vre_inst(pr, VRI_EmptyWidth);
    pr->inst[f.i].arg = (uint32_t)op;
    f.out = vre_mkpatch(f.i << 1);
    return f;
}
static VReFrag vre_c_rune(VRegex* pr, const int32_t* r, int64_t n, int flags) {
    VReFrag f = vre_inst(pr, VRI_Rune);
    f.nullable = false;
    VReInst* i = &pr->inst[f.i];
    i->rune = (int32_t*)vre_xrealloc(NULL, (size_t)(n > 0 ? n : 1) * sizeof(int32_t));
    if (n > 0) memcpy(i->rune, r, (size_t)n * sizeof(int32_t));
    i->nrune = n;
    flags &= VRE_FoldCase;
    if (n != 1 || vre_simple_fold(r[0]) == r[0]) flags &= ~VRE_FoldCase;
    i->fold = (flags & VRE_FoldCase) != 0;
    f.out = vre_mkpatch(f.i << 1);
    if (!i->fold && (n == 1 || (n == 2 && r[0] == r[1]))) i->op = VRI_Rune1;
    else if (n == 2 && r[0] == 0 && r[1] == VRE_MAX_RUNE) i->op = VRI_RuneAny;
    else if (n == 4 && r[0] == 0 && r[1] == '\n' - 1 && r[2] == '\n' + 1 && r[3] == VRE_MAX_RUNE) i->op = VRI_RuneAnyNotNL;
    return f;
}

static const int32_t vre_any_rune_not_nl[] = {0, '\n' - 1, '\n' + 1, VRE_MAX_RUNE};
static const int32_t vre_any_rune[] = {0, VRE_MAX_RUNE};

static VReFrag vre_compile_node(VRegex* pr, VReNode* re) {
    switch (re->op) {
    case VRE_NoMatch: return vre_c_fail();
    case VRE_EmptyMatch: return vre_c_nop(pr);
    case VRE_Literal: {
        if (re->rune.n == 0) return vre_c_nop(pr);
        VReFrag f = {0, {0, 0}, false};
        for (int64_t j = 0; j < re->rune.n; j++) {
            VReFrag f1 = vre_c_rune(pr, re->rune.p + j, 1, re->flags);
            if (j == 0) f = f1; else f = vre_c_cat(pr, f, f1);
        }
        return f;
    }
    case VRE_CharClass: return vre_c_rune(pr, re->rune.p, re->rune.n, re->flags);
    case VRE_AnyCharNotNL: return vre_c_rune(pr, vre_any_rune_not_nl, 4, 0);
    case VRE_AnyChar: return vre_c_rune(pr, vre_any_rune, 2, 0);
    case VRE_BeginLine: return vre_c_empty(pr, VRE_EmptyBeginLine);
    case VRE_EndLine: return vre_c_empty(pr, VRE_EmptyEndLine);
    case VRE_BeginText: return vre_c_empty(pr, VRE_EmptyBeginText);
    case VRE_EndText: return vre_c_empty(pr, VRE_EmptyEndText);
    case VRE_WordBoundary: return vre_c_empty(pr, VRE_EmptyWordBoundary);
    case VRE_NoWordBoundary: return vre_c_empty(pr, VRE_EmptyNoWordBoundary);
    case VRE_Capture: {
        VReFrag bra = vre_c_cap(pr, (uint32_t)(re->cap << 1));
        VReFrag sub = vre_compile_node(pr, re->sub[0]);
        VReFrag ket = vre_c_cap(pr, (uint32_t)(re->cap << 1 | 1));
        return vre_c_cat(pr, vre_c_cat(pr, bra, sub), ket);
    }
    case VRE_Star: return vre_c_star(pr, vre_compile_node(pr, re->sub[0]), (re->flags & VRE_NonGreedy) != 0);
    case VRE_Plus: return vre_c_plus(pr, vre_compile_node(pr, re->sub[0]), (re->flags & VRE_NonGreedy) != 0);
    case VRE_Quest: return vre_c_quest(pr, vre_compile_node(pr, re->sub[0]), (re->flags & VRE_NonGreedy) != 0);
    case VRE_Concat: {
        if (re->nsub == 0) return vre_c_nop(pr);
        VReFrag f = {0, {0, 0}, false};
        for (int i = 0; i < re->nsub; i++) {
            if (i == 0) f = vre_compile_node(pr, re->sub[i]);
            else f = vre_c_cat(pr, f, vre_compile_node(pr, re->sub[i]));
        }
        return f;
    }
    case VRE_Alternate: {
        VReFrag f = {0, {0, 0}, false};
        for (int i = 0; i < re->nsub; i++) f = vre_c_alt(pr, f, vre_compile_node(pr, re->sub[i]));
        return f;
    }
    }
    return vre_c_fail();
}

static int vre_max_cap(VReNode* re) {
    int m = re->op == VRE_Capture ? re->cap : 0;
    for (int i = 0; i < re->nsub; i++) { int n = vre_max_cap(re->sub[i]); if (m < n) m = n; }
    return m;
}
static void vre_cap_names(VReNode* re, VStr* names) {
    if (re->op == VRE_Capture) names[re->cap] = v_str_lit(re->name ? re->name : "", re->namelen);
    for (int i = 0; i < re->nsub; i++) vre_cap_names(re->sub[i], names);
}

// Compile: returns the program, or NULL with *err / *msg describing the failure.
static VRegex* vre_compile(VStr pat, VStr* errmsg) {
    // the pattern outlives the parse (capture names point into it)
    char* pcopy = (char*)vre_xrealloc(NULL, (size_t)pat.len + 1);
    if (pat.len > 0) memcpy(pcopy, pat.data, (size_t)pat.len);
    pcopy[pat.len] = 0;
    VReParser* p = (VReParser*)calloc(1, sizeof(VReParser));
    if (!p) vrt_die("out of memory");
    VReNode* re = vre_parse(p, pcopy, pat.len, VRE_PERL);
    if (re == NULL) {
        const char* code = vre_err_names[p->err];
        size_t n = strlen("error parsing regexp: ") + strlen(code) + 4 + (size_t)p->err_len;
        char* m = (char*)v_arena_alloc_raw(&v_str_arena, n + 1);
        int64_t w = 0;
        memcpy(m + w, "error parsing regexp: ", 22); w += 22;
        memcpy(m + w, code, strlen(code)); w += (int64_t)strlen(code);
        m[w++] = ':'; m[w++] = ' '; m[w++] = '\x60';
        if (p->err_len > 0) { memcpy(m + w, p->err_expr, (size_t)p->err_len); w += p->err_len; }
        m[w++] = '\x60';
        m[w] = 0;
        *errmsg = v_str_lit(m, w);
        vre_parser_free(p);
        free(p);
        free(pcopy);
        return NULL;
    }
    VRegex* rx = (VRegex*)calloc(1, sizeof(VRegex));
    if (!rx) vrt_die("out of memory");
    rx->expr = v_str_lit(pcopy, pat.len);
    rx->numsubexp = vre_max_cap(re);
    rx->capnames = (VStr*)calloc((size_t)rx->numsubexp + 1, sizeof(VStr));
    if (!rx->capnames) vrt_die("out of memory");
    for (int i = 0; i <= rx->numsubexp; i++) rx->capnames[i] = v_str_lit("", 0);
    vre_cap_names(re, rx->capnames);
    // Simplify uses the parser's allocator; reset the limits so it never fails.
    if (setjmp(p->jb) != 0) vrt_die("regexp: internal error");
    VReNode* sre = vre_simplify(p, re);
    rx->numcap = 2;
    vre_inst(rx, VRI_Fail);
    VReFrag f = vre_compile_node(rx, sre);
    VReFrag m = vre_inst(rx, VRI_Match);
    vre_patch(rx, f.out, m.i);
    rx->start = f.i;
    vre_parser_free(p);
    free(p);
    return rx;
}

// ---- Pike VM (Go: regexp/exec.go machine) ----
typedef struct { uint32_t pc; int64_t* cap; bool has_t; } VReEntry;
typedef struct { uint32_t* sparse; VReEntry* dense; int64_t n; } VReQueue;
typedef struct {
    VRegex* re;
    VReQueue q0, q1;
    int64_t** pool;
    int64_t npool, cappool;
    int ncap;
    bool matched;
    int64_t* matchcap;
    // explicit stack for add()
    struct VReStk { uint32_t pc; int kind; int64_t cap_idx; int64_t old; }* stk;
    int64_t nstk, capstk;
    int64_t* curcap;
} VReMachine;

static int64_t* vre_cap_alloc(VReMachine* m) {
    if (m->npool > 0) return m->pool[--m->npool];
    int64_t* c = (int64_t*)vre_xrealloc(NULL, (size_t)(m->ncap > 0 ? m->ncap : 1) * sizeof(int64_t));
    return c;
}
static void vre_cap_free(VReMachine* m, int64_t* c) {
    if (m->npool == m->cappool) {
        m->cappool = m->cappool ? m->cappool * 2 : 32;
        m->pool = (int64_t**)vre_xrealloc(m->pool, (size_t)m->cappool * sizeof(int64_t*));
    }
    m->pool[m->npool++] = c;
}

static void vre_machine_init(VReMachine* m, VRegex* re, int ncap) {
    memset(m, 0, sizeof(*m));
    m->re = re;
    m->ncap = ncap;
    size_t n = (size_t)re->ninst;
    m->q0.sparse = (uint32_t*)vre_xrealloc(NULL, n * sizeof(uint32_t));
    m->q0.dense = (VReEntry*)vre_xrealloc(NULL, n * sizeof(VReEntry));
    m->q1.sparse = (uint32_t*)vre_xrealloc(NULL, n * sizeof(uint32_t));
    m->q1.dense = (VReEntry*)vre_xrealloc(NULL, n * sizeof(VReEntry));
    memset(m->q0.sparse, 0, n * sizeof(uint32_t));
    memset(m->q1.sparse, 0, n * sizeof(uint32_t));
    m->matchcap = (int64_t*)vre_xrealloc(NULL, (size_t)(ncap > 0 ? ncap : 1) * sizeof(int64_t));
    m->curcap = (int64_t*)vre_xrealloc(NULL, (size_t)(ncap > 0 ? ncap : 1) * sizeof(int64_t));
}

static void vre_machine_free(VReMachine* m) {
    free(m->q0.sparse); free(m->q0.dense); free(m->q1.sparse); free(m->q1.dense);
    for (int64_t i = 0; i < m->npool; i++) free(m->pool[i]);
    free(m->pool);
    free(m->matchcap);
    free(m->curcap);
    free(m->stk);
}

static inline bool vre_flag_match(int op, int32_t r1, int32_t r2) {
    if (op == 0) return true;
    if (op & VRE_EmptyBeginLine) { if (r1 != '\n' && r1 >= 0) return false; op &= ~VRE_EmptyBeginLine; }
    if (op & VRE_EmptyBeginText) { if (r1 >= 0) return false; op &= ~VRE_EmptyBeginText; }
    if (op == 0) return true;
    if (op & VRE_EmptyEndLine) { if (r2 != '\n' && r2 >= 0) return false; op &= ~VRE_EmptyEndLine; }
    if (op & VRE_EmptyEndText) { if (r2 >= 0) return false; op &= ~VRE_EmptyEndText; }
    if (op == 0) return true;
    if (vre_is_word(r1) != vre_is_word(r2)) op &= ~VRE_EmptyWordBoundary;
    else op &= ~VRE_EmptyNoWordBoundary;
    return op == 0;
}

static void vre_stk_push(VReMachine* m, uint32_t pc, int kind, int64_t idx, int64_t old) {
    if (m->nstk == m->capstk) {
        m->capstk = m->capstk ? m->capstk * 2 : 64;
        m->stk = (struct VReStk*)vre_xrealloc(m->stk, (size_t)m->capstk * sizeof(struct VReStk));
    }
    m->stk[m->nstk].pc = pc;
    m->stk[m->nstk].kind = kind;
    m->stk[m->nstk].cap_idx = idx;
    m->stk[m->nstk].old = old;
    m->nstk++;
}

// add follows empty transitions from pc in priority order (Go: machine.add).
// cap is the capture vector of the thread being extended; it is copied into
// every new queue entry that consumes input or matches.
static void vre_add(VReMachine* m, VReQueue* q, uint32_t pc0, int64_t pos, int64_t* cap, int32_t r1, int32_t r2) {
    // work on a private copy so capture updates can be undone
    if (m->ncap > 0 && cap != m->curcap) memcpy(m->curcap, cap, (size_t)m->ncap * sizeof(int64_t));
    int64_t* cc = m->curcap;
    m->nstk = 0;
    vre_stk_push(m, pc0, 0, 0, 0);
    while (m->nstk > 0) {
        struct VReStk e = m->stk[--m->nstk];
        if (e.kind == 1) { cc[e.cap_idx] = e.old; continue; }
        uint32_t pc = e.pc;
    again:
        if (pc == 0) continue;
        {
            uint32_t j = q->sparse[pc];
            if (j < (uint32_t)q->n && q->dense[j].pc == pc) continue;
        }
        int64_t j = q->n++;
        VReEntry* d = &q->dense[j];
        d->pc = pc;
        d->cap = NULL;
        d->has_t = false;
        q->sparse[pc] = (uint32_t)j;
        VReInst* i = &m->re->inst[pc];
        switch (i->op) {
        case VRI_Fail: break;
        case VRI_Alt: case VRI_AltMatch:
            vre_stk_push(m, i->arg, 0, 0, 0);
            pc = i->out;
            goto again;
        case VRI_EmptyWidth:
            if (vre_flag_match((int)i->arg, r1, r2)) { pc = i->out; goto again; }
            break;
        case VRI_Nop:
            pc = i->out;
            goto again;
        case VRI_Capture:
            if ((int)i->arg < m->ncap) {
                vre_stk_push(m, 0, 1, (int64_t)i->arg, cc[i->arg]);
                cc[i->arg] = pos;
                pc = i->out;
                goto again;
            }
            pc = i->out;
            goto again;
        default: {
            int64_t* t = vre_cap_alloc(m);
            if (m->ncap > 0) memcpy(t, cc, (size_t)m->ncap * sizeof(int64_t));
            d->cap = t;
            d->has_t = true;
            break;
        }
        }
    }
}

static bool vre_match_rune(VReInst* i, int32_t r) {
    int64_t n = i->nrune;
    const int32_t* rs = i->rune;
    if (n == 0) return false;
    if (n == 1) {
        int32_t r0 = rs[0];
        if (r == r0) return true;
        if (i->fold) {
            for (int32_t r1 = vre_simple_fold(r0); r1 != r0; r1 = vre_simple_fold(r1)) if (r == r1) return true;
        }
        return false;
    }
    if (n == 2) return r >= rs[0] && r <= rs[1];
    if (n == 4 || n == 6 || n == 8) {
        for (int64_t j = 0; j < n; j += 2) {
            if (r < rs[j]) return false;
            if (r <= rs[j + 1]) return true;
        }
        return false;
    }
    int64_t lo = 0, hi = n / 2;
    while (lo < hi) {
        int64_t mid = (lo + hi) >> 1;
        if (rs[2 * mid] <= r) {
            if (r <= rs[2 * mid + 1]) return true;
            lo = mid + 1;
        } else {
            hi = mid;
        }
    }
    return false;
}

static void vre_step(VReMachine* m, VReQueue* runq, VReQueue* nextq, int64_t pos, int64_t next_pos, int32_t c, int32_t nr1, int32_t nr2) {
    for (int64_t j = 0; j < runq->n; j++) {
        VReEntry* d = &runq->dense[j];
        if (!d->has_t) continue;
        int64_t* t = d->cap;
        VReInst* i = &m->re->inst[d->pc];
        bool add = false;
        switch (i->op) {
        case VRI_Match:
            if (m->ncap > 0) {
                t[1] = pos;
                memcpy(m->matchcap, t, (size_t)m->ncap * sizeof(int64_t));
            }
            for (int64_t k = j + 1; k < runq->n; k++) {
                if (runq->dense[k].has_t) vre_cap_free(m, runq->dense[k].cap);
            }
            runq->n = 0;
            m->matched = true;
            break;
        case VRI_Rune: add = vre_match_rune(i, c); break;
        case VRI_Rune1: add = c == i->rune[0]; break;
        case VRI_RuneAny: add = true; break;
        case VRI_RuneAnyNotNL: add = c != '\n'; break;
        }
        if (add) vre_add(m, nextq, i->out, next_pos, t, nr1, nr2);
        vre_cap_free(m, t);
    }
    runq->n = 0;
}

// Go: machine.match. s/n is the whole subject; matching starts at pos.
static bool vre_machine_match(VReMachine* m, const unsigned char* s, int64_t n, int64_t pos) {
    m->matched = false;
    for (int k = 0; k < m->ncap; k++) m->matchcap[k] = -1;
    VReQueue* runq = &m->q0;
    VReQueue* nextq = &m->q1;
    runq->n = 0;
    nextq->n = 0;
    int32_t r = -1, r1 = -1;
    int width = 0, width1 = 0;
    if (pos < n) r = vre_decode(s + pos, n - pos, &width); else { r = -1; width = 0; }
    if (r != -1) {
        if (pos + width < n) r1 = vre_decode(s + pos + width, n - pos - width, &width1); else { r1 = -1; width1 = 0; }
    }
    int32_t fr1, fr2;
    if (pos == 0) { fr1 = -1; fr2 = r; }
    else {
        int w = 0;
        fr1 = (pos - 1 < n) ? vre_decode_last(s, pos, &w) : -1;
        fr2 = (pos < n) ? vre_decode(s + pos, n - pos, &w) : -1;
    }
    for (;;) {
        if (runq->n == 0) {
            if (m->matched) break;
        }
        if (!m->matched) {
            if (m->ncap > 0) m->matchcap[0] = pos;
            for (int k = 0; k < m->ncap; k++) m->curcap[k] = m->matchcap[k];
            vre_add(m, runq, m->re->start, pos, m->curcap, fr1, fr2);
        }
        fr1 = r;
        fr2 = r1;
        vre_step(m, runq, nextq, pos, pos + width, r, fr1, fr2);
        if (width == 0) break;
        if (m->ncap == 0 && m->matched) break;
        pos += width;
        r = r1;
        width = width1;
        if (r != -1) {
            if (pos + width < n) r1 = vre_decode(s + pos + width, n - pos - width, &width1); else { r1 = -1; width1 = 0; }
        }
        VReQueue* tq = runq; runq = nextq; nextq = tq;
    }
    for (int64_t k = 0; k < nextq->n; k++) if (nextq->dense[k].has_t) vre_cap_free(m, nextq->dense[k].cap);
    nextq->n = 0;
    return m->matched;
}

// ---- compiled-pattern cache + module API ----
typedef struct { VStr pat; VRegex* re; } VReCacheEnt;
static VReCacheEnt* vre_cache = NULL;
static int64_t vre_cache_cap = 0, vre_cache_len = 0;
static pthread_mutex_t vre_cache_mu = PTHREAD_MUTEX_INITIALIZER;

static uint64_t vre_hash(VStr s) {
    uint64_t h = 1469598103934665603ULL;
    for (int64_t i = 0; i < s.len; i++) { h ^= (unsigned char)s.data[i]; h *= 1099511628211ULL; }
    return h;
}

static VRegex* vre_cache_find(VStr pat) {
    if (vre_cache_cap == 0) return NULL;
    uint64_t mask = (uint64_t)vre_cache_cap - 1;
    for (uint64_t i = vre_hash(pat) & mask;; i = (i + 1) & mask) {
        if (vre_cache[i].re == NULL) return NULL;
        if (v_str_eq(vre_cache[i].pat, pat)) return vre_cache[i].re;
    }
}

static void vre_cache_put(VRegex* re) {
    if ((vre_cache_len + 1) * 2 > vre_cache_cap) {
        int64_t ncap = vre_cache_cap ? vre_cache_cap * 2 : 64;
        VReCacheEnt* nc = (VReCacheEnt*)calloc((size_t)ncap, sizeof(VReCacheEnt));
        if (!nc) vrt_die("out of memory");
        for (int64_t i = 0; i < vre_cache_cap; i++) {
            if (vre_cache[i].re == NULL) continue;
            uint64_t m = (uint64_t)ncap - 1;
            uint64_t j = vre_hash(vre_cache[i].pat) & m;
            while (nc[j].re != NULL) j = (j + 1) & m;
            nc[j] = vre_cache[i];
        }
        free(vre_cache);
        vre_cache = nc;
        vre_cache_cap = ncap;
    }
    uint64_t m = (uint64_t)vre_cache_cap - 1;
    uint64_t j = vre_hash(re->expr) & m;
    while (vre_cache[j].re != NULL) j = (j + 1) & m;
    vre_cache[j].pat = re->expr;
    vre_cache[j].re = re;
    vre_cache_len++;
}

// v_re_compile: compiled programs are immutable and shared; a pattern is
// compiled once per process (the interpreter recompiles but behaves the same).
static VRegex* v_re_compile(VStr pat) {
    pthread_mutex_lock(&vre_cache_mu);
    VRegex* re = vre_cache_find(pat);
    pthread_mutex_unlock(&vre_cache_mu);
    if (re) return re;
    VStr err;
    re = vre_compile(pat, &err);
    if (re == NULL) {
        vrt_raise(v_str_concat(v_str_lit("invalid regex: ", 15), err), "runtime error: ");
    }
    pthread_mutex_lock(&vre_cache_mu);
    VRegex* again = vre_cache_find(pat);
    if (again == NULL && vre_cache_len < 65536) vre_cache_put(re);
    pthread_mutex_unlock(&vre_cache_mu);
    return again ? again : re;
}

// vre_find: leftmost-first match starting at pos; caps receives ncap entries.
static bool vre_find_at(VReMachine* m, VStr s, int64_t pos) {
    return vre_machine_match(m, (const unsigned char*)s.data, s.len, pos);
}

static bool v_re_is_match(VRegex* re, VStr s) {
    VReMachine m;
    vre_machine_init(&m, re, 0);
    bool ok = vre_find_at(&m, s, 0);
    vre_machine_free(&m);
    return ok;
}

static bool v_re_find(VRegex* re, VStr s, VStr* out) {
    VReMachine m;
    vre_machine_init(&m, re, 2);
    bool ok = vre_find_at(&m, s, 0);
    if (ok) *out = v_str_lit(s.data + m.matchcap[0], m.matchcap[1] - m.matchcap[0]);
    else *out = v_str_lit("", 0);
    vre_machine_free(&m);
    return ok;
}

// Go: Regexp.matches (FindAll family) with n = -1; calls fn for each match.
typedef void (*vre_each_fn)(void* ctx, int64_t lo, int64_t hi);
static void vre_all_matches(VRegex* re, VStr s, void* ctx, vre_each_fn fn) {
    VReMachine m;
    vre_machine_init(&m, re, 2);
    int64_t end = s.len;
    int64_t prev_end = -1;
    for (int64_t pos = 0; pos <= end;) {
        if (!vre_find_at(&m, s, pos)) break;
        int64_t a0 = m.matchcap[0], a1 = m.matchcap[1];
        bool accept = true;
        if (a1 == pos) {
            if (a0 == prev_end) accept = false;
            int w = 0;
            if (pos < end) vre_decode((const unsigned char*)s.data + pos, end - pos, &w);
            if (w > 0) pos += w; else pos = end + 1;
        } else {
            pos = a1;
        }
        prev_end = a1;
        if (accept) fn(ctx, a0, a1);
    }
    vre_machine_free(&m);
}

typedef struct { VStr s; VVec_str* out; } VReAllCtx;
static void vre_collect_match(void* ctx, int64_t lo, int64_t hi) {
    VReAllCtx* c = (VReAllCtx*)ctx;
    VVec_str_push(c->out, v_str_lit(c->s.data + lo, hi - lo));
}

static VVec_str v_re_find_all(VRegex* re, VStr s) {
    VVec_str out = VVec_str_new();
    VReAllCtx c = {s, &out};
    vre_all_matches(re, s, &c, vre_collect_match);
    return out;
}

static bool v_re_groups(VRegex* re, VStr s, VVec_str* out) {
    VReMachine m;
    vre_machine_init(&m, re, re->numcap);
    bool ok = vre_find_at(&m, s, 0);
    *out = VVec_str_new();
    if (ok) {
        for (int i = 0; i <= re->numsubexp; i++) {
            VStr g = v_str_lit("", 0);
            if (2 * i + 1 < m.ncap && m.matchcap[2 * i] >= 0) {
                g = v_str_lit(s.data + m.matchcap[2 * i], m.matchcap[2 * i + 1] - m.matchcap[2 * i]);
            }
            VVec_str_push(out, g);
        }
    }
    vre_machine_free(&m);
    return ok;
}

// growable byte buffer on the heap; the result is copied to the string arena
typedef struct { char* p; int64_t n, cap; } VReBuf;
static void vre_buf_add(VReBuf* b, const char* s, int64_t n) {
    if (n <= 0) return;
    if (b->n + n > b->cap) {
        int64_t nc = b->cap ? b->cap * 2 : 64;
        while (nc < b->n + n) nc *= 2;
        b->p = (char*)vre_xrealloc(b->p, (size_t)nc);
        b->cap = nc;
    }
    memcpy(b->p + b->n, s, (size_t)n);
    b->n += n;
}
static VStr vre_buf_finish(VReBuf* b) {
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)b->n + 1);
    if (b->n > 0) memcpy(p, b->p, (size_t)b->n);
    p[b->n] = 0;
    VStr r = v_str_lit(p, b->n);
    free(b->p);
    return r;
}

static bool vre_is_letter_or_digit(int32_t r) {
    if (r < 0x80) return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9');
    return vre_in_tab(VRE_TAB_L, r) || vre_in_tab(VRE_TAB_ND, r);
}

// Go: Regexp.expand for ReplaceAllString templates ($1, ${name}, $$).
static void vre_expand(VRegex* re, VReBuf* dst, VStr tpl, VStr src, const int64_t* match, int nmatch) {
    const char* t = tpl.data;
    const char* end = tpl.data + tpl.len;
    while (t < end) {
        const char* dollar = memchr(t, '$', (size_t)(end - t));
        if (dollar == NULL) break;
        vre_buf_add(dst, t, dollar - t);
        t = dollar + 1;
        if (t < end && *t == '$') { vre_buf_add(dst, "$", 1); t++; continue; }
        // extract
        const char* q = t;
        bool brace = false;
        bool ok = false;
        const char *name = NULL, *name_end = NULL, *rest = NULL;
        if (q < end) {
            if (*q == '{') { brace = true; q++; }
            const char* i = q;
            while (i < end) {
                int w = 0;
                int32_t r = vre_decode((const unsigned char*)i, end - i, &w);
                if (!vre_is_letter_or_digit(r) && r != '_') break;
                i += w;
            }
            if (i != q) {
                name = q;
                name_end = i;
                if (brace) {
                    if (i < end && *i == '}') { i++; ok = true; }
                } else {
                    ok = true;
                }
                rest = i;
            }
        }
        if (!ok) { vre_buf_add(dst, "$", 1); continue; }
        t = rest;
        int64_t nlen = name_end - name;
        int64_t num = 0;
        for (int64_t k = 0; k < nlen; k++) {
            if (name[k] < '0' || name[k] > '9' || num >= 100000000) { num = -1; break; }
            num = num * 10 + (name[k] - '0');
        }
        if (name[0] == '0' && nlen > 1) num = -1;
        if (num >= 0) {
            if (2 * num + 1 < nmatch && match[2 * num] >= 0) {
                vre_buf_add(dst, src.data + match[2 * num], match[2 * num + 1] - match[2 * num]);
            }
        } else {
            for (int i = 0; i <= re->numsubexp; i++) {
                VStr nm = re->capnames[i];
                if (nm.len == nlen && memcmp(nm.data, name, (size_t)nlen) == 0 && 2 * i + 1 < nmatch && match[2 * i] >= 0) {
                    vre_buf_add(dst, src.data + match[2 * i], match[2 * i + 1] - match[2 * i]);
                    break;
                }
            }
        }
    }
    vre_buf_add(dst, t, end - t);
}

static VStr v_re_replace(VRegex* re, VStr src, VStr repl) {
    int nmatch = 2;
    if (memchr(repl.data, '$', (size_t)repl.len) != NULL) nmatch = 2 * (re->numsubexp + 1);
    if (nmatch > re->numcap) nmatch = re->numcap;
    VReMachine m;
    vre_machine_init(&m, re, nmatch);
    VReBuf buf = {NULL, 0, 0};
    int64_t last_end = 0, search = 0, end = src.len;
    while (search <= end) {
        if (!vre_find_at(&m, src, search)) break;
        int64_t a0 = m.matchcap[0], a1 = m.matchcap[1];
        vre_buf_add(&buf, src.data + last_end, a0 - last_end);
        if (a1 > last_end || a0 == 0) vre_expand(re, &buf, repl, src, m.matchcap, nmatch);
        last_end = a1;
        int w = 0;
        if (search < end) vre_decode((const unsigned char*)src.data + search, end - search, &w);
        if (search + w > a1) search += w;
        else if (search + 1 > a1) search++;
        else search = a1;
    }
    vre_buf_add(&buf, src.data + last_end, end - last_end);
    vre_machine_free(&m);
    return vre_buf_finish(&buf);
}

typedef struct { int64_t* idx; int64_t n, cap; } VReIdx;
static void vre_collect_idx(void* ctx, int64_t lo, int64_t hi) {
    VReIdx* c = (VReIdx*)ctx;
    if (c->n + 2 > c->cap) {
        c->cap = c->cap ? c->cap * 2 : 16;
        c->idx = (int64_t*)vre_xrealloc(c->idx, (size_t)c->cap * sizeof(int64_t));
    }
    c->idx[c->n++] = lo;
    c->idx[c->n++] = hi;
}

static VVec_str v_re_split(VRegex* re, VStr s) {
    VVec_str out = VVec_str_new();
    if (re->expr.len > 0 && s.len == 0) {
        VVec_str_push(&out, v_str_lit("", 0));
        return out;
    }
    VReIdx c = {NULL, 0, 0};
    vre_all_matches(re, s, &c, vre_collect_idx);
    int64_t beg = 0, e = 0;
    for (int64_t k = 0; k < c.n; k += 2) {
        e = c.idx[k];
        if (c.idx[k + 1] != 0) VVec_str_push(&out, v_str_lit(s.data + beg, e - beg));
        beg = c.idx[k + 1];
    }
    if (e != s.len) VVec_str_push(&out, v_str_lit(s.data + beg, s.len - beg));
    free(c.idx);
    return out;
}

// String form of a compiled regex: <regex "pat"> with Go's strconv.Quote.
static bool vre_is_print(int32_t r) {
    if (r < 0x80) return r >= 0x20 && r < 0x7F;
    return vre_in_tab(VRE_TAB_L, r) || vre_in_tab(VRE_TAB_M, r) || vre_in_tab(VRE_TAB_N, r) ||
           vre_in_tab(VRE_TAB_P, r) || vre_in_tab(VRE_TAB_S, r);
}
static VStr v_re_str(VRegex* re) {
    static const char hex[] = "0123456789abcdef";
    VReBuf b = {NULL, 0, 0};
    vre_buf_add(&b, "<regex \"", 8);
    const unsigned char* s = (const unsigned char*)re->expr.data;
    int64_t n = re->expr.len;
    for (int64_t i = 0; i < n;) {
        int w = 0;
        int32_t r = vre_decode(s + i, n - i, &w);
        char tmp[16];
        if (r == VRE_RUNE_ERROR && w == 1) {
            tmp[0] = '\\'; tmp[1] = 'x'; tmp[2] = hex[s[i] >> 4]; tmp[3] = hex[s[i] & 15];
            vre_buf_add(&b, tmp, 4);
            i += 1;
            continue;
        }
        i += w;
        if (r == '"' || r == '\\') { tmp[0] = '\\'; tmp[1] = (char)r; vre_buf_add(&b, tmp, 2); continue; }
        if (vre_is_print(r)) { int k = vre_encode(r, tmp); vre_buf_add(&b, tmp, k); continue; }
        const char* esc = NULL;
        switch (r) {
        case '\a': esc = "\\a"; break;
        case '\b': esc = "\\b"; break;
        case '\f': esc = "\\f"; break;
        case '\n': esc = "\\n"; break;
        case '\r': esc = "\\r"; break;
        case '\t': esc = "\\t"; break;
        case '\v': esc = "\\v"; break;
        }
        if (esc) { vre_buf_add(&b, esc, 2); continue; }
        int k;
        if (r < ' ' || r == 0x7f) k = snprintf(tmp, sizeof tmp, "\\x%02x", (unsigned)r);
        else if (r < 0x10000) k = snprintf(tmp, sizeof tmp, "\\u%04x", (unsigned)r);
        else k = snprintf(tmp, sizeof tmp, "\\U%08x", (unsigned)r);
        vre_buf_add(&b, tmp, k);
    }
    vre_buf_add(&b, "\">", 2);
    return vre_buf_finish(&b);
}

// Vanta's quoted form of a string (as print shows list elements).
static void vre_quote_into(VReBuf* b, VStr s) {
    static const char hex[] = "0123456789abcdef";
    vre_buf_add(b, "\"", 1);
    for (int64_t i = 0; i < s.len; i++) {
        unsigned char c = (unsigned char)s.data[i];
        char e[4];
        switch (c) {
        case '"': vre_buf_add(b, "\\\"", 2); break;
        case '\\': vre_buf_add(b, "\\\\", 2); break;
        case '\n': vre_buf_add(b, "\\n", 2); break;
        case '\r': vre_buf_add(b, "\\r", 2); break;
        case '\t': vre_buf_add(b, "\\t", 2); break;
        case '\a': vre_buf_add(b, "\\a", 2); break;
        case '\b': vre_buf_add(b, "\\b", 2); break;
        case '\f': vre_buf_add(b, "\\f", 2); break;
        case '\v': vre_buf_add(b, "\\v", 2); break;
        default:
            if (c < 0x20 || c == 0x7f) {
                e[0] = '\\'; e[1] = 'x'; e[2] = hex[c >> 4]; e[3] = hex[c & 15];
                vre_buf_add(b, e, 4);
            } else {
                vre_buf_add(b, (const char*)&s.data[i], 1);
            }
        }
    }
    vre_buf_add(b, "\"", 1);
}
static VStr v_re_quote(VStr s) {
    VReBuf b = {NULL, 0, 0};
    vre_quote_into(&b, s);
    return vre_buf_finish(&b);
}
static VStr v_re_list_str(VVec_str v) {
    VReBuf b = {NULL, 0, 0};
    vre_buf_add(&b, "[", 1);
    for (int64_t i = 0; i < v.len; i++) {
        if (i > 0) vre_buf_add(&b, ", ", 2);
        vre_quote_into(&b, v.data[i]);
    }
    vre_buf_add(&b, "]", 1);
    return vre_buf_finish(&b);
}
`
