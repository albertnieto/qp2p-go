// Package ival implements interval arithmetic with outward rounding.
//
// An interval I = [Lo, Hi] is guaranteed to contain the exact real result of
// the computation that produced it. Every operation rounds its lower end down
// and its upper end up, so rounding errors can only make an interval wider,
// never wrong. The key-length formulas use this package so that the final
// answer is a proven lower bound, not a floating-point estimate.
//
// Numbers have 256 bits of precision. exp, ln and sqrt add explicit bounds for
// their series truncation (about 2^-270), far below the precision.
package ival

import (
	"fmt"
	"math"
	"math/big"
	"sync"
)

const prec = 256

// I is a closed interval [Lo, Hi].
type I struct{ Lo, Hi *big.Float }

func nf(mode big.RoundingMode) *big.Float { return new(big.Float).SetPrec(prec).SetMode(mode) }

// Float returns the exact interval [x, x]. x must be finite.
func Float(x float64) I {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		panic(fmt.Sprintf("ival: not a finite number: %v", x))
	}
	return I{nf(big.ToNearestEven).SetFloat64(x), nf(big.ToNearestEven).SetFloat64(x)}
}

// Int returns the exact interval [n, n].
func Int(n int64) I {
	return I{nf(big.ToNearestEven).SetInt64(n), nf(big.ToNearestEven).SetInt64(n)}
}

func point(x *big.Float) I { return I{new(big.Float).Copy(x), new(big.Float).Copy(x)} }

// Add returns a + b.
func (a I) Add(b I) I {
	return I{nf(big.ToNegativeInf).Add(a.Lo, b.Lo), nf(big.ToPositiveInf).Add(a.Hi, b.Hi)}
}

// Sub returns a - b.
func (a I) Sub(b I) I {
	return I{nf(big.ToNegativeInf).Sub(a.Lo, b.Hi), nf(big.ToPositiveInf).Sub(a.Hi, b.Lo)}
}

// Neg returns -a.
func (a I) Neg() I {
	return I{nf(big.ToNegativeInf).Neg(a.Hi), nf(big.ToPositiveInf).Neg(a.Lo)}
}

func pairs(a, b I) [4][2]*big.Float {
	return [4][2]*big.Float{{a.Lo, b.Lo}, {a.Lo, b.Hi}, {a.Hi, b.Lo}, {a.Hi, b.Hi}}
}

// Mul returns a · b.
func (a I) Mul(b I) I {
	var lo, hi *big.Float
	for _, p := range pairs(a, b) {
		d := nf(big.ToNegativeInf).Mul(p[0], p[1])
		u := nf(big.ToPositiveInf).Mul(p[0], p[1])
		if lo == nil || d.Cmp(lo) < 0 {
			lo = d
		}
		if hi == nil || u.Cmp(hi) > 0 {
			hi = u
		}
	}
	return I{lo, hi}
}

// Div returns a / b. It panics if b contains zero.
func (a I) Div(b I) I {
	if b.Lo.Sign()*b.Hi.Sign() <= 0 {
		panic("ival: division by an interval containing zero")
	}
	var lo, hi *big.Float
	for _, p := range pairs(a, b) {
		d := nf(big.ToNegativeInf).Quo(p[0], p[1])
		u := nf(big.ToPositiveInf).Quo(p[0], p[1])
		if lo == nil || d.Cmp(lo) < 0 {
			lo = d
		}
		if hi == nil || u.Cmp(hi) > 0 {
			hi = u
		}
	}
	return I{lo, hi}
}

// MulInt returns a · n.
func (a I) MulInt(n int64) I { return a.Mul(Int(n)) }

// Max0 returns the interval with its lower end raised to 0 if it was
// negative. Use it when the true value is known to be non-negative.
func (a I) Max0() I {
	r := I{new(big.Float).Copy(a.Lo), new(big.Float).Copy(a.Hi)}
	if r.Lo.Sign() < 0 {
		r.Lo.SetInt64(0)
	}
	if r.Hi.Sign() < 0 {
		r.Hi.SetInt64(0)
	}
	return r
}

// widen moves both ends away from each other by a relative 2^-200.
func (a I) widen() I {
	eps := new(big.Float).SetPrec(prec).SetMantExp(big.NewFloat(1), -200)
	grow := func(x *big.Float, mode big.RoundingMode, dir int) *big.Float {
		d := nf(mode).Mul(new(big.Float).Abs(x), eps)
		if dir < 0 {
			return nf(big.ToNegativeInf).Sub(x, d)
		}
		return nf(big.ToPositiveInf).Add(x, d)
	}
	return I{grow(a.Lo, big.ToPositiveInf, -1), grow(a.Hi, big.ToPositiveInf, +1)}
}

// Sqrt returns √a. It panics if a is negative. big.Float.Sqrt is not
// guaranteed to round in the requested direction, so the result is widened by
// a relative 2^-200.
func Sqrt(a I) I {
	if a.Lo.Sign() < 0 {
		panic("ival: square root of a negative number")
	}
	r := I{nf(big.ToNegativeInf).Sqrt(a.Lo), nf(big.ToPositiveInf).Sqrt(a.Hi)}.widen()
	if r.Lo.Sign() < 0 {
		r.Lo.SetInt64(0)
	}
	return r
}

// --- series helpers ---

func two(e int) *big.Float { return new(big.Float).SetPrec(prec).SetMantExp(big.NewFloat(1), e) }

