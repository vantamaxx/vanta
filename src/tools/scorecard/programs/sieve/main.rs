fn main() {
    let n: usize = std::env::args().nth(1).unwrap().parse().unwrap();
    let mut is_prime = vec![true; n + 1];
    is_prime[0] = false;
    is_prime[1] = false;
    let mut i = 2;
    while i * i <= n {
        if is_prime[i] {
            let mut j = i * i;
            while j <= n {
                is_prime[j] = false;
                j += i;
            }
        }
        i += 1;
    }
    println!("{}", is_prime.iter().filter(|&&p| p).count());
}
