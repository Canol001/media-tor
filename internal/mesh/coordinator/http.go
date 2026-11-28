package coordinator

import (
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"mediator/internal/auth"
	"mediator/internal/mesh/proto"
	"mediator/internal/mesh/relay"
	"mediator/internal/mesh/webutil"
	"mediator/internal/monitor"
)

const cookieName = "mtnet_admin"

// Handler serves the device API and the admin dashboard.
func (c *Coordinator) Handler() (http.Handler, error) {
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()

	// Devices.
	mux.HandleFunc("POST /node/register", c.handleRegister)
	mux.HandleFunc("POST /node/sync", c.handleSync)
	mux.HandleFunc("DELETE /node/self", c.handleLeave)
	mux.HandleFunc("POST /node/stats", c.handleReport)
	if c.relay != nil {
		mux.HandleFunc("GET /relay", c.handleRelay)
	}

	// Dashboard.
	mux.HandleFunc("POST /api/login", c.handleLogin)
	mux.HandleFunc("POST /api/logout", c.handleLogout)
	mux.Handle("GET /api/nodes", c.admin(c.handleNodes))
	mux.Handle("POST /api/nodes/{id}/approve", c.admin(c.handleApprove))
	mux.Handle("DELETE /api/nodes/{id}", c.admin(c.handleRemove))
	mux.Handle("POST /api/keys", c.admin(c.handleKey))
	mux.Handle("POST /api/nodes/{id}/manager", c.admin(c.handleManager))
	mux.Handle("GET /api/nodes/{id}/stats", c.admin(c.handleStats))

	// The same, for devices the dashboard has allowed to manage the network.
	// They cannot give that permission to others.
	mux.Handle("GET /node/manage/devices", c.manager(c.handleNodes))
	mux.Handle("GET /node/manage/devices/{id}/stats", c.manager(c.handleStats))
	mux.Handle("POST /node/manage/devices/{id}/approve", c.manager(c.handleApprove))
	mux.Handle("DELETE /node/manage/devices/{id}", c.manager(c.handleRemove))
	mux.Handle("POST /node/manage/keys", c.manager(c.handleKey))

	webutil.Static(mux, web)
	return webutil.Secure(mux), nil
}

func failed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errKey):
		webutil.Error(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errDuplicate), errors.Is(err, errFull):
		webutil.Error(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNoDevice):
		webutil.Error(w, http.StatusNotFound, err.Error())
	default:
		log.Print(err)
		webutil.Error(w, http.StatusInternalServerError, "something went wrong on the coordinator")
	}
}

func clientAddress(r *http.Request) netip.Addr {
	a, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return a.Addr().Unmap()
}

func (c *Coordinator) handleRegister(w http.ResponseWriter, r *http.Request) {
	var in proto.RegisterRequest
	if !webutil.Decode(w, r, &in) {
		return
	}
	token, err := c.register(in)
	if err != nil {
		if errors.Is(err, errKey) {
			log.Printf("refused join key from %s", clientAddress(r))
		}
		failed(w, err)
		return
	}
	log.Printf("new device %q from %s", in.Name, clientAddress(r))
	webutil.Reply(w, http.StatusOK, proto.RegisterResponse{Token: token})
}

// device returns the ID of the device whose token the request carries.
func (c *Coordinator) device(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "", false
	}
	hash := proto.Hash(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.find(func(n *node) bool { return n.TokenHash == hash }); n != nil {
		return n.ID, true
	}
	return "", false
}

const unknownDevice = "this device is not registered"

// handleSync records where a device is, then answers as soon as the network
// map differs from the one it has, or after pollLength.
func (c *Coordinator) handleSync(w http.ResponseWriter, r *http.Request) {
	id, ok := c.device(r)
	if !ok {
		webutil.Error(w, http.StatusUnauthorized, unknownDevice)
		return
	}
	var in proto.SyncRequest
	if !webutil.Decode(w, r, &in) {
		return
	}
	byID := func(n *node) bool { return n.ID == id }
	deadline := time.NewTimer(pollLength)
	defer deadline.Stop()

	c.mu.Lock()
	if n := c.find(byID); n != nil {
		endpoints := c.endpoints(in, clientAddress(r))
		before := c.present[id]
		moved := before.relay != in.Relay || !slices.Equal(before.endpoints, endpoints)
		c.present[id] = presence{endpoints, in.Relay, time.Now()}
		if moved && n.Approved {
			c.notify()
		}
	}
	expired := false
	for {
		n := c.find(byID)
		if n == nil {
			c.mu.Unlock()
			webutil.Error(w, http.StatusUnauthorized, unknownDevice)
			return
		}
		if expired || c.version != in.Version {
			p := c.present[id]
			p.lastSeen = time.Now()
			c.present[id] = p
			out := c.view(n)
			c.mu.Unlock()
			webutil.Reply(w, http.StatusOK, out)
			return
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-deadline.C:
			expired = true
		case <-r.Context().Done():
			return
		}
		c.mu.Lock()
	}
}

