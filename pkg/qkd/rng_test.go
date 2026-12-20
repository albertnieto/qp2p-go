package qkd

import (
	"math"
	"testing"

	"github.com/albertnieto/qp2p-go/internal/ival"
)

func withWords(ws []uint64, f func()) {
	old := randWord
	i := 0
	randWord = func() uint64 {
		if i >= len(ws) {
			panic("out of test words")
		}
		i++
		return ws[i-1]
	}
	defer func() { randWord = old }()
	f()
}

// p = 0.5 + 2^-70 has a fractional part below 2^-64, so the word comparison
// alone cannot decide when u equals the threshold word.
func TestBernoulliResolvesFractionExactly(t *testing.T) {
	p := 0.5 + math.Ldexp(1, -52) // T = 2^63 + 2^12, an integer
	withWords([]uint64{1 << 63}, func() {
		if !bernoulli(p) {
			t.Fatal("u below threshold must give true")
		}
	})
	// p with fractional T: p = 2^-70 -> T = 2^-6, floor 0, frac 2^-6.
	p = math.Ldexp(1, -70)
	withWords([]uint64{0, 0}, func() { // u == floor(T) -> second draw decides with p' = 2^-6
		if !bernoulli(p) { // second word 0 < 2^58 → true
			t.Fatal("expected true after fraction retry")
		}
	})
	withWords([]uint64{0, ^uint64(0)}, func() {
		if bernoulli(p) {
			t.Fatal("expected false after fraction retry")
		}
	})
	withWords([]uint64{1}, func() {
		if bernoulli(p) {
			t.Fatal("u above floor(T) must give false")
		}
	})
	if bernoulli(0) || !bernoulli(1) || bernoulli(math.NaN()) || bernoulli(-1) {
		t.Fatal("edge probabilities")
	}
}

func TestBernoulliFrequency(t *testing.T) {
	for _, p := range []float64{0.3, 0.01, 0.9999} {
		const n = 400000
		got := rate(n, func() bool { return bernoulli(p) })
		sd := math.Sqrt(p * (1 - p) / n)
		if math.Abs(got-p) > 6*sd {
			t.Fatalf("p=%v: frequency %v", p, got)
		}
	}
}

func TestPoissonDistribution(t *testing.T) {
	for _, mu := range []float64{0.1, 0.5, 3, 10} {
		const n = 400000
		counts := make([]int, 200)
		for i := 0; i < n; i++ {
			counts[poisson(mu)]++
		}
		pmf := math.Exp(-mu)
		chi, df := 0.0, 0
		for k := 0; k < 60; k++ {
			exp := pmf * n
			if exp >= 20 {
				chi += (float64(counts[k]) - exp) * (float64(counts[k]) - exp) / exp
				df++
			}
			pmf *= mu / float64(k+1)
		}
		// 6-sigma bound on a chi-square with df degrees of freedom.
		if chi > float64(df)+6*math.Sqrt(2*float64(df)) {
			t.Fatalf("mu=%v: chi-square %.1f with %d degrees of freedom", mu, chi, df)
		}
	}
}

func TestIntensityDistribution(t *testing.T) {
	d := DefaultDecoyParams()
	const n = 400000
	var c [3]int
	for i := 0; i < n; i++ {
		c[d.sampleIntensity()]++
	}
	p := d.probs()
	for k := range c {
		sd := math.Sqrt(p[k] * (1 - p[k]) / n)
		if math.Abs(float64(c[k])/n-p[k]) > 6*sd {
			t.Fatalf("intensity %d frequency %v, want %v", k, float64(c[k])/n, p[k])
		}
	}
}

// The slow path must agree with exact comparison when the first word is close
// to a threshold.
func TestDiscreteSlowPath(t *testing.T) {
	half := ival.Float(0.5)
	d := newDiscrete([]ival.I{half})
	// U = 0.5 - 2^-70: first word is 2^63-1... use words (2^63 - 1, max) → U just below 0.5
	withWords([]uint64{1<<63 - 1, ^uint64(0)}, func() {
		if d.sample() != 0 {
			t.Fatal("U < 0.5 must give 0")
		}
	})
	// U = 0.5 exactly (words 2^63, 0): not less than 0.5 → index 1 (needs 8 words: ambiguous until the cap)
	ws := []uint64{1 << 63, 0, 0, 0, 0, 0, 0, 0}
	withWords(ws, func() {
		if d.sample() != 1 {
			t.Fatal("U = 0.5 must give 1")
		}
	})
	withWords([]uint64{1 << 63, 0, 5}, func() {
		if d.sample() != 1 {
			t.Fatal("U > 0.5 must give 1")
		}
	})
}
