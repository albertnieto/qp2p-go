package qkd

import (
	"fmt"
	"math/big"

	"github.com/albertnieto/qp2p-go/internal/ival"
)

// Finite-key security bound for BB84 with a weak laser and two decoy states:
//
//	C. C. W. Lim, M. Curty, N. Walenta, F. Xu, H. Zbinden,
//	"Concise security bounds for practical decoy-state quantum key
//	distribution", Phys. Rev. A 89, 022307 (2014), arXiv:1311.7129,
//	Eqs. (1)–(5).
//
// Notation (the paper's key basis is X, its test basis is Z; here the key basis
// is KeyBasis and the test basis is TestBasis):
//
//	nX[k]  detections in the key basis with intensity μ_k
//	nZ[k]  detections in the test basis with intensity μ_k
//	mZ[k]  of those, how many had a bit error
//
// The bound produces lower bounds s_{X,0}, s_{X,1} on the number of vacuum
// and single-photon events among the key bits, and an upper bound φ on the
// phase error rate of the single-photon events. Only those two kinds of events
// are counted as secret, so a photon-number-splitting attack (which needs
// pulses with two or more photons) cannot gain anything.
//
// Differences from the paper (all on the safe side):
//
//   - The paper's Eq. (14) adds up 21 failure events of probability ε each.
//     The Hoeffding bounds for the *test-basis* statistics (s_{Z,0}, s_{Z,1})
//     add 10 more, which Eq. (14) does not list. We use ε = ε_sec / 31, which
//     makes every deviation term larger and keeps the total failure
//     probability below ε_sec even when all 31 events are counted.
//   - The phase-error bound uses the Serfling inequality for sampling without
//     replacement (as in Tomamichel et al. 2012, Eq. (S10)–(S15)) instead of
//     the Chernoff-type function γ of Fung, Ma and Chau. It is slightly
//     looser but valid for every error rate, including zero errors, where γ is
//     not defined.
//   - All arithmetic is interval arithmetic with outward rounding.
//   - Counts that are known to be non-negative are clamped at 0.
const decoyFailureTerms = 31

// DecoyBound selects how the finite-key bound is computed.
type DecoyBound string

const (
	// BoundConservative (default): ε_sec/31 per failure event and a Serfling
	// bound for the phase error rate (valid at zero errors too).
	BoundConservative DecoyBound = "conservative"
	// BoundPaper follows Lim et al. exactly: ε_sec/21 per event, the
	// Fung–Ma–Chau function γ for the phase error rate (Eq. (5)) and
	// 6·log2(21/ε_sec) in Eq. (1). γ is undefined when no bit error was seen
	// among the single-photon events, then no key is made.
	BoundPaper DecoyBound = "paper"
	// BoundSharp is like BoundConservative (ε_sec/31 per event) but uses the
	// relaxed additive Chernoff bound of Mannalath, Zapatero and Curty
	// (arXiv:2410.04095, Propositions 1–3) instead of Serfling's inequality
	// for the phase error rate. It is tighter for small samples and is also
	// valid at zero errors. When a condition of the proposition does not hold
	// (error rate near 1/2, or the slope condition), it uses Serfling.
	BoundSharp DecoyBound = "sharp"
)

func (b DecoyBound) terms() int {
	if b == BoundPaper {
		return 21
	}
	return decoyFailureTerms
}

// Validate checks the value.
func (b DecoyBound) Validate() error {
	if b != BoundConservative && b != BoundPaper && b != BoundSharp {
		return fmt.Errorf("unknown bound %q (use conservative, sharp or paper)", b)
	}
	return nil
}

// decoyCounts are the observed statistics.
type decoyCounts struct {
	nX, nZ, mZ [3]int
}

