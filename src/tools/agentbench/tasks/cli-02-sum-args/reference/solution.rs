use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut total: i64 = 0;
    for a in &args { total += a.parse::<i64>().unwrap(); }
    println!("{}", total);
}
