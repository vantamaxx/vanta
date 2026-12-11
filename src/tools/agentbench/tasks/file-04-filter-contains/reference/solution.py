import sys
for ln in open('input.txt').read().splitlines():
    if sys.argv[1] in ln: print(ln)
