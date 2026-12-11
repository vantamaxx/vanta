use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let word = &args[0];
    let n: usize = args[1].parse().unwrap();
    let parts: Vec<&String> = vec![word; n];
    if n > 0 { println!("{}", parts.iter().map(|s| s.as_str()).collect::<Vec<_>>().join(" ")); }
}
