#include <stdio.h>
#include <stdlib.h>
static int cmp(const void *a, const void *b) {
    long x = *(const long *)a, y = *(const long *)b;
    return (x > y) - (x < y);
}
int main(int argc, char **argv) {
    long n = atol(argv[1]);
    long *xs = malloc(n * sizeof(long));
    long x = 42;
    for (long i = 0; i < n; i++) { x = x * 48271 % 2147483647; xs[i] = x; }
    qsort(xs, n, sizeof(long), cmp);
    printf("%ld %ld %ld %ld\n", xs[0], xs[n / 4], xs[n / 2], xs[n - 1]);
    free(xs);
    return 0;
}
