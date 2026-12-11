# Spec: print every prime <= 50 (trial division), space-separated,
# on one line. No input.
# Expected output: 2 3 5 7 11 13 17 19 23 29 31 37 41 43 47

primes = []
for n in range(2, 51):
    prime = True
    for d in range(2, n):
        if n % d == 0:
            prime = False
            break
    if prime:
        primes.append(n)
print(" ".join(str(p) for p in primes))
