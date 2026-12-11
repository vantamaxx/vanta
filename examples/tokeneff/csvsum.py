# Spec: sum the amount column of the embedded CSV (skip the header
# row, split on commas by hand). No input. Expected output: 12
# Data: item,amount / apples,3 / pears,4 / plums,5

data = "item,amount\napples,3\npears,4\nplums,5"
total = 0
for line in data.split("\n"):
    parts = line.split(",")
    if parts[0] != "item":
        total += int(parts[1])
print(total)