// decoyResult is the outcome of the decoy-state analysis. Lower bounds are the
// Lo ends of intervals, upper bounds the Hi ends.
type decoyResult struct {
	ok        bool   // the single-photon statistics are usable
	s0X, s1X  ival.I // lower bounds: vacuum and single-photon events (key basis)
	s0Z, s1Z  ival.I // lower bounds (test basis)
	v1Z       ival.I // upper bound: bit errors among single-photon events (test basis)
	bitErr    ival.I // upper bound: bit error rate of the test single photons
	phi       ival.I // upper bound: phase error rate of single-photon key events
	sec       SecurityParams
	mode      DecoyBound
	why       string // reason if !ok
	eps, logE ival.I // ε and ln(1/ε)
}

func sum3(a [3]int) int { return a[0] + a[1] + a[2] }

// decoyLower returns lower bounds on the number of vacuum and single-photon
// events (Lim et al. Eqs. (2) and (3)) for one basis.
func decoyLower(n [3]int, d DecoyParams, logE ival.I) (s0, s1 ival.I) {
	zero := ival.Int(0)
	nt := sum3(n)
	if nt == 0 {
		return zero, zero
	}
	p := d.probsI()
	var mu, f [3]ival.I
	for k := 0; k < 3; k++ {
		mu[k] = ival.Float(d.Mu[k])
		f[k] = ival.Exp(mu[k]).Div(p[k])
	}
	delta := ival.Sqrt(ival.Int(int64(nt)).Div(ival.Int(2)).Mul(logE))
	var nPlus, nMinus [3]ival.I
	for k := 0; k < 3; k++ {
		c := ival.Int(int64(n[k]))
		nPlus[k] = f[k].Mul(c.Add(delta))
		nMinus[k] = f[k].Mul(c.Sub(delta)).Max0()
	}
	tau0, tau1 := ival.Int(0), ival.Int(0)
	for k := 0; k < 3; k++ {
		e := ival.Exp(mu[k].Neg())
		tau0 = tau0.Add(p[k].Mul(e))
		tau1 = tau1.Add(p[k].Mul(mu[k]).Mul(e))
	}
	m1, m2, m3 := mu[0], mu[1], mu[2]

	// Eq. (2): s0 >= τ0 (μ2 n⁻_{μ3} − μ3 n⁺_{μ2}) / (μ2 − μ3)
	s0 = tau0.Mul(m2.Mul(nMinus[2]).Sub(m3.Mul(nPlus[1]))).Div(m2.Sub(m3)).Max0()
	// Eq. (3): s1 >= τ1 μ1 / ((μ2−μ3)(μ1−μ2−μ3)) ·
	//   [ n⁻_{μ2} − n⁺_{μ3} − (μ2²−μ3²)/μ1² · (n⁺_{μ1} − s0/τ0) ]
	// (the paper writes the denominator as μ1(μ2−μ3) − μ2² + μ3², which is the
	// same number divided by μ1).
	ratio := m2.Mul(m2).Sub(m3.Mul(m3)).Div(m1.Mul(m1))
	inner := nMinus[1].Sub(nPlus[2]).Sub(ratio.Mul(nPlus[0].Sub(s0.Div(tau0))))
	s1 = tau1.Mul(m1).Div(m2.Sub(m3).Mul(m1.Sub(m2).Sub(m3))).Mul(inner).Max0()
	return s0, s1
}

