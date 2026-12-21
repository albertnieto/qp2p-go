package qkd

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/albertnieto/qp2p-go/internal/bitutil"
	"github.com/albertnieto/qp2p-go/internal/otp"
	"github.com/albertnieto/qp2p-go/internal/uhash"
	"github.com/albertnieto/qp2p-go/pkg/logger"
	"github.com/albertnieto/qp2p-go/pkg/psk"
)

// Default settings.
const (
	DefaultPhotons       = 1 << 17
	DefaultDecoyPhotons  = 1 << 22
	DefaultTestBasisProb = 0.3
	DefaultDecoyTestProb = 0.3
	// DefaultKeyBlock and DefaultTestBlock are the decoy-state sample sizes
	// n_X and n_Z (see Config.KeyBlock).
	DefaultKeyBlock  = 200000
	DefaultTestBlock = 40000
	// DefaultMaxPhaseErr is the highest accepted phase error rate bound for the
	// decoy-state source (the paper's φ_tol).
	DefaultMaxPhaseErr = 0.11
	DefaultTimeout     = 2 * time.Minute
	DefaultMaxPhotons  = 1 << 25
	// MaxChatMessage is the largest chat message accepted.
	MaxChatMessage = 1 << 20
)

// authKeyBytes is the pre-shared key used per session: the hash point r and
// one fresh mask s for each of the two transcript tags.
const authKeyBytes = 3 * uhash.TagSize

// Cipher selects how application messages are encrypted after the key
// exchange.
type Cipher string

const (
	// CipherAES uses AES-256-GCM with the first 32 bytes of the key
	// (computationally secure, needs very little key).
	CipherAES Cipher = "aes"
	// CipherOTP uses a one-time pad with Wegman–Carter authentication
	// (information-theoretically secure, uses one key byte per message byte
	// plus 16 bytes per message).
	CipherOTP Cipher = "otp"
)

// Config holds the settings for one side of a key exchange.
type Config struct {
	// Source is the light source: SourceSingle (default, an ideal single-photon
	// source) or SourceDecoy (weak laser with decoy states). Both peers must
	// use the same value.
	Source Source
	// Decoy holds the intensities of the decoy-state source (Alice's values are
	// sent to Bob, who checks them). Zero means DefaultDecoyParams.
	Decoy DecoyParams
	// Bound selects how the decoy-state key length is computed (DecoyBound).
	// Both peers must use the same value.
	Bound DecoyBound
	// KeyBlock (n_X) and TestBlock (n_Z) are the number of sifted key-basis and
	// test-basis detections that go into the analysis. Alice picks a random
	// subset of exactly these sizes after sifting, so the sizes cannot depend
	// on the data. Zero means "use all" for the single-photon source and
	// DefaultKeyBlock / DefaultTestBlock for the decoy source. Alice's values
	// are sent to Bob.
	KeyBlock, TestBlock int
	// Photons is how many pulses Alice sends (Alice only).
	Photons int
	// TestBasisProb is the chance of choosing the test basis for each photon.
	TestBasisProb float64
	// Security holds Q_tol, ε_sec and ε_cor. Alice proposes them; Bob
	// rejects proposals weaker than his own values.
	Security SecurityParams
	// Channel describes the fiber (Alice only, since she sends).
	Channel ChannelOptions
	// Detector describes Bob's detectors (Bob only).
	Detector DetectorOptions
	// PSK is the pre-shared key pool used to authenticate the classical
	// channel. Required unless NoAuth is set.
	PSK *psk.Pool
	// NoAuth turns authentication off. This is insecure: a
	// man-in-the-middle on the classical channel can read everything.
	NoAuth bool
	// Cipher selects the application encryption (default CipherAES).
	Cipher Cipher
	// Timeout limits how long to wait for each message (default 2 minutes).
	Timeout time.Duration
	// Fixed switches to fixed-length mode (see Fixed). Both peers must give
	// the same values, sample sizes and bound. Nil: the key length follows
	// from the observed statistics.
	Fixed *Fixed
	// MaxPhotons is the most photons Bob accepts in one session.
	MaxPhotons int
}

func (c Config) withDefaults() Config {
	if c.Source == "" {
		c.Source = SourceSingle
	}
	decoy := c.Source == SourceDecoy
	if c.Photons == 0 {
		c.Photons = DefaultPhotons
		if decoy {
			c.Photons = DefaultDecoyPhotons
		}
	}
	if c.TestBasisProb == 0 {
		c.TestBasisProb = DefaultTestBasisProb
		if decoy {
			c.TestBasisProb = DefaultDecoyTestProb
		}
	}
	if decoy && c.KeyBlock == 0 {
		c.KeyBlock = DefaultKeyBlock
	}
	if decoy && c.TestBlock == 0 {
		c.TestBlock = DefaultTestBlock
	}
	if c.Bound == "" {
		c.Bound = BoundConservative
	}
	if decoy && c.Decoy == (DecoyParams{}) {
		c.Decoy = DefaultDecoyParams()
	}
	if decoy && c.Security.MaxQBER == 0 {
		c.Security.MaxQBER = DefaultMaxPhaseErr
	}
	if c.Cipher == "" {
		c.Cipher = CipherAES
	}
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxPhotons == 0 {
		c.MaxPhotons = DefaultMaxPhotons
	}
	c.Security = c.Security.withDefaults()
	c.Detector = c.Detector.withDefaults()
	return c
}

