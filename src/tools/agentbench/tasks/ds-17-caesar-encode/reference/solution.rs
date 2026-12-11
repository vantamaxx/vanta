use std::env;
fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    let shift: i32 = args[0].parse().unwrap();
    let text = args[1..].join(" ");
    let mut out = String::new();
    for ch in text.chars() {
        if ch.is_ascii_lowercase() {
            let v = (ch as i32 - 97 + shift).rem_euclid(26);
            out.push((97 + v) as u8 as char);
        } else if ch.is_ascii_uppercase() {
            let v = (ch as i32 - 65 + shift).rem_euclid(26);
            out.push((65 + v) as u8 as char);
        } else { out.push(ch); }
    }
    println!("{}", out);
}
