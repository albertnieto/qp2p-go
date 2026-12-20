package qkd

import (
	"math/rand"
	"testing"
)

// Key lengths must never grow when the situation gets worse for Alice and
// Bob: more information leaked, or fewer samples.
func TestSingleKeyLengthMonotone(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	sec := SecurityParams{}.withDefaults()
	for i := 0; i < 300; i++ {
		n, k, leak := 2000+rng.Intn(200000), 500+rng.Intn(50000), rng.Intn(60000)
		base := secretKeyLength(n, k, leak, sec)
		if secretKeyLength(n, k, leak+1+rng.Intn(5000), sec) > base {
			t.Fatalf("more leakage increased the key (n=%d k=%d leak=%d)", n, k, leak)
		}
		if secretKeyLength(n-1-rng.Intn(1000), k, leak, sec) > base {
			t.Fatalf("fewer key bits increased the key (n=%d k=%d)", n, k)
		}
		if secretKeyLength(n, k-1-rng.Intn(100), leak, sec) > base {
			t.Fatalf("fewer test bits increased the key (n=%d k=%d)", n, k)
		}
	}
}

func TestDecoyKeyLengthMonotone(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	for _, mode := range []DecoyBound{BoundConservative, BoundPaper} {
		checked := 0
		for i := 0; i < 200; i++ {
			// plausible statistics: intensity shares 0.5/0.25/0.25 and gains 0.05/0.01/0.0001
			nx := 100000 + rng.Intn(200000)
			nz := 20000 + rng.Intn(40000)
			var c decoyCounts
			gain := [3]float64{0.05, 0.011, 0.0001}
			share := [3]float64{0.5, 0.25, 0.25}
			var wx, wz float64
			for k := range gain {
				wx += share[k] * gain[k]
			}
			wz = wx
			for k := range gain {
				c.nX[k] = int(float64(nx) * share[k] * gain[k] / wx)
				c.nZ[k] = int(float64(nz) * share[k] * gain[k] / wz)
			}
			c.mZ = [3]int{c.nZ[0] / 100, c.nZ[1] / 100, rng.Intn(2)}
			r := decoyEstimate(c, dp, sec, mode)
			if !r.ok {
				continue
			}
			checked++
			base := r.keyLength(10000, sec.EpsCor)
			if r.keyLength(10001+rng.Intn(5000), sec.EpsCor) > base {
				t.Fatalf("%s: more leakage increased the key", mode)
			}
			// one more error among the signal or the first decoy intensity
			for _, k := range []int{0, 1} {
				c2 := c
				c2.mZ[k] += 1 + rng.Intn(20)
				r2 := decoyEstimate(c2, dp, sec, mode)
				if r2.ok && r2.keyLength(10000, sec.EpsCor) > base {
					t.Fatalf("%s: more errors at intensity %d increased the key", mode, k)
				}
			}
			// fewer detections in the key basis
			c3 := c
			c3.nX[1] -= 1 + rng.Intn(100)
			r3 := decoyEstimate(c3, dp, sec, mode)
			if r3.ok && r3.keyLength(10000, sec.EpsCor) > base+8 {
				// n_X shrinks too, so the Hoeffding term shrinks: allow nothing
				// beyond one byte of rounding.
				t.Fatalf("%s: fewer detections increased the key by %d", mode, r3.keyLength(10000, sec.EpsCor)-base)
			}
		}
		if checked < 50 {
			t.Fatalf("%s: only %d plausible cases accepted", mode, checked)
		}
	}
}
