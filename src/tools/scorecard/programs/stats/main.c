#include <math.h>
#include <stdio.h>
#include <stdlib.h>
int main(int argc, char **argv) {
    FILE *f = fopen(argv[1], "r");
    size_t cap = 1 << 20, n = 0;
    double *xs = malloc(cap * sizeof(double)), *ys = malloc(cap * sizeof(double));
    char line[256];
    if (!fgets(line, sizeof line, f)) return 1; /* header */
    double x, y;
    while (fscanf(f, "%lf,%lf", &x, &y) == 2) {
        if (n == cap) { cap *= 2; xs = realloc(xs, cap * sizeof(double)); ys = realloc(ys, cap * sizeof(double)); }
        xs[n] = x; ys[n] = y; n++;
    }
    fclose(f);
    double mx = 0, my = 0;
    for (size_t i = 0; i < n; i++) { mx += xs[i]; my += ys[i]; }
    mx /= n; my /= n;
    double sxx = 0, sxy = 0, syy = 0;
    for (size_t i = 0; i < n; i++) {
        double dx = xs[i] - mx, dy = ys[i] - my;
        sxx += dx * dx; sxy += dx * dy; syy += dy * dy;
    }
    printf("%zu %.0f %.0f %.0f\n", n, floor(mx * 1e6 + 0.5), floor(sqrt(syy / (n - 1)) * 1e6 + 0.5), floor(sxy / sxx * 1e6 + 0.5));
    return 0;
}
