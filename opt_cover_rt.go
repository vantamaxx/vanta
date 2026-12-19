// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
	"strings"
)

// C runtime for opt_cover.go.

// optCovRedirect is injected right after the runtime header's #includes:
// every write the generated program makes to stdout goes through `stdout`,
// putchar or printf, and those are rerouted to vrt_out_redirect while it is
// set (str() capture, eprint).
const optCovRedirect = `
// ---- output redirection: str() capture and eprint (opt_cover_rt.go) ----
static inline FILE* vrt_real_stdout(void) { return stdout; }
static VRT_COV_TLS FILE* vrt_out_redirect = NULL;
#undef stdout
#define stdout (vrt_out_redirect ? vrt_out_redirect : vrt_real_stdout())
#undef putchar
#define putchar(c) fputc((c), stdout)
#undef printf
#define printf(...) fprintf(stdout, __VA_ARGS__)
#include <strings.h>
static void vrt_conv_fail(const char* s, int64_t n, const char* to);
// Source position ("file:line:col") of the statement being executed, for
// the message of an uncaught error.
static VRT_COV_TLS volatile const char* vrt_pos = NULL;
// Source position of the innermost call whose arguments are being evaluated
// or whose prologue is running. The depth guard copies this into vrt_pos on
// overflow: argument evaluation can overwrite vrt_pos with an inner operator
// span (inline comma assignments in binary expressions), but the interpreter
// reports the call-site span for a stack overflow, so calls record their own
// span here before the callee's depth check can fire. Guarded callees clear
// it on entry so a stale span never outlives the call it was set for.
static VRT_COV_TLS volatile const char* vrt_call_pos = NULL;
// Global lock state for the net/http runtime (opt_rt_net.go): once an HTTP
// server exists, server threads take this lock to run handlers, and every
// blocking call releases it so Vanta code never runs concurrently with a
// handler. The state lives here, before the fiber runtime, because fiber
// switching must release and reacquire it when a fiber parks or resumes
// (a parked fiber that kept the lock deadlocks the handler threads).
static pthread_mutex_t vrt_gil_mu = PTHREAD_MUTEX_INITIALIZER;
static _Thread_local bool vrt_gil_held = false;
static int vrt_gil_on = 0;
static void vrt_report_uncaught(const char* data, int64_t len, const char* kind);
static void vrt_print_str_q_uni(const char* s, int64_t n);
`

// covHeader is the core runtime header with the redirection block injected.
func (g *optCodegen) covHeader() string {
	h := optRuntimeHeader
	const inc = "#include <setjmp.h>\n"
	// A program that never runs Vanta code on two threads keeps the
	// redirection target and the statement position in plain globals (a
	// thread-local costs a call per function on Darwin).
	tls := "#define VRT_COV_TLS\n"
	if g.usesFibers || g.parDefs.Len() > 0 || len(g.emittedGens) > 0 || g.sys != nil || g.ffi != nil && len(g.ffi.used) > 0 {
		tls = "#define VRT_COV_TLS _Thread_local\n"
	}
	if i := strings.Index(h, inc); i >= 0 {
		h = h[:i+len(inc)] + tls + optCovRedirect + h[i+len(inc):]
	}
	// uncaught errors: "file:line:col: message" like the interpreter
	// (the block appears in both vrt_raise and vrt_raise_keep)
	h = strings.ReplaceAll(h, "    fflush(stdout);\n    fprintf(stderr, \"%s%.*s\\n\", uncaught_prefix, (int)msg.len, msg.data);\n    exit(1);", "    vrt_report_uncaught(msg.data, msg.len, uncaught_prefix);\n    exit(1);")
	// int(string): the interpreter's message names the string
	h = strings.Replace(h, `vrt_rt_error("cannot convert string to int");`, `vrt_conv_fail(s.data, s.len, "int");`, 1)
	// quoted strings with non-ASCII bytes follow Go's strconv.Quote
	h = strings.Replace(h, "static void vrt_print_str_q(VStr s) {\n", "static void vrt_print_str_q(VStr s) {\n    for (int64_t k = 0; k < s.len; k++) if ((unsigned char)s.data[k] >= 0x80) { vrt_print_str_q_uni(s.data, s.len); return; }\n", 1)
	// list.sort() returns a sorted copy and leaves the receiver alone
	h = strings.Replace(h, "static inline VVec_i64 v_vec_i64_sort(VVec_i64 v) {\n", "static inline VVec_i64 v_vec_i64_sort(VVec_i64 v) {\n    v = VVec_i64_slice(v, 0, 0, false, false);\n", 1)
	h = strings.Replace(h, "static inline VVec_f64 v_vec_f64_sort(VVec_f64 v) {\n", "static inline VVec_f64 v_vec_f64_sort(VVec_f64 v) {\n    v = VVec_f64_slice(v, 0, 0, false, false);\n", 1)
	return h
}

