package mdi

import (
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/albertnieto/qp2p-go/internal/ival"
	"github.com/albertnieto/qp2p-go/pkg/qkd"
)

// Cutoff is the largest photon number per sender that gets its own variable in
// the estimation. Events with more photons are handled by a separate bound on
// their number.
const Cutoff = 6

const nPhot = Cutoff + 1

// Security holds the security parameters of the estimation.
type Security struct {
	EpsSec, EpsCor float64
	// PhaseTol is the highest accepted phase error bound.
	PhaseTol float64
}

// DefaultSecurity returns ε_sec = 1e-10, ε_cor = 1e-15 and a phase error
// tolerance of 11%.
func DefaultSecurity() Security { return Security{EpsSec: 1e-10, EpsCor: 1e-15, PhaseTol: 0.11} }

// epsUnits is the number of failure events the accounting allows for: 54
// one-sided Chernoff-type events (two for each of 9 counts in each of Z, X and
// the X errors), two bounds on the number of high-photon-number events, one
// bound for the (signal, signal) share, two sampling bounds, and the smoothing
// terms of the key length formula. It is my own count, rounded up to 128.
const epsUnits = 128

// Result is the outcome of the estimation.
type Result struct {
	OK  bool
	Why string
	// S1Z and S1X are lower bounds on the number of successes with exactly one
	// photon from each sender (key basis, test basis); E1X is an upper bound
	// on the wrong bits among the test-basis ones.
	S1Z, S1X, E1X ival.I
	// KeySingles is a lower bound on the single-photon pairs in the key sample.
	KeySingles ival.I
	// Phase is an upper bound on the phase error rate of those pairs.
	Phase ival.I
	// KeyBits is the secret key length (whole bytes) after error correction
	// modeled as 1.16·n·h(e).
	KeyBits int
	// LeakEC is the modeled error correction leak.
	LeakEC int
	sec    Security
}

// condProb returns the interval of p(a,b | n,m) = p(n|a) p(m|b) p(a) p(b) / τ(n,m).
func condProb(d qkd.DecoyParams) (c [3][3][nPhot][nPhot]ival.I) {
	p0, p1 := ival.Float(d.P[0]), ival.Float(d.P[1])
	p := [3]ival.I{p0, p1, ival.Int(1).Sub(p0).Sub(p1)}
	var pn [3][nPhot]ival.I
	for a := 0; a < 3; a++ {
		mu := ival.Float(d.Mu[a])
		e := ival.Exp(mu.Neg())
		term := e
		for n := 0; n < nPhot; n++ {
			if n > 0 {
				term = term.Mul(mu).Div(ival.Int(int64(n)))
			}
			pn[a][n] = term
		}
	}
	for n := 0; n < nPhot; n++ {
		for m := 0; m < nPhot; m++ {
			tau := ival.Int(0)
			var w [3][3]ival.I
			for a := 0; a < 3; a++ {
				for b := 0; b < 3; b++ {
					w[a][b] = pn[a][n].Mul(pn[b][m]).Mul(p[a]).Mul(p[b])
					tau = tau.Add(w[a][b])
				}
			}
			for a := 0; a < 3; a++ {
				for b := 0; b < 3; b++ {
					c[a][b][n][m] = w[a][b].Div(tau)
				}
			}
		}
	}
	return c
}

// tailPulses is an upper bound on the number of the `sent` pulse pairs where
// at least one sender emits more than Cutoff photons, holding except with
// probability eps.
func tailPulses(d qkd.DecoyParams, sent int, eps ival.I) ival.I {
	p0, p1 := ival.Float(d.P[0]), ival.Float(d.P[1])
	p := [3]ival.I{p0, p1, ival.Int(1).Sub(p0).Sub(p1)}
	pt := ival.Int(0) // chance that one sender emits more than Cutoff photons
	for a := 0; a < 3; a++ {
		mu := ival.Float(d.Mu[a])
		term := ival.Exp(mu.Neg())
		cdf := term
		for n := 1; n < nPhot; n++ {
			term = term.Mul(mu).Div(ival.Int(int64(n)))
			cdf = cdf.Add(term)
		}
		pt = pt.Add(p[a].Mul(ival.Int(1).Sub(cdf)))
	}
	two := pt.Add(pt) // union bound over the two senders
	s := ival.Int(int64(sent))
	// Bernstein: a sum of independent indicators with mean m is at most
	// m + L/3 + sqrt(L²/9 + 2mL) except with probability e^-L.
	m := s.Mul(two)
	L := ival.Ln(ival.Int(1).Div(eps))
	return m.Add(L.Div(ival.Int(3))).Add(ival.Sqrt(L.Mul(L).Div(ival.Int(9)).Add(ival.Int(2).Mul(m).Mul(L))))
}

