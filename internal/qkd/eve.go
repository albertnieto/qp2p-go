package qkd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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
	// AttackPNS is the photon-number-splitting attack against a weak laser.
	// Whenever a pulse holds two or more photons, Eve keeps one, sends the rest
	// to Bob, and measures her photon in the right basis after Alice announces
	// it. Pulses with one photon are blocked, and the fiber loss they would have
	// suffered is replaced by Eve's own lossless line, so Bob still sees the
	// detection rate he expects. She causes no errors at all. Against a source
	// that sends exactly one photon per pulse she can do nothing.
	AttackPNS Attack = "pns"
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
	case AttackNone, AttackIntercept, AttackBreidbart, AttackPNS:
	default:
		return fmt.Errorf("unknown attack %q (use none, intercept, breidbart or pns)", c.Attack)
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

	mu                    sync.Mutex
	stats                 EveStats
	guess                 []int8  // per slot: Eve's guess of Alice's bit, -1 if not attacked
	kept                  []int32 // PNS: angle of the photon Eve kept per slot, -1 if none
	helloMu               []float64
	helloP                []float64
	bobBases              []uint8
	detected              []uint8
	alicBases             []uint8
	selKeyRaw, selTestRaw []byte
	keySel                []uint8 // Alice's sample masks over the sifted slots (nil = all)
	testSel               []uint8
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

// attack applies the configured attack to the pulses and records what Eve
// knows. fiber is the channel Alice announced; for the PNS attack Eve takes
// over the loss (see AttackPNS) and the returned channel is the one Bob should
// apply.
func (e *Eve) attack(ps []Pulse, fiber ChannelOptions) ([]Pulse, ChannelOptions) {
	out := make([]Pulse, len(ps))
	guess := make([]int8, len(ps))
	kept := make([]int32, len(ps))
	attacked := 0
	pns := e.cfg.Attack == AttackPNS
	sendProb := 1.0
	if pns {
		sendProb = e.pnsForwardProb(fiber)
		fiber.DistanceKm, fiber.AttenuationDBPerKm = 0, 0 // Eve's line has no loss
	}
	for i, p := range ps {
		out[i], guess[i], kept[i] = p, -1, -1
		if p.N == 0 || e.cfg.Attack == AttackNone {
			continue
		}
		if pns {
			if p.N >= 2 {
				attacked++
				kept[i] = int32(p.Angle)
				if bernoulli(sendProb) {
					out[i].N = p.N - 1
				} else {
					out[i].N = 0
				}
			} else {
				out[i].N = 0
			}
			continue
		}
		if e.cfg.Fraction < 1 && !bernoulli(e.cfg.Fraction) {
			continue
		}
		attacked++
		switch e.cfg.Attack {
		case AttackIntercept:
			b := Basis(randomBit())
			bit := Measure(p, b)
			q := Prepare(bit, b)
			out[i], guess[i] = Pulse{N: p.N, Angle: q.Angle}, int8(bit)
		case AttackBreidbart:
			bit := MeasureAt(p, 2250)
			out[i], guess[i] = Pulse{N: p.N, Angle: uint16(2250 + int(bit)*9000)}, int8(bit)
		}
	}
	e.mu.Lock()
	e.guess, e.kept = guess, kept
	e.stats.Photons = len(ps)
	e.stats.Attacked = attacked
	e.mu.Unlock()
	return out, fiber
}

// pnsForwardProb is the share of multi-photon pulses Eve passes on so that
// Bob's detection rate equals what the fiber alone would give for the
// strongest intensity. Eve cannot tell the intensities apart.
func (e *Eve) pnsForwardProb(fiber ChannelOptions) float64 {
	e.mu.Lock()
	mu, p := e.helloMu, e.helloP
	e.mu.Unlock()
	m := 0.5
	if len(mu) > 0 && len(p) > 0 {
		// average intensity over the announced mix
		m = 0
		for i := range mu {
			if i < len(p) {
				m += mu[i] * p[i]
			}
		}
	}
	if m <= 0 {
		return 1
	}
	target := 1 - math.Exp(-fiber.Transmittance()*m)
	multi := 1 - math.Exp(-m)*(1+m)
	if multi <= 0 || target >= multi {
		return 1
	}
	return target / multi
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
	pipe := func(from, to net.Conn, limit int, fn func([]byte) []byte) {
		defer wg.Done()
		r := newWire(from, 0, 0)
		r.limit = limit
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
	go pipe(aQ, bQ, quantumLimit(DefaultMaxPhotons), e.quantumHook)
	go pipe(bQ, aQ, 0, nil)
	go pipe(aC, bC, 0, e.aliceHook)
	go pipe(bC, aC, 0, e.bobHook)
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
	ps, err := decodePulses(m.Pulses, m.Count)
	if err != nil {
		return line
	}
	var fiber ChannelOptions
	if m.Fiber != nil {
		fiber = *m.Fiber
	}
	out, newFiber := e.attack(ps, fiber)
	m.Pulses = encodePulses(out)
	if m.Fiber != nil {
		m.Fiber = &newFiber
	}
	res, _ := json.Marshal(m)
	logger.Info.Printf("[Eve] attacked %d of %d pulses (%s)", e.Stats().Attacked, len(ps), e.cfg.Attack)
	return res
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
	case msgHello:
		e.helloMu, e.helloP = m.Mu, m.PInt
	case msgBases:
		if b, err := bitutil.Unpack(m.Bases, m.Count); err == nil {
			e.alicBases = b
			e.keySel, e.testSel = nil, nil
			e.selKeyRaw, e.selTestRaw = m.KeySel, m.TestSel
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
	// PNS: Eve measures the photons she kept, now that the bases are public.
	for i := 0; i < n && len(e.kept) == n; i++ {
		if e.kept[i] >= 0 {
			e.guess[i] = int8(Measure(Pulse{N: 1, Angle: uint16(e.kept[i])}, Basis(e.alicBases[i])))
		}
	}
	nk, nt := 0, 0
	for i := 0; i < n; i++ {
		if e.detected[i] == 1 && e.alicBases[i] == e.bobBases[i] {
			if Basis(e.alicBases[i]) == KeyBasis {
				nk++
			} else {
				nt++
			}
		}
	}
	var keySel, testSel []uint8
	if len(e.selKeyRaw) > 0 || len(e.selTestRaw) > 0 {
		var err1, err2 error
		keySel, err1 = bitutil.Unpack(e.selKeyRaw, nk)
		testSel, err2 = bitutil.Unpack(e.selTestRaw, nt)
		if err1 != nil || err2 != nil {
			return
		}
	}
	j, ki, ti := 0, 0, 0
	for i := 0; i < n; i++ {
		if e.detected[i] == 0 || e.alicBases[i] != e.bobBases[i] {
			continue
		}
		if Basis(e.alicBases[i]) == KeyBasis {
			sel := keySel == nil || keySel[ki] == 1
			ki++
			if sel && e.guess[i] >= 0 {
				e.stats.KeyBitsAttacked++
			}
			continue
		}
		sel := testSel == nil || testSel[ti] == 1
		ti++
		if !sel {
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