// covRuntime is emitted after the core runtime header.
func (g *optCodegen) covRuntime(mainBody string) string {
	var b strings.Builder
	b.WriteString(optCovRuntimeC)
	if g.data == nil {
		// No data runtime: the thrown-payload side channel stays empty and
		// the setter vrt_raise calls is a stub (the real one follows the
		// data runtime; see optThrowJSONRuntimeC in opt_codegen.go).
		b.WriteString("\nstatic void vrt_exc_json_str(VStr msg) { (void)msg; }\n")
	}
	b.WriteString(optCovOSRuntimeC)
	b.WriteString("\n// ---- Go strconv.Quote for quoted strings with non-ASCII bytes ----\n")
	uni := g.cov != nil && g.cov.quoteUni
	if !uni {
		for _, code := range []string{mainBody, g.fnDefs.String(), g.copyDefs.String(), g.typeDecls.String(), g.parDefs.String()} {
			if strings.Contains(code, "vrt_print_str_q") || strings.Contains(code, "v_print_vec_str") || strings.Contains(code, "vrt_s2i") || strings.Contains(code, "vrt_s2f") {
				uni = true
				break
			}
		}
	}
	if uni {
		b.WriteString("static const uint32_t vcov_print_ranges[][2] = {\n")
		for _, r := range optGoPrintRanges() {
			fmt.Fprintf(&b, "    {0x%x, 0x%x},\n", r[0], r[1])
		}
		b.WriteString("};\n#define VCOV_NPRINT ((int)(sizeof(vcov_print_ranges) / sizeof(vcov_print_ranges[0])))\n")
	} else {
		b.WriteString("static const uint32_t vcov_print_ranges[1][2] = {{0xa1, 0xa1}};\n#define VCOV_NPRINT 0\n")
	}
	b.WriteString(optCovQuoteC)
	return b.String()
}

// covTrailer is emitted at the very end: the function-name table used to
// print function values.
func (g *optCodegen) covTrailer() string {
	var b strings.Builder
	b.WriteString("\n// ---- function names for printing fn values (opt_cover_rt.go) ----\n")
	var keys []string
	for k := range g.emittedThunks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("static const struct { void* fn; const char* name; } vrt_fn_names[] = {\n")
	for _, k := range keys {
		name := strings.TrimPrefix(k, "fn_")
		fmt.Fprintf(&b, "    {(void*)%s, %s},\n", g.emittedThunks[k], cQuote(name))
	}
	b.WriteString("    {NULL, NULL}\n};\n")
	b.WriteString(`static void vrt_print_fn(void* p) {
    for (int i = 0; vrt_fn_names[i].fn; i++) {
        if (vrt_fn_names[i].fn == p) { fputs("<fn ", stdout); fputs(vrt_fn_names[i].name, stdout); putchar('>'); return; }
    }
    fputs("<fn anonymous>", stdout);
}
`)
	return b.String()
}

