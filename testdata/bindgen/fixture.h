/* Fixture for vanta bindgen tests: a small C library API that exercises the
 * declaration forms bindgen maps or skips. Implemented by fixture.c. */
#ifndef VX_FIXTURE_H
#define VX_FIXTURE_H

#include <stddef.h>
#include <stdint.h>
#include <stdarg.h>

#define VX_VERSION "1.2.3"
#define VX_OK 0
#define VX_ERR (-1)
#define VX_FLAG_A 0x01
#define VX_FLAG_B (VX_FLAG_A << 1)
#define VX_FLAGS (VX_FLAG_A | VX_FLAG_B | 0x10u)
#define VX_BIG 4000000000LL
#define VX_CHAR 'A'
#define VX_PTR ((void *)0)
#define VX_MAX(a, b) ((a) > (b) ? (a) : (b))

typedef struct vx_counter vx_counter;      /* opaque handle */
typedef struct vx_point { int x, y; } vx_point;
typedef int vx_status;
typedef unsigned char vx_byte;
typedef void (*vx_callback)(void *arg, int value);

enum vx_color { VX_RED, VX_GREEN = 5, VX_BLUE };

union vx_number { int i; double d; };

struct vx_bits { unsigned flag : 1; unsigned rest : 7; };

/* functions bindgen maps */
int32_t vx_add(int32_t a, int32_t b);
uint8_t vx_low_byte(uint32_t v);
int64_t vx_widen(int16_t v);
double vx_scale(double v, float by);
size_t vx_length(const char *s);
const char *vx_greeting(void);
char *vx_dup_upper(const char *s);
void vx_free(void *p);
vx_status vx_counter_new(int start, vx_counter **out);
int vx_counter_next(vx_counter *c);
void vx_counter_free(vx_counter *c);
int vx_divmod(int a, int b, int *quot, int *rem);
enum vx_color vx_next_color(enum vx_color c);
int vx_sum_bytes(const vx_byte *buf, size_t n);
int vx_each(vx_counter *c, vx_callback cb, void *arg);
_Bool vx_is_even(long v);
unsigned long long vx_ull(void);

/* functions bindgen skips */
int vx_printf(const char *fmt, ...);
int vx_vprintf(const char *fmt, va_list ap);
vx_point vx_origin(void);
double vx_norm(vx_point p);
int vx_number_int(union vx_number n);
long double vx_precise(void);

static inline int vx_inline_helper(int a) { return a + 1; }

#endif
