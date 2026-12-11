import sys
from collections import OrderedDict
cap = int(sys.argv[1])
cache = OrderedDict()
for ln in open('input.txt').read().splitlines():
    if not ln.strip(): continue
    p = ln.split(" ")
    if p[0] == "PUT":
        cache[p[1]] = p[2]
        cache.move_to_end(p[1])
        while len(cache) > cap: cache.popitem(last=False)
    elif p[0] == "GET":
        if p[1] in cache:
            cache.move_to_end(p[1]); print(cache[p[1]])
        else: print("MISS")