const optCovRuntimeC = `
// ==== --opt coverage runtime (opt_cover_rt.go) ====
static void vrt_print_fn(void* p);

// os.join: Go filepath.Join semantics (join with '/', then lexical Clean).
#include <stdarg.h>
static VStr vrt_os_join(int n, ...) {
    if (n <= 0) return v_str_lit("", 0);
    VStr* parts = (VStr*)malloc(sizeof(VStr) * (size_t)n);
    if (!parts) vrt_die("out of memory");
    va_list ap;
    va_start(ap, n);
    size_t total = 1;
    for (int i = 0; i < n; i++) { parts[i] = va_arg(ap, VStr); total += (size_t)parts[i].len + 1; }
    va_end(ap);
    char* buf = (char*)malloc(total);
    if (!buf) vrt_die("out of memory");
    size_t len = 0;
    for (int i = 0; i < n; i++) {
        if (parts[i].len == 0) continue;
        if (len > 0) buf[len++] = '/';
        memcpy(buf + len, parts[i].data, (size_t)parts[i].len);
        len += (size_t)parts[i].len;
    }
    free(parts);
    if (len == 0) { free(buf); return v_str_lit("", 0); }
    int rooted = (buf[0] == '/');
    size_t* offs = (size_t*)malloc(sizeof(size_t) * (len + 2));
    size_t* lens = (size_t*)malloc(sizeof(size_t) * (len + 2));
    if (!offs || !lens) vrt_die("out of memory");
    int sp = 0;
    size_t i = 0;
    while (i < len) {
        while (i < len && buf[i] == '/') i++;
        if (i >= len) break;
        size_t j = i;
        while (j < len && buf[j] != '/') j++;
        size_t sl = j - i;
        if (sl == 1 && buf[i] == '.') {
            // skip
        } else if (sl == 2 && buf[i] == '.' && buf[i + 1] == '.') {
            if (sp > 0 && !(lens[sp - 1] == 2 && buf[offs[sp - 1]] == '.' && buf[offs[sp - 1] + 1] == '.')) {
                sp--;
            } else if (!rooted) {
                offs[sp] = i; lens[sp] = sl; sp++;
            }
        } else {
            offs[sp] = i; lens[sp] = sl; sp++;
        }
        i = j;
    }
    char* out = (char*)malloc(len + 2);
    if (!out) vrt_die("out of memory");
    size_t olen = 0;
    if (rooted) out[olen++] = '/';
    for (int k = 0; k < sp; k++) {
        if (k > 0) out[olen++] = '/';
        memcpy(out + olen, buf + offs[k], lens[k]);
        olen += lens[k];
    }
    free(offs); free(lens); free(buf);
    if (olen == 0) { out[olen++] = rooted ? '/' : '.'; }
    VStr r; r.data = out; r.len = (int64_t)olen;
    return r;
}

// str() of any value: its print code runs into a memory stream.
typedef struct { FILE* f; FILE* saved; char* p; size_t n; } VCap;
static void vrt_capture_begin(VCap* c) {
    c->p = NULL;
    c->n = 0;
    c->f = open_memstream(&c->p, &c->n);
    if (!c->f) vrt_die("out of memory");
    c->saved = vrt_out_redirect;
    vrt_out_redirect = c->f;
}
static VStr vrt_capture_end(VCap* c) {
    vrt_out_redirect = c->saved;
    fclose(c->f);
    char* p = (char*)v_arena_alloc_raw(&v_str_arena, c->n + 1);
    if (c->n > 0) memcpy(p, c->p, c->n);
    p[c->n] = '\0';
    free(c->p);
    return v_str_lit(p, (int64_t)c->n);
}

// Uncaught error report. Errors of operators (indexing, arithmetic), throw
// statements and contracts carry the source position, as on the
// interpreter; errors raised inside builtin functions do not.
static void vrt_report_uncaught(const char* data, int64_t len, const char* kind) {
    fflush(stdout);
    bool pos = vrt_pos != NULL;
    if (kind[0] == '\x01') { pos = false; kind++; }
    const char* k = kind;
    if (strcmp(kind, "runtime error: ") == 0) {
        static const char* const positioned[] = {"list index out of range", "integer overflow", "division by zero", "modulo by zero",
            "string index out of range", "stack overflow", "index out of range", "array index out of range", "negative shift", "called unwrap on none", "match is non-exhaustive", "use after arena free", NULL};
        bool p = false;
        for (int i = 0; positioned[i]; i++) {
            size_t n = strlen(positioned[i]);
            if ((size_t)len >= n && memcmp(data, positioned[i], n) == 0) { p = true; break; }
        }
        if (!p) {
            // "<type> has no field ..." and "cannot call <type>" carry position too.
            const char* needle = "has no field";
            size_t nn = strlen(needle);
            if ((size_t)len >= nn) {
                for (int64_t i = 0; i + (int64_t)nn <= len; i++) {
                    if (memcmp(data + i, needle, nn) == 0) { p = true; break; }
                }
            }
            if (!p && len >= 12 && memcmp(data, "cannot call ", 12) == 0) p = true;
            if (!p && len >= 5 && memcmp(data, "tuple", 5) == 0) p = true;
        }
        pos = pos && p;
        k = "";
    } else if (strcmp(kind, "uncaught exception: ") == 0) {
        k = "thrown: ";
    }
    if (pos) fprintf(stderr, "%s: ", vrt_pos);
    fprintf(stderr, "%s%.*s\n", k, (int)len, data);
}

static VStr vrt_getenv(VStr name) {
    char* n = (char*)malloc((size_t)name.len + 1);
    memcpy(n, name.data, (size_t)name.len);
    n[name.len] = 0;
    const char* v = getenv(n);
    free(n);
    if (!v) return v_str_lit("", 0);
    size_t len = strlen(v);
    char* c = (char*)malloc(len + 1);
    memcpy(c, v, len + 1);
    return v_str_lit(c, (int64_t)len);
}

static void vrt_exit(int64_t code) {
    fflush(stdout);
    fflush(stderr);
    exit((int)code);
}

static void vrt_sleep(double secs) {
    if (!(secs > 0)) return;
#ifdef VRT_FIBERS
    if (vrt_fiber_sleep(secs)) return;
#endif
    struct timespec ts;
    ts.tv_sec = (time_t)secs;
    ts.tv_nsec = (long)((secs - (double)ts.tv_sec) * 1e9);
    while (nanosleep(&ts, &ts) != 0) {}
}

// three-way comparisons for sort / sorted (the interpreter's compareVals)
static inline int vrt_cmp_i64v(int64_t a, int64_t b) { return (a > b) - (a < b); }
static inline int vrt_cmp_f64v(double a, double b) { return (a > b) - (a < b); }
static inline int vrt_cmp_strv(VStr a, VStr b) { int r = v_str_cmp(a, b); return (r > 0) - (r < 0); }
static inline int vrt_cmp_boolv(uint8_t a, uint8_t b) { return (a != 0) - (b != 0); }
static int vrt_cmp_i64v_q(const void* a, const void* b) { return vrt_cmp_i64v(*(const int64_t*)a, *(const int64_t*)b); }
static int vrt_cmp_f64v_q(const void* a, const void* b) { return vrt_cmp_f64v(*(const double*)a, *(const double*)b); }
static int vrt_cmp_strv_q(const void* a, const void* b) { return vrt_cmp_strv(*(const VStr*)a, *(const VStr*)b); }
static int vrt_cmp_boolv_q(const void* a, const void* b) { return vrt_cmp_boolv(*(const uint8_t*)a, *(const uint8_t*)b); }

// stable merge sort (the interpreter sorts with sort.SliceStable)
static void vrt_msort_rec(char* a, char* tmp, int64_t n, size_t sz, int (*cmp)(const void*, const void*)) {
    if (n < 2) return;
    if (n <= 12) {
        for (int64_t i = 1; i < n; i++) {
            memcpy(tmp, a + (size_t)i * sz, sz);
            int64_t j = i;
            while (j > 0 && cmp(a + (size_t)(j - 1) * sz, tmp) > 0) { memcpy(a + (size_t)j * sz, a + (size_t)(j - 1) * sz, sz); j--; }
            memcpy(a + (size_t)j * sz, tmp, sz);
        }
        return;
    }
    int64_t h = n / 2;
    vrt_msort_rec(a, tmp, h, sz, cmp);
    vrt_msort_rec(a + (size_t)h * sz, tmp, n - h, sz, cmp);
    if (cmp(a + (size_t)(h - 1) * sz, a + (size_t)h * sz) <= 0) return;
    memcpy(tmp, a, (size_t)n * sz);
    int64_t i = 0, j = h, k = 0;
    while (i < h && j < n) {
        if (cmp(tmp + (size_t)j * sz, tmp + (size_t)i * sz) < 0) { memcpy(a + (size_t)k * sz, tmp + (size_t)j * sz, sz); j++; }
        else { memcpy(a + (size_t)k * sz, tmp + (size_t)i * sz, sz); i++; }
        k++;
    }
    while (i < h) { memcpy(a + (size_t)k * sz, tmp + (size_t)i * sz, sz); i++; k++; }
    while (j < n) { memcpy(a + (size_t)k * sz, tmp + (size_t)j * sz, sz); j++; k++; }
}
static void vrt_msort(void* data, int64_t n, size_t sz, int (*cmp)(const void*, const void*)) {
    if (n < 2) return;
    char* tmp = (char*)malloc((size_t)n * sz);
    if (!tmp) vrt_die("out of memory");
    vrt_msort_rec((char*)data, tmp, n, sz, cmp);
    free(tmp);
}
// vrt_msort specialised to doubles: the same algorithm step for step (so
// the same order, including -0.0/0.0 and NaN placement), with the
// comparison inlined instead of called through a pointer.
static void vrt_msort_f64_rec(double* a, double* tmp, int64_t n) {
    if (n < 2) return;
    if (n <= 12) {
        for (int64_t i = 1; i < n; i++) {
            double x = a[i];
            int64_t j = i;
            while (j > 0 && vrt_cmp_f64v(a[j - 1], x) > 0) { a[j] = a[j - 1]; j--; }
            a[j] = x;
        }
        return;
    }
    int64_t h = n / 2;
    vrt_msort_f64_rec(a, tmp, h);
    vrt_msort_f64_rec(a + h, tmp, n - h);
    if (vrt_cmp_f64v(a[h - 1], a[h]) <= 0) return;
    memcpy(tmp, a, (size_t)n * sizeof(double));
    int64_t i = 0, j = h, k = 0;
    while (i < h && j < n) {
        if (vrt_cmp_f64v(tmp[j], tmp[i]) < 0) a[k++] = tmp[j++];
        else a[k++] = tmp[i++];
    }
    while (i < h) a[k++] = tmp[i++];
    while (j < n) a[k++] = tmp[j++];
}
static void vrt_msort_f64(double* data, int64_t n) {
    if (n < 2) return;
    double* tmp = (double*)malloc((size_t)n * sizeof(double));
    if (!tmp) vrt_die("out of memory");
    vrt_msort_f64_rec(data, tmp, n);
    free(tmp);
}
`

