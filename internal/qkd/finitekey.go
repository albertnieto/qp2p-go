package qkd

import (
	"fmt"
	"math"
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
func binaryEntropy(x float64) float64 {
	switch {
	case x <= 0:
		return 0
	case x >= 0.5:
		return 1
	}
	return -x*math.Log2(x) - (1-x)*math.Log2(1-x)
}

// statisticalMargin is μ: how much the error rate of the n key bits may
// exceed the error rate measured on the k test bits (except with a
// probability tied to ε_sec).
func statisticalMargin(n, k int, epsSec float64) float64 {
	nf, kf := float64(n), float64(k)
	return math.Sqrt((nf + kf) / (nf * kf) * (kf + 1) / kf * math.Log(4/epsSec))
}

// verifyHashBits is ⌈log2(1/ε_cor)⌉, the length of the key check hash.
func verifyHashBits(epsCor float64) int {
	return int(math.Ceil(math.Log2(1 / epsCor)))
}

// secretKeyLength returns the largest allowed key length in bits, rounded
// down to a whole number of bytes (0 if no key is possible).
func secretKeyLength(n, k, leakEC int, p SecurityParams) int {
	if n <= 0 || k <= 0 {
		return 0
	}
	mu := statisticalMargin(n, k, p.EpsSec)
	v := float64(n)*(1-binaryEntropy(p.MaxQBER+mu)) - float64(leakEC) -
		math.Log2(2/(p.EpsSec*p.EpsSec*p.EpsCor))
	if v < 8 {
		return 0
	}
	l := int(math.Floor(v))
	return l - l%8
}
