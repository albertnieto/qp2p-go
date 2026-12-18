package qkd

import (
	"crypto/rand"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"sync"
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

// The protocol uses one basis only for key bits and the other only for
// estimating the error rate (asymmetric BB84).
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

const halfTurn = 18000 // 180° in hundredths of a degree

// Pulse is a simulated light pulse: N photons that all have the same linear
// polarization angle (hundredths of a degree, in [0, 18000)). N = 0 is an empty
// pulse (vacuum). An ideal single-photon source always sends N = 1; a weak
// laser sends a random N (see Source).
//
// The receiver never reads the angle directly: it must go through Measure or
// DetectorOptions.Detect, which follow the rules of quantum measurement
// (Malus's law).
type Pulse struct {
	N     uint16
	Angle uint16
}

// Prepare returns the single-photon pulse that encodes bit in the given basis.
func Prepare(bit uint8, basis Basis) Pulse {
	return Pulse{N: 1, Angle: uint16(basis.angle() + int(bit&1)*9000)}
}

func (p Pulse) valid() bool { return p.Angle < halfTurn }

// measureAngle measures one photon polarized at theta with a polarizer at the
// given angle (both in hundredths of a degree). Outcome 0 means "parallel",
// outcome 1 means "perpendicular". The probability of outcome 0 is
// cos²(theta − angle).
func measureAngle(theta, angle int) uint8 {
	d := ((theta-angle)%halfTurn + halfTurn) % halfTurn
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

// MeasureAt measures one photon of pulse p with a polarizer at the given angle.
// For an empty pulse the result is a random bit.
func MeasureAt(p Pulse, angle int) uint8 {
	if p.N == 0 {
		return randomBit()
	}
	return measureAngle(int(p.Angle), angle)
}

// Measure measures one photon of pulse p in the given basis. If the basis
// matches the one used to prepare the photon, the result is the encoded bit.
// If not, it is a random bit (50% / 50%).
func Measure(p Pulse, basis Basis) uint8 { return MeasureAt(p, basis.angle()) }

// --- light source ---

// Source says what kind of light source Alice has.
type Source string

const (
	// SourceSingle is an ideal single-photon source: every pulse has exactly
	// one photon.
	SourceSingle Source = "single"
	// SourceDecoy is a phase-randomized weak laser with three randomly chosen
	// mean photon numbers (signal and two decoy intensities). Pulses have a
	// Poisson number of photons, so some have more than one, which a spy can
	// exploit (photon-number-splitting attack). The decoy states let Alice and
	// Bob detect that.
	SourceDecoy Source = "decoy"
)

// DecoyParams are the three intensities μ1 > μ2 + μ3, μ2 > μ3 ≥ 0 and the
// probabilities P[0], P[1] of choosing μ1 and μ2. The third probability is
// 1 − P[0] − P[1].
type DecoyParams struct {
	Mu [3]float64
	P  [3]float64
}

// DefaultDecoyParams returns intensities that work well for fibers up to about
// 50 km with the default block sizes.
func DefaultDecoyParams() DecoyParams {
	return DecoyParams{Mu: [3]float64{0.5, 0.1, 0}, P: [3]float64{0.5, 0.25, 0.25}}
}

func (d DecoyParams) probs() [3]float64 {
	return [3]float64{d.P[0], d.P[1], 1 - d.P[0] - d.P[1]}
}

// Validate checks the conditions required by the finite-key analysis.
func (d DecoyParams) Validate() error {
	for _, m := range d.Mu {
		if math.IsNaN(m) || math.IsInf(m, 0) || m < 0 || m > 10 {
			return fmt.Errorf("intensities must be between 0 and 10 photons, got %v", d.Mu)
		}
	}
	m1, m2, m3 := d.Mu[0], d.Mu[1], d.Mu[2]
	if !(m1 > m2+m3 && m2 > m3 && m3 >= 0) {
		return fmt.Errorf("intensities must satisfy μ1 > μ2 + μ3 and μ2 > μ3 ≥ 0, got %v", d.Mu)
	}
	for _, p := range d.probs() {
		if math.IsNaN(p) || p <= 0 || p >= 1 {
			return fmt.Errorf("intensity probabilities must be in (0, 1) and sum to 1, got %v", d.probs())
		}
	}
	return nil
}

func (d DecoyParams) sampleIntensity() int {
	u := randomFloat()
	p := d.probs()
	switch {
	case u < p[0]:
		return 0
	case u < p[0]+p[1]:
		return 1
	}
	return 2
}

// poisson returns a Poisson(mu) random number by inverse transform sampling.
// The only approximation is the 53-bit resolution of the uniform number.
func poisson(mu float64) uint16 {
	if mu == 0 {
		return 0
	}
	u := randomFloat()
	p := math.Exp(-mu)
	cdf := p
	n := 0
	for u >= cdf && n < 1000 {
		n++
		p *= mu / float64(n)
		cdf += p
	}
	return uint16(n)
}

// --- fiber and detectors ---

// ChannelOptions describes the optical fiber between Alice and Bob.
type ChannelOptions struct {
	// DistanceKm is the fiber length.
	DistanceKm float64
	// AttenuationDBPerKm is the fiber loss (typical telecom fiber: 0.2 dB/km).
	AttenuationDBPerKm float64
	// Noise is the chance (0..1) that the fiber rotates a pulse's polarization
	// by 90°, which turns its bit into the opposite value.
	Noise float64
}

// Validate checks that the options make sense.
func (o ChannelOptions) Validate() error {
	if math.IsNaN(o.Noise) || o.Noise < 0 || o.Noise > 1 {
		return fmt.Errorf("noise must be between 0 and 1, got %v", o.Noise)
	}
	if math.IsNaN(o.DistanceKm) || math.IsNaN(o.AttenuationDBPerKm) || o.DistanceKm < 0 || o.AttenuationDBPerKm < 0 {
		return fmt.Errorf("distance and attenuation must not be negative")
	}
	return nil
}

// Transmittance is the chance that a photon survives the fiber.
func (o ChannelOptions) Transmittance() float64 {
	return math.Pow(10, -o.AttenuationDBPerKm*o.DistanceKm/10)
}

// Transmit simulates the fiber: each photon is lost independently with the
// fiber's loss probability, and a pulse that still has photons may have its
// polarization rotated by 90°.
func (o ChannelOptions) Transmit(pulses []Pulse) []Pulse {
	t := o.Transmittance()
	out := make([]Pulse, len(pulses))
	for i, p := range pulses {
		if t < 1 {
			kept := uint16(0)
			for j := uint16(0); j < p.N; j++ {
				if randomFloat() < t {
					kept++
				}
			}
			p.N = kept
		}
		if p.N > 0 && o.Noise > 0 && randomFloat() < o.Noise {
			p.Angle = (p.Angle + 9000) % halfTurn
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
	// BasisMismatch lowers the efficiency by this fraction when Bob measures in
	// the test basis. A real detector has none, and the security proofs require
	// it: the probability of a detection must not depend on Bob's basis. This
	// option models a faulty device, which the protocol's detector check
	// should notice.
	BasisMismatch float64
}

func (d DetectorOptions) withDefaults() DetectorOptions {
	if d.Efficiency == 0 {
		d.Efficiency = 1
	}
	return d
}

// Validate checks that the options make sense.
func (d DetectorOptions) Validate() error {
	if math.IsNaN(d.Efficiency) || d.Efficiency < 0 || d.Efficiency > 1 {
		return fmt.Errorf("detector efficiency must be between 0 and 1, got %v", d.Efficiency)
	}
	if math.IsNaN(d.DarkCount) || d.DarkCount < 0 || d.DarkCount > 1 {
		return fmt.Errorf("dark count probability must be between 0 and 1, got %v", d.DarkCount)
	}
	if math.IsNaN(d.BasisMismatch) || d.BasisMismatch < 0 || d.BasisMismatch > 1 {
		return fmt.Errorf("basis mismatch must be between 0 and 1, got %v", d.BasisMismatch)
	}
	return nil
}

// Detect measures one time slot in the given basis. ok is false if neither
// detector clicked. Every photon is detected independently with the detector
// efficiency; each detected photon is measured. If both detectors click (two
// photons with different outcomes, or a photon plus a dark count), Bob assigns
// a random bit ("squashing"), which keeps the detection probability
// independent of the basis, as the security proof requires.
func (d DetectorOptions) Detect(p Pulse, basis Basis) (bit uint8, ok bool) {
	eff := d.Efficiency
	if basis == Diagonal {
		eff *= 1 - d.BasisMismatch
	}
	var click [2]bool
	for j := uint16(0); j < p.N && !(click[0] && click[1]); j++ {
		if eff >= 1 || randomFloat() < eff {
			click[measureAngle(int(p.Angle), basis.angle())] = true
		}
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

// --- randomness ---
//
// Secret bit strings (key bits, seeds) are drawn from crypto/rand in bulk. The
// many small random choices of the physical simulation (photon number, loss,
// detection) use a ChaCha8 stream generator seeded once from crypto/rand: it is a
// cryptographically strong stream cipher and much faster than one system call
// per number.

var (
	streamMu sync.Mutex
	stream   = newStream()
)

func newStream() *mrand.ChaCha8 {
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return mrand.NewChaCha8(seed)
}

func streamUint64() uint64 {
	streamMu.Lock()
	defer streamMu.Unlock()
	return stream.Uint64()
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
	return float64(streamUint64()>>11) / float64(uint64(1)<<53)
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
