fn mandel(cx: f64, cy: f64) -> i64 {
    let (mut zx, mut zy, mut it) = (0.0f64, 0.0f64, 0i64);
    while it < 200 && zx * zx + zy * zy <= 4.0 {
        let nx = zx * zx - zy * zy + cx;
        zy = 2.0 * zx * zy + cy;
        zx = nx;
        it += 1;
    }
    it
}
fn main() {
    let a: Vec<i64> = std::env::args().skip(1).map(|s| s.parse().unwrap()).collect();
    let (w, h) = (a[0], a[1]);
    let mut total = 0;
    for py in 0..h {
        let cy = -1.17 + py as f64 / h as f64 * 2.34;
        for px in 0..w {
            total += mandel(-2.07 + px as f64 / w as f64 * 2.74, cy);
        }
    }
    println!("{}", total);
}
