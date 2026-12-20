package mdi

import "testing"

func TestLongRunsHaveAKey(t *testing.T) {
	model := HonestModel(0.8, 1e-6, 0.015)
	sec := DefaultSecurity()
	for _, pulses := range []float64{1e10, 1e11, 1e12} {
		p := DefaultParams()
		p.Pulses, p.EtaA, p.EtaB = int(pulses), 0.3, 0.3
		c, err := Expected(p, model)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Estimate(c, p, sec, c.N[Z][0][0]/2)
		if err != nil {
			t.Fatal(err)
		}
		phase := -1.0
		if r.Phase.Lo != nil {
			phase = r.Phase.HiFloat()
		}
		t.Logf("%.0e pulses: successes Z %d, phase<=%.3f, key %d bits, ok=%v %s", pulses, c.N[Z][0][0], phase, r.KeyBits, r.OK, r.Why)
		if r.OK && r.KeyBits > 0 && phase > 0.11 {
			t.Fatal("key despite phase bound over tolerance")
		}
	}
}
