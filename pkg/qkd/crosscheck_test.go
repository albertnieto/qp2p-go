package qkd

import (
	"math"
	"testing"
)

// An outside implementation of the same bounds (Lim et al., PRA 89, 022307):
// the Python package KlenM/Finite-key-Decoy-state-QKD, run on a channel with
// transmittance 5e-4, 1e10 pulses, e_mis 3.3%, dark count 1.7e-6, ε_sec 1e-10.
// Its optimizer chose the intensities and counts below (rounded to whole
// numbers) and printed these intermediate values. Our "paper" bound must agree
// with them; ours may be a little lower or higher only through rounding of
// the counts and the outward rounding of the interval arithmetic.
func TestPaperBoundAgreesWithOutsideImplementation(t *testing.T) {
	d := DecoyParams{
		Mu: [3]float64{0.4282842881234905, 0.17633237709382277, 0},
		P:  [3]float64{0.13805084558731817, 0.5128431335302637, 0.34910602088241816},
	}
	c := decoyCounts{
		nX: [3]int{151365, 234131, 3015},
		nZ: [3]int{24581, 38021, 490},
		mZ: [3]int{902, 1591, 245},
	}
	r := decoyEstimate(c, d, SecurityParams{MaxQBER: 0.11, EpsSec: 1e-10, EpsCor: 1e-15}, BoundPaper)
	if !r.ok {
		t.Fatalf("estimate failed: %s", r.why)
	}
	check := func(name string, got, want, tol float64) {
		t.Helper()
		if math.Abs(got-want) > tol*math.Abs(want) {
			t.Errorf("%s: got %.6g, outside implementation says %.6g (tolerance %g)", name, got, want, tol)
		}
	}
	check("s1 key basis", r.s1X.LoFloat(), 259202.28, 1e-3)
	check("s1 test basis", r.s1Z.LoFloat(), 37804.12, 1e-3)
	check("single-photon errors", r.v1Z.HiFloat(), 2579.93, 1e-3)
	check("phase error bound", r.phi.HiFloat(), 0.0816043, 1e-3)
	check("vacuum events key basis", r.s0X.LoFloat(), 1903.52, 2e-2)
	if r.s0Z.LoFloat() != 0 {
		t.Errorf("vacuum events test basis: got %v, outside implementation says 0", r.s0Z.LoFloat())
	}
	// Their final key length is 41368 bits with their error correction cost
	// (113756 bits); with the same cost we must get at most that, and close.
	got := r.keyLength(113756, 1e-15)
	if got > 41368 || got < 41368-8-200 {
		t.Errorf("key length with their error correction cost: got %d, want about 41368", got)
	}
}
