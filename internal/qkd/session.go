package qkd

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"sync"

	"github.com/albertnieto/qp2p-go/pkg/logger"
)

// Default settings.
const (
	DefaultPhotons        = 4096
	DefaultSampleFraction = 0.25
	// DefaultMaxQBER is the highest error rate that is accepted. Above about
	// 11% BB84 can no longer guarantee a secret key.
	DefaultMaxQBER = 0.11

	// KeySize is the size in bytes of the final shared key (AES-256).
	KeySize = 32

	verifyHashBits = 64  // bits leaked by the final key check
	safetyMargin   = 64  // extra bits removed for safety
	minSecureBits  = 256 // we need at least this many secret bits for the key
)

var (
	// ErrEavesdropperDetected means the error rate was too high: someone may
	// be listening on the quantum channel. No key is created.
	ErrEavesdropperDetected = errors.New("error rate too high: possible eavesdropper, key discarded")
	// ErrKeyMismatch means the keys were still different after error correction.
	ErrKeyMismatch = errors.New("keys do not match after error correction")
	// ErrNotEnoughKey means too few secret bits were left to build a key.
	ErrNotEnoughKey = errors.New("not enough secret bits left to build a key (try more photons)")
)

// Config holds the settings for a key exchange.
type Config struct {
	// Photons is how many photons Alice sends. Only used by Alice.
	Photons int
	// SampleFraction is the share of sifted bits that are compared in public
	// to estimate the error rate. Only used by Alice.
	SampleFraction float64
	// MaxQBER is the highest error rate accepted. Only used by Alice, who
	// tells Bob the decision.
	MaxQBER float64
	// Channel simulates noise and an eavesdropper on the quantum channel.
	// Only used by Alice, because she is the one sending photons.
	Channel ChannelOptions
}

func (c Config) withDefaults() Config {
	if c.Photons == 0 {
		c.Photons = DefaultPhotons
	}
	if c.SampleFraction == 0 {
		c.SampleFraction = DefaultSampleFraction
	}
	if c.MaxQBER == 0 {
		c.MaxQBER = DefaultMaxQBER
	}
	return c
}

func (c Config) validate() error {
	if c.Photons < 1 {
		return fmt.Errorf("photons must be positive, got %d", c.Photons)
	}
	if c.SampleFraction <= 0 || c.SampleFraction >= 1 {
		return fmt.Errorf("sample fraction must be between 0 and 1, got %v", c.SampleFraction)
	}
	if c.MaxQBER <= 0 || c.MaxQBER >= 0.5 {
		return fmt.Errorf("max QBER must be between 0 and 0.5, got %v", c.MaxQBER)
	}
	return c.Channel.Validate()
}

