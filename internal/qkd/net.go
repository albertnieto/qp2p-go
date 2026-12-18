package qkd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/albertnieto/qp2p-go/pkg/logger"
)

// Listener waits for a peer to connect on two TCP ports: one for the
// simulated quantum channel and one for the classical channel.
type Listener struct {
	quantum   net.Listener
	classical net.Listener
}

// Listen opens the two ports, for example Listen(":9000", ":9001").
func Listen(quantumAddr, classicalAddr string) (*Listener, error) {
	q, err := net.Listen("tcp", quantumAddr)
	if err != nil {
		return nil, fmt.Errorf("quantum channel: %w", err)
	}
	c, err := net.Listen("tcp", classicalAddr)
	if err != nil {
		q.Close()
		return nil, fmt.Errorf("classical channel: %w", err)
	}
	return &Listener{quantum: q, classical: c}, nil
}

// QuantumAddr returns the address of the quantum channel port.
func (l *Listener) QuantumAddr() net.Addr { return l.quantum.Addr() }

// ClassicalAddr returns the address of the classical channel port.
func (l *Listener) ClassicalAddr() net.Addr { return l.classical.Addr() }

// Close stops listening.
func (l *Listener) Close() error {
	return errors.Join(l.quantum.Close(), l.classical.Close())
}

// Accept waits until a peer has connected to both ports.
func (l *Listener) Accept(ctx context.Context) (quantum, classical net.Conn, err error) {
	type result struct {
		conn net.Conn
		err  error
	}
	accept := func(ln net.Listener, ch chan<- result) {
		c, err := ln.Accept()
		ch <- result{c, err}
	}
	qch := make(chan result, 1)
	cch := make(chan result, 1)
	go accept(l.quantum, qch)
	go accept(l.classical, cch)

	var q, c result
	for got := 0; got < 2; {
		select {
		case q = <-qch:
			got++
		case c = <-cch:
			got++
		case <-ctx.Done():
			// Closing the listeners unblocks the Accept calls.
			l.Close()
			q, c = <-qch, <-cch
			closeConns(q.conn, c.conn)
			return nil, nil, ctx.Err()
		}
	}
	if q.err != nil || c.err != nil {
		closeConns(q.conn, c.conn)
		return nil, nil, errors.Join(q.err, c.err)
	}
	logger.Info.Printf("peer connected from %s", c.conn.RemoteAddr())
	return q.conn, c.conn, nil
}

// Dial connects to a listening peer. It keeps retrying until the peer is
// reachable or ctx ends, so it does not matter which peer starts first.
func Dial(ctx context.Context, quantumAddr, classicalAddr string) (quantum, classical net.Conn, err error) {
	quantum, err = dialRetry(ctx, quantumAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("quantum channel: %w", err)
	}
	classical, err = dialRetry(ctx, classicalAddr)
	if err != nil {
		quantum.Close()
		return nil, nil, fmt.Errorf("classical channel: %w", err)
	}
	logger.Info.Printf("connected to peer at %s", classicalAddr)
	return quantum, classical, nil
}

func dialRetry(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	for attempt := 1; ; attempt++ {
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, nil
		}
		if attempt == 1 {
			logger.Info.Printf("waiting for peer at %s ...", addr)
		}
		logger.Debug.Printf("dial %s failed: %v", addr, err)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (last error: %v)", ctx.Err(), err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func closeConns(conns ...net.Conn) {
	for _, c := range conns {
		if c != nil {
			c.Close()
		}
	}
}
