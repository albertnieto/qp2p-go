//go:build qkdrust

package qkdrs

import (
	"bytes"
	"net"
	"testing"

	"github.com/albertnieto/qp2p-go/pkg/qkd"
)

// simulate makes the raw data with this project's model of the link.
func simulate(n int, decoy bool, noise float64) (AliceData, BobData) {
	dp := qkd.DefaultDecoyParams()
	a := AliceData{Bits: make([]byte, n), Bases: make([]byte, n)}
	if decoy {
		a.Intensities = make([]byte, n)
	}
	pulses := make([]qkd.Pulse, n)
	for i := range pulses {
		if qkd.Bernoulli(0.5) {
			a.Bits[i] = 1
		}
		if qkd.Bernoulli(0.3) {
			a.Bases[i] = 1
		}
		pulses[i] = qkd.Prepare(a.Bits[i], qkd.Basis(a.Bases[i]))
		if decoy {
			k := dp.SampleIntensity()
			a.Intensities[i] = byte(k)
			pulses[i].N = uint16(qkd.Poisson(dp.Mu[k]))
		}
	}
	fiber := qkd.ChannelOptions{DistanceKm: 10, AttenuationDBPerKm: 0.2, Noise: noise}
	det := qkd.DetectorOptions{Efficiency: 1}
	b := BobData{Detected: make([]byte, n), Bases: make([]byte, n), Bits: make([]byte, n)}
	for i, p := range fiber.Transmit(pulses) {
		if qkd.Bernoulli(0.3) {
			b.Bases[i] = 1
		}
		if bit, ok := det.Detect(p, qkd.Basis(b.Bases[i])); ok {
			b.Detected[i], b.Bits[i] = 1, bit
		}
	}
	return a, b
}

func exchange(t *testing.T, cfg Config, a AliceData, b BobData) (ao, bo *Outcome, ae, be error) {
	t.Helper()
	alice, err := NewAlice(cfg, "", a)
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	bob, err := NewBob(cfg, "", b)
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			be = err
			return
		}
		defer c.Close()
		bo, be = bob.Run(c)
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ao, ae = alice.Run(c)
	c.Close()
	<-done
	return
}

func TestSameKey(t *testing.T) {
	for _, c := range []struct {
		cfg   Config
		n     int
		decoy bool
	}{{Single(), 150000, false}, {Decoy(), 1 << 22, true}} {
		a, b := simulate(c.n, c.decoy, 0.01)
		ao, bo, ae, be := exchange(t, c.cfg, a, b)
		if ae != nil || be != nil {
			t.Fatal(ae, be)
		}
		if !bytes.Equal(ao.Key, bo.Key) || len(ao.Key) < 32 || ao.Stats.SecretBits != 8*len(ao.Key) {
			t.Fatalf("%s: %d and %d key bytes, %+v", c.cfg.Source, len(ao.Key), len(bo.Key), ao.Stats)
		}
	}
}

func TestNoisyLinkGivesNoKey(t *testing.T) {
	a, b := simulate(100000, false, 0.15)
	ao, bo, ae, be := exchange(t, Single(), a, b)
	if ao != nil || bo != nil || ae == nil || be == nil {
		t.Fatalf("%v %v", ae, be)
	}
}
