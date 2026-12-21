package qkd

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// ProtocolVersion is sent in the hello message. Peers with different versions
// refuse to talk.
const ProtocolVersion = 4

// MaxMessageSize is the largest classical message (one JSON line) accepted
// from a peer.
const MaxMessageSize = 64 << 20

// quantumLimit is the largest message accepted on the quantum channel for a
// given maximum number of pulses: 4 bytes per pulse in base64 plus slack.
func quantumLimit(maxPulses int) int { return 6*maxPulses + 1<<20 }

// Message types.
const (
	msgHello       = "hello"        // version and settings
	msgReady       = "ready"        // Alice -> Bob: hello accepted, photons follow
	msgPhotons     = "photons"      // quantum channel: Alice -> Bob
	msgDetect      = "detect"       // Bob -> Alice: which slots clicked + Bob's bases
	msgBases       = "bases"        // Alice -> Bob: Alice's bases
	msgTest        = "test"         // both: bits at the test-basis positions
	msgDecision    = "decision"     // Alice -> Bob: error rate is acceptable, continue
	msgECPass      = "ec_pass"      // Bob -> Alice: start a Cascade pass
	msgParity      = "parity"       // Bob -> Alice: ask for parities of ranges
	msgParityReply = "parity_reply" // Alice -> Bob: the parities
	msgECDone      = "ec_done"      // Bob -> Alice: error correction finished
	msgVerify      = "verify"       // Alice -> Bob: universal hash of Alice's key
	msgVerifyReply = "verify_reply" // Bob -> Alice: whether it matches
	msgPA          = "pa"           // Alice -> Bob: privacy amplification seed and length
	msgAuth        = "auth"         // both: Wegman–Carter tag of the transcript
	msgAuthOK      = "auth_ok"      // Alice -> Bob: Bob's tag was valid
	msgChat        = "chat"         // encrypted application message
	msgAbort       = "abort"        // the sender stopped with an error
)

// message is the single envelope used for every message. Only the fields
// needed for a given type are filled in. Bit strings are packed (8 per byte)
// and base64-encoded by encoding/json.
type message struct {
	Type string `json:"type"`

	// hello
	Version int       `json:"version,omitempty"`
	Auth    bool      `json:"auth,omitempty"`
	PSKID   string    `json:"psk_id,omitempty"`
	PSKPos  uint64    `json:"psk_pos,omitempty"`
	MaxQBER float64   `json:"max_qber,omitempty"`
	EpsSec  float64   `json:"eps_sec,omitempty"`
	EpsCor  float64   `json:"eps_cor,omitempty"`
	Cipher  string    `json:"cipher,omitempty"`
	Source  string    `json:"source,omitempty"`
	Mu      []float64 `json:"mu,omitempty"`
	PInt    []float64 `json:"p_int,omitempty"`
	Bound   string    `json:"bound,omitempty"`
	// KeyBlock and TestBlock are the fixed sample sizes (0 = use everything).
	KeyBlock  int `json:"key_block,omitempty"`
	TestBlock int `json:"test_block,omitempty"`
	// Fixed holds the fixed-length settings ("" = length from the statistics).
	Fixed string `json:"fixed,omitempty"`
	// KeySel and TestSel mark which sifted positions Alice put into the
	// samples (one bit per sifted slot).
	KeySel  []byte `json:"key_sel,omitempty"`
	TestSel []byte `json:"test_sel,omitempty"`
	Pulses  []byte `json:"pulses,omitempty"` // 4 bytes per pulse: photon number, angle
	// Fiber is simulation metadata: the fiber the pulses cross. The receiver
	// applies it (so a spy standing at Alice's end can replace it).
	Fiber       *ChannelOptions `json:"fiber,omitempty"`
	Intensities []byte          `json:"intensities,omitempty"` // one byte per detected slot
	Count       int             `json:"count,omitempty"`       // number of items in a packed field
	Detected    []byte          `json:"detected,omitempty"`
	Bases       []byte          `json:"bases,omitempty"`
	Bits        []byte          `json:"bits,omitempty"`
	Seed        []byte          `json:"seed,omitempty"`
	Hash        []byte          `json:"hash,omitempty"`
	K           int             `json:"k,omitempty"`
	Ranges      [][4]int        `json:"ranges,omitempty"`
	Length      int             `json:"length,omitempty"`
	OK          bool            `json:"ok,omitempty"`
	Tag         []byte          `json:"tag,omitempty"`

	// chat
	Seq        uint64 `json:"seq,omitempty"`
	Nonce      []byte `json:"nonce,omitempty"`
	Ciphertext []byte `json:"ciphertext,omitempty"`

	// abort
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// Errors that can end a key exchange. Both peers return the same error when
// one side stops for one of these reasons.
var (
	// ErrEavesdropperDetected means the error rate was above the tolerance:
	// someone may be listening on the quantum channel. No key is created.
	ErrEavesdropperDetected = errors.New("error rate above tolerance: possible eavesdropper, key discarded")
	// ErrKeyMismatch means the keys were still different after error correction.
	ErrKeyMismatch = errors.New("keys do not match after error correction")
	// ErrNotEnoughKey means too few secret bits were left to build a key.
	ErrNotEnoughKey = errors.New("not enough secret bits for a key (send more photons)")
	// ErrAuthFailed means the classical messages were changed in transit.
	ErrAuthFailed = errors.New("authentication failed: the classical channel was tampered with (or the pre-shared keys differ)")
	// ErrIncompatible means the peers use different versions or settings.
	ErrIncompatible = errors.New("peers are not compatible")
	// ErrDetectorMismatch means Bob's detection rate depends on his basis, which
	// the security proof forbids (a faulty or attacked detector).
	ErrDetectorMismatch = errors.New("detection rate depends on the measurement basis: detector assumption violated")
	// ErrProtocol means the peer sent an invalid message.
	ErrProtocol = errors.New("protocol error")
)

var abortCodes = map[string]error{
	"eavesdropper":   ErrEavesdropperDetected,
	"key_mismatch":   ErrKeyMismatch,
	"not_enough_key": ErrNotEnoughKey,
	"auth_failed":    ErrAuthFailed,
	"incompatible":   ErrIncompatible,
	"detector":       ErrDetectorMismatch,
	"protocol":       ErrProtocol,
}

func codeOf(err error) string {
	for code, e := range abortCodes {
		if errors.Is(err, e) {
			return code
		}
	}
	return "other"
}

// PeerAbortError is returned when the other peer stopped the protocol.
type PeerAbortError struct {
	Code   string
	Reason string
}

func (e *PeerAbortError) Error() string { return "peer stopped: " + e.Reason }

// Unwrap lets errors.Is match the sentinel errors above.
func (e *PeerAbortError) Unwrap() error { return abortCodes[e.Code] }

// informedError marks an error the peer already knows about, so no abort
// message is sent for it.
type informedError struct{ error }

func (e informedError) Unwrap() error { return e.error }

func informed(err error) error { return informedError{err} }

func protocolErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProtocol, fmt.Sprintf(format, args...))
}

