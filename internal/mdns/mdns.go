// Package mdns answers for one name, such as "mediator.local", on the local
// network, so that devices find the server without knowing its number. It
// works beside the system's own name service, which keeps the computer's name.
package mdns

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const (
	port       = 5353
	ttl        = 120                       // seconds others may remember the answer
	cacheFlush = dnsmessage.Class(1 << 15) // "this replaces what you knew"
	unicast    = dnsmessage.Class(1 << 15) // in a question: "answer me alone"
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: port}

// Serve answers queries for name until ctx ends.
func Serve(ctx context.Context, name string, local func() []netip.Prefix) error {
	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		return err
	}
	defer conn.Close()
	packets := ipv4.NewPacketConn(conn)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Networks come and go, for example when Wi-Fi connects after the start.
	go func() {
		for {
			join(packets)
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}()
	// Answers must carry this to be accepted.
	_ = packets.SetMulticastTTL(255)
	context.AfterFunc(ctx, func() { conn.Close() })

	buffer := make([]byte, 9000)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		// The address to give is ours on the asker's own network.
		address, network, ok := nearest(from.Addr().Unmap(), local())
		if !ok {
			continue
		}
		reply, direct := answer(buffer[:n], name, address, from.Port() != port)
		if reply == nil {
			continue
		}
		if direct {
			_, _ = conn.WriteToUDPAddrPort(reply, from)
			continue
		}
		if i := interfaceWith(network); i != nil {
			_ = packets.SetMulticastInterface(i)
		}
		_, _ = conn.WriteToUDP(reply, group)
	}
}

// join listens on every network the computer is on, not only the first.
func join(packets *ipv4.PacketConn) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return
	}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagMulticast != 0 && i.Flags&net.FlagLoopback == 0 {
			_ = packets.JoinGroup(&i, group) // already joined is not a problem
		}
	}
}

// nearest finds our address on the network other belongs to.
func nearest(other netip.Addr, local []netip.Prefix) (netip.Addr, netip.Prefix, bool) {
	for _, p := range local {
		if p.Addr().Is4() && p.Contains(other) {
			return p.Addr(), p, true
		}
	}
	return netip.Addr{}, netip.Prefix{}, false
}

func interfaceWith(network netip.Prefix) *net.Interface {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, i := range interfaces {
		addresses, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addresses {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(net.IP(network.Addr().AsSlice())) {
				return &i
			}
		}
	}
	return nil
}

// answer builds the reply to a query for name, or returns nil. oneShot means
// the asker is a simple resolver, which must be answered directly.
func answer(query []byte, name string, address netip.Addr, oneShot bool) (reply []byte, direct bool) {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil || header.Response || header.OpCode != 0 {
		return nil, false
	}
	questions, err := parser.AllQuestions()
	if err != nil {
		return nil, false
	}
	full := strings.TrimSuffix(name, ".") + "."
	for _, q := range questions {
		if !strings.EqualFold(q.Name.String(), full) || q.Type != dnsmessage.TypeA && q.Type != dnsmessage.TypeALL {
			continue
		}
		direct = oneShot || q.Class&unicast != 0
		out := dnsmessage.Header{Response: true, Authoritative: true}
		class := dnsmessage.ClassINET | cacheFlush
		if oneShot {
			out.ID, class = header.ID, dnsmessage.ClassINET
		}
		builder := dnsmessage.NewBuilder(nil, out)
		if oneShot {
			if builder.StartQuestions() != nil || builder.Question(dnsmessage.Question{Name: q.Name, Type: q.Type, Class: dnsmessage.ClassINET}) != nil {
				return nil, false
			}
		}
		if builder.StartAnswers() != nil || builder.AResource(
			dnsmessage.ResourceHeader{Name: q.Name, Class: class, TTL: ttl},
			dnsmessage.AResource{A: address.As4()}) != nil {
			return nil, false
		}
		reply, err = builder.Finish()
		if err != nil {
			return nil, false
		}
		return reply, direct
	}
	return nil, false
}
