fn main() {
    let path = std::env::args().nth(1).unwrap();
    let text = std::fs::read_to_string(path).unwrap();
    let (mut xs, mut ys) = (Vec::new(), Vec::new());
    for line in text.lines().skip(1) {
        if let Some((x, y)) = line.split_once(',') {
            xs.push(x.parse::<f64>().unwrap());
            ys.push(y.parse::<f64>().unwrap());
        }
    }
    let n = xs.len();
    let mx = xs.iter().sum::<f64>() / n as f64;
    let my = ys.iter().sum::<f64>() / n as f64;
    let (mut sxx, mut sxy, mut syy) = (0.0, 0.0, 0.0);
    for i in 0..n {
        let (dx, dy) = (xs[i] - mx, ys[i] - my);
        sxx += dx * dx;
        sxy += dx * dy;
        syy += dy * dy;
    }
    let micro = |v: f64| (v * 1e6 + 0.5).floor() as i64;
    println!("{} {} {} {}", n, micro(mx), micro((syy / (n - 1) as f64).sqrt()), micro(sxy / sxx));
}
