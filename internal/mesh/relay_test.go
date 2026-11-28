package mesh_test

import (
	"context"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"mediator/internal/mesh/agent"
)

// blockable is a UDP transport that can be cut off, like a device whose router
// or network does not let direct connections through. The relay still works,
// because it uses an ordinary outgoing HTTPS connection.
type blockable struct {
	conn.Bind
	blocked *atomic.Bool
}

func (b blockable) Send(packets [][]byte, to conn.Endpoint) error {
	if b.blocked.Load() {
		return nil // lost on the way
	}
	return b.Bind.Send(packets, to)
}

func newRoamer(t *testing.T, blocked *atomic.Bool) *device {
	t.Helper()
	d := &device{dir: t.TempDir()}
	a, err := agent.New(agent.Config{
		Dir: d.dir,
		CreateTUN: func() (tun.Device, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.tun = tuntest.NewChannelTUN()
			return d.tun.TUN(), nil
		},
		Setup:   func(string, netip.Addr, netip.Prefix) error { return nil },
		Local:   func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")} },
		NewBind: func() conn.Bind { return blockable{conn.NewDefaultBind(), blocked} },
		Probe:   400 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Agent = a
	t.Cleanup(a.Close)
	return d
}

func relayed(s agent.Status) bool { return connected(s) && s.Peers[0].Relayed }
func direct(s agent.Status) bool {
	return connected(s) && !s.Peers[0].Relayed && s.Peers[0].Endpoint != ""
}

// stays checks a condition keeps holding, to catch paths that flap.
func stays(t *testing.T, what string, d *device, ok func(agent.Status) bool) {
	t.Helper()
	for range 40 {
		if s := d.Status(); !ok(s) {
			t.Fatalf("%s did not last: %+v", what, s)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestRelayThenDirectThenRelay(t *testing.T) {
	n := newRelayNetwork(t)
	n.signIn()
	ctx := context.Background()

	var blocked atomic.Bool
	blocked.Store(true)
	var open atomic.Bool
	a := newRoamer(t, &blocked)
	b := newRoamer(t, &open)
	if err := a.Join(ctx, n.url, n.key(true), "a"); err != nil {
		t.Fatal(err)
	}
	if err := b.Join(ctx, n.url, n.key(true), "b"); err != nil {
		t.Fatal(err)
	}

	// No direct path: the devices talk through the relay.
	started := time.Now()
	waitFor(t, "a relayed", a, relayed)
	waitFor(t, "b relayed", b, relayed)
	t.Logf("relayed after %s", time.Since(started).Round(100*time.Millisecond))
	send(t, a, b)
	send(t, b, a)
	stays(t, "the relayed path", a, relayed)

	var list struct {
		Nodes        []struct{ Relay bool }
		RelayedBytes uint64
	}
	n.call("GET", "/api/nodes", "", 200, &list)
	if len(list.Nodes) != 2 || !list.Nodes[0].Relay || !list.Nodes[1].Relay || list.RelayedBytes == 0 {
		t.Fatalf("dashboard: %+v", list)
	}

	// The network opens up: both move to a direct path by themselves.
	blocked.Store(false)
	waitFor(t, "a direct", a, direct)
	waitFor(t, "b direct", b, direct)
	send(t, a, b)
	send(t, b, a)
	stays(t, "the direct path", a, direct)
	stays(t, "the direct path", b, direct)

	// It closes again: both fall back to the relay.
	blocked.Store(true)
	waitFor(t, "a back on the relay", a, relayed)
	waitFor(t, "b back on the relay", b, relayed)
	send(t, a, b)
	send(t, b, a)

	// A removed device is cut off from the relay at once.
	var full struct{ Nodes []struct{ ID, Name string } }
	n.call("GET", "/api/nodes", "", 200, &full)
	n.call("DELETE", "/api/nodes/"+full.Nodes[1].ID, "", 204, nil)
	waitFor(t, "b removed", b, func(s agent.Status) bool { return s.State == agent.StateOff && !s.Relay })
	waitFor(t, "a alone", a, func(s agent.Status) bool { return len(s.Peers) == 0 })
}

func TestStrangersCannotUseRelay(t *testing.T) {
	n := newRelayNetwork(t)
	n.call("GET", "/relay", "", 401, nil)
	n.signIn() // the admin's cookie is not a device token
	n.call("GET", "/relay", "", 401, nil)
}
