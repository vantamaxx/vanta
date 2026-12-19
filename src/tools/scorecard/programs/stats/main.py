import csv, math, sys
xs, ys = [], []
with open(sys.argv[1]) as f:
    r = csv.reader(f)
    next(r)
    for x, y in r:
        xs.append(float(x))
        ys.append(float(y))
n = len(xs)
mx, my = sum(xs) / n, sum(ys) / n
sxx = sum((x - mx) ** 2 for x in xs)
sxy = sum((x - mx) * (y - my) for x, y in zip(xs, ys))
syy = sum((y - my) ** 2 for y in ys)
micro = lambda v: math.floor(v * 1e6 + 0.5)
print(n, micro(mx), micro(math.sqrt(syy / (n - 1))), micro(sxy / sxx))
