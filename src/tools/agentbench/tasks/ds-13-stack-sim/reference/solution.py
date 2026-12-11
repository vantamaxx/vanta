st = []
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "PUSH": st.append(int(p[1]))
    elif p[0] == "POP": print(st.pop() if st else "empty")
    elif p[0] == "PEEK": print(st[-1] if st else "empty")
    elif p[0] == "SIZE": print(len(st))
