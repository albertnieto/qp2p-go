//go:build qkdrust

package qkdrs

/*
#cgo LDFLAGS: -lqkd_ffi -ldl -lm -lpthread
#include <stdlib.h>
#include "qkd.h"
*/
import "C"

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unsafe"
)

const maxFrame = 1 << 26

// Config mirrors the Rust Config type.
type Config struct {
	Source    string      `json:"source"` // "Single" or "Decoy"
	Security  Security    `json:"security"`
	Bound     string      `json:"bound"` // "Conservative", "Sharp" or "Paper"
	Decoy     DecoyParams `json:"decoy"`
	KeyBlock  int         `json:"key_block"`
	TestBlock int         `json:"test_block"`
	Fixed     *Fixed      `json:"fixed"`
}

// Security holds the security parameters.
type Security struct {
	MaxQBER float64 `json:"max_qber"`
	EpsSec  float64 `json:"eps_sec"`
	EpsCor  float64 `json:"eps_cor"`
}

// DecoyParams holds the intensities and the probabilities of the first two.
type DecoyParams struct {
	Mu [3]float64 `json:"mu"`
	P  [2]float64 `json:"p"`
}

// Fixed holds the values of fixed-length mode.
type Fixed struct {
	Leak          int     `json:"leak"`
	MinVacuum     int     `json:"min_vacuum"`
	MinSingle     int     `json:"min_single"`
	MinTestSingle int     `json:"min_test_single"`
	MaxTestError  float64 `json:"max_test_error"`
}

func base() Config {
	return Config{Source: "Single", Security: Security{0.05, 1e-10, 1e-15}, Bound: "Conservative",
		Decoy: DecoyParams{Mu: [3]float64{0.5, 0.1, 0}, P: [2]float64{0.5, 0.25}}}
}

// Single is the configuration for ideal single photons.
func Single() Config { return base() }

// Decoy is the configuration for decoy states.
func Decoy() Config {
	c := base()
	c.Source, c.Security.MaxQBER, c.KeyBlock, c.TestBlock = "Decoy", 0.11, 200000, 40000
	return c
}

// AliceData is what Alice sent, one byte per pulse. Bases: 0 key, 1 test.
// Intensities is nil for single photons.
type AliceData struct{ Bits, Bases, Intensities []byte }

// BobData is what Bob measured, one byte per time slot.
type BobData struct{ Detected, Bases, Bits []byte }

// Outcome is a finished session.
type Outcome struct {
	Key   []byte
	Stats struct {
		SecretBits int     `json:"secret_bits"`
		QBER       float64 `json:"qber"`
		PhaseError float64 `json:"phase_error"`
		Leaked     int     `json:"leaked"`
		Corrected  int     `json:"corrected"`
	}
}

// Party is one side of a session. It is not safe for concurrent use. Call
// Close when done.
type Party struct {
	p     *C.qkd_party
	alice bool
}

func take(b C.qkd_buf) []byte {
	if b.data == nil {
		return nil
	}
	out := C.GoBytes(unsafe.Pointer(b.data), C.int(b.len))
	C.qkd_buf_free(b)
	return out
}

func ptr(b []byte) *C.uint8_t {
	if len(b) == 0 {
		return nil
	}
	return (*C.uint8_t)(unsafe.Pointer(&b[0]))
}

func prepare(cfg Config, poolPath string) ([]byte, *C.char, error) {
	j, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	var path *C.char
	if poolPath != "" {
		path = C.CString(poolPath)
	}
	return j, path, nil
}

