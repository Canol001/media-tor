package mdns

import (
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func query(t *testing.T, name string, kind dnsmessage.Type, class dnsmessage.Class) []byte {
	t.Helper()
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 77},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: kind, Class: class}},
	}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAnswer(t *testing.T) {
	address := netip.MustParseAddr("192.168.1.20")
	read := func(b []byte) dnsmessage.Message {
		t.Helper()
		var m dnsmessage.Message
		if err := m.Unpack(b); err != nil {
			t.Fatal(err)
		}
		return m
	}
	reply, direct := answer(query(t, "Mediator.LOCAL.", dnsmessage.TypeA, dnsmessage.ClassINET), "mediator.local", address, false)
	m := read(reply)
	if direct || !m.Header.Response || len(m.Questions) != 0 || len(m.Answers) != 1 ||
		m.Answers[0].Body.(*dnsmessage.AResource).A != address.As4() {
		t.Fatalf("%v %+v", direct, m)
	}
	// A simple resolver gets its question back, directly.
	reply, direct = answer(query(t, "mediator.local.", dnsmessage.TypeA, dnsmessage.ClassINET), "mediator.local", address, true)
	if m = read(reply); !direct || m.Header.ID != 77 || len(m.Questions) != 1 {
		t.Fatalf("%+v", m)
	}
	if _, direct = answer(query(t, "mediator.local.", dnsmessage.TypeALL, dnsmessage.ClassINET|unicast), "mediator.local", address, false); !direct {
		t.Fatal("a request for a direct answer was ignored")
	}
	for _, other := range [][]byte{
		query(t, "other.local.", dnsmessage.TypeA, dnsmessage.ClassINET),
		query(t, "mediator.local.", dnsmessage.TypeAAAA, dnsmessage.ClassINET),
		reply, []byte("nonsense"),
	} {
		if got, _ := answer(other, "mediator.local", address, false); got != nil {
			t.Fatal("answered something it should not")
		}
	}
	local := []netip.Prefix{netip.MustParsePrefix("10.0.0.5/24"), netip.MustParsePrefix("192.168.1.20/24")}
	if a, _, ok := nearest(netip.MustParseAddr("192.168.1.99"), local); !ok || a != address {
		t.Fatal("wrong address for the asker")
	}
	if _, _, ok := nearest(netip.MustParseAddr("8.8.8.8"), local); ok {
		t.Fatal("answered a stranger")
	}
}
