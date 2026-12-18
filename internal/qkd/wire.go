package qkd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Message types sent over the channels.
const (
	msgPhotons     = "photons"      // quantum channel: Alice -> Bob
	msgBases       = "bases"        // Bob -> Alice: the bases Bob measured in
	msgSift        = "sift"         // Alice -> Bob: which positions to keep
	msgSample      = "sample"       // Alice -> Bob: sample positions + Alice's bits
	msgSampleBits  = "sample_bits"  // Bob -> Alice: Bob's bits at the sample positions
	msgQBERResult  = "qber_result"  // Alice -> Bob: error rate and whether to continue
	msgParity      = "parity"       // Bob -> Alice: ask for parities (error correction)
	msgParityReply = "parity_reply" // Alice -> Bob: the parities
	msgECDone      = "ec_done"      // Bob -> Alice: error correction finished
	msgVerify      = "verify"       // Alice -> Bob: short hash of Alice's key
	msgVerifyReply = "verify_reply" // Bob -> Alice: whether the hashes match
	msgChat        = "chat"         // encrypted chat message
	msgAbort       = "abort"        // the other side stopped with an error
)

// message is the single envelope used for every message. Only the fields
// needed for a given type are filled in.
type message struct {
	Type       string   `json:"type"`
	Photons    []Photon `json:"photons,omitempty"`
	Bases      []Basis  `json:"bases,omitempty"`
	Keep       []bool   `json:"keep,omitempty"`
	Indices    []int    `json:"indices,omitempty"`
	Bits       []uint8  `json:"bits,omitempty"`
	Sets       [][]int  `json:"sets,omitempty"`
	QBER       float64  `json:"qber,omitempty"`
	OK         bool     `json:"ok,omitempty"`
	Hash       []byte   `json:"hash,omitempty"`
	Seq        uint64   `json:"seq,omitempty"`
	Nonce      []byte   `json:"nonce,omitempty"`
	Ciphertext []byte   `json:"ciphertext,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// PeerAbortError is returned when the other peer stopped the protocol.
type PeerAbortError struct{ Reason string }

func (e *PeerAbortError) Error() string { return "peer aborted: " + e.Reason }

// wire sends and receives JSON messages (one per line) over a connection.
// It keeps a single decoder for the whole life of the connection so no
// buffered data is ever lost between reads.
type wire struct {
	mu  sync.Mutex
	rw  io.ReadWriter
	enc *json.Encoder
	dec *json.Decoder
}

func newWire(rw io.ReadWriter) *wire {
	return &wire{rw: rw, enc: json.NewEncoder(rw), dec: json.NewDecoder(rw)}
}

func (w *wire) send(m message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enc.Encode(m)
}

func (w *wire) recv() (message, error) {
	var m message
	if err := w.dec.Decode(&m); err != nil {
		return m, err
	}
	if m.Type == msgAbort {
		return m, &PeerAbortError{Reason: m.Error}
	}
	return m, nil
}

// expect reads the next message and checks that it has the wanted type.
func (w *wire) expect(typ string) (message, error) {
	m, err := w.recv()
	if err != nil {
		return m, err
	}
	if m.Type != typ {
		return m, fmt.Errorf("protocol error: expected %q message, got %q", typ, m.Type)
	}
	return m, nil
}

// abort tells the peer that we stopped because of err (best effort).
//
// It is skipped when the peer already knows (it sent the abort, or the error
// was decided together, like a too-high error rate). It never waits more than
// a second, so a peer that is not reading cannot block us.
func (w *wire) abort(err error) {
	var pa *PeerAbortError
	if err == nil || errors.As(err, &pa) ||
		errors.Is(err, ErrEavesdropperDetected) ||
		errors.Is(err, ErrKeyMismatch) ||
		errors.Is(err, ErrNotEnoughKey) {
		return
	}
	if d, ok := w.rw.(interface{ SetWriteDeadline(time.Time) error }); ok {
		d.SetWriteDeadline(time.Now().Add(time.Second))
		defer d.SetWriteDeadline(time.Time{})
	}
	_ = w.send(message{Type: msgAbort, Error: err.Error()})
}