// optCovQuoteC: Go's strconv.Quote (quoted strings in printed lists, maps,
// structs and conversion error messages) and float(string).
const optCovQuoteC = `
static bool vcov_is_print(int32_t r) {
    if (r < 0x80) return r >= 0x20 && r < 0x7F;
    int lo = 0, hi = VCOV_NPRINT - 1;
    uint32_t u = (uint32_t)r;
    while (lo <= hi) {
        int mid = lo + (hi - lo) / 2;
        if (u < vcov_print_ranges[mid][0]) hi = mid - 1;
        else if (u > vcov_print_ranges[mid][1]) lo = mid + 1;
        else return true;
    }
    return false;
}
// Go utf8.DecodeRune (invalid -> U+FFFD width 1)
static int32_t vcov_rune(const unsigned char* s, int64_t n, int* size) {
    unsigned char c0 = s[0];
    if (c0 < 0x80) { *size = 1; return c0; }
    if (c0 < 0xC2 || c0 > 0xF4) { *size = 1; return 0xFFFD; }
    unsigned char lo = 0x80, hi = 0xBF;
    int sz;
    if (c0 < 0xE0) sz = 2;
    else if (c0 < 0xF0) { sz = 3; if (c0 == 0xE0) lo = 0xA0; else if (c0 == 0xED) hi = 0x9F; }
    else { sz = 4; if (c0 == 0xF0) lo = 0x90; else if (c0 == 0xF4) hi = 0x8F; }
    if (n < sz) { *size = 1; return 0xFFFD; }
    if (s[1] < lo || s[1] > hi) { *size = 1; return 0xFFFD; }
    if (sz == 2) { *size = 2; return ((int32_t)(c0 & 0x1F) << 6) | (s[1] & 0x3F); }
    if (s[2] < 0x80 || s[2] > 0xBF) { *size = 1; return 0xFFFD; }
    if (sz == 3) { *size = 3; return ((int32_t)(c0 & 0x0F) << 12) | ((int32_t)(s[1] & 0x3F) << 6) | (s[2] & 0x3F); }
    if (s[3] < 0x80 || s[3] > 0xBF) { *size = 1; return 0xFFFD; }
    *size = 4;
    return ((int32_t)(c0 & 0x07) << 18) | ((int32_t)(s[1] & 0x3F) << 12) | ((int32_t)(s[2] & 0x3F) << 6) | (s[3] & 0x3F);
}
static void vcov_quote_to(FILE* f, const char* data, int64_t n) {
    static const char hx[] = "0123456789abcdef";
    const unsigned char* s = (const unsigned char*)data;
    fputc('"', f);
    int64_t i = 0;
    while (i < n) {
        int sz = 1;
        int32_t r = s[i];
        if (r >= 0x80) r = vcov_rune(s + i, n - i, &sz);
        if (sz == 1 && r == 0xFFFD) {
            fputc('\\', f); fputc('x', f); fputc(hx[s[i] >> 4], f); fputc(hx[s[i] & 0xF], f);
            i++;
            continue;
        }
        if (r == '"' || r == '\\') { fputc('\\', f); fputc((int)r, f); }
        else if (vcov_is_print(r)) fwrite(s + i, 1, (size_t)sz, f);
        else {
            switch (r) {
            case '\a': fputs("\\a", f); break;
            case '\b': fputs("\\b", f); break;
            case '\f': fputs("\\f", f); break;
            case '\n': fputs("\\n", f); break;
            case '\r': fputs("\\r", f); break;
            case '\t': fputs("\\t", f); break;
            case '\v': fputs("\\v", f); break;
            default:
                if (r < ' ' || r == 0x7F) { fputs("\\x", f); fputc(hx[(r >> 4) & 0xF], f); fputc(hx[r & 0xF], f); }
                else if (r < 0x10000) { fputs("\\u", f); for (int k = 12; k >= 0; k -= 4) fputc(hx[(r >> k) & 0xF], f); }
                else { fputs("\\U", f); for (int k = 28; k >= 0; k -= 4) fputc(hx[(r >> k) & 0xF], f); }
            }
        }
        i += sz;
    }
    fputc('"', f);
}
static void vrt_print_str_q_uni(const char* s, int64_t n) { vcov_quote_to(stdout, s, n); }

// "cannot convert \"x\" to int" (the interpreter quotes with %q)
__attribute__((noinline, cold, noreturn))
static void vrt_conv_fail(const char* s, int64_t n, const char* to) {
    char* p = NULL;
    size_t len = 0;
    FILE* f = open_memstream(&p, &len);
    if (!f) vrt_die("out of memory");
    fputs("cannot convert ", f);
    vcov_quote_to(f, s, n);
    fprintf(f, " to %s", to);
    fclose(f);
    char* m = (char*)v_arena_alloc_raw(&v_str_arena, len + 1);
    memcpy(m, p, len);
    m[len] = '\0';
    free(p);
    vrt_raise(v_str_lit(m, (int64_t)len), "runtime error: ");
}

// float(string): Go's strconv.ParseFloat(strings.TrimSpace(s), 64)
static bool vcov_is_space(unsigned char c) { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'; }
static double vrt_s2f(VStr s) {
    const char* p = s.data;
    int64_t n = s.len;
    while (n > 0 && vcov_is_space((unsigned char)*p)) { p++; n--; }
    while (n > 0 && vcov_is_space((unsigned char)p[n - 1])) n--;
    if (n == 0 || n > 400) vrt_conv_fail(s.data, s.len, "float");
    char buf[512];
    memcpy(buf, p, (size_t)n);
    buf[n] = '\0';
    // Go's grammar: [+-] (digits [. digits] | . digits) [e [+-] digits] | inf | infinity | nan
    int64_t i = 0;
    if (buf[i] == '+' || buf[i] == '-') i++;
    const char* rest = buf + i;
    bool special = false;
    if (rest[0] == 'i' || rest[0] == 'I' || rest[0] == 'n' || rest[0] == 'N') {
        if (strcasecmp(rest, "inf") == 0 || strcasecmp(rest, "infinity") == 0) special = true;
        else if (strcasecmp(rest, "nan") == 0 && i == 0) special = true;
    }
    if (!special) {
        bool hex = rest[0] == '0' && (rest[1] == 'x' || rest[1] == 'X');
        int64_t digits = 0;
        if (hex) {
            i += 2;
            bool sawp = false;
            for (; buf[i]; i++) {
                char c = buf[i];
                if (isxdigit((unsigned char)c)) digits++;
                else if (c == '.') {}
                else if ((c == 'p' || c == 'P') && digits > 0) { sawp = true; i++; if (buf[i] == '+' || buf[i] == '-') i++; if (!isdigit((unsigned char)buf[i])) vrt_conv_fail(s.data, s.len, "float"); while (isdigit((unsigned char)buf[i])) i++; break; }
                else vrt_conv_fail(s.data, s.len, "float");
            }
            if (!sawp || buf[i]) vrt_conv_fail(s.data, s.len, "float");
        } else {
            bool dot = false;
            for (; buf[i]; i++) {
                char c = buf[i];
                if (c >= '0' && c <= '9') digits++;
                else if (c == '.' && !dot) dot = true;
                else break;
            }
            if (digits == 0) vrt_conv_fail(s.data, s.len, "float");
            if (buf[i] == 'e' || buf[i] == 'E') {
                i++;
                if (buf[i] == '+' || buf[i] == '-') i++;
                if (!(buf[i] >= '0' && buf[i] <= '9')) vrt_conv_fail(s.data, s.len, "float");
                while (buf[i] >= '0' && buf[i] <= '9') i++;
            }
            if (buf[i]) vrt_conv_fail(s.data, s.len, "float");
            // Exact fast path (Clinger): at most 15 significant digits and
            // a power of ten within 10^±22 are both exact doubles, so one
            // IEEE multiply or divide is correctly rounded, as strtod and
            // Go's ParseFloat are.
            static const double vcov_p10[] = {1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11,
                                              1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19, 1e20, 1e21, 1e22};
            int64_t j = 0;
            bool neg = buf[0] == '-';
            if (buf[0] == '+' || buf[0] == '-') j++;
            uint64_t m = 0;
            int nd = 0;
            int64_t e10 = 0;
            bool seen_dot = false, fast = true;
            for (; buf[j] && buf[j] != 'e' && buf[j] != 'E'; j++) {
                char c = buf[j];
                if (c == '.') { seen_dot = true; continue; }
                if (seen_dot) e10--;
                if (m == 0 && c == '0') continue;
                if (++nd > 15) { fast = false; break; }
                m = m * 10 + (uint64_t)(c - '0');
            }
            if (fast && buf[j]) {
                j++;
                bool eneg = buf[j] == '-';
                if (buf[j] == '+' || buf[j] == '-') j++;
                int64_t ev = 0;
                for (; buf[j]; j++) { if (ev < 100000) ev = ev * 10 + (buf[j] - '0'); }
                e10 += eneg ? -ev : ev;
            }
            if (fast && (m == 0 || (e10 >= -22 && e10 <= 22))) {
                double d = (double)m;
                if (m != 0) d = e10 < 0 ? d / vcov_p10[-e10] : d * vcov_p10[e10];
                return neg ? -d : d;
            }
        }
    }
    double d = strtod(buf, NULL);
    if (!special && (d == __builtin_huge_val() || d == -__builtin_huge_val())) vrt_conv_fail(s.data, s.len, "float");
    return d;
}
`

