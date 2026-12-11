import sys
pairs = {")": "(", "]": "[", "}": "{"}
st = []
ok = True
for ch in sys.argv[1]:
    if ch in "([{": st.append(ch)
    elif ch in ")]}":
        if not st or st.pop() != pairs[ch]: ok = False
print(str(ok and not st).lower())
