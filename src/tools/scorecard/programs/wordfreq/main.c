#include <stdio.h>
#include <stdlib.h>
#include <string.h>
/* Open-addressing hash table over words borrowed from the file buffer. */
typedef struct { const char *w; size_t len; long n; } slot;
static slot *t;
static size_t cap = 1 << 16, used;
static size_t hash(const char *s, size_t n) {
    size_t h = 1469598103934665603UL;
    for (size_t i = 0; i < n; i++) h = (h ^ (unsigned char)s[i]) * 1099511628211UL;
    return h;
}
static void grow(void) {
    size_t ncap = cap * 2;
    slot *nt = calloc(ncap, sizeof(slot));
    for (size_t k = 0; k < cap; k++)
        if (t[k].w) {
            size_t g = hash(t[k].w, t[k].len) & (ncap - 1);
            while (nt[g].w) g = (g + 1) & (ncap - 1);
            nt[g] = t[k];
        }
    free(t);
    t = nt;
    cap = ncap;
}
static int less(const char *a, size_t al, const char *b, size_t bl) {
    int c = memcmp(a, b, al < bl ? al : bl);
    return c < 0 || (c == 0 && al < bl);
}
int main(int argc, char **argv) {
    FILE *f = fopen(argv[1], "rb");
    fseek(f, 0, SEEK_END);
    long size = ftell(f);
    fseek(f, 0, SEEK_SET);
    char *buf = malloc(size);
    if (fread(buf, 1, size, f) != (size_t)size) return 1;
    fclose(f);
    t = calloc(cap, sizeof(slot));
    long total = 0;
    for (long i = 0; i < size;) {
        while (i < size && (buf[i] == ' ' || buf[i] == '\n')) i++;
        long j = i;
        while (j < size && buf[j] != ' ' && buf[j] != '\n') j++;
        if (j > i) {
            size_t len = j - i, h = hash(buf + i, len) & (cap - 1);
            while (t[h].w && !(t[h].len == len && memcmp(t[h].w, buf + i, len) == 0)) h = (h + 1) & (cap - 1);
            if (!t[h].w) { t[h].w = buf + i; t[h].len = len; used++; }
            t[h].n++;
            total++;
            if (used * 2 > cap) grow();
        }
        i = j;
    }
    const char *best = NULL;
    size_t best_len = 0;
    long best_n = 0;
    for (size_t k = 0; k < cap; k++)
        if (t[k].w && (t[k].n > best_n || (t[k].n == best_n && less(t[k].w, t[k].len, best, best_len)))) {
            best = t[k].w; best_len = t[k].len; best_n = t[k].n;
        }
    printf("%ld %zu %.*s %ld\n", total, used, (int)best_len, best, best_n);
    return 0;
}
