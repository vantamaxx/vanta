// Command gpbench measures Vanta's CPU (SIMD) baselines and probes the
// host toolchain for GPU compute support — honestly.
//
// It never reports GPU timings. The GPU section of the JSON records only
// what feature-detection probes actually observed (tool present? header
// present? probe compile succeeded?) and always sets
// "gpu_compute_benchmarked": false, because gpbench runs no GPU kernels.
// See docs/gpu.md for the integration evaluation this probes feed.
//
// Usage:
//
//	gpbench [-vanta <path>] [-reps N] [-reduced] [-out <file.json>]
//
// CPU baselines run small Vanta programs (simd.matmul, simd.dot vector
// work) through the built vanta binary's VM and --opt backends and report
// medians. Exit code is 0 when detection completed (even if every GPU
// route is unavailable — that is a finding, not a failure), 1 when the
// vanta binary is missing or a baseline program fails.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ------------------------------------------------------------------ report

type probe struct {
	Name   string `json:"name"`
	Found  bool   `json:"found"`
	Detail string `json:"detail,omitempty"`
}

type toolchain struct {
	Clang  probe   `json:"clang"`
	Metal  probe   `json:"metal"`
	Nvcc   probe   `json:"nvcc"`
	CUDA   probe   `json:"cuda_headers"`
	Vulkan probe   `json:"vulkan"`
	Molten probe   `json:"moltenvk"`
	Probes []probe `json:"probes"`
}

type baselineResult struct {
	Backend   string    `json:"backend"`
	MedianMs  float64   `json:"median_ms"`
	MinMs     float64   `json:"min_ms"`
	SamplesMs []float64 `json:"samples_ms"`
	Output    string    `json:"output"`
	Status    string    `json:"status"` // ok | failed | skipped
	Note      string    `json:"note,omitempty"`
}

type baseline struct {
	Name    string           `json:"name"`
	Work    string           `json:"work"`
	Results []baselineResult `json:"results"`
}

type report struct {
	Schema      int            `json:"schema"`
	GeneratedAt string         `json:"generated_at"`
	Host        map[string]any `json:"host"`
	Toolchain   toolchain      `json:"toolchain"`
	GPU         map[string]any `json:"gpu"`
	CPU         []baseline     `json:"cpu_baselines"`
	Vanta       string         `json:"vanta_version"`
}

const schemaVersion = 1

// ------------------------------------------------------------------ stats

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return 0.5 * (s[n/2-1] + s[n/2])
}

func minF(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	m := xs[0]
	for _, x := range xs[1:] {
		if x < m {
			m = x
		}
	}
	return m
}

// firstLine returns the first non-empty line of s, trimmed.
func firstLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}

// parseChipset extracts a GPU/display chipset name from
// `system_profiler SPDisplaysDataType` style output. Returns "" if absent.
func parseChipset(out string) string {
	for _, ln := range strings.Split(out, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "Chipset Model:") {
			return strings.TrimSpace(strings.TrimPrefix(t, "Chipset Model:"))
		}
	}
	return ""
}

// parseLspciGPU picks the first VGA/3D controller line from lspci output.
func parseLspciGPU(out string) string {
	for _, ln := range strings.Split(out, "\n") {
		if strings.Contains(ln, "VGA compatible controller") || strings.Contains(ln, "3D controller") {
			return strings.TrimSpace(ln)
		}
	}
	return ""
}

// ------------------------------------------------------------------ exec helpers

func runCmd(timeout time.Duration, name string, args ...string) (string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return string(out), code
}

