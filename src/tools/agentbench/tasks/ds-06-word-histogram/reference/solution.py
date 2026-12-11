import sys
from collections import Counter
c = Counter(sys.argv[1:])
for k in sorted(c):
    print(f"{k}: {c[k]}")
