#include <stdio.h>
#include <stdlib.h>
#include <string.h>
int main(int argc, char **argv) {
    long n = atol(argv[1]);
    char *is_prime = malloc(n + 1);
    memset(is_prime, 1, n + 1);
    is_prime[0] = is_prime[1] = 0;
    for (long i = 2; i * i <= n; i++)
        if (is_prime[i])
            for (long j = i * i; j <= n; j += i) is_prime[j] = 0;
    long count = 0;
    for (long i = 0; i <= n; i++) count += is_prime[i];
    printf("%ld\n", count);
    free(is_prime);
    return 0;
}
