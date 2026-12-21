package qkd

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/albertnieto/qp2p-go/internal/ival"
)

// Fixed-length mode.
//
// By default the key length is computed from what was observed, which makes
// this a variable-length protocol. Proofs for a fixed length do not cover that
// (Wiesemann et al., Quantum 2026, arXiv:2405.16578). In fixed-length mode both
// peers agree before the session on an error correction limit and on
// acceptance thresholds. The key length is computed from those numbers alone.
// The session then either passes every threshold and delivers exactly that
// length, or it stops without a key.
//
// The length formula is still the one of Lim et al. (decoy) or Tomamichel et
// al. (single photon), evaluated at the thresholds. It is not the formula of
// Wiesemann et al., which has different constant terms.

// Fixed holds the values agreed before a fixed-length session.
type Fixed struct {
	// LeakEC is the number of parity bits error correction may reveal.
	LeakEC int
	// The rest is for the decoy source only. A session is accepted if the
	// decoy lower bounds on the vacuum and single-photon events of the key
	// basis and on the single-photon events of the test basis are at least
	// these numbers, and the bound on the single-photon bit error rate of the
	// test basis is at most MaxTestError.
	MinVacuum, MinSingle, MinTestSingle int
	MaxTestError                        float64
}

// String writes the values in the form ParseFixed reads.
func (f Fixed) String() string {
	s := "leak=" + strconv.Itoa(f.LeakEC)
	if f.MinSingle != 0 || f.MinTestSingle != 0 || f.MaxTestError != 0 || f.MinVacuum != 0 {
		s += fmt.Sprintf(",vacuum=%d,single=%d,test-single=%d,test-error=%s",
			f.MinVacuum, f.MinSingle, f.MinTestSingle, strconv.FormatFloat(f.MaxTestError, 'g', -1, 64))
	}
	return s
}

// ParseFixed reads "leak=N" (single photon source) or
// "leak=N,vacuum=N,single=N,test-single=N,test-error=X" (decoy source).
func ParseFixed(s string) (*Fixed, error) {
	f := &Fixed{}
	ints := map[string]*int{"leak": &f.LeakEC, "vacuum": &f.MinVacuum, "single": &f.MinSingle, "test-single": &f.MinTestSingle}
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || seen[name] {
			return nil, fmt.Errorf("fixed-length settings: bad or repeated entry %q", part)
		}
		seen[name] = true
		var err error
		if p := ints[name]; p != nil {
			*p, err = strconv.Atoi(value)
		} else if name == "test-error" {
			f.MaxTestError, err = strconv.ParseFloat(value, 64)
		} else {
			return nil, fmt.Errorf("fixed-length settings: unknown name %q", name)
		}
		if err != nil {
			return nil, fmt.Errorf("fixed-length settings: %q: %w", part, err)
		}
	}
	return f, nil
}

// check validates the values against the light source and sample sizes.
func (f Fixed) check(src Source, mode DecoyBound, keyBlock, testBlock int) error {
	if keyBlock < 1 || testBlock < 1 {
		return fmt.Errorf("fixed-length mode needs fixed sample sizes (key block and test block)")
	}
	if f.LeakEC < 1 || f.LeakEC >= keyBlock {
		return fmt.Errorf("fixed-length mode: error correction limit must be between 1 and %d, got %d", keyBlock-1, f.LeakEC)
	}
	if src != SourceDecoy {
		return nil
	}
	// The proof of the fixed length uses the Serfling bound, which only gets
	// better when the sample or the population grows.
	if mode != BoundConservative {
		return fmt.Errorf("fixed-length mode works with the conservative bound only, not %q", mode)
	}
	if f.MinVacuum < 0 || f.MinSingle < 1 || f.MinTestSingle < 1 || f.MinSingle > keyBlock || f.MinTestSingle > testBlock {
		return fmt.Errorf("fixed-length mode: single-photon thresholds are missing or larger than the sample sizes")
	}
	if !(f.MaxTestError >= 0 && f.MaxTestError < 0.5) {
		return fmt.Errorf("fixed-length mode: test error threshold must be in [0, 0.5), got %v", f.MaxTestError)
	}
	return nil
}

