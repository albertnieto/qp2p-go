package otp

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func pair(t *testing.T, size int) (*Channel, *Channel) {
	t.Helper()
	m := make([]byte, size)
	rand.Read(m)
	a, err := NewChannel(append([]byte(nil), m...), true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewChannel(append([]byte(nil), m...), false)
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func TestRoundTripBothDirections(t *testing.T) {
	a, b := pair(t, 400)
	for _, msg := range []string{"hello", "", "third"} {
		seq, ct, tag, err := a.Seal([]byte(msg))
		if err != nil {
			t.Fatal(err)
		}
		if len(msg) > 0 && bytes.Equal(ct, []byte(msg)) {
			t.Fatal("ciphertext equals plaintext")
		}
		got, err := b.Open(seq, ct, tag)
		if err != nil || string(got) != msg {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	seq, ct, tag, _ := b.Seal([]byte("reply"))
	if got, err := a.Open(seq, ct, tag); err != nil || string(got) != "reply" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestTamperReplayAndExhaustion(t *testing.T) {
	a, b := pair(t, 200)
	seq, ct, tag, _ := a.Seal([]byte("pay 10"))
	ct[0] ^= 1
	if _, err := b.Open(seq, ct, tag); !errors.Is(err, ErrAuth) {
		t.Fatalf("expected ErrAuth, got %v", err)
	}
	if _, err := b.Open(seq, ct, tag); err == nil {
		t.Fatal("replay accepted")
	}
	big := make([]byte, a.SendCapacity()+1)
	if _, _, _, err := a.Seal(big); !errors.Is(err, ErrExhausted) {
		t.Fatalf("expected ErrExhausted, got %v", err)
	}
	if _, err := NewChannel(make([]byte, MinMaterial-1), true); err == nil {
		t.Fatal("expected error for too little material")
	}
}