// NewAlice creates the sending side. poolPath is a qkd-rust pre-shared key
// file; "" turns authentication off (INSECURE, tests only).
func NewAlice(cfg Config, poolPath string, d AliceData) (*Party, error) {
	n := len(d.Bits)
	if len(d.Bases) != n || (d.Intensities != nil && len(d.Intensities) != n) {
		return nil, errors.New("qkdrs: data slices differ in length")
	}
	j, path, err := prepare(cfg, poolPath)
	if err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(path))
	var e C.qkd_buf
	p := C.qkd_alice_new(ptr(j), C.size_t(len(j)), path, ptr(d.Bits), ptr(d.Bases), ptr(d.Intensities), C.size_t(n), &e)
	if p == nil {
		return nil, errors.New("qkdrs: " + string(take(e)))
	}
	return &Party{p: p, alice: true}, nil
}

// NewBob creates the receiving side.
func NewBob(cfg Config, poolPath string, d BobData) (*Party, error) {
	n := len(d.Detected)
	if len(d.Bases) != n || len(d.Bits) != n {
		return nil, errors.New("qkdrs: data slices differ in length")
	}
	j, path, err := prepare(cfg, poolPath)
	if err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(path))
	var e C.qkd_buf
	p := C.qkd_bob_new(ptr(j), C.size_t(len(j)), path, ptr(d.Detected), ptr(d.Bases), ptr(d.Bits), C.size_t(n), &e)
	if p == nil {
		return nil, errors.New("qkdrs: " + string(take(e)))
	}
	return &Party{p: p}, nil
}

func split(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 4 {
		n := int(binary.LittleEndian.Uint32(b))
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out
}

func result(code C.int, out, e C.qkd_buf) ([][]byte, error) {
	frames, msg := split(take(out)), take(e)
	if code != 0 {
		return frames, errors.New("qkdrs: " + string(msg))
	}
	return frames, nil
}

// Start returns Alice's first frames.
func (p *Party) Start() ([][]byte, error) {
	var out, e C.qkd_buf
	code := C.qkd_start(p.p, &out, &e)
	return result(code, out, e)
}

// Handle processes one frame from the peer and returns the frames to send.
// With an error, the returned frames tell the peer why.
func (p *Party) Handle(frame []byte) ([][]byte, error) {
	var out, e C.qkd_buf
	code := C.qkd_handle(p.p, ptr(frame), C.size_t(len(frame)), &out, &e)
	return result(code, out, e)
}

// Outcome returns the result once the session is complete.
func (p *Party) Outcome() (*Outcome, bool) {
	var key, stats C.qkd_buf
	if C.qkd_outcome(p.p, &key, &stats) == 0 {
		return nil, false
	}
	o := &Outcome{Key: take(key)}
	if err := json.Unmarshal(take(stats), &o.Stats); err != nil {
		return nil, false
	}
	return o, true
}

// Close releases the Rust memory.
func (p *Party) Close() {
	C.qkd_party_free(p.p)
	p.p = nil
}

// Run carries the session over conn until there is a key or an error. Each
// frame is sent with a 4 byte length in front.
func (p *Party) Run(conn io.ReadWriter) (*Outcome, error) {
	send := func(frames [][]byte) error {
		for _, f := range frames {
			if _, err := conn.Write(append(binary.LittleEndian.AppendUint32(nil, uint32(len(f))), f...)); err != nil {
				return err
			}
		}
		return nil
	}
	if p.alice {
		frames, err := p.Start()
		if err != nil {
			return nil, err
		}
		if err := send(frames); err != nil {
			return nil, err
		}
	}
	for {
		if o, ok := p.Outcome(); ok {
			return o, nil
		}
		var head [4]byte
		if _, err := io.ReadFull(conn, head[:]); err != nil {
			return nil, err
		}
		n := binary.LittleEndian.Uint32(head[:])
		if n > maxFrame {
			return nil, fmt.Errorf("qkdrs: frame of %d bytes", n)
		}
		frame := make([]byte, n)
		if _, err := io.ReadFull(conn, frame); err != nil {
			return nil, err
		}
		frames, err := p.Handle(frame)
		if err != nil {
			_ = send(frames) // tell the peer; our error matters more
			return nil, err
		}
		if err := send(frames); err != nil {
			return nil, err
		}
	}
}
