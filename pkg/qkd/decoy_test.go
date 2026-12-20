package qkd

import (
	"errors"
	"testing"
)

// truth is what really happened to the detected key-basis events, which only a
// simulation can know.
type truth struct{ vacuum, single, total int }

// simulateDecoy runs the quantum part in memory (no network): weak laser,
// optional PNS attack, fiber, detectors, sifting and the random samples of
// sizes kb and tb (0 = all). It returns the public counts the protocol would
// see and the ground truth for the key sample.
func simulateDecoy(n int, pTest float64, dp DecoyParams, ch ChannelOptions, det DetectorOptions, pns bool, kb, tb int) (decoyCounts, truth) {
	bits := randomBits(n)
	aBases := randomBases(n, pTest)
	bBases := randomBases(n, pTest)
	pulses := make([]Pulse, n)
	inten := make([]int, n)
	emitted := make([]uint16, n)
	for i := range pulses {
		p := Prepare(bits[i], aBases[i])
		inten[i] = dp.sampleIntensity()
		p.N = poisson(dp.Mu[inten[i]])
		pulses[i], emitted[i] = p, p.N
	}
	if pns {
		e, _ := NewEve(EveConfig{Attack: AttackPNS})
		e.helloMu, e.helloP = dp.Mu[:], func() []float64 { p := dp.probs(); return p[:] }()
		var f ChannelOptions
		pulses, f = e.attack(pulses, ch)
		ch = f
	}
	pulses = ch.Transmit(pulses)
	var keyEv, testEv []int // slot numbers
	wrong := make([]bool, n)
	for i, p := range pulses {
		bit, ok := det.Detect(p, bBases[i])
		if !ok || aBases[i] != bBases[i] {
			continue
		}
		wrong[i] = bit != bits[i]
		if aBases[i] == KeyBasis {
			keyEv = append(keyEv, i)
		} else {
			testEv = append(testEv, i)
		}
	}
	if kb > 0 {
		keyEv = applyMask(keyEv, chooseSample(len(keyEv), kb))
	}
	if tb > 0 {
		testEv = applyMask(testEv, chooseSample(len(testEv), tb))
	}
	var c decoyCounts
	var tr truth
	for _, i := range keyEv {
		c.nX[inten[i]]++
		tr.total++
		switch emitted[i] {
		case 0:
			tr.vacuum++
		case 1:
			tr.single++
		}
	}
	for _, i := range testEv {
		c.nZ[inten[i]]++
		if wrong[i] {
			c.mZ[inten[i]]++
		}
	}
	return c, tr
}

// The lower bounds on the number of vacuum and single-photon events must never
// exceed the true numbers. They are probabilistic statements (each can fail
// with probability about 1e-10), so any failure in these runs is a real bug.
func TestDecoyBoundsAreSound(t *testing.T) {
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	det := DetectorOptions{Efficiency: 0.7, DarkCount: 2e-4}
	for run := 0; run < 6; run++ {
		ch := ChannelOptions{DistanceKm: float64(5 * run), AttenuationDBPerKm: 0.2, Noise: 0.01}
		c, tr := simulateDecoy(1<<21, DefaultDecoyTestProb, dp, ch, det, false, 40000, 10000)
		r := decoyEstimate(c, dp, sec, BoundConservative)
		s0, s1 := r.s0X, r.s1X
		if s0.LoFloat() > float64(tr.vacuum) || s1.LoFloat() > float64(tr.single) {
			t.Fatalf("run %d: bound above truth: s0 %.0f > %d or s1 %.0f > %d", run,
				s0.LoFloat(), tr.vacuum, s1.LoFloat(), tr.single)
		}
		t.Logf("run %d: s0 %.0f (true %d), s1 %.0f (true %d)", run, s0.LoFloat(), tr.vacuum, s1.LoFloat(), tr.single)
	}
}

// With a good channel the bound should also be useful, not just safe.
func TestDecoyBoundIsReasonablyTight(t *testing.T) {
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	c, tr := simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, false, DefaultKeyBlock, DefaultTestBlock)
	r := decoyEstimate(c, dp, sec, BoundConservative)
	if !r.ok {
		t.Fatal("honest run rejected")
	}
	if r.s1X.LoFloat() < 0.7*float64(tr.single) {
		t.Fatalf("single-photon bound %.0f is below 70%% of the true %d", r.s1X.LoFloat(), tr.single)
	}
	if l := r.keyLength(0, sec.EpsCor); l < 20000 {
		t.Fatalf("only %d key bits", l)
	}
}

