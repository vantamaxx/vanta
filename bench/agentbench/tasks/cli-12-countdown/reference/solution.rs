use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    let mut i = n;
    while i >= 1 { println!("{}", i); i -= 1; }
}
