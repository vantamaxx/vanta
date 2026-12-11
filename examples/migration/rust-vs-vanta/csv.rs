// Rust original. In Vanta, `scores[name]` is `int?` (none when the
// key is missing) and `??` supplies the fallback parse (see csv.vt).

use std::collections::HashMap;

fn main() {
    let text = "name,score\nalice,3\nbob,4\n";
    let mut scores: HashMap<&str, i64> = HashMap::new();
    scores.insert("alice", 3);
    scores.insert("bob", 4);
    let mut total: i64 = 0;
    let mut count = 0;
    for line in text.split('\n') {
        if line.is_empty() {
            continue;
        }
        let parts: Vec<&str> = line.split(',').collect();
        let name = parts[0];
        let score = scores
            .get(name)
            .copied()
            .unwrap_or_else(|| parts[1].parse::<i64>().expect("checked int conversion"));
        total += score;
        count += 1;
        println!("{} {}", name, score);
    }
    println!("total {} count {}", total, count);
}
