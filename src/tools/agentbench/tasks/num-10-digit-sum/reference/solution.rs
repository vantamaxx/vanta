use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut n: i64 = args[0].parse::<i64>().unwrap().abs();
    let mut total = 0;
    while n > 0 { total += n % 10; n /= 10; }
    println!("{}", total);
}
