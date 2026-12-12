# numbertheory

Exact integer arithmetic over the stdlib `bigint` type: primality,
factorisation, modular arithmetic, Euler's totient and continued
fractions. No floating point and no overflow anywhere; every
function takes and returns `bigint` (except the `int` sieve).

```
vanta get numbertheory
```

## Usage

```vanta
import "numbertheory"

print(numbertheory.factorize(bigint(999962000357)))   // [999979, 999983]
print(numbertheory.is_prime(bigint("18446744073709551557")))  // true
print(numbertheory.euler_totient(bigint(100)))        // 40
print(numbertheory.convergents(bigint(355), bigint(113)))
// [(3, 1), (22, 7), (355, 113)]
```

| Area | Functions |
| --- | --- |
| division | `floordiv(a, b)`, `floormod(a, b)` — floor semantics (bigint `/`/`%` truncate toward zero); `a == floordiv(a,b)*b + floormod(a,b)`, remainder sign follows `b` |
| gcd | `gcd`, `lcm`, `egcd(a, b) -> (g, x, y)` with `a*x + b*y == g`, `g >= 0` |
| modular | `powmod(base, exp, mod)` in `[0, mod)`; `mod_inverse(a, m)` in `[0, m)`, throws when `gcd(a, m) != 1` |
| primes | `primes_upto(n: int)` (sieve); `is_prime(n)` deterministic Miller-Rabin |
| factoring | `factorize(n)` with multiplicity, ascending; `distinct_factors(n)`; `euler_totient(n)` |
| continued fractions | `continued_fraction(p, q)`, `convergents(p, q)`, `convergents_from(cf)` |

## Algorithms and limits (honest)

- **Primality**: Miller-Rabin with the first twelve prime bases
  (2..37). This is proven deterministic below 3.3e24, hence for
  every `n < 2^64`. Above that range the same test is a strong
  probable-prime test — no counterexample is known at any size,
  but exactness is only proven in the proven range.
- **Factorisation**: trial division by the primes up to 1000,
  then deterministic Pollard rho (Brent's variant, polynomials
  `x^2 + c` for `c = 1, 2, ...` in order — no randomness, so runs
  are reproducible). Balanced semiprimes cost ~`n^(1/4)`
  iterations: the ~1e12 semiprime `999979 * 999983` and the
  largest factor of `2^64 - 1` (6700417) factor in well under a
  second. Worst cases (a product of two ~1e9 primes near 1e18)
  take tens of thousands of iterations. If 64 rho attempts all
  fail the function throws rather than looping forever.
- **Continued fractions** use floor division, so negative
  rationals work: `continued_fraction(-22, 7)` is `[-4, 1, 6]`.
  Convergents are always fully reduced with positive
  denominators.
- Errors are throws with a `numbertheory.<fn>:` prefix for
  `n <= 0` factorisation, zero denominators, non-positive
  moduli and non-invertible elements — there are no sentinel
  return values to forget to check.

Tests in `numbertheory_test.vt` cross-check against sympy
(`factorint`, `totient`, `isprime`, three-argument `pow`).
