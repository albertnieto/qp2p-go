package ival

import (
	"math"
	"math/big"
	"math/rand"
	"testing"
)

// Independent high-precision references (1200 bits). They share no code with
// the package: exp uses Taylor series on x/2^20 followed by squaring, ln uses
// Halley iteration on that exp.

const refPrec = 1200

func nfRef() *big.Float { return new(big.Float).SetPrec(refPrec) }

func refExp(x *big.Float) *big.Float {
	const m = 24
	y := nfRef().SetMantExp(x, -m)
	sum, term := nfRef().SetInt64(1), nfRef().SetInt64(1)
	for n := 1; n < 400; n++ {
		term.Mul(term, y)
		term.Quo(term, nfRef().SetInt64(int64(n)))
		sum.Add(sum, term)
	}
	for i := 0; i < m; i++ {
		sum.Mul(sum, sum)
	}
	return sum
}

func refLn(x *big.Float) *big.Float {
	f, _ := x.Float64()
	y := nfRef().SetFloat64(math.Log(f))
	two := nfRef().SetInt64(2)
	for i := 0; i < 6; i++ {
		e := refExp(y)
		num := nfRef().Sub(x, e)
		den := nfRef().Add(x, e)
		y.Add(y, nfRef().Mul(two, nfRef().Quo(num, den)))
	}
	return y
}

func hasValue(a I, v *big.Float) bool { return a.Lo.Cmp(v) <= 0 && v.Cmp(a.Hi) <= 0 }

func width(a I, v *big.Float) float64 {
	w := nfRef().Sub(a.Hi, a.Lo)
	if v.Sign() != 0 {
		w.Quo(w, nfRef().Abs(v))
	}
	f, _ := w.Float64()
	return f
}

func TestFunctionsContainTrueValues(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	maxW := math.Ldexp(1, -197)
	for i := 0; i < 300; i++ {
		x := math.Ldexp(1+rng.Float64(), rng.Intn(40)-20) // 2^-20 .. 2^20
		bx := nfRef().SetFloat64(x)
		if g := Sqrt(Float(x)); !hasValue(g, nfRef().Sqrt(bx)) || width(g, nfRef().Sqrt(bx)) > maxW {
			t.Fatalf("sqrt(%v): %v", x, g)
		}
		if g := Ln(Float(x)); !hasValue(g, refLn(bx)) {
			t.Fatalf("ln(%v): %v", x, g)
		}
		ln := refLn(bx)
		if x != 1 {
			if width(Ln(Float(x)), ln) > maxW {
				t.Fatalf("ln(%v) too wide", x)
			}
		}
		l2 := nfRef().Quo(ln, refLn(nfRef().SetInt64(2)))
		if g := Log2(Float(x)); !hasValue(g, l2) {
			t.Fatalf("log2(%v): %v", x, g)
		}
		e := (rng.Float64() - 0.5) * 80 // -40 .. 40
		be := nfRef().SetFloat64(e)
		want := refExp(be)
		if g := Exp(Float(e)); !hasValue(g, want) || width(g, want) > maxW {
			t.Fatalf("exp(%v): %v", e, g)
		}
	}
}

func TestOperationsContainTrueValues(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 2000; i++ {
		x := (rng.Float64() - 0.5) * math.Pow(10, float64(rng.Intn(12)-6))
		y := (rng.Float64() - 0.5) * math.Pow(10, float64(rng.Intn(12)-6))
		bx, by := nfRef().SetFloat64(x), nfRef().SetFloat64(y)
		a, b := Float(x), Float(y)
		if !hasValue(a.Add(b), nfRef().Add(bx, by)) || !hasValue(a.Sub(b), nfRef().Sub(bx, by)) ||
			!hasValue(a.Mul(b), nfRef().Mul(bx, by)) {
			t.Fatalf("add/sub/mul of %v, %v", x, y)
		}
		if y != 0 && !hasValue(a.Div(b), nfRef().Quo(bx, by)) {
			t.Fatalf("div of %v, %v", x, y)
		}
		// A wide interval must contain the result for every point inside it.
		w := I{Lo: nfRef().SetFloat64(math.Min(x, y)), Hi: nfRef().SetFloat64(math.Max(x, y))}
		z := (x + y) / 2
		bz := nfRef().SetFloat64(z)
		if !hasValue(w.Mul(w), nfRef().Mul(bz, bz)) || !hasValue(w.Add(w), nfRef().Add(bz, bz)) {
			t.Fatalf("interval product misses a point: %v", w)
		}
	}
}
