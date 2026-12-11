// Spec: sum the amount column of the embedded CSV (skip the header
// row, split on commas by hand). No input. Expected output: 12
// Data: item,amount / apples,3 / pears,4 / plums,5

fn main() {
    let data = "item,amount\napples,3\npears,4\nplums,5";
    let mut total = 0;
    for line in data.split('\n') {
        let parts: Vec<&str> = line.split(',').collect();
        if parts[0] != "item" {
            total += parts[1].parse::<i64>().unwrap();
        }
    }
    println!("{}", total);
}
