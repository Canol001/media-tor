package agent

import (
	"crypto/ecdh"
	"crypto/rand"
	"net/netip"
	"testing"

	"golang.zx2c4.com/wireguard/conn"
)

type recorder struct {
	conn.Bind
	sent [][]byte
}

func (r *recorder) Send(packets [][]byte, _ conn.Endpoint) error {
	r.sent = append(r.sent, packets...)
	return nil
}

func testProber(t *testing.T) *prober {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newProber(key.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbesNeedTheRightKeys(t *testing.T) {
	a, b, stranger := testProber(t), testProber(t), testProber(t)
	for _, pair := range [][2]*prober{{a, b}, {b, a}, {stranger, b}} {
		if err := pair[0].allow(pair[1].self); err != nil {
			t.Fatal(err)
		}
	}
	udp := &recorder{Bind: conn.NewStdNetBind()}
	from, err := udp.ParseEndpoint("192.0.2.7:41820")
	if err != nil {
		t.Fatal(err)
	}
	a.ping(b.self, mustAddr(t, from), udp, 1<<40)
	ping := udp.sent[0]

	// A stranger b was never told about gets no answer.
	stranger.ping(b.self, mustAddr(t, from), udp, 1<<40)
	forged := udp.sent[1]
	udp.sent = nil
	for name, packet := range map[string][]byte{
		"stranger": forged,
		"altered":  append(append([]byte{}, ping[:len(ping)-1]...), ping[len(ping)-1]^1),
		"short":    ping[:20],
	} {
		if !b.handle(packet, from, udp) {
			t.Errorf("%s: not consumed", name)
		}
		if len(udp.sent) != 0 || len(b.events) != 0 {
			t.Fatalf("%s: accepted", name)
		}
	}
	if b.handle([]byte{4, 0, 0, 0, 1, 2, 3}, from, udp) {
		t.Error("a WireGuard packet was taken for a probe")
	}

	b.handle(ping, from, udp)
	if len(udp.sent) != 1 || (<-b.events).pong {
		t.Fatal("a good ping was not answered")
	}
	pong := udp.sent[0]
	a.handle(pong, from, udp)
	if e := <-a.events; !e.pong || e.peer != b.self {
		t.Fatalf("event %+v", e)
	}
	a.handle(pong, from, udp)
	if len(a.events) != 0 {
		t.Error("a repeated pong counted twice")
	}
}

func TestVirtualInterfaces(t *testing.T) {
	for _, name := range []string{"mtnet0", "wg0", "docker0", "br-1a2b", "veth9", "tun0", "tailscale0"} {
		if !virtual(name) {
			t.Errorf("%s should be skipped", name)
		}
	}
	for _, name := range []string{"eth0", "ens3", "enp0s31f6", "wlp3s0", "wlan0", "ppp0", "Wi-Fi"} {
		if virtual(name) {
			t.Errorf("%s should be used", name)
		}
	}
}

func mustAddr(t *testing.T, e conn.Endpoint) netip.AddrPort {
	t.Helper()
	a, err := netip.ParseAddrPort(e.DstToString())
	if err != nil {
		t.Fatal(err)
	}
	return a
}
