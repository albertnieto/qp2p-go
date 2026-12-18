package qkd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/albertnieto/qp2p-go/internal/bitutil"
	"github.com/albertnieto/qp2p-go/pkg/logger"
)

// Attack is an eavesdropping strategy on the quantum channel.
type Attack string

const (
	// AttackNone forwards photons untouched (Eve only listens to the
	// classical channel).
	AttackNone Attack = "none"
	// AttackIntercept is intercept-resend: Eve measures in a random basis
	// (+ or x) and sends a new photon with her result. She learns the bit
	// when her basis was right and causes 25% errors on attacked photons.
	AttackIntercept Attack = "intercept"
	// AttackBreidbart measures at 22.5°, halfway between the two bases, and
	// resends at 22.5° or 112.5°. Eve guesses every bit correctly with
	// probability cos²(22.5°) ≈ 85% and also causes 25% errors.
	AttackBreidbart Attack = "breidbart"
)

// EveConfig configures the eavesdropper.
type EveConfig struct {
	Attack Attack
	// Fraction is the share of photons Eve attacks (0 means all). Attacking
	// fewer photons causes fewer errors but teaches her less.
	Fraction float64
	// Tamper makes Eve change one bit of Bob's public test-bit message, to
	// show that authentication detects changes to classical messages.
	Tamper bool
}

func (c EveConfig) withDefaults() EveConfig {
	if c.Attack == "" {
		c.Attack = AttackIntercept
	}
	if c.Fraction == 0 {
		c.Fraction = 1
	}
	return c
}

// Validate checks the configuration.
func (c EveConfig) Validate() error {
	c = c.withDefaults()
	switch c.Attack {
	case AttackNone, AttackIntercept, AttackBreidbart:
	default:
		return fmt.Errorf("unknown attack %q (use none, intercept or breidbart)", c.Attack)
	}
	if c.Fraction < 0 || c.Fraction > 1 {
		return fmt.Errorf("fraction must be between 0 and 1, got %v", c.Fraction)
	}
	return nil
}

// EveStats is what Eve learned. It is computed only from what a real Eve
// would see: her own measurements and the public classical messages.
type EveStats struct {
	Photons  int // time slots seen
	Attacked int // photons Eve measured
	// TestBitsAttacked counts revealed test bits whose photon Eve measured;
	// TestBitsGuessed counts how many of those she had guessed right.
	TestBitsAttacked int
	TestBitsGuessed  int
	// KeyBitsAttacked counts sifted key-basis slots whose photon Eve measured.
	KeyBitsAttacked int
	Tampered        bool
}

// Eve is a man-in-the-middle on both channels. Alice connects to Eve, and Eve
// connects to Bob.
type Eve struct {
	cfg EveConfig

	mu        sync.Mutex
	stats     EveStats
	guess     []int8 // per slot: Eve's guess of Alice's bit, -1 if not attacked
	bobBases  []uint8
	detected  []uint8
	alicBases []uint8
}

// NewEve returns an eavesdropper with the given configuration.
func NewEve(cfg EveConfig) (*Eve, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Eve{cfg: cfg.withDefaults()}, nil
}

// Stats returns what Eve has learned so far.
func (e *Eve) Stats() EveStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stats
}

// attack applies the configured attack to the photons and records guesses.
func (e *Eve) attack(ps []Photon) []Photon {
	out := make([]Photon, len(ps))
	guess := make([]int8, len(ps))
	attacked := 0
	for i, p := range ps {
		out[i], guess[i] = p, -1
		if p == Vacuum || e.cfg.Attack == AttackNone || (e.cfg.Fraction < 1 && randomFloat() >= e.cfg.Fraction) {
			continue
		}
		attacked++
		switch e.cfg.Attack {
		case AttackIntercept:
			b := Basis(randomBit())
			bit := Measure(p, b)
			out[i], guess[i] = Prepare(bit, b), int8(bit)
		case AttackBreidbart:
			bit := MeasureAt(p, 2250)
			out[i], guess[i] = Photon(2250+int(bit)*9000), int8(bit)
		}
	}
	e.mu.Lock()
	e.guess = guess
	e.stats.Photons = len(ps)
	e.stats.Attacked = attacked
	e.mu.Unlock()
	return out
}

