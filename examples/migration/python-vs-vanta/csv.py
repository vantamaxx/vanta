# Python original. In Vanta this becomes core-stdlib string splits
# plus a checked int() conversion (see csv.vt). A malformed score
# throws a catchable error instead of silently producing a float.

import csv
import io

text = "name,score\nalice,3\nbob,4\n"
total = 0
count = 0
for row in csv.DictReader(io.StringIO(text)):
    score = int(row["score"])
    total += score
    count += 1
    print(row["name"], score)
print("total", total, "count", count)
