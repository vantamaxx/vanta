#include <complex>
#include <cstdlib>
#include <iostream>
static long mandel(std::complex<double> c) {
    std::complex<double> z = 0;
    long it = 0;
    while (it < 200 && std::norm(z) <= 4.0) {
        z = std::complex<double>(z.real() * z.real() - z.imag() * z.imag() + c.real(), 2.0 * z.real() * z.imag() + c.imag());
        it++;
    }
    return it;
}
int main(int argc, char **argv) {
    long w = std::atol(argv[1]), h = std::atol(argv[2]), total = 0;
    for (long py = 0; py < h; py++) {
        double cy = -1.17 + (double)py / h * 2.34;
        for (long px = 0; px < w; px++) total += mandel({-2.07 + (double)px / w * 2.74, cy});
    }
    std::cout << total << "\n";
}
