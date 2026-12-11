def _div(a, b):
    q = abs(a) // abs(b)
    return q if (a < 0) == (b < 0) else -q
import sys
st = []
for t in sys.argv[1:]:
    if t == '+': b = st.pop(); st.append(st.pop() + b)
    elif t == '-': b = st.pop(); st.append(st.pop() - b)
    elif t == '*': b = st.pop(); st.append(st.pop() * b)
    elif t == '/': b = st.pop(); st.append(_div(st.pop(), b))
    else: st.append(int(t))
print(st[0])
