// Package bitutil converts between bit slices (one bit per byte, values 0
// or 1) and packed byte slices (eight bits per byte, most significant bit
// first).
package bitutil

import "fmt"

// Pack packs bits into bytes, most significant bit first. The last byte is
// padded with zero bits.
func Pack(bits []uint8) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i, b := range bits {
		out[i/8] |= (b & 1) << (7 - i%8)
	}
	return out
}

// Unpack is the inverse of Pack. It returns an error if data does not have
// exactly the length Pack would produce for n bits, or if a padding bit is set.
func Unpack(data []byte, n int) ([]uint8, error) {
	if n < 0 || len(data) != (n+7)/8 {
		return nil, fmt.Errorf("bitutil: %d bytes cannot hold exactly %d bits", len(data), n)
	}
	out := make([]uint8, n)
	for i := range out {
		out[i] = (data[i/8] >> (7 - i%8)) & 1
	}
	for i := n; i < len(data)*8; i++ {
		if (data[i/8]>>(7-i%8))&1 != 0 {
			return nil, fmt.Errorf("bitutil: padding bit %d is set", i)
		}
	}
	return out, nil
}

// Bytes converts a bit slice whose length is a multiple of 8 into bytes.
func Bytes(bits []uint8) []byte {
	if len(bits)%8 != 0 {
		panic("bitutil.Bytes: length is not a multiple of 8")
	}
	return Pack(bits)
}
