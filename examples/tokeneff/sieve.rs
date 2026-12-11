// Spec: print every prime <= 50 (trial division), space-separated,
// on one line. No input.
// Expected output: 2 3 5 7 11 13 17 19 23 29 31 37 41 43 47

fn main() {
    let mut primes = Vec::new();
    for n in 2..=50 {
        let mut prime = true;
        for d in 2..n {
            if n % d == 0 {
                prime = false;
                break;
            }
        }
        if prime {
            primes.push(n);
        }
    }
    let parts: Vec<String> = primes.iter().map(|p| p.to_string()).collect();
    println!("{}", parts.join(" "));
}
