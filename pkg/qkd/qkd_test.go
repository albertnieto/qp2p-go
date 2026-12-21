package qkd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"testing"
	"time"

	"github.com/albertnieto/qp2p-go/pkg/psk"
)

// --- physics ---------------------------------------------------------------

func TestPrepareAndMeasureSameBasis(t *testing.T) {
	for _, basis := range []Basis{Rectilinear, Diagonal} {
		for _, bit := range []uint8{0, 1} {
			p := Prepare(bit, basis)
			for i := 0; i < 50; i++ {
				if got := Measure(p, basis); got != bit {
					t.Fatalf("Measure(Prepare(%d, %v), same basis) = %d", bit, basis, got)
				}
			}
		}
	}
}

func rate(n int, f func() bool) float64 {
	c := 0
	for i := 0; i < n; i++ {
		if f() {
			c++
		}
	}
	return float64(c) / float64(n)
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s = %.4f, expected %.4f ± %.4f", what, got, want, tol)
	}
}

func TestMalusLaw(t *testing.T) {
	const n = 20000
	near(t, "wrong basis", rate(n, func() bool { return Measure(Prepare(0, Rectilinear), Diagonal) == 1 }), 0.5, 0.02)
	near(t, "22.5° polarizer", rate(n, func() bool { return MeasureAt(Prepare(0, Rectilinear), 2250) == 0 }), 0.8536, 0.015)
}

// Errors caused by an attack on photons where Alice and Bob used the same basis.
func attackErrorRate(t *testing.T, cfg EveConfig) (errRate, guessRate float64) {
	e, err := NewEve(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const n = 20000
	bits, bases := randomBits(n), randomBases(n, 0.5)
	ps := make([]Pulse, n)
	for i := range ps {
		ps[i] = Prepare(bits[i], bases[i])
	}
	out, _ := e.attack(ps, ChannelOptions{})
	errs, right := 0, 0
	for i := range out {
		if Measure(out[i], bases[i]) != bits[i] {
			errs++
		}
		if e.guess[i] == int8(bits[i]) {
			right++
		}
	}
	return float64(errs) / n, float64(right) / n
}

func TestAttacks(t *testing.T) {
	e, g := attackErrorRate(t, EveConfig{Attack: AttackIntercept})
	near(t, "intercept-resend errors", e, 0.25, 0.015)
	near(t, "intercept-resend guesses", g, 0.75, 0.015)
	e, g = attackErrorRate(t, EveConfig{Attack: AttackBreidbart})
	near(t, "Breidbart errors", e, 0.25, 0.015)
	near(t, "Breidbart guesses", g, 0.8536, 0.015)
	e, _ = attackErrorRate(t, EveConfig{Attack: AttackIntercept, Fraction: 0.2})
	near(t, "20% intercept-resend errors", e, 0.05, 0.01)
	if err := (EveConfig{Attack: "x"}).Validate(); err == nil {
		t.Fatal("expected unknown attack error")
	}
}

func TestChannelAndDetector(t *testing.T) {
	ch := ChannelOptions{DistanceKm: 50, AttenuationDBPerKm: 0.2}
	near(t, "transmittance", ch.Transmittance(), 0.1, 1e-9)
	ps := make([]Pulse, 20000)
	for i := range ps {
		ps[i] = Pulse{N: 1}
	}
	lost := 0
	for _, p := range ch.Transmit(ps) {
		if p.N == 0 {
			lost++
		}
	}
	near(t, "loss", float64(lost)/20000, 0.9, 0.01)

	d := DetectorOptions{Efficiency: 0.5}
	near(t, "efficiency", rate(20000, func() bool { _, ok := d.Detect(Pulse{N: 1}, Rectilinear); return ok }), 0.5, 0.015)
	d = DetectorOptions{Efficiency: 1, DarkCount: 0.1}
	near(t, "dark clicks", rate(20000, func() bool { _, ok := d.Detect(Pulse{}, Rectilinear); return ok }), 0.19, 0.015)
	if _, ok := (DetectorOptions{Efficiency: 1}).Detect(Pulse{}, Diagonal); ok {
		t.Fatal("click with no photon and no dark counts")
	}
}

func TestSeededPerm(t *testing.T) {
	var seed [32]byte
	seed[0] = 7
	a, b := seededPerm(1000, seed), seededPerm(1000, seed)
	seen := make([]bool, 1000)
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("same seed gave different permutations")
		}
		seen[a[i]] = true
	}
	for _, s := range seen {
		if !s {
			t.Fatal("not a permutation")
		}
	}
}

