package agent

import (
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"

	"mediator/internal/mesh/relay"
)

// bind is how WireGuard sends and receives. It wraps the normal UDP transport
// and adds two things: peers whose address is "relay:<key>" are reached
// through the relay, and path probes are taken out of the incoming packets.
type bind struct {
	conn.Bind // UDP
	relay     *relay.Client
	probes    *prober

	mu     sync.Mutex
	closed chan struct{}
}

const relayPrefix = "relay:"

// relayEndpoint is the address of a peer reached through the relay.
type relayEndpoint struct{ key relay.Key }

func (e relayEndpoint) ClearSrc()           {}
func (e relayEndpoint) SrcToString() string { return "" }
func (e relayEndpoint) DstToString() string { return relayPrefix + hex.EncodeToString(e.key[:]) }
func (e relayEndpoint) DstToBytes() []byte  { return e.key[:] }
func (e relayEndpoint) DstIP() netip.Addr   { return netip.Addr{} }
func (e relayEndpoint) SrcIP() netip.Addr   { return netip.Addr{} }

func (b *bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	receivers, actual, err := b.Bind.Open(port)
	if err != nil {
		return nil, 0, err
	}
	for i, receive := range receivers {
		receivers[i] = b.filter(receive)
	}
	closed := make(chan struct{})
	b.mu.Lock()
	b.closed = closed
	b.mu.Unlock()
	return append(receivers, b.fromRelay(closed)), actual, nil
}

// filter hands probes to the prober and hides them from WireGuard, which
// ignores packets of size zero.
func (b *bind) filter(receive conn.ReceiveFunc) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		n, err := receive(packets, sizes, eps)
		for i := range n {
			if sizes[i] > 0 && b.probes.handle(packets[i][:sizes[i]], eps[i], b.Bind) {
				sizes[i] = 0
			}
		}
		return n, err
	}
}

func (b *bind) fromRelay(closed <-chan struct{}) conn.ReceiveFunc {
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		select {
		case p := <-b.relay.Receive():
			sizes[0] = copy(packets[0], p.Data)
			eps[0] = relayEndpoint{p.Peer}
			return 1, nil
		case <-closed:
			return 0, net.ErrClosed
		}
	}
}

func (b *bind) Close() error {
	b.mu.Lock()
	if b.closed != nil {
		close(b.closed)
		b.closed = nil
	}
	b.mu.Unlock()
	return b.Bind.Close()
}

func (b *bind) Send(packets [][]byte, to conn.Endpoint) error {
	if r, ok := to.(relayEndpoint); ok {
		for _, p := range packets {
			b.relay.Send(r.key, p)
		}
		return nil
	}
	return b.Bind.Send(packets, to)
}

func (b *bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	if text, ok := strings.CutPrefix(s, relayPrefix); ok {
		raw, err := hex.DecodeString(text)
		if err != nil || len(raw) != len(relay.Key{}) {
			return nil, conn.ErrWrongEndpointType
		}
		return relayEndpoint{relay.Key(raw)}, nil
	}
	return b.Bind.ParseEndpoint(s)
}
