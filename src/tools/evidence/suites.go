package main

// Benchmark suites for the evidence harness. Each suite returns a
// SuiteResult with per-case, per-implementation measurements; the
// report layer (main.go) pins versions/hardware around them.
//
// Workload sizes differ between full and reduced modes; the mode is
// always recorded in the report, and reduced numbers must never be
// presented as full-suite numbers (see docs/evidence.md).

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ------------------------------------------------------------------ sizes

type sizes struct {
	sieveN   int
	fibN     int
	mandelW  int
	mandelH  int
	numericN int
	matmulN  int
	webReqs  int
	csvRows  int
	logLines int
}

func (c *config) sizes() sizes {
	if c.reduced {
		return sizes{
			sieveN: 200000, fibN: 21, mandelW: 256, mandelH: 160,
			numericN: 2000000, matmulN: 48, webReqs: 20, csvRows: 500, logLines: 2000,
		}
	}
	return sizes{
		sieveN: 2000000, fibN: 26, mandelW: 512, mandelH: 320,
		numericN: 20000000, matmulN: 128, webReqs: 50, csvRows: 5000, logLines: 20000,
	}
}

// ------------------------------------------------------------------ program sources

const sieveVanta = `
let n = %d
let mut is_prime = []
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
`

const sieveGo = `
package main
import "fmt"
func main() {
	n := %d
	isPrime := make([]bool, n+1)
	for i := range isPrime { isPrime[i] = true }
	isPrime[0] = false
	isPrime[1] = false
	count := 0
	for i := 2; i*i <= n; i++ {
		if isPrime[i] {
			for j := i * i; j <= n; j += i { isPrime[j] = false }
		}
	}
	for _, p := range isPrime { if p { count++ } }
	fmt.Println(count)
}
`

const sieveRust = `
fn main() {
	let n = %dusize;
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
`

const sievePython = `
n = %d
is_prime = bytearray([1]) * (n + 1)
is_prime[0:2] = b"\x00\x00"
i = 2
while i * i <= n:
    if is_prime[i]:
        is_prime[i*i:n+1:i] = b"\x00" * ((n - i*i)//i + 1)
    i += 1
print(sum(is_prime))
`

const fibVanta = `
fn fib(n: int) -> int { if n < 2 { return n } return fib(n - 1) + fib(n - 2) }
print(fib(%d))
`

const fibGo = `
package main
import "fmt"
func fib(n int) int {
	if n < 2 { return n }
	return fib(n-1) + fib(n-2)
}
func main() { fmt.Println(fib(%d)) }
`

const fibRust = `
fn fib(n: i64) -> i64 { if n < 2 { n } else { fib(n - 1) + fib(n - 2) } }
fn main() { println!("{}", fib(%d)); }
`

const fibPython = `
def fib(n):
    if n < 2: return n
    return fib(n-1) + fib(n-2)
print(fib(%d))
`

const mandelVanta = `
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
let w = %d
let h = %d
let mut out = array.i64([])
for _ in 0..(w * h) { out.push(0) }
for py in 0..h {
    let cy = -1.17 + (float(py) / float(h)) * 2.34
    for px in 0..w {
        let cx = -2.07 + (float(px) / float(w)) * 2.74
        out[py * w + px] = mandel(cx, cy)
    }
}
print(out.sum())
`

const mandelGo = `
package main
import "fmt"
func mandel(cx, cy float64) int64 {
	zx, zy, it := 0.0, 0.0, int64(0)
	for it < 200 && zx*zx+zy*zy <= 4.0 {
		zx, zy = zx*zx-zy*zy+cx, 2.0*zx*zy+cy
		it++
	}
	return it
}
func main() {
	w, h := %d, %d
	out := make([]int64, w*h)
	for py := 0; py < h; py++ {
		cy := -1.17 + float64(py)/float64(h)*2.34
		for px := 0; px < w; px++ {
			cx := -2.07 + float64(px)/float64(w)*2.74
			out[py*w+px] = mandel(cx, cy)
		}
	}
	var total int64
	for _, v := range out { total += v }
	fmt.Println(total)
}
`

const mandelRust = `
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
	let (w, h) = (%dusize, %dusize);
	let mut out = vec![0i64; w * h];
	for py in 0..h {
		let cy = -1.17 + (py as f64 / h as f64) * 2.34;
		for px in 0..w {
			let cx = -2.07 + (px as f64 / w as f64) * 2.74;
			out[py * w + px] = mandel(cx, cy);
		}
	}
	println!("{}", out.iter().sum::<i64>());
}
`

const mandelPython = `
def mandel(cx, cy):
    zx = zy = 0.0
    it = 0
    while it < 200 and zx*zx + zy*zy <= 4.0:
        zx, zy = zx*zx - zy*zy + cx, 2.0*zx*zy + cy
        it += 1
    return it
w, h = %d, %d
total = 0
for py in range(h):
    cy = -1.17 + (py / h) * 2.34
    for px in range(w):
        cx = -2.07 + (px / w) * 2.74
        total += mandel(cx, cy)
print(total)
`

