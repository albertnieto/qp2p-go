package qkd

import (
	"math"

	"github.com/albertnieto/qp2p-go/internal/bitutil"
)

// This file implements the Cascade error-correction protocol
// (Brassard & Salvail, EUROCRYPT 1993).
//
// After sifting, Alice's and Bob's key bits are almost the same, but a few
// differ because of noise. Cascade fixes Bob's bits so they match Alice's:
//
//  1. In each pass, the bits are shuffled with a public random permutation
//     and split into blocks. Bob asks Alice for the parity (XOR) of each block.
//  2. A block whose parity differs has an odd number of errors. Bob finds one
//     wrong bit with a binary search (asking for parities of half blocks) and
//     flips it. Every bit found this way really is wrong.
//  3. Flipping a bit changes the parity of the blocks containing it in all
//     earlier passes, which can reveal more errors there ("the cascade").
//     Bob keeps searching until every block of every pass so far matches.
//
// Bob searches all mismatched blocks at the same time, so a pass needs only
// about log2(block size) round trips per round.
//
// Every parity Alice reveals is public. Both sides count these bits; the count
// is leak_EC in the key-length formula.

// ecBudget is the number of parity bits that error correction may reveal. It
// is computed from public data only (the number of key bits n, the number of
// test bits kTest and the error rate qber seen on them) before error
// correction starts, and the key length is computed with this number, not with
// the number of bits actually revealed. Alice refuses to answer more parities
// than the budget, so the budget is a real limit and the proof never needs the
// data-dependent leak. If the budget is too small for an unlucky run, the
// session stops (no key); it can never make the key unsafe.
//
// The budget is the cost of the first parity of every block in every pass
// (known exactly from n and the starting block size), plus, for each error,
// log2(starting block size) + 1 bits for the binary searches, for the number of
// errors up to 4 standard errors above the observed rate (and at least the
// "rule of three" 3/kTest). Measured costs are about log2(k0) + 0.4 per error
// at 0.1%–8% error rates, see TestEcBudgetHolds.
func ecBudget(n, kTest int, qber float64) int {
	if n <= 0 {
		return 0
	}
	kt := float64(max(kTest, 1))
	qHi := math.Min(0.5, qber+4*math.Sqrt(qber*(1-qber)/kt)+3/kt)
	k := initialBlockSize(qber, n)
	perError := math.Log2(float64(k)) + 1
	maxK := max(n/cascadeMaxDiv, 1)
	first := 0
	for pass, kp := 0, k; pass < cascadePasses; pass++ {
		first += (n + kp - 1) / kp
		kp = min(kp*2, maxK)
	}
	return first + int(math.Ceil(float64(n)*qHi*perError)) + 64
}

// cascadePasses: 8 passes with a block size limit of n/4 left no errors in
// thousands of simulated runs. It is a variable only so a test can break error
// correction on purpose. Security never depends on it: leftover errors are
// caught by the key check, and the revealed parities are counted in leak_EC.
var cascadePasses = 8

const (
	// cascadeMaxDiv limits the block size to n/cascadeMaxDiv so every pass
	// has several blocks.
	cascadeMaxDiv = 4
)

// layout is one Cascade pass: a permutation split into blocks of size k.
type layout struct {
	order   []int
	k       int
	blockOf []int
	alice   []uint8 // Alice's parity of each block (Bob only)
}

func newLayout(n, k int, seed []byte) layout {
	var order []int
	if len(seed) == 0 {
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
	} else {
		var s [32]byte
		copy(s[:], seed)
		order = seededPerm(n, s)
	}
	l := layout{order: order, k: k, blockOf: make([]int, n)}
	for pos, idx := range order {
		l.blockOf[idx] = pos / k
	}
	return l
}

func (l layout) numBlocks() int { return (len(l.order) + l.k - 1) / l.k }

func (l layout) block(b int) []int {
	start := b * l.k
	return l.order[start:min(start+l.k, len(l.order))]
}

func parityOf(bits []uint8, idx []int) uint8 {
	var p uint8
	for _, i := range idx {
		p ^= bits[i]
	}
	return p
}

// initialBlockSize picks the first-pass block size from the error rate.
func initialBlockSize(qber float64, n int) int {
	if qber < 0.01 {
		qber = 0.01
	}
	return max(min(int(math.Ceil(0.73/qber)), n), 1)
}

