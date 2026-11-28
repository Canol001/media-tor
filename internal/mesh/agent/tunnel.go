package agent

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/device"

	"mediator/internal/mesh/proto"
	"mediator/internal/mesh/relay"
)

// How a peer's path is chosen:
//
// If both devices can use the relay, the connection starts there at once. In
// the background the agent probes the peer's addresses, and moves to a direct
// path when one answers. If the direct path stops answering, it goes back to
// the relay. The connection itself never has to start over.
//
// Without a relay (the coordinator has none, or the peer runs an old version)
// the agent tries the peer's addresses one after another.

const (
	keepalive = 25 // seconds; also keeps router mappings open
	// WireGuard renews a live session about every two minutes.
	handshakeFresh = 3 * time.Minute

	maxLearned = 4 // addresses learned from a peer's own probes
)

type peer struct {
	proto.Peer
	key        relay.Key
	candidates []netip.AddrPort

	// Without a relay.
	next    int
	lastTry time.Time

	// With a relay.
	viaRelay  bool                         // both sides can use it
	learned   []netip.AddrPort             // where the peer's pings came from
	searching time.Time                    // when the search for a direct path began
	probed    time.Time                    // when probes were last sent
	endpoint  string                       // last seen in WireGuard
	since     time.Time                    // when that endpoint was first seen
	answered  map[netip.AddrPort]time.Time // latest pong per address
}

// tunnel is a running WireGuard device. Only one goroutine changes it.
type tunnel struct {
	device  *device.Device
	bind    *bind
	relay   *relay.Client
	prober  *prober
	stop    context.CancelFunc // ends the relay connection, nil before it starts
	address netip.Addr
	subnet  netip.Prefix
	port    int
	retry   time.Duration
	probe   time.Duration
	peers   map[string]*peer // by public key in hex
}

type stats struct {
	endpoint  string
	handshake time.Time
	received  int64
	sent      int64
}

func (s stats) connected() bool {
	return !s.handshake.IsZero() && time.Since(s.handshake) < handshakeFresh
}

func newTunnel(cfg Config, id saved, privateKey []byte, address netip.Addr, subnet netip.Prefix) (*tunnel, error) {
	prober, err := newProber(privateKey)
	if err != nil {
		return nil, err
	}
	tun, err := cfg.CreateTUN()
	if err != nil {
		return nil, fmt.Errorf("create network interface: %w", err)
	}
	name, err := tun.Name()
	if err != nil {
		tun.Close()
		return nil, err
	}
	logger := &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf}
	if cfg.Verbose {
		logger = &device.Logger{Verbosef: log.Printf, Errorf: log.Printf}
	}
	client := relay.NewClient(id.Server, id.Token, tlsConfig(id.Fingerprint))
	b := &bind{Bind: cfg.NewBind(), relay: client, probes: prober}
	dev := device.NewDevice(tun, b, logger) // owns tun now
	t := &tunnel{
		device: dev, bind: b, relay: client, prober: prober,
		address: address, subnet: subnet,
		retry: cfg.Retry, probe: cfg.Probe,
		peers: map[string]*peer{},
	}

	err = dev.IpcSet(fmt.Sprintf("private_key=%x\nlisten_port=%d\n", privateKey, cfg.Port))
	if err == nil {
		err = dev.Up()
	}
	if err == nil {
		err = cfg.Setup(name, address, subnet)
	}
	if err == nil {
		t.port, _, err = t.read()
	}
	if err != nil {
		t.close()
		return nil, fmt.Errorf("start tunnel: %w", err)
	}
	return t, nil
}

// useRelay connects to the relay if not already doing so.
func (t *tunnel) useRelay() {
	if t.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.stop = cancel
	go t.relay.Run(ctx, func(err error) { log.Print("relay: ", err) })
}

func (t *tunnel) close() {
	if t.stop != nil {
		t.stop()
	}
	t.device.Close()
}

