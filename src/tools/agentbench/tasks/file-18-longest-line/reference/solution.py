ls = open('input.txt').read().splitlines()
print(max(ls, key=len) if ls else '', end='\n' if ls else '')
