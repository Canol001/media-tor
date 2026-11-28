// Package coordinator keeps the list of devices, hands each approved device
// the public keys and likely addresses of the others, and serves the admin
// dashboard. It never sees private keys or any traffic between devices.
package coordinator

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mediator/internal/auth"
	"mediator/internal/mesh/proto"
	"mediator/internal/mesh/relay"
)

//go:embed web
var webFiles embed.FS

const (
	// AdminUser is the only dashboard account.
	AdminUser = "admin"

	keyLifetime  = time.Hour
	pollLength   = 50 * time.Second
	onlineWithin = pollLength + 25*time.Second
	maxAddresses = 16
	maxAdvertise = 4
)

var (
	errKey       = errors.New("the join key is wrong, used or expired")
	errDuplicate = errors.New("this device is already registered; remove it in the dashboard first")
	errFull      = errors.New("the network has no free addresses")
	errNoDevice  = errors.New("no such device")
)

type node struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	OS        string     `json:"os"`
	PublicKey string     `json:"publicKey"`
	Address   netip.Addr `json:"address"`
	TokenHash string     `json:"tokenHash"`
	Approved  bool       `json:"approved"`
	Manager   bool       `json:"manager"` // may manage the network from the device itself
	Created   time.Time  `json:"created"`
}

type joinKey struct {
	Hash        string    `json:"hash"`
	Expires     time.Time `json:"expires"`
	AutoApprove bool      `json:"autoApprove"`
}

type state struct {
	Subnet netip.Prefix `json:"subnet"`
	Nodes  []*node      `json:"nodes"`
	Keys   []joinKey    `json:"keys"`
}

// presence is what is known about a device only while it keeps in touch.
type presence struct {
	endpoints []netip.AddrPort
	relay     bool // the device can use the relay
	lastSeen  time.Time
}

// Coordinator is safe for use by many requests at once.
type Coordinator struct {
	path        string
	auth        *auth.Store
	fingerprint string        // of a self-signed certificate, else empty
	relay       *relay.Server // nil if there is no relay

	mu      sync.Mutex
	state   state
	present map[string]presence
	health  map[string]*health
	version int64         // changes whenever any device's view changes
	changed chan struct{} // closed and replaced on each change
}