func (c Config) validate() error {
	switch c.Source {
	case SourceSingle:
	case SourceDecoy:
		if err := c.Decoy.Validate(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown source %q (use single or decoy)", c.Source)
	}
	if err := c.Bound.Validate(); err != nil {
		return err
	}
	if c.KeyBlock < 0 || c.TestBlock < 0 || c.KeyBlock > c.MaxPhotons || c.TestBlock > c.MaxPhotons {
		return fmt.Errorf("sample sizes must be between 0 and %d, got %d and %d", c.MaxPhotons, c.KeyBlock, c.TestBlock)
	}
	if c.Fixed != nil {
		if err := c.Fixed.check(c.Source, c.Bound, c.KeyBlock, c.TestBlock); err != nil {
			return err
		}
		if l := c.Fixed.Length(c.Source, c.KeyBlock, c.TestBlock, c.Security); l < c.minKeyBits() {
			return fmt.Errorf("%w: these fixed-length settings give %d secret bits, need %d", ErrNotEnoughKey, l, c.minKeyBits())
		}
	}
	if c.Photons < 1 || c.Photons > c.MaxPhotons {
		return fmt.Errorf("photons must be between 1 and %d, got %d", c.MaxPhotons, c.Photons)
	}
	if !(c.TestBasisProb > 0 && c.TestBasisProb < 1) {
		return fmt.Errorf("test basis probability must be between 0 and 1, got %v", c.TestBasisProb)
	}
	if c.Cipher != CipherAES && c.Cipher != CipherOTP {
		return fmt.Errorf("unknown cipher %q (use aes or otp)", c.Cipher)
	}
	if c.PSK == nil && !c.NoAuth {
		return errors.New("authentication needs a pre-shared key pool (or explicitly turn authentication off for an insecure test)")
	}
	if err := c.Security.validate(); err != nil {
		return err
	}
	if err := c.Channel.Validate(); err != nil {
		return err
	}
	return c.Detector.Validate()
}

func (c Config) minKeyBits() int {
	n := 32
	if c.Cipher == CipherOTP {
		n = otp.MinMaterial
	}
	if !c.NoAuth {
		n += authKeyBytes
	}
	return 8 * n
}

// Stats describes what happened during the key exchange.
type Stats struct {
	Source        Source  // light source
	Photons       int     // pulses sent
	Detected      int     // slots where Bob's detectors clicked
	RawKeyBits    int     // n: detected, both used the key basis
	TestBits      int     // k: detected, both used the test basis
	TestErrors    int     // differences among the test bits
	QBER          float64 // λ = TestErrors / TestBits
	Margin        float64 // μ, the statistical margin
	Corrected     int     // bits fixed by Cascade (Bob only)
	LeakEC        int     // parity bits revealed by Cascade
	LeakBudget    int     // the limit fixed before error correction; the key length uses this
	VerifyBits    int     // length of the key check hash
	SecretBits    int     // ℓ, length of the key after privacy amplification
	PSKUsed       int     // pre-shared key bytes used (and later replaced)
	KeyBytes      int     // key bytes left for the application
	Authenticated bool    // the classical channel was authenticated

	// Decoy-state source only: proven bounds from the decoy analysis.
	SingleBound   float64 // lower bound on single-photon events among the key bits
	VacuumBound   float64 // lower bound on vacuum events among the key bits
	PhaseErrBound float64 // upper bound on the phase error rate of the single-photon events
}

// Role says which side of the protocol a session played.
type Role byte

const (
	RoleAlice Role = 'A' // sends photons
	RoleBob   Role = 'B' // measures photons
)

func (r Role) String() string {
	if r == RoleAlice {
		return "Alice"
	}
	return "Bob"
}

func (r Role) peer() Role {
	if r == RoleAlice {
		return RoleBob
	}
	return RoleAlice
}

// Session is an established QKD session: a shared secret key plus an
// encrypted message channel over the classical connection.
type Session struct {
	Role   Role
	Stats  Stats
	Cipher Cipher

	key       []byte
	quantum   io.Closer
	classical io.Closer
	w         *wire

	aead    cipher.AEAD
	otp     *otp.Channel
	sendMu  sync.Mutex
	sendSeq uint64
	recvMu  sync.Mutex
	recvSeq uint64
}

// Key returns a copy of the shared key material available to the
// application (after the bytes used to refill the pre-shared key pool).
func (s *Session) Key() []byte { return append([]byte(nil), s.key...) }

// Initiate runs the Alice side of the protocol over the given quantum and
// classical connections.
func Initiate(quantum, classical io.ReadWriteCloser, cfg Config) (*Session, error) {
	return start(RoleAlice, quantum, classical, cfg)
}

// Accept runs the Bob side of the protocol over the given quantum and
// classical connections.
func Accept(quantum, classical io.ReadWriteCloser, cfg Config) (*Session, error) {
	return start(RoleBob, quantum, classical, cfg)
}

func start(role Role, quantum, classical io.ReadWriteCloser, cfg Config) (*Session, error) {
	cfg = cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	s := &Session{Role: role, Cipher: cfg.Cipher, quantum: quantum, classical: classical,
		w: newWire(classical, role, cfg.Timeout)}
	qw := newWire(quantum, role, cfg.Timeout)
	qw.limit = quantumLimit(cfg.MaxPhotons)
	var err error
	if role == RoleAlice {
		err = s.runAlice(qw, cfg)
	} else {
		err = s.runBob(qw, cfg)
	}
	if err != nil {
		s.w.abort(err)
		return nil, err
	}
	// Chat messages may wait for the user: no read timeout from now on.
	s.w.timeout = 0
	return s, nil
}

type authKey struct{ r, sAlice, sBob []byte }

func takeAuthKey(cfg Config, peerID string, pos uint64) (authKey, error) {
	if cfg.NoAuth {
		return authKey{}, nil
	}
	if peerID != cfg.PSK.ID() {
		return authKey{}, fmt.Errorf("%w: the peers have different pre-shared key pools", ErrIncompatible)
	}
	b, err := cfg.PSK.Take(pos, authKeyBytes)
	if err != nil {
		return authKey{}, err
	}
	return authKey{b[:16], b[16:32], b[32:48]}, nil
}

func helloFor(cfg Config) message {
	m := message{Type: msgHello, Version: ProtocolVersion, Auth: !cfg.NoAuth, Cipher: string(cfg.Cipher),
		Source: string(cfg.Source), Bound: string(cfg.Bound), KeyBlock: cfg.KeyBlock, TestBlock: cfg.TestBlock,
		MaxQBER: cfg.Security.MaxQBER, EpsSec: cfg.Security.EpsSec, EpsCor: cfg.Security.EpsCor}
	if cfg.Fixed != nil {
		m.Fixed = cfg.Fixed.String()
	}
	if cfg.Source == SourceDecoy {
		p := cfg.Decoy.probs()
		m.Mu = append([]float64(nil), cfg.Decoy.Mu[:]...)
		m.PInt = append([]float64(nil), p[:]...)
	}
	if !cfg.NoAuth {
		m.PSKID = cfg.PSK.ID()
		m.PSKPos = cfg.PSK.Position()
	}
	return m
}

func checkHello(m message, cfg Config) error {
	if m.Version != ProtocolVersion {
		return fmt.Errorf("%w: protocol version %d, we use %d", ErrIncompatible, m.Version, ProtocolVersion)
	}
	ours := ""
	if cfg.Fixed != nil {
		ours = cfg.Fixed.String()
	}
	if m.Fixed != ours {
		return fmt.Errorf("%w: fixed-length settings %q, we use %q", ErrIncompatible, m.Fixed, ours)
	}
	if cfg.Fixed != nil && (m.KeyBlock != cfg.KeyBlock || m.TestBlock != cfg.TestBlock) {
		return fmt.Errorf("%w: fixed-length mode needs the same sample sizes on both sides", ErrIncompatible)
	}
	if m.Auth != !cfg.NoAuth {
		return fmt.Errorf("%w: one peer has authentication turned off", ErrIncompatible)
	}
	if m.Cipher != string(cfg.Cipher) {
		return fmt.Errorf("%w: cipher %q, we use %q", ErrIncompatible, m.Cipher, cfg.Cipher)
	}
	if m.Source != string(cfg.Source) {
		return fmt.Errorf("%w: light source %q, we use %q", ErrIncompatible, m.Source, cfg.Source)
	}
	if cfg.Source == SourceDecoy && m.Bound != string(cfg.Bound) {
		return fmt.Errorf("%w: key length bound %q, we use %q", ErrIncompatible, m.Bound, cfg.Bound)
	}
	return nil
}

// decoyFromHello returns the decoy-state parameters Alice announced, after
// checking the conditions the security bound needs.
func decoyFromHello(m message) (DecoyParams, error) {
	if len(m.Mu) != 3 || len(m.PInt) != 3 {
		return DecoyParams{}, fmt.Errorf("%w: decoy parameters missing", ErrIncompatible)
	}
	d := DecoyParams{Mu: [3]float64{m.Mu[0], m.Mu[1], m.Mu[2]}, P: [3]float64{m.PInt[0], m.PInt[1], 0}}
	if err := d.Validate(); err != nil {
		return DecoyParams{}, fmt.Errorf("%w: %v", ErrIncompatible, err)
	}
	return d, nil
}

// maxPhotonsPerPulse is the most photons Bob accepts in one pulse (an honest
// weak laser with at most 10 photons on average never gets near it).
const maxPhotonsPerPulse = 255

func encodePulses(ps []Pulse) []byte {
	out := make([]byte, 4*len(ps))
	for i, p := range ps {
		binary.BigEndian.PutUint16(out[4*i:], p.N)
		binary.BigEndian.PutUint16(out[4*i+2:], p.Angle)
	}
	return out
}

func decodePulses(b []byte, n int) ([]Pulse, error) {
	if len(b) != 4*n {
		return nil, protocolErrorf("pulse data has %d bytes, expected %d", len(b), 4*n)
	}
	out := make([]Pulse, n)
	for i := range out {
		out[i] = Pulse{N: binary.BigEndian.Uint16(b[4*i:]), Angle: binary.BigEndian.Uint16(b[4*i+2:])}
		if !out[i].valid() || out[i].N > maxPhotonsPerPulse {
			return nil, protocolErrorf("invalid pulse (photons %d, angle %d)", out[i].N, out[i].Angle)
		}
	}
	return out, nil
}

// randomUint returns a uniform number in [0, bound) by rejection sampling.
func randomUint(bound uint64) uint64 {
	limit := ^uint64(0) - (^uint64(0) % bound)
	for {
		if v := randWord(); v < limit {
			return v % bound
		}
	}
}

// chooseSample returns a bit mask over total positions with exactly size ones,
// chosen uniformly at random (exact Fisher–Yates with crypto/rand).
func chooseSample(total, size int) []uint8 {
	perm := make([]int, total)
	for i := range perm {
		perm[i] = i
	}
	mask := make([]uint8, total)
	for i := 0; i < size; i++ {
		j := i + int(randomUint(uint64(total-i)))
		perm[i], perm[j] = perm[j], perm[i]
		mask[perm[i]] = 1
	}
	return mask
}

// applyMask keeps the entries of idx whose mask bit is 1.
func applyMask(idx []int, mask []uint8) []int {
	out := make([]int, 0, len(idx))
	for i, j := range idx {
		if mask[i] == 1 {
			out = append(out, j)
		}
	}
	return out
}

func unpack(b []byte, n int, what string) ([]uint8, error) {
	bits, err := bitutil.Unpack(b, n)
	if err != nil {
		return nil, protocolErrorf("%s: %v", what, err)
	}
	return bits, nil
}

func basesFromBits(bits []uint8) []Basis {
	out := make([]Basis, len(bits))
	for i, b := range bits {
		out[i] = Basis(b)
	}
	return out
}

func basesToBits(bases []Basis) []uint8 {
	out := make([]uint8, len(bases))
	for i, b := range bases {
		out[i] = uint8(b)
	}
	return out
}

// sift returns the positions where Bob detected a photon and both used the
// key basis, and where both used the test basis.
func sift(alice, bob []Basis, detected []uint8) (keyIdx, testIdx []int) {
	for i := range alice {
		if detected[i] == 0 || alice[i] != bob[i] {
			continue
		}
		if alice[i] == KeyBasis {
			keyIdx = append(keyIdx, i)
		} else {
			testIdx = append(testIdx, i)
		}
	}
	return keyIdx, testIdx
}

func pick(bits []uint8, idx []int) []uint8 {
	out := make([]uint8, len(idx))
	for i, j := range idx {
		out[i] = bits[j]
	}
	return out
}

func (s *Session) recordSifting(n, detected int, keyIdx, testIdx []int) {
	s.Stats.Photons = n
	s.Stats.Detected = detected
	s.Stats.RawKeyBits = len(keyIdx)
	s.Stats.TestBits = len(testIdx)
}

func (s *Session) recordTest(a, b []uint8, sec SecurityParams) {
	errs := 0
	for i := range a {
		if a[i] != b[i] {
			errs++
		}
	}
	s.Stats.TestErrors = errs
	if len(a) > 0 {
		s.Stats.QBER = float64(errs) / float64(len(a))
		if s.Stats.Source != SourceDecoy {
			s.Stats.Margin = statisticalMargin(s.Stats.RawKeyBits, len(a), sec.EpsSec)
		}
	}
}

// detectorSymmetric checks the assumption that Bob's detection probability does
// not depend on his basis (both security proofs need it). It compares the share
// of slots with a click for the two bases of Bob and fails if they differ by
// more than 7 standard errors (false alarm chance about 3·10⁻¹² per session).
// This is a monitor for a violated assumption, not a proof: a mismatch
// smaller than the statistical noise stays hidden.
func detectorSymmetric(detected, bobBases []uint8) bool {
	var n, d [2]float64
	for i := range detected {
		b := bobBases[i] & 1
		n[b]++
		d[b] += float64(detected[i])
	}
	if n[0] < 100 || n[1] < 100 {
		return true // too little data to test
	}
	p := (d[0] + d[1]) / (n[0] + n[1])
	if p == 0 || p == 1 {
		return true
	}
	se := math.Sqrt(p * (1 - p) * (1/n[0] + 1/n[1]))
	return math.Abs(d[0]/n[0]-d[1]/n[1]) <= 7*se
}

// bound is what the parameter estimation concludes from the public statistics.
type bound interface {
	// verdict is nil if the test passed, else the reason to stop.
	verdict() error
	// keyLength is the allowed key length (whole bytes) for a given amount of
	// information revealed by error correction.
	keyLength(leakEC int) int
}

type singleBound struct {
	n, k, errs int
	sec        SecurityParams
}

func (b singleBound) verdict() error {
	if exceeds(b.errs, b.k, b.sec.MaxQBER) {
		return ErrEavesdropperDetected
	}
	return nil
}

func (b singleBound) keyLength(leak int) int { return secretKeyLength(b.n, b.k, leak, b.sec) }

type decoyBound struct{ r decoyResult }

func (b decoyBound) verdict() error { return b.r.verdict() }
func (b decoyBound) keyLength(leak int) int {
	return b.r.keyLength(leak, b.r.sec.EpsCor)
}

// estimate builds the bound for the configured light source.
func (s *Session) estimate(src Source, mode DecoyBound, dp DecoyParams, sec SecurityParams, keyIdx, testIdx []int,
	inten []uint8, aliceTest, bobTest []uint8) bound {
	if src != SourceDecoy {
		return singleBound{n: len(keyIdx), k: len(testIdx), errs: s.Stats.TestErrors, sec: sec}
	}
	var c decoyCounts
	for _, i := range keyIdx {
		c.nX[inten[i]]++
	}
	for j, i := range testIdx {
		c.nZ[inten[i]]++
		if aliceTest[j] != bobTest[j] {
			c.mZ[inten[i]]++
		}
	}
	r := decoyEstimate(c, dp, sec, mode)
	s.Stats.SingleBound = r.s1X.LoFloat()
	s.Stats.VacuumBound = r.s0X.LoFloat()
	if r.ok {
		s.Stats.PhaseErrBound = r.phi.HiFloat()
	}
	return decoyBound{r}
}

func (s *Session) runAlice(qw *wire, cfg Config) error {
	cw := s.w
	cw.startRecording()
	sec := cfg.Security
	s.Stats.Source = cfg.Source

	// 1. Hello: versions, settings and pre-shared key position.
	if err := cw.send(helloFor(cfg)); err != nil {
		return err
	}
	m, err := cw.expect(msgHello)
	if err != nil {
		return err
	}
	if err := checkHello(m, cfg); err != nil {
		return err
	}
	ak, err := takeAuthKey(cfg, m.PSKID, max(m.PSKPos, positionOf(cfg)))
	if err != nil {
		return err
	}
	// Bob waits for this before reading the quantum channel, so he hears
	// about any problem with his hello.
	if err := cw.send(message{Type: msgReady}); err != nil {
		return err
	}

	// 2. Prepare random bits in random bases and send the pulses. A weak laser
	// picks an intensity for each pulse and sends a Poisson number of photons.
	n := cfg.Photons
	bits := randomBits(n)
	bases := randomBases(n, cfg.TestBasisProb)
	pulses := make([]Pulse, n)
	inten := make([]uint8, n)
	for i := range pulses {
		p := Prepare(bits[i], bases[i])
		if cfg.Source == SourceDecoy {
			k := cfg.Decoy.sampleIntensity()
			inten[i] = uint8(k)
			p.N = poisson(cfg.Decoy.Mu[k])
		}
		pulses[i] = p
	}
	logger.Info.Printf("[Alice] sending %d %s pulses over the quantum channel", n, cfg.Source)
	fiber := cfg.Channel
	if err := qw.send(message{Type: msgPhotons, Count: n, Pulses: encodePulses(pulses), Fiber: &fiber}); err != nil {
		return fmt.Errorf("sending pulses: %w", err)
	}

	// 3. Sifting: learn which slots Bob detected and his bases, reveal ours
	// (and, for the decoy source, the intensity of each detected pulse).
	m, err = cw.expect(msgDetect)
	if err != nil {
		return err
	}
	if m.Count != n {
		return protocolErrorf("detection report for %d slots, expected %d", m.Count, n)
	}
	detected, err := unpack(m.Detected, n, "detections")
	if err != nil {
		return err
	}
	bobBasisBits, err := unpack(m.Bases, n, "bases")
	if err != nil {
		return err
	}
	if !detectorSymmetric(detected, bobBasisBits) {
		return ErrDetectorMismatch
	}
	var detInten []byte
	if cfg.Source == SourceDecoy {
		for i := range detected {
			if detected[i] == 1 {
				detInten = append(detInten, inten[i])
			}
		}
	}
	keyAll, testAll := sift(bases, basesFromBits(bobBasisBits), detected)
	bm := message{Type: msgBases, Count: n, Bases: bitutil.Pack(basesToBits(bases)), Intensities: detInten}
	keyIdx, testIdx := keyAll, testAll
	if cfg.KeyBlock > 0 || cfg.TestBlock > 0 {
		if len(keyAll) < cfg.KeyBlock || len(testAll) < cfg.TestBlock {
			return fmt.Errorf("%w: only %d key-basis and %d test-basis detections, need %d and %d",
				ErrNotEnoughKey, len(keyAll), len(testAll), cfg.KeyBlock, cfg.TestBlock)
		}
		km, tm := chooseSample(len(keyAll), cfg.KeyBlock), chooseSample(len(testAll), cfg.TestBlock)
		bm.KeySel, bm.TestSel = bitutil.Pack(km), bitutil.Pack(tm)
		keyIdx, testIdx = applyMask(keyAll, km), applyMask(testAll, tm)
	}
	if err := cw.send(bm); err != nil {
		return err
	}
	s.recordSifting(n, countOnes(detected), keyIdx, testIdx)
	logger.Info.Printf("[Alice] sifting: %d detected, %d key bits, %d test bits", s.Stats.Detected, len(keyIdx), len(testIdx))
	if len(keyIdx) == 0 || len(testIdx) == 0 {
		return fmt.Errorf("%w: no key or test bits after sifting", ErrNotEnoughKey)
	}

	// 4. Parameter estimation on the test bits.
	aliceTest := pick(bits, testIdx)
	if err := cw.send(message{Type: msgTest, Count: len(testIdx), Bits: bitutil.Pack(aliceTest)}); err != nil {
		return err
	}
	m, err = cw.expect(msgTest)
	if err != nil {
		return err
	}
	if m.Count != len(testIdx) {
		return protocolErrorf("got %d test bits, expected %d", m.Count, len(testIdx))
	}
	bobTest, err := unpack(m.Bits, len(testIdx), "test bits")
	if err != nil {
		return err
	}
	s.recordTest(aliceTest, bobTest, sec)
	b := s.estimate(cfg.Source, cfg.Bound, cfg.Decoy, sec, keyIdx, testIdx, inten, aliceTest, bobTest)
	budget := 0
	if cfg.Fixed != nil {
		budget = cfg.Fixed.LeakEC
		b = fixedBound{b, *cfg.Fixed, cfg.Fixed.Length(cfg.Source, cfg.KeyBlock, cfg.TestBlock, sec)}
	} else {
		budget = ecBudget(len(keyIdx), len(testIdx), s.Stats.QBER)
	}
	logger.Info.Printf("[Alice] error rate on %d test bits: %.2f%% (tolerance %.2f%%)", len(testIdx), 100*s.Stats.QBER, 100*sec.MaxQBER)
	if err := b.verdict(); err != nil {
		return err
	}
	raw := pick(bits, keyIdx)
	if got := b.keyLength(0); got < cfg.minKeyBits() {
		return fmt.Errorf("%w: even without error correction at most %d secret bits are possible, need %d",
			ErrNotEnoughKey, got, cfg.minKeyBits())
	}
	if err := cw.send(message{Type: msgDecision, OK: true}); err != nil {
		return err
	}

	// 5. Error correction: answer Bob's parity questions.
	s.Stats.LeakBudget = budget
	leak, err := cascadeServe(cw, raw, budget)
	s.Stats.LeakEC = leak
	if err != nil {
		return fmt.Errorf("error correction: %w", err)
	}

	// 6. Key check with a random universal₂ (Toeplitz) hash.
	t := verifyHashBits(sec.EpsCor)
	s.Stats.VerifyBits = t
	vseed := randomBits(uhash.ToeplitzSeedLen(len(raw), t))
	vhash, err := uhash.Toeplitz(vseed, raw, t)
	if err != nil {
		return err
	}
	if err := cw.send(message{Type: msgVerify, Count: t, Seed: bitutil.Pack(vseed), Hash: bitutil.Pack(vhash)}); err != nil {
		return err
	}
	m, err = cw.expect(msgVerifyReply)
	if err != nil {
		return err
	}
	if !m.OK {
		return informed(ErrKeyMismatch)
	}

	// 7. Privacy amplification with a random Toeplitz matrix.
	l := b.keyLength(budget)
	if l < cfg.minKeyBits() {
		return fmt.Errorf("%w: only %d secret bits left, need %d", ErrNotEnoughKey, l, cfg.minKeyBits())
	}
	pseed := randomBits(uhash.ToeplitzSeedLen(len(raw), l))
	if err := cw.send(message{Type: msgPA, Length: l, Seed: bitutil.Pack(pseed)}); err != nil {
		return err
	}
	key, err := uhash.Toeplitz(pseed, raw, l)
	if err != nil {
		return err
	}
	s.Stats.SecretBits = l

	// 8. Authenticate the whole classical transcript.
	if !cfg.NoAuth {
		if err := cw.send(message{Type: msgAuth, Tag: uhash.Tag(ak.r, ak.sAlice, cw.snapshot())}); err != nil {
			return err
		}
		t2 := cw.snapshot()
		m, err = cw.expect(msgAuth)
		if err != nil {
			return err
		}
		if !uhash.Verify(ak.r, ak.sBob, t2, m.Tag) {
			return ErrAuthFailed
		}
		if err := cw.send(message{Type: msgAuthOK, OK: true}); err != nil {
			return err
		}
	}
	cw.stopRecording()
	return s.finish(key, cfg)
}

func positionOf(cfg Config) uint64 {
	if cfg.NoAuth {
		return 0
	}
	return cfg.PSK.Position()
}

func countOnes(bits []uint8) int {
	c := 0
	for _, b := range bits {
		c += int(b)
	}
	return c
}

func (s *Session) runBob(qw *wire, cfg Config) error {
	cw := s.w
	cw.startRecording()
	s.Stats.Source = cfg.Source

	// 1. Hello. Bob accepts Alice's security parameters only if they are at
	// least as strict as his own.
	m, err := cw.expect(msgHello)
	if err != nil {
		return err
	}
	if err := checkHello(m, cfg); err != nil {
		return err
	}
	sec := SecurityParams{MaxQBER: m.MaxQBER, EpsSec: m.EpsSec, EpsCor: m.EpsCor}
	if err := sec.validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrIncompatible, err)
	}
	if !sec.atLeastAsStrongAs(cfg.Security) {
		return fmt.Errorf("%w: Alice's security parameters %+v are weaker than ours %+v", ErrIncompatible, sec, cfg.Security)
	}
	dp := cfg.Decoy
	if cfg.Source == SourceDecoy {
		if dp, err = decoyFromHello(m); err != nil {
			return err
		}
	}
	kb, tb := m.KeyBlock, m.TestBlock
	if kb < 0 || tb < 0 || kb > cfg.MaxPhotons || tb > cfg.MaxPhotons || (cfg.Source == SourceDecoy && (kb == 0 || tb == 0)) {
		return fmt.Errorf("%w: sample sizes %d and %d", ErrIncompatible, kb, tb)
	}
	if !cfg.NoAuth && m.PSKID != cfg.PSK.ID() {
		return fmt.Errorf("%w: the peers have different pre-shared key pools", ErrIncompatible)
	}
	alicePos := m.PSKPos
	if err := cw.send(helloFor(cfg)); err != nil {
		return err
	}
	ak, err := takeAuthKey(cfg, m.PSKID, max(alicePos, positionOf(cfg)))
	if err != nil {
		return err
	}
	if _, err := cw.expect(msgReady); err != nil {
		return err
	}

	// 2. Receive the pulses, send them through the fiber and measure them.
	m, err = qw.expect(msgPhotons)
	if err != nil {
		return fmt.Errorf("receiving pulses: %w", err)
	}
	n := m.Count
	if n < 1 || n > cfg.MaxPhotons {
		return protocolErrorf("%d pulses (we accept 1 to %d)", n, cfg.MaxPhotons)
	}
	pulses, err := decodePulses(m.Pulses, n)
	if err != nil {
		return err
	}
	var fiber ChannelOptions
	if m.Fiber != nil {
		fiber = *m.Fiber
	}
	if err := fiber.Validate(); err != nil {
		return protocolErrorf("fiber: %v", err)
	}
	pulses = fiber.Transmit(pulses)
	bases := randomBases(n, cfg.TestBasisProb)
	bits := make([]uint8, n)
	detected := make([]uint8, n)
	for i, p := range pulses {
		if b, ok := cfg.Detector.Detect(p, bases[i]); ok {
			bits[i], detected[i] = b, 1
		}
	}
	logger.Info.Printf("[Bob] measured %d time slots, %d detections", n, countOnes(detected))

	// 3. Sifting.
	bobBasisBits := basesToBits(bases)
	if err := cw.send(message{Type: msgDetect, Count: n, Detected: bitutil.Pack(detected),
		Bases: bitutil.Pack(bobBasisBits)}); err != nil {
		return err
	}
	if !detectorSymmetric(detected, bobBasisBits) {
		return informed(ErrDetectorMismatch) // Alice reaches the same verdict from the same data
	}
	m, err = cw.expect(msgBases)
	if err != nil {
		return err
	}
	if m.Count != n {
		return protocolErrorf("got %d bases, expected %d", m.Count, n)
	}
	aliceBasisBits, err := unpack(m.Bases, n, "bases")
	if err != nil {
		return err
	}
	inten := make([]uint8, n)
	switch {
	case cfg.Source != SourceDecoy && len(m.Intensities) != 0:
		return protocolErrorf("unexpected intensities")
	case cfg.Source == SourceDecoy:
		if len(m.Intensities) != countOnes(detected) {
			return protocolErrorf("got %d intensities for %d detections", len(m.Intensities), countOnes(detected))
		}
		j := 0
		for i := range detected {
			if detected[i] == 1 {
				if m.Intensities[j] > 2 {
					return protocolErrorf("invalid intensity %d", m.Intensities[j])
				}
				inten[i] = m.Intensities[j]
				j++
			}
		}
	}
	keyIdx, testIdx := sift(basesFromBits(aliceBasisBits), bases, detected)
	if kb > 0 || tb > 0 {
		km, err := unpack(m.KeySel, len(keyIdx), "key sample mask")
		if err != nil {
			return err
		}
		tm, err := unpack(m.TestSel, len(testIdx), "test sample mask")
		if err != nil {
			return err
		}
		if countOnes(km) != kb || countOnes(tm) != tb {
			return protocolErrorf("sample sizes %d/%d, expected %d/%d", countOnes(km), countOnes(tm), kb, tb)
		}
		keyIdx, testIdx = applyMask(keyIdx, km), applyMask(testIdx, tm)
	} else if len(m.KeySel) != 0 || len(m.TestSel) != 0 {
		return protocolErrorf("unexpected sample masks")
	}
	s.recordSifting(n, countOnes(detected), keyIdx, testIdx)
	logger.Info.Printf("[Bob] sifting: %d key bits, %d test bits", len(keyIdx), len(testIdx))

	// 4. Parameter estimation.
	m, err = cw.expect(msgTest)
	if err != nil {
		return err
	}
	if m.Count != len(testIdx) {
		return protocolErrorf("got %d test bits, expected %d", m.Count, len(testIdx))
	}
	aliceTest, err := unpack(m.Bits, len(testIdx), "test bits")
	if err != nil {
		return err
	}
	bobTest := pick(bits, testIdx)
	if err := cw.send(message{Type: msgTest, Count: len(bobTest), Bits: bitutil.Pack(bobTest)}); err != nil {
		return err
	}
	s.recordTest(aliceTest, bobTest, sec)
	b := s.estimate(cfg.Source, cfg.Bound, dp, sec, keyIdx, testIdx, inten, aliceTest, bobTest)
	budget := 0
	if cfg.Fixed != nil {
		// checkHello made sure that the settings and sample sizes are ours.
		budget = cfg.Fixed.LeakEC
		b = fixedBound{b, *cfg.Fixed, cfg.Fixed.Length(cfg.Source, kb, tb, sec)}
	} else {
		budget = ecBudget(len(keyIdx), len(testIdx), s.Stats.QBER)
	}
	logger.Info.Printf("[Bob] error rate on %d test bits: %.2f%%", len(testIdx), 100*s.Stats.QBER)
	if _, err := cw.expect(msgDecision); err != nil {
		return err
	}
	if err := b.verdict(); err != nil {
		return protocolErrorf("Alice continued although the test failed: %v", err)
	}

	// 5. Error correction.
	raw := pick(bits, keyIdx)
	s.Stats.LeakBudget = budget
	corrected, leak, err := cascadeCorrect(cw, raw, s.Stats.QBER, budget)
	s.Stats.Corrected, s.Stats.LeakEC = corrected, leak
	if err != nil {
		return fmt.Errorf("error correction: %w", err)
	}
	logger.Info.Printf("[Bob] error correction fixed %d bits (%d parity bits revealed)", corrected, leak)

	// 6. Key check.
	m, err = cw.expect(msgVerify)
	if err != nil {
		return err
	}
	t := verifyHashBits(sec.EpsCor)
	s.Stats.VerifyBits = t
	if m.Count != t {
		return protocolErrorf("key check hash has %d bits, expected %d", m.Count, t)
	}
	vseed, err := unpack(m.Seed, uhash.ToeplitzSeedLen(len(raw), t), "key check seed")
	if err != nil {
		return err
	}
	vhash, err := unpack(m.Hash, t, "key check hash")
	if err != nil {
		return err
	}
	mine, err := uhash.Toeplitz(vseed, raw, t)
	if err != nil {
		return err
	}
	ok := bytes.Equal(mine, vhash)
	if err := cw.send(message{Type: msgVerifyReply, OK: ok}); err != nil {
		return err
	}
	if !ok {
		return informed(ErrKeyMismatch)
	}

	// 7. Privacy amplification. Bob checks the length himself.
	m, err = cw.expect(msgPA)
	if err != nil {
		return err
	}
	l := m.Length
	if bound := b.keyLength(budget); l > bound || (cfg.Fixed != nil && l != bound) || l%8 != 0 || l < cfg.minKeyBits() {
		return protocolErrorf("key length %d not allowed (bound %d, minimum %d)", l, bound, cfg.minKeyBits())
	}
	pseed, err := unpack(m.Seed, uhash.ToeplitzSeedLen(len(raw), l), "privacy amplification seed")
	if err != nil {
		return err
	}
	key, err := uhash.Toeplitz(pseed, raw, l)
	if err != nil {
		return err
	}
	s.Stats.SecretBits = l

	// 8. Authentication.
	if !cfg.NoAuth {
		t1 := cw.snapshot()
		m, err = cw.expect(msgAuth)
		if err != nil {
			return err
		}
		if !uhash.Verify(ak.r, ak.sAlice, t1, m.Tag) {
			return ErrAuthFailed
		}
		if err := cw.send(message{Type: msgAuth, Tag: uhash.Tag(ak.r, ak.sBob, cw.snapshot())}); err != nil {
			return err
		}
		if _, err := cw.expect(msgAuthOK); err != nil {
			return err
		}
	}
	cw.stopRecording()
	return s.finish(key, cfg)
}

