import sys
n = int(sys.argv[1])
xs = []
x = 42
for _ in range(n):
    x = x * 48271 % 2147483647
    xs.append(x)
xs.sort()
print(xs[0], xs[n // 4], xs[n // 2], xs[n - 1])