// New loads the coordinator's data from dir. subnet is used only the first
// time. fingerprint is added to join keys when the certificate is self-signed.
func New(dir string, subnet netip.Prefix, fingerprint string) (*Coordinator, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &Coordinator{
		path:        filepath.Join(dir, "network.json"),
		auth:        auth.New(dir),
		fingerprint: fingerprint,
		present:     map[string]presence{},
		health:      map[string]*health{},
		// Starting from the clock means a restart never repeats a version.
		version: time.Now().UnixNano(),
		changed: make(chan struct{}),
	}
	raw, err := os.ReadFile(c.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		subnet = subnet.Masked()
		if !subnet.Addr().Is4() || !subnet.Addr().IsPrivate() || subnet.Bits() < 8 || subnet.Bits() > 29 {
			return nil, fmt.Errorf("subnet %s must be a private IPv4 range between /8 and /29", subnet)
		}
		c.state.Subnet = subnet
		return c, c.save()
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(raw, &c.state); err != nil {
		return nil, fmt.Errorf("read %s: %w", c.path, err)
	}
	return c, nil
}

// EnableRelay offers a relay to devices. Call it before Handler.
func (c *Coordinator) EnableRelay(r *relay.Server) { c.relay = r }

// Subnet is the address range devices are given.
func (c *Coordinator) Subnet() netip.Prefix {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Subnet
}

// save writes the data file. The caller holds c.mu, or no one else has c yet.
func (c *Coordinator) save() error {
	raw, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// notify wakes every waiting device. The caller holds c.mu.
func (c *Coordinator) notify() {
	c.version++
	close(c.changed)
	c.changed = make(chan struct{})
}

// find returns the first device matching ok. The caller holds c.mu.
func (c *Coordinator) find(ok func(*node) bool) *node {
	if i := slices.IndexFunc(c.state.Nodes, ok); i >= 0 {
		return c.state.Nodes[i]
	}
	return nil
}

// newKey creates a single-use join key.
func (c *Coordinator) newKey(autoApprove bool) (string, time.Time, error) {
	secret := "mtk_" + rand.Text()
	expires := time.Now().Add(keyLifetime)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Keys = slices.DeleteFunc(c.state.Keys, func(k joinKey) bool { return time.Now().After(k.Expires) })
	c.state.Keys = append(c.state.Keys, joinKey{proto.Hash(secret), expires, autoApprove})
	if err := c.save(); err != nil {
		return "", time.Time{}, err
	}
	if c.fingerprint != "" {
		secret += "." + c.fingerprint
	}
	return secret, expires, nil
}

func (c *Coordinator) register(in proto.RegisterRequest) (string, error) {
	if _, err := proto.ParseKey(in.PublicKey); err != nil {
		return "", err
	}
	secret, _, err := proto.SplitInvite(in.Key)
	if err != nil {
		return "", errKey
	}
	hash := proto.Hash(secret)
	token := rand.Text()

	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.state.Keys, func(k joinKey) bool {
		return k.Hash == hash && time.Now().Before(k.Expires)
	})
	if i < 0 {
		return "", errKey
	}
	if c.find(func(n *node) bool { return n.PublicKey == in.PublicKey }) != nil {
		return "", errDuplicate
	}
	address, ok := c.freeAddress()
	if !ok {
		return "", errFull
	}
	n := &node{
		ID:        strings.ToLower(rand.Text()),
		Name:      c.freeName(in.Name),
		OS:        clip(in.OS, 20),
		PublicKey: in.PublicKey,
		Address:   address,
		TokenHash: proto.Hash(token),
		Approved:  c.state.Keys[i].AutoApprove,
		Created:   time.Now(),
	}
	c.state.Keys = slices.Delete(c.state.Keys, i, i+1)
	c.state.Nodes = append(c.state.Nodes, n)
	if err := c.save(); err != nil {
		return "", err
	}
	if n.Approved {
		c.notify()
	}
	return token, nil
}

// freeAddress returns the lowest unused address. The caller holds c.mu.
func (c *Coordinator) freeAddress() (netip.Addr, bool) {
	used := map[netip.Addr]bool{}
	for _, n := range c.state.Nodes {
		used[n.Address] = true
	}
	subnet := c.state.Subnet
	// Skips the first address and stops before the last (broadcast).
	for a := subnet.Addr().Next(); subnet.Contains(a.Next()); a = a.Next() {
		if !used[a] {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// freeName turns a requested name into a unique one usable as a DNS label.
// The caller holds c.mu.
func (c *Coordinator) freeName(want string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		default:
			return '-'
		}
	}, strings.ToLower(want))
	clean = strings.Trim(clip(clean, 40), "-")
	if clean == "" {
		clean = "device"
	}
	name := clean
	for i := 2; c.find(func(n *node) bool { return n.Name == name }) != nil; i++ {
		name = fmt.Sprintf("%s-%d", clean, i)
	}
	return name
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (c *Coordinator) approve(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.find(func(n *node) bool { return n.ID == id })
	if n == nil {
		return errNoDevice
	}
	if n.Approved {
		return nil
	}
	n.Approved = true
	if err := c.save(); err != nil {
		return err
	}
	c.notify()
	return nil
}

// setManager lets a device manage the network, or stops it. Only the
// dashboard can do this.
func (c *Coordinator) setManager(id string, manager bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.find(func(n *node) bool { return n.ID == id })
	if n == nil {
		return errNoDevice
	}
	if n.Manager == manager {
		return nil
	}
	n.Manager = manager
	if err := c.save(); err != nil {
		return err
	}
	c.notify()
	return nil
}

func (c *Coordinator) remove(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(c.state.Nodes, func(n *node) bool { return n.ID == id })
	if i < 0 {
		return errNoDevice
	}
	if key, err := proto.ParseKey(c.state.Nodes[i].PublicKey); err == nil && c.relay != nil {
		c.relay.Drop(relay.Key(key))
	}
	c.state.Nodes = slices.Delete(c.state.Nodes, i, i+1)
	delete(c.present, id)
	delete(c.health, id)
	// Wake devices even if saving fails: they must forget this one now.
	defer c.notify()
	return c.save()
}

// endpoints lists the addresses at which a device might be reached, most
// specific first. observed is the address its request came from.
func (c *Coordinator) endpoints(in proto.SyncRequest, observed netip.Addr) []netip.AddrPort {
	var out []netip.AddrPort
	add := func(e netip.AddrPort) {
		e = netip.AddrPortFrom(e.Addr().Unmap().WithZone(""), e.Port())
		a := e.Addr()
		usable := a.IsValid() && e.Port() != 0 && !a.IsUnspecified() && !a.IsMulticast() &&
			!a.IsLinkLocalUnicast() && !c.state.Subnet.Contains(a)
		if usable && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	for _, e := range in.Advertise[:min(len(in.Advertise), maxAdvertise)] {
		add(e)
	}
	if in.ListenPort > 0 && in.ListenPort <= 65535 {
		port := uint16(in.ListenPort)
		// A guess: right when the device has a public address or its router
		// keeps the port number.
		if !observed.IsLoopback() {
			add(netip.AddrPortFrom(observed, port))
		}
		for _, a := range in.Addresses[:min(len(in.Addresses), maxAddresses)] {
			add(netip.AddrPortFrom(a, port))
		}
	}
	return out
}

// view builds the network map for one device. The caller holds c.mu.
func (c *Coordinator) view(n *node) proto.SyncResponse {
	out := proto.SyncResponse{
		Version:  c.version,
		Approved: n.Approved,
		Name:     n.Name,
		Peers:    []proto.Peer{},
		Relay:    c.relay != nil,
	}
	if !n.Approved {
		return out
	}
	out.Address, out.Subnet, out.Manager = n.Address, c.state.Subnet, n.Manager
	for _, other := range c.state.Nodes {
		if other.ID == n.ID || !other.Approved {
			continue
		}
		out.Peers = append(out.Peers, proto.Peer{
			Name:      other.Name,
			PublicKey: other.PublicKey,
			Address:   other.Address,
			Endpoints: c.present[other.ID].endpoints,
			Relay:     c.present[other.ID].relay,
		})
	}
	return out
}
