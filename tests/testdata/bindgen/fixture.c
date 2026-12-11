/* Implementation of fixture.h for the bindgen end-to-end test. */
#include "fixture.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <ctype.h>

struct vx_counter { int value; };

int32_t vx_add(int32_t a, int32_t b) { return a + b; }
uint8_t vx_low_byte(uint32_t v) { return (uint8_t)(v & 0xff); }
int64_t vx_widen(int16_t v) { return (int64_t)v * 1000000; }
double vx_scale(double v, float by) { return v * by; }
size_t vx_length(const char *s) { return s ? strlen(s) : 0; }
const char *vx_greeting(void) { return "hello from C"; }
char *vx_dup_upper(const char *s) {
    size_t n = strlen(s);
    char *r = malloc(n + 1);
    for (size_t i = 0; i <= n; i++) r[i] = (char)toupper((unsigned char)s[i]);
    return r;
}
void vx_free(void *p) { free(p); }
vx_status vx_counter_new(int start, vx_counter **out) {
    if (start < 0) { *out = NULL; return VX_ERR; }
    *out = malloc(sizeof(vx_counter));
    (*out)->value = start;
    return VX_OK;
}
int vx_counter_next(vx_counter *c) { return c->value++; }
void vx_counter_free(vx_counter *c) { free(c); }
int vx_divmod(int a, int b, int *quot, int *rem) {
    if (b == 0) return VX_ERR;
    *quot = a / b;
    *rem = a % b;
    return VX_OK;
}
enum vx_color vx_next_color(enum vx_color c) { return c == VX_RED ? VX_GREEN : VX_BLUE; }
int vx_sum_bytes(const vx_byte *buf, size_t n) {
    int s = 0;
    for (size_t i = 0; buf && i < n; i++) s += buf[i];
    return s;
}
int vx_each(vx_counter *c, vx_callback cb, void *arg) {
    if (!cb) return c->value;
    cb(arg, c->value);
    return 0;
}
_Bool vx_is_even(long v) { return v % 2 == 0; }
unsigned long long vx_ull(void) { return 18446744073709551615ULL; }
int vx_printf(const char *fmt, ...) { (void)fmt; return 0; }
int vx_vprintf(const char *fmt, va_list ap) { (void)fmt; (void)ap; return 0; }
vx_point vx_origin(void) { vx_point p = {0, 0}; return p; }
double vx_norm(vx_point p) { return p.x + p.y; }
int vx_number_int(union vx_number n) { return n.i; }
long double vx_precise(void) { return 1.0L; }
