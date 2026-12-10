// Copyright 2026 ihateSAS and the Vanta contributors.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type benchCase struct {
	name   string
	vanta  string
	python string
	js     string
	rust   string
}

var benchCases = []benchCase{
	{
		name: "fib(28) naive recursion",
		vanta: `
fn fib(n: int) -> int { if n < 2 { return n } return fib(n - 1) + fib(n - 2) }
print(fib(28))
`,
		python: `
import sys
sys.setrecursionlimit(10000)
def fib(n):
    if n < 2: return n
    return fib(n-1) + fib(n-2)
print(fib(28))
`,
		js: `
function fib(n) { return n < 2 ? n : fib(n-1) + fib(n-2); }
console.log(fib(28));
`,
		rust: `
fn fib(n: i64) -> i64 { if n < 2 { n } else { fib(n - 1) + fib(n - 2) } }
fn main() { println!("{}", fib(28)); }
`,
	},
	{
		name: "sieve of Eratosthenes to 200000",
		vanta: `
let n = 200000
let is_prime = []
for i in 0..=n { is_prime.push(true) }
is_prime[0] = false
is_prime[1] = false
let mut i = 2
while i * i <= n {
  if is_prime[i] {
    let mut j = i * i
    while j <= n { is_prime[j] = false j += i }
  }
  i += 1
}
let mut count = 0
for p in is_prime { if p { count += 1 } }
print(count)
`,
		python: `
n = 200000
is_prime = bytearray([1]) * (n + 1)
is_prime[0:2] = b"\x00\x00"
i = 2
while i * i <= n:
    if is_prime[i]:
        is_prime[i*i:n+1:i] = b"\x00" * ((n - i*i)//i + 1)
    i += 1
print(sum(is_prime))
`,
		rust: `
fn main() {
    let n = 200000usize;
    let mut is_prime = vec![true; n + 1];
    is_prime[0] = false;
    is_prime[1] = false;
    let mut i = 2usize;
    while i * i <= n {
        if is_prime[i] {
            let mut j = i * i;
            while j <= n { is_prime[j] = false; j += i; }
        }
        i += 1;
    }
    println!("{}", is_prime.iter().filter(|&&p| p).count());
}
`,
		js: `
const n = 200000;
const isPrime = new Array(n + 1).fill(true);
isPrime[0] = isPrime[1] = false;
for (let i = 2; i * i <= n; i++) {
  if (isPrime[i]) for (let j = i * i; j <= n; j += i) isPrime[j] = false;
}
let count = 0;
for (const p of isPrime) if (p) count++;
console.log(count);
`,
	},
	{
		name: "numeric loop 20M iterations",
		vanta: `
let mut s = 0
for i in 0..20000000 { s += i % 97 }
print(s)
`,
		python: `
s = 0
for i in range(20000000):
    s += i % 97
print(s)
`,
		js: `
let s = 0;
for (let i = 0; i < 20000000; i++) s += i % 97;
console.log(s);
`,
		rust: `
fn main() {
    let mut s: i64 = 0;
    for i in 0..20000000i64 { s += i % 97; }
    println!("{}", s);
}
`,
	},
	{
		name: "string building 300k items + join",
		vanta: `
let parts = []
for i in 0..300000 { parts.push("item${i}") }
let joined = parts.join(",")
print(joined.len())
`,
		python: `
parts = [f"item{i}" for i in range(300000)]
joined = ",".join(parts)
print(len(joined))
`,
		rust: `
fn main() {
    let mut parts: Vec<String> = Vec::new();
    for i in 0..300000 { parts.push(format!("item{}", i)); }
    println!("{}", parts.join(",").len());
}
`,
		js: `
const parts = [];
for (let i = 0; i < 300000; i++) parts.push("item" + i);
const joined = parts.join(",");
console.log(joined.length);
`,
	},
	{
		name: "SIMD dot product 2M floats x 20",
		vanta: `
import "array"
import "simd"
let n = 2000000
let a = array.f64([])
let b = array.f64([])
for i in 0..n {
    a.push(float(i % 100) * 0.5)
    b.push(float((i + 7) % 100) * 0.25)
}
let mut acc = 0.0
for _ in 0..20 {
    acc += simd.dot(a, b)
}
print(int(acc))
`,
		python: `
n = 2000000
a = [(i % 100) * 0.5 for i in range(n)]
b = [((i + 7) % 100) * 0.25 for i in range(n)]
acc = 0.0
for _ in range(20):
    acc += sum(x * y for x, y in zip(a, b))
print(int(acc))
`,
		rust: `
fn main() {
    let n = 2000000usize;
    let mut a = Vec::with_capacity(n);
    let mut b = Vec::with_capacity(n);
    for i in 0..n {
        a.push(((i % 100) as f64) * 0.5);
        b.push((((i + 7) % 100) as f64) * 0.25);
    }
    let mut acc = 0.0f64;
    for _ in 0..20 {
        let mut s = 0.0f64;
        for i in 0..n { s += a[i] * b[i]; }
        acc += s;
    }
    println!("{}", acc as i64);
}
`,
		js: `
const n = 2000000;
const a = new Float64Array(n);
const b = new Float64Array(n);
for (let i = 0; i < n; i++) {
    a[i] = (i % 100) * 0.5;
    b[i] = ((i + 7) % 100) * 0.25;
}
let acc = 0;
for (let r = 0; r < 20; r++) {
    let s = 0;
    for (let i = 0; i < n; i++) s += a[i] * b[i];
    acc += s;
}
console.log(Math.trunc(acc));
`,
	},
	{
		name: "Mandelbrot 1000x600 (par for vs seq)",
		vanta: `
import "array"
fn mandel(cx: float, cy: float) -> int {
    let mut zx = 0.0
    let mut zy = 0.0
    let mut it = 0
    while it < 200 && (zx * zx + zy * zy) <= 4.0 {
        let nx = zx * zx - zy * zy + cx
        zy = 2.0 * zx * zy + cy
        zx = nx
        it += 1
    }
    return it
}
let w = 1000
let h = 600
let out = array.i64([])
for _ in 0..(w * h) { out.push(0) }
par for py in 0..h {
    let cy = -1.17 + (float(py) / float(h)) * 2.34
    for px in 0..w {
        let cx = -2.07 + (float(px) / float(w)) * 2.74
        out[py * w + px] = mandel(cx, cy)
    }
}
print(out.sum())
`,
		python: `
def mandel(cx, cy):
    zx = zy = 0.0
    it = 0
    while it < 200 and zx*zx + zy*zy <= 4.0:
        zx, zy = zx*zx - zy*zy + cx, 2.0*zx*zy + cy
        it += 1
    return it
w, h = 1000, 600
total = 0
for py in range(h):
    cy = -1.17 + (py / h) * 2.34
    for px in range(w):
        cx = -2.07 + (px / w) * 2.74
        total += mandel(cx, cy)
print(total)
`,
		rust: `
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
    let (w, h) = (1000usize, 600usize);
    let mut out = vec![0i64; w * h];
    for py in 0..h {
        let cy = -1.17 + (py as f64 / h as f64) * 2.34;
        for px in 0..w {
            let cx = -2.07 + (px as f64 / w as f64) * 2.74;
            out[py * w + px] = mandel(cx, cy);
        }
    }
    let total: i64 = out.iter().sum();
    println!("{}", total);
}
`,
		js: `
function mandel(cx, cy) {
    let zx = 0, zy = 0, it = 0;
    while (it < 200 && zx*zx + zy*zy <= 4.0) {
        const nx = zx*zx - zy*zy + cx;
        zy = 2.0*zx*zy + cy;
        zx = nx;
        it++;
    }
    return it;
}
const w = 1000, h = 600;
const out = new Int32Array(w * h);
for (let py = 0; py < h; py++) {
    const cy = -1.17 + (py / h) * 2.34;
    for (let px = 0; px < w; px++) {
        const cx = -2.07 + (px / w) * 2.74;
        out[py * w + px] = mandel(cx, cy);
    }
}
let total = 0;
for (let i = 0; i < out.length; i++) total += out[i];
console.log(total);
`,
	},
}

