m = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ADD": m[p[1]] = m.get(p[1], 0) + int(p[2])
    elif p[0] == "SELL":
        if m.get(p[1], 0) >= int(p[2]):
            m[p[1]] -= int(p[2]); print("OK")
        else: print("INSUFFICIENT")
    elif p[0] == "STOCK": print(m.get(p[1], 0))