// covCType maps the static types the core cannot lower.
func (g *optCodegen) covCType(t *VType, span Span) string {
	switch t.Kind {
	case "set":
		return g.covSetCType(t, span)
	case "iface":
		return g.ifaceCType(t, span)
	}
	return ""
}

// covStmtPos records the source position of a statement for uncaught error
// messages: a store of a constant pointer to a thread-local, emitted only for
// statements that can raise a positioned error. The position is that of the
// expression most likely to fail (an index, a division, a call, integer
// arithmetic), which is where the interpreter reports it.
func (g *optCodegen) covStmtPos(st Stmt) {
	if g.opts.Freestanding {
		return
	}
	var es []Expr
	switch d := st.(type) {
	case *ThrowStmt:
		g.emit("    " + g.covPosSet(d.GetSpan()))
		return
	case *ExprStmt:
		if ie, ok := d.Expr.(*IfExpr); ok {
			es = []Expr{ie.Cond}
		} else {
			es = []Expr{d.Expr}
		}
	case *LetStmt:
		es = []Expr{d.Value}
	case *LetTupleStmt:
		es = []Expr{d.Value}
	case *ReturnStmt:
		es = []Expr{d.Value}
	case *WhileStmt:
		es = []Expr{d.Cond}
	case *ForStmt:
		es = []Expr{d.Iter}
	default:
		return
	}
	best, bestRank := Span{}, 0
	var walk func(e Expr)
	walk = func(e Expr) {
		if e == nil {
			return
		}
		rank := 0
		switch x := e.(type) {
		case *IndexExpr:
			walk(x.Obj)
			walk(x.Index)
			rank = 4
		case *SliceExpr:
			walk(x.Obj)
			walk(x.Lo)
			walk(x.Hi)
		case *BinaryExpr:
			walk(x.Left)
			walk(x.Right)
			switch x.Op {
			case "/", "%":
				if t := g.typeOf(x); t != nil && t.Kind == "int" {
					rank = 3
				}
			case "+", "-", "*", "**", "<<":
				if t := g.typeOf(x); t != nil && t.Kind == "int" {
					rank = 1
				}
			}
		case *UnaryExpr:
			walk(x.Expr)
			if x.Op == "-" {
				if t := g.typeOf(x); t != nil && t.Kind == "int" {
					rank = 1
				}
			}
		case *CallExpr:
			if fe, ok := x.Fn.(*FieldExpr); ok {
				walk(fe.Obj)
			}
			for _, a := range x.Args {
				walk(a)
			}
			if ve, ok := x.Fn.(*VarExpr); ok {
				if v := g.lookupVar(ve.Name); v != nil && v.isDirectFn || g.genericFns[ve.Name] != nil {
					rank = 2
				}
			} else if _, ok := x.Fn.(*FieldExpr); ok {
				rank = 2
			}
		case *FieldExpr:
			walk(x.Obj)
		case *AssignExpr:
			walk(x.Target)
			walk(x.Value)
			if x.Op != "=" {
				if t := g.typeOf(x.Target); t != nil && t.Kind == "int" && rank < 1 {
					rank = 1
					if x.Op == "/=" || x.Op == "%=" {
						rank = 3
					}
				}
			}
		case *ListLit:
			for _, el := range x.Elems {
				walk(el)
			}
		case *TupleLit:
			for _, el := range x.Elems {
				walk(el)
			}
		case *DictLit:
			for i := range x.Keys {
				walk(x.Keys[i])
				walk(x.Values[i])
			}
		case *TryPropExpr:
			walk(x.Expr)
		case *MatchExpr:
			walk(x.Scr)
		}
		if rank > bestRank {
			best, bestRank = e.GetSpan(), rank
		}
	}
	for _, e := range es {
		walk(e)
	}
	if bestRank == 0 || best.Line <= 0 {
		return
	}
	g.emit("    " + g.covPosSet(best))
}

