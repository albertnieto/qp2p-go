// Package psk manages a pool of pre-shared secret key material.
//
// BB84 needs an authenticated classical channel. The usual way to get one
// without computational assumptions is Wegman–Carter authentication, which
// consumes a small amount of secret key per session. Both peers start with an
// identical pool file (created once, and copied over a trusted path). Each
// session takes fresh bytes from the pool and, if the session succeeds, puts
// back the same amount of new QKD key, so the pool never runs out.
//
// Bytes are identified by their absolute position since the pool was
// created. Used bytes are deleted from the file and are never handed out
// again, even if a session fails.
package psk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const fileVersion = 1

// ErrExhausted means the pool has too few bytes left.
var ErrExhausted = errors.New("psk: pre-shared key pool exhausted (create a new pool with `qkd psk`)")

// Pool is a pre-shared key pool. It is safe for concurrent use.
type Pool struct {
	mu       sync.Mutex
	path     string // empty for an in-memory pool
	id       string
	used     uint64 // absolute position of material[0]
	material []byte
}

type fileFormat struct {
	Version  int    `json:"version"`
	ID       string `json:"id"`
	Used     uint64 `json:"used"`
	Material []byte `json:"material"`
}

// Generate creates a new in-memory pool with size random bytes.
func Generate(size int) (*Pool, error) {
	if size <= 0 {
		return nil, fmt.Errorf("psk: size must be positive")
	}
	id := make([]byte, 16)
	material := make([]byte, size)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	if _, err := rand.Read(material); err != nil {
		return nil, err
	}
	return &Pool{id: hex.EncodeToString(id), material: material}, nil
}

// Clone returns an independent in-memory copy (useful for simulations where
// both peers run in one process).
func (p *Pool) Clone() *Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return &Pool{id: p.id, used: p.used, material: append([]byte(nil), p.material...)}
}

// Load reads a pool file. Later changes are saved back to the same file.
func Load(path string) (*Pool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("psk: %s: %w", path, err)
	}
	if f.Version != fileVersion {
		return nil, fmt.Errorf("psk: %s: unsupported version %d", path, f.Version)
	}
	if f.ID == "" {
		return nil, fmt.Errorf("psk: %s: missing id", path)
	}
	return &Pool{path: path, id: f.ID, used: f.Used, material: f.Material}, nil
}

// SaveAs writes the pool to path (with permissions 0600) and remembers the
// path for later saves.
func (p *Pool) SaveAs(path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.path = path
	return p.saveLocked()
}

func (p *Pool) saveLocked() error {
	if p.path == "" {
		return nil
	}
	data, err := json.Marshal(fileFormat{Version: fileVersion, ID: p.id, Used: p.used, Material: p.material})
	if err != nil {
		return err
	}
	// Write to a temporary file and rename, so a crash never leaves a
	// half-written pool.
	tmp, err := os.CreateTemp(filepath.Dir(p.path), ".psk-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p.path)
}

// ID identifies the pool. Both peers must have the same ID.
func (p *Pool) ID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.id
}

// Position returns the absolute position of the next unused byte.
func (p *Pool) Position() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.used
}

// Available returns the number of unused bytes.
func (p *Pool) Available() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.material)
}

// Take returns n bytes starting at absolute position pos and marks everything
// before pos+n as used (saving the file before returning, so the bytes can
// never be handed out twice). pos must not be before Position().
func (p *Pool) Take(pos uint64, n int) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pos < p.used {
		return nil, fmt.Errorf("psk: position %d already used (pool is at %d)", pos, p.used)
	}
	skip := pos - p.used
	if skip > uint64(len(p.material)) || uint64(len(p.material))-skip < uint64(n) {
		return nil, ErrExhausted
	}
	out := append([]byte(nil), p.material[skip:skip+uint64(n)]...)
	p.material = append([]byte(nil), p.material[skip+uint64(n):]...)
	p.used = pos + uint64(n)
	if err := p.saveLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

// Append adds new secret bytes at the end of the pool and saves it.
func (p *Pool) Append(b []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.material = append(p.material, b...)
	return p.saveLocked()
}