func lookPath(name string) (string, bool) {
	p, err := exec.LookPath(name)
	return p, err == nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ------------------------------------------------------------------ probes

func probeClang() probe {
	for _, cc := range []string{"clang", "cc"} {
		if p, ok := lookPath(cc); ok {
			out, code := runCmd(10*time.Second, p, "--version")
			return probe{Name: cc, Found: code == 0, Detail: firstLine(out)}
		}
	}
	return probe{Name: "clang", Found: false, Detail: "neither clang nor cc in PATH"}
}

// probeMetalCompile tries to actually compile a trivial Metal kernel.
// Success only proves the Metal compiler is installed; it says nothing
// about running a kernel, and gpbench never claims otherwise.
func probeMetalCompile(dir string) probe {
	src := filepath.Join(dir, "probe.metal")
	body := "#include <metal_stdlib>\nusing namespace metal;\nkernel void probeKernel(device float* a) { a[0] = 1.0; }\n"
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		return probe{Name: "metal_compile", Found: false, Detail: err.Error()}
	}
	// Preferred: the SDK's metal front-end via xcrun.
	if xcrun, ok := lookPath("xcrun"); ok {
		metallib := filepath.Join(dir, "probe.metallib")
		out, code := runCmd(30*time.Second, xcrun, "-sdk", "macosx", "metal", "-c", src, "-o", metallib)
		return probe{Name: "metal_compile", Found: code == 0, Detail: firstLine(out)}
	}
	if clang, ok := lookPath("clang"); ok {
		out, code := runCmd(30*time.Second, clang, "-x", "metal", "-fsyntax-only", src)
		return probe{Name: "metal_compile", Found: code == 0, Detail: firstLine(out)}
	}
	return probe{Name: "metal_compile", Found: false, Detail: "no xcrun and no clang available to try"}
}

func sdkPath() string {
	if xcrun, ok := lookPath("xcrun"); ok {
		out, code := runCmd(10*time.Second, xcrun, "--show-sdk-path")
		if code == 0 {
			return strings.TrimSpace(firstLine(out))
		}
	}
	return ""
}

func detectToolchain(work string) toolchain {
	var tc toolchain
	tc.Clang = probeClang()

	// Metal: compiler probe + SDK framework headers (both must be
	// observed independently; a compile-only success is still only a
	// compiler claim and is labelled as such in Detail).
	tc.Metal = probeMetalCompile(work)
	sdk := sdkPath()
	metalHdr := ""
	if sdk != "" {
		metalHdr = filepath.Join(sdk, "System", "Library", "Frameworks", "Metal.framework", "Headers", "Metal.h")
	}
	hdrFound := metalHdr != "" && fileExists(metalHdr)
	tc.Probes = append(tc.Probes, probe{
		Name:  "metal_sdk_headers",
		Found: hdrFound,
		Detail: func() string {
			if hdrFound {
				return metalHdr
			}
			return "Metal.framework Headers/Metal.h not found under SDK"
		}(),
	})
	if tc.Metal.Found && hdrFound {
		tc.Metal.Detail = "metal compiler accepted a trivial kernel; SDK headers present. Compile probe only — no kernel was run."
	} else if tc.Metal.Found {
		tc.Metal.Detail = "metal compiler accepted a trivial kernel but SDK headers not found. Compile probe only — no kernel was run."
	}

	// CUDA: nvcc binary + runtime headers.
	if p, ok := lookPath("nvcc"); ok {
		out, code := runCmd(15*time.Second, p, "--version")
		tc.Nvcc = probe{Name: "nvcc", Found: code == 0, Detail: firstLine(out)}
	} else {
		tc.Nvcc = probe{Name: "nvcc", Found: false, Detail: "nvcc not in PATH"}
	}
	cudaHdr := ""
	for _, cand := range []string{
		"/usr/local/cuda/include/cuda_runtime.h",
		"/opt/cuda/include/cuda_runtime.h",
		"/usr/include/cuda_runtime.h",
	} {
		if fileExists(cand) {
			cudaHdr = cand
			break
		}
	}
	tc.CUDA = probe{Name: "cuda_headers", Found: cudaHdr != "", Detail: func() string {
		if cudaHdr != "" {
			return cudaHdr
		}
		return "cuda_runtime.h not found in checked prefixes (/usr/local/cuda, /opt/cuda, /usr/include)"
	}()}

	// Vulkan: loader tool + headers + (macOS) MoltenVK ICD.
	if p, ok := lookPath("vulkaninfo"); ok {
		out, code := runCmd(15*time.Second, p, "--summary")
		tc.Vulkan = probe{Name: "vulkaninfo", Found: code == 0, Detail: firstLine(out)}
	} else {
		tc.Vulkan = probe{Name: "vulkaninfo", Found: false, Detail: "vulkaninfo not in PATH"}
	}
	vkHdr := ""
	for _, cand := range []string{
		"/usr/local/include/vulkan/vulkan.h",
		"/opt/homebrew/include/vulkan/vulkan.h",
		"/usr/include/vulkan/vulkan.h",
	} {
		if fileExists(cand) {
			vkHdr = cand
			break
		}
	}
	tc.Probes = append(tc.Probes, probe{Name: "vulkan_headers", Found: vkHdr != "", Detail: func() string {
		if vkHdr != "" {
			return vkHdr
		}
		return "vulkan/vulkan.h not found in checked prefixes"
	}()})
	molten := ""
	for _, cand := range []string{
		"/usr/local/share/vulkan/icd.d/MoltenVK_icd.json",
		"/opt/homebrew/share/vulkan/icd.d/MoltenVK_icd.json",
	} {
		if fileExists(cand) {
			molten = cand
			break
		}
	}
	tc.Molten = probe{Name: "moltenvk_icd", Found: molten != "", Detail: func() string {
		if molten != "" {
			return molten
		}
		return "MoltenVK_icd.json not found in checked prefixes"
	}()}

	return tc
}

