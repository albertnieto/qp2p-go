package qkd_test

import (
	"bytes"
	"fmt"
	"net"

	"github.com/albertnieto/qp2p-go/pkg/psk"
	"github.com/albertnieto/qp2p-go/pkg/qkd"
)

// Two peers in one process exchange a key over in-memory connections.
func Example() {
	pool, _ := psk.Generate(1024) // created once, then copied to both peers by a trusted path
	aliceQ, bobQ := net.Pipe()
	aliceC, bobC := net.Pipe()

	type result struct {
		s   *qkd.Session
		err error
	}
	bobDone := make(chan result, 1)
	go func() {
		s, err := qkd.Accept(bobQ, bobC, qkd.Config{PSK: pool.Clone()})
		bobDone <- result{s, err}
	}()
	alice, err := qkd.Initiate(aliceQ, aliceC, qkd.Config{PSK: pool})
	bob := <-bobDone
	if err != nil || bob.err != nil {
		fmt.Println("failed:", err, bob.err)
		return
	}
	defer alice.Close()
	defer bob.s.Close()
	fmt.Println("same key:", bytes.Equal(alice.Key(), bob.s.Key()))
	fmt.Println("authenticated:", alice.Stats.Authenticated)
	// Output:
	// same key: true
	// authenticated: true
}

// With an eavesdropper between the peers, no key is made.
func ExampleNewEve() {
	pool, _ := psk.Generate(1024)
	eve, _ := qkd.NewEve(qkd.EveConfig{Attack: qkd.AttackIntercept})

	aQ, eAQ := net.Pipe() // Alice <-> Eve
	aC, eAC := net.Pipe()
	eBQ, bQ := net.Pipe() // Eve <-> Bob
	eBC, bC := net.Pipe()
	go eve.Relay(eAQ, eAC, eBQ, eBC)

	bobErr := make(chan error, 1)
	go func() {
		_, err := qkd.Accept(bQ, bC, qkd.Config{PSK: pool.Clone()})
		bobErr <- err
	}()
	_, err := qkd.Initiate(aQ, aC, qkd.Config{PSK: pool})
	<-bobErr
	fmt.Println(err)
	// Output:
	// error rate above tolerance: possible eavesdropper, key discarded
}

// Plan suggests settings for a weak-laser link.
func ExamplePlan() {
	r, err := qkd.Plan(qkd.PlanInput{
		Channel:   qkd.ChannelOptions{DistanceKm: 5, AttenuationDBPerKm: 0.2, Noise: 0.01},
		Detector:  qkd.DetectorOptions{Efficiency: 0.5},
		MaxPulses: 1 << 23,
	})
	fmt.Println(err, r.ExpectedSecretBits > 0, r.KeyBlock > 0)
	// Output: <nil> true true
}