// finish refills the pre-shared key pool and sets up message encryption.
func (s *Session) finish(keyBits []uint8, cfg Config) error {
	key := bitutil.Bytes(keyBits)
	if !cfg.NoAuth {
		if err := cfg.PSK.Append(key[:authKeyBytes]); err != nil {
			return fmt.Errorf("refilling the pre-shared key pool: %w", err)
		}
		key = key[authKeyBytes:]
		s.Stats.PSKUsed = authKeyBytes
		s.Stats.Authenticated = true
	}
	s.key = key
	s.Stats.KeyBytes = len(key)
	switch cfg.Cipher {
	case CipherOTP:
		ch, err := otp.NewChannel(append([]byte(nil), key...), s.Role == RoleAlice)
		if err != nil {
			return err
		}
		s.otp = ch
	default:
		block, err := aes.NewCipher(key[:32])
		if err != nil {
			return err
		}
		if s.aead, err = cipher.NewGCM(block); err != nil {
			return err
		}
	}
	logger.Info.Printf("[%s] key exchange complete: %d secret bits", s.Role, s.Stats.SecretBits)
	return nil
}

func chatAAD(sender Role, seq uint64) []byte {
	ad := make([]byte, 9)
	ad[0] = byte(sender)
	binary.BigEndian.PutUint64(ad[1:], seq)
	return ad
}

