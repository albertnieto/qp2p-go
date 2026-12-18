// Package uhash implements the two families of universal hash functions the
// project relies on for information-theoretic security:
//
//   - Toeplitz hashing, a universal₂ family used for key verification and
//     privacy amplification (leftover hash lemma).
//   - Polynomial hashing over the prime field GF(2^127 - 1), an
//     ε-almost-Δ-universal family used for Wegman–Carter message
//     authentication.
//
// Neither family relies on any computational assumption.
package uhash

import (
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"math/bits"
)

// --- Toeplitz hashing -------------------------------------------------------

// ToeplitzSeedLen returns the number of seed bits needed to hash n input bits
// down to m output bits.
func ToeplitzSeedLen(n, m int) int { return n + m - 1 }

// Toeplitz computes y = T·x over GF(2), where T is the m×n Toeplitz matrix
// T[i][j] = seed[i-j+n-1]. The seed must hold exactly n+m-1 bits.
//
// When the seed is uniformly random the map is a universal₂ hash function:
// for any x ≠ x', Pr[T·x = T·x'] = 2^-m.
//
// All slices hold one bit per element (0 or 1).
func Toeplitz(seed, x []uint8, m int) ([]uint8, error) {
	n := len(x)
	if n == 0 || m <= 0 {
		return nil, fmt.Errorf("uhash: invalid Toeplitz size n=%d m=%d", n, m)
	}
	if len(seed) != ToeplitzSeedLen(n, m) {
		return nil, fmt.Errorf("uhash: Toeplitz seed has %d bits, need %d", len(seed), ToeplitzSeedLen(n, m))
	}
	// y_i = XOR_j seed[i + (n-1-j)] x_j = XOR_t seed[i+t] · xr_t
	// where xr is x reversed. Row i is the window seed[i : i+n], so each
	// output bit is the parity of (window AND xr), computed 64 bits at a time.
	xr := make([]uint64, (n+63)/64)
	for t := 0; t < n; t++ {
		if x[n-1-t]&1 == 1 {
			xr[t/64] |= 1 << (t % 64)
		}
	}
	sw := make([]uint64, (len(seed)+63)/64+1)
	for i, b := range seed {
		if b&1 == 1 {
			sw[i/64] |= 1 << (i % 64)
		}
	}
	out := make([]uint8, m)
	for i := 0; i < m; i++ {
		var acc uint64
		for w, xw := range xr {
			acc ^= window64(sw, i+64*w) & xw
		}
		out[i] = uint8(bits.OnesCount64(acc) & 1)
	}
	return out, nil
}

// window64 returns bits pos..pos+63 of the packed vector (bit 0 = seed[pos]).
func window64(sw []uint64, pos int) uint64 {
	wi, off := pos/64, uint(pos%64)
	v := sw[wi] >> off
	if off != 0 && wi+1 < len(sw) {
		v |= sw[wi+1] << (64 - off)
	}
	return v
}

// --- Polynomial (Wegman–Carter) authentication ------------------------------

// TagSize is the size in bytes of an authentication tag and of each of the
// two key parts (r and s).
const TagSize = 16

// KeySize is the number of key bytes one Wegman–Carter tag consumes when both
// r and s are fresh.
const KeySize = 2 * TagSize

const blockBytes = 15 // 120-bit message blocks, all smaller than P

// fe is an element of GF(P), P = 2^127 - 1, as the 128-bit number hi·2^64 + lo
// with 0 <= value < P. All operations below take the same time and follow the
// same memory accesses whatever the values are: they use only fixed-length
// word arithmetic (math/bits intrinsics), masks and no branches or divisions on
// the data. This matters because r and s are secret.
type fe struct{ lo, hi uint64 }

const mask63 = 1<<63 - 1

// csub returns x - P if x >= P, else x, without branching. x < 2^128.
func csub(lo, hi uint64) fe {
	tlo, b := bits.Sub64(lo, ^uint64(0), 0)
	thi, b2 := bits.Sub64(hi, mask63, b)
	keep := -b2 // all ones if x < P (borrow), else zero
	return fe{(lo & keep) | (tlo &^ keep), (hi & keep) | (thi &^ keep)}
}

// reduce maps any 128-bit number to its canonical value modulo P.
func reduce(lo, hi uint64) fe {
	top := hi >> 63 // bit 127 of the number is bit 63 of hi
	hi &= mask63
	lo, c := bits.Add64(lo, top, 0)
	hi += c
	return csub(lo, hi)
}