// dualBound evaluates, in interval arithmetic, a certified lower bound on
// Σ o(n,m)·S(n,m) over all S ≥ 0 that satisfy, for every intensity pair,
//
//	lo[a][b] ≤ Σ_(n,m) c[a][b][n][m]·S(n,m) ≤ hi[a][b]
//
// and totLo ≤ Σ S ≤ totHi, using the multipliers lam (any values give a valid
// bound). Weak duality: with c'(n,m) = Σ lam[a][b]·c[a][b][n][m] and
// λ0 ≤ min_(n,m)(o − c'), we have Σ o S ≥ Σ (c' + λ0) S, and each term of the
// right side is bounded below by its constraint interval.
func dualBound(o [nPhot][nPhot]float64, c *[3][3][nPhot][nPhot]ival.I, lam [9]float64,
	lo, hi [3][3]ival.I, totLo, totHi ival.I) (bound ival.I, ok bool) {
	// λ0 = lower end of min (o − c').
	var cp [nPhot][nPhot]ival.I
	first := true
	var lam0 float64
	for n := 0; n < nPhot; n++ {
		for m := 0; m < nPhot; m++ {
			sum := ival.Int(0)
			for a := 0; a < 3; a++ {
				for b := 0; b < 3; b++ {
					sum = sum.Add(ival.Float(lam[3*a+b]).Mul(c[a][b][n][m]))
				}
			}
			cp[n][m] = sum
			r := ival.Float(o[n][m]).Sub(sum).LoFloat()
			if first || r < lam0 {
				lam0, first = r, false
			}
		}
	}
	lam0 -= math.Abs(lam0)*1e-12 + 1e-15 // safety margin for the float conversion
	l0 := ival.Float(lam0)
	for n := 0; n < nPhot; n++ {
		for m := 0; m < nPhot; m++ {
			if ival.Float(o[n][m]).Sub(cp[n][m]).Sub(l0).Lo.Sign() < 0 {
				return ival.I{}, false // not dual feasible
			}
		}
	}
	total := ival.Int(0)
	minOf := func(l ival.I, x, y ival.I) ival.I { // lower bound of l·t for t in [x,y]
		p, q := l.Mul(x), l.Mul(y)
		return ival.I{Lo: minF(p.Lo, q.Lo), Hi: minF(p.Hi, q.Hi)}
	}
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			total = total.Add(minOf(ival.Float(lam[3*a+b]), lo[a][b], hi[a][b]))
		}
	}
	total = total.Add(minOf(l0, totLo, totHi))
	return total, true
}

// floatBound is the float64 version of dualBound, used only to guide the search.
func floatBound(o [nPhot][nPhot]float64, c *[3][3][nPhot][nPhot]float64, lam [9]float64,
	lo, hi [3][3]float64, totLo, totHi float64) float64 {
	lam0 := math.Inf(1)
	for n := 0; n < nPhot; n++ {
		for m := 0; m < nPhot; m++ {
			s := 0.0
			for a := 0; a < 3; a++ {
				for b := 0; b < 3; b++ {
					s += lam[3*a+b] * c[a][b][n][m]
				}
			}
			if r := o[n][m] - s; r < lam0 {
				lam0 = r
			}
		}
	}
	t := math.Min(lam0*totLo, lam0*totHi)
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			l := lam[3*a+b]
			t += math.Min(l*lo[a][b], l*hi[a][b])
		}
	}
	return t
}

func minF(a, b *big.Float) *big.Float {
	if a.Cmp(b) <= 0 {
		return a
	}
	return b
}

