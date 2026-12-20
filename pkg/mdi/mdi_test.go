package mdi

import "testing"

func smallParams(n int, eta float64) Params {
	p := DefaultParams()
	p.Pulses, p.EtaA, p.EtaB = n, eta, eta
	return p
}

// The bounds must never be on the wrong side of the true value. This is the
// property that matters; whether a key comes out is a separate question.
func TestSampledBoundsAreSound(t *testing.T) {
	t.Parallel()
	p := smallParams(6_000_000, 1)
	ch := HonestCharlie(0.8, 1e-6, 0.015)
	for run := 0; run < 3; run++ {
		c, truth, err := Simulate(p, ch)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Estimate(c, p, DefaultSecurity(), c.N[Z][0][0]/2)
		if err != nil {
			t.Fatal(err)
		}
		if r.S1Z.Lo == nil {
			t.Logf("run %d: no bounds (%s)", run, r.Why)
			continue
		}
		if r.S1Z.LoFloat() > float64(truth.Single[Z]) || r.S1X.LoFloat() > float64(truth.Single[X]) ||
			r.E1X.HiFloat() < float64(truth.Wrong1[X]) {
			t.Fatal("a bound is on the wrong side of the true value")
		}
	}
}

// A dishonest Charlie must never get a key out of the estimate.
func TestCheatingCharliesGetNoKey(t *testing.T) {
	t.Parallel()
	p := smallParams(6_000_000, 1)
	for name, ch := range map[string]Charlie{
		"always-succeed": AlwaysSucceedCharlie,
		"multi-photon":   MultiPhotonCharlie,
	} {
		c, _, err := Simulate(p, ch)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Estimate(c, p, DefaultSecurity(), c.N[Z][0][0]/2)
		if err != nil {
			t.Fatal(err)
		}
		if r.OK && r.KeyBits > 0 {
			t.Fatalf("%s: got a key of %d bits", name, r.KeyBits)
		}
	}
}
