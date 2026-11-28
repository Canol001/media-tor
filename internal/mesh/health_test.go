package mesh_test

import (
	"context"
	"net/netip"
	"testing"
	"testing/fstest"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"mediator/internal/mesh/agent"
	"mediator/internal/mesh/proto"
	"mediator/internal/monitor"
)

// monitored is a device that reports the health of a pretend machine.
func monitored(t *testing.T, hostname string) *device {
	t.Helper()
	machine := fstest.MapFS{
		"proc/sys/kernel/hostname": {Data: []byte(hostname)},
		"proc/meminfo":             {Data: []byte("MemTotal: 1000 kB\nMemAvailable: 400 kB\n")},
	}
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
		Monitor: monitor.NewFrom(machine, func(string) (uint64, uint64) { return 100, 40 }, nil),
		Report:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Agent = a
	t.Cleanup(a.Close)
	return d
}

func TestHealthReachesTheManager(t *testing.T) {
	n := newRelayNetwork(t)
	n.signIn()
	ctx := context.Background()
	manager, server := monitored(t, "desk"), monitored(t, "server")
	if err := manager.Join(ctx, n.url, n.key(true), "desk"); err != nil {
		t.Fatal(err)
	}
	if err := server.Join(ctx, n.url, n.key(false), "server"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "pending", server, func(s agent.Status) bool { return s.State == agent.StatePending })

	var list struct {
		Nodes []struct {
			ID, Name string
			Stats    *monitor.Sample
		}
	}
	// A device waiting for approval reports nothing.
	time.Sleep(2500 * time.Millisecond)
	n.call("GET", "/api/nodes", "", 200, &list)
	desk, other := list.Nodes[0].ID, list.Nodes[1].ID
	if list.Nodes[1].Stats != nil {
		t.Fatal("an unapproved device's report was accepted")
	}
	n.call("POST", "/api/nodes/"+other+"/approve", "", 204, nil)
	n.call("POST", "/api/nodes/"+desk+"/manager", `{"manager":true}`, 204, nil)
	waitFor(t, "manager", manager, func(s agent.Status) bool { return s.Manager })

	deadline := time.Now().Add(15 * time.Second)
	for {
		var h proto.Health
		ask(t, manager, "GET", "/devices/"+other+"/stats?range=day", "", 200, &h)
		if h.Latest != nil && h.Details != nil && len(h.History) > 0 {
			if h.Details.Hostname != "server" || h.Latest.MemUsed != 600*1024 || h.Latest.DiskUsed != 60 {
				t.Fatalf("report: %+v %+v", h.Latest, h.Details)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no report arrived: %+v", h)
		}
		time.Sleep(200 * time.Millisecond)
	}
	ask(t, manager, "GET", "/devices", "", 200, &list)
	if list.Nodes[1].Stats == nil {
		t.Fatal("the list has no figures")
	}
	// Only managers may look at other devices.
	ask(t, server, "GET", "/devices/"+desk+"/stats", "", 403, nil)
	ask(t, manager, "GET", "/devices/nothing/stats", "", 404, nil)
	n.call("POST", "/node/stats", "{}", 401, nil)
	n.call("GET", "/api/nodes/"+other+"/stats", "", 200, nil)

	n.call("DELETE", "/api/nodes/"+other, "", 204, nil)
	ask(t, manager, "GET", "/devices/"+other+"/stats", "", 404, nil)
}
