# Python original. In Vanta this becomes `memo fn fib` (see fib.vt):
# memoization is a declaration, not a hand-rolled cache dict.

def fib(n: int) -> int:
    if n < 2:
        return n
    return fib(n - 1) + fib(n - 2)


def first_fibs(k: int) -> list[int]:
    out: list[int] = []
    for i in range(k):
        out.append(fib(i))
    return out


if __name__ == "__main__":
    print(first_fibs(7))
    print(fib(10))
