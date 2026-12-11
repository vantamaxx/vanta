ivs = []
for ln in open('input.txt').read().splitlines():
    if ln.strip():
        a, b = ln.split()
        ivs.append((int(a), int(b)))
ivs.sort()
merged = []
for s, e in ivs:
    if merged and s <= merged[-1][1]:
        merged[-1] = (merged[-1][0], max(merged[-1][1], e))
    else:
        merged.append((s, e))
for s, e in merged:
    print(s, e)
