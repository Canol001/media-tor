package agent

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/netip"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"mediator/internal/mesh/relay"
)

// Probes find out whether a peer can be reached at an address, without
// touching the connection in use. A ping is answered by a pong to wherever it
// came from. Both are signed with a secret only the two devices can compute,
// from one's private key and the other's public key.
//
//	"MTPR" | type (1) | sender's public key (32) | id (12) | signature (16)
//
// WireGuard packets start with a byte from 1 to 4, so the two cannot be confused.

const (
	probePing = 1
	probePong = 2

	idSize    = 12
	macSize   = 16
	signedLen = 4 + 1 + len(relay.Key{}) + idSize
	probeLen  = signedLen + macSize
)

var probeMagic = []byte("MTPR")

type probeID [idSize]byte

type sentProbe struct {
	peer relay.Key
	to   netip.AddrPort
	at   time.Time
}

// probeEvent says a valid ping or pong arrived.
type probeEvent struct {
	peer relay.Key
	from netip.AddrPort
	pong bool
	to   netip.AddrPort // for a pong: where the answered ping was sent
}

type prober struct {
	private *ecdh.PrivateKey
	self    relay.Key
	events  chan probeEvent

	mu      sync.Mutex
	secrets map[relay.Key][]byte
	sent    map[probeID]sentProbe
}

func newProber(privateKey []byte) (*prober, error) {
	private, err := ecdh.X25519().NewPrivateKey(privateKey)
	if err != nil {
		return nil, err
	}
	return &prober{
		private: private,
		self:    relay.Key(private.PublicKey().Bytes()),
		events:  make(chan probeEvent, 64),
		secrets: map[relay.Key][]byte{},
		sent:    map[probeID]sentProbe{},
	}, nil
}

// allow starts accepting probes from a peer.
func (p *prober) allow(peer relay.Key) error {
	public, err := ecdh.X25519().NewPublicKey(peer[:])
	if err != nil {
		return err
	}
	shared, err := p.private.ECDH(public)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, shared)
	mac.Write([]byte("mtnet path probe v1"))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets[peer] = mac.Sum(nil)
	return nil
}

func (p *prober) forget(peer relay.Key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.secrets, peer)
}

func sign(secret, message []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write(message)
	return mac.Sum(nil)[:macSize]
}

func (p *prober) message(kind byte, id probeID, secret []byte) []byte {
	m := make([]byte, 0, probeLen)
	m = append(m, probeMagic...)
	m = append(m, kind)
	m = append(m, p.self[:]...)
	m = append(m, id[:]...)
	return append(m, sign(secret, m)...)
}

// ping sends a probe to one address of a peer.
func (p *prober) ping(peer relay.Key, to netip.AddrPort, udp conn.Bind, expire time.Duration) {
	endpoint, err := udp.ParseEndpoint(to.String())
	if err != nil {
		return
	}
	var id probeID
	rand.Read(id[:])
	now := time.Now()
	p.mu.Lock()
	secret := p.secrets[peer]
	for old, s := range p.sent {
		if now.Sub(s.at) > expire {
			delete(p.sent, old)
		}
	}
	if secret != nil {
		p.sent[id] = sentProbe{peer, to, now}
	}
	p.mu.Unlock()
	if secret != nil {
		// Failing is normal: many addresses cannot be reached.
		_ = udp.Send([][]byte{p.message(probePing, id, secret)}, endpoint)
	}
}

// handle processes a packet if it is a probe, and reports whether it was one.
// It runs on WireGuard's receiving goroutines, so it must not block.
func (p *prober) handle(packet []byte, from conn.Endpoint, udp conn.Bind) bool {
	if !bytes.HasPrefix(packet, probeMagic) {
		return false
	}
	if len(packet) != probeLen {
		return true
	}
	kind := packet[4]
	sender := relay.Key(packet[5 : 5+len(relay.Key{})])
	id := probeID(packet[signedLen-idSize : signedLen])
	address, err := netip.ParseAddrPort(from.DstToString())
	if err != nil {
		return true
	}
	address = netip.AddrPortFrom(address.Addr().Unmap(), address.Port())

	p.mu.Lock()
	secret := p.secrets[sender]
	if secret == nil || !hmac.Equal(packet[signedLen:], sign(secret, packet[:signedLen])) {
		p.mu.Unlock()
		return true
	}
	event := probeEvent{peer: sender, from: address}
	if kind == probePong {
		// Only an answer to a ping we sent counts, and only once.
		s, ok := p.sent[id]
		if !ok || s.peer != sender {
			p.mu.Unlock()
			return true
		}
		delete(p.sent, id)
		event.pong, event.to = true, s.to
	}
	p.mu.Unlock()

	if kind == probePing {
		_ = udp.Send([][]byte{p.message(probePong, id, secret)}, from)
	} else if kind != probePong {
		return true
	}
	select {
	case p.events <- event:
	default:
	}
	return true
}