func (x fe) add(y fe) fe {
	lo, c := bits.Add64(x.lo, y.lo, 0)
	hi, _ := bits.Add64(x.hi, y.hi, c)
	return reduce(lo, hi)
}

func (x fe) mul(y fe) fe {
	h0, l0 := bits.Mul64(x.lo, y.lo)
	h1, l1 := bits.Mul64(x.lo, y.hi)
	h2, l2 := bits.Mul64(x.hi, y.lo)
	h3, l3 := bits.Mul64(x.hi, y.hi)
	w0 := l0
	t, c1 := bits.Add64(h0, l1, 0)
	w1, c2 := bits.Add64(t, l2, 0)
	u, c3 := bits.Add64(h1, h2, 0)
	u, c4 := bits.Add64(u, l3, 0)
	w2, c5 := bits.Add64(u, c1+c2, 0)
	w3 := h3 + c3 + c4 + c5
	// product = w3·2^192 + w2·2^128 + w1·2^64 + w0 < 2^254.
	// Split at bit 127: product = low + high·2^127 and 2^127 ≡ 1 (mod P).
	lowLo, lowHi := w0, w1&mask63
	highLo := w1>>63 | w2<<1
	highHi := w2>>63 | w3<<1
	lo, c := bits.Add64(lowLo, highLo, 0)
	hi, _ := bits.Add64(lowHi, highHi, c)
	return reduce(lo, hi)
}

// feFromKey maps 16 uniformly random bytes to an element of GF(P): the top bit
// is dropped and the single value P is mapped to 0, so the result is uniform up
// to a statistical distance of 2^-127.
func feFromKey(b []byte) fe {
	if len(b) != TagSize {
		panic("uhash: field element needs 16 bytes")
	}
	hi := binary.BigEndian.Uint64(b[:8]) & mask63
	lo := binary.BigEndian.Uint64(b[8:])
	return csub(lo, hi)
}

func feFromUint64(v uint64) fe { return fe{lo: v} }

func (x fe) bytes() []byte {
	out := make([]byte, TagSize)
	binary.BigEndian.PutUint64(out[:8], x.hi)
	binary.BigEndian.PutUint64(out[8:], x.lo)
	return out
}

// poly evaluates the polynomial hash of msg at point r:
//
//	h_r(msg) = m_1·r^L + m_2·r^(L-1) + ... + m_L·r  (mod P)
//
// where m_1..m_{L-1} are 15-byte blocks of msg (the last one zero-padded) and
// m_L is the length of msg in bytes. For two different messages of at most
// L-1 blocks, h_r(a) - h_r(b) is a non-zero polynomial of degree ≤ L with no
// constant term, so for any δ, Pr_r[h_r(a) - h_r(b) = δ] ≤ L/P.
func poly(r []byte, msg []byte) fe {
	rv := feFromKey(r)
	var h fe
	for i := 0; i < len(msg); i += blockBytes {
		end := min(i+blockBytes, len(msg))
		var block [TagSize]byte // one leading zero byte, then 15 bytes
		copy(block[1:], msg[i:end])
		m := fe{binary.BigEndian.Uint64(block[8:]), binary.BigEndian.Uint64(block[:8])}
		h = h.add(m).mul(rv)
	}
	return h.add(feFromUint64(uint64(len(msg)))).mul(rv)
}

// ForgeryBound returns the probability bound L/P for a message of msgLen bytes.
func ForgeryBound(msgLen int) float64 {
	blocks := (msgLen+blockBytes-1)/blockBytes + 1
	return float64(blocks) / 1.7014118346046923e38 // 2^127 - 1
}

// Tag computes the Wegman–Carter tag (h_r(msg) + s) mod P as 16 bytes.
// r may be reused across messages; s must be fresh, uniformly random key
// material for every tag and must never be reused.
func Tag(r, s, msg []byte) []byte {
	return poly(r, msg).add(feFromKey(s)).bytes()
}

// Verify reports whether tag is the correct tag for msg, in constant time.
func Verify(r, s, msg, tag []byte) bool {
	if len(tag) != TagSize {
		return false
	}
	return subtle.ConstantTimeCompare(Tag(r, s, msg), tag) == 1
}
