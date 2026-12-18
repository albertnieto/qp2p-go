package qkd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestPrepareAndMeasureSameBasis(t *testing.T) {
	for _, basis := range []Basis{Rectilinear, Diagonal} {
		for _, bit := range []uint8{0, 1} {
			p := Prepare(bit, basis)
			if !p.valid() {
				t.Fatalf("Prepare(%d, %v) = %d, not a valid polarization", bit, basis, p)
			}
			for i := 0; i < 50; i++ {
				if got := Measure(p, basis); got != bit {
					t.Fatalf("Measure(Prepare(%d, %v), same basis) = %d", bit, basis, got)
				}
			}
		}
	}
}

func TestMeasureWrongBasisIsRandom(t *testing.T) {
	p := Prepare(0, Rectilinear)
	ones := 0
	const n = 10000
	for i := 0; i < n; i++ {
		ones += int(Measure(p, Diagonal))
	}
	if ones < n*45/100 || ones > n*55/100 {
		t.Fatalf("wrong-basis measurement gave %d ones out of %d, expected about half", ones, n)
	}
}

func TestEavesdropperCausesErrors(t *testing.T) {
	const n = 20000
	bits, bases := randomBits(n), randomBases(n)
	photons := make([]Photon, n)
	for i := range photons {
		photons[i] = Prepare(bits[i], bases[i])
	}
	got := ChannelOptions{Eavesdropper: true}.Transmit(photons)
	errs := 0
	for i := range got {
		if Measure(got[i], bases[i]) != bits[i] { // Bob uses the same basis as Alice
			errs++
		}
	}
	rate := float64(errs) / n
	if rate < 0.22 || rate > 0.28 {
		t.Fatalf("intercept-resend error rate = %.3f, expected about 0.25", rate)
	}
}

func TestCascadeFixesErrors(t *testing.T) {
	for _, qber := range []float64{0, 0.01, 0.05, 0.1} {
		const n = 2000
		alice := randomBits(n)
		bob := append([]uint8(nil), alice...)
		for i := range bob {
			if randomFloat() < qber {
				bob[i] ^= 1
			}
		}
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() {
			_, err := cascadeServe(newWire(a), alice)
			done <- err
		}()
		_, leaked, err := cascadeCorrect(newWire(b), bob, qber)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		a.Close()
		b.Close()
		if !bytes.Equal(alice, bob) {
			t.Fatalf("qber %.2f: bits still differ after Cascade", qber)
		}
		t.Logf("qber %.2f: leaked %d parity bits for %d key bits", qber, leaked, n)
	}
}

type pipePair struct{ q, c net.Conn }

func pipes() (alice, bob pipePair) {
	qa, qb := net.Pipe()
	ca, cb := net.Pipe()
	return pipePair{qa, ca}, pipePair{qb, cb}
}

func runBoth(t *testing.T, cfg Config) (*Session, *Session, error, error) {
	t.Helper()
	a, b := pipes()
	bobCh := make(chan struct {
		s   *Session
		err error
	}, 1)
	go func() {
		s, err := Accept(b.q, b.c)
		if err != nil {
			b.q.Close()
			b.c.Close()
		}
		bobCh <- struct {
			s   *Session
			err error
		}{s, err}
	}()
	alice, aErr := Initiate(a.q, a.c, cfg)
	if aErr != nil {
		a.q.Close()
		a.c.Close()
	}
	select {
	case r := <-bobCh:
		return alice, r.s, aErr, r.err
	case <-time.After(30 * time.Second):
		t.Fatal("timeout waiting for Bob")
		return nil, nil, nil, nil
	}
}

func TestKeyExchangeNoNoise(t *testing.T) {
	alice, bob, aErr, bErr := runBoth(t, Config{})
	if aErr != nil || bErr != nil {
		t.Fatalf("alice err: %v, bob err: %v", aErr, bErr)
	}
	defer alice.Close()
	defer bob.Close()
	if !bytes.Equal(alice.Key(), bob.Key()) || len(alice.Key()) != KeySize {
		t.Fatal("keys differ or have the wrong size")
	}
	if alice.Stats.Errors != 0 {
		t.Fatalf("expected no errors without noise, got %d", alice.Stats.Errors)
	}
}

func TestKeyExchangeWithNoise(t *testing.T) {
	alice, bob, aErr, bErr := runBoth(t, Config{Photons: 8192, Channel: ChannelOptions{Noise: 0.03}})
	if aErr != nil || bErr != nil {
		t.Fatalf("alice err: %v, bob err: %v", aErr, bErr)
	}
	defer alice.Close()
	defer bob.Close()
	if !bytes.Equal(alice.Key(), bob.Key()) {
		t.Fatal("keys differ")
	}
	if bob.Stats.Corrected == 0 {
		t.Fatal("expected Cascade to fix some bits")
	}
}

