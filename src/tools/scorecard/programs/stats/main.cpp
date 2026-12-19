#include <cmath>
#include <cstdio>
#include <fstream>
#include <iostream>
#include <string>
#include <vector>
int main(int argc, char **argv) {
    std::ifstream in(argv[1]);
    std::string line;
    std::getline(in, line); // header
    std::vector<double> xs, ys;
    while (std::getline(in, line)) {
        auto comma = line.find(',');
        if (comma == std::string::npos) continue;
        xs.push_back(std::stod(line.substr(0, comma)));
        ys.push_back(std::stod(line.substr(comma + 1)));
    }
    size_t n = xs.size();
    double mx = 0, my = 0;
    for (size_t i = 0; i < n; i++) { mx += xs[i]; my += ys[i]; }
    mx /= n; my /= n;
    double sxx = 0, sxy = 0, syy = 0;
    for (size_t i = 0; i < n; i++) {
        double dx = xs[i] - mx, dy = ys[i] - my;
        sxx += dx * dx; sxy += dx * dy; syy += dy * dy;
    }
    auto micro = [](double v) { return (long long)std::floor(v * 1e6 + 0.5); };
    std::cout << n << " " << micro(mx) << " " << micro(std::sqrt(syy / (n - 1))) << " " << micro(sxy / sxx) << "\n";
}
