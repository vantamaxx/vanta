m = {}
for ln in open('input.txt').read().splitlines():
    s = ln.strip()
    if not s or s.startswith('#'): continue
    k, _, v = s.partition('=')
    m[k.strip()] = v.strip()
for k in sorted(m):
    print(f"{k}={m[k]}")
