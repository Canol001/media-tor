// Package mesh_test runs a coordinator and agents together. The agents use
// real WireGuard over this machine's loopback, with an in-memory interface in
// place of the Linux one.
package mesh_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"mediator/internal/auth"
	"mediator/internal/mesh/agent"
	"mediator/internal/mesh/coordinator"
	"mediator/internal/mesh/relay"
)

type network struct {
	t           *testing.T
	url         string
	fingerprint string
	admin       *http.Client
}

// newNetwork starts a coordinator without a relay, newRelayNetwork with one.
func newNetwork(t *testing.T) *network      { t.Helper(); return startNetwork(t, nil) }
func newRelayNetwork(t *testing.T) *network { t.Helper(); return startNetwork(t, relay.NewServer(0)) }

func startNetwork(t *testing.T, forwarder *relay.Server) *network {
	t.Helper()
	dir := t.TempDir()
	cert, fingerprint, err := coordinator.SelfSigned(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := coordinator.New(dir, netip.MustParsePrefix("10.77.0.0/16"), fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.New(dir).SetPassword(coordinator.AdminUser, "admin-password", true); err != nil {
		t.Fatal(err)
	}
	if forwarder != nil {
		c.EnableRelay(forwarder)
	}
	h, err := c.Handler()
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	// Like the real server: HTTP/2, and a read timeout that long requests and
	// relay connections must outlive.
	ts.EnableHTTP2 = true
	ts.Config.ReadTimeout = 2 * time.Second
	ts.StartTLS()
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	admin := ts.Client()
	admin.Jar = jar
	return &network{t, ts.URL, fingerprint, admin}
}

func (n *network) call(method, path, body string, want int, out any) {
	n.t.Helper()
	req, err := http.NewRequest(method, n.url+path, strings.NewReader(body))
	if err != nil {
		n.t.Fatal(err)
	}
	res, err := n.admin.Do(req)
	if err != nil {
		n.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		n.t.Fatal(err)
	}
	if res.StatusCode != want {
		n.t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			n.t.Fatal(err)
		}
	}
}

func (n *network) signIn() {
	n.t.Helper()
	n.call("POST", "/api/login", `{"password":"admin-password"}`, 204, nil)
}

func (n *network) key(auto bool) string {
	n.t.Helper()
	var out struct{ Key string }
	body, _ := json.Marshal(map[string]bool{"autoApprove": auto})
	n.call("POST", "/api/keys", string(body), 200, &out)
	return out.Key
}

type device struct {
	*agent.Agent
	dir string

	mu  sync.Mutex
	tun *tuntest.ChannelTUN
}

func (d *device) interfaceNow() *tuntest.ChannelTUN {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tun
}

func newDevice(t *testing.T, dir string, advertise ...netip.AddrPort) *device {
	t.Helper()
	d := &device{dir: dir}
	a, err := agent.New(agent.Config{
		Dir:       dir,
		Advertise: advertise,
		CreateTUN: func() (tun.Device, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.tun = tuntest.NewChannelTUN()
			return d.tun.TUN(), nil
		},
		Setup: func(string, netip.Addr, netip.Prefix) error { return nil },
		Local: func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")} },
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Agent = a
	t.Cleanup(a.Close)
	return d
}

func waitFor(t *testing.T, what string, d *device, ok func(agent.Status) bool) agent.Status {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		s := d.Status()
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %+v", what, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func connected(s agent.Status) bool {
	return s.State == agent.StateOn && len(s.Peers) == 1 && s.Peers[0].Connected
}

// send passes one packet from a to b through the encrypted tunnel.
func send(t *testing.T, a, b *device) {
	t.Helper()
	packet := tuntest.Ping(b.Status().Address, a.Status().Address)
	select {
	case a.interfaceNow().Outbound <- packet:
	case <-time.After(5 * time.Second):
		t.Fatal("the sender did not take the packet")
	}
	select {
	case got := <-b.interfaceNow().Inbound:
		if !bytes.Equal(got, packet) {
			t.Fatal("the packet changed on the way")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the packet did not arrive")
	}
}

func TestDevicesConnect(t *testing.T) {
	n := newNetwork(t)
	n.signIn()
	ctx := context.Background()

	// The first address offered for each device is wrong, so the agents
	// have to move on to the one that works.
	wrong := netip.MustParseAddrPort("127.0.0.2:9")
	a := newDevice(t, t.TempDir(), wrong)
	b := newDevice(t, t.TempDir(), wrong)

	if err := a.Join(ctx, n.url, n.key(true), "Laptop One!"); err != nil {
		t.Fatal(err)
	}
	if err := b.Join(ctx, n.url, n.key(false), "Laptop One!"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b to wait", b, func(s agent.Status) bool { return s.State == agent.StatePending })
	first := waitFor(t, "a alone", a, func(s agent.Status) bool { return s.State == agent.StateOn })
	if len(first.Peers) != 0 {
		t.Fatalf("an unapproved device is visible: %+v", first.Peers)
	}

	var list struct {
		Nodes []struct {
			ID, Name string
			Approved bool
		}
	}
	n.call("GET", "/api/nodes", "", 200, &list)
	if len(list.Nodes) != 2 || list.Nodes[0].Name != "laptop-one" || list.Nodes[1].Name != "laptop-one-2" {
		t.Fatalf("devices: %+v", list.Nodes)
	}
	n.call("POST", "/api/nodes/"+list.Nodes[1].ID+"/approve", "", 204, nil)

	sa := waitFor(t, "a connected", a, connected)
	sb := waitFor(t, "b connected", b, connected)
	if sa.Address == sb.Address || sa.Peers[0].Address != sb.Address {
		t.Fatalf("addresses: %s and %s", sa.Address, sb.Address)
	}
	send(t, a, b)
	send(t, b, a)

	// Disconnect, restart the agent and reconnect: the identity is kept.
	if err := b.Down(); err != nil {
		t.Fatal(err)
	}
	if s := b.Status(); s.State != agent.StateOff {
		t.Fatalf("after down: %+v", s)
	}
	b.Close()
	b = newDevice(t, b.dir)
	b.Start()
	if s := b.Status(); s.State != agent.StateOff {
		t.Fatalf("a disconnected device reconnected after a restart: %+v", s)
	}
	if err := b.Up(); err != nil {
		t.Fatal(err)
	}
	if again := waitFor(t, "b back", b, connected); again.Address != sb.Address {
		t.Fatalf("address changed from %s to %s", sb.Address, again.Address)
	}
	waitFor(t, "a back", a, connected)

	// Removal takes effect on both sides.
	n.call("DELETE", "/api/nodes/"+list.Nodes[1].ID, "", 204, nil)
	waitFor(t, "a to drop b", a, func(s agent.Status) bool { return len(s.Peers) == 0 })
	waitFor(t, "b to stop", b, func(s agent.Status) bool {
		return s.State == agent.StateOff && len(s.Peers) == 0 && s.Error != ""
	})

	if err := a.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	n.call("GET", "/api/nodes", "", 200, &list)
	if len(list.Nodes) != 0 || a.Status().State != agent.StateNotJoined {
		t.Fatalf("after leaving: %+v %+v", list.Nodes, a.Status())
	}
}

func TestJoinRefusals(t *testing.T) {
	n := newNetwork(t)
	n.signIn()
	ctx := context.Background()
	used := n.key(true)
	if err := newDevice(t, t.TempDir()).Join(ctx, n.url, used, "one"); err != nil {
		t.Fatal(err)
	}
	good := n.key(true)
	secret, _, _ := strings.Cut(good, ".")
	d := newDevice(t, t.TempDir())
	for name, c := range map[string]struct{ server, key, want string }{
		"used key":          {n.url, used, "used or expired"},
		"made-up key":       {n.url, "mtk_nothing." + n.fingerprint, "used or expired"},
		"wrong certificate": {n.url, secret + "." + strings.Repeat("0", 64), "does not match"},
		"no fingerprint":    {n.url, secret, "certificate"},
		"unencrypted":       {strings.Replace(n.url, "https", "http", 1), good, "https://"},
	} {
		err := d.Join(ctx, c.server, c.key, "two")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := d.Join(ctx, n.url, good, "two"); err != nil {
		t.Fatal("the unused key stopped working: ", err)
	}
	if err := d.Join(ctx, n.url, n.key(true), "three"); err == nil {
		t.Error("joined twice")
	}
}

func TestAccessNeeded(t *testing.T) {
	n := newNetwork(t)
	for _, r := range [][2]string{
		{"GET", "/api/nodes"}, {"POST", "/api/keys"}, {"POST", "/api/nodes/x/approve"},
		{"DELETE", "/api/nodes/x"}, {"POST", "/node/sync"}, {"DELETE", "/node/self"},
	} {
		n.call(r[0], r[1], "{}", 401, nil)
	}
	n.call("POST", "/api/login", `{"password":"wrong"}`, 401, nil)

	for _, r := range [][2]string{
		{"GET", "/node/manage/devices"}, {"POST", "/node/manage/keys"},
		{"POST", "/node/manage/devices/x/approve"}, {"DELETE", "/node/manage/devices/x"},
		{"POST", "/api/nodes/x/manager"},
	} {
		n.call(r[0], r[1], "{}", 401, nil)
	}
}

// ask sends a request to a device's control API, as the web app does.
func ask(t *testing.T, d *device, method, path, body string, want int, out any) {
	t.Helper()
	w := httptest.NewRecorder()
	d.Handler().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	if w.Code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, w.Code, want, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManagingFromADevice(t *testing.T) {
	n := newRelayNetwork(t)
	n.signIn()
	ctx := context.Background()
	a, b := newDevice(t, t.TempDir()), newDevice(t, t.TempDir())
	ask(t, a, "GET", "/devices", "", 409, nil) // not joined yet
	if err := a.Join(ctx, n.url, n.key(true), "mine"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a on", a, func(s agent.Status) bool { return s.State == agent.StateOn })
	ask(t, a, "GET", "/devices", "", 403, nil) // not allowed yet
	ask(t, a, "POST", "/keys", "{}", 403, nil)

	type list struct {
		Nodes []struct {
			ID, Name          string
			Approved, Manager bool
		}
	}
	var all list
	n.call("GET", "/api/nodes", "", 200, &all)
	mine := all.Nodes[0].ID
	n.call("POST", "/api/nodes/"+mine+"/manager", `{"manager":true}`, 204, nil)
	status := waitFor(t, "permission", a, func(s agent.Status) bool { return s.Manager })
	if status.Subnet != netip.MustParsePrefix("10.77.0.0/16") {
		t.Fatalf("subnet %s", status.Subnet)
	}

	// The manager adds a device, approves it and removes it.
	var key struct{ Key string }
	ask(t, a, "POST", "/keys", `{"autoApprove":false}`, 200, &key)
	if err := b.Join(ctx, n.url, key.Key, "other"); err != nil {
		t.Fatal(err)
	}
	ask(t, a, "GET", "/devices", "", 200, &all)
	if len(all.Nodes) != 2 || all.Nodes[1].Approved || all.Nodes[1].Manager {
		t.Fatalf("devices %+v", all.Nodes)
	}
	other := all.Nodes[1].ID
	ask(t, a, "POST", "/devices/"+other+"/approve", "", 204, nil)
	waitFor(t, "b on", b, func(s agent.Status) bool { return s.State == agent.StateOn })
	// Being on the network does not make a device a manager, and a manager
	// cannot hand the permission on.
	ask(t, b, "DELETE", "/devices/"+mine, "", 403, nil)
	ask(t, a, "POST", "/devices/"+other+"/manager", `{"manager":true}`, 404, nil)
	ask(t, a, "DELETE", "/devices/nothing", "", 404, nil)
	ask(t, a, "DELETE", "/devices/"+other, "", 204, nil)
	waitFor(t, "b out", b, func(s agent.Status) bool { return s.State == agent.StateOff })

	// Permission can be withdrawn.
	n.call("POST", "/api/nodes/"+mine+"/manager", `{"manager":false}`, 204, nil)
	waitFor(t, "withdrawn", a, func(s agent.Status) bool { return !s.Manager })
	ask(t, a, "GET", "/devices", "", 403, nil)
}
