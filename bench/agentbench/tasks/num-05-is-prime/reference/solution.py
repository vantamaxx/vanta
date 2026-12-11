import sys
n = int(sys.argv[1])
p = n >= 2 and all(n % d for d in range(2, int(n ** 0.5) + 1))
print(str(p).lower())