// decoyEstimate runs the decoy-state analysis on the observed statistics.
func decoyEstimate(c decoyCounts, d DecoyParams, sec SecurityParams, mode DecoyBound) decoyResult {
	r := decoyResult{sec: sec, mode: mode}
	r.eps = ival.Float(sec.EpsSec).Div(ival.Int(int64(mode.terms())))
	r.logE = ival.Ln(ival.Int(1).Div(r.eps))
	r.s0X, r.s1X = decoyLower(c.nX, d, r.logE)
	r.s0Z, r.s1Z = decoyLower(c.nZ, d, r.logE)

	// Eq. (4): v_{Z,1} <= τ1 (m⁺_{Z,μ2} − m⁻_{Z,μ3}) / (μ2 − μ3).
	p := d.probsI()
	mt := sum3(c.mZ)
	delta := ival.Int(0)
	if mt > 0 {
		delta = ival.Sqrt(ival.Int(int64(mt)).Div(ival.Int(2)).Mul(r.logE))
	}
	var mu [3]ival.I
	var mPlus, mMinus [3]ival.I
	for k := 0; k < 3; k++ {
		mu[k] = ival.Float(d.Mu[k])
		f := ival.Exp(mu[k]).Div(p[k])
		cnt := ival.Int(int64(c.mZ[k]))
		mPlus[k] = f.Mul(cnt.Add(delta))
		mMinus[k] = f.Mul(cnt.Sub(delta)).Max0()
	}
	tau1 := ival.Int(0)
	for k := 0; k < 3; k++ {
		tau1 = tau1.Add(p[k].Mul(mu[k]).Mul(ival.Exp(mu[k].Neg())))
	}
	r.v1Z = tau1.Mul(mPlus[1].Sub(mMinus[2])).Div(mu[1].Sub(mu[2])).Max0()

	if !r.s1Z.LoPositive() || !r.s1X.LoPositive() {
		r.why = "too few single-photon events to estimate the phase error rate"
		return r
	}
	// c and d are the lower bounds of the numbers of test-basis and key-basis
	// single-photon events. Both bounds on the phase error fall when c or d
	// grows, so using the lower bounds as exact numbers is safe.
	cI := ival.I{Lo: r.s1Z.Lo, Hi: r.s1Z.Lo}
	dI := ival.I{Lo: r.s1X.Lo, Hi: r.s1X.Lo}
	b := r.v1Z.Div(cI) // upper bound on the bit error rate of the test single photons
	r.bitErr = b
	if mode == BoundPaper {
		// Eq. (5): φ ≤ b + γ(ε, b, c, d), with
		//   γ = sqrt( (c+d)(1−b)b / (c d ln 2) · log2( (c+d)/(c d (1−b) b) · 1/ε² ) ).
		// γ grows with b for b ≤ ½ (the argument x = b(1−b) of x·log(B/x)
		// increases while x < B/e), so the upper end of b gives an upper bound.
		half := ival.Float(0.5)
		if b.Hi.Cmp(half.Lo) >= 0 {
			r.why = "single-photon bit error rate bound is not below 1/2"
			return r
		}
		bh := ival.I{Lo: b.Hi, Hi: b.Hi}
		if bh.Hi.Sign() <= 0 {
			r.why = "no bit error among the single-photon events: γ of the paper is undefined (use the conservative bound)"
			return r
		}
		x := bh.Mul(ival.Int(1).Sub(bh))
		cd := cI.Mul(dI)
		arg := cI.Add(dI).Div(cd.Mul(x)).Div(r.eps.Mul(r.eps))
		g2 := cI.Add(dI).Mul(x).Div(cd.Mul(ival.Ln(ival.Int(2)))).Mul(ival.Log2(arg))
		r.phi = b.Add(ival.Sqrt(g2))
		r.ok = true
		return r
	}
	if mode == BoundSharp {
		if phi, ok := sharpPhase(b.Hi, cI, dI, r.logE); ok {
			r.phi = phi
			r.ok = true
			return r
		}
	}
	// Serfling bound for sampling without replacement: the test-basis
	// single-photon events (c of them) are a random sample of all c + d
	// single-photon events. With probability ≥ 1 − ε,
	//   phase error rate (key) ≤ bit error rate (test) + μ,
	//   μ = sqrt( (c+d)/(c·d) · (c+1)/c · ½ ln(1/ε) ).
	r.phi = serflingPhase(b, cI, dI, r.logE)
	r.ok = true
	return r
}

