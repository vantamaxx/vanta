ls = open('input.txt').read().splitlines()
open('output.txt', 'w').write(''.join(ln.upper() + '\n' for ln in ls))