// expPoint returns an interval containing e^x for a single number x.
func expPoint(x *big.Float) I {
	// Reduce: y = x / 2^m with |y| <= 1/16, then square m times.
	m := 0
	if x.Sign() != 0 {
		e := new(big.Float).Abs(x).MantExp(nil) // |x| = mant · 2^e, mant in [0.5, 1)
		if e+4 > 0 {
			m = e + 4
		}
	}
	y := new(big.Float).SetPrec(prec).SetMantExp(x, -m) // exact
	Y := point(y)
	// Taylor series with an explicit remainder: for |y| <= 1/16 and J terms,
	// |e^y - sum| <= 2 |y|^J / J!.
	const J = 40
	sum, term := Int(1), Int(1)
	for j := 1; j < J; j++ {
		term = term.Mul(Y).Div(Int(int64(j)))
		sum = sum.Add(term)
	}
	term = term.Mul(Y).Div(Int(J)) // y^J / J!
	rem := new(big.Float).Abs(term.Hi)
	if l := new(big.Float).Abs(term.Lo); l.Cmp(rem) > 0 {
		rem = l
	}
	rem = nf(big.ToPositiveInf).Mul(rem, big.NewFloat(2))
	e := sum.Add(I{nf(big.ToNegativeInf).Neg(rem), rem})
	for i := 0; i < m; i++ {
		e = e.Mul(e)
	}
	return e
}

// Exp returns e^a.
func Exp(a I) I { return I{expPoint(a.Lo).Lo, expPoint(a.Hi).Hi} }

var (
	ln2Once sync.Once
	ln2Val  I
)

// atanhSeries returns an interval containing atanh(z) using J terms. The
// caller passes remExp such that the truncation error is below 2^remExp:
// for |z| <= zmax the error is at most zmax^(2J+1) / ((2J+1)(1-zmax^2)).
func atanhSeries(z I, J, remExp int) I {
	z2 := z.Mul(z)
	pw := z
	sum := z
	for j := 1; j < J; j++ {
		pw = pw.Mul(z2)
		sum = sum.Add(pw.Div(Int(int64(2*j + 1))))
	}
	r := two(remExp)
	return sum.Add(I{nf(big.ToNegativeInf).Neg(r), r})
}

func ln2() I {
	ln2Once.Do(func() {
		third := Int(1).Div(Int(3))
		// |z| = 1/3, J = 120: error < 3^-241 · 9/8 / 241 < 2^-380; use 2^-370.
		ln2Val = atanhSeries(third, 120, -370).MulInt(2) // ln 2 = 2·atanh(1/3)
	})
	return ln2Val
}

// lnPoint returns an interval containing ln x for a single number x > 0.
func lnPoint(x *big.Float) I {
	m := new(big.Float).SetPrec(prec)
	e := new(big.Float).SetPrec(prec).Set(x).MantExp(m) // x = m · 2^e, m in [0.5, 1)
	if m.Cmp(big.NewFloat(0.75)) < 0 {
		m.Mul(m, big.NewFloat(2))
		e--
	}
	M := point(m)
	z := M.Sub(Int(1)).Div(M.Add(Int(1))) // |z| <= 1/5
	// |z| <= 1/5, J = 60: error < 5^-121 · 25/24 / 121 < 2^-281; use 2^-270.
	lnm := atanhSeries(z, 60, -270).MulInt(2)
	return lnm.Add(ln2().MulInt(int64(e)))
}

// Ln returns the natural logarithm of a. It panics if a is not positive.
func Ln(a I) I {
	if a.Lo.Sign() <= 0 {
		panic("ival: logarithm of a non-positive number")
	}
	return I{lnPoint(a.Lo).Lo, lnPoint(a.Hi).Hi}
}

// Log2 returns the base-2 logarithm of a.
func Log2(a I) I { return Ln(a).Div(ln2()) }

// --- conversions and comparisons ---

// LoFloat returns the lower end rounded down to a float64.
func (a I) LoFloat() float64 {
	f, acc := a.Lo.Float64()
	if acc == big.Above {
		f = math.Nextafter(f, math.Inf(-1))
	}
	return f
}

// HiFloat returns the upper end rounded up to a float64.
func (a I) HiFloat() float64 {
	f, acc := a.Hi.Float64()
	if acc == big.Below {
		f = math.Nextafter(f, math.Inf(1))
	}
	return f
}

// FloorLo returns the largest integer that is certainly <= every value in a,
// clamped to the int range.
func (a I) FloorLo() int {
	f, _ := a.Lo.Float64()
	if f >= float64(math.MaxInt32)*1024 {
		return math.MaxInt32 * 1024
	}
	if f <= -float64(math.MaxInt32)*1024 {
		return -math.MaxInt32 * 1024
	}
	i, _ := a.Lo.Int(nil) // truncates toward zero
	n := int(i.Int64())
	if a.Lo.Sign() < 0 && new(big.Float).SetInt(i).Cmp(a.Lo) != 0 {
		n--
	}
	return n
}

// HiLess reports whether every value in a is strictly less than x.
func (a I) HiLess(x float64) bool { return a.Hi.Cmp(new(big.Float).SetFloat64(x)) < 0 }

// LoPositive reports whether every value in a is strictly positive.
func (a I) LoPositive() bool { return a.Lo.Sign() > 0 }

func (a I) String() string { return fmt.Sprintf("[%.15g, %.15g]", a.LoFloat(), a.HiFloat()) }