// Send encrypts data with the shared key and sends it over the classical
// channel. It is safe to call from several goroutines.
func (s *Session) Send(data []byte) error {
	if len(data) > MaxChatMessage {
		return fmt.Errorf("message too long (%d bytes, max %d)", len(data), MaxChatMessage)
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.otp != nil {
		seq, ct, tag, err := s.otp.Seal(data)
		if err != nil {
			return err
		}
		return s.w.send(message{Type: msgChat, Seq: seq, Ciphertext: ct, Tag: tag})
	}
	s.sendSeq++
	nonce := randomBytes(s.aead.NonceSize())
	ct := s.aead.Seal(nil, nonce, data, chatAAD(s.Role, s.sendSeq))
	return s.w.send(message{Type: msgChat, Seq: s.sendSeq, Nonce: nonce, Ciphertext: ct})
}

// Receive waits for the next message and decrypts it. Changed, replayed or
// reordered messages are rejected. It returns io.EOF when the peer closes the
// connection.
func (s *Session) Receive() ([]byte, error) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	m, err := s.w.expect(msgChat)
	if err != nil {
		return nil, err
	}
	if len(m.Ciphertext) > MaxChatMessage+64 {
		return nil, protocolErrorf("message too long")
	}
	if s.otp != nil {
		return s.otp.Open(m.Seq, m.Ciphertext, m.Tag)
	}
	if m.Seq != s.recvSeq+1 {
		return nil, fmt.Errorf("message out of order: got #%d, expected #%d", m.Seq, s.recvSeq+1)
	}
	if len(m.Nonce) != s.aead.NonceSize() {
		return nil, protocolErrorf("invalid nonce")
	}
	pt, err := s.aead.Open(nil, m.Nonce, m.Ciphertext, chatAAD(s.Role.peer(), m.Seq))
	if err != nil {
		return nil, errors.New("message failed authentication (wrong key or tampered)")
	}
	s.recvSeq = m.Seq
	return pt, nil
}

// SendCapacity returns how many bytes can still be sent in one message
// (-1 means unlimited, for AES).
func (s *Session) SendCapacity() int {
	if s.otp != nil {
		return s.otp.SendCapacity()
	}
	return -1
}

// Close closes both channels.
func (s *Session) Close() error {
	return errors.Join(s.classical.Close(), s.quantum.Close())
}