// --- finite-key formula ----------------------------------------------------

func TestSecretKeyLength(t *testing.T) {
	p := SecurityParams{}.withDefaults()
	// Reference value computed independently (Python) from Eq. (2) of
	// Tomamichel et al. 2012.
	if got := secretKeyLength(50000, 10000, 5000, p); got != 20784 {
		t.Fatalf("secretKeyLength = %d, want 20784", got)
	}
	near(t, "mu", statisticalMargin(50000, 10000, p.EpsSec), 0.054127, 1e-5)
	if verifyHashBits(1e-15) != 50 {
		t.Fatal("verifyHashBits(1e-15) != 50")
	}
	if secretKeyLength(100, 10, 0, p) != 0 || secretKeyLength(0, 10, 0, p) != 0 {
		t.Fatal("tiny inputs must give no key")
	}
	if binaryEntropy(0.7) != 1 || binaryEntropy(0) != 0 {
		t.Fatal("truncated binary entropy wrong")
	}
}

// --- Cascade ---------------------------------------------------------------

func TestCascadeFixesErrors(t *testing.T) {
	for _, qber := range []float64{0, 0.01, 0.05, 0.1} {
		const n = 3000
		alice := randomBits(n)
		bob := append([]uint8(nil), alice...)
		for i := range bob {
			if bernoulli(qber) {
				bob[i] ^= 1
			}
		}
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() {
			_, err := cascadeServe(newWire(a, RoleAlice, time.Minute), alice, n)
			done <- err
		}()
		_, leaked, err := cascadeCorrect(newWire(b, RoleBob, time.Minute), bob, qber, n)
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

// --- full key exchange -----------------------------------------------------

type pools struct{ a, b *psk.Pool }

func newPools(t *testing.T) pools {
	t.Helper()
	p, err := psk.Generate(1024)
	if err != nil {
		t.Fatal(err)
	}
	return pools{p, p.Clone()}
}

type outcome struct {
	alice, bob       *Session
	aliceErr, bobErr error
	eve              *Eve
}

func (o outcome) close() {
	for _, s := range []*Session{o.alice, o.bob} {
		if s != nil {
			s.Close()
		}
	}
}

// exchange runs both peers over real local TCP connections, optionally with
// Eve in the middle.
func exchange(t *testing.T, alice, bob Config, eveCfg *EveConfig) outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	bobLn, err := Listen("127.0.0.1:0", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer bobLn.Close()
	target := bobLn

	var o outcome
	if eveCfg != nil {
		o.eve, err = NewEve(*eveCfg)
		if err != nil {
			t.Fatal(err)
		}
		eveLn, err := Listen("127.0.0.1:0", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer eveLn.Close()
		target = eveLn
		go func() {
			aq, ac, err := eveLn.Accept(ctx)
			if err != nil {
				return
			}
			bq, bc, err := Dial(ctx, bobLn.QuantumAddr().String(), bobLn.ClassicalAddr().String())
			if err != nil {
				closeConns(aq, ac)
				return
			}
			o.eve.Relay(aq, ac, bq, bc)
		}()
	}

	bobCh := make(chan outcome, 1)
	go func() {
		q, c, err := bobLn.Accept(ctx)
		if err != nil {
			bobCh <- outcome{bobErr: err}
			return
		}
		s, err := Accept(q, c, bob)
		if err != nil {
			closeConns(q, c)
		}
		bobCh <- outcome{bob: s, bobErr: err}
	}()

	q, c, err := Dial(ctx, target.QuantumAddr().String(), target.ClassicalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	o.alice, o.aliceErr = Initiate(q, c, alice)
	if o.aliceErr != nil {
		closeConns(q, c)
	}
	select {
	case r := <-bobCh:
		o.bob, o.bobErr = r.bob, r.bobErr
	case <-ctx.Done():
		t.Fatal("timeout waiting for Bob")
	}
	return o
}

func mustSucceed(t *testing.T, o outcome) {
	t.Helper()
	if o.aliceErr != nil || o.bobErr != nil {
		t.Fatalf("alice err: %v\nbob err: %v", o.aliceErr, o.bobErr)
	}
	if !bytes.Equal(o.alice.Key(), o.bob.Key()) {
		t.Fatal("keys differ")
	}
	if 8*(o.alice.Stats.KeyBytes+o.alice.Stats.PSKUsed) != o.alice.Stats.SecretBits {
		t.Fatal("key size does not match the secret length")
	}
}

func bothIs(t *testing.T, o outcome, target error) {
	t.Helper()
	if !errors.Is(o.aliceErr, target) || !errors.Is(o.bobErr, target) {
		t.Fatalf("expected %v on both sides, got\nalice: %v\nbob: %v", target, o.aliceErr, o.bobErr)
	}
}

func TestExchangeAuthenticatedAES(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a}, Config{PSK: p.b}, nil)
	defer o.close()
	mustSucceed(t, o)
	st := o.alice.Stats
	if !st.Authenticated || st.TestErrors != 0 || st.Detected != st.Photons {
		t.Fatalf("unexpected stats %+v", st)
	}
	// The pool was refilled identically on both sides.
	if p.a.Position() != p.b.Position() || p.a.Available() != 1024 || p.b.Available() != 1024 {
		t.Fatalf("pools out of step: %d/%d %d/%d", p.a.Position(), p.a.Available(), p.b.Position(), p.b.Available())
	}
	// A second session works with the refilled pools.
	o2 := exchange(t, Config{PSK: p.a, Photons: 1 << 15}, Config{PSK: p.b}, nil)
	defer o2.close()
	mustSucceed(t, o2)
}

func TestExchangeNoisyLossyOTP(t *testing.T) {
	p := newPools(t)
	o := exchange(t,
		Config{PSK: p.a, Cipher: CipherOTP, Photons: 1 << 18,
			Channel: ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: 0.02}},
		Config{PSK: p.b, Cipher: CipherOTP, Detector: DetectorOptions{Efficiency: 0.8, DarkCount: 1e-5}},
		nil)
	defer o.close()
	mustSucceed(t, o)
	if o.bob.Stats.Corrected == 0 || o.alice.Stats.Detected >= o.alice.Stats.Photons {
		t.Fatalf("expected corrections and losses: %+v", o.bob.Stats)
	}
	t.Logf("stats: %+v", o.bob.Stats)

	go o.alice.Send([]byte("one-time pad"))
	got, err := o.bob.Receive()
	if err != nil || string(got) != "one-time pad" {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := o.alice.Send(make([]byte, o.alice.SendCapacity()+1)); err == nil {
		t.Fatal("expected key exhaustion")
	}
}

func TestEavesdroppersAreDetected(t *testing.T) {
	for _, attack := range []Attack{AttackIntercept, AttackBreidbart} {
		p := newPools(t)
		o := exchange(t, Config{PSK: p.a}, Config{PSK: p.b}, &EveConfig{Attack: attack})
		o.close()
		bothIs(t, o, ErrEavesdropperDetected)
		st := o.eve.Stats()
		if st.Attacked == 0 || st.TestBitsAttacked == 0 {
			t.Fatalf("%s: Eve stats empty: %+v", attack, st)
		}
		t.Logf("%s: Eve guessed %.1f%% of attacked test bits", attack,
			100*float64(st.TestBitsGuessed)/float64(st.TestBitsAttacked))
	}
}

// A light attack stays below the tolerance. The protocol must still be safe:
// the key length accounts for the worst case allowed by Q_tol.
func TestLightAttackGivesShorterButSafeKey(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a}, Config{PSK: p.b}, &EveConfig{Attack: AttackIntercept, Fraction: 0.05})
	defer o.close()
	mustSucceed(t, o)
	if o.alice.Stats.TestErrors == 0 {
		t.Fatal("expected some errors from the attack")
	}
}

