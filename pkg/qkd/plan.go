package qkd

import (
	"fmt"
	"math"
)

// PlanInput describes a link for Plan.
type PlanInput struct {
	Channel  ChannelOptions
	Detector DetectorOptions
	Decoy    DecoyParams // zero value: DefaultDecoyParams
	Security SecurityParams
	Bound    DecoyBound
	// MaxPulses is the largest number of pulses to consider (default
	// DefaultMaxPhotons).
	MaxPulses int
}

// PlanResult is a recommended setting for Config.
type PlanResult struct {
	// Decoy holds the intensities to use (both peers get them from Alice).
	Decoy         DecoyParams
	Photons       int
	TestBasisProb float64
	KeyBlock      int
	TestBlock     int
	// ExpectedSecretBits is the key length the bound gives for the expected
	// statistics (no fluctuation). Real runs vary around it.
	ExpectedSecretBits int
	// ExpectedPhaseBound is the phase error bound for the expected statistics.
	ExpectedPhaseBound float64
	// Fixed proposes settings for fixed-length mode (see Fixed), with room
	// for normal fluctuations (most honest runs pass), and FixedSecretBits is the key length they
	// give. Nil if there are none, or with another bound than conservative.
	Fixed           *Fixed
	FixedSecretBits int
}

// expectedCounts returns the expected statistics for n pulses with test-basis
// probability q and sample sizes (kb, tb), ignoring double clicks and sample
// fluctuations. Gains follow the simulation: a pulse of mean μ and
// transmittance t has a click with probability 1 − e^(−μ·t·η)(1−dark)²; a
// click from a photon is wrong with probability `noise`, a dark click with
// probability 1/2.
func expectedCounts(n int, q float64, dp DecoyParams, ch ChannelOptions, det DetectorOptions, kb, tb int) (c decoyCounts, keyAvail, testAvail float64) {
	det = det.withDefaults()
	t := ch.Transmittance()
	p := dp.probs()
	var gx, gz, ex [3]float64
	var sx, sz float64
	for k := 0; k < 3; k++ {
		dark := math.Pow(1-det.DarkCount, 2)
		sig := 1 - math.Exp(-dp.Mu[k]*t*det.Efficiency)
		click := 1 - (1-sig)*dark
		gx[k], gz[k] = click, click
		// errors: photon clicks flip with probability noise; dark-only clicks are random
		ex[k] = (sig*ch.Noise + (1-sig)*(1-dark)*0.5) / math.Max(click, 1e-300)
		sx += p[k] * gx[k]
		sz += p[k] * gz[k]
	}
	keyAvail = float64(n) * (1 - q) * (1 - q) * sx
	testAvail = float64(n) * q * q * sz
	fk, ft := 1.0, 1.0
	if kb > 0 {
		fk = math.Min(1, float64(kb)/keyAvail)
	}
	if tb > 0 {
		ft = math.Min(1, float64(tb)/testAvail)
	}
	for k := 0; k < 3; k++ {
		c.nX[k] = int(math.Round(fk * float64(n) * (1 - q) * (1 - q) * p[k] * gx[k]))
		c.nZ[k] = int(math.Round(ft * float64(n) * q * q * p[k] * gz[k]))
		c.mZ[k] = int(math.Round(float64(c.nZ[k]) * ex[k]))
	}
	return c, keyAvail, testAvail
}

// Plan searches for pulse count, test probability and sample sizes that give
// the longest key for the expected statistics of the described link. It is a
// guide: it uses expected counts, so a run needs some margin (the sample
// sizes are set to 90% of the expected detections). It returns an error if no
// setting yields a key within MaxPulses.
func Plan(in PlanInput) (PlanResult, error) {
	if err := in.Channel.Validate(); err != nil {
		return PlanResult{}, err
	}
	if err := in.Detector.Validate(); err != nil {
		return PlanResult{}, err
	}
	if in.Bound == "" {
		in.Bound = BoundConservative
	}
	if err := in.Bound.Validate(); err != nil {
		return PlanResult{}, err
	}
	if in.Decoy == (DecoyParams{}) {
		in.Decoy = DefaultDecoyParams()
	}
	if err := in.Decoy.Validate(); err != nil {
		return PlanResult{}, err
	}
	sec := in.Security
	if sec.MaxQBER == 0 {
		sec.MaxQBER = DefaultMaxPhaseErr
	}
	sec = sec.withDefaults()
	if err := sec.validate(); err != nil {
		return PlanResult{}, err
	}
	maxN := in.MaxPulses
	if maxN == 0 {
		maxN = DefaultMaxPhotons
	}
	best := PlanResult{}
	base := in.Decoy
	candidates := []DecoyParams{base}
	if in.Decoy == DefaultDecoyParams() {
		for _, m1 := range []float64{0.4, 0.6, 0.8} {
			d := base
			d.Mu[0] = m1
			candidates = append(candidates, d)
		}
	}
	// Rate of the best setting per pulse is not what matters here; the goal is
	// a key at all, then the longest one, so the largest n usually wins. Try
	// several sizes and keep the best per-pulse result among those that work.
	bestScore := 0.0
	for n := 1 << 20; n <= maxN; n *= 2 {
		for _, dp := range candidates {
			for _, q := range []float64{0.1, 0.15, 0.2, 0.3, 0.4} {
				_, keyAvail, testAvail := expectedCounts(n, q, dp, in.Channel, in.Detector, 0, 0)
				for _, fk := range []float64{0.9, 0.7, 0.5, 0.35} {
					for _, ft := range []float64{0.9, 0.6, 0.4} {
						kb, tb := int(fk*keyAvail), int(ft*testAvail)
						if kb < 1000 || tb < 500 || tb > in.maxBlock(maxN) || kb > in.maxBlock(maxN) {
							continue
						}
						c, _, _ := expectedCounts(n, q, dp, in.Channel, in.Detector, kb, tb)
						r := decoyEstimate(c, dp, sec, in.Bound)
						if !r.ok || r.verdict() != nil {
							continue
						}
						nx := sum3(c.nX)
						leak := ecBudget(nx, sum3(c.nZ), float64(sum3(c.mZ))/math.Max(float64(sum3(c.nZ)), 1))
						l := r.keyLength(leak, sec.EpsCor)
						if l <= 0 {
							continue
						}
						score := float64(l) / float64(n)
						if score > bestScore {
							bestScore = score
							best = PlanResult{Decoy: dp, Photons: n, TestBasisProb: q, KeyBlock: kb, TestBlock: tb,
								ExpectedSecretBits: l, ExpectedPhaseBound: r.phi.HiFloat()}
							if in.Bound == BoundConservative {
								f := suggestFixed(r, c, kb, tb)
								if fl := f.Length(SourceDecoy, kb, tb, sec); fl > 0 {
									best.Fixed, best.FixedSecretBits = &f, fl
								}
							}
						}
					}
				}
			}
		}
	}
	if best.Photons == 0 {
		return best, fmt.Errorf("%w: no setting with at most %d pulses gives a key on this link", ErrNotEnoughKey, maxN)
	}
	return best, nil
}

func (in PlanInput) maxBlock(maxN int) int { return maxN }
