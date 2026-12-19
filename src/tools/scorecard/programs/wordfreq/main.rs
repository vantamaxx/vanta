use std::collections::HashMap;
fn main() {
    let path = std::env::args().nth(1).unwrap();
    let text = std::fs::read_to_string(path).unwrap();
    let mut counts: HashMap<&str, i64> = HashMap::new();
    let mut total = 0;
    for w in text.split_ascii_whitespace() {
        *counts.entry(w).or_insert(0) += 1;
        total += 1;
    }
    let (best, best_n) = counts.iter().map(|(w, c)| (*w, *c))
        .min_by(|a, b| b.1.cmp(&a.1).then(a.0.cmp(b.0))).unwrap();
    println!("{} {} {} {}", total, counts.len(), best, best_n);
}