func TestEavesdropperIsDetected(t *testing.T) {
	_, _, aErr, bErr := runBoth(t, Config{Channel: ChannelOptions{Eavesdropper: true}})
	if !errors.Is(aErr, ErrEavesdropperDetected) {
		t.Fatalf("alice: expected eavesdropper error, got %v", aErr)
	}
	if !errors.Is(bErr, ErrEavesdropperDetected) {
		t.Fatalf("bob: expected eavesdropper error, got %v", bErr)
	}
}

func TestTooFewPhotons(t *testing.T) {
	_, _, aErr, bErr := runBoth(t, Config{Photons: 200})
	if !errors.Is(aErr, ErrNotEnoughKey) || !errors.Is(bErr, ErrNotEnoughKey) {
		t.Fatalf("expected not-enough-key errors, got alice=%v bob=%v", aErr, bErr)
	}
}

func TestInvalidConfig(t *testing.T) {
	a, _ := pipes()
	if _, err := Initiate(a.q, a.c, Config{Channel: ChannelOptions{Noise: 2}}); err == nil {
		t.Fatal("expected an error for noise > 1")
	}
}

func TestEncryptedChat(t *testing.T) {
	alice, bob, aErr, bErr := runBoth(t, Config{})
	if aErr != nil || bErr != nil {
		t.Fatalf("alice err: %v, bob err: %v", aErr, bErr)
	}
	defer alice.Close()
	defer bob.Close()

	go func() {
		alice.Send("hello")
		alice.Send("second message")
	}()
	for _, want := range []string{"hello", "second message"} {
		got, err := bob.Receive()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}

	go bob.Send("reply")
	got, err := alice.Receive()
	if err != nil || got != "reply" {
		t.Fatalf("got %q, %v", got, err)
	}

	alice.Close()
	if _, err := bob.Receive(); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected EOF after peer closed, got %v", err)
	}
}

func TestTamperedMessageRejected(t *testing.T) {
	alice, bob, aErr, bErr := runBoth(t, Config{})
	if aErr != nil || bErr != nil {
		t.Fatalf("alice err: %v, bob err: %v", aErr, bErr)
	}
	defer alice.Close()
	defer bob.Close()

	// Build a valid encrypted message, then change one byte.
	nonce := randomBytes(alice.aead.NonceSize())
	ct := alice.aead.Seal(nil, nonce, []byte("pay 10"), chatAAD(RoleAlice, 1))
	ct[0] ^= 1
	go alice.w.send(message{Type: msgChat, Seq: 1, Nonce: nonce, Ciphertext: ct})
	if _, err := bob.Receive(); err == nil {
		t.Fatal("tampered message was accepted")
	}
}

func TestOverTCP(t *testing.T) {
	ln, err := Listen("127.0.0.1:0", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	type res struct {
		s   *Session
		err error
	}
	bobCh := make(chan res, 1)
	go func() {
		q, c, err := ln.Accept(ctx)
		if err != nil {
			bobCh <- res{nil, err}
			return
		}
		s, err := Accept(q, c)
		bobCh <- res{s, err}
	}()

	q, c, err := Dial(ctx, ln.QuantumAddr().String(), ln.ClassicalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	alice, err := Initiate(q, c, Config{Channel: ChannelOptions{Noise: 0.02}})
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	r := <-bobCh
	if r.err != nil {
		t.Fatal(r.err)
	}
	defer r.s.Close()
	if !bytes.Equal(alice.Key(), r.s.Key()) {
		t.Fatal("keys differ over TCP")
	}
	if err := alice.Send("over tcp"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.s.Receive(); err != nil || got != "over tcp" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestAcceptCanceled(t *testing.T) {
	ln, err := Listen("127.0.0.1:0", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := ln.Accept(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error, got %v", err)
	}
}

func TestBitHelpers(t *testing.T) {
	bits := []uint8{1, 0, 1, 1, 0, 0, 0, 1, 1}
	if got := packBits(bits); !bytes.Equal(got, []byte{0b10110001, 0b10000000}) {
		t.Fatalf("packBits = %08b", got)
	}
	if got := remove(bits, []int{0, 2, 8}); !bytes.Equal(got, []uint8{0, 1, 0, 0, 0, 1}) {
		t.Fatalf("remove = %v", got)
	}
	if got := pick(bits, []int{1, 3}); !bytes.Equal(got, []uint8{0, 1}) {
		t.Fatalf("pick = %v", got)
	}
	if h := binaryEntropy(0.5); h < 0.999 || h > 1.001 {
		t.Fatalf("binaryEntropy(0.5) = %v", h)
	}
	if !validSample([]int{0, 3}, 5) || validSample([]int{3, 3}, 5) || validSample([]int{5}, 5) {
		t.Fatal("validSample wrong")
	}
}
