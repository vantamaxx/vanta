import sys
r = open('input.txt').read()
for a in sys.argv[1:]:
    k, _, v = a.partition('=')
    r = r.replace('{{' + k + '}}', v)
print(r)
