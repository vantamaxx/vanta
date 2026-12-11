use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let base: i64 = args[0].parse().unwrap();
    let exp: u32 = args[1].parse().unwrap();
    println!("{}", base.pow(exp));
}
