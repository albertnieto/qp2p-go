package qkd

import (
	"errors"
	"testing"
)

func fixedTestSettings(t *testing.T) (Fixed, ChannelOptions) {
	t.Helper()
	ch := ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.01}
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}.withDefaults()
	dp := DefaultDecoyParams()
	c, _, _ := expectedCounts(DefaultDecoyPhotons, DefaultDecoyTestProb, dp, ch, DetectorOptions{Efficiency: 1}, DefaultKeyBlock, DefaultTestBlock)
	f := suggestFixed(decoyEstimate(c, dp, sec, BoundConservative), c, DefaultKeyBlock, DefaultTestBlock)
	return f, ch
}

func TestFixedRoundTrip(t *testing.T) {
	for _, f := range []Fixed{{LeakEC: 1000}, {LeakEC: 5, MinVacuum: 1, MinSingle: 2, MinTestSingle: 3, MaxTestError: 0.0701}} {
		got, err := ParseFixed(f.String())
		if err != nil || *got != f {
			t.Fatalf("%q: got %+v, %v", f.String(), got, err)
		}
	}
	for _, s := range []string{"", "leak", "leak=x", "leak=1,leak=2", "size=3"} {
		if _, err := ParseFixed(s); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
}

// Honest runs deliver exactly the length that was fixed before the run.
func TestFixedLengthExchange(t *testing.T) {
	f, ch := fixedTestSettings(t)
	// The suggested thresholds make an honest run abort now and then, by
	// design. Leave more room, so this test does not depend on luck.
	f.MinSingle = f.MinSingle * 97 / 100
	f.MinTestSingle = f.MinTestSingle * 90 / 100
	f.MaxTestError *= 1.05
	sec := SecurityParams{MaxQBER: DefaultMaxPhaseErr}
	want := f.Length(SourceDecoy, DefaultKeyBlock, DefaultTestBlock, sec)
	if want < 20000 {
		t.Fatalf("fixed length %d for %v", want, f)
	}
	for range 3 {
		p := newPools(t)
		a, b := f, f
		o := exchange(t,
			Config{PSK: p.a, Source: SourceDecoy, Channel: ch, Fixed: &a},
			Config{PSK: p.b, Source: SourceDecoy, Fixed: &b}, nil)
		mustSucceed(t, o)
		if o.alice.Stats.SecretBits != want || o.bob.Stats.SecretBits != want || o.alice.Stats.LeakBudget != f.LeakEC {
			t.Fatalf("want %d bits, got %+v", want, o.alice.Stats)
		}
		o.close()
	}
}

// A missed threshold ends the session; it never gives a shorter key.
func TestFixedLengthThresholdMissed(t *testing.T) {
	f, ch := fixedTestSettings(t)
	f.MinSingle += f.MinSingle / 10
	p := newPools(t)
	o := exchange(t,
		Config{PSK: p.a, Source: SourceDecoy, Channel: ch, Fixed: &f},
		Config{PSK: p.b, Source: SourceDecoy, Fixed: &f}, nil)
	o.close()
	if !errors.Is(o.aliceErr, ErrNotEnoughKey) && !errors.Is(o.bobErr, ErrNotEnoughKey) {
		t.Fatalf("got %v / %v", o.aliceErr, o.bobErr)
	}
}

func TestFixedLengthSinglePhoton(t *testing.T) {
	f := &Fixed{LeakEC: 3000}
	p := newPools(t)
	o := exchange(t,
		Config{PSK: p.a, KeyBlock: 30000, TestBlock: 5000, Fixed: f},
		Config{PSK: p.b, KeyBlock: 30000, TestBlock: 5000, Fixed: f}, nil)
	defer o.close()
	mustSucceed(t, o)
	if want := f.Length(SourceSingle, 30000, 5000, SecurityParams{}); o.alice.Stats.SecretBits != want {
		t.Fatalf("want %d bits, got %+v", want, o.alice.Stats)
	}
}

func TestFixedLengthRefused(t *testing.T) {
	p := newPools(t)
	a := &Fixed{LeakEC: 3000}
	o := exchange(t,
		Config{PSK: p.a, KeyBlock: 30000, TestBlock: 5000, Fixed: a},
		Config{PSK: p.b, KeyBlock: 30000, TestBlock: 5000}, nil)
	o.close()
	if !errors.Is(o.aliceErr, ErrIncompatible) && !errors.Is(o.bobErr, ErrIncompatible) {
		t.Fatalf("one-sided fixed mode: %v / %v", o.aliceErr, o.bobErr)
	}
	for _, c := range []Config{
		{Fixed: a}, // no sample sizes
		{KeyBlock: 100, TestBlock: 100, Fixed: a}, // limit larger than the block
		{Source: SourceDecoy, Fixed: a},           // thresholds missing
		{Source: SourceDecoy, Bound: BoundSharp, Fixed: &Fixed{LeakEC: 1, MinSingle: 1, MinTestSingle: 1}}, // other bound
	} {
		c.NoAuth = true
		if err := c.withDefaults().validate(); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}
