print(sum(1 for ln in open('input.txt').read().splitlines() for w in ln.split(' ') if w))
