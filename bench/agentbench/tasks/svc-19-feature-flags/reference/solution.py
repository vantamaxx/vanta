flags = {}
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "ENABLE": flags[p[1]] = True
    elif p[0] == "DISABLE": flags[p[1]] = False
    elif p[0] == "CHECK": print(str(flags.get(p[1], False)).lower())