// covPosSet is the C statement that records span as the current position.
func (g *optCodegen) covPosSet(span Span) string {
	if g.opts.Freestanding || span.Line <= 0 {
		return ""
	}
	return fmt.Sprintf("vrt_pos = %s; ", cQuote(span.String()))
}

// covCallPosSet is the C statement that records span as the innermost call
// site (see vrt_call_pos in the runtime).
func (g *optCodegen) covCallPosSet(span Span) string {
	if g.opts.Freestanding || span.Line <= 0 {
		return ""
	}
	return fmt.Sprintf("vrt_call_pos = %s; ", cQuote(span.String()))
}

// covIsUserCall reports whether a call expression invokes a user function
// (a direct or generic function, a struct/enum method or module function, or
// a function-valued expression), whose callee may carry the depth guard.
func (g *optCodegen) covIsUserCall(ex *CallExpr) bool {
	switch fn := ex.Fn.(type) {
	case *VarExpr:
		if v := g.lookupVar(fn.Name); v != nil && v.isDirectFn {
			return true
		}
		if g.genericFns[fn.Name] != nil {
			return true
		}
		if v := g.lookupVar(fn.Name); v != nil && v.isMod != "" {
			return true
		}
		// A variable holding a function value (lambda variable).
		if ft := g.typeOf(ex.Fn); ft != nil && ft.Kind == "fn" {
			return true
		}
	case *FieldExpr:
		if ve, ok := fn.Obj.(*VarExpr); ok {
			if v := g.lookupVar(ve.Name); v != nil && v.isMod != "" {
				return true
			}
		}
		if ot := g.refAwareType(fn.Obj); ot != nil && (ot.Kind == "struct" || ot.Kind == "enum") {
			return true
		}
	default:
		if ft := g.typeOf(ex.Fn); ft != nil && ft.Kind == "fn" {
			return true
		}
	}
	return false
}