const numericVanta = `
let mut s = 0
for i in 0..%d { s += i %% 97 }
print(s)
`

const numericGo = `
package main
import "fmt"
func main() {
	var s int64 = 0
	for i := int64(0); i < %d; i++ { s += i %% 97 }
	fmt.Println(s)
}
`

const numericRust = `
fn main() {
	let mut s: i64 = 0;
	for i in 0..%di64 { s += i %% 97; }
	println!("{}", s);
}
`

const numericPython = `
s = 0
for i in range(%d):
    s += i %% 97
print(s)
`

// ------------------------------------------------------------------ builders

func writeSrc(dir, name, src string) (string, error) {
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, []byte(src), 0o644)
}

func (c *config) subdir(name string) string {
	d := filepath.Join(c.work, name)
	_ = os.MkdirAll(d, 0o755)
	return d
}

// buildVantaCompiles builds src with the given backend; returns binary
// path or "" with note.
func (c *config) buildVanta(srcPath, backend, tag string) (string, string) {
	out := filepath.Join(filepath.Dir(srcPath), tag+"-"+backend+"-bin")
	o := runTimed(120*time.Second, nil, c.vantaBin, "build", "--"+backend, srcPath, "-o", out)
	if o.Timeout {
		return "", "build --" + backend + " timed out"
	}
	if o.Err != nil {
		return "", "build --" + backend + " failed: " + firstLineOf(o.Stderr+o.Stdout)
	}
	return out, ""
}

func (c *config) buildGo(srcPath, tag string) (string, string) {
	if _, ok := lookPath("go"); !ok {
		return "", "go toolchain absent"
	}
	out := filepath.Join(filepath.Dir(srcPath), tag+"-go-bin")
	o := runTimed(120*time.Second, nil, "go", "build", "-o", out, srcPath)
	if o.Err != nil {
		return "", "go build failed: " + firstLineOf(o.Stderr+o.Stdout)
	}
	return out, ""
}

func (c *config) buildRust(srcPath, tag string) (string, string) {
	if _, ok := lookPath("rustc"); !ok {
		return "", "rustc absent"
	}
	out := filepath.Join(filepath.Dir(srcPath), tag+"-rust-bin")
	o := runTimed(120*time.Second, nil, "rustc", "-O", "-o", out, srcPath)
	if o.Err != nil {
		return "", "rustc failed: " + firstLineOf(o.Stderr+o.Stdout)
	}
	return out, ""
}

type kernelSpec struct {
	name    string
	timeout time.Duration
	vanta   string // source template (may contain %d verbs) or "" preformatted
	goSrc   string
	rustSrc string
	pySrc   string
}

// implSetForKernel builds all binaries for one kernel and returns
// (label -> argv) for timing, plus skipped impls for absent toolchains.
func (c *config) implsForKernel(tag string, ks kernelSpec) ([]ImplResult, map[string][]string) {
	argv := map[string][]string{}
	var skipped []ImplResult
	dir := c.subdir("compute-" + tag)

	srcV, _ := writeSrc(dir, tag+".vt", ks.vanta)
	// vanta vm
	argv["vanta-vm"] = []string{c.vantaBin, "run", srcV}
	// vanta opt
	if bin, note := c.buildVanta(srcV, "opt", tag); bin != "" {
		argv["vanta-opt"] = []string{bin}
	} else {
		skipped = append(skipped, ImplResult{Label: "vanta-opt", Status: "failed", Note: note})
	}
	// vanta native (full mode only; reduced skips with a note)
	if !c.reduced {
		if bin, note := c.buildVanta(srcV, "native", tag); bin != "" {
			argv["vanta-native"] = []string{bin}
		} else {
			skipped = append(skipped, ImplResult{Label: "vanta-native", Status: "failed", Note: note})
		}
	} else {
		skipped = append(skipped, ImplResult{Label: "vanta-native", Status: "skipped", Note: "reduced mode: native backend not built"})
	}
	// go
	if ks.goSrc != "" {
		srcG, err := writeSrc(dir, tag+".go", ks.goSrc)
		if err == nil {
			// buildGo needs srcPath in scope; inline here.
			if _, ok := lookPath("go"); ok {
				out := filepath.Join(dir, tag+"-go-bin")
				if o := runTimed(120*time.Second, nil, "go", "build", "-o", out, srcG); o.Err == nil {
					argv["go"] = []string{out}
				} else {
					skipped = append(skipped, ImplResult{Label: "go", Status: "failed", Note: "go build: " + firstLineOf(o.Stderr+o.Stdout)})
				}
			} else {
				skipped = append(skipped, ImplResult{Label: "go", Status: "skipped", Note: "go toolchain absent"})
			}
		}
	}
	// rust
	if ks.rustSrc != "" {
		srcR, err := writeSrc(dir, tag+".rs", ks.rustSrc)
		if err == nil {
			if bin, note := c.buildRust(srcR, tag); bin != "" {
				argv["rust"] = []string{bin}
			} else {
				st := "failed"
				if strings.Contains(note, "absent") {
					st = "skipped"
				}
				skipped = append(skipped, ImplResult{Label: "rust", Status: st, Note: note})
			}
		}
	}
	// python
	if ks.pySrc != "" {
		srcP, err := writeSrc(dir, tag+".py", ks.pySrc)
		if err == nil {
			if py, ok := lookPath("python3"); ok {
				argv["python3"] = []string{py, srcP}
			} else {
				skipped = append(skipped, ImplResult{Label: "python3", Status: "skipped", Note: "python3 absent"})
			}
		}
	}
	return skipped, argv
}