// Stats describes what happened during the key exchange.
type Stats struct {
	Photons    int     // photons sent
	Sifted     int     // bits where Alice and Bob used the same basis
	Sampled    int     // bits compared in public (then thrown away)
	Errors     int     // differences found in the sample
	QBER       float64 // quantum bit error rate measured on the sample
	RawKeyBits int     // bits left after removing the sample
	Corrected  int     // bits fixed by error correction (Bob's side only)
	Leaked     int     // bits revealed in public during error correction and checks
	SecureBits int     // estimated secret bits left after removing all leaks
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

// Session is an established QKD session: a shared key plus an encrypted
// chat over the classical channel.
type Session struct {
	Role  Role
	Stats Stats

	key       []byte
	quantum   io.Closer
	classical io.Closer
	w         *wire
	aead      cipher.AEAD

	sendMu  sync.Mutex
	sendSeq uint64
	recvSeq uint64
}

// Key returns a copy of the shared 256-bit key.
func (s *Session) Key() []byte { return append([]byte(nil), s.key...) }

// Initiate runs the Alice side of BB84 over the given quantum and classical
// connections. On success both peers hold the same key.
func Initiate(quantum, classical io.ReadWriteCloser, cfg Config) (*Session, error) {
	cfg = cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	s := &Session{Role: RoleAlice, quantum: quantum, classical: classical, w: newWire(classical)}
	if err := s.runAlice(newWire(quantum), cfg); err != nil {
		s.w.abort(err)
		return nil, err
	}
	if err := s.initCipher(); err != nil {
		return nil, err
	}
	return s, nil
}

// Accept runs the Bob side of BB84 over the given quantum and classical
// connections. On success both peers hold the same key.
func Accept(quantum, classical io.ReadWriteCloser) (*Session, error) {
	s := &Session{Role: RoleBob, quantum: quantum, classical: classical, w: newWire(classical)}
	if err := s.runBob(newWire(quantum)); err != nil {
		s.w.abort(err)
		return nil, err
	}
	if err := s.initCipher(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) runAlice(qw *wire, cfg Config) error {
	cw := s.w
	n := cfg.Photons
	s.Stats.Photons = n

	// 1. Pick random bits and bases, prepare photons and send them.
	bits := randomBits(n)
	bases := randomBases(n)
	photons := make([]Photon, n)
	for i := range photons {
		photons[i] = Prepare(bits[i], bases[i])
	}
	logger.Info.Printf("[Alice] sending %d photons over the quantum channel", n)
	if cfg.Channel.Eavesdropper {
		logger.Warning.Printf("[Alice] simulation: an eavesdropper is on the quantum channel")
	}
	if err := qw.send(message{Type: msgPhotons, Photons: cfg.Channel.Transmit(photons)}); err != nil {
		return fmt.Errorf("sending photons: %w", err)
	}

	// 2. Sifting: keep only positions where both used the same basis.
	m, err := cw.expect(msgBases)
	if err != nil {
		return err
	}
	if len(m.Bases) != n {
		return fmt.Errorf("protocol error: got %d bases, expected %d", len(m.Bases), n)
	}
	keep := make([]bool, n)
	var sifted []uint8
	for i := range keep {
		keep[i] = bases[i] == m.Bases[i]
		if keep[i] {
			sifted = append(sifted, bits[i])
		}
	}
	if err := cw.send(message{Type: msgSift, Keep: keep}); err != nil {
		return err
	}
	s.Stats.Sifted = len(sifted)
	logger.Info.Printf("[Alice] sifting: kept %d of %d bits (same basis)", len(sifted), n)

	// 3. Estimate the error rate on a random sample.
	sample := chooseSample(len(sifted), cfg.SampleFraction)
	if len(sample) == 0 || len(sample) >= len(sifted) {
		// Bob is waiting for the sample, so tell him why we stop.
		_ = cw.send(message{Type: msgAbort, Error: ErrNotEnoughKey.Error()})
		return ErrNotEnoughKey
	}
	if err := cw.send(message{Type: msgSample, Indices: sample, Bits: pick(sifted, sample)}); err != nil {
		return err
	}
	m, err = cw.expect(msgSampleBits)
	if err != nil {
		return err
	}
	if len(m.Bits) != len(sample) {
		return fmt.Errorf("protocol error: got %d sample bits, expected %d", len(m.Bits), len(sample))
	}
	s.setQBER(pick(sifted, sample), m.Bits)
	ok := s.Stats.QBER <= cfg.MaxQBER
	if err := cw.send(message{Type: msgQBERResult, QBER: s.Stats.QBER, OK: ok}); err != nil {
		return err
	}
	logger.Info.Printf("[Alice] error rate on %d sample bits: %.2f%%", len(sample), 100*s.Stats.QBER)
	if !ok {
		return ErrEavesdropperDetected
	}
	raw := remove(sifted, sample)
	s.Stats.RawKeyBits = len(raw)

	// 4. Error correction: answer Bob's parity questions.
	leaked, err := cascadeServe(cw, raw)
	if err != nil {
		return fmt.Errorf("error correction: %w", err)
	}
	s.Stats.Leaked = leaked

	// 5. Check that both keys are now equal.
	if err := cw.send(message{Type: msgVerify, Hash: verifyHash(raw)}); err != nil {
		return err
	}
	m, err = cw.expect(msgVerifyReply)
	if err != nil {
		return err
	}
	if !m.OK {
		return ErrKeyMismatch
	}
	return s.finish(raw)
}

func (s *Session) runBob(qw *wire) error {
	cw := s.w

	// 1. Receive photons and measure each one in a random basis.
	m, err := qw.expect(msgPhotons)
	if err != nil {
		return fmt.Errorf("receiving photons: %w", err)
	}
	n := len(m.Photons)
	if n == 0 {
		return errors.New("protocol error: no photons received")
	}
	s.Stats.Photons = n
	bases := randomBases(n)
	bits := make([]uint8, n)
	for i, p := range m.Photons {
		if !p.valid() {
			return fmt.Errorf("protocol error: invalid photon polarization %d", p)
		}
		bits[i] = Measure(p, bases[i])
	}
	logger.Info.Printf("[Bob] measured %d photons in random bases", n)

	// 2. Sifting.
	if err := cw.send(message{Type: msgBases, Bases: bases}); err != nil {
		return err
	}
	m, err = cw.expect(msgSift)
	if err != nil {
		return err
	}
	if len(m.Keep) != n {
		return fmt.Errorf("protocol error: got %d sift flags, expected %d", len(m.Keep), n)
	}
	var sifted []uint8
	for i, k := range m.Keep {
		if k {
			sifted = append(sifted, bits[i])
		}
	}
	s.Stats.Sifted = len(sifted)
	logger.Info.Printf("[Bob] sifting: kept %d of %d bits (same basis)", len(sifted), n)

	// 3. Error-rate check.
	m, err = cw.expect(msgSample)
	if err != nil {
		return err
	}
	sample := m.Indices
	if len(m.Bits) != len(sample) || !validSample(sample, len(sifted)) {
		return errors.New("protocol error: invalid sample")
	}
	mine := pick(sifted, sample)
	if err := cw.send(message{Type: msgSampleBits, Bits: mine}); err != nil {
		return err
	}
	s.setQBER(m.Bits, mine)
	m, err = cw.expect(msgQBERResult)
	if err != nil {
		return err
	}
	logger.Info.Printf("[Bob] error rate on %d sample bits: %.2f%%", len(sample), 100*s.Stats.QBER)
	if !m.OK {
		return ErrEavesdropperDetected
	}
	raw := remove(sifted, sample)
	s.Stats.RawKeyBits = len(raw)

	// 4. Error correction (Bob fixes his bits to match Alice's).
	corrected, leaked, err := cascadeCorrect(cw, raw, s.Stats.QBER)
	if err != nil {
		return fmt.Errorf("error correction: %w", err)
	}
	s.Stats.Corrected = corrected
	s.Stats.Leaked = leaked
	logger.Info.Printf("[Bob] error correction fixed %d bits (%d parity bits revealed)", corrected, leaked)

	// 5. Verify.
	m, err = cw.expect(msgVerify)
	if err != nil {
		return err
	}
	ok := bytes.Equal(m.Hash, verifyHash(raw))
	if err := cw.send(message{Type: msgVerifyReply, OK: ok}); err != nil {
		return err
	}
	if !ok {
		return ErrKeyMismatch
	}
	return s.finish(raw)
}

func (s *Session) setQBER(a, b []uint8) {
	errs := 0
	for i := range a {
		if a[i] != b[i] {
			errs++
		}
	}
	s.Stats.Sampled = len(a)
	s.Stats.Errors = errs
	s.Stats.QBER = float64(errs) / float64(len(a))
}

// finish performs privacy amplification: it estimates how many bits are
// still secret and compresses the raw key into a 256-bit key.
func (s *Session) finish(raw []uint8) error {
	s.Stats.Leaked += verifyHashBits
	n := len(raw)
	// Bits a spy could know: information related to the measured error
	// rate (n * h(QBER)) plus everything revealed in public.
	unknown := n - int(math.Ceil(float64(n)*binaryEntropy(s.Stats.QBER))) - s.Stats.Leaked - safetyMargin
	if unknown < 0 {
		unknown = 0
	}
	s.Stats.SecureBits = unknown
	if unknown < minSecureBits {
		return fmt.Errorf("%w: only %d secret bits, need %d", ErrNotEnoughKey, unknown, minSecureBits)
	}
	h := sha256.New()
	h.Write([]byte("qp2p-go/qkd/key/v1"))
	h.Write(packBits(raw))
	s.key = h.Sum(nil)
	logger.Info.Printf("[%s] shared %d-bit key ready (%d secret bits before compression)", s.Role, KeySize*8, unknown)
	return nil
}

func (s *Session) initCipher() error {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return err
	}
	s.aead, err = cipher.NewGCM(block)
	return err
}

func chatAAD(sender Role, seq uint64) []byte {
	ad := make([]byte, 9)
	ad[0] = byte(sender)
	binary.BigEndian.PutUint64(ad[1:], seq)
	return ad
}

// Send encrypts text with the shared key (AES-256-GCM) and sends it over the
// classical channel. It is safe to call from several goroutines.
func (s *Session) Send(text string) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.sendSeq++
	nonce := randomBytes(s.aead.NonceSize())
	ct := s.aead.Seal(nil, nonce, []byte(text), chatAAD(s.Role, s.sendSeq))
	return s.w.send(message{Type: msgChat, Seq: s.sendSeq, Nonce: nonce, Ciphertext: ct})
}

