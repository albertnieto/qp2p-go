package qkd

import (
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"sync"

	"github.com/albertnieto/qp2p-go/internal/ival"
)

// Randomness.
//
// Every random choice in the program, secret or simulated, comes from
// crypto/rand. Reads are buffered only to avoid one system call per number.
//
// Random events with a given probability are sampled exactly:
//
//   - bernoulli(p) returns true with probability exactly p for the float64 value
//     p (not a 53-bit approximation of it).
//   - discrete.sample draws from a distribution given by cumulative intervals.
//     The result can differ from the ideal distribution only when the random
//     number falls inside an interval of width below 2^-250 (never in practice),
//     plus, for Poisson, a tail cut at probability 2^-128.
//
// The *values* of the probabilities that the physics model computes in
// float64 (the Malus-law probability cos²θ) carry the rounding error of that
// computation (about 2^-52).

const rngBufSize = 1 << 16

var (
	rngMu  sync.Mutex
	rngBuf [rngBufSize]byte
	rngPos = rngBufSize
)

// randWord is the source of random 64-bit words; tests replace it.
var randWord = streamUint64

func streamUint64() uint64 {
	rngMu.Lock()
	defer rngMu.Unlock()
	if rngPos+8 > rngBufSize {
		if _, err := rand.Read(rngBuf[:]); err != nil {
			panic(fmt.Sprintf("crypto/rand failed: %v", err))
		}
		rngPos = 0
	}
	var v uint64
	for i := 0; i < 8; i++ {
		v = v<<8 | uint64(rngBuf[rngPos+i])
	}
	rngPos += 8
	return v
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return b
}

func randomBit() uint8 { return uint8(streamUint64() & 1) }

func randomBits(n int) []uint8 {
	b := randomBytes(n)
	for i := range b {
		b[i] &= 1
	}
	return b
}

// bernoulli returns true with probability exactly p (p is clamped to [0, 1]).
//
// With T = p·2^64 (exact in float64) and a uniform 64-bit word u, "u < T" has
// probability ⌊T⌋/2^64 + 2^-64·[u = ⌊T⌋ and the fractional part of T "hits"].
// The fractional part is resolved by repeating the experiment with p = frac(T),
// so P(true) = (⌊T⌋ + frac(T))/2^64 = p exactly.
func bernoulli(p float64) bool {
	for {
		if !(p > 0) { // also catches NaN
			return false
		}
		if p >= 1 {
			return true
		}
		t := math.Ldexp(p, 64)
		fl := math.Floor(t)
		f := uint64(fl)
		u := randWord()
		if u < f {
			return true
		}
		if u > f {
			return false
		}
		p = t - fl
	}
}

// randomBases picks each basis independently: TestBasis with probability
// pTest, KeyBasis otherwise.
func randomBases(n int, pTest float64) []Basis {
	out := make([]Basis, n)
	for i := range out {
		if bernoulli(pTest) {
			out[i] = TestBasis
		} else {
			out[i] = KeyBasis
		}
	}
	return out
}

// discrete samples an index i with probability F(i) − F(i−1), where F(i) is
// known as the interval cum[i] (the last index takes all remaining mass).
type discrete struct {
	cum    []ival.I
	fl, ce []uint64 // ⌊Lo·2^64⌋ and ⌈Hi·2^64⌉, saturated
}

func word64(x *big.Float, up bool) uint64 {
	// x in [0, 1]
	t := new(big.Float).SetPrec(x.Prec()+64).Mul(x, new(big.Float).SetMantExp(big.NewFloat(1), 64))
	i, acc := t.Int(nil)
	if up && acc == big.Below {
		i.Add(i, big.NewInt(1))
	}
	if i.BitLen() > 64 {
		return ^uint64(0)
	}
	return i.Uint64()
}

