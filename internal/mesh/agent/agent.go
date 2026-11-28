// Package agent joins a device to the network and keeps its tunnel in step
// with what the coordinator says.
package agent

import (
	"cmp"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/tun"

	"mediator/internal/mesh/proto"
	"mediator/internal/monitor"
)

// Config sets up an agent. Zero values select the real system.
type Config struct {
	Dir       string           // where identity and settings are kept
	Port      int              // UDP port for WireGuard; 0 picks any
	Advertise []netip.AddrPort // extra addresses other devices can try
	Verbose   bool             // log WireGuard's own messages

	CreateTUN func() (tun.Device, error)
	Setup     func(name string, address netip.Addr, subnet netip.Prefix) error
	Local     func() []netip.Prefix // this machine's network addresses
	Retry     time.Duration         // without a relay, how long to try each peer address
	Probe     time.Duration         // how often a direct path is checked
	NewBind   func() conn.Bind      // the UDP transport

	Monitor *monitor.Collector // reads this device's health; nil sends none
	Report  time.Duration      // how often health is sent to the hub
}

// Connection states.
const (
	StateNotJoined = "not joined"
	StateOff       = "disconnected"
	StateStarting  = "connecting"
	StatePending   = "waiting for approval"
	StateOn        = "connected"
)

// saved is the agent's identity, kept in agent.json.
type saved struct {
	Server      string `json:"server"`
	Fingerprint string `json:"fingerprint"`
	Token       string `json:"token"`
	PrivateKey  string `json:"privateKey"`
	Up          bool   `json:"up"`
}

// PeerStatus is another device as seen from this one.
type PeerStatus struct {
	Name      string     `json:"name"`
	Address   netip.Addr `json:"address"`
	Connected bool       `json:"connected"`
	Relayed   bool       `json:"relayed"` // through the coordinator, not direct
	Endpoint  string     `json:"endpoint"`
	Handshake *time.Time `json:"handshake"`
	Received  int64      `json:"received"`
	Sent      int64      `json:"sent"`
}

// Status describes the agent for the device page and the command line.
type Status struct {
	State   string       `json:"state"`
	Error   string       `json:"error"`
	Server  string       `json:"server"`
	Name    string       `json:"name"`
	Address netip.Addr   `json:"address"`
	Port    int          `json:"port"`
	Subnet  netip.Prefix `json:"subnet"`  // the network's address range
	Manager bool         `json:"manager"` // this device may manage the network
	Relay   bool         `json:"relay"`   // connected to the relay
	Peers   []PeerStatus `json:"peers"`
}

// Agent is safe for use by several goroutines.
type Agent struct {
	cfg Config

	op     sync.Mutex // one join, leave, up or down at a time
	id     saved
	cancel context.CancelFunc // stops the running session, nil if none
	done   chan struct{}

	mu     sync.Mutex
	status Status
}

// New loads the agent's identity. Call Start to connect.
func New(cfg Config) (*Agent, error) {
	if cfg.CreateTUN == nil {
		cfg.CreateTUN = createTUN
	}
	if cfg.Setup == nil {
		cfg.Setup = setupInterface
	}
	if cfg.Local == nil {
		cfg.Local = localPrefixes
	}
	cfg.Retry = cmp.Or(cfg.Retry, 6*time.Second)
	cfg.Probe = cmp.Or(cfg.Probe, 10*time.Second)
	cfg.Report = cmp.Or(cfg.Report, 15*time.Second)
	if cfg.NewBind == nil {
		cfg.NewBind = conn.NewDefaultBind
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	a := &Agent{cfg: cfg, status: Status{State: StateNotJoined, Peers: []PeerStatus{}}}
	raw, err := os.ReadFile(a.file())
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &a.id); err != nil {
		return nil, fmt.Errorf("read %s: %w", a.file(), err)
	}
	a.reset(StateOff)
	return a, nil
}

func (a *Agent) file() string { return filepath.Join(a.cfg.Dir, "agent.json") }

func (a *Agent) save(id saved) error {
	raw, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.file() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.file()); err != nil {
		return err
	}
	a.id = id
	return nil
}

// reset replaces the status after joining, leaving or stopping.
func (a *Agent) reset(state string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status = Status{State: state, Server: a.id.Server, Peers: []PeerStatus{}}
}

// Status returns a copy of the current status.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.status
	s.Peers = slices.Clone(s.Peers)
	return s
}

