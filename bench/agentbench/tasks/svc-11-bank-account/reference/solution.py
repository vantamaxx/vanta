bal = 0
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "DEPOSIT": bal += int(p[1])
    elif p[0] == "WITHDRAW":
        if int(p[1]) <= bal: bal -= int(p[1]); print("OK")
        else: print("INSUFFICIENT")
    elif p[0] == "BALANCE": print(bal)
