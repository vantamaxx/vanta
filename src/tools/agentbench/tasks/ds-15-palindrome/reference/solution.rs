use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let s = &args[0];
    println!("{}", s.chars().eq(s.chars().rev()));
}