func (a *Agent) update(change func(*Status)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	before := a.status.State + a.status.Error
	change(&a.status)
	if after := a.status.State + a.status.Error; after != before {
		log.Print(strings.TrimSuffix(a.status.State+": "+a.status.Error, ": "))
	}
}

// Start connects if the device was connected when it last ran.
func (a *Agent) Start() {
	a.op.Lock()
	defer a.op.Unlock()
	if a.id.Up {
		a.start()
	}
}

// Close disconnects without forgetting that the device should be connected.
func (a *Agent) Close() {
	a.op.Lock()
	defer a.op.Unlock()
	a.stop()
}

// Join enrols this device with a coordinator and connects.
func (a *Agent) Join(ctx context.Context, server, invite, name string) error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.id.Token != "" {
		return errors.New("this device has already joined; leave that network first")
	}
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if !strings.Contains(server, "://") {
		server = "https://" + server
	}
	if u, err := url.Parse(server); err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" {
		return errors.New("the server address should look like https://203.0.113.5:8443")
	}
	_, fingerprint, err := proto.SplitInvite(invite)
	if err != nil {
		return err
	}
	if name == "" {
		name, _ = os.Hostname() // the coordinator supplies a name if empty
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	var out proto.RegisterResponse
	err = newClient(server, fingerprint, "").call(ctx, http.MethodPost, "/node/register", proto.RegisterRequest{
		Key:       strings.TrimSpace(invite),
		Name:      name,
		OS:        runtime.GOOS,
		PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()),
	}, &out)
	if err != nil {
		return err
	}
	err = a.save(saved{
		Server:      server,
		Fingerprint: fingerprint,
		Token:       out.Token,
		PrivateKey:  base64.StdEncoding.EncodeToString(key.Bytes()),
		Up:          true,
	})
	if err != nil {
		return err
	}
	a.start()
	return nil
}

// Up connects.
func (a *Agent) Up() error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.id.Token == "" {
		return errors.New("this device has not joined a network")
	}
	id := a.id
	id.Up = true
	if err := a.save(id); err != nil {
		return err
	}
	a.start()
	return nil
}

// Down disconnects and stays disconnected after a restart.
func (a *Agent) Down() error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.id.Token == "" {
		return errors.New("this device has not joined a network")
	}
	id := a.id
	id.Up = false
	if err := a.save(id); err != nil {
		return err
	}
	a.stop()
	return nil
}

// Leave disconnects and deletes this device's identity.
func (a *Agent) Leave(ctx context.Context) error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.id.Token == "" {
		return nil
	}
	a.stop()
	// Best effort: the admin can also remove the device in the dashboard.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c := newClient(a.id.Server, a.id.Fingerprint, a.id.Token)
	if err := c.call(ctx, http.MethodDelete, "/node/self", nil, nil); err != nil {
		log.Print("could not tell the coordinator: ", err)
	}
	if err := os.Remove(a.file()); err != nil {
		return err
	}
	a.id = saved{}
	a.reset(StateNotJoined)
	return nil
}

// start begins a session. The caller holds a.op.
func (a *Agent) start() {
	if a.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel, a.done = cancel, make(chan struct{})
	a.reset(StateStarting)
	id, done := a.id, a.done
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		a.reportHealth(ctx, id)
	}()
	go func() {
		a.run(ctx, id)
		<-reported
		close(done)
	}()
}

// stop ends the session and waits for the tunnel to close. The caller holds a.op.
func (a *Agent) stop() {
	if a.cancel == nil {
		return
	}
	a.cancel()
	<-a.done
	a.cancel = nil
	a.reset(StateOff)
}

type answer struct {
	response proto.SyncResponse
	err      error
}

