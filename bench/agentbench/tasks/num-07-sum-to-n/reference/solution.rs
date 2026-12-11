use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let n: i64 = args[0].parse().unwrap();
    println!("{}", n * (n + 1) / 2);
}
