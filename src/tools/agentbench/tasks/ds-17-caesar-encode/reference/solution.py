import sys
shift = int(sys.argv[1])
text = " ".join(sys.argv[2:])
out = []
for ch in text:
    if "a" <= ch <= "z": out.append(chr((ord(ch) - 97 + shift) % 26 + 97))
    elif "A" <= ch <= "Z": out.append(chr((ord(ch) - 65 + shift) % 26 + 65))
    else: out.append(ch)
print("".join(out))