func TestTamperingIsDetectedOnlyWithAuth(t *testing.T) {
	p := newPools(t)
	o := exchange(t, Config{PSK: p.a}, Config{PSK: p.b}, &EveConfig{Attack: AttackNone, Tamper: true})
	o.close()
	bothIs(t, o, ErrAuthFailed)
	if !o.eve.Stats().Tampered {
		t.Fatal("Eve did not tamper")
	}

	// Without authentication the change goes unnoticed: this is why BB84
	// needs an authenticated classical channel.
	o = exchange(t, Config{NoAuth: true}, Config{NoAuth: true}, &EveConfig{Attack: AttackNone, Tamper: true})
	defer o.close()
	mustSucceed(t, o)
}

func TestIncompatiblePeers(t *testing.T) {
	p, q := newPools(t), newPools(t)
	o := exchange(t, Config{PSK: p.a}, Config{PSK: q.b}, nil)
	o.close()
	bothIs(t, o, ErrIncompatible)

	o = exchange(t, Config{NoAuth: true, Security: SecurityParams{MaxQBER: 0.08}}, Config{NoAuth: true}, nil)
	o.close()
	bothIs(t, o, ErrIncompatible)

	o = exchange(t, Config{NoAuth: true, Cipher: CipherOTP}, Config{NoAuth: true}, nil)
	o.close()
	bothIs(t, o, ErrIncompatible)

	o = exchange(t, Config{NoAuth: true}, Config{PSK: p.b}, nil)
	o.close()
	bothIs(t, o, ErrIncompatible)

	if err := checkHello(message{Version: 1}, Config{NoAuth: true}); !errors.Is(err, ErrIncompatible) {
		t.Fatal("old version accepted")
	}
}