// estimateOne bounds Σ o·S for one basis. If upper is true it returns an
// upper bound of Σ δ(1,1)·S (by bounding −Σ δ S from below), else a lower
// bound.
func estimateOne(counts [3][3]int, tot int, tail ival.I, eps ival.I, c *[3][3][nPhot][nPhot]ival.I,
	cf *[3][3][nPhot][nPhot]float64, upper bool) (ival.I, bool) {
	var o [nPhot][nPhot]float64
	if upper {
		o[1][1] = -1
	} else {
		o[1][1] = 1
	}
	L := ival.Ln(ival.Int(1).Div(eps))
	lo, hi := classIntervals(counts, tail, L)
	var lof, hif [3][3]float64
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			lof[a][b], hif[a][b] = lo[a][b].LoFloat(), hi[a][b].HiFloat()
		}
	}
	T := ival.Int(int64(tot))
	totLo, totHi := T.Sub(tail).Max0(), T
	lam, found := solveLambda(o, cf, lof, hif, totLo.LoFloat(), totHi.HiFloat(), float64(tot))
	if !found {
		return ival.I{}, false
	}
	b, ok := dualBound(o, c, lam, lo, hi, totLo, totHi)
	if !ok {
		return ival.I{}, false
	}
	if upper {
		return b.Neg(), true
	}
	return b, true
}

// Estimate runs the estimation. keySample is the number of Z-basis
// signal-signal successes that form the code string (chosen in advance, as a
// random subset); leakage of error correction is modeled.
func Estimate(c Counts, p Params, sec Security, keySample int) (Result, error) {
	if err := p.Validate(); err != nil {
		return Result{}, err
	}
	r := Result{sec: sec}
	fail := func(why string) (Result, error) { r.Why = why; return r, nil }
	eps := ival.Float(sec.EpsSec).Div(ival.Int(epsUnits))
	cond := condProb(p.Decoy)
	var cf [3][3][nPhot][nPhot]float64
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			for n := 0; n < nPhot; n++ {
				for m := 0; m < nPhot; m++ {
					cf[a][b][n][m] = cond[a][b][n][m].LoFloat()
				}
			}
		}
	}
	tot := func(x [3][3]int) int {
		s := 0
		for a := range x {
			for b := range x[a] {
				s += x[a][b]
			}
		}
		return s
	}
	nz, nx, ex := tot(c.N[Z]), tot(c.N[X]), tot(c.Err[X])
	if nz == 0 || nx == 0 {
		return fail("no successful events")
	}
	tailZ := tailPulses(p.Decoy, c.Sent[Z], eps)
	tailX := tailPulses(p.Decoy, c.Sent[X], eps)

	s1z, ok1 := estimateOne(c.N[Z], nz, tailZ, eps, &cond, &cf, false)
	s1x, ok2 := estimateOne(c.N[X], nx, tailX, eps, &cond, &cf, false)
	e1x, ok3 := estimateOne(c.Err[X], ex, tailX, eps, &cond, &cf, true)
	if !ok1 || !ok2 || !ok3 {
		return fail("could not certify the bounds")
	}
	r.S1Z, r.S1X, r.E1X = s1z.Max0(), s1x.Max0(), e1x.Max0()
	if !r.S1Z.LoPositive() || !r.S1X.LoPositive() {
		return fail("too few single-photon events")
	}
	nss := c.N[Z][0][0]
	if keySample < 1 || nss < keySample {
		return fail(fmt.Sprintf("only %d signal-signal key-basis successes, need %d", nss, keySample))
	}
	// Single-photon pairs in the (signal, signal) class, then in the sample.
	logE := ival.Ln(ival.Int(1).Div(eps))
	// The share of single-photon pairs that has both intensities "signal" is a
	// sum of independent indicators with mean μ = p(ss|11)·S11, at least
	// μ − sqrt(2μL) except with probability e^-L; this increases with μ
	// wherever it is positive, so the lower bound of S11 can be used.
	mu11 := cond[0][0][1][1].Mul(r.S1Z)
	m11 := mu11.Sub(ival.Sqrt(ival.Int(2).Mul(mu11).Mul(logE))).Max0()
	nk, nS := ival.Int(int64(keySample)), ival.Int(int64(nss))
	lam := ival.Sqrt(nS.Sub(nk).Add(ival.Int(1)).Mul(logE).Div(ival.Int(2).Mul(nS).Mul(nk)))
	n1 := nk.Mul(m11.Div(nS).Sub(lam)).Max0()
	r.KeySingles = ival.I{Lo: n1.Lo, Hi: n1.Lo}
	if !r.KeySingles.LoPositive() {
		return fail("too few single-photon pairs in the key sample")
	}
	// Phase error rate by Serfling sampling between the X singles (c) and the
	// key singles (d).
	cI := ival.I{Lo: r.S1X.Lo, Hi: r.S1X.Lo}
	dI := r.KeySingles
	b := r.E1X.Div(cI)
	mu := ival.Sqrt(cI.Add(dI).Div(cI.Mul(dI)).Mul(cI.Add(ival.Int(1))).Div(cI).Mul(logE).Div(ival.Int(2)))
	r.Phase = b.Add(mu)
	if !r.Phase.HiLess(sec.PhaseTol) {
		return fail(qkd.ErrEavesdropperDetected.Error())
	}
	// Modeled error correction and the key length.
	nssErr := float64(c.Err[Z][0][0]) / float64(nss)
	r.LeakEC = int(math.Ceil(1.16 * float64(keySample) * hbin(nssErr)))
	h := hUpper(r.Phase)
	L := ival.Log2(ival.Int(1).Div(eps))
	pen := ival.Int(6).Mul(L).Add(ival.Log2(ival.Int(8).Div(ival.Float(sec.EpsCor))))
	v := r.KeySingles.Mul(ival.Int(1).Sub(h)).Sub(ival.Int(int64(r.LeakEC))).Sub(pen)
	r.KeyBits = wholeBytes(v.FloorLo())
	r.OK = r.KeyBits > 0
	if !r.OK {
		r.Why = "no secret bits left after the corrections"
	}
	return r, nil
}

