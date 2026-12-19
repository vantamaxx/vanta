#include <stdio.h>
#include <stdlib.h>
static long mandel(double cx, double cy) {
    double zx = 0, zy = 0;
    long it = 0;
    while (it < 200 && zx * zx + zy * zy <= 4.0) {
        double nx = zx * zx - zy * zy + cx;
        zy = 2.0 * zx * zy + cy;
        zx = nx;
        it++;
    }
    return it;
}
int main(int argc, char **argv) {
    long w = atol(argv[1]), h = atol(argv[2]), total = 0;
    for (long py = 0; py < h; py++) {
        double cy = -1.17 + (double)py / h * 2.34;
        for (long px = 0; px < w; px++) total += mandel(-2.07 + (double)px / w * 2.74, cy);
    }
    printf("%ld\n", total);
    return 0;
}
