import csv
print(sum(int(r[1]) for r in csv.reader(open('input.txt')) if r))
