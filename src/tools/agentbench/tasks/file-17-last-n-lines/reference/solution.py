import sys
ls = open('input.txt').read().splitlines()
n = int(sys.argv[1])
for ln in (ls[-n:] if n else []): print(ln)