// verdict says whether parameter estimation passed. A nil error means yes.
func (r decoyResult) verdict() error {
	switch {
	case !r.ok:
		return fmt.Errorf("%w: %s", ErrNotEnoughKey, r.why)
	case !r.phi.HiLess(r.sec.MaxQBER):
		return ErrEavesdropperDetected
	}
	return nil
}

// keyLength is Eq. (1) of the paper (without the floor, then rounded down to
// whole bytes): the allowed key length in bits for the given amount of
// information revealed by error correction.
func (r decoyResult) keyLength(leakEC int, epsCor float64) int {
	if !r.ok {
		return 0
	}
	// Both s_{X,0} and s_{X,1}(1 − h(φ)) increase with s_{X,0}, s_{X,1}, so the
	// lower bounds are used as exact numbers.
	s0 := ival.I{Lo: r.s0X.Lo, Hi: r.s0X.Lo}
	s1 := ival.I{Lo: r.s1X.Lo, Hi: r.s1X.Lo}
	h := binaryEntropyUpper(r.phi)
	pen1 := ival.Int(6).Mul(ival.Log2(ival.Int(int64(r.mode.terms())).Div(ival.Float(r.sec.EpsSec))))
	pen2 := ival.Log2(ival.Int(2).Div(ival.Float(epsCor)))
	v := s0.Add(s1.Mul(ival.Int(1).Sub(h))).Sub(ival.Int(int64(leakEC))).Sub(pen1).Sub(pen2)
	return wholeBytes(v.FloorLo())
}

// serflingPhase is b + μ with the μ described above.
func serflingPhase(b, c, d, logE ival.I) ival.I {
	mu := ival.Sqrt(c.Add(d).Div(c.Mul(d)).Mul(c.Add(ival.Int(1))).Div(c).Mul(logE).Div(ival.Int(2)))
	return b.Add(mu)
}

// sharpPhase is the threshold function of Proposition 2 and 3 of Mannalath,
// Zapatero and Curty (arXiv:2410.04095) with the relaxed Chernoff bound Γ⁺:
// the test sample has n = c single-photon events with error rate at most p,
// the population has N = c + d, and with probability at least 1 − ε the phase
// error rate of the key events is at most
//
//	q = (N·Γ⁺(p) − n·p) / (N − n),
//	Γ⁺(p) = (3κ + (1−2κ)p + 3·sqrt(κ(κ + p − p²))) / (1 + 4κ),  κ = 2·ln(1/ε)/(9n).
//
// Γ⁺ needs p ≤ (1−2κ)/(1+κ), and the proposition needs the slope Γ⁺'(p) to be
// at least n/N. If either fails, ok is false (the caller then uses Serfling).
func sharpPhase(pHi *big.Float, c, d, logE ival.I) (ival.I, bool) {
	p := ival.I{Lo: pHi, Hi: pHi}
	one := ival.Int(1)
	kappa := ival.Int(2).Mul(logE).Div(ival.Int(9).Mul(c))
	limit := one.Sub(ival.Int(2).Mul(kappa)).Div(one.Add(kappa))
	if limit.Sub(p).Lo.Sign() < 0 {
		return ival.I{}, false
	}
	root := ival.Sqrt(kappa.Mul(kappa.Add(p).Sub(p.Mul(p))))
	den := one.Add(ival.Int(4).Mul(kappa))
	one2k := one.Sub(ival.Int(2).Mul(kappa))
	gamma := ival.Int(3).Mul(kappa).Add(one2k.Mul(p)).Add(ival.Int(3).Mul(root)).Div(den)
	slope := one2k.Add(ival.Int(3).Mul(kappa).Mul(one.Sub(ival.Int(2).Mul(p))).Div(ival.Int(2).Mul(root))).Div(den)
	total := c.Add(d)
	if slope.Sub(c.Div(total)).Lo.Sign() < 0 {
		return ival.I{}, false
	}
	q := total.Mul(gamma).Sub(c.Mul(p)).Div(d)
	return q, true
}
