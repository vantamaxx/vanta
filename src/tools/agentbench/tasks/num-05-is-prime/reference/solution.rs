use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let mut p = n >= 2;
    let mut d = 2;
    while d * d <= n { if n % d == 0 { p = false; } d += 1; }
    println!("{}", p);
}
