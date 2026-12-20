package qkd

import (
	"fmt"
	"math"
	"math/big"

	"github.com/albertnieto/qp2p-go/internal/ival"
)

// Security parameters and the finite-key formula of
//
//	M. Tomamichel, C. C. W. Lim, N. Gisin, R. Renner,
//	"Tight finite-key analysis for quantum cryptography",
//	Nature Communications 3, 634 (2012), arXiv:1103.4130, Eq. (2).
//
// With n raw key bits (key basis), k test bits (test basis), tolerated error
// rate Q_tol, and leak_EC bits revealed by error correction, a key of length
//
//	ℓ ≤ n·(1 − h(Q_tol + μ)) − leak_EC − log2(2 / (ε_sec² · ε_cor))
//	μ = sqrt( (n+k)/(n·k) · (k+1)/k · ln(4/ε_sec) )
//
// is ε_sec-secret, and the protocol is ε_cor-correct when keys are compared
// with a universal₂ hash of ⌈log2(1/ε_cor)⌉ bits. (q = 1 for an ideal
// single-photon BB84 source.)

// Default security parameters.
const (
	DefaultMaxQBER = 0.05  // Q_tol: the protocol aborts above this error rate
	DefaultEpsSec  = 1e-10 // secrecy
	DefaultEpsCor  = 1e-15 // correctness
)

// SecurityParams are the values the key length depends on. Alice proposes
// them; Bob refuses values weaker than his own.
type SecurityParams struct {
	MaxQBER float64 // Q_tol
	EpsSec  float64 // ε_sec
	EpsCor  float64 // ε_cor
}

func (p SecurityParams) withDefaults() SecurityParams {
	if p.MaxQBER == 0 {
		p.MaxQBER = DefaultMaxQBER
	}
	if p.EpsSec == 0 {
		p.EpsSec = DefaultEpsSec
	}
	if p.EpsCor == 0 {
		p.EpsCor = DefaultEpsCor
	}
	return p
}

func (p SecurityParams) validate() error {
	if !(p.MaxQBER > 0 && p.MaxQBER < 0.5) {
		return fmt.Errorf("max QBER must be between 0 and 0.5, got %v", p.MaxQBER)
	}
	if !(p.EpsSec > 0 && p.EpsSec < 1) || !(p.EpsCor > 0 && p.EpsCor < 1) {
		return fmt.Errorf("epsilon values must be between 0 and 1")
	}
	if p.EpsCor < 1e-30 {
		return fmt.Errorf("eps-cor below 1e-30 is not supported")
	}
	return nil
}

// atLeastAsStrongAs reports whether p is at least as strict as limit.
func (p SecurityParams) atLeastAsStrongAs(limit SecurityParams) bool {
	return p.MaxQBER <= limit.MaxQBER && p.EpsSec <= limit.EpsSec && p.EpsCor <= limit.EpsCor
}

// binaryEntropy is the truncated binary entropy used in the paper:
// h(x) = −x·log2(x) − (1−x)·log2(1−x) for x ≤ 1/2, and 1 above.
// This float64 version is for display and tests only; the security
// decisions use binaryEntropyUpper.
func binaryEntropy(x float64) float64 {
	switch {
	case x <= 0:
		return 0
	case x >= 0.5:
		return 1
	}
	return -x*math.Log2(x) - (1-x)*math.Log2(1-x)
}

// binaryEntropyUpper returns an interval whose upper end is at least h(y) for
// every y in x. h is increasing on [0, 1/2], so it is enough to evaluate it at
// the upper end of x.
func binaryEntropyUpper(x ival.I) ival.I {
	if !x.HiLess(0.5) {
		return ival.Int(1)
	}
	if x.Hi.Sign() <= 0 {
		return ival.Int(0)
	}
	xh := ival.I{Lo: x.Hi, Hi: x.Hi}
	one := ival.Int(1)
	a := xh.Mul(ival.Log2(xh)).Neg()
	b := one.Sub(xh).Mul(ival.Log2(one.Sub(xh))).Neg()
	return a.Add(b)
}

// statisticalMargin is μ: how much the error rate of the n key bits may
// exceed the error rate measured on the k test bits (except with a
// probability tied to ε_sec). float64 version for display.
func statisticalMargin(n, k int, epsSec float64) float64 {
	nf, kf := float64(n), float64(k)
	return math.Sqrt((nf + kf) / (nf * kf) * (kf + 1) / kf * math.Log(4/epsSec))
}

// statisticalMarginI is the rigorous version of statisticalMargin.
func statisticalMarginI(n, k int, epsSec float64) ival.I {
	nI, kI := ival.Int(int64(n)), ival.Int(int64(k))
	r := nI.Add(kI).Div(nI.Mul(kI)).Mul(kI.Add(ival.Int(1))).Div(kI)
	return ival.Sqrt(r.Mul(ival.Ln(ival.Int(4).Div(ival.Float(epsSec)))))
}

// verifyHashBits is ⌈log2(1/ε_cor)⌉, the length of the key check hash.
func verifyHashBits(epsCor float64) int {
	l := ival.Log2(ival.Int(1).Div(ival.Float(epsCor)))
	n := l.FloorLo()
	// ⌈x⌉ for an interval: round the upper end up to be safe (a longer hash
	// only improves correctness).
	if float64(n) < l.HiFloat() {
		n++
	}
	return n
}

// secretKeyLength returns the largest allowed key length in bits, rounded
// down to a whole number of bytes (0 if no key is possible). The value is a
// proven lower bound of the formula: every operation uses outward-rounded
// interval arithmetic.
func secretKeyLength(n, k, leakEC int, p SecurityParams) int {
	if n <= 0 || k <= 0 {
		return 0
	}
	mu := statisticalMarginI(n, k, p.EpsSec)
	h := binaryEntropyUpper(ival.Float(p.MaxQBER).Add(mu))
	eps := ival.Float(p.EpsSec)
	penalty := ival.Log2(ival.Int(2).Div(eps.Mul(eps).Mul(ival.Float(p.EpsCor))))
	v := ival.Int(int64(n)).Mul(ival.Int(1).Sub(h)).Sub(ival.Int(int64(leakEC))).Sub(penalty)
	return wholeBytes(v.FloorLo())
}

func wholeBytes(bits int) int {
	if bits < 8 {
		return 0
	}
	return bits - bits%8
}

// exceeds reports whether errors/total > tol, computed exactly (no rounding).
func exceeds(errors, total int, tol float64) bool {
	t := new(big.Rat).SetFloat64(tol)
	if t == nil {
		return true
	}
	return big.NewRat(int64(errors), 1).Cmp(t.Mul(t, big.NewRat(int64(total), 1))) > 0
}
