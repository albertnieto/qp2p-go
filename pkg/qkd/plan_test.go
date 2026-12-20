package qkd

import "testing"

func TestPlanLinks(t *testing.T) {
	det := DetectorOptions{Efficiency: 0.1, DarkCount: 6e-7}
	var prev int
	for _, km := range []float64{5, 25, 50, 75} {
		in := PlanInput{Channel: ChannelOptions{DistanceKm: km, AttenuationDBPerKm: 0.2, Noise: 0.01}, Detector: det}
		r, err := Plan(in)
		t.Logf("%v km: %+v err=%v", km, r, err)
		if km <= 5 && err != nil {
			t.Fatalf("%v km: no plan: %v", km, err)
		}
		if err == nil {
			if prev != 0 && r.Photons < prev/2 {
				t.Fatalf("%v km needs fewer pulses than a shorter link", km)
			}
			prev = r.Photons
		}
	}
}

// The plan must give a key when run in the simulation.
func TestPlanIsFollowedByAKey(t *testing.T) {
	ch := ChannelOptions{DistanceKm: 25, AttenuationDBPerKm: 0.2, Noise: 0.01}
	det := DetectorOptions{Efficiency: 0.5}
	r, err := Plan(PlanInput{Channel: ch, Detector: det, MaxPulses: 1 << 23})
	if err != nil {
		t.Fatal(err)
	}
	p := newPools(t)
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Channel: ch, Decoy: r.Decoy, Photons: r.Photons, TestBasisProb: r.TestBasisProb, KeyBlock: r.KeyBlock, TestBlock: r.TestBlock, MaxPhotons: 1 << 23},
		Config{PSK: p.b, Source: SourceDecoy, Detector: det, TestBasisProb: r.TestBasisProb, MaxPhotons: 1 << 23}, nil)
	defer o.close()
	mustSucceed(t, o)
	t.Logf("plan %+v, got %d secret bits", r, o.alice.Stats.SecretBits)
	if o.alice.Stats.SecretBits < r.ExpectedSecretBits/2 {
		t.Fatalf("got %d bits, plan expected %d", o.alice.Stats.SecretBits, r.ExpectedSecretBits)
	}
}
