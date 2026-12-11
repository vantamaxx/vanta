rows = [[int(x) for x in ln.split()] for ln in open('input.txt').read().splitlines() if ln.strip()]
for c in range(len(rows[0])):
    print(" ".join(str(rows[r][c]) for r in range(len(rows))))