func newDiscrete(cum []ival.I) *discrete {
	d := &discrete{cum: cum, fl: make([]uint64, len(cum)), ce: make([]uint64, len(cum))}
	for i, c := range cum {
		lo, hi := c.Lo, c.Hi
		if lo.Sign() < 0 {
			lo = new(big.Float)
		}
		d.fl[i] = word64(lo, false)
		d.ce[i] = word64(hi, true)
	}
	return d
}

// sample returns the smallest i < len(cum) with U < F(i) for a uniform U, or
// len(cum) if there is none.
func (d *discrete) sample() int {
	words := []uint64{randWord()}
	for i := range d.cum {
		// Fast path on the first word.
		w := words[0]
		if w < ^uint64(0) && w+1 <= d.fl[i] {
			return i // U < Lo(F(i))
		}
		if w >= d.ce[i] {
			continue // U ≥ Hi(F(i))
		}
		// Slow path: refine U with more random words until decided.
		for {
			less, decided := d.compare(words, i)
			if decided {
				if less {
					return i
				}
				break
			}
			if len(words) >= 8 {
				break // interval narrower than 2^-500: treat as "not less"
			}
			words = append(words, randWord())
		}
	}
	return len(d.cum)
}

// compare decides U < cum[i] for U ∈ [u, u + 2^-64w).
func (d *discrete) compare(words []uint64, i int) (less, decided bool) {
	w := len(words)
	prec := uint(64*w + 8)
	u := new(big.Float).SetPrec(prec)
	for j := w - 1; j >= 0; j-- {
		u.Add(u, new(big.Float).SetPrec(prec).SetUint64(words[j]))
		u.SetMantExp(u, -64)
	}
	// u = Σ words[j]·2^-64(j+1)
	top := new(big.Float).SetPrec(prec).Add(u, new(big.Float).SetPrec(prec).SetMantExp(big.NewFloat(1), -64*w))
	if top.Cmp(d.cum[i].Lo) <= 0 {
		return true, true
	}
	if u.Cmp(d.cum[i].Hi) >= 0 {
		return false, true
	}
	return false, false
}

// poissonTable caches the sampler for each mean photon number.
var (
	poissonMu    sync.Mutex
	poissonCache = map[float64]*discrete{}
)

// poissonTailBits is the tail cut: the sampler ignores probability below
// 2^-poissonTailBits.
const poissonTailBits = 128

func poissonSampler(mu float64) *discrete {
	poissonMu.Lock()
	defer poissonMu.Unlock()
	if d, ok := poissonCache[mu]; ok {
		return d
	}
	m := ival.Float(mu)
	term := ival.Exp(m.Neg()) // e^-μ μ^0/0!
	cdf := term
	cum := []ival.I{cdf}
	limit := ival.Int(1).Sub(ival.I{Lo: new(big.Float).SetMantExp(big.NewFloat(1), -poissonTailBits), Hi: new(big.Float).SetMantExp(big.NewFloat(1), -poissonTailBits)})
	for n := 1; n < 1000 && cdf.Lo.Cmp(limit.Hi) < 0; n++ {
		term = term.Mul(m).Div(ival.Int(int64(n)))
		cdf = cdf.Add(term)
		cum = append(cum, cdf)
	}
	d := newDiscrete(cum)
	poissonCache[mu] = d
	return d
}

// poisson returns a Poisson(mu) random number.
func poisson(mu float64) uint16 {
	if mu == 0 {
		return 0
	}
	return uint16(poissonSampler(mu).sample())
}

// Bernoulli returns true with probability exactly p (for the float64 value p).
// It is exported for the simulations in other packages.
func Bernoulli(p float64) bool { return bernoulli(p) }

// Poisson returns a Poisson(mu) random number, sampled as described at the top
// of this file.
func Poisson(mu float64) int { return int(poisson(mu)) }

// SampleIntensity draws an intensity index with the exact probabilities
// P[0], P[1] and 1 − P[0] − P[1].
func (d DecoyParams) SampleIntensity() int { return d.sampleIntensity() }

// Probs returns the three intensity probabilities.
func (d DecoyParams) Probs() [3]float64 { return d.probs() }
