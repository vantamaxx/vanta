fn main() {
    let n: usize = std::env::args().nth(1).unwrap().parse().unwrap();
    let mut xs: Vec<i64> = Vec::with_capacity(n);
    let mut x: i64 = 42;
    for _ in 0..n {
        x = x * 48271 % 2147483647;
        xs.push(x);
    }
    xs.sort_unstable();
    println!("{} {} {} {}", xs[0], xs[n / 4], xs[n / 2], xs[n - 1]);
}