func (c *config) runKernelCase(ks kernelSpec, cs *Case) {
	skipped, argv := c.implsForKernel(ks.name, ks)
	order := []string{"vanta-vm", "vanta-opt", "vanta-native", "go", "rust", "python3"}
	skipByLabel := map[string]ImplResult{}
	for _, s := range skipped {
		skipByLabel[s.Label] = s
	}
	for _, label := range order {
		if av, ok := argv[label]; ok {
			cs.Impls = append(cs.Impls, c.runMedian(label, ks.timeout, nil, true, av[0], av[1:]...))
		} else if s, ok := skipByLabel[label]; ok {
			cs.Impls = append(cs.Impls, s)
		}
	}
	noteDisagreements(cs)
}

func suiteStatus(cases []Case) string {
	anyOK, anyBad := false, false
	for _, cs := range cases {
		for _, im := range cs.Impls {
			switch im.Status {
			case "ok":
				anyOK = true
			case "skipped", "unsupported":
				// neutral: does not poison the suite
			default:
				anyBad = true
			}
		}
	}
	switch {
	case anyOK && anyBad:
		return "partial"
	case anyOK:
		return "ok"
	case anyBad:
		return "failed"
	default:
		return "skipped"
	}
}

// ------------------------------------------------------------------ suite: compute

func (c *config) kernels() []kernelSpec {
	sz := c.sizes()
	mandelTimeout := 180 * time.Second
	if c.reduced {
		mandelTimeout = 60 * time.Second
	}
	return []kernelSpec{
		{
			name: "sieve", timeout: 60 * time.Second,
			vanta:   fmt.Sprintf(sieveVanta, sz.sieveN),
			goSrc:   fmt.Sprintf(sieveGo, sz.sieveN),
			rustSrc: fmt.Sprintf(sieveRust, sz.sieveN),
			pySrc:   fmt.Sprintf(sievePython, sz.sieveN),
		},
		{
			name: "fib_naive", timeout: 120 * time.Second,
			vanta:   fmt.Sprintf(fibVanta, sz.fibN),
			goSrc:   fmt.Sprintf(fibGo, sz.fibN),
			rustSrc: fmt.Sprintf(fibRust, sz.fibN),
			pySrc:   fmt.Sprintf(fibPython, sz.fibN),
		},
		{
			name: "mandelbrot_seq", timeout: mandelTimeout,
			vanta:   fmt.Sprintf(mandelVanta, sz.mandelW, sz.mandelH),
			goSrc:   fmt.Sprintf(mandelGo, sz.mandelW, sz.mandelH),
			rustSrc: fmt.Sprintf(mandelRust, sz.mandelW, sz.mandelH),
			pySrc:   fmt.Sprintf(mandelPython, sz.mandelW, sz.mandelH),
		},
		{
			name: "numeric_loop", timeout: 60 * time.Second,
			vanta:   fmt.Sprintf(numericVanta, sz.numericN),
			goSrc:   fmt.Sprintf(numericGo, sz.numericN),
			rustSrc: fmt.Sprintf(numericRust, sz.numericN),
			pySrc:   fmt.Sprintf(numericPython, sz.numericN),
		},
	}
}

