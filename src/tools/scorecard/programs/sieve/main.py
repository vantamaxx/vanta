import sys
n = int(sys.argv[1])
is_prime = bytearray([1]) * (n + 1)
is_prime[0:2] = b"\x00\x00"
i = 2
while i * i <= n:
    if is_prime[i]:
        is_prime[i*i::i] = bytes(len(range(i*i, n + 1, i)))
    i += 1
print(sum(is_prime))
