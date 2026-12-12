package main

import "testing"

func TestMedian(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{5}, 5},
		{[]float64{1, 2, 3}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
		{[]float64{10, 1}, 5.5},
	}
	for _, c := range cases {
		if got := median(c.in); got != c.want {
			t.Errorf("median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	// median must not mutate its input order for callers that reuse it.
	in := []float64{3, 1, 2}
	_ = median(in)
	if in[0] != 3 {
		t.Errorf("median mutated input: %v", in)
	}
}

func TestMinF(t *testing.T) {
	if minF(nil) != 0 {
		t.Error("minF(nil) should be 0")
	}
	if minF([]float64{3, 1, 2}) != 1 {
		t.Error("minF wrong")
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine("\n\n  hello world  \nsecond"); got != "hello world" {
		t.Errorf("firstLine = %q", got)
	}
	if got := firstLine(""); got != "" {
		t.Errorf("firstLine empty = %q", got)
	}
}

func TestParseChipset(t *testing.T) {
	out := "Graphics/Displays:\n\n    Apple M5:\n\n      Chipset Model: Apple M5\n      Type: GPU\n"
	if got := parseChipset(out); got != "Apple M5" {
		t.Errorf("parseChipset = %q, want Apple M5", got)
	}
	if got := parseChipset("no gpu here\n"); got != "" {
		t.Errorf("parseChipset absent = %q, want empty", got)
	}
}

func TestParseLspciGPU(t *testing.T) {
	out := "00:02.0 VGA compatible controller: Intel Corporation UHD\n01:00.0 Audio device: NVIDIA\n"
	if got := parseLspciGPU(out); !contains(got, "Intel") {
		t.Errorf("parseLspciGPU = %q", got)
	}
	if got := parseLspciGPU("nothing\n"); got != "" {
		t.Errorf("parseLspciGPU absent = %q", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestMetalProbeHonesty guards the core promise of this tool: the Metal
// probe may report a compiler, but nothing in gpbench may claim a GPU
// timing. We check the baseline program templates are CPU-only (they must
// never reference gpu kernels) as a cheap regression tripwire.
func TestBaselinesAreCPUROnly(t *testing.T) {
	for _, p := range []string{matmulProg, vectorProg} {
		if contains(p, "gpu") {
			t.Errorf("baseline program must not mention gpu: %q", p)
		}
	}
}