func cmdBench(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "vanta bench:", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "vanta-bench-*")
	if err != nil {
		fmt.Fprintln(stderr, "vanta bench:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	python3, _ := exec.LookPath("python3")
	node, _ := exec.LookPath("node")

	type result struct {
		label string
		secs  float64
		out   string
		ok    bool
	}
	run := func(label string, argv ...string) result {
		// One unmeasured warmup for freshly compiled native binaries avoids
		// macOS AMFI first-launch signature verification skewing results.
		if label == "vanta-opt" || label == "rust" || label == "vanta-nat" {
			wctx, wcancel := context.WithTimeout(context.Background(), 30*time.Second)
			wcmd := exec.CommandContext(wctx, argv[0], argv[1:]...)
			wcmd.Stdin = strings.NewReader("")
			_ = wcmd.Run()
			wcancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader("")
		start := time.Now()
		out, err := cmd.Output()
		secs := time.Since(start).Seconds()
		if err != nil {
			return result{label: label, ok: false, out: fmt.Sprintf("error: %v", err)}
		}
		return result{label: label, secs: secs, out: strings.TrimSpace(string(out)), ok: true}
	}

	fmt.Fprintf(stdout, "%-38s %9s %9s %9s %9s %9s %9s %9s\n", "benchmark", "vanta-opt", "rust", "vanta-nat", "vanta-vm", "interp", "node", "python3")
	fmt.Fprintln(stdout, strings.Repeat("-", 108))
	for _, tc := range benchCases {
		vtPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".vt")
		pyPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".py")
		jsPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".js")
		os.WriteFile(vtPath, []byte(tc.vanta), 0644)
		os.WriteFile(pyPath, []byte(tc.python), 0644)
		os.WriteFile(jsPath, []byte(tc.js), 0644)
		var results []result
		if optBin := buildOptForBench(tc.vanta, dir); optBin != "" {
			results = append(results, run("vanta-opt", optBin))
		} else {
			results = append(results, result{label: "vanta-opt", ok: false, out: "build failed"})
		}
		if rustBin := buildRustForBench(tc.rust, dir); rustBin != "" {
			results = append(results, run("rust", rustBin))
		} else {
			results = append(results, result{label: "rust", ok: false, out: "not found"})
		}
		if natBin := buildNativeForBench(tc.vanta, dir); natBin != "" {
			results = append(results, run("vanta-nat", natBin))
		} else {
			results = append(results, result{label: "vanta-nat", ok: false, out: "build failed"})
		}
		results = append(results, run("vanta-vm", self, "run", "--fast", vtPath))
		results = append(results, run("interp", self, "run", "--interp", vtPath))
		if node != "" {
			results = append(results, run("node", node, jsPath))
		} else {
			results = append(results, result{label: "node", ok: false, out: "not found"})
		}
		if python3 != "" {
			results = append(results, run("python3", python3, pyPath))
		} else {
			results = append(results, result{label: "python3", ok: false, out: "not found"})
		}
		fmt.Fprintf(stdout, "%-38s", tc.name)
		for _, r := range results {
			if r.ok {
				fmt.Fprintf(stdout, " %8.3fs", r.secs)
			} else {
				fmt.Fprintf(stdout, " %9s", "n/a")
			}
		}
		fmt.Fprintln(stdout)
		// show outputs for verification (they must agree)
		outs := map[string]bool{}
		for _, r := range results {
			if r.ok {
				outs[r.out] = true
			}
		}
		if len(outs) > 1 {
			fmt.Fprintf(stdout, "  WARNING outputs differ:")
			for _, r := range results {
				if r.ok {
					fmt.Fprintf(stdout, " %s=%q", r.label, r.out)
				}
			}
			fmt.Fprintln(stdout)
		} else {
			for _, r := range results {
				if r.ok {
					fmt.Fprintf(stdout, "  (%s -> %s)\n", r.label, r.out)
					break
				}
			}
		}
		for _, r := range results {
			if !r.ok && r.out != "not found" {
				fmt.Fprintf(stdout, "  %s failed: %s\n", r.label, r.out)
			}
		}
	}
	return 0
}

