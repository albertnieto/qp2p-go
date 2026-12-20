package mdi

import (
	"math"
	"math/rand"
	"testing"
)

func longRun(t *testing.T, pulses float64, model func(basis, na, nb int) (float64, float64)) Result {
	t.Helper()
	p := DefaultParams()
	p.Pulses, p.EtaA, p.EtaB = int(pulses), 0.3, 0.3
	c, err := Expected(p, model)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Estimate(c, p, DefaultSecurity(), c.N[Z][0][0]/2)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// With exact expected counts (no random fluctuation, but the finite-size
// intervals are still applied) an honest relay gives a certified key once
// enough pulses are sent. 1e12 pulses is about four hours at 75 MHz.
func TestLongRunsHaveAKey(t *testing.T) {
	t.Parallel()
	model := HonestModel(0.8, 1e-6, 0.015)
	for _, pulses := range []float64{1e11, 3e11, 1e12} {
		r := longRun(t, pulses, model)
		ph := -1.0
		if r.Phase.Lo != nil {
			ph = r.Phase.HiFloat()
		}
		t.Logf("%.0e pulses: phase<=%.3f, key %d bits, ok=%v %s", pulses, ph, r.KeyBits, r.OK, r.Why)
		if pulses == 1e12 && (!r.OK || r.KeyBits < 1_000_000) {
			t.Fatalf("no key at 1e12 pulses: %s", r.Why)
		}
		if r.OK && ph > 0.11 {
			t.Fatal("key although the phase bound is above the tolerance")
		}
	}
}

// A relay that is noisy (misalignment 8%) or that lets every many-photon
// event succeed must not give a key, however long the run.
func TestLongRunsOfBadRelaysGiveNoKey(t *testing.T) {
	t.Parallel()
	noisy := HonestModel(0.8, 1e-6, 0.08)
	if r := longRun(t, 1e12, noisy); r.OK {
		t.Fatalf("noisy relay gave a key of %d bits", r.KeyBits)
	}
	honest := HonestModel(0.8, 1e-6, 0.015)
	greedy := func(basis, na, nb int) (float64, float64) {
		if na+nb >= 2 {
			return 1, 0.5
		}
		return honest(basis, na, nb)
	}
	if r := longRun(t, 1e12, greedy); r.OK {
		t.Fatalf("multi-photon relay gave a key of %d bits", r.KeyBits)
	}
	// A relay that keeps the single-photon pairs honest but is wrong on the
	// test basis only (it can tell bases apart, which the model forbids, but
	// the estimate must still catch it).
	biased := func(basis, na, nb int) (float64, float64) {
		s, e := honest(basis, na, nb)
		if basis == X && na == 1 && nb == 1 {
			e = 0.3
		}
		return s, e
	}
	if r := longRun(t, 1e12, biased); r.OK {
		t.Fatalf("test-basis-biased relay gave a key of %d bits", r.KeyBits)
	}
}

// Random fluctuation of the counts (normal approximation of the count noise)
// must not break the estimate: the key stays certified and the bounds on the
// single-photon numbers stay on the safe side of the true values.
func TestFluctuatingLongRunsStaySound(t *testing.T) {
	t.Parallel()
	model := HonestModel(0.8, 1e-6, 0.015)
	p := DefaultParams()
	p.Pulses, p.EtaA, p.EtaB = 1e12, 0.3, 0.3
	c0, err := Expected(p, model)
	if err != nil {
		t.Fatal(err)
	}
	probs := p.Decoy.Probs()
	pois1 := func(mu float64) float64 { return mu * math.Exp(-mu) }
	var share float64
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			share += probs[a] * probs[b] * pois1(p.Decoy.Mu[a]) * pois1(p.Decoy.Mu[b])
		}
	}
	y11 := p.EtaA * p.EtaB * 0.8 * 0.8 / 2
	trueS := float64(c0.Sent[X]) * share * y11
	rng := rand.New(rand.NewSource(1))
	noisy := func(x int) int { return int(float64(x) + rng.NormFloat64()*math.Sqrt(float64(x))) }
	for run := 0; run < 3; run++ {
		c := c0
		for basis := 0; basis < 2; basis++ {
			for a := 0; a < 3; a++ {
				for b := 0; b < 3; b++ {
					c.N[basis][a][b] = noisy(c0.N[basis][a][b])
					c.Err[basis][a][b] = noisy(c0.Err[basis][a][b])
				}
			}
		}
		r, err := Estimate(c, p, DefaultSecurity(), c.N[Z][0][0]/2)
		if err != nil {
			t.Fatal(err)
		}
		if !r.OK {
			t.Fatalf("run %d: no key: %s", run, r.Why)
		}
		if r.S1X.LoFloat() > trueS || r.E1X.HiFloat() < 0.015*trueS {
			t.Fatalf("run %d: bound on the wrong side (S1X %.0f vs %.0f, E1X %.0f vs %.0f)",
				run, r.S1X.LoFloat(), trueS, r.E1X.HiFloat(), 0.015*trueS)
		}
	}
}
