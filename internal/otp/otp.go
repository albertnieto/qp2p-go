// Package otp provides information-theoretically secure messaging from a
// shared secret key: one-time-pad encryption plus Wegman–Carter
// authentication.
//
// Each direction gets its own half of the key material, so the two peers never
// use the same pad bytes. For every message the sender uses len(message) pad
// bytes to encrypt and 16 fresh bytes (s) to mask the authentication tag. The
// polynomial hash point (r) is fixed per direction, which is allowed in the
// Wegman–Carter construction because every tag is masked by fresh s.
package otp

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/albertnieto/qp2p-go/internal/uhash"
)

// ErrExhausted means there is not enough key material left for the message.
var ErrExhausted = errors.New("otp: key material exhausted (run a new key exchange)")

// ErrAuth means a message failed authentication.
var ErrAuth = errors.New("otp: message failed authentication")

// Overhead is the key material used per message on top of the message length.
const Overhead = uhash.TagSize

// MinMaterial is the smallest amount of key material NewChannel accepts.
const MinMaterial = 2 * (uhash.TagSize + Overhead + 1)

type stream struct {
	r   []byte
	pad []byte
}

func (s *stream) take(n int) ([]byte, error) {
	if n > len(s.pad) {
		return nil, ErrExhausted
	}
	out := s.pad[:n]
	s.pad = s.pad[n:]
	return out, nil
}

// Channel encrypts and authenticates messages in one direction and decrypts
// and verifies messages in the other. It is not safe for concurrent use of
// the same direction; Seal and Open may run concurrently with each other.
type Channel struct {
	send, recv *stream
	sendSeq    uint64
	recvSeq    uint64
}

// NewChannel splits material into two halves: the initiator sends with the
// first half and receives with the second; the other peer does the opposite.
// The material must not be used for anything else.
func NewChannel(material []byte, initiator bool) (*Channel, error) {
	if len(material) < MinMaterial {
		return nil, fmt.Errorf("otp: need at least %d bytes of key material, got %d", MinMaterial, len(material))
	}
	half := len(material) / 2
	a := &stream{r: material[:uhash.TagSize], pad: material[uhash.TagSize:half]}
	b := &stream{r: material[half : half+uhash.TagSize], pad: material[half+uhash.TagSize : 2*half]}
	if initiator {
		return &Channel{send: a, recv: b}, nil
	}
	return &Channel{send: b, recv: a}, nil
}

// SendCapacity returns how many plaintext bytes can still be sent in one
// message.
func (c *Channel) SendCapacity() int { return max(len(c.send.pad)-Overhead, 0) }

func authData(seq uint64, ct []byte) []byte {
	msg := make([]byte, 8+len(ct))
	binary.BigEndian.PutUint64(msg, seq)
	copy(msg[8:], ct)
	return msg
}

// Seal encrypts and authenticates plaintext. It returns the sequence number,
// ciphertext and tag that the receiver needs.
func (c *Channel) Seal(plaintext []byte) (seq uint64, ct, tag []byte, err error) {
	if len(plaintext)+Overhead > len(c.send.pad) {
		return 0, nil, nil, ErrExhausted
	}
	pad, _ := c.send.take(len(plaintext))
	s, _ := c.send.take(uhash.TagSize)
	ct = make([]byte, len(plaintext))
	for i := range plaintext {
		ct[i] = plaintext[i] ^ pad[i]
	}
	c.sendSeq++
	return c.sendSeq, ct, uhash.Tag(c.send.r, s, authData(c.sendSeq, ct)), nil
}

// Open verifies and decrypts a message. Messages must arrive in order. The
// pad bytes are consumed even when verification fails, so both sides stay in
// step after an attacker's modification of a message's content.
func (c *Channel) Open(seq uint64, ct, tag []byte) ([]byte, error) {
	if seq != c.recvSeq+1 {
		return nil, fmt.Errorf("otp: message out of order: got #%d, expected #%d", seq, c.recvSeq+1)
	}
	pad, err := c.recv.take(len(ct))
	if err != nil {
		return nil, err
	}
	s, err := c.recv.take(uhash.TagSize)
	if err != nil {
		return nil, err
	}
	c.recvSeq = seq
	if !uhash.Verify(c.recv.r, s, authData(seq, ct), tag) {
		return nil, ErrAuth
	}
	pt := make([]byte, len(ct))
	for i := range ct {
		pt[i] = ct[i] ^ pad[i]
	}
	return pt, nil
}
