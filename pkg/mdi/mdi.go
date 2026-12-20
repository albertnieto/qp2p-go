// Package mdi is an EXPERIMENTAL model of measurement-device-independent QKD
// (MDI-QKD, Lo, Curty and Qi 2012). Alice and Bob each send weak laser pulses
// to an untrusted relay, Charlie, who announces whether his Bell-state
// measurement succeeded. Only Charlie's announcement is used, so a flaw or an
// attack in the *detectors* cannot give Eve information.
//
// What this package contains:
//
//   - a simulation of the quantum part (two decoy-state sources, losses,
//     a toy model of an honest Charlie, and several cheating Charlies);
//   - a decoy-state estimation of the number of single-photon pairs and their
//     phase error rate, and the resulting key length (bound.go).
//
// What it does NOT contain: a network protocol, error correction, privacy
// amplification, authentication, or a real key. Error correction is only
// modeled (leak = 1.16·n·h(e)). The estimation is my own derivation by linear
// programming duality (solved exactly, then re-checked in interval arithmetic)
// with Bernstein and Serfling bounds, written after reading
// Curty et al., Nat. Commun. 5, 3732 (2014); it is NOT their bound, merges
// the Bell states into one stream, and has had no outside review. Treat its
// numbers as an illustration, not a security claim.
//
// Result: with the default intensities, an honest relay with 30% transmittance
// per arm gives a certified key of about 0.9 Mbit at 3e11 pulses and 5.7 Mbit
// at 1e12 pulses (counts at their expected values, with all finite-size
// intervals applied). Below 1e11 pulses the bounds give no key. This is a
// long run (1e12 pulses is about four hours at 75 MHz). Noisy relays and
// relays that let multi-photon events succeed get no key.
package mdi

import (
	"fmt"
	"math"

	"github.com/albertnieto/qp2p-go/pkg/qkd"
)

// Params describes the two senders and the channel. Both senders use the same
// intensities and probabilities.
type Params struct {
	Decoy qkd.DecoyParams
	// ZProb is the chance that a sender uses the key basis Z (else X). Each
	// sender chooses independently.
	ZProb float64
	// EtaA, EtaB are the transmittances from Alice and Bob to Charlie.
	EtaA, EtaB float64
	// Pulses is the number of pulse pairs sent.
	Pulses int
}

// DefaultParams returns intensities (0.15, 0.05, 0.005) chosen with
// probabilities (0.7, 0.15, 0.15), and basis probability ½. They were found by
// a coarse search with the honest model at 1e12 pulses; the quality of the
// bounds depends strongly on them (the intensities of the qkd package, meant
// for one sender, give a phase error bound of 25% here).
func DefaultParams() Params {
	d := qkd.DecoyParams{Mu: [3]float64{0.15, 0.05, 0.005}, P: [3]float64{0.7, 0.15, 0.15}}
	return Params{Decoy: d, ZProb: 0.5, EtaA: 1, EtaB: 1, Pulses: 1 << 22}
}

// Validate checks the values.
func (p Params) Validate() error {
	if err := p.Decoy.Validate(); err != nil {
		return err
	}
	for _, x := range []float64{p.EtaA, p.EtaB} {
		if !(x > 0 && x <= 1) {
			return fmt.Errorf("transmittance must be in (0, 1], got %v", x)
		}
	}
	if !(p.ZProb > 0 && p.ZProb < 1) {
		return fmt.Errorf("basis probability must be in (0, 1), got %v", p.ZProb)
	}
	if p.Pulses < 1 {
		return fmt.Errorf("pulses must be positive")
	}
	return nil
}

// Basis of a pulse pair (both senders used the same basis).
const (
	Z = 0 // key basis
	X = 1 // test basis
)

// Charlie decides, from the numbers of photons that reach him (after the
// losses) and the basis, whether his measurement "succeeds" and whether the
// two bits then disagree (after the bit flip that the announced Bell state
// calls for). An honest Charlie is HonestCharlie; any function is allowed.
type Charlie func(na, nb, basis int) (success, wrong bool)

// Counts are the public statistics of a run.
type Counts struct {
	// Sent is the number of pulse pairs where both used the basis.
	Sent [2]int
	// N[basis][a][b] counts successes with intensities a (Alice), b (Bob).
	N [2][3][3]int
	// Err[basis][a][b] counts successes where the bits disagree.
	Err [2][3][3]int
}

// Truth is what only a simulation knows: among the successes, how many came
// from emitted single-photon pairs (and vacuum pairs).
type Truth struct {
	Single [2]int // successes with one photon each, per basis
	Vacuum [2]int // successes with no photon from either
	Wrong1 [2]int // wrong bits among the single-photon successes
	Tail   [2]int // successes with more than Cutoff photons from one party
	All    [2]int // all successes
}

// Simulate runs the quantum part and returns the public counts and the truth.
func Simulate(p Params, ch Charlie) (Counts, Truth, error) {
	if err := p.Validate(); err != nil {
		return Counts{}, Truth{}, err
	}
	var c Counts
	var t Truth
	for i := 0; i < p.Pulses; i++ {
		ba, bb := basisOf(p.ZProb), basisOf(p.ZProb)
		if ba != bb {
			continue
		}
		a, b := p.Decoy.SampleIntensity(), p.Decoy.SampleIntensity()
		c.Sent[ba]++
		n, m := qkd.Poisson(p.Decoy.Mu[a]), qkd.Poisson(p.Decoy.Mu[b])
		ok, wrong := ch(thin(n, p.EtaA), thin(m, p.EtaB), ba)
		if !ok {
			continue
		}
		c.N[ba][a][b]++
		t.All[ba]++
		if wrong {
			c.Err[ba][a][b]++
		}
		switch {
		case n == 1 && m == 1:
			t.Single[ba]++
			if wrong {
				t.Wrong1[ba]++
			}
		case n == 0 && m == 0:
			t.Vacuum[ba]++
		}
		if n > Cutoff || m > Cutoff {
			t.Tail[ba]++
		}
	}
	return c, t, nil
}

