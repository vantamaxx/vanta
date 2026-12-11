items = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ADD": items.append(" ".join(p[1:]))
    elif p[0] == "LIST":
        for n, t in enumerate(items, 1): print(f"{n}. {t}")
    elif p[0] == "DONE":
        n = int(p[1])
        if 1 <= n <= len(items): items.pop(n - 1)
    elif p[0] == "COUNT": print(len(items))
