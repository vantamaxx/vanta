use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let mut nums: Vec<i64> = args.iter().map(|a| a.parse().unwrap()).collect();
    nums.sort();
    let parts: Vec<String> = nums.iter().map(|n| n.to_string()).collect();
    if !parts.is_empty() { println!("{}", parts.join(" ")); }
}
