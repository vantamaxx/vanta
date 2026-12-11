// Spec: print fib(20), fib(0)=0, fib(1)=1, recursively. No input.
// Expected output: 6765

fn fib(n: i64) -> i64 {
    if n < 2 {
        return n;
    }
    fib(n - 1) + fib(n - 2)
}

fn main() {
    println!("{}", fib(20));
}
