# Spec: print fib(20), fib(0)=0, fib(1)=1, recursively. No input.
# Expected output: 6765

def fib(n):
    if n < 2:
        return n
    return fib(n - 1) + fib(n - 2)


print(fib(20))