func suiteCompute(c *config) SuiteResult {
	sz := c.sizes()
	sr := SuiteResult{Name: "compute", Note: fmt.Sprintf(
		"median of %d reps (+1 warm-up). sieve N=%d, fib naive n=%d, mandelbrot %dx%d single-threaded (sequential loops in every language; Vanta par-for is a different workload and is not claimed here), numeric loop %d iters.",
		c.reps, sz.sieveN, sz.fibN, sz.mandelW, sz.mandelH, sz.numericN)}
	for _, ks := range c.kernels() {
		cs := Case{Name: ks.name}
		c.runKernelCase(ks, &cs)
		sr.Cases = append(sr.Cases, cs)
	}
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

// ------------------------------------------------------------------ suite: memory

func suiteMemory(c *config) SuiteResult {
	sr := SuiteResult{Name: "memory", Note: "peak RSS best-effort, single (median-rep) run per impl; " + rssUnitNote()}
	sz := c.sizes()
	ksList := []kernelSpec{
		{
			name: "sieve", timeout: 60 * time.Second,
			vanta:   fmt.Sprintf(sieveVanta, sz.sieveN),
			goSrc:   fmt.Sprintf(sieveGo, sz.sieveN),
			rustSrc: fmt.Sprintf(sieveRust, sz.sieveN),
			pySrc:   fmt.Sprintf(sievePython, sz.sieveN),
		},
		{
			name: "mandelbrot_seq", timeout: 120 * time.Second,
			vanta:   fmt.Sprintf(mandelVanta, sz.mandelW, sz.mandelH),
			goSrc:   fmt.Sprintf(mandelGo, sz.mandelW, sz.mandelH),
			rustSrc: fmt.Sprintf(mandelRust, sz.mandelW, sz.mandelH),
			pySrc:   fmt.Sprintf(mandelPython, sz.mandelW, sz.mandelH),
		},
	}
	for _, ks := range ksList {
		cs := Case{Name: ks.name + "_peak_rss"}
		skipped, argv := c.implsForKernel("mem-"+ks.name, ks)
		skipByLabel := map[string]ImplResult{}
		for _, s := range skipped {
			skipByLabel[s.Label] = s
		}
		for _, label := range []string{"vanta-vm", "vanta-opt", "vanta-native", "go", "rust", "python3"} {
			if av, ok := argv[label]; ok {
				o := runTimed(ks.timeout, nil, av[0], av[1:]...)
				r := ImplResult{Label: label}
				switch {
				case o.Timeout:
					r.Status, r.Note = "timeout", "timed out"
				case o.Err != nil:
					r.Status, r.Note = "failed", firstLineOf(o.Stderr+o.Stdout)
				case o.RSSOK:
					r.Status = "ok"
					r.PeakRSSBytes = o.RSS
					r.MedianMs = o.Ms
					r.Output = strings.TrimSpace(o.Stdout)
				default:
					r.Status = "unsupported"
					r.Note = "rusage unavailable for this process on this OS"
				}
				cs.Impls = append(cs.Impls, r)
			} else if s, ok := skipByLabel[label]; ok {
				cs.Impls = append(cs.Impls, s)
			}
		}
		sr.Cases = append(sr.Cases, cs)
	}
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

// ------------------------------------------------------------------ suite: compile

func suiteCompile(c *config) SuiteResult {
	sr := SuiteResult{Name: "compile", Note: "wall time of `vanta build`; cold = fresh VANTA_CACHE_DIR per rep, warm = shared seeded cache, off = VANTA_NO_CACHE=1"}
	type cell struct {
		name    string
		src     string
		mode    string // cold|warm|off|native
		timeout time.Duration
	}
	hello := filepath.Join(c.root, "examples", "hello.vt")
	numeric := filepath.Join(c.root, "examples", "numeric.vt")
	cells := []cell{
		{"build_opt_hello_cold", hello, "cold", 120 * time.Second},
		{"build_opt_hello_warm", hello, "warm", 120 * time.Second},
		{"build_opt_hello_cache_off", hello, "off", 120 * time.Second},
		{"build_opt_numeric_cold", numeric, "cold", 180 * time.Second},
		{"build_opt_numeric_warm", numeric, "warm", 180 * time.Second},
	}
	if !c.reduced {
		cells = append(cells, cell{"build_native_hello", hello, "native", 180 * time.Second})
	}
	for _, cell := range cells {
		cs := Case{Name: cell.name}
		label := "vanta-" + cell.mode
		if _, err := os.Stat(cell.src); err != nil {
			cs.Impls = append(cs.Impls, ImplResult{Label: label, Status: "skipped", Note: "source missing: " + err.Error()})
			sr.Cases = append(sr.Cases, cs)
			continue
		}
		outBin := filepath.Join(c.subdir("compile"), cell.name+"-out")
		var build func(env []string) ImplResult
		switch cell.mode {
		case "cold":
			// Fresh cache dir per rep: cannot use runMedian warm-up
			// semantics (warm-up would seed the cache). Custom loop.
			build = func(env []string) ImplResult { return c.coldBuild(cell.name, cell.src, outBin, cell.timeout) }
		case "warm":
			warmCache := filepath.Join(c.work, "compile-warmcache")
			build = func(env []string) ImplResult {
				return c.runMedian(label, cell.timeout, []string{"VANTA_CACHE_DIR=" + warmCache}, true,
					c.vantaBin, "build", "--opt", cell.src, "-o", outBin)
			}
		case "off":
			build = func(env []string) ImplResult {
				return c.runMedian(label, cell.timeout, []string{"VANTA_NO_CACHE=1"}, true,
					c.vantaBin, "build", "--opt", cell.src, "-o", outBin)
			}
		case "native":
			build = func(env []string) ImplResult {
				return c.runMedian(label, cell.timeout, nil, true,
					c.vantaBin, "build", "--native", cell.src, "-o", outBin)
			}
		}
		cs.Impls = append(cs.Impls, build(nil))
		sr.Cases = append(sr.Cases, cs)
	}
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

func (c *config) coldBuild(name, src, outBin string, timeout time.Duration) ImplResult {
	var samples []float64
	for i := 0; i < c.reps; i++ {
		cache := filepath.Join(c.work, fmt.Sprintf("cold-%s-%d", name, i))
		_ = os.MkdirAll(cache, 0o755)
		o := runTimed(timeout, []string{"VANTA_CACHE_DIR=" + cache}, c.vantaBin, "build", "--opt", src, "-o", outBin)
		if o.Timeout {
			return ImplResult{Label: "vanta-cold", Status: "timeout", Note: "cold build timed out on rep " + fmt.Sprint(i+1)}
		}
		if o.Err != nil {
			return ImplResult{Label: "vanta-cold", Status: "failed", Note: firstLineOf(o.Stderr + o.Stdout)}
		}
		samples = append(samples, o.Ms)
	}
	s := summarizeMs(samples)
	return ImplResult{Label: "vanta-cold", Status: "ok", MedianMs: s.MedianMs, MinMs: s.MinMs, MaxMs: s.MaxMs, SamplesMs: samples}
}

// ------------------------------------------------------------------ suite: science

const scienceVanta = `
import "simd"
import "array"
let n = %d
let mut a = array.f64([])
let mut b = array.f64([])
for i in 0..n {
    for j in 0..n {
        a.push(float((i * 7 + j * 13) %% 17) * 0.125 - 1.0)
        b.push(float((i * 11 + j * 5) %% 13) * 0.0625 - 0.5)
    }
}
let c = simd.matmul(a, b, n, n, n)
print(int(c.sum() * 1000000.0))
print(int(c[0] * 1000000.0))
`

const sciencePython = `
import numpy as np
n = %d
i = np.arange(n).reshape(-1, 1)
j = np.arange(n).reshape(1, -1)
a = ((i * 7 + j * 13) %% 17) * 0.125 - 1.0
b = ((i * 11 + j * 5) %% 13) * 0.0625 - 0.5
c = a @ b
print(int(c.sum() * 1000000.0))
print(int(c[0, 0] * 1000000.0))
`

func suiteScience(c *config) SuiteResult {
	sz := c.sizes()
	sr := SuiteResult{Name: "science", Note: fmt.Sprintf(
		"matmul %dx%d with identical deterministic inputs; vanta via simd.matmul (--opt binary), reference via numpy @. Checksums printed as int(sum*1e6); numpy BLAS summation order differs from Vanta's ikj loop, so tiny relative differences are expected and recorded, not hidden.", sz.matmulN, sz.matmulN)}
	cs := Case{Name: "matmul_vs_numpy"}
	dir := c.subdir("science")
	py, pyOK := lookPath("python3")

	// numpy probe (honest skip when absent)
	numpyOK := false
	numpyNote := ""
	if pyOK {
		o := runTimed(20*time.Second, nil, py, "-c", "import numpy")
		numpyOK = o.Err == nil
		if !numpyOK {
			numpyNote = "numpy import failed: " + firstLineOf(o.Stderr)
		}
	} else {
		numpyNote = "python3 absent"
	}

	srcV, _ := writeSrc(dir, "matmul.vt", fmt.Sprintf(scienceVanta, sz.matmulN))
	// vanta-opt (timed)
	if bin, note := c.buildVanta(srcV, "opt", "science"); bin != "" {
		cs.Impls = append(cs.Impls, c.runMedian("vanta-opt", 120*time.Second, nil, true, bin))
	} else {
		cs.Impls = append(cs.Impls, ImplResult{Label: "vanta-opt", Status: "failed", Note: note})
	}
	// vanta-vm (timed, correctness cross-check)
	cs.Impls = append(cs.Impls, c.runMedian("vanta-vm", 180*time.Second, nil, true, c.vantaBin, "run", srcV))
	// numpy (timed when present)
	if numpyOK {
		srcP, _ := writeSrc(dir, "matmul.py", fmt.Sprintf(sciencePython, sz.matmulN))
		cs.Impls = append(cs.Impls, c.runMedian("numpy", 60*time.Second, nil, true, py, srcP))
	} else {
		cs.Impls = append(cs.Impls, ImplResult{Label: "numpy", Status: "skipped", Note: numpyNote})
	}

	// Cross-check: compare first-line checksums, record relative error.
	var sums = map[string]float64{}
	for _, im := range cs.Impls {
		if im.Status == "ok" {
			if n, ok := parseIntOutput(firstLineOf(im.Output)); ok {
				sums[im.Label] = float64(n)
			}
		}
	}
	if len(sums) >= 2 {
		base, ok := sums["numpy"]
		if !ok {
			for _, v := range sums {
				base = v
				ok = true
				break
			}
		}
		var parts []string
		for label, v := range sums {
			if label == "numpy" {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s vs numpy relerr=%.3g", label, relErr(v, base)))
		}
		sort.Strings(parts)
		cs.Note = "checksum agreement: " + strings.Join(parts, "; ")
	}
	sr.Cases = append(sr.Cases, cs)
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

// ------------------------------------------------------------------ suite: plot

func suitePlot(c *config) SuiteResult {
	plotDir := filepath.Join(c.root, "packages", "plot")
	sr := SuiteResult{Name: "plot"}
	cs := Case{Name: "plot_package"}
	if _, err := os.Stat(plotDir); err != nil {
		sr.Status = "skipped"
		sr.Note = "packages/plot is absent in this tree; there is no plot package to benchmark. Re-run after `vanta get plot` lands."
		cs.Impls = append(cs.Impls, ImplResult{Label: "plot", Status: "skipped", Note: "packages/plot absent"})
	} else {
		sr.Status = "skipped"
		sr.Note = "packages/plot exists but no PlotBench workload is implemented for it yet; reported honestly rather than inventing a chart workload."
		cs.Impls = append(cs.Impls, ImplResult{Label: "plot", Status: "skipped", Note: "workload not implemented"})
	}
	sr.Cases = append(sr.Cases, cs)
	return sr
}

// ------------------------------------------------------------------ suite: web

const webServerVanta = `
import "http"
import "time"
let srv = http.listen("127.0.0.1:0", fn(req) {
    if req.path == "/hello" {
        return "hello from vanta"
    }
    return http.response(404, "not found")
})
print(srv.addr())
time.sleep(600.0)
`

func suiteWeb(c *config) SuiteResult {
	sz := c.sizes()
	sr := SuiteResult{Name: "web", Note: fmt.Sprintf(
		"bounded loopback HTTP only (127.0.0.1, %d requests per rep). No external network. Server is a Vanta program run via `vanta run`; client is Go net/http in this harness.", sz.webReqs)}
	dir := c.subdir("web")

	// Case 1: external client against a long-lived Vanta server process.
	cs1 := Case{Name: "vanta_server_loopback"}
	cs1.Impls = append(cs1.Impls, c.webLoopback(dir, sz.webReqs))
	sr.Cases = append(sr.Cases, cs1)

	// Case 2: shipped self-test example (server+client in one program).
	cs2 := Case{Name: "http_server_example_selftest"}
	ex := filepath.Join(c.root, "examples", "http_server.vt")
	if _, err := os.Stat(ex); err == nil {
		cs2.Impls = append(cs2.Impls, c.runMedian("vanta-example", 60*time.Second, nil, true, c.vantaBin, "run", ex))
	} else {
		cs2.Impls = append(cs2.Impls, ImplResult{Label: "vanta-example", Status: "skipped", Note: "examples/http_server.vt missing"})
	}
	sr.Cases = append(sr.Cases, cs2)
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

func (c *config) webLoopback(dir string, reqs int) ImplResult {
	src, err := writeSrc(dir, "server.vt", webServerVanta)
	if err != nil {
		return ImplResult{Label: "vanta-http", Status: "failed", Note: err.Error()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.vantaBin, "run", src)
	cmd.Stdin = strings.NewReader("")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ImplResult{Label: "vanta-http", Status: "failed", Note: err.Error()}
	}
	if err := cmd.Start(); err != nil {
		return ImplResult{Label: "vanta-http", Status: "failed", Note: "start server: " + err.Error()}
	}
	defer func() {
		cancel()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	type lineRes struct {
		line string
		err  error
	}
	ch := make(chan lineRes, 1)
	go func() {
		l, e := bufio.NewReader(stdout).ReadString('\n')
		ch <- lineRes{l, e}
	}()
	var addr string
	select {
	case r := <-ch:
		if r.err != nil && strings.TrimSpace(r.line) == "" {
			return ImplResult{Label: "vanta-http", Status: "failed", Note: "server printed no address: " + r.err.Error()}
		}
		addr = strings.TrimSpace(r.line)
	case <-time.After(10 * time.Second):
		return ImplResult{Label: "vanta-http", Status: "timeout", Note: "server did not print an address within 10s"}
	}
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		return ImplResult{Label: "vanta-http", Status: "failed", Note: "unexpected server address line: " + addr}
	}
	url := "http://" + addr + "/hello"
	client := &http.Client{Timeout: 5 * time.Second}

	var samples []float64
	okCount := 0
	totalStart := time.Now()
	for i := 0; i < reqs; i++ {
		start := time.Now()
		resp, err := client.Get(url)
		durMs := float64(time.Since(start).Microseconds()) / 1000.0
		if err != nil {
			return ImplResult{Label: "vanta-http", Status: "failed", Note: fmt.Sprintf("request %d: %v", i+1, err)}
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "hello from vanta" {
			return ImplResult{Label: "vanta-http", Status: "failed",
				Note: fmt.Sprintf("request %d: status=%d body=%q", i+1, resp.StatusCode, string(body))}
		}
		samples = append(samples, durMs)
		okCount++
	}
	totalMs := float64(time.Since(totalStart).Microseconds()) / 1000.0
	s := summarizeMs(samples)
	return ImplResult{
		Label: "vanta-http", Status: "ok",
		MedianMs: s.MedianMs, MinMs: s.MinMs, MaxMs: s.MaxMs, SamplesMs: samples,
		Output: fmt.Sprintf("reqs=%d ok=%d median=%.2fms total=%.1fms throughput=%.1f req/s", okCount, okCount, s.MedianMs, totalMs, float64(okCount)/(totalMs/1000.0)),
		Note:   "loopback only; median is per-request client latency including connection setup (keep-alive default varies)",
	}
}

// ------------------------------------------------------------------ suite: daily

const dailyCSVVanta = `
import "csv"
import "io"
import "os"

let text = io.read_file(os.args[0])
match csv.parse_maps(text) {
    Ok(rows) => {
        let mut total = 0
        for row in rows {
            total += int(row["amount"] ?? "0")
        }
        print(total)
    },
    Err(e) => {
        eprint("bad CSV: " + csv.error_string(e))
        exit(1)
    },
}
`

const dailyCSVPython = `
import csv, sys
rows = list(csv.DictReader(open(sys.argv[1])))
print(sum(int(r["amount"]) for r in rows))
`

const dailyGrepVanta = `
import "io"
import "os"

let text = io.read_file(os.args[0])
let mut count = 0
for line in text.split("\n") {
    if line.contains("ERROR") { count += 1 }
}
print(count)
`

const dailyGrepPython = `
import sys
print(sum(1 for line in open(sys.argv[1]) if "ERROR" in line))
`

func suiteDaily(c *config) SuiteResult {
	sz := c.sizes()
	sr := SuiteResult{Name: "daily", Note: fmt.Sprintf(
		"everyday tasks with generated deterministic inputs (csv %d rows, log %d lines). Vanta csv task uses the shipped packages/csv package (csv.vt placed beside the program, the same resolution `vanta get` produces).", sz.csvRows, sz.logLines)}
	dir := c.subdir("daily")

	// CSV input.
	regions := []string{"north", "south", "east", "west"}
	var csvBuf strings.Builder
	csvBuf.WriteString("region,amount\r\n")
	for i := 0; i < sz.csvRows; i++ {
		fmt.Fprintf(&csvBuf, "%s,%d\r\n", regions[i%len(regions)], (i*37)%1000)
	}
	csvPath, _ := writeSrc(dir, "input.csv", csvBuf.String())

	py, pyOK := lookPath("python3")

	// csv -> sum case.
	cs1 := Case{Name: "csv_sum"}
	{
		proj := filepath.Join(dir, "csvproj")
		_ = os.MkdirAll(proj, 0o755)
		mainSrc, _ := writeSrc(proj, "main.vt", dailyCSVVanta)
		// csv.vt must sit beside main.vt (relative import resolution).
		csvPkg := filepath.Join(c.root, "packages", "csv", "csv.vt")
		data, err := os.ReadFile(csvPkg)
		if err != nil {
			cs1.Impls = append(cs1.Impls, ImplResult{Label: "vanta", Status: "skipped", Note: "packages/csv/csv.vt unreadable: " + err.Error()})
		} else {
			_ = os.WriteFile(filepath.Join(proj, "csv.vt"), data, 0o644)
			cs1.Impls = append(cs1.Impls, c.runMedian("vanta", 60*time.Second, nil, true, c.vantaBin, "run", mainSrc, csvPath))
		}
		if pyOK {
			srcP, _ := writeSrc(dir, "cs.py", dailyCSVPython)
			cs1.Impls = append(cs1.Impls, c.runMedian("python3", 60*time.Second, nil, true, py, srcP, csvPath))
		} else {
			cs1.Impls = append(cs1.Impls, ImplResult{Label: "python3", Status: "skipped", Note: "python3 absent"})
		}
		noteDisagreements(&cs1)
	}
	sr.Cases = append(sr.Cases, cs1)

	// grep-count case.
	var logBuf strings.Builder
	for i := 0; i < sz.logLines; i++ {
		switch {
		case i%17 == 3:
			fmt.Fprintf(&logBuf, "2026-01-01 ERROR failed job %d\n", i)
		case i%5 == 1:
			fmt.Fprintf(&logBuf, "2026-01-01 WARN retry %d\n", i)
		default:
			fmt.Fprintf(&logBuf, "2026-01-01 INFO ok %d\n", i)
		}
	}
	logPath, _ := writeSrc(dir, "input.log", logBuf.String())
	cs2 := Case{Name: "grep_error_count"}
	{
		srcV, _ := writeSrc(dir, "grep.vt", dailyGrepVanta)
		cs2.Impls = append(cs2.Impls, c.runMedian("vanta", 60*time.Second, nil, true, c.vantaBin, "run", srcV, logPath))
		if pyOK {
			srcP, _ := writeSrc(dir, "grep.py", dailyGrepPython)
			cs2.Impls = append(cs2.Impls, c.runMedian("python3", 60*time.Second, nil, true, py, srcP, logPath))
		} else {
			cs2.Impls = append(cs2.Impls, ImplResult{Label: "python3", Status: "skipped", Note: "python3 absent"})
		}
		noteDisagreements(&cs2)
	}
	sr.Cases = append(sr.Cases, cs2)
	sr.Status = suiteStatus(sr.Cases)
	return sr
}

// ------------------------------------------------------------------ suite: safety

func suiteSafety(c *config) SuiteResult {
	sr := SuiteResult{Name: "safety", Note: "existing test/fuzz entry points, reported as-is (pass/fail + duration). These are regression suites, not proofs."}
	type check struct {
		name    string
		timeout time.Duration
		dir     string // "" = repo root
		argv    []string
	}
	goBin, goOK := lookPath("go")
	checks := []check{}
	if goOK {
		checks = append(checks, check{
			name: "go_fuzz_regression_corpus", timeout: 300 * time.Second,
			argv: []string{goBin, "test", "-count=1", "-run", "TestFuzzRegressionCorpus", "."},
		})
		if !c.reduced {
			checks = append(checks, check{
				name: "go_fuzz_diff_and_invalid", timeout: 600 * time.Second,
				argv: []string{goBin, "test", "-count=1", "-run", "TestFuzzDiffBackends|TestFuzzInvalidPrograms", "."},
			})
		}
	}
	checks = append(checks, check{
		name: "vanta_test_csv_package", timeout: 120 * time.Second,
		argv: []string{c.vantaBin, "test", filepath.Join(c.root, "packages", "csv", "csv_test.vt")},
	})
	if !c.reduced {
		checks = append(checks, check{
			name: "vanta_test_log_package", timeout: 120 * time.Second,
			argv: []string{c.vantaBin, "test", filepath.Join(c.root, "packages", "log", "log_test.vt")},
		})
	}

	for _, chk := range checks {
		cs := Case{Name: chk.name}
		o := runTimedInDir(chk.timeout, c.root, chk.argv[0], chk.argv[1:]...)
		r := ImplResult{Label: "check"}
		switch {
		case o.Timeout:
			r.Status, r.Note = "timeout", "exceeded "+chk.timeout.String()
		case o.Err != nil:
			r.Status = "failed"
			r.Note = "tail: " + lastLines(o.Stderr+"\n"+o.Stdout, 3)
		default:
			r.Status = "ok"
			r.Output = lastLines(o.Stdout, 2)
		}
		r.MedianMs = o.Ms
		r.SamplesMs = []float64{o.Ms}
		cs.Impls = append(cs.Impls, r)
		sr.Cases = append(sr.Cases, cs)
	}
	if len(checks) == 0 {
		sr.Status = "skipped"
		sr.Note += " no checks could run (go absent?)"
	} else {
		sr.Status = suiteStatus(sr.Cases)
	}
	return sr
}

func runTimedInDir(timeout time.Duration, dir, name string, args ...string) runOutcome {
	// Same as runTimed but with a working directory (go test needs the
	// repo root). Reuses runTimed's capture by wrapping exec directly.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	o := runOutcome{Stdout: stdout.String(), Stderr: stderr.String(),
		Ms: float64(time.Since(start).Microseconds()) / 1000.0, Err: err}
	if ctx.Err() == context.DeadlineExceeded {
		o.Timeout = true
	}
	return o
}

// ------------------------------------------------------------------ suite: agent

func suiteAgent(c *config) SuiteResult {
	sr := SuiteResult{Name: "agent", Note: "invokes the existing AgentBench harness (src/tools/agentbench) on ONE task with its built-in scripted agent. Scripted = copies reference solutions; this validates harness plumbing end-to-end and is NOT an agent-capability result."}
	cs := Case{Name: "agentbench_one_task_scripted"}
	label := "agentbench-scripted"
	abDir := filepath.Join(c.root, "src", "tools", "agentbench", "cmd", "agentbench")
	if _, err := os.Stat(abDir); err != nil {
		cs.Impls = append(cs.Impls, ImplResult{Label: label, Status: "skipped", Note: "agentbench harness missing at " + abDir})
		sr.Cases = append(sr.Cases, cs)
		sr.Status = "skipped"
		return sr
	}
	abBin := filepath.Join(c.work, "agentbench-bin")
	o := runTimedInDir(180*time.Second, c.root, "go", "build", "-o", abBin, "./src/tools/agentbench/cmd/agentbench")
	if o.Err != nil {
		cs.Impls = append(cs.Impls, ImplResult{Label: label, Status: "failed", Note: "building agentbench: " + firstLineOf(o.Stderr+o.Stdout)})
		sr.Cases = append(sr.Cases, cs)
		sr.Status = "failed"
		return sr
	}
	outDir := filepath.Join(c.work, "agentbench-out")
	o = runTimedInDir(180*time.Second, c.root, abBin,
		"--track", "a", "--langs", "vanta", "--agent", "scripted",
		"--task", "num-01-fib", "--vanta-bin", c.vantaBin, "--out", outDir)
	r := ImplResult{Label: label, MedianMs: o.Ms, SamplesMs: []float64{o.Ms}}
	// Inventory output files honestly (names only, capped).
	var files []string
	_ = filepath.WalkDir(outDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	r.Output = fmt.Sprintf("exitErr=%v output_files=%d", o.Err != nil, len(files))
	if len(files) > 0 {
		short := make([]string, 0, len(files))
		for _, f := range files {
			short = append(short, filepath.Base(f))
			if len(short) >= 8 {
				break
			}
		}
		r.Note = "files: " + strings.Join(short, ", ")
	}
	switch {
	case o.Timeout:
		r.Status = "timeout"
	case o.Err != nil:
		r.Status = "failed"
		r.Note += " tail: " + lastLines(o.Stderr+"\n"+o.Stdout, 3)
	default:
		r.Status = "ok"
	}
	cs.Impls = append(cs.Impls, r)
	sr.Cases = append(sr.Cases, cs)
	sr.Status = suiteStatus(sr.Cases)
	return sr
}
