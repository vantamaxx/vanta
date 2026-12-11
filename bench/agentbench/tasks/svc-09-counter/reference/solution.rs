use std::fs;
fn main() {
    let text = fs::read_to_string("input.txt").unwrap();
    let mut v: i64 = 0;
    for ln in text.lines() {
        match ln.trim() {
            "INC" => v += 1,
            "DEC" => v -= 1,
            "GET" => println!("{}", v),
            "RESET" => v = 0,
            _ => {}
        }
    }
}