// read returns the listening port and the state of every peer.
func (t *tunnel) read() (int, map[string]stats, error) {
	text, err := t.device.IpcGet()
	if err != nil {
		return 0, nil, err
	}
	port, current := 0, ""
	all := map[string]stats{}
	lines := bufio.NewScanner(strings.NewReader(text))
	for lines.Scan() {
		key, value, _ := strings.Cut(lines.Text(), "=")
		s := all[current]
		number, _ := strconv.ParseInt(value, 10, 64)
		switch key {
		case "listen_port":
			port = int(number)
			continue
		case "public_key":
			current = value
			all[current] = stats{}
			continue
		case "endpoint":
			s.endpoint = value
		case "last_handshake_time_sec":
			if number > 0 {
				s.handshake = time.Unix(number, 0)
			}
		case "rx_bytes":
			s.received = number
		case "tx_bytes":
			s.sent = number
		}
		if current != "" {
			all[current] = s
		}
	}
	return port, all, lines.Err()
}

// order puts addresses on one of our own networks first: they are the
// shortest path when both devices are in the same place.
func order(endpoints []netip.AddrPort, local []netip.Prefix) []netip.AddrPort {
	near := func(e netip.AddrPort) int {
		if slices.ContainsFunc(local, func(p netip.Prefix) bool { return p.Contains(e.Addr()) }) {
			return 0
		}
		return 1
	}
	out := slices.Clone(endpoints)
	slices.SortStableFunc(out, func(a, b netip.AddrPort) int { return near(a) - near(b) })
	return out
}

// point changes where WireGuard sends a peer's packets. Switching keepalive
// off and on makes it send one at once, which tells the peer about the change.
func (t *tunnel) point(key string, endpoint string) error {
	var change strings.Builder
	fmt.Fprintf(&change, "public_key=%s\n", key)
	if endpoint != "" {
		fmt.Fprintf(&change, "endpoint=%s\n", endpoint)
	}
	fmt.Fprintf(&change, "persistent_keepalive_interval=0\npublic_key=%s\npersistent_keepalive_interval=%d\n", key, keepalive)
	return t.device.IpcSet(change.String())
}

// setPeers makes the device's peers match the network map. relayOn says
// whether the coordinator offers a relay.
func (t *tunnel) setPeers(list []proto.Peer, local []netip.Prefix, relayOn bool) error {
	_, current, err := t.read()
	if err != nil {
		return err
	}
	var change strings.Builder
	var toRelay []string
	wanted := map[string]bool{}
	for _, in := range list {
		raw, err := proto.ParseKey(in.PublicKey)
		if err != nil || !t.subnet.Contains(in.Address) || in.Address == t.address {
			return fmt.Errorf("the coordinator sent an invalid peer %q", in.Name)
		}
		key := hex.EncodeToString(raw)
		wanted[key] = true
		candidates := order(in.Endpoints, local)

		p := t.peers[key]
		isNew := p == nil
		if isNew {
			p = &peer{key: relay.Key(raw), answered: map[netip.AddrPort]time.Time{}}
			if err := t.prober.allow(p.key); err != nil {
				return fmt.Errorf("peer %q: %w", in.Name, err)
			}
			t.peers[key] = p
		}
		if isNew || p.Address != in.Address {
			fmt.Fprintf(&change, "public_key=%s\nreplace_allowed_ips=true\nallowed_ip=%s/32\n", key, in.Address)
		}
		viaRelay := relayOn && in.Relay
		moved := isNew || viaRelay != p.viaRelay || !slices.Equal(p.candidates, candidates)
		// A new connection starts on the relay. A working one is left alone.
		if viaRelay && (isNew || !p.viaRelay) && !current[key].connected() {
			toRelay = append(toRelay, key)
		}
		p.Peer, p.candidates, p.viaRelay = in, candidates, viaRelay
		if moved {
			// Search again from the start.
			p.next, p.lastTry = 0, time.Time{}
			p.searching, p.probed = time.Now(), time.Time{}
		}
	}
	for key, p := range t.peers {
		if !wanted[key] {
			fmt.Fprintf(&change, "public_key=%s\nremove=true\n", key)
			t.prober.forget(p.key)
			delete(t.peers, key)
		}
	}
	if change.Len() > 0 {
		if err := t.device.IpcSet(change.String()); err != nil {
			return err
		}
	}
	for _, key := range toRelay {
		if err := t.point(key, relayEndpoint{t.peers[key].key}.DstToString()); err != nil {
			return err
		}
	}
	return nil
}

