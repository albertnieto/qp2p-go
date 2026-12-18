package network

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/albertnieto/qp2p-go/internal/qkd"
)

func build(t *testing.T) *Network {
	t.Helper()
	n := New()
	t.Cleanup(n.Close)
	fiber := LinkConfig{Channel: qkd.ChannelOptions{DistanceKm: 5, AttenuationDBPerKm: 0.2, Noise: 0.01}, Photons: 1 << 18}
	for _, e := range [][2]string{{"alice", "r1"}, {"r1", "r2"}, {"r2", "bob"}, {"r1", "carol"}} {
		if _, err := n.AddLink(e[0], e[1], fiber); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

func TestRouteAndDistribute(t *testing.T) {
	n := build(t)
	path, err := n.Route("alice", "bob")
	if err != nil || !reflect.DeepEqual(path, []string{"alice", "r1", "r2", "bob"}) {
		t.Fatalf("path = %v, %v", path, err)
	}
	d, err := n.DistributeKey("alice", "bob", 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Key) != 32 || bytes.Equal(d.Key, make([]byte, 32)) {
		t.Fatalf("bad key %x", d.Key)
	}
	if !reflect.DeepEqual(d.SeenBy, []string{"r1", "r2"}) {
		t.Fatalf("SeenBy = %v", d.SeenBy)
	}
	// A direct neighbor needs no relay.
	d, err = n.DistributeKey("r1", "carol", 16)
	if err != nil || len(d.SeenBy) != 0 {
		t.Fatalf("%v %v", d, err)
	}
	// Many keys in a row: link key material is used up, never reused.
	for i := 0; i < 5; i++ {
		if _, err := n.DistributeKey("carol", "bob", 64); err != nil {
			t.Fatal(err)
		}
	}
}

func TestErrors(t *testing.T) {
	n := build(t)
	if _, err := n.Route("alice", "nobody"); err == nil {
		t.Fatal("expected unknown node error")
	}
	n.AddNode("island")
	if _, err := n.Route("alice", "island"); err == nil {
		t.Fatal("expected no path error")
	}
	if _, err := n.AddLink("alice", "r1", LinkConfig{}); err == nil {
		t.Fatal("expected duplicate link error")
	}
	if _, err := n.AddLink("x", "x", LinkConfig{}); err == nil {
		t.Fatal("expected self link error")
	}
	if _, err := n.DistributeKey("alice", "alice", 8); err == nil {
		t.Fatal("expected same node error")
	}
	// A fiber too long to make a key: the link is refused.
	if _, err := n.AddLink("far", "away", LinkConfig{Channel: qkd.ChannelOptions{DistanceKm: 200, AttenuationDBPerKm: 0.2}, Photons: 1 << 16}); err == nil {
		t.Fatal("expected a failed link over 200 km")
	}
	if got := len(n.Nodes()); got != 6 {
		t.Fatalf("%d nodes, want 6 (failed link must not add nodes)", got)
	}
}
