seen = []
for ln in open('input.txt').read().splitlines():
    if ln not in seen:
        seen.append(ln); print(ln)
