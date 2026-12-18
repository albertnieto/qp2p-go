package uhash

import (
	"bytes"
	"crypto/rand"
	"math/big"
	"testing"
)

func randBits(n int) []uint8 {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] &= 1
	}
	return b
}

func naiveToeplitz(seed, x []uint8, m int) []uint8 {
	n := len(x)
	out := make([]uint8, m)
	for i := 0; i < m; i++ {
		var acc uint8
		for j := 0; j < n; j++ {
			acc ^= seed[i-j+n-1] & x[j]
		}
		out[i] = acc
	}
	return out
}

func TestToeplitzMatchesDefinition(t *testing.T) {
	for _, sz := range [][2]int{{1, 1}, {5, 3}, {63, 64}, {64, 1}, {65, 70}, {200, 129}, {1000, 333}} {
		n, m := sz[0], sz[1]
		seed, x := randBits(n+m-1), randBits(n)
		got, err := Toeplitz(seed, x, m)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, naiveToeplitz(seed, x, m)) {
			t.Fatalf("n=%d m=%d: fast Toeplitz differs from the definition", n, m)
		}
	}
}

func TestToeplitzErrors(t *testing.T) {
	if _, err := Toeplitz(randBits(5), randBits(4), 3); err == nil {
		t.Fatal("expected seed length error")
	}
	if _, err := Toeplitz(nil, nil, 1); err == nil {
		t.Fatal("expected empty input error")
	}
}

// For fixed x ≠ x', the collision probability over random seeds must be 2^-m.
func TestToeplitzUniversal(t *testing.T) {
	const n, m, trials = 40, 3, 40000
	x, y := randBits(n), randBits(n)
	y[7] ^= 1
	coll := 0
	for i := 0; i < trials; i++ {
		seed := randBits(n + m - 1)
		a, _ := Toeplitz(seed, x, m)
		b, _ := Toeplitz(seed, y, m)
		if bytes.Equal(a, b) {
			coll++
		}
	}
	rate := float64(coll) / trials
	if rate < 0.115 || rate > 0.135 { // expected 1/8 = 0.125
		t.Fatalf("collision rate %.4f, expected 0.125", rate)
	}
}

func TestPolyMatchesDefinition(t *testing.T) {
	r := make([]byte, 16)
	rand.Read(r)
	msg := make([]byte, 100)
	rand.Read(msg)
	// Naive: sum of m_i r^(L-i+1).
	rv := fieldElement(r)
	var coeffs []*big.Int
	for i := 0; i < len(msg); i += blockBytes {
		var blk [blockBytes]byte
		copy(blk[:], msg[i:min(i+blockBytes, len(msg))])
		coeffs = append(coeffs, new(big.Int).SetBytes(blk[:]))
	}
	coeffs = append(coeffs, big.NewInt(int64(len(msg))))
	want := new(big.Int)
	L := len(coeffs)
	for i, c := range coeffs {
		term := new(big.Int).Exp(rv, big.NewInt(int64(L-i)), P)
		term.Mul(term, c)
		want.Add(want, term)
	}
	want.Mod(want, P)
	if Poly(r, msg).Cmp(want) != 0 {
		t.Fatal("Poly differs from the definition")
	}
}

func TestTagVerify(t *testing.T) {
	r, s := make([]byte, 16), make([]byte, 16)
	rand.Read(r)
	rand.Read(s)
	msg := []byte("transcript")
	tag := Tag(r, s, msg)
	if !Verify(r, s, msg, tag) {
		t.Fatal("valid tag rejected")
	}
	for _, other := range [][]byte{[]byte("transcripu"), []byte("transcript\x00"), nil} {
		if Verify(r, s, other, tag) {
			t.Fatalf("tag accepted for %q", other)
		}
	}
	bad := append([]byte(nil), tag...)
	bad[15] ^= 1
	if Verify(r, s, msg, bad) || Verify(r, s, msg, tag[:15]) {
		t.Fatal("modified tag accepted")
	}
	if ForgeryBound(len(msg)) > 1e-37 {
		t.Fatal("forgery bound too large")
	}
}

func FuzzPolyDistinct(f *testing.F) {
	f.Add([]byte("a"), []byte("a\x00"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		if bytes.Equal(a, b) {
			return
		}
		r := make([]byte, 16)
		rand.Read(r)
		// A collision has probability ≤ L/P ≈ 0; any hit means a bug in
		// the encoding (e.g. padding ambiguity).
		if Poly(r, a).Cmp(Poly(r, b)) == 0 {
			t.Fatalf("collision for %q and %q", a, b)
		}
	})
}
