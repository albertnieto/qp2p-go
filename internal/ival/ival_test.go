package ival

import (
	"math"
	"math/big"
	"testing"
)

func contains(a I, x float64) bool {
	f := new(big.Float).SetFloat64(x)
	return a.Lo.Cmp(f) <= 0 && f.Cmp(a.Hi) <= 0
}

func relWidth(a I) float64 {
	w := new(big.Float).Sub(a.Hi, a.Lo)
	f, _ := w.Float64()
	m, _ := a.Hi.Float64()
	if m == 0 {
		return f
	}
	return math.Abs(f / m)
}

func TestExactRationalIsContained(t *testing.T) {
	third := Int(1).Div(Int(3))
	// 1/3 computed with 400 bits is within 2^-400 of the true value, far
	// inside the 2^-255-wide interval unless the interval is wrong.
	exact := new(big.Float).SetPrec(400).Quo(big.NewFloat(1), big.NewFloat(3))
	if third.Lo.Cmp(exact) > 0 || third.Hi.Cmp(exact) < 0 || third.Lo.Cmp(third.Hi) >= 0 {
		t.Fatalf("1/3 = %v", third)
	}
}

func TestArithmeticOutward(t *testing.T) {
	a, b := Float(0.1), Float(0.2)
	s := a.Add(b)
	p := a.Mul(b)
	d := a.Sub(b)
	q := a.Div(b)
	// 0.1 and 0.2 are exact binary numbers, so check against big.Float at high precision.
	x := new(big.Float).SetPrec(500).SetFloat64(0.1)
	y := new(big.Float).SetPrec(500).SetFloat64(0.2)
	check := func(name string, got I, want *big.Float) {
		if got.Lo.Cmp(want) > 0 || got.Hi.Cmp(want) < 0 {
			t.Fatalf("%s: %v does not contain the exact result", name, got)
		}
	}
	check("add", s, new(big.Float).SetPrec(500).Add(x, y))
	check("mul", p, new(big.Float).SetPrec(500).Mul(x, y))
	check("sub", d, new(big.Float).SetPrec(500).Sub(x, y))
	check("div", q, new(big.Float).SetPrec(500).Quo(x, y))
	if q.Neg().Hi.Sign() >= 0 || relWidth(q) > 1e-70 {
		t.Fatal("neg or width wrong")
	}
}

func TestSignsInMul(t *testing.T) {
	a := I{big.NewFloat(-2), big.NewFloat(3)}
	b := I{big.NewFloat(-5), big.NewFloat(4)}
	p := a.Mul(b)
	if f, _ := p.Lo.Float64(); f != -15 {
		t.Fatalf("lo = %v", f)
	}
	if f, _ := p.Hi.Float64(); f != 12 {
		t.Fatalf("hi = %v", f)
	}
}

func TestExpLnSqrtAgainstMath(t *testing.T) {
	for _, x := range []float64{-30, -5, -1, -0.5, -1e-9, 0, 1e-9, 0.1, 0.5, 1, 2, 10, 40} {
		e := Exp(Float(x))
		if !contains(e, math.Exp(x)) && math.Abs(e.LoFloat()-math.Exp(x)) > 4e-16*math.Exp(x) {
			t.Fatalf("exp(%v) = %v, math = %v", x, e, math.Exp(x))
		}
		if relWidth(e) > 1e-60 {
			t.Fatalf("exp(%v) too wide: %v", x, relWidth(e))
		}
	}
	for _, x := range []float64{1e-12, 0.001, 0.3, 0.5, 0.75, 1, 1.5, 2, 3, 10, 1e6, 1e30} {
		l := Ln(Float(x))
		if math.Abs(l.LoFloat()-math.Log(x)) > 4e-16*math.Max(1, math.Abs(math.Log(x))) {
			t.Fatalf("ln(%v) = %v, math = %v", x, l, math.Log(x))
		}
		if relWidth(l) > 1e-60 && math.Abs(math.Log(x)) > 1e-3 {
			t.Fatalf("ln(%v) too wide: %v", x, relWidth(l))
		}
		l2 := Log2(Float(x))
		if math.Abs(l2.LoFloat()-math.Log2(x)) > 4e-16*math.Max(1, math.Abs(math.Log2(x))) {
			t.Fatalf("log2(%v) = %v, math = %v", x, l2, math.Log2(x))
		}
	}
	for _, x := range []float64{0, 1e-20, 0.25, 2, 1e10} {
		s := Sqrt(Float(x))
		if math.Abs(s.LoFloat()-math.Sqrt(x)) > 4e-16*math.Sqrt(x)+1e-300 {
			t.Fatalf("sqrt(%v) = %v", x, s)
		}
		sq := s.Mul(s)
		if sq.Lo.Cmp(new(big.Float).SetFloat64(x)) > 0 || sq.Hi.Cmp(new(big.Float).SetFloat64(x)) < 0 {
			t.Fatalf("sqrt(%v)^2 = %v does not contain x", x, sq)
		}
	}
}

func TestKnownConstants(t *testing.T) {
	// ln 2 and e to many digits.
	ln2s := "0.693147180559945309417232121458176568075500134360255254120680009"
	want, _ := new(big.Float).SetPrec(300).SetString(ln2s)
	got := ln2()
	tol := new(big.Float).SetPrec(300).SetMantExp(big.NewFloat(1), -190)
	for _, end := range []*big.Float{got.Lo, got.Hi} {
		if new(big.Float).Abs(new(big.Float).Sub(end, want)).Cmp(tol) > 0 {
			t.Fatalf("ln2 off: %v", end.Text('g', 70))
		}
	}
	eStr := "2.718281828459045235360287471352662497757247093699959574966967627"
	we, _ := new(big.Float).SetPrec(300).SetString(eStr)
	ge := Exp(Int(1))
	// The decimal string above has 65 digits, so compare within 1e-60.
	tolE := new(big.Float).SetPrec(300).SetMantExp(big.NewFloat(1), -200)
	for _, end := range []*big.Float{ge.Lo, ge.Hi} {
		if new(big.Float).Abs(new(big.Float).Sub(end, we)).Cmp(tolE) > 0 {
			t.Fatalf("e = %v", end.Text('g', 70))
		}
	}
}

func TestConversions(t *testing.T) {
	a := Int(1).Div(Int(3))
	if !(a.LoFloat() <= 1.0/3 && a.HiFloat() >= 1.0/3) || a.LoFloat() >= a.HiFloat() {
		t.Fatalf("float bounds %v %v", a.LoFloat(), a.HiFloat())
	}
	for _, tc := range []struct {
		x    float64
		want int
	}{{3.7, 3}, {3, 3}, {-0.5, -1}, {-3, -3}, {0, 0}} {
		if got := Float(tc.x).FloorLo(); got != tc.want {
			t.Fatalf("FloorLo(%v) = %d, want %d", tc.x, got, tc.want)
		}
	}
	if !Float(1).Sub(Float(2)).Max0().Hi.IsInt() || Float(-3).Max0().Lo.Sign() != 0 {
		t.Fatal("Max0")
	}
	if !Float(0.1).HiLess(0.2) || Float(0.3).HiLess(0.2) || !Float(1).LoPositive() || Float(0).LoPositive() {
		t.Fatal("comparisons")
	}
}
