use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let cs: Vec<char> = args[0].chars().collect();
    let mut out = String::new();
    let mut i = 0;
    while i < cs.len() {
        let mut j = i + 1;
        while j < cs.len() && cs[j] == cs[i] { j += 1; }
        out.push_str(&format!("{}{}", cs[i], j - i));
        i = j;
    }
    println!("{}", out);
}