// covCallPosWrap wraps a user-function call expression so the call-site span
// is recorded in vrt_call_pos before any argument is evaluated; the callee's
// depth guard then reports this span on overflow, matching the interpreter
// (which passes the call span explicitly), instead of whichever inner
// operator span argument evaluation last wrote to vrt_pos.
func (g *optCodegen) covCallPosWrap(code string, span Span) string {
	if g.opts.Freestanding || span.Line <= 0 || code == "" {
		return code
	}
	return fmt.Sprintf("((vrt_call_pos = %s, 0), (%s))", cQuote(span.String()), code)
}

// os path helpers mirroring Go's filepath.Base/Dir/Ext and os.Stat checks.
const optCovOSRuntimeC = `
#include <sys/stat.h>
#include <unistd.h>
#include <dirent.h>
#include <errno.h>
static VStr vrt_os_slice(VStr s, int64_t a, int64_t b) {
    VStr r; r.data = s.data + a; r.len = b - a; return r;
}
static VStr vrt_os_basename(VStr p) {
    if (p.len == 0) return v_str_lit(".", 1);
    int64_t end = p.len;
    while (end > 0 && p.data[end - 1] == '/') end--;
    if (end == 0) return v_str_lit("/", 1);
    int64_t i = end;
    while (i > 0 && p.data[i - 1] != '/') i--;
    return vrt_os_slice(p, i, end);
}
static VStr vrt_os_dirname(VStr p) {
    VStr d = vrt_os_join(1, p);
    int64_t i = d.len;
    while (i > 0 && d.data[i - 1] != '/') i--;
    if (i == 0) return v_str_lit(".", 1);
    if (i == 1) return v_str_lit("/", 1);
    VStr dir = vrt_os_slice(d, 0, i - 1);
    if (dir.len == 0) return v_str_lit(".", 1);
    return vrt_os_join(1, dir);
}
static VStr vrt_os_extname(VStr p) {
    for (int64_t i = p.len - 1; i >= 0; i--) {
        if (p.data[i] == '/') break;
        if (p.data[i] == '.') return vrt_os_slice(p, i, p.len);
    }
    return v_str_lit("", 0);
}
static bool vrt_os_exists(VStr p) {
    char* tmp = (char*)malloc((size_t)p.len + 1);
    if (!tmp) vrt_die("out of memory");
    memcpy(tmp, p.data, (size_t)p.len); tmp[p.len] = 0;
    struct stat st;
    int ok = stat(tmp, &st) == 0;
    free(tmp);
    return ok != 0;
}
// Lowercases strerror's first letter (Go syscall error strings are
// lowercase) into buf: "<op> <path>: no such file or directory".
static void vrt_os_err(char* buf, size_t bufsz, const char* op, const char* path, int e) {
    const char* rs = strerror(e);
    char fb[128];
    size_t rl = strlen(rs);
    if (rl >= sizeof fb) rl = sizeof fb - 1;
    memcpy(fb, rs, rl); fb[rl] = 0;
    if (rl && fb[0] >= 'A' && fb[0] <= 'Z') fb[0] = (char)(fb[0] - 'A' + 'a');
    snprintf(buf, bufsz, "%s %s: %s", op, path, fb);
}
static bool vrt_os_rename(VStr o, VStr n) {
    char* ot = (char*)malloc((size_t)o.len + 1);
    char* nt = (char*)malloc((size_t)n.len + 1);
    if (!ot || !nt) vrt_die("out of memory");
    memcpy(ot, o.data, (size_t)o.len); ot[o.len] = 0;
    memcpy(nt, n.data, (size_t)n.len); nt[n.len] = 0;
    if (rename(ot, nt) != 0) {
        int e = errno;
        char* buf = (char*)malloc((size_t)o.len + (size_t)n.len + 160);
        if (!buf) vrt_die("out of memory");
        const char* rs = strerror(e);
        char fb[128];
        size_t rl = strlen(rs);
        if (rl >= sizeof fb) rl = sizeof fb - 1;
        memcpy(fb, rs, rl); fb[rl] = 0;
        if (rl && fb[0] >= 'A' && fb[0] <= 'Z') fb[0] = (char)(fb[0] - 'A' + 'a');
        snprintf(buf, (size_t)o.len + (size_t)n.len + 160, "os.rename: rename %s %s: %s", ot, nt, fb);
        vrt_rt_error(buf);
    }
    free(ot);
    free(nt);
    return true;
}
static bool vrt_os_is_dir(VStr p) {
    char* tmp = (char*)malloc((size_t)p.len + 1);
    if (!tmp) vrt_die("out of memory");
    memcpy(tmp, p.data, (size_t)p.len); tmp[p.len] = 0;
    struct stat st;
    int ok = stat(tmp, &st) == 0 && S_ISDIR(st.st_mode);
    free(tmp);
    return ok != 0;
}
static VStr vrt_os_cwd(void) {
    char buf[4096];
    if (!getcwd(buf, sizeof(buf))) vrt_die("cannot get cwd");
    return v_str_lit(buf, (int64_t)strlen(buf));
}
static int vrt_os_walk_cmp(const void* a, const void* b) {
    const VStr* x = (const VStr*)a;
    const VStr* y = (const VStr*)b;
    int64_t m = x->len < y->len ? x->len : y->len;
    int r = m > 0 ? memcmp(x->data, y->data, (size_t)m) : 0;
    if (r != 0) return r;
    return (x->len > y->len) - (x->len < y->len);
}
static void vrt_os_walk_into(const char* fsdir, VStr rel, VVec_str* out) {
    DIR* d = opendir(fsdir);
    if (!d) {
        int e = errno;
        char* buf = (char*)malloc(strlen(fsdir) + 160);
        if (!buf) vrt_die("out of memory");
        vrt_os_err(buf, strlen(fsdir) + 160, "os.walk: open", fsdir, e);
        vrt_rt_error(buf);
    }
    struct dirent* e;
    while ((e = readdir(d)) != NULL) {
        const char* name = e->d_name;
        if (strcmp(name, ".") == 0 || strcmp(name, "..") == 0) continue;
        int64_t nlen = (int64_t)strlen(name);
        VStr childrel;
        {
            int64_t tot = rel.len > 0 ? rel.len + 1 + nlen : nlen;
            char* p = (char*)v_arena_alloc_raw(&v_str_arena, (size_t)tot + 1);
            int64_t oi = 0;
            if (rel.len > 0) { memcpy(p, rel.data, (size_t)rel.len); oi = rel.len; p[oi++] = '/'; }
            memcpy(p + oi, name, (size_t)nlen);
            p[tot] = '\0';
            childrel = v_str_lit(p, tot);
        }
        VVec_str_push(out, childrel);
        {
            size_t fl = strlen(fsdir) + 1 + strlen(name) + 1;
            char* full = (char*)malloc(fl);
            if (!full) vrt_die("out of memory");
            snprintf(full, fl, "%s/%s", fsdir, name);
            struct stat st;
            if (lstat(full, &st) == 0 && S_ISDIR(st.st_mode)) {
                vrt_os_walk_into(full, childrel, out);
            }
            free(full);
        }
    }
    closedir(d);
}
// Recursive relative paths under root (sorted). Like filepath.WalkDir:
// the root itself is not listed, symlinks are not followed, and a
// non-directory root yields an empty list. A missing root errors like
// Go's WalkDir ("lstat <path>: ...").
static VVec_str vrt_os_walk(VStr root) {
    char* tmp = (char*)malloc((size_t)root.len + 1);
    if (!tmp) vrt_die("out of memory");
    memcpy(tmp, root.data, (size_t)root.len); tmp[root.len] = 0;
    struct stat st;
    if (lstat(tmp, &st) != 0) {
        int e = errno;
        char* buf = (char*)malloc((size_t)root.len + 160);
        if (!buf) vrt_die("out of memory");
        vrt_os_err(buf, (size_t)root.len + 160, "os.walk: lstat", tmp, e);
        vrt_rt_error(buf);
    }
    VVec_str out = VVec_str_new();
    if (S_ISDIR(st.st_mode)) {
        VStr empty = v_str_lit("", 0);
        // Trailing slashes on the root only affect fs joins, handled by
        // the "%s/%s" join (a double slash is harmless to the OS).
        vrt_os_walk_into(tmp, empty, &out);
    }
    if (out.len > 1) qsort(out.data, (size_t)out.len, sizeof(VStr), vrt_os_walk_cmp);
    free(tmp);
    return out;
}
`
