xs = [float(ln) for ln in open('input.txt').read().splitlines() if ln.strip()]
print(sum(xs) / len(xs))
