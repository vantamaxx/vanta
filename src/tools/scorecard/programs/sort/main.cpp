#include <algorithm>
#include <cstdlib>
#include <iostream>
#include <vector>
int main(int argc, char **argv) {
    long n = std::atol(argv[1]);
    std::vector<long> xs;
    xs.reserve(n);
    long x = 42;
    for (long i = 0; i < n; i++) { x = x * 48271 % 2147483647; xs.push_back(x); }
    std::sort(xs.begin(), xs.end());
    std::cout << xs[0] << " " << xs[n / 4] << " " << xs[n / 2] << " " << xs[n - 1] << "\n";
}
