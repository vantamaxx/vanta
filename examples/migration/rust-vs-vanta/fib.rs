// Rust original. In Vanta this becomes checked i64 arithmetic with
// catchable overflow (see fib.vt); `checked_add` returns Option<T>.

fn fib(n: i64) -> i64 {
    if n < 2 {
        return n;
    }
    fib(n - 1) + fib(n - 2)
}

fn main() {
    match 9223372036854775807_i64.checked_add(1) {
        Some(v) => println!("{}", v),
        None => println!("overflow: integer overflow"),
    }
    println!("{}", fib(15));
}