// cascadeServe is run by Alice. It answers Bob's parity questions until Bob
// says he is done, and returns how many parity bits were revealed. It stops
// with an error if Bob asks for more than maxLeak bits (the budget, see
// ecBudget), without answering the request that would exceed it.
func cascadeServe(w *wire, bits []uint8, maxLeak int) (leaked int, err error) {
	n := len(bits)
	var passes []layout
	for {
		m, err := w.recv()
		if err != nil {
			return leaked, err
		}
		var reply []uint8
		switch m.Type {
		case msgECDone:
			return leaked, nil
		case msgECPass:
			if m.K < 1 || m.K > n || (len(m.Seed) != 0 && len(m.Seed) != 32) || len(passes) >= 64 {
				return leaked, protocolErrorf("invalid error-correction pass")
			}
			l := newLayout(n, m.K, m.Seed)
			passes = append(passes, l)
			for b := 0; b < l.numBlocks(); b++ {
				reply = append(reply, parityOf(bits, l.block(b)))
			}
		case msgParity:
			for _, r := range m.Ranges {
				p, b, start, end := r[0], r[1], r[2], r[3]
				if p < 0 || p >= len(passes) || b < 0 || b >= passes[p].numBlocks() {
					return leaked, protocolErrorf("invalid parity request")
				}
				blk := passes[p].block(b)
				if start < 0 || start >= end || end > len(blk) {
					return leaked, protocolErrorf("invalid parity range")
				}
				reply = append(reply, parityOf(bits, blk[start:end]))
			}
		default:
			return leaked, protocolErrorf("unexpected %q message during error correction", m.Type)
		}
		if leaked+len(reply) > maxLeak {
			return leaked, protocolErrorf("error correction needs more than the budget of %d parity bits", maxLeak)
		}
		leaked += len(reply)
		if err := w.send(message{Type: msgParityReply, Count: len(reply), Bits: bitutil.Pack(reply)}); err != nil {
			return leaked, err
		}
	}
}

// cascade is Bob's side of error correction.
type cascade struct {
	w         *wire
	bits      []uint8 // Bob's bits, corrected in place
	passes    []layout
	leaked    int
	corrected int
	maxLeak   int // the budget; Bob stops asking beyond it
}

// cascadeCorrect is run by Bob. It changes bits in place so they match
// Alice's, and returns the number of fixed bits and revealed parity bits.
func cascadeCorrect(w *wire, bits []uint8, qber float64, maxLeak int) (corrected, leaked int, err error) {
	c := &cascade{w: w, bits: bits, maxLeak: maxLeak}
	err = c.run(qber)
	if err == nil {
		err = w.send(message{Type: msgECDone})
	}
	return c.corrected, c.leaked, err
}

func (c *cascade) reply(count int) ([]uint8, error) {
	m, err := c.w.expect(msgParityReply)
	if err != nil {
		return nil, err
	}
	if m.Count != count {
		return nil, protocolErrorf("asked %d parities, got %d", count, m.Count)
	}
	bits, err := bitutil.Unpack(m.Bits, count)
	if err != nil {
		return nil, protocolErrorf("%v", err)
	}
	c.leaked += count
	if c.leaked > c.maxLeak {
		return nil, protocolErrorf("error correction needs more than the budget of %d parity bits", c.maxLeak)
	}
	return bits, nil
}

type search struct {
	pass, block int
	lo, hi      int // current range inside the block
}

func (c *cascade) run(qber float64) error {
	n := len(c.bits)
	if n == 0 {
		return nil
	}
	k := initialBlockSize(qber, n)
	maxK := max(n/cascadeMaxDiv, 1)
	for pass := 0; pass < cascadePasses; pass++ {
		var seed []byte
		if pass > 0 {
			seed = randomBytes(32)
		}
		l := newLayout(n, k, seed)
		if err := c.w.send(message{Type: msgECPass, Seed: seed, K: k}); err != nil {
			return err
		}
		par, err := c.reply(l.numBlocks())
		if err != nil {
			return err
		}
		l.alice = par
		c.passes = append(c.passes, l)
		if err := c.fixAll(); err != nil {
			return err
		}
		k = min(k*2, maxK)
	}
	return nil
}

// fixAll repeats batched binary searches until every block of every pass
// has the same parity as Alice's.
func (c *cascade) fixAll() error {
	for {
		var active []search
		for p, l := range c.passes {
			for b := 0; b < l.numBlocks(); b++ {
				if parityOf(c.bits, l.block(b)) != l.alice[b] {
					active = append(active, search{p, b, 0, len(l.block(b))})
				}
			}
		}
		if len(active) == 0 {
			return nil
		}
		for {
			var ranges [][4]int
			var waiting []int
			for i, s := range active {
				if s.hi-s.lo > 1 {
					mid := (s.lo + s.hi) / 2
					ranges = append(ranges, [4]int{s.pass, s.block, s.lo, mid})
					waiting = append(waiting, i)
				}
			}
			if len(ranges) == 0 {
				break
			}
			if err := c.w.send(message{Type: msgParity, Ranges: ranges}); err != nil {
				return err
			}
			par, err := c.reply(len(ranges))
			if err != nil {
				return err
			}
			for j, i := range waiting {
				s := &active[i]
				mid := (s.lo + s.hi) / 2
				blk := c.passes[s.pass].block(s.block)
				if parityOf(c.bits, blk[s.lo:mid]) != par[j] {
					s.hi = mid
				} else {
					s.lo = mid
				}
			}
		}
		// Each search ended on a bit that differs from Alice's. Two searches
		// can end on the same bit, so flip each position only once.
		flipped := map[int]bool{}
		for _, s := range active {
			idx := c.passes[s.pass].block(s.block)[s.lo]
			if !flipped[idx] {
				flipped[idx] = true
				c.bits[idx] ^= 1
				c.corrected++
			}
		}
	}
}