// Receive waits for the next chat message and decrypts it. Messages that were
// changed, replayed or reordered are rejected. It returns io.EOF when the
// peer closes the connection. Call it from one goroutine only.
func (s *Session) Receive() (string, error) {
	m, err := s.w.expect(msgChat)
	if err != nil {
		return "", err
	}
	if m.Seq != s.recvSeq+1 {
		return "", fmt.Errorf("message out of order: got #%d, expected #%d", m.Seq, s.recvSeq+1)
	}
	if len(m.Nonce) != s.aead.NonceSize() {
		return "", errors.New("invalid message nonce")
	}
	pt, err := s.aead.Open(nil, m.Nonce, m.Ciphertext, chatAAD(s.Role.peer(), m.Seq))
	if err != nil {
		return "", errors.New("message failed authentication (wrong key or tampered)")
	}
	s.recvSeq = m.Seq
	return string(pt), nil
}

// Close closes both channels.
func (s *Session) Close() error {
	err1 := s.classical.Close()
	err2 := s.quantum.Close()
	return errors.Join(err1, err2)
}

// --- helpers ---

func chooseSample(n int, fraction float64) []int {
	k := int(math.Ceil(float64(n) * fraction))
	if k > n {
		k = n
	}
	idx := randomPerm(n)[:k]
	sort.Ints(idx)
	return idx
}

