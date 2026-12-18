package qkd

import (
	"fmt"
	"math"
)

// This file implements the Cascade error-correction protocol.
//
// After sifting, Alice's and Bob's bits are almost the same, but a few bits
// differ because of noise. Cascade fixes Bob's bits so they match Alice's:
//
//  1. Bob splits the bits into blocks and asks Alice for the parity
//     (the XOR of all bits) of each block.
//  2. If a block's parity is different, the block has an odd number of
//     errors. Bob finds one error with a binary search (asking for the parity
//     of half the block each time) and flips it.
//  3. This is repeated in several passes. Each pass shuffles the bits and
//     uses bigger blocks (up to a limit). When a bit is fixed, blocks from
//     other passes that contain it are checked again ("the cascade").
//
// Every parity Alice reveals is public, so it leaks one bit of information
// to a possible spy. Both sides count these leaked bits so the final key can
// be shortened to remove that information (privacy amplification).

const (
	// cascadePasses is the number of passes. 8 passes with a block size
	// limit of n/4 left no errors in thousands of simulated runs, while
	// revealing only slightly more bits than the classic 4 passes.
	cascadePasses = 8
	// cascadeMaxDiv limits the block size to n/cascadeMaxDiv, so every pass
	// has several blocks.
	cascadeMaxDiv = 4
)

func parityOf(bits []uint8, set []int) uint8 {
	var p uint8
	for _, i := range set {
		p ^= bits[i]
	}
	return p
}

// initialBlockSize picks the first-pass block size from the error rate.
func initialBlockSize(qber float64, n int) int {
	if qber < 0.01 {
		qber = 0.01
	}
	k := int(math.Ceil(0.73 / qber))
	if k < 4 {
		k = 4
	}
	if k > n {
		k = n
	}
	if k < 1 {
		k = 1
	}
	return k
}

// cascadeServe is run by Alice. It answers Bob's parity questions until Bob
// says he is done, and returns how many parity bits were revealed.
func cascadeServe(w *wire, bits []uint8) (leaked int, err error) {
	for {
		m, err := w.recv()
		if err != nil {
			return leaked, err
		}
		switch m.Type {
		case msgECDone:
			return leaked, nil
		case msgParity:
			reply := make([]uint8, len(m.Sets))
			for i, set := range m.Sets {
				for _, idx := range set {
					if idx < 0 || idx >= len(bits) {
						return leaked, fmt.Errorf("protocol error: parity index %d out of range", idx)
					}
				}
				reply[i] = parityOf(bits, set)
			}
			leaked += len(m.Sets)
			if err := w.send(message{Type: msgParityReply, Bits: reply}); err != nil {
				return leaked, err
			}
		default:
			return leaked, fmt.Errorf("protocol error: unexpected %q message during error correction", m.Type)
		}
	}
}

type cascadePass struct {
	blocks      [][]int // positions in each block
	blockOf     []int   // position -> block number
	aliceParity []uint8 // Alice's parity for each block
}

// cascade is Bob's side of error correction.
type cascade struct {
	w         *wire
	bits      []uint8 // Bob's bits, corrected in place
	passes    []cascadePass
	leaked    int
	corrected int
}

// cascadeCorrect is run by Bob. It changes bits in place so they match
// Alice's, and returns the number of fixed bits and leaked parity bits.
func cascadeCorrect(w *wire, bits []uint8, qber float64) (corrected, leaked int, err error) {
	c := &cascade{w: w, bits: bits}
	if err := c.run(qber); err != nil {
		return c.corrected, c.leaked, err
	}
	if err := w.send(message{Type: msgECDone}); err != nil {
		return c.corrected, c.leaked, err
	}
	return c.corrected, c.leaked, nil
}

func (c *cascade) ask(sets [][]int) ([]uint8, error) {
	if err := c.w.send(message{Type: msgParity, Sets: sets}); err != nil {
		return nil, err
	}
	m, err := c.w.expect(msgParityReply)
	if err != nil {
		return nil, err
	}
	if len(m.Bits) != len(sets) {
		return nil, fmt.Errorf("protocol error: asked %d parities, got %d", len(sets), len(m.Bits))
	}
	c.leaked += len(sets)
	return m.Bits, nil
}

// binarySearch finds one wrong bit in a block known to have an odd number of
// errors.
func (c *cascade) binarySearch(block []int) (int, error) {
	for len(block) > 1 {
		half := block[:len(block)/2]
		p, err := c.ask([][]int{half})
		if err != nil {
			return 0, err
		}
		if parityOf(c.bits, half) != p[0] {
			block = half
		} else {
			block = block[len(block)/2:]
		}
	}
	return block[0], nil
}

type blockRef struct{ pass, block int }

func (c *cascade) run(qber float64) error {
	n := len(c.bits)
	if n == 0 {
		return nil
	}
	k := initialBlockSize(qber, n)
	for pass := 0; pass < cascadePasses; pass++ {
		order := make([]int, n)
		if pass == 0 {
			for i := range order {
				order[i] = i
			}
		} else {
			order = randomPerm(n)
		}

		p := cascadePass{blockOf: make([]int, n)}
		for start := 0; start < n; start += k {
			end := min(start+k, n)
			block := append([]int(nil), order[start:end]...)
			for _, idx := range block {
				p.blockOf[idx] = len(p.blocks)
			}
			p.blocks = append(p.blocks, block)
		}
		parities, err := c.ask(p.blocks)
		if err != nil {
			return err
		}
		p.aliceParity = parities
		c.passes = append(c.passes, p)

		var queue []blockRef
		for b := range p.blocks {
			queue = append(queue, blockRef{pass, b})
		}
		for len(queue) > 0 {
			ref := queue[0]
			queue = queue[1:]
			pp := c.passes[ref.pass]
			block := pp.blocks[ref.block]
			if parityOf(c.bits, block) == pp.aliceParity[ref.block] {
				continue
			}
			idx, err := c.binarySearch(block)
			if err != nil {
				return err
			}
			c.bits[idx] ^= 1
			c.corrected++
			// Fixing this bit changes the parity of the blocks that contain
			// it in every pass; recheck them.
			for q := range c.passes {
				if q != ref.pass {
					queue = append(queue, blockRef{q, c.passes[q].blockOf[idx]})
				}
			}
		}

		k *= 2
		if lim := max(n/cascadeMaxDiv, 1); k > lim {
			k = lim
		}
	}
	return nil
}