// decoyLength is the key length that follows from the thresholds, and the
// phase error bound at the thresholds. Zero means no key is possible.
func (f Fixed) decoyLength(sec SecurityParams) (int, ival.I) {
	r := decoyResult{sec: sec, mode: BoundConservative, ok: true}
	r.logE = ival.Ln(ival.Int(int64(r.mode.terms())).Div(ival.Float(sec.EpsSec)))
	r.s0X = ival.Int(int64(f.MinVacuum))
	r.s1X = ival.Int(int64(f.MinSingle))
	r.phi = serflingPhase(ival.Float(f.MaxTestError), ival.Int(int64(f.MinTestSingle)), r.s1X, r.logE)
	if !r.phi.HiLess(sec.MaxQBER) {
		return 0, r.phi
	}
	return r.keyLength(f.LeakEC, sec.EpsCor), r.phi
}

// Length is the key length in bits of a fixed-length session with these
// values. Zero means that no key is possible.
func (f Fixed) Length(src Source, keyBlock, testBlock int, sec SecurityParams) int {
	sec = sec.withDefaults()
	if src == SourceDecoy {
		l, _ := f.decoyLength(sec)
		return l
	}
	return secretKeyLength(keyBlock, testBlock, f.LeakEC, sec)
}

// fixedBound replaces the observed-length bound in fixed-length mode.
type fixedBound struct {
	observed bound
	f        Fixed
	length   int
}

func (b fixedBound) keyLength(int) int { return b.length }

func (b fixedBound) verdict() error {
	// The tolerance test of the protocol comes first, so an attack is still
	// reported as one.
	if err := b.observed.verdict(); err != nil {
		return err
	}
	d, ok := b.observed.(decoyBound)
	if !ok {
		return nil
	}
	below := func(x ival.I, min int) bool { return x.Lo.Cmp(ival.Int(int64(min)).Hi) < 0 }
	r := d.r
	switch {
	case below(r.s0X, b.f.MinVacuum):
		return fmt.Errorf("%w: vacuum events below the agreed %d", ErrNotEnoughKey, b.f.MinVacuum)
	case below(r.s1X, b.f.MinSingle):
		return fmt.Errorf("%w: single-photon events %.0f below the agreed %d", ErrNotEnoughKey, r.s1X.LoFloat(), b.f.MinSingle)
	case below(r.s1Z, b.f.MinTestSingle):
		return fmt.Errorf("%w: test single-photon events %.0f below the agreed %d", ErrNotEnoughKey, r.s1Z.LoFloat(), b.f.MinTestSingle)
	case r.bitErr.Hi.Cmp(ival.Float(b.f.MaxTestError).Lo) > 0:
		return fmt.Errorf("%w: single-photon error rate %.4f above the agreed %v", ErrNotEnoughKey, r.bitErr.HiFloat(), b.f.MaxTestError)
	}
	return nil
}

// suggestFixed proposes thresholds with room for the usual fluctuations
// around the expected statistics r (of counts c).
func suggestFixed(r decoyResult, c decoyCounts, keyBlock, testBlock int) Fixed {
	q := float64(sum3(c.mZ)) / math.Max(float64(sum3(c.nZ)), 1)
	return Fixed{
		LeakEC:        ecBudget(keyBlock, testBlock, 1.15*q),
		MinVacuum:     0,
		MinSingle:     int(0.96 * r.s1X.LoFloat()),
		MinTestSingle: int(0.89 * r.s1Z.LoFloat()),
		MaxTestError:  math.Ceil(1.22*r.bitErr.HiFloat()*1e4) / 1e4,
	}
}