func validSample(idx []int, n int) bool {
	if len(idx) == 0 || len(idx) >= n {
		return false
	}
	for i, v := range idx {
		if v < 0 || v >= n || (i > 0 && v <= idx[i-1]) {
			return false
		}
	}
	return true
}

func pick(bits []uint8, idx []int) []uint8 {
	out := make([]uint8, len(idx))
	for i, j := range idx {
		out[i] = bits[j]
	}
	return out
}

// remove returns bits without the positions in idx (idx must be sorted).
func remove(bits []uint8, idx []int) []uint8 {
	out := make([]uint8, 0, len(bits)-len(idx))
	j := 0
	for i, b := range bits {
		if j < len(idx) && idx[j] == i {
			j++
			continue
		}
		out = append(out, b)
	}
	return out
}

func packBits(bits []uint8) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i, b := range bits {
		out[i/8] |= (b & 1) << (7 - i%8)
	}
	return out
}

func verifyHash(bits []uint8) []byte {
	h := sha256.New()
	h.Write([]byte("qp2p-go/qkd/verify/v1"))
	h.Write(packBits(bits))
	return h.Sum(nil)[:verifyHashBits/8]
}

// binaryEntropy is h(p) = -p log2 p - (1-p) log2 (1-p).
func binaryEntropy(p float64) float64 {
	if p <= 0 || p >= 1 {
		return 0
	}
	return -p*math.Log2(p) - (1-p)*math.Log2(1-p)
}
