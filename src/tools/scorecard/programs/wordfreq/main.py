import sys
from collections import Counter
with open(sys.argv[1]) as f:
    counts = Counter(f.read().split())
best, best_n = min(counts.items(), key=lambda kv: (-kv[1], kv[0]))
print(sum(counts.values()), len(counts), best, best_n)
