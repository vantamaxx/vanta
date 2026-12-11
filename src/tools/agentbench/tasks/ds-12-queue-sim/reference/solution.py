q = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ENQ": q.append(int(p[1]))
    elif p[0] == "DEQ": print(q.pop(0) if q else "empty")
    elif p[0] == "FRONT": print(q[0] if q else "empty")
    elif p[0] == "SIZE": print(len(q))
