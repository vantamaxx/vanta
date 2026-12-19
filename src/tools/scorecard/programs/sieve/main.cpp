#include <cstdlib>
#include <iostream>
#include <vector>
int main(int argc, char **argv) {
    long n = std::atol(argv[1]);
    std::vector<bool> is_prime(n + 1, true);
    is_prime[0] = is_prime[1] = false;
    for (long i = 2; i * i <= n; i++)
        if (is_prime[i])
            for (long j = i * i; j <= n; j += i) is_prime[j] = false;
    long count = 0;
    for (long i = 0; i <= n; i++) count += is_prime[i];
    std::cout << count << "\n";
}