func TestTooFewPhotons(t *testing.T) {
	o := exchange(t, Config{NoAuth: true, Photons: 2000}, Config{NoAuth: true}, nil)
	o.close()
	bothIs(t, o, ErrNotEnoughKey)
}

func TestConfigValidation(t *testing.T) {
	bad := []Config{
		{}, // no PSK and no NoAuth
		{NoAuth: true, Channel: ChannelOptions{Noise: 2}},
		{NoAuth: true, Cipher: "rot13"},
		{NoAuth: true, TestBasisProb: 1},
		{NoAuth: true, Security: SecurityParams{MaxQBER: 0.6}},
		{NoAuth: true, Detector: DetectorOptions{Efficiency: 2}},
		{NoAuth: true, Photons: DefaultMaxPhotons + 1},
	}
	for i, c := range bad {
		if err := c.withDefaults().validate(); err == nil {
			t.Fatalf("config %d: expected an error", i)
		}
	}
}

func TestChatAES(t *testing.T) {
	o := exchange(t, Config{NoAuth: true}, Config{NoAuth: true}, nil)
	defer o.close()
	mustSucceed(t, o)
	go func() {
		o.alice.Send([]byte("hello"))
		o.alice.Send([]byte("second"))
	}()
	for _, want := range []string{"hello", "second"} {
		got, err := o.bob.Receive()
		if err != nil || string(got) != want {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	go o.bob.Send([]byte("reply"))
	if got, err := o.alice.Receive(); err != nil || string(got) != "reply" {
		t.Fatalf("got %q, %v", got, err)
	}

	// A tampered message is rejected.
	nonce := randomBytes(12)
	ct := o.alice.aead.Seal(nil, nonce, []byte("pay 10"), chatAAD(RoleAlice, 3))
	ct[0] ^= 1
	go o.alice.w.send(message{Type: msgChat, Seq: 3, Nonce: nonce, Ciphertext: ct})
	if _, err := o.bob.Receive(); err == nil {
		t.Fatal("tampered message accepted")
	}

	o.alice.Close()
	if _, err := o.bob.Receive(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF after peer closed, got %v", err)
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

func TestMessageSizeLimit(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go func() {
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for i := 0; i <= MaxMessageSize>>20; i++ {
			if _, err := b.Write(chunk); err != nil {
				return
			}
		}
		b.Close()
	}()
	_, err := newWire(a, RoleBob, time.Minute).recv()
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("expected size error, got %v", err)
	}
}

// --- fuzzing ---------------------------------------------------------------

// FuzzPeerInput feeds arbitrary bytes to Bob and to Alice as if they came
// from the other peer. Neither may panic or hang.
func FuzzPeerInput(f *testing.F) {
	f.Add([]byte(`{"type":"hello","version":2,"cipher":"aes","max_qber":0.05,"eps_sec":1e-10,"eps_cor":1e-15}`+"\n"+`{"type":"ready"}`+"\n"),
		[]byte(`{"type":"photons","count":2,"photons":"AAAjKA=="}`+"\n"))
	f.Add([]byte(`{"type":"hello","version":2}`+"\n"), []byte("{"))
	f.Add([]byte(`{"type":"detect","count":-1}`+"\n"), []byte(""))
	f.Fuzz(func(t *testing.T, classical, quantum []byte) {
		for _, role := range []Role{RoleAlice, RoleBob} {
			qa, qb := net.Pipe()
			ca, cb := net.Pipe()
			feed := func(c net.Conn, data []byte) {
				go io.Copy(io.Discard, c)
				go func() { c.Write(data); c.Close() }()
			}
			feed(qb, quantum)
			feed(cb, classical)
			cfg := Config{NoAuth: true, Photons: 64, Timeout: 200 * time.Millisecond}
			if role == RoleAlice {
				Initiate(qa, ca, cfg)
			} else {
				Accept(qa, ca, cfg)
			}
			qa.Close()
			ca.Close()
		}
	})
}

// The budget fixed before error correction must hold for honest runs over a
// wide range of sizes and error rates, with the error rate estimated from a
// random test sample as in the protocol. A budget that is too small would only
// stop sessions, but the test keeps that from happening.
func TestEcBudgetHolds(t *testing.T) {
	for _, n := range []int{2000, 20000, 200000} {
		for _, q := range []float64{0, 0.001, 0.003, 0.01, 0.02, 0.04, 0.08, 0.11} {
			for trial := 0; trial < 4; trial++ {
				kTest := max(n/5, 400)
				// error rate observed on the test sample
				errs := 0
				for i := 0; i < kTest; i++ {
					if bernoulli(q) {
						errs++
					}
				}
				est := float64(errs) / float64(kTest)
				alice := randomBits(n)
				bob := append([]uint8(nil), alice...)
				for i := range bob {
					if bernoulli(q) {
						bob[i] ^= 1
					}
				}
				budget := ecBudget(n, kTest, est)
				a, b := net.Pipe()
				done := make(chan error, 1)
				go func() { _, err := cascadeServe(newWire(a, RoleAlice, time.Minute), alice, budget); done <- err }()
				_, leaked, err := cascadeCorrect(newWire(b, RoleBob, time.Minute), bob, est, budget)
				serveErr := <-done
				a.Close()
				b.Close()
				if err != nil || serveErr != nil {
					t.Fatalf("n=%d q=%.3f: budget %d too small (leaked %d): %v / %v", n, q, budget, leaked, err, serveErr)
				}
				if !bytes.Equal(alice, bob) {
					t.Fatalf("n=%d q=%.3f: bits differ after Cascade", n, q)
				}
				if leaked > budget {
					t.Fatalf("leaked %d above budget %d", leaked, budget)
				}
			}
		}
	}
}

// Alice must stop at the budget however much Bob asks.
func TestCascadeServeEnforcesBudget(t *testing.T) {
	const n = 4000
	alice := randomBits(n)
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() { _, err := cascadeServe(newWire(a, RoleAlice, time.Minute), alice, 100); done <- err }()
	bw := newWire(b, RoleBob, time.Minute)
	// Pass with block size 1 asks for n parities at once.
	if err := bw.send(message{Type: msgECPass, K: 1}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("Alice answered more parities than her budget")
	}
}