// buildNativeForBench transpiles+builds one bench case; returns binary path or "".
func buildNativeForBench(src, dir string) string {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	prog, err := ParseSource(src, "bench.vt")
	if err != nil {
		return ""
	}
	if errs := CheckProgram(prog, "bench.vt"); len(errs) > 0 {
		return ""
	}
	goSrc, err := TranspileProgram(prog, "bench.vt")
	if err != nil {
		return ""
	}
	sub := filepath.Join(dir, "native")
	os.MkdirAll(sub, 0755)
	goFile := filepath.Join(sub, "main.go")
	if err := os.WriteFile(goFile, []byte(goSrc), 0644); err != nil {
		return ""
	}
	bin := filepath.Join(sub, "prog")
	cmd := exec.Command(goBin, "build", "-o", bin, goFile)
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return ""
	}
	return bin
}

// buildOptForBench compiles one bench case with the zero-GC Clang/LLVM --opt backend.
func buildOptForBench(src, dir string) string {
	sub := filepath.Join(dir, "optcase")
	os.MkdirAll(sub, 0755)
	bin := filepath.Join(sub, "prog")
	if err := compileOptBinary(src, "bench.vt", bin); err != nil {
		return ""
	}
	return bin
}

// buildRustForBench compiles a Rust benchmark with rustc -O.
func buildRustForBench(src, dir string) string {
	rustc, err := exec.LookPath("rustc")
	if err != nil || src == "" {
		return ""
	}
	sub := filepath.Join(dir, "rustcase")
	os.MkdirAll(sub, 0755)
	rsFile := filepath.Join(sub, "main.rs")
	if err := os.WriteFile(rsFile, []byte(src), 0644); err != nil {
		return ""
	}
	bin := filepath.Join(sub, "prog")
	cmd := exec.Command(rustc, "-O", "-o", bin, rsFile)
	if err := cmd.Run(); err != nil {
		return ""
	}
	return bin
}
