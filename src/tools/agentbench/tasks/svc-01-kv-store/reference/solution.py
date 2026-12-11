m = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "SET": m[p[1]] = p[2]
    elif p[0] == "GET": print(m.get(p[1], "NULL"))
    elif p[0] == "DEL": print("OK" if m.pop(p[1], None) is not None else "NULL")
    elif p[0] == "KEYS": print(" ".join(sorted(m)))