type deadliner interface {
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

// wire sends and receives JSON messages, one per line. It keeps a single
// buffered reader for the whole connection so no data is lost between reads,
// rejects lines longer than MaxMessageSize, applies a timeout to every read
// and write, and can record a transcript of everything sent and received.
type wire struct {
	conn    io.ReadWriter
	r       *bufio.Reader
	timeout time.Duration
	self    Role

	sendMu sync.Mutex

	tmu        sync.Mutex
	recording  bool
	limit      int // longest accepted line (0 = MaxMessageSize)
	transcript bytes.Buffer
}

func newWire(conn io.ReadWriter, self Role, timeout time.Duration) *wire {
	return &wire{conn: conn, r: bufio.NewReaderSize(conn, 64<<10), self: self, timeout: timeout}
}

func (w *wire) setDeadline(read bool) {
	d, ok := w.conn.(deadliner)
	if !ok {
		return
	}
	var t time.Time
	if w.timeout > 0 {
		t = time.Now().Add(w.timeout)
	}
	if read {
		d.SetReadDeadline(t)
	} else {
		d.SetWriteDeadline(t)
	}
}

// record appends one entry (sender, length, bytes) to the transcript.
func (w *wire) record(sender Role, data []byte) {
	w.tmu.Lock()
	defer w.tmu.Unlock()
	if !w.recording {
		return
	}
	var hdr [9]byte
	hdr[0] = byte(sender)
	binary.BigEndian.PutUint64(hdr[1:], uint64(len(data)))
	w.transcript.Write(hdr[:])
	w.transcript.Write(data)
}

// snapshot returns a copy of the transcript so far.
func (w *wire) snapshot() []byte {
	w.tmu.Lock()
	defer w.tmu.Unlock()
	return append([]byte(nil), w.transcript.Bytes()...)
}

func (w *wire) startRecording() {
	w.tmu.Lock()
	w.recording = true
	w.tmu.Unlock()
}

func (w *wire) stopRecording() {
	w.tmu.Lock()
	w.recording = false
	w.transcript = bytes.Buffer{}
	w.tmu.Unlock()
}

func (w *wire) send(m message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	w.record(w.self, data)
	w.setDeadline(false)
	_, err = w.conn.Write(append(data, '\n'))
	return err
}

// readLine reads one line (without the newline), at most MaxMessageSize bytes.
func (w *wire) readLine() ([]byte, error) {
	var line []byte
	for {
		chunk, err := w.r.ReadSlice('\n')
		limit := w.limit
		if limit == 0 {
			limit = MaxMessageSize
		}
		if len(line)+len(chunk) > limit+1 {
			return nil, protocolErrorf("message larger than %d bytes", limit)
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

func (w *wire) recv() (message, error) {
	var m message
	w.setDeadline(true)
	line, err := w.readLine()
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(line, &m); err != nil {
		return m, protocolErrorf("invalid message: %v", err)
	}
	if m.Type == msgAbort {
		return m, informed(&PeerAbortError{Code: m.Code, Reason: m.Error})
	}
	w.record(w.self.peer(), line)
	return m, nil
}

// expect reads the next message and checks that it has the wanted type.
func (w *wire) expect(typ string) (message, error) {
	m, err := w.recv()
	if err != nil {
		return m, err
	}
	if m.Type != typ {
		return m, protocolErrorf("expected %q message, got %q", typ, m.Type)
	}
	return m, nil
}

// abort tells the peer that we stopped because of err (best effort, never
// waits more than a second). It does nothing if the peer already knows.
func (w *wire) abort(err error) {
	var ie informedError
	if err == nil || errors.As(err, &ie) {
		return
	}
	if d, ok := w.conn.(deadliner); ok {
		d.SetWriteDeadline(time.Now().Add(time.Second))
	}
	data, _ := json.Marshal(message{Type: msgAbort, Code: codeOf(err), Error: err.Error()})
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	w.conn.Write(append(data, '\n'))
}
