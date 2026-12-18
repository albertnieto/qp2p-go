package psk

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTakeAppendAndPersist(t *testing.T) {
	p, err := Generate(100)
	if err != nil {
		t.Fatal(err)
	}
	all := append([]byte(nil), p.material...)
	path := filepath.Join(t.TempDir(), "a.psk")
	if err := p.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, want 0600", fi.Mode().Perm())
	}

	got, err := p.Take(0, 10)
	if err != nil || !bytes.Equal(got, all[:10]) {
		t.Fatalf("Take = %x, %v", got, err)
	}
	// Skipping ahead discards the skipped bytes.
	got, err = p.Take(20, 5)
	if err != nil || !bytes.Equal(got, all[20:25]) {
		t.Fatalf("Take = %x, %v", got, err)
	}
	if _, err := p.Take(3, 1); err == nil {
		t.Fatal("reusing a position must fail")
	}
	if err := p.Append([]byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}

	q, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if q.ID() != p.ID() || q.Position() != 25 || q.Available() != 78 {
		t.Fatalf("loaded pool: id=%v pos=%d avail=%d", q.ID() == p.ID(), q.Position(), q.Available())
	}
	if _, err := q.Take(25, 1000); !errors.Is(err, ErrExhausted) {
		t.Fatalf("expected ErrExhausted, got %v", err)
	}
}

func TestCloneIsIndependent(t *testing.T) {
	p, _ := Generate(10)
	c := p.Clone()
	p.Take(0, 5)
	if c.Position() != 0 || c.Available() != 10 {
		t.Fatal("clone changed")
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte("{"), 0o600)
	if _, err := Load(bad); err == nil {
		t.Fatal("expected parse error")
	}
	os.WriteFile(bad, []byte(`{"version":9,"id":"x"}`), 0o600)
	if _, err := Load(bad); err == nil {
		t.Fatal("expected version error")
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected missing file error")
	}
}
