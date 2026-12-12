# fft

Iterative radix-2 FFT/IFFT for power-of-two sizes, plus linear
convolution via FFT. Complex values travel as parallel `array<f64>`
buffers in a `Spectrum` (`re[k] + im[k]i`). Pure Vanta over
`array<f64>`/`math`: runs on every backend (interpreter, VM, native,
`--opt`), in O(n log n) time and O(n) memory.

```
vanta get fft
```

## Usage

```vanta
import "fft"
import "array"

let s = fft.fft(array.f64([1.0, 2.0, 3.0, 4.0]))
print(s.re[0], s.im[1])                 // 10 2
let back = fft.ifft(s)
print(back.re[2])                       // 3
print(fft.convolve(array.f64([1.0, 2.0, 3.0]), array.f64([4.0, 5.0])))
                                        // [4, 13, 22, 15]
```

| Function | Notes |
| --- | --- |
| `fft(xs) -> Spectrum` | forward FFT of a real signal; throws unless `len(xs)` is a power of two |
| `fft_complex(re, im) -> Spectrum` | forward FFT of a complex signal (parallel buffers) |
| `ifft(spec) -> Spectrum` | inverse FFT, scaled by `1/n`; `ifft(fft(x))` returns `x` |
| `convolve(a, b) -> array<f64>` | linear convolution via FFT (zero-padded, then trimmed); empty operand → empty result |
| `is_pow2(n)`, `next_pow2(n)` | power-of-two helpers (`next_pow2` throws for `n < 1`) |

## Limits

- Power-of-two sizes only. There is no Bluestein/mixed-radix fallback:
  for other lengths, zero-pad yourself (as `convolve` does) or use a
  direct DFT in your own code.
- Dense, single-threaded, O(n) memory. Tested up to a few thousand
  points in the suites; very large transforms are bounded only by
  memory and the checked-`int` range.