// The photon-number-splitting attack gives Eve the key and no errors, but it
// changes how the detection rate depends on the intensity. The estimate must
// then give no key.
func TestPNSAttackLeavesNoKey(t *testing.T) {
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	for _, km := range []float64{10, 25, 50} {
		ch := ChannelOptions{DistanceKm: km, AttenuationDBPerKm: 0.2}
		c, _ := simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, true, 0, 0)
		r := decoyEstimate(c, dp, sec, BoundConservative)
		if r.ok && r.keyLength(0, sec.EpsCor) > 0 {
			t.Fatalf("%v km: PNS attack left %d secret bits (s1 %.0f)", km, r.keyLength(0, sec.EpsCor), r.s1X.LoFloat())
		}
	}
}

func TestDecoyExchangeHonest(t *testing.T) {
	p := newPools(t)
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Channel: ch},
		Config{PSK: p.b, Source: SourceDecoy}, nil)
	defer o.close()
	mustSucceed(t, o)
	st := o.alice.Stats
	if st.Source != SourceDecoy || st.SingleBound <= 0 || st.PhaseErrBound <= 0 || st.SecretBits < 30000 {
		t.Fatalf("unexpected stats %+v", st)
	}
	if o.bob.Stats.SecretBits != st.SecretBits {
		t.Fatal("the two sides disagree on the key length")
	}
}

func TestDecoyExchangePNSAttackFails(t *testing.T) {
	p := newPools(t)
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2}
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Channel: ch},
		Config{PSK: p.b, Source: SourceDecoy}, &EveConfig{Attack: AttackPNS})
	o.close()
	if o.aliceErr == nil || o.bobErr == nil {
		t.Fatalf("PNS attack was not stopped: %v / %v", o.aliceErr, o.bobErr)
	}
	if !errors.Is(o.aliceErr, ErrNotEnoughKey) && !errors.Is(o.aliceErr, ErrEavesdropperDetected) {
		t.Fatalf("unexpected error %v", o.aliceErr)
	}
	if o.eve.Stats().Attacked == 0 {
		t.Fatal("Eve did not attack")
	}
}

func TestDecoyInterceptResendDetected(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a, Source: SourceDecoy}, Config{PSK: p.b, Source: SourceDecoy},
		&EveConfig{Attack: AttackIntercept})
	o.close()
	if o.aliceErr == nil || o.bobErr == nil {
		t.Fatalf("intercept-resend not stopped: %v / %v", o.aliceErr, o.bobErr)
	}
}

func TestSourceMismatchRefused(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a, Source: SourceDecoy}, Config{PSK: p.b}, nil)
	o.close()
	if !errors.Is(o.aliceErr, ErrIncompatible) && !errors.Is(o.bobErr, ErrIncompatible) {
		t.Fatalf("expected incompatibility, got %v / %v", o.aliceErr, o.bobErr)
	}
}

// Bob's detectors must not favor one basis. A strong preference is noticed.
func TestDetectorMismatchDetected(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a}, Config{PSK: p.b, Detector: DetectorOptions{Efficiency: 1, BasisMismatch: 0.1}}, nil)
	o.close()
	bothIs(t, o, ErrDetectorMismatch)
}

func TestDetectorSymmetricStatistic(t *testing.T) {
	n := 400000 // a 5% bias is about 16 standard deviations here; 100000 gave only about 8 against the threshold 7
	det := make([]uint8, n)
	b := make([]uint8, n)
	for i := range det {
		b[i] = uint8(i & 1)
		det[i] = uint8(randomBit())
	}
	if !detectorSymmetric(det, b) {
		t.Fatal("false alarm on symmetric data")
	}
	for i := range det {
		if b[i] == 1 && bernoulli(0.05) {
			det[i] = 0
		}
	}
	if detectorSymmetric(det, b) {
		t.Fatal("5% bias not noticed")
	}
	if !detectorSymmetric(det[:10], b[:10]) {
		t.Fatal("tiny samples must not trigger an alarm")
	}
}