func basisOf(zp float64) int {
	if qkd.Bernoulli(zp) {
		return Z
	}
	return X
}

func thin(n int, eta float64) int {
	if eta >= 1 {
		return n
	}
	k := 0
	for i := 0; i < n; i++ {
		if qkd.Bernoulli(eta) {
			k++
		}
	}
	return k
}

// HonestModel is a toy model of a linear-optics Bell-state measurement with
// two detectors of efficiency eff and dark count probability dark per
// detector, and optical misalignment error ed for single-photon pairs. For na
// and nb photons arriving, it returns the success probability and the
// probability that the bits then disagree. It is not a physical derivation;
// the security bound does not depend on it.
func HonestModel(eff, dark, ed float64) func(basis, na, nb int) (success, wrong float64) {
	return func(basis, na, nb int) (float64, float64) {
		t := na + nb
		// With polarization encoding in the key basis, two photons of the same
		// sender have the same polarization, so they cannot make the two
		// orthogonal clicks that a Bell-state announcement needs. In the test
		// basis they can.
		if basis == Z && t >= 2 && (na == 0 || nb == 0) {
			return 2 * eff * dark, 0.5
		}
		switch {
		case t == 0:
			return 2 * dark * dark, 0.5
		case t == 1:
			return 2 * eff * dark, 0.5
		case na == 1 && nb == 1:
			return eff * eff / 2, ed
		case na == 2 && nb == 0, na == 0 && nb == 2:
			return eff * eff / 4, 0.5
		}
		return 0.5 * (1 - math.Pow(1-eff, float64(t))), 0.5
	}
}

// HonestCharlie samples from HonestModel.
func HonestCharlie(eff, dark, ed float64) Charlie {
	model := HonestModel(eff, dark, ed)
	return func(na, nb, basis int) (bool, bool) {
		s, e := model(basis, na, nb)
		if !qkd.Bernoulli(s) {
			return false, false
		}
		return true, qkd.Bernoulli(e)
	}
}

// Expected returns the statistics a run of p.Pulses pulse pairs would produce
// on average with the given model (no random fluctuation, counts rounded). It
// makes it possible to study very long runs (10^10 pulses and more) that are
// too slow to simulate pulse by pulse.
func Expected(p Params, model func(basis, na, nb int) (success, wrong float64)) (Counts, error) {
	if err := p.Validate(); err != nil {
		return Counts{}, err
	}
	const maxPhotons = 24
	probs := p.Decoy.Probs()
	pois := func(mu float64, n int) float64 {
		v := math.Exp(-mu)
		for i := 1; i <= n; i++ {
			v *= mu / float64(i)
		}
		return v
	}
	binom := func(n, k int, eta float64) float64 {
		return math.Exp(lchoose(n, k)) * math.Pow(eta, float64(k)) * math.Pow(1-eta, float64(n-k))
	}
	var c Counts
	c.Sent[Z] = int(math.Round(float64(p.Pulses) * p.ZProb * p.ZProb))
	c.Sent[X] = int(math.Round(float64(p.Pulses) * (1 - p.ZProb) * (1 - p.ZProb)))
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			var ys, ye [2]float64 // success and wrong-success probability for this pair, per basis
			for n := 0; n <= maxPhotons; n++ {
				pn := pois(p.Decoy.Mu[a], n)
				for m := 0; m <= maxPhotons; m++ {
					pm := pois(p.Decoy.Mu[b], m)
					if pn*pm < 1e-18 {
						continue
					}
					for k := 0; k <= n; k++ {
						bk := binom(n, k, p.EtaA)
						for l := 0; l <= m; l++ {
							w := pn * pm * bk * binom(m, l, p.EtaB)
							for basis := 0; basis < 2; basis++ {
								s, e := model(basis, k, l)
								ys[basis] += w * s
								ye[basis] += w * s * e
							}
						}
					}
				}
			}
			pab := probs[a] * probs[b]
			for basis := 0; basis < 2; basis++ {
				c.N[basis][a][b] = int(math.Round(float64(c.Sent[basis]) * pab * ys[basis]))
				c.Err[basis][a][b] = int(math.Round(float64(c.Sent[basis]) * pab * ye[basis]))
			}
		}
	}
	return c, nil
}

func lchoose(n, k int) float64 {
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}

// Cheating Charlies, for tests and demonstrations.
var (
	// MultiPhotonCharlie succeeds only when at least one party's pulse has
	// two or more photons (he keeps the information of those) and reports no
	// error. The yield of single-photon pairs is zero, so there must be no key.
	MultiPhotonCharlie Charlie = func(na, nb, basis int) (bool, bool) {
		return na >= 2 || nb >= 2, false
	}
	// AlwaysSucceedCharlie announces success every time and a random result.
	AlwaysSucceedCharlie Charlie = func(na, nb, basis int) (bool, bool) {
		return true, qkd.Bernoulli(0.5)
	}
)
