package qkd

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/albertnieto/qp2p-go/internal/bitutil"
	"github.com/albertnieto/qp2p-go/internal/otp"
	"github.com/albertnieto/qp2p-go/internal/psk"
	"github.com/albertnieto/qp2p-go/internal/uhash"
	"github.com/albertnieto/qp2p-go/pkg/logger"
)

// Default settings.
const (
	DefaultPhotons       = 1 << 17
	DefaultTestBasisProb = 0.3
	DefaultTimeout       = 2 * time.Minute
	DefaultMaxPhotons    = 1 << 22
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
	// Photons is how many photons Alice sends (Alice only).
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
	// MaxPhotons is the most photons Bob accepts in one session.
	MaxPhotons int
}

func (c Config) withDefaults() Config {
	if c.Photons == 0 {
		c.Photons = DefaultPhotons
	}
	if c.TestBasisProb == 0 {
		c.TestBasisProb = DefaultTestBasisProb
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
	Photons       int     // time slots (photons sent)
	Detected      int     // slots where Bob's detectors clicked
	RawKeyBits    int     // n: detected, both used the key basis
	TestBits      int     // k: detected, both used the test basis
	TestErrors    int     // differences among the test bits
	QBER          float64 // λ = TestErrors / TestBits
	Margin        float64 // μ, the statistical margin
	Corrected     int     // bits fixed by Cascade (Bob only)
	LeakEC        int     // parity bits revealed by Cascade
	VerifyBits    int     // length of the key check hash
	SecretBits    int     // ℓ, length of the key after privacy amplification
	PSKUsed       int     // pre-shared key bytes used (and later replaced)
	KeyBytes      int     // key bytes left for the application
	Authenticated bool    // the classical channel was authenticated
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
		MaxQBER: cfg.Security.MaxQBER, EpsSec: cfg.Security.EpsSec, EpsCor: cfg.Security.EpsCor}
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
	if m.Auth != !cfg.NoAuth {
		return fmt.Errorf("%w: one peer has authentication turned off", ErrIncompatible)
	}
	if m.Cipher != string(cfg.Cipher) {
		return fmt.Errorf("%w: cipher %q, we use %q", ErrIncompatible, m.Cipher, cfg.Cipher)
	}
	return nil
}

func encodePhotons(ps []Photon) []byte {
	out := make([]byte, 2*len(ps))
	for i, p := range ps {
		binary.BigEndian.PutUint16(out[2*i:], uint16(p))
	}
	return out
}

func decodePhotons(b []byte, n int) ([]Photon, error) {
	if len(b) != 2*n {
		return nil, protocolErrorf("photon data has %d bytes, expected %d", len(b), 2*n)
	}
	out := make([]Photon, n)
	for i := range out {
		out[i] = Photon(binary.BigEndian.Uint16(b[2*i:]))
		if !out[i].valid() {
			return nil, protocolErrorf("invalid photon polarization %d", out[i])
		}
	}
	return out, nil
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
		s.Stats.Margin = statisticalMargin(s.Stats.RawKeyBits, len(a), sec.EpsSec)
	}
}

func (s *Session) runAlice(qw *wire, cfg Config) error {
	cw := s.w
	cw.startRecording()
	sec := cfg.Security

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

	// 2. Prepare random bits in random bases and send the photons.
	n := cfg.Photons
	bits := randomBits(n)
	bases := randomBases(n, cfg.TestBasisProb)
	photons := make([]Photon, n)
	for i := range photons {
		photons[i] = Prepare(bits[i], bases[i])
	}
	logger.Info.Printf("[Alice] sending %d photons over the quantum channel", n)
	if err := qw.send(message{Type: msgPhotons, Count: n, Photons: encodePhotons(cfg.Channel.Transmit(photons))}); err != nil {
		return fmt.Errorf("sending photons: %w", err)
	}

	// 3. Sifting: learn which slots Bob detected and his bases, reveal ours.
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
	if err := cw.send(message{Type: msgBases, Count: n, Bases: bitutil.Pack(basesToBits(bases))}); err != nil {
		return err
	}
	keyIdx, testIdx := sift(bases, basesFromBits(bobBasisBits), detected)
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
	logger.Info.Printf("[Alice] error rate on %d test bits: %.2f%% (tolerance %.2f%%)", len(testIdx), 100*s.Stats.QBER, 100*sec.MaxQBER)
	if s.Stats.QBER > sec.MaxQBER {
		return ErrEavesdropperDetected
	}
	raw := pick(bits, keyIdx)
	if secretKeyLength(len(raw), len(testIdx), 0, sec) < cfg.minKeyBits() {
		return fmt.Errorf("%w: even without error correction at most %d secret bits are possible, need %d",
			ErrNotEnoughKey, secretKeyLength(len(raw), len(testIdx), 0, sec), cfg.minKeyBits())
	}
	if err := cw.send(message{Type: msgDecision, OK: true}); err != nil {
		return err
	}

	// 5. Error correction: answer Bob's parity questions.
	leak, err := cascadeServe(cw, raw, len(raw))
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
	l := secretKeyLength(len(raw), len(testIdx), leak, sec)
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

	// 2. Receive and measure photons.
	m, err = qw.expect(msgPhotons)
	if err != nil {
		return fmt.Errorf("receiving photons: %w", err)
	}
	n := m.Count
	if n < 1 || n > cfg.MaxPhotons {
		return protocolErrorf("%d photons (we accept 1 to %d)", n, cfg.MaxPhotons)
	}
	photons, err := decodePhotons(m.Photons, n)
	if err != nil {
		return err
	}
	bases := randomBases(n, cfg.TestBasisProb)
	bits := make([]uint8, n)
	detected := make([]uint8, n)
	for i, p := range photons {
		if b, ok := cfg.Detector.Detect(p, bases[i]); ok {
			bits[i], detected[i] = b, 1
		}
	}
	logger.Info.Printf("[Bob] measured %d time slots, %d detections", n, countOnes(detected))

	// 3. Sifting.
	if err := cw.send(message{Type: msgDetect, Count: n, Detected: bitutil.Pack(detected),
		Bases: bitutil.Pack(basesToBits(bases))}); err != nil {
		return err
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
	keyIdx, testIdx := sift(basesFromBits(aliceBasisBits), bases, detected)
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
	logger.Info.Printf("[Bob] error rate on %d test bits: %.2f%%", len(testIdx), 100*s.Stats.QBER)
	if _, err := cw.expect(msgDecision); err != nil {
		return err
	}
	if s.Stats.QBER > sec.MaxQBER {
		return protocolErrorf("Alice continued although the error rate is above the tolerance")
	}

	// 5. Error correction.
	raw := pick(bits, keyIdx)
	corrected, leak, err := cascadeCorrect(cw, raw, s.Stats.QBER)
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
	if bound := secretKeyLength(len(raw), len(testIdx), leak, sec); l > bound || l%8 != 0 || l < cfg.minKeyBits() {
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