// Error correction is not trusted: if it leaves errors, the key check must
// stop the session and no key may be produced.
func TestBrokenErrorCorrectionIsCaught(t *testing.T) {
	old := cascadePasses
	cascadePasses = 1
	defer func() { cascadePasses = old }()
	p := newPools(t)
	o := exchange(t,
		Config{PSK: p.a, Photons: 1 << 18, Channel: ChannelOptions{Noise: 0.04}},
		Config{PSK: p.b}, nil)
	o.close()
	bothIs(t, o, ErrKeyMismatch)
	if o.alice != nil && len(o.alice.Key()) > 0 {
		t.Fatal("a key was produced after failed verification")
	}
}

func TestExactComparison(t *testing.T) {
	if exceeds(11, 100, 0.11) {
		t.Fatal("11/100 must not exceed 0.11")
	}
	if !exceeds(12, 100, 0.11) {
		t.Fatal("12/100 exceeds 0.11")
	}
	// A case where float64 division can round the wrong way.
	if !exceeds(1000000000000001, 10000000000000000, 0.1) {
		t.Fatal("0.1000000000000001 must exceed 0.1")
	}
}

func TestPaperBound(t *testing.T) {
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	c, tr := simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, false, DefaultKeyBlock, DefaultTestBlock)
	rp := decoyEstimate(c, dp, sec, BoundPaper)
	rc := decoyEstimate(c, dp, sec, BoundConservative)
	if !rp.ok || !rc.ok {
		t.Fatalf("honest run rejected: %q %q", rp.why, rc.why)
	}
	if rp.s1X.LoFloat() > float64(tr.single) {
		t.Fatal("paper bound above truth")
	}
	lp, lc := rp.keyLength(0, sec.EpsCor), rc.keyLength(0, sec.EpsCor)
	t.Logf("single %d: paper phi %.4f key %d, conservative phi %.4f key %d",
		tr.single, rp.phi.HiFloat(), lp, rc.phi.HiFloat(), lc)
	if lp <= 0 || lc <= 0 {
		t.Fatal("no key")
	}
	// γ is undefined without errors: the paper bound must refuse.
	c.mZ = [3]int{}
	if r := decoyEstimate(c, dp, sec, BoundPaper); r.ok {
		t.Fatal("paper bound accepted zero errors")
	}
	// A PNS attack leaves nothing in paper mode either.
	c, _ = simulateDecoy(1<<22, DefaultDecoyTestProb, dp, ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01},
		DetectorOptions{Efficiency: 1}, true, 0, 0)
	if r := decoyEstimate(c, dp, sec, BoundPaper); r.ok && r.keyLength(0, sec.EpsCor) > 0 {
		t.Fatal("PNS attack left a key in paper mode")
	}
}

func TestDecoyExchangePaperBound(t *testing.T) {
	p := newPools(t)
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Bound: BoundPaper, Channel: ch},
		Config{PSK: p.b, Source: SourceDecoy, Bound: BoundPaper}, nil)
	defer o.close()
	mustSucceed(t, o)
	if o.alice.Stats.RawKeyBits != DefaultKeyBlock || o.alice.Stats.TestBits != DefaultTestBlock {
		t.Fatalf("samples are not of the fixed sizes: %+v", o.alice.Stats)
	}
}

func TestBoundMismatchRefused(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a, Source: SourceDecoy, Bound: BoundPaper}, Config{PSK: p.b, Source: SourceDecoy}, nil)
	o.close()
	if !errors.Is(o.aliceErr, ErrIncompatible) && !errors.Is(o.bobErr, ErrIncompatible) {
		t.Fatalf("expected incompatibility, got %v / %v", o.aliceErr, o.bobErr)
	}
}

func TestSampleTooLargeRefused(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a, Source: SourceDecoy, Photons: 1 << 18, KeyBlock: 100000, TestBlock: 20000},
		Config{PSK: p.b, Source: SourceDecoy}, nil)
	o.close()
	bothIs(t, o, ErrNotEnoughKey)
}

func TestChooseSample(t *testing.T) {
	m := chooseSample(1000, 100)
	if countOnes(m) != 100 {
		t.Fatalf("got %d ones", countOnes(m))
	}
	// every position is chosen with probability size/total
	counts := make([]int, 20)
	const runs = 20000
	for i := 0; i < runs; i++ {
		for j, b := range chooseSample(20, 5) {
			counts[j] += int(b)
		}
	}
	for j, c := range counts {
		if f := float64(c) / runs; f < 0.25-0.02 || f > 0.25+0.02 {
			t.Fatalf("position %d chosen with frequency %.3f", j, f)
		}
	}
}
