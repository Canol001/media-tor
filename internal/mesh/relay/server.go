package relay

import (
	"bufio"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Server forwards packets between the devices connected to it. Deciding who
// may connect is the caller's job.
type Server struct {
	mu      sync.Mutex
	clients map[Key]*Session
	limit   limiter

	forwarded atomic.Uint64
}

// Session is one connected device.
type Session struct {
	server *Server
	key    Key
	conn   net.Conn
	queue  chan Packet
	stop   chan struct{}
	once   sync.Once
}

// NewServer returns a relay that forwards at most bytesPerSecond in total,
// or without limit if that is zero.
func NewServer(bytesPerSecond int) *Server {
	return &Server{
		clients: map[Key]*Session{},
		limit:   newLimiter(bytesPerSecond),
	}
}

// Add registers a device's connection, replacing any earlier one. The caller
// must then call Run.
func (s *Server) Add(key Key, conn net.Conn) *Session {
	c := &Session{
		server: s,
		key:    key,
		conn:   conn,
		queue:  make(chan Packet, queueSize),
		stop:   make(chan struct{}),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.clients[key]; old != nil {
		old.close()
	}
	s.clients[key] = c
	return c
}

// Run serves the connection until it ends.
func (c *Session) Run(r *bufio.Reader) {
	_ = pump(c.conn, r, c.queue, c.stop, c.forward)
	c.close()
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	if c.server.clients[c.key] == c {
		delete(c.server.clients, c.key)
	}
}

func (c *Session) close() {
	c.once.Do(func() {
		close(c.stop)
		c.conn.Close()
	})
}

// forward passes a packet on. Like the network it stands in for, it drops
// packets it cannot deliver in time; the connections inside the tunnel resend.
func (c *Session) forward(p Packet) {
	s := c.server
	s.mu.Lock()
	to := s.clients[p.Peer]
	s.mu.Unlock()
	if to == nil || to == c || !s.limit.allow(len(p.Data), time.Now()) {
		return
	}
	select {
	case to.queue <- Packet{Peer: c.key, Data: p.Data}:
		s.forwarded.Add(uint64(len(p.Data)))
	default:
	}
}

// Drop disconnects a device.
func (s *Server) Drop(key Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.clients[key]; c != nil {
		c.close()
		delete(s.clients, key)
	}
}

// Connected reports whether a device is connected.
func (s *Server) Connected(key Key) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clients[key] != nil
}

// Forwarded is the number of bytes relayed since the server started.
func (s *Server) Forwarded() uint64 { return s.forwarded.Load() }

// limiter is a token bucket shared by all devices.
type limiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second, 0 for no limit
	burst  float64
	tokens float64
	last   time.Time
}

func newLimiter(rate int) limiter {
	burst := max(float64(rate)/4, 64<<10)
	return limiter{rate: float64(rate), burst: burst, tokens: burst}
}

func (l *limiter) allow(n int, now time.Time) bool {
	if l.rate <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.last.IsZero() {
		l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
	}
	l.last = now
	if l.tokens < float64(n) {
		return false
	}
	l.tokens -= float64(n)
	return true
}