// handleRelay turns an approved device's request into its relay connection.
func (c *Coordinator) handleRelay(w http.ResponseWriter, r *http.Request) {
	id, ok := c.device(r)
	if !ok {
		webutil.Error(w, http.StatusUnauthorized, unknownDevice)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), relay.Upgrade) {
		webutil.Error(w, http.StatusUpgradeRequired, "this address is for the relay")
		return
	}
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		failed(w, err)
		return
	}
	defer conn.Close()
	answer := func(status, headers string) error {
		if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "HTTP/1.1 "+status+"\r\n"+headers+"\r\n\r\n")
		return err
	}
	// The reply goes out before registering, so no relayed packet can
	// overtake it.
	if !c.approved(id) {
		_ = answer("403 Forbidden", "Content-Length: 0\r\nConnection: close")
		return
	}
	if answer("101 Switching Protocols", "Upgrade: "+relay.Upgrade+"\r\nConnection: Upgrade") != nil {
		return
	}
	// Registering under the lock means a device removed at this moment cannot
	// stay connected.
	var session *relay.Session
	c.mu.Lock()
	if n := c.find(func(n *node) bool { return n.ID == id }); n != nil && n.Approved {
		if key, err := proto.ParseKey(n.PublicKey); err == nil {
			session = c.relay.Add(relay.Key(key), conn)
		}
	}
	c.mu.Unlock()
	if session != nil {
		session.Run(buffered.Reader)
	}
}

func (c *Coordinator) approved(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.find(func(n *node) bool { return n.ID == id && n.Approved }) != nil
}

func (c *Coordinator) handleLeave(w http.ResponseWriter, r *http.Request) {
	id, ok := c.device(r)
	if !ok {
		webutil.Error(w, http.StatusUnauthorized, unknownDevice)
		return
	}
	if err := c.remove(id); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Coordinator) admin(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(cookieName); err == nil {
			if user, ok := c.auth.User(cookie.Value); ok && user == AdminUser {
				h(w, r)
				return
			}
		}
		webutil.Error(w, http.StatusUnauthorized, "please sign in")
	})
}

// manager allows a request from an approved device that may manage the network.
func (c *Coordinator) manager(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := c.device(r)
		if !ok {
			webutil.Error(w, http.StatusUnauthorized, unknownDevice)
			return
		}
		c.mu.Lock()
		allowed := c.find(func(n *node) bool { return n.ID == id && n.Approved && n.Manager }) != nil
		c.mu.Unlock()
		if !allowed {
			webutil.Error(w, http.StatusForbidden, "this device may not manage the network")
			return
		}
		h(w, r)
	})
}

func (c *Coordinator) handleManager(w http.ResponseWriter, r *http.Request) {
	var in struct{ Manager bool }
	if !webutil.Decode(w, r, &in) {
		return
	}
	if err := c.setManager(r.PathValue("id"), in.Manager); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Coordinator) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password string }
	if !webutil.Decode(w, r, &in) {
		return
	}
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	token, err := c.auth.Login(client, AdminUser, in.Password)
	switch {
	case errors.Is(err, auth.ErrBadLogin):
		log.Printf("failed admin login from %s", client)
		webutil.Error(w, http.StatusUnauthorized, "wrong password")
	case errors.Is(err, auth.ErrTooMany):
		webutil.Error(w, http.StatusTooManyRequests, err.Error())
	case err != nil:
		failed(w, err)
	default:
		setCookie(w, r, token, int(auth.SessionLength.Seconds()))
		w.WriteHeader(http.StatusNoContent)
	}
}

func (c *Coordinator) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		c.auth.Logout(cookie.Value)
	}
	setCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
}

// nodeInfo is one device as the dashboard shows it.
type nodeInfo struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	OS        string           `json:"os"`
	Address   netip.Addr       `json:"address"`
	Approved  bool             `json:"approved"`
	Online    bool             `json:"online"`
	LastSeen  *time.Time       `json:"lastSeen"`
	Relay     bool             `json:"relay"` // connected to the relay
	Manager   bool             `json:"manager"`
	Stats     *monitor.Sample  `json:"stats"` // nil unless reported lately
	Endpoints []netip.AddrPort `json:"endpoints"`
}

func (c *Coordinator) handleNodes(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	out := make([]nodeInfo, 0, len(c.state.Nodes))
	for _, n := range c.state.Nodes {
		info := nodeInfo{ID: n.ID, Name: n.Name, OS: n.OS, Address: n.Address, Approved: n.Approved, Manager: n.Manager}
		if p, ok := c.present[n.ID]; ok {
			info.Online = time.Since(p.lastSeen) < onlineWithin
			info.LastSeen = &p.lastSeen
			info.Endpoints = p.endpoints
		}
		if key, err := proto.ParseKey(n.PublicKey); err == nil && c.relay != nil {
			info.Relay = c.relay.Connected(relay.Key(key))
		}
		info.Stats = c.latest(n.ID)
		out = append(out, info)
	}
	subnet := c.state.Subnet
	c.mu.Unlock()
	answer := map[string]any{"subnet": subnet, "nodes": out}
	if c.relay != nil {
		answer["relayedBytes"] = c.relay.Forwarded()
	}
	webutil.Reply(w, http.StatusOK, answer)
}

func (c *Coordinator) handleApprove(w http.ResponseWriter, r *http.Request) {
	if err := c.approve(r.PathValue("id")); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Coordinator) handleRemove(w http.ResponseWriter, r *http.Request) {
	if err := c.remove(r.PathValue("id")); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *Coordinator) handleKey(w http.ResponseWriter, r *http.Request) {
	var in struct{ AutoApprove bool }
	if !webutil.Decode(w, r, &in) {
		return
	}
	key, expires, err := c.newKey(in.AutoApprove)
	if err != nil {
		failed(w, err)
		return
	}
	webutil.Reply(w, http.StatusOK, map[string]any{"key": key, "expires": expires})
}