// run is one session: it keeps asking the coordinator for the network map and
// applies it. If the coordinator is unreachable, existing connections carry on.
func (a *Agent) run(ctx context.Context, id saved) {
	var t *tunnel
	closeTunnel := func() {
		if t != nil {
			t.close()
			t = nil
		}
		a.update(func(s *Status) {
			s.Peers, s.Address, s.Port, s.Relay = []PeerStatus{}, netip.Addr{}, 0, false
			s.Subnet, s.Manager = netip.Prefix{}, false
		})
	}
	defer closeTunnel()

	privateKey, err := proto.ParseKey(id.PrivateKey)
	if err != nil {
		a.update(func(s *Status) { s.State, s.Error = StateOff, err.Error() })
		return
	}
	c := newClient(id.Server, id.Fingerprint, id.Token)
	defer c.http.CloseIdleConnections()

	answers := make(chan answer, 1)
	var version int64
	ask := func() {
		request := proto.SyncRequest{Version: version, ListenPort: a.cfg.Port, Advertise: a.cfg.Advertise, Relay: true}
		if t != nil {
			request.ListenPort = t.port
		}
		for _, p := range a.cfg.Local() {
			request.Addresses = append(request.Addresses, p.Addr())
		}
		go func() {
			var out proto.SyncResponse
			err := c.call(ctx, http.MethodPost, "/node/sync", request, &out)
			answers <- answer{out, err}
		}()
	}

	var delay time.Duration
	var again <-chan time.Time // set while waiting to retry
	fail := func(err error) {
		delay = min(max(2*delay, time.Second), 30*time.Second)
		again = time.After(delay)
		a.update(func(s *Status) { s.Error = err.Error() })
	}
	tick := time.NewTicker(min(time.Second, a.cfg.Probe/4))
	defer tick.Stop()

	ask()
	for {
		var probes <-chan probeEvent // nil, so never ready, without a tunnel
		if t != nil {
			probes = t.prober.events
		}
		select {
		case e := <-probes:
			if err := t.heard(e); err != nil {
				log.Print(err)
			}

		case <-ctx.Done():
			return

		case <-again:
			again = nil
			ask()

		case got := <-answers:
			if ctx.Err() != nil {
				return
			}
			if got.err != nil {
				var r *refusal
				if errors.As(got.err, &r) && r.status == http.StatusUnauthorized {
					closeTunnel() // removed from the network
					a.update(func(s *Status) { s.State = StateOff })
					version = 0
				}
				fail(got.err)
				continue
			}
			m := got.response
			if !m.Approved {
				closeTunnel()
				a.update(func(s *Status) { s.State, s.Error, s.Name = StatePending, "", m.Name })
				version, delay = m.Version, 0
				ask()
				continue
			}
			if err := validate(m); err != nil {
				fail(err)
				continue
			}
			if t != nil && (t.address != m.Address || t.subnet != m.Subnet) {
				closeTunnel()
			}
			if t == nil {
				a.update(func(s *Status) { s.State, s.Name = StateStarting, m.Name })
				if t, err = newTunnel(a.cfg, id, privateKey, m.Address, m.Subnet); err != nil {
					version = 0
					fail(err)
					continue
				}
			}
			if m.Relay {
				t.useRelay()
			}
			err := t.setPeers(m.Peers, a.cfg.Local(), m.Relay)
			if err == nil {
				err = t.maintain()
			}
			if err != nil {
				version = 0
				fail(err)
				continue
			}
			version, delay = m.Version, 0
			a.update(func(s *Status) {
				s.State, s.Error, s.Name, s.Address, s.Port = StateOn, "", m.Name, m.Address, t.port
				s.Subnet, s.Manager = m.Subnet, m.Manager
			})
			a.report(t)
			ask()

		case <-tick.C:
			if t == nil {
				continue
			}
			if err := t.maintain(); err != nil {
				log.Print(err)
			}
			a.report(t)
		}
	}
}

// validate stops a faulty coordinator from redirecting ordinary traffic into
// the tunnel: only a private address range may be routed.
func validate(m proto.SyncResponse) error {
	s := m.Subnet
	if !s.IsValid() || !s.Addr().Is4() || !s.Addr().IsPrivate() || s.Bits() < 8 || !s.Contains(m.Address) {
		return fmt.Errorf("the coordinator sent an unsafe network range %s", s)
	}
	return nil
}

// report copies the tunnel's peer states into the status.
func (a *Agent) report(t *tunnel) {
	_, current, err := t.read()
	if err != nil {
		log.Print(err)
		return
	}
	peers := make([]PeerStatus, 0, len(t.peers))
	for key, p := range t.peers {
		s := current[key]
		info := PeerStatus{Name: p.Name, Address: p.Address, Connected: s.connected(), Received: s.received, Sent: s.sent}
		if info.Connected {
			if info.Relayed = strings.HasPrefix(s.endpoint, relayPrefix); !info.Relayed {
				info.Endpoint = s.endpoint
			}
		}
		if !s.handshake.IsZero() {
			info.Handshake = &s.handshake
		}
		peers = append(peers, info)
	}
	slices.SortFunc(peers, func(x, y PeerStatus) int { return strings.Compare(x.Name, y.Name) })
	a.update(func(s *Status) { s.Peers, s.Relay = peers, t.relay.Connected() })
}