// maintain looks after every peer's path.
func (t *tunnel) maintain() error {
	_, current, err := t.read()
	if err != nil {
		return err
	}
	now := time.Now()
	for key, p := range t.peers {
		if p.viaRelay {
			err = t.steer(key, p, current[key], now)
		} else {
			err = t.rotate(key, p, current[key], now)
		}
		if err != nil {
			return fmt.Errorf("update peer %q: %w", p.Name, err)
		}
	}
	return nil
}

// rotate tries the next address of a peer that is not connected. A connected
// peer is left alone: WireGuard follows it as it moves.
func (t *tunnel) rotate(key string, p *peer, s stats, now time.Time) error {
	if s.connected() || now.Sub(p.lastTry) < t.retry {
		return nil
	}
	p.lastTry = now
	endpoint := ""
	if len(p.candidates) > 0 {
		endpoint = p.candidates[p.next%len(p.candidates)].String()
		p.next++
	}
	return t.point(key, endpoint)
}

// directAddress parses an endpoint that is not the relay.
func directAddress(endpoint string) (netip.AddrPort, bool) {
	a, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()), true
}

// deadAfter is how long a direct path may stay silent: three missed probes.
func (t *tunnel) deadAfter() time.Duration { return t.probe*3 + t.probe/2 }

// steer checks a direct path in use, or searches for one.
func (t *tunnel) steer(key string, p *peer, s stats, now time.Time) error {
	if s.endpoint != p.endpoint {
		if _, wasDirect := directAddress(p.endpoint); wasDirect {
			p.searching = now // the peer moved, so look for a new path eagerly
		}
		p.endpoint, p.since = s.endpoint, now
	}
	if address, direct := directAddress(s.endpoint); direct {
		heard := p.since
		if at := p.answered[address]; at.After(heard) {
			heard = at
		}
		if now.Sub(heard) > t.deadAfter() {
			delete(p.answered, address)
			p.endpoint = relayEndpoint{p.key}.DstToString()
			p.since, p.searching, p.probed = now, now, time.Time{}
			return t.point(key, p.endpoint)
		}
		if now.Sub(p.probed) >= t.probe {
			p.probed = now
			t.prober.ping(p.key, address, t.bind.Bind, t.deadAfter())
		}
		return nil
	}
	// On the relay: search eagerly at first, then now and then.
	every := t.probe / 2
	if now.Sub(p.searching) > 3*t.probe {
		every = 3 * t.probe
	}
	if now.Sub(p.probed) >= every {
		p.probed = now
		for _, address := range append(slices.Clone(p.candidates), p.learned...) {
			t.prober.ping(p.key, address, t.bind.Bind, t.deadAfter())
		}
	}
	return nil
}

// heard acts on a probe that arrived.
func (t *tunnel) heard(e probeEvent) error {
	key := hex.EncodeToString(e.peer[:])
	p := t.peers[key]
	if p == nil || !p.viaRelay || t.subnet.Contains(e.from.Addr()) {
		return nil
	}
	if !e.pong {
		// The peer's pings may come from an address nobody advertised, such as
		// one its router chose. Try it too.
		if !slices.Contains(p.candidates, e.from) && !slices.Contains(p.learned, e.from) {
			p.learned = append(p.learned, e.from)
			if len(p.learned) > maxLearned {
				p.learned = p.learned[1:]
			}
			p.probed = time.Time{}
		}
		return nil
	}
	// A round trip worked.
	now := time.Now()
	p.answered[e.from], p.answered[e.to] = now, now
	if _, direct := directAddress(p.endpoint); direct {
		return nil
	}
	p.endpoint, p.since, p.probed = e.from.String(), now, now
	return t.point(key, p.endpoint)
}