func hostGPU() probe {
	switch runtime.GOOS {
	case "darwin":
		out, _ := runCmd(20*time.Second, "system_profiler", "SPDisplaysDataType")
		name := parseChipset(out)
		return probe{Name: "host_display_gpu", Found: name != "", Detail: name}
	case "linux":
		out, _ := runCmd(10*time.Second, "lspci")
		name := parseLspciGPU(out)
		return probe{Name: "host_display_gpu", Found: name != "", Detail: name}
	default:
		return probe{Name: "host_display_gpu", Found: false, Detail: "unsupported OS for host GPU probe"}
	}
}

func hostInfo() map[string]any {
	uname, _ := runCmd(5*time.Second, "uname", "-a")
	m := map[string]any{
		"goos":   runtime.GOOS,
		"goarch": runtime.GOARCH,
		"uname":  strings.TrimSpace(firstLine(uname)),
	}
	cpu := ""
	if runtime.GOOS == "darwin" {
		out, _ := runCmd(5*time.Second, "sysctl", "-n", "machdep.cpu.brand_string")
		cpu = strings.TrimSpace(firstLine(out))
	} else if runtime.GOOS == "linux" {
		out, _ := runCmd(5*time.Second, "lscpu")
		for _, ln := range strings.Split(out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "Model name") {
				cpu = strings.TrimSpace(ln)
				break
			}
		}
	}
	m["cpu"] = cpu
	m["ncpu_logical"] = runtime.NumCPU()
	return m
}

// ------------------------------------------------------------------ CPU baselines

const matmulProg = `
import "simd"
import "array"
let n = %d
let mut a = array.f64([])
let mut b = array.f64([])
for i in 0..(n * n) {
    a.push(float(i %% 13) * 0.125 + 0.5)
    b.push(float(i %% 7) * 0.25 + 0.25)
}
let c = simd.matmul(a, b, n, n, n)
print(int(c.sum() * 1000.0))
`

const vectorProg = `
import "simd"
import "array"
let n = %d
let mut a = array.f64([])
let mut b = array.f64([])
for i in 0..n {
    a.push(float(i %% 100) * 0.5)
    b.push(float((i + 7) %% 100) * 0.25)
}
let mut acc = 0.0
for _ in 0..%d {
    acc += simd.dot(a, b)
}
print(int(acc))
`

func runBaseline(work, vanta string, prog string, reps int, opt bool) baselineResult {
	path := filepath.Join(work, "baseline.vt")
	if err := os.WriteFile(path, []byte(prog), 0o644); err != nil {
		return baselineResult{Status: "failed", Note: err.Error()}
	}
	mode := "vm"
	var argv []string
	if opt {
		mode = "opt"
		outBin := filepath.Join(work, "baseline-opt")
		if out, code := runCmd(60*time.Second, vanta, "build", "--opt", path, "-o", outBin); code != 0 {
			return baselineResult{Backend: mode, Status: "failed", Note: "build --opt failed: " + firstLine(out)}
		}
		argv = []string{outBin}
	} else {
		argv = []string{vanta, "run", "--fast", path}
	}
	// One warm-up run (cold page cache / first-exec assessment skew).
	if out, code := runCmd(60*time.Second, argv[0], argv[1:]...); code != 0 {
		return baselineResult{Backend: mode, Status: "failed", Note: "warm-up failed: " + firstLine(out)}
	}
	var samples []float64
	var lastOut string
	for i := 0; i < reps; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		start := time.Now()
		out, err := cmd.Output()
		dur := float64(time.Since(start).Microseconds()) / 1000.0
		cancel()
		if err != nil {
			return baselineResult{Backend: mode, Status: "failed", Note: err.Error()}
		}
		trimmed := strings.TrimSpace(string(out))
		if i == 0 {
			lastOut = trimmed
		} else if trimmed != lastOut {
			return baselineResult{Backend: mode, Status: "failed", Note: fmt.Sprintf("inconsistent output: %q vs %q", lastOut, trimmed)}
		}
		samples = append(samples, dur)
	}
	return baselineResult{
		Backend: mode, MedianMs: median(samples), MinMs: minF(samples),
		SamplesMs: samples, Output: lastOut, Status: "ok",
	}
}

