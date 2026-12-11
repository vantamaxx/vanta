use std::env;
fn gcd(mut a: i64, mut b: i64) -> i64 {
    a = a.abs(); b = b.abs();
    while b != 0 { let t = a % b; a = b; b = t; }
    a
}
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    println!("{}", gcd(args[0].parse().unwrap(), args[1].parse().unwrap()));
}