// Relay forwards traffic between Alice's connections (a*) and Bob's (b*),
// attacking the first photon message and reading the classical messages. It
// returns when either side closes, and closes all four connections.
func (e *Eve) Relay(aQ, aC, bQ, bC net.Conn) error {
	var once sync.Once
	closeAll := func() {
		once.Do(func() { closeConns(aQ, aC, bQ, bC) })
	}
	defer closeAll()

	// Each direction is forwarded independently. When one side stops sending
	// (EOF), only the other side's *write* direction is closed, after every
	// earlier message has been forwarded, so a final "abort" message is never
	// lost. A write error means the destination is gone: close everything.
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	fail := func(err error) {
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}
	pipe := func(from, to net.Conn, fn func([]byte) []byte) {
		defer wg.Done()
		r := newWire(from, 0, 0)
		for {
			line, err := r.readLine()
			if err != nil {
				fail(err)
				halfClose(to)
				return
			}
			if fn != nil {
				line = fn(line)
			}
			if _, err := to.Write(append(line, '\n')); err != nil {
				fail(err)
				closeAll()
				return
			}
		}
	}
	wg.Add(4)
	go pipe(aQ, bQ, e.quantumHook)
	go pipe(bQ, aQ, nil)
	go pipe(aC, bC, e.aliceHook)
	go pipe(bC, aC, e.bobHook)
	wg.Wait()
	return firstErr
}

// halfClose signals "no more data" to the other side of a connection, or
// closes it fully if the connection type cannot half-close.
func halfClose(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}

func (e *Eve) quantumHook(line []byte) []byte {
	var m message
	if json.Unmarshal(line, &m) != nil || m.Type != msgPhotons {
		return line
	}
	ps, err := decodePhotons(m.Photons, m.Count)
	if err != nil {
		return line
	}
	m.Photons = encodePhotons(e.attack(ps))
	out, _ := json.Marshal(m)
	logger.Info.Printf("[Eve] attacked %d of %d photons (%s)", e.Stats().Attacked, len(ps), e.cfg.Attack)
	return out
}

func (e *Eve) bobHook(line []byte) []byte {
	var m message
	if json.Unmarshal(line, &m) != nil {
		return line
	}
	switch m.Type {
	case msgDetect:
		det, err1 := bitutil.Unpack(m.Detected, m.Count)
		bases, err2 := bitutil.Unpack(m.Bases, m.Count)
		if err1 == nil && err2 == nil {
			e.mu.Lock()
			e.detected, e.bobBases = det, bases
			e.mu.Unlock()
		}
	case msgTest:
		if e.cfg.Tamper && len(m.Bits) > 0 {
			m.Bits[0] ^= 0x80
			e.mu.Lock()
			e.stats.Tampered = true
			e.mu.Unlock()
			logger.Warning.Printf("[Eve] changed one bit of Bob's public test message")
			out, _ := json.Marshal(m)
			return out
		}
	}
	return line
}

func (e *Eve) aliceHook(line []byte) []byte {
	var m message
	if json.Unmarshal(line, &m) != nil {
		return line
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch m.Type {
	case msgBases:
		if b, err := bitutil.Unpack(m.Bases, m.Count); err == nil {
			e.alicBases = b
		}
	case msgTest:
		e.scoreTestBits(m)
	}
	return line
}

// scoreTestBits compares Eve's guesses with the test bits Alice revealed.
func (e *Eve) scoreTestBits(m message) {
	n := len(e.guess)
	if len(e.alicBases) != n || len(e.bobBases) != n || len(e.detected) != n {
		return
	}
	alice, err := bitutil.Unpack(m.Bits, m.Count)
	if err != nil {
		return
	}
	j := 0
	for i := 0; i < n; i++ {
		if e.detected[i] == 0 || e.alicBases[i] != e.bobBases[i] {
			continue
		}
		if Basis(e.alicBases[i]) == KeyBasis {
			if e.guess[i] >= 0 {
				e.stats.KeyBitsAttacked++
			}
			continue
		}
		if j >= len(alice) {
			return
		}
		if e.guess[i] >= 0 {
			e.stats.TestBitsAttacked++
			if uint8(e.guess[i]) == alice[j] {
				e.stats.TestBitsGuessed++
			}
		}
		j++
	}
}