func cpuBaselines(work, vanta string, reps int, reduced bool) []baseline {
	nMat, nVec, vecReps := 192, 500000, 5
	if reduced {
		nMat, nVec, vecReps = 96, 100000, 3
	}
	mm := fmt.Sprintf(matmulProg, nMat)
	vec := fmt.Sprintf(vectorProg, nVec, vecReps)
	return []baseline{
		{
			Name: "simd_matmul",
			Work: fmt.Sprintf("%dx%dx%d matmul via simd.matmul", nMat, nMat, nMat),
			Results: []baselineResult{
				runBaseline(work, vanta, mm, reps, false),
				runBaseline(work, vanta, mm, reps, true),
			},
		},
		{
			Name: "simd_dot",
			Work: fmt.Sprintf("simd.dot over %d elems x %d reps", nVec, vecReps),
			Results: []baselineResult{
				runBaseline(work, vanta, vec, reps, false),
				runBaseline(work, vanta, vec, reps, true),
			},
		},
	}
}

// ------------------------------------------------------------------ main

func main() {
	vantaBin := flag.String("vanta", "", "vanta binary (default: $VANTA_BIN, ./vanta, PATH)")
	reps := flag.Int("reps", 3, "timed repetitions per baseline cell")
	reduced := flag.Bool("reduced", false, "smaller workloads (fast smoke)")
	outPath := flag.String("out", "", "write JSON report to this file (default: stdout)")
	flag.Parse()

	vanta := *vantaBin
	if vanta == "" {
		vanta = os.Getenv("VANTA_BIN")
	}
	if vanta == "" {
		if fileExists("./vanta") {
			vanta = "./vanta"
		} else if p, ok := lookPath("vanta"); ok {
			vanta = p
		} else {
			fmt.Fprintln(os.Stderr, "gpbench: no vanta binary found (use -vanta, $VANTA_BIN, ./vanta, or PATH)")
			os.Exit(1)
		}
	}

	work, err := os.MkdirTemp("", "gpbench-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "gpbench:", err)
		os.Exit(1)
	}
	defer os.RemoveAll(work)

	verOut, _ := runCmd(10*time.Second, vanta, "version")
	rep := report{
		Schema:      schemaVersion,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Vanta:       strings.TrimSpace(firstLine(verOut)),
		Host:        hostInfo(),
	}
	rep.Toolchain = detectToolchain(work)
	gpuProbe := hostGPU()
	rep.Toolchain.Probes = append(rep.Toolchain.Probes, gpuProbe)
	rep.GPU = map[string]any{
		"gpu_compute_benchmarked": false,
		"gpu_kernels_run":         0,
		"note":                    "gpbench runs no GPU kernels and reports no GPU timings. Availability fields record only observed toolchain probes (compiler/headers/ICD presence). See docs/gpu.md.",
	}
	rep.CPU = cpuBaselines(work, vanta, *reps, *reduced)

	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "gpbench:", err)
		os.Exit(1)
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "gpbench:", err)
			os.Exit(1)
		}
		fmt.Printf("gpbench: wrote %s\n", *outPath)
	} else {
		fmt.Println(string(data))
	}

	// Fail loudly if any baseline that should have run failed.
	for _, b := range rep.CPU {
		for _, r := range b.Results {
			if r.Status == "failed" {
				fmt.Fprintf(os.Stderr, "gpbench: baseline %s/%s failed: %s\n", b.Name, r.Backend, r.Note)
				os.Exit(1)
			}
		}
	}
}