// ErrNoKey is returned by Check when the estimation gives no key.
var ErrNoKey = errors.New("mdi: no secret key")

// Check returns nil if the result allows a key, else an error that names the reason.
func (r Result) Check() error {
	if r.OK {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrNoKey, r.Why)
}

func wholeBytes(bits int) int {
	if bits < 8 {
		return 0
	}
	return bits - bits%8
}

func hbin(x float64) float64 {
	if x <= 0 || x >= 1 {
		return 0
	}
	return -x*math.Log2(x) - (1-x)*math.Log2(1-x)
}

// hUpper is an interval whose upper end bounds h(y) for every y in x.
func hUpper(x ival.I) ival.I {
	if !x.HiLess(0.5) {
		return ival.Int(1)
	}
	if x.Hi.Sign() <= 0 {
		return ival.Int(0)
	}
	xh := ival.I{Lo: x.Hi, Hi: x.Hi}
	one := ival.Int(1)
	return xh.Mul(ival.Log2(xh)).Neg().Add(one.Sub(xh).Mul(ival.Log2(one.Sub(xh))).Neg())
}

// classIntervals returns, for each intensity pair, an interval that contains
// the expected number of low-photon-number events behind the observed count,
// with probability 1 − 2e^-L. The mean of the count is at least
//
//	x + 2L/3 − sqrt(2Lx + 4L²/9)   (upper tail of Bernstein)
//
// and at most
//
//	x + L + sqrt(L² + 2xL)         (lower tail of Chernoff).
//
// The lower end is further reduced by `tail`, the largest number of events
// that may come from more than Cutoff photons.
func classIntervals(counts [3][3]int, tail, L ival.I) (lo, hi [3][3]ival.I) {
	for a := 0; a < 3; a++ {
		for b := 0; b < 3; b++ {
			x := ival.Int(int64(counts[a][b]))
			lowMean := x.Add(ival.Int(2).Mul(L).Div(ival.Int(3))).Sub(ival.Sqrt(ival.Int(2).Mul(L).Mul(x).Add(ival.Int(4).Mul(L).Mul(L).Div(ival.Int(9)))))
			lo[a][b] = lowMean.Sub(tail).Max0()
			hi[a][b] = x.Add(L).Add(ival.Sqrt(L.Mul(L).Add(ival.Int(2).Mul(x).Mul(L))))
		}
	}
	return lo, hi
}
