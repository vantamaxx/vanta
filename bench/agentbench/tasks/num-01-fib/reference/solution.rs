use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let (mut a, mut b): (i64, i64) = (0, 1);
    for _ in 0..n { let t = a + b; a = b; b = t; }
    println!("{}", a);
}
