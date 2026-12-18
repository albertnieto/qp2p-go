package bitutil

import (
	"bytes"
	"testing"
)

func TestPackUnpack(t *testing.T) {
	bits := []uint8{1, 0, 1, 1, 0, 0, 0, 1, 1}
	p := Pack(bits)
	if !bytes.Equal(p, []byte{0b10110001, 0b10000000}) {
		t.Fatalf("Pack = %08b", p)
	}
	got, err := Unpack(p, len(bits))
	if err != nil || !bytes.Equal(got, bits) {
		t.Fatalf("Unpack = %v, %v", got, err)
	}
	if _, err := Unpack(p, 7); err == nil {
		t.Fatal("expected length error")
	}
	if _, err := Unpack([]byte{0b10000001}, 2); err == nil {
		t.Fatal("expected padding error")
	}
}

func FuzzUnpack(f *testing.F) {
	f.Add([]byte{1, 2, 3}, 20)
	f.Fuzz(func(t *testing.T, data []byte, n int) {
		bits, err := Unpack(data, n)
		if err != nil {
			return
		}
		if !bytes.Equal(Pack(bits), data) {
			t.Fatal("Pack(Unpack(x)) != x")
		}
	})
}
