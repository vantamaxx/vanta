import sys
for ln in open('input.txt').read().splitlines()[:int(sys.argv[1])]: print(ln)
