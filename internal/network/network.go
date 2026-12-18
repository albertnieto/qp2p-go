// Package network simulates a small QKD network with trusted relays.
//
// Quantum key distribution works over one fiber link only. To connect nodes
// that are not neighbors, the network uses "trusted relays": every link runs
// its own QKD key exchange, and an end-to-end key is passed hop by hop. At each
// hop the key is encrypted with a one-time pad made from that link's QKD key.
//
// IMPORTANT: every relay node on the path sees the end-to-end key in clear
// text. The key is only secret if all relays on the path are honest. The
// network records which nodes saw each key so this is visible.
package network

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"

	"github.com/albertnieto/qp2p-go/internal/psk"
	"github.com/albertnieto/qp2p-go/internal/qkd"
)

// LinkConfig describes one fiber link between two nodes.
type LinkConfig struct {
	// Channel is the fiber (distance, loss, noise).
	Channel qkd.ChannelOptions
	// Detector is the receiver's detectors.
	Detector qkd.DetectorOptions
	// Photons per key exchange (0 means the default).
	Photons int
}

type link struct {
	a, b     string
	sessA    *qkd.Session // the session as seen by node a (Alice)
	sessB    *qkd.Session // the session as seen by node b (Bob)
	stats    qkd.Stats
	lock     sync.Mutex
	messages int
}

// Network is a set of nodes connected by QKD links.
type Network struct {
	mu    sync.Mutex
	nodes map[string]bool
	links map[[2]string]*link
	adj   map[string][]string
}

// New returns an empty network.
func New() *Network {
	return &Network{nodes: map[string]bool{}, links: map[[2]string]*link{}, adj: map[string][]string{}}
}

func key(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}

// AddNode adds a node. Adding a link also adds its nodes.
func (n *Network) AddNode(name string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.nodes[name] = true
}

// Nodes returns the node names in sorted order.
func (n *Network) Nodes() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, 0, len(n.nodes))
	for name := range n.nodes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// AddLink connects a and b with a fiber and runs a full authenticated QKD key
// exchange between them (a plays Alice, b plays Bob). The link is only added if
// the exchange succeeds.
func (n *Network) AddLink(a, b string, cfg LinkConfig) (qkd.Stats, error) {
	if a == b || a == "" || b == "" {
		return qkd.Stats{}, errors.New("a link needs two different named nodes")
	}
	n.mu.Lock()
	_, exists := n.links[key(a, b)]
	n.mu.Unlock()
	if exists {
		return qkd.Stats{}, fmt.Errorf("link %s-%s already exists", a, b)
	}

	pool, err := psk.Generate(1024)
	if err != nil {
		return qkd.Stats{}, err
	}
	qa, qb := net.Pipe()
	ca, cb := net.Pipe()
	type result struct {
		s   *qkd.Session
		err error
	}
	bobCh := make(chan result, 1)
	go func() {
		s, err := qkd.Accept(qb, cb, qkd.Config{PSK: pool.Clone(), Cipher: qkd.CipherOTP, Detector: cfg.Detector})
		if err != nil {
			qb.Close()
			cb.Close()
		}
		bobCh <- result{s, err}
	}()
	sa, errA := qkd.Initiate(qa, ca, qkd.Config{PSK: pool, Cipher: qkd.CipherOTP, Channel: cfg.Channel, Photons: cfg.Photons})
	if errA != nil {
		qa.Close()
		ca.Close()
	}
	rb := <-bobCh
	if err := errors.Join(errA, rb.err); err != nil {
		return qkd.Stats{}, fmt.Errorf("link %s-%s: %w", a, b, err)
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	n.nodes[a], n.nodes[b] = true, true
	n.links[key(a, b)] = &link{a: a, b: b, sessA: sa, sessB: rb.s, stats: sa.Stats}
	n.adj[a] = append(n.adj[a], b)
	n.adj[b] = append(n.adj[b], a)
	return sa.Stats, nil
}

// Close closes every link.
func (n *Network) Close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, l := range n.links {
		l.sessA.Close()
		l.sessB.Close()
	}
}

// Route returns the shortest path (fewest hops) from src to dst, inclusive.
func (n *Network) Route(src, dst string) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.nodes[src] || !n.nodes[dst] {
		return nil, fmt.Errorf("unknown node %q or %q", src, dst)
	}
	prev := map[string]string{src: ""}
	queue := []string{src}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == dst {
			var path []string
			for at := dst; at != ""; at = prev[at] {
				path = append([]string{at}, path...)
			}
			return path, nil
		}
		nb := append([]string(nil), n.adj[cur]...)
		sort.Strings(nb)
		for _, x := range nb {
			if _, seen := prev[x]; !seen {
				prev[x] = cur
				queue = append(queue, x)
			}
		}
	}
	return nil, fmt.Errorf("no path from %s to %s", src, dst)
}

// Delivery is the result of an end-to-end key distribution.
type Delivery struct {
	Path []string
	// Key is the key that arrived at the destination.
	Key []byte
	// SeenBy lists the intermediate nodes that saw the key in clear text.
	SeenBy []string
}

// send sends data from node `from` to its neighbor `to` over their link,
// encrypted with the link's one-time pad, and returns what `to` received.
func (n *Network) send(from, to string, data []byte) ([]byte, error) {
	n.mu.Lock()
	l := n.links[key(from, to)]
	n.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("no link between %s and %s", from, to)
	}
	snd, rcv := l.sessA, l.sessB
	if from == l.b {
		snd, rcv = l.sessB, l.sessA
	}
	l.lock.Lock()
	defer l.lock.Unlock()
	errc := make(chan error, 1)
	go func() { errc <- snd.Send(data) }()
	got, err := rcv.Receive()
	if sendErr := <-errc; sendErr != nil {
		return nil, fmt.Errorf("link %s-%s: %w", from, to, sendErr)
	}
	if err != nil {
		return nil, fmt.Errorf("link %s-%s: %w", from, to, err)
	}
	return got, nil
}

// DistributeKey creates a random key of size bytes at src and delivers it to
// dst through trusted relays. The key uses one-time-pad key material on every
// hop (size + 16 bytes of each link's key).
func (n *Network) DistributeKey(src, dst string, size int) (Delivery, error) {
	if size <= 0 {
		return Delivery{}, errors.New("key size must be positive")
	}
	path, err := n.Route(src, dst)
	if err != nil {
		return Delivery{}, err
	}
	if len(path) < 2 {
		return Delivery{}, errors.New("source and destination must differ")
	}
	k := make([]byte, size)
	if _, err := rand.Read(k); err != nil {
		return Delivery{}, err
	}
	cur := k
	for i := 0; i+1 < len(path); i++ {
		if cur, err = n.send(path[i], path[i+1], cur); err != nil {
			return Delivery{}, err
		}
	}
	d := Delivery{Path: path, Key: cur}
	if len(path) > 2 {
		d.SeenBy = append(d.SeenBy, path[1:len(path)-1]...)
	}
	return d, nil
}
