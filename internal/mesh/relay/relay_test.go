package relay

import (
	"bufio"
	"net"
	"testing"
	"time"
)

// connect joins a device to the server over an in-memory connection.
func connect(s *Server, key Key) net.Conn {
	device, server := net.Pipe()
	session := s.Add(key, server)
	go session.Run(bufio.NewReader(server))
	return device
}

func send(t *testing.T, conn net.Conn, p Packet) {
	t.Helper()
	w := bufio.NewWriter(conn)
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := writeFrame(w, p); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestForwarding(t *testing.T) {
	s := NewServer(0)
	a, b, c := Key{1}, Key{2}, Key{3}
	ca, cb, cc := connect(s, a), connect(s, b), connect(s, c)
	defer ca.Close()
	defer cc.Close()
	fromB := bufio.NewReader(cb)

	send(t, ca, Packet{Key{9}, []byte("nobody")}) // unknown: dropped
	send(t, ca, Packet{b, []byte("hello")})
	cb.SetReadDeadline(time.Now().Add(2 * time.Second))
	got, err := readFrame(fromB)
	if err != nil {
		t.Fatal(err)
	}
	if got.Peer != a || string(got.Data) != "hello" {
		t.Fatalf("got %q from %v, want hello from a", got.Data, got.Peer[:1])
	}
	cc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if p, err := readFrame(bufio.NewReader(cc)); err == nil {
		t.Fatalf("a third device received %q", p.Data)
	}
	if s.Forwarded() != 5 {
		t.Fatalf("forwarded %d bytes", s.Forwarded())
	}

	s.Drop(b)
	if s.Connected(b) {
		t.Fatal("still connected after Drop")
	}
	if _, err := readFrame(fromB); err == nil {
		t.Fatal("the dropped device's connection stayed open")
	}
}

func TestSecondConnectionReplacesFirst(t *testing.T) {
	s := NewServer(0)
	first := connect(s, Key{1})
	second := connect(s, Key{1})
	defer second.Close()
	first.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := readFrame(bufio.NewReader(first)); err == nil {
		t.Fatal("the old connection stayed open")
	}
	time.Sleep(50 * time.Millisecond)
	if !s.Connected(Key{1}) {
		t.Fatal("the old connection's end removed the new one")
	}
}

func TestOversizedFrameDisconnects(t *testing.T) {
	s := NewServer(0)
	conn := connect(s, Key{1})
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	header := make([]byte, headerSize)
	header[0], header[1] = 0xff, 0xff
	if _, err := conn.Write(header); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection stayed open")
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(1 << 20) // 1 MiB/s, burst 256 KiB
	now := time.Now()
	passed := 0
	for range 1000 {
		if l.allow(1024, now) {
			passed++
		}
	}
	if passed != 256 {
		t.Fatalf("burst allowed %d KiB", passed)
	}
	passed = 0
	for range 1000 {
		if l.allow(1024, now.Add(100*time.Millisecond)) {
			passed++
		}
	}
	if passed != 102 {
		t.Fatalf("after 100ms allowed %d KiB", passed)
	}
	if unlimited := newLimiter(0); !unlimited.allow(1<<30, now) {
		t.Fatal("no limit still limited")
	}
}
