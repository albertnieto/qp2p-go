package qkd

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
)

// Basis is the way a photon is prepared or measured.
//
// In BB84 there are two bases:
//   - Rectilinear ("+"): polarization 0° means bit 0, 90° means bit 1.
//   - Diagonal ("x"):    polarization 45° means bit 0, 135° means bit 1.
type Basis uint8

const (
	Rectilinear Basis = 0
	Diagonal    Basis = 1
)

func (b Basis) String() string {
	if b == Diagonal {
		return "x"
	}
	return "+"
}

// Photon is a simulated single photon, described by its polarization angle
// in degrees (0, 45, 90 or 135).
//
// The receiver never reads the angle directly: it must call Measure, which
// follows the rules of quantum measurement.
type Photon uint16

// Prepare returns the photon that encodes bit in the given basis.
func Prepare(bit uint8, basis Basis) Photon {
	var p Photon
	if basis == Diagonal {
		p = 45
	}
	if bit&1 == 1 {
		p += 90
	}
	return p
}

func (p Photon) valid() bool {
	return p == 0 || p == 45 || p == 90 || p == 135
}

func (p Photon) basis() Basis {
	if p == 45 || p == 135 {
		return Diagonal
	}
	return Rectilinear
}

// Measure measures photon p in the given basis.
//
// If the basis matches the one used to prepare the photon, the result is the
// encoded bit. If not, the result is a random bit (50% / 50%), just like a
// real polarization measurement.
func Measure(p Photon, basis Basis) uint8 {
	if p.basis() != basis {
		return randomBit()
	}
	if p == 0 || p == 45 {
		return 0
	}
	return 1
}

// ChannelOptions describes what happens to photons while they travel over the
// simulated quantum channel.
type ChannelOptions struct {
	// Noise is the chance (0..1) that a photon's polarization is flipped by
	// the channel, which turns its bit into the opposite value.
	Noise float64
	// Eavesdropper adds a spy ("Eve") who performs an intercept-resend
	// attack: she measures every photon in a random basis and sends a new
	// photon with her result. This causes about 25% errors in the sifted key.
	Eavesdropper bool
}

// Validate checks that the options make sense.
func (o ChannelOptions) Validate() error {
	if o.Noise < 0 || o.Noise > 1 {
		return fmt.Errorf("noise must be between 0 and 1, got %v", o.Noise)
	}
	return nil
}

// Transmit simulates sending photons over the quantum channel and returns the
// photons that arrive at the other end.
func (o ChannelOptions) Transmit(photons []Photon) []Photon {
	out := make([]Photon, len(photons))
	copy(out, photons)
	for i := range out {
		if o.Eavesdropper {
			eveBasis := Basis(randomBit())
			out[i] = Prepare(Measure(out[i], eveBasis), eveBasis)
		}
		if o.Noise > 0 && randomFloat() < o.Noise {
			out[i] = (out[i] + 90) % 180
		}
	}
	return out
}

// --- randomness helpers (all based on crypto/rand) ---

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails on supported platforms.
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return b
}

func randomBit() uint8 {
	return randomBytes(1)[0] & 1
}

func randomBits(n int) []uint8 {
	b := randomBytes(n)
	for i := range b {
		b[i] &= 1
	}
	return b
}

func randomBases(n int) []Basis {
	bits := randomBits(n)
	out := make([]Basis, n)
	for i, b := range bits {
		out[i] = Basis(b)
	}
	return out
}

// randomFloat returns a uniform number in [0, 1).
func randomFloat() float64 {
	v := binary.BigEndian.Uint64(randomBytes(8)) >> 11
	return float64(v) / float64(uint64(1)<<53)
}

// randomIntn returns a uniform number in [0, n).
func randomIntn(n int) int {
	if n <= 0 {
		panic("randomIntn: n must be positive")
	}
	max := ^uint64(0) - (^uint64(0) % uint64(n))
	for {
		v := binary.BigEndian.Uint64(randomBytes(8))
		if v < max {
			return int(v % uint64(n))
		}
	}
}

// randomPerm returns a random permutation of 0..n-1.
func randomPerm(n int) []int {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	for i := n - 1; i > 0; i-- {
		j := randomIntn(i + 1)
		p[i], p[j] = p[j], p[i]
	}
	return p
}
