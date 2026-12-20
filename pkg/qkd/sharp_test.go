package qkd

import (
	"math"
	"testing"
)

// gammaPlus is Γ⁺ of Proposition 1 of arXiv:2410.04095 in float64.
func gammaPlus(x float64, n int, eps float64) float64 {
	kappa := 2 * math.Log(1/eps) / (9 * float64(n))
	if x > (1-2*kappa)/(1+kappa) {
		return 1 + eps
	}
	return (3*kappa + (1-2*kappa)*x + 3*math.Sqrt(kappa*(kappa+x-x*x))) / (1 + 4*kappa)
}

// The confidence bound must hold: for a binomial count with success chance p,
// the chance that Γ⁺(k/n) ≤ p is at most ε. The probability is computed
// exactly (log-space binomial mass), not by sampling.
func TestSharpConfidenceBoundHolds(t *testing.T) {
	logPMF := func(n, k int, p float64) float64 {
		a, _ := math.Lgamma(float64(n + 1))
		b, _ := math.Lgamma(float64(k + 1))
		c, _ := math.Lgamma(float64(n - k + 1))
		return a - b - c + float64(k)*math.Log(p) + float64(n-k)*math.Log1p(-p)
	}
	for _, n := range []int{200, 1000, 10000, 100000} {
		for _, eps := range []float64{1e-3, 1e-6, 1e-10} {
			for _, p := range []float64{0.001, 0.005, 0.01, 0.03, 0.1, 0.3, 0.5} {
				fail := 0.0
				for k := 0; k <= n; k++ {
					if gammaPlus(float64(k)/float64(n), n, eps) <= p {
						fail += math.Exp(logPMF(n, k, p))
					}
				}
				if fail > eps {
					t.Errorf("n=%d eps=%g p=%g: failure probability %g exceeds eps", n, eps, p, fail)
				}
			}
		}
	}
}

func TestSharpIsTighterThanSerfling(t *testing.T) {
	d := DefaultDecoyParams()
	sec := SecurityParams{MaxQBER: 0.11, EpsSec: 1e-10, EpsCor: 1e-15}
	for _, c := range []decoyCounts{
		{nX: [3]int{40000, 20000, 900}, nZ: [3]int{8000, 4000, 180}, mZ: [3]int{120, 70, 40}},
		{nX: [3]int{150000, 75000, 3000}, nZ: [3]int{30000, 15000, 600}, mZ: [3]int{300, 150, 90}},
	} {
		cons := decoyEstimate(c, d, sec, BoundConservative)
		sharp := decoyEstimate(c, d, sec, BoundSharp)
		if !cons.ok || !sharp.ok {
			t.Fatalf("estimate failed: %s / %s", cons.why, sharp.why)
		}
		t.Logf("phase bound: conservative %.4f, sharp %.4f", cons.phi.HiFloat(), sharp.phi.HiFloat())
		if sharp.phi.HiFloat() > cons.phi.HiFloat() {
			t.Fatalf("sharp bound %v is looser than Serfling %v", sharp.phi.HiFloat(), cons.phi.HiFloat())
		}
	}
}

func TestSharpBoundOnSimulatedLink(t *testing.T) {
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	c, tr := simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, false, DefaultKeyBlock, DefaultTestBlock)
	rs := decoyEstimate(c, dp, sec, BoundSharp)
	if !rs.ok || rs.s1X.LoFloat() > float64(tr.single) {
		t.Fatalf("sharp bound failed or above truth: ok=%v %s", rs.ok, rs.why)
	}
	if rs.keyLength(0, sec.EpsCor) <= 0 {
		t.Fatal("no key")
	}
	// Zero observed errors must still give an answer (γ of the paper cannot).
	c.mZ = [3]int{}
	if r := decoyEstimate(c, dp, sec, BoundSharp); !r.ok {
		t.Fatalf("sharp bound refused zero errors: %s", r.why)
	}
	// A photon-number-splitting attack leaves no key.
	c, _ = simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, true, 0, 0)
	if r := decoyEstimate(c, dp, sec, BoundSharp); r.ok && r.keyLength(0, sec.EpsCor) > 0 {
		t.Fatal("PNS attack left a key in sharp mode")
	}
}

func TestDecoyExchangeSharpBound(t *testing.T) {
	p := newPools(t)
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Bound: BoundSharp, Channel: ch},
		Config{PSK: p.b, Source: SourceDecoy, Bound: BoundSharp}, nil)
	defer o.close()
	mustSucceed(t, o)
}
