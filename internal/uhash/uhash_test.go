package uhash

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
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

// refPoly is the same polynomial hash computed with math/big, as a reference.
func refPoly(r []byte, msg []byte) *big.Int {
	P := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 127), big.NewInt(1))
	rv := new(big.Int).SetBytes(r)
	rv.SetBit(rv, 127, 0)
	if rv.Cmp(P) == 0 {
		rv.SetInt64(0)
	}
	h := new(big.Int)
	for i := 0; i < len(msg); i += blockBytes {
		var blk [blockBytes]byte
		copy(blk[:], msg[i:min(i+blockBytes, len(msg))])
		h.Add(h, new(big.Int).SetBytes(blk[:]))
		h.Mul(h, rv)
		h.Mod(h, P)
	}
	h.Add(h, big.NewInt(int64(len(msg))))
	h.Mul(h, rv)
	h.Mod(h, P)
	return h
}

func TestPolyMatchesBigIntReference(t *testing.T) {
	for i := 0; i < 500; i++ {
		r := make([]byte, 16)
		rand.Read(r)
		msg := make([]byte, i%97)
		rand.Read(msg)
		got := new(big.Int).SetBytes(poly(r, msg).bytes())
		if got.Cmp(refPoly(r, msg)) != 0 {
			t.Fatalf("poly differs from the big.Int reference for len %d", len(msg))
		}
	}
}

func TestFieldEdgeCases(t *testing.T) {
	P := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 127), big.NewInt(1))
	vals := []*big.Int{big.NewInt(0), big.NewInt(1), big.NewInt(2), new(big.Int).Sub(P, big.NewInt(1)),
		new(big.Int).Sub(P, big.NewInt(2)), new(big.Int).Rsh(P, 1), new(big.Int).Lsh(big.NewInt(1), 64),
		new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(1)), new(big.Int).Lsh(big.NewInt(1), 126)}
	toFE := func(v *big.Int) fe {
		b := v.FillBytes(make([]byte, 16))
		return fe{lo: binary.BigEndian.Uint64(b[8:]), hi: binary.BigEndian.Uint64(b[:8])}
	}
	toBig := func(x fe) *big.Int { return new(big.Int).SetBytes(x.bytes()) }
	for _, a := range vals {
		for _, b := range vals {
			sum := new(big.Int).Add(a, b)
			sum.Mod(sum, P)
			if toBig(toFE(a).add(toFE(b))).Cmp(sum) != 0 {
				t.Fatalf("add(%v, %v) wrong", a, b)
			}
			prod := new(big.Int).Mul(a, b)
			prod.Mod(prod, P)
			if toBig(toFE(a).mul(toFE(b))).Cmp(prod) != 0 {
				t.Fatalf("mul(%v, %v) wrong", a, b)
			}
		}
	}
	// 16 key bytes that map to P (all ones except the top bit) must become 0.
	k := bytes.Repeat([]byte{0xFF}, 16)
	if v := toBig(feFromKey(k)); v.Sign() != 0 {
		t.Fatalf("key = P maps to %v, want 0", v)
	}
	k[0] = 0x7F
	if v := toBig(feFromKey(k)); v.Sign() != 0 {
		t.Fatalf("key = P maps to %v, want 0", v)
	}
	k[15] = 0xFE
	if v := toBig(feFromKey(k)); v.Cmp(new(big.Int).Sub(P, big.NewInt(1))) != 0 {
		t.Fatalf("key = P-1 maps to %v", v)
	}
	// Random cross-check.
	for i := 0; i < 5000; i++ {
		a, _ := rand.Int(rand.Reader, P)
		b, _ := rand.Int(rand.Reader, P)
		want := new(big.Int).Mul(a, b)
		want.Mod(want, P)
		if toBig(toFE(a).mul(toFE(b))).Cmp(want) != 0 {
			t.Fatal("random mul mismatch")
		}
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
		if poly(r, a) == poly(r, b) {
			t.Fatalf("collision for %q and %q", a, b)
		}
	})
}
