package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"time"
)

// Client is a device's connection to the relay. It reconnects by itself.
type Client struct {
	server string
	token  string
	tls    *tls.Config

	send      chan Packet
	receive   chan Packet
	connected atomic.Bool
}

// NewClient prepares a connection to the relay at server (an https URL).
// config decides which certificate is trusted. Call Run to connect.
func NewClient(server, token string, config *tls.Config) *Client {
	return &Client{
		server:  server,
		token:   token,
		tls:     config,
		send:    make(chan Packet, queueSize),
		receive: make(chan Packet, queueSize),
	}
}

// Send queues a copy of a packet. Packets sent while the connection is still
// being made go out once it is up. If the queue is full, the oldest packet is
// dropped: the newest is the most useful.
func (c *Client) Send(to Key, data []byte) {
	if len(data) > maxPayload {
		return
	}
	p := Packet{to, slices.Clone(data)}
	for range 2 {
		select {
		case c.send <- p:
			return
		default:
		}
		select {
		case <-c.send:
		default:
		}
	}
}

// Receive delivers packets from other devices.
func (c *Client) Receive() <-chan Packet { return c.receive }

// Connected reports whether the relay connection is up.
func (c *Client) Connected() bool { return c.connected.Load() }

// Run keeps the connection open until ctx ends. report is told why each
// attempt or connection ended.
func (c *Client) Run(ctx context.Context, report func(error)) {
	var delay time.Duration
	for ctx.Err() == nil {
		conn, r, err := c.dial(ctx)
		if err == nil {
			c.connected.Store(true)
			started := time.Now()
			err = pump(conn, r, c.send, ctx.Done(), func(p Packet) {
				select {
				case c.receive <- p:
				default:
				}
			})
			c.connected.Store(false)
			if time.Since(started) > time.Minute {
				delay = 0
			}
		}
		if ctx.Err() != nil {
			return
		}
		report(err)
		delay = min(max(2*delay, time.Second), 30*time.Second)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

// dial connects and switches the HTTPS connection over to frames.
func (c *Client) dial(ctx context.Context) (net.Conn, *bufio.Reader, error) {
	u, err := url.Parse(c.server)
	if err != nil {
		return nil, nil, err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	config := c.tls.Clone()
	config.NextProtos = []string{"http/1.1"} // HTTP/2 cannot switch protocols
	if config.ServerName == "" {
		config.ServerName = u.Hostname()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := (&tls.Dialer{Config: config}).DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, nil, err
	}
	// Closing on cancellation interrupts the handshake below.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	r := bufio.NewReaderSize(conn, 16<<10)
	err = func() error {
		req, err := http.NewRequest(http.MethodGet, c.server+"/relay", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", Upgrade)
		req.Header.Set("Authorization", "Bearer "+c.token)
		if err := req.Write(conn); err != nil {
			return err
		}
		res, err := http.ReadResponse(r, req)
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusSwitchingProtocols {
			res.Body.Close()
			return errors.New("the relay answered " + res.Status)
		}
		return nil
	}()
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, r, nil
}
