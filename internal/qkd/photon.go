package qkd

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	mrand "math/rand/v2"
)

// Basis is the way a photon is prepared or measured.
//
//   - Rectilinear ("+"): polarization 0° means bit 0, 90° means bit 1.
//   - Diagonal ("x"):    polarization 45° means bit 0, 135° means bit 1.
type Basis uint8

const (
	Rectilinear Basis = 0
	Diagonal    Basis = 1
)

// The protocol (Tomamichel et al. 2012) uses one basis only for key bits and
// the other only for estimating the error rate.
const (
	KeyBasis  = Rectilinear
	TestBasis = Diagonal
)

func (b Basis) String() string {
	if b == Diagonal {
		return "x"
	}
	return "+"
}

// angle returns the basis angle in hundredths of a degree.
func (b Basis) angle() int {
	if b == Diagonal {
		return 4500
	}
	return 0
}

// Photon is a simulated single photon: a linear polarization angle in
// hundredths of a degree, in [0, 18000). The special value Vacuum means "no
// photon" (it was lost).
//
// The receiver never reads the angle directly: it must call Measure, which
// follows the rules of quantum measurement (Malus's law).
type Photon uint16

// Vacuum marks an empty time slot: the photon was lost.
const Vacuum Photon = 0xFFFF

const halfTurn = 18000 // 180° in hundredths of a degree

// Prepare returns the photon that encodes bit in the given basis.
func Prepare(bit uint8, basis Basis) Photon {
	return Photon(basis.angle() + int(bit&1)*9000)
}

func (p Photon) valid() bool { return p == Vacuum || p < halfTurn }

// MeasureAt measures photon p with a polarizer at the given angle (hundredths
// of a degree). Outcome 0 means "parallel to angle", outcome 1 means
// "perpendicular". The probability of outcome 0 is cos²(θ - angle).
// p must not be Vacuum.
func MeasureAt(p Photon, angle int) uint8 {
	d := ((int(p)-angle)%halfTurn + halfTurn) % halfTurn
	switch d {
	case 0:
		return 0
	case 9000:
		return 1
	}
	c := math.Cos(float64(d) * math.Pi / halfTurn)
	if randomFloat() < c*c {
		return 0
	}
	return 1
}

// Measure measures photon p in the given basis. If the basis matches the one
// used to prepare the photon, the result is the encoded bit. If not, it is a
// random bit (50% / 50%).
func Measure(p Photon, basis Basis) uint8 { return MeasureAt(p, basis.angle()) }

// ChannelOptions describes the optical fiber between Alice and Bob.
type ChannelOptions struct {
	// DistanceKm is the fiber length.
	DistanceKm float64
	// AttenuationDBPerKm is the fiber loss (typical telecom fiber: 0.2 dB/km).
	AttenuationDBPerKm float64
	// Noise is the chance (0..1) that the fiber flips a photon's
	// polarization by 90°, which turns its bit into the opposite value.
	Noise float64
}

// Validate checks that the options make sense.
func (o ChannelOptions) Validate() error {
	if o.Noise < 0 || o.Noise > 1 {
		return fmt.Errorf("noise must be between 0 and 1, got %v", o.Noise)
	}
	if o.DistanceKm < 0 || o.AttenuationDBPerKm < 0 {
		return fmt.Errorf("distance and attenuation must not be negative")
	}
	return nil
}

// Transmittance is the chance that a photon survives the fiber.
func (o ChannelOptions) Transmittance() float64 {
	return math.Pow(10, -o.AttenuationDBPerKm*o.DistanceKm/10)
}

// Transmit simulates the fiber and returns what arrives at the other end.
func (o ChannelOptions) Transmit(photons []Photon) []Photon {
	t := o.Transmittance()
	out := make([]Photon, len(photons))
	for i, p := range photons {
		if p != Vacuum && t < 1 && randomFloat() >= t {
			p = Vacuum
		}
		if p != Vacuum && o.Noise > 0 && randomFloat() < o.Noise {
			p = (p + 9000) % halfTurn
		}
		out[i] = p
	}
	return out
}

// DetectorOptions describes Bob's two single-photon detectors (one per
// outcome).
type DetectorOptions struct {
	// Efficiency is the chance that an arriving photon causes a click
	// (0 means the default, 1 = perfect).
	Efficiency float64
	// DarkCount is the chance per time slot that a detector clicks with no
	// photon.
	DarkCount float64
}

func (d DetectorOptions) withDefaults() DetectorOptions {
	if d.Efficiency == 0 {
		d.Efficiency = 1
	}
	return d
}

// Validate checks that the options make sense.
func (d DetectorOptions) Validate() error {
	if d.Efficiency < 0 || d.Efficiency > 1 {
		return fmt.Errorf("detector efficiency must be between 0 and 1, got %v", d.Efficiency)
	}
	if d.DarkCount < 0 || d.DarkCount > 1 {
		return fmt.Errorf("dark count probability must be between 0 and 1, got %v", d.DarkCount)
	}
	return nil
}

// Detect measures one time slot in the given basis. ok is false if neither
// detector clicked. If both click (a photon plus a dark count), Bob assigns a
// random bit; this "squashing" keeps the detection probability independent of
// the basis, which the security proof requires.
func (d DetectorOptions) Detect(p Photon, basis Basis) (bit uint8, ok bool) {
	var click [2]bool
	if p != Vacuum && (d.Efficiency >= 1 || randomFloat() < d.Efficiency) {
		click[Measure(p, basis)] = true
	}
	if d.DarkCount > 0 {
		for i := range click {
			if randomFloat() < d.DarkCount {
				click[i] = true
			}
		}
	}
	switch {
	case click[0] && click[1]:
		return randomBit(), true
	case click[0]:
		return 0, true
	case click[1]:
		return 1, true
	}
	return 0, false
}

// --- randomness helpers (secret randomness comes from crypto/rand) ---

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return b
}

func randomBit() uint8 { return randomBytes(1)[0] & 1 }

func randomBits(n int) []uint8 {
	b := randomBytes(n)
	for i := range b {
		b[i] &= 1
	}
	return b
}

// randomBases picks each basis independently: TestBasis with probability
// pTest, KeyBasis otherwise.
func randomBases(n int, pTest float64) []Basis {
	out := make([]Basis, n)
	for i := range out {
		if randomFloat() < pTest {
			out[i] = TestBasis
		} else {
			out[i] = KeyBasis
		}
	}
	return out
}

// randomFloat returns a uniform number in [0, 1).
func randomFloat() float64 {
	v := binary.BigEndian.Uint64(randomBytes(8)) >> 11
	return float64(v) / float64(uint64(1)<<53)
}

// seededPerm returns a permutation of 0..n-1 derived from a public 32-byte
// seed with ChaCha8 and a Fisher–Yates shuffle. Both peers compute the same
// permutation. It is implemented here (instead of rand.Perm) so the result
// does not depend on the Go version.
func seededPerm(n int, seed [32]byte) []int {
	rng := mrand.NewChaCha8(seed)
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	for i := n - 1; i > 0; i-- {
		bound := uint64(i + 1)
		limit := ^uint64(0) - (^uint64(0) % bound)
		v := rng.Uint64()
		for v >= limit {
			v = rng.Uint64()
		}
		j := int(v % bound)
		p[i], p[j] = p[j], p[i]
	}
	return p
}
