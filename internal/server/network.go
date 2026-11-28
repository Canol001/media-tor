package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"mediator/internal/mesh/agent"
)

// The web app controls the network through the agent's socket. The agent runs
// with the rights needed to manage the network; the web app, which handles
// files, does not.

type network struct {
	client *http.Client
}

// Option adds a feature to the server.
type Option func(*server)

// WithNetwork lets the web app show and control the network agent listening on
// socket. owner names the account allowed to; with only one account on the
// server, that one is the owner.
func WithNetwork(socket, owner string) Option {
	return func(s *server) {
		s.network = &network{client: agent.SocketClient(socket)}
		s.owner = owner
	}
}

const (
	notOwner  = "only the owner of this device can manage its network"
	notSecure = "to change the network, open this page on this computer or over your private network"
)

func (s *server) isOwner(user string) bool {
	names, err := s.auth.List()
	if err != nil {
		return false
	}
	return (len(names) == 1 && names[0] == user) || user == s.owner
}

// protected reports whether a request travelled a route others cannot read:
// from this computer, through the private network, or over HTTPS. Passwords
// sent over plain home Wi-Fi can be overheard, so they must not be enough to
// change the network.
func protected(r *http.Request, subnet netip.Prefix) bool {
	if r.TLS != nil {
		return true
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	// Replies to a network address leave through the tunnel, so an outsider
	// cannot complete a connection while pretending to have one.
	a := remote.Addr().Unmap()
	return a.IsLoopback() || (subnet.IsValid() && subnet.Contains(a))
}

func (s *server) agentStatus(ctx context.Context) (agent.Status, error) {
	var status agent.Status
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/status", nil)
	if err != nil {
		return status, err
	}
	res, err := s.network.client.Do(req)
	if err != nil {
		return status, err
	}
	defer res.Body.Close()
	return status, json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&status)
}

func (s *server) networkStatus(w http.ResponseWriter, r *http.Request, user string) {
	answer := map[string]any{"installed": false, "owner": s.isOwner(user)}
	if s.network == nil {
		reply(w, http.StatusOK, answer)
		return
	}
	status, err := s.agentStatus(r.Context())
	if err != nil {
		reply(w, http.StatusOK, answer)
		return
	}
	answer["installed"] = true
	if s.isOwner(user) {
		answer["status"] = status
		answer["canChange"] = protected(r, status.Subnet)
		if answer["canChange"] == false {
			answer["why"] = notSecure
		}
	}
	reply(w, http.StatusOK, answer)
}

// forward passes a request to the agent, for the owner only. Changes also need
// a protected route.
func (s *server) forward(w http.ResponseWriter, r *http.Request, user, path string) {
	if s.network == nil {
		reply(w, http.StatusBadGateway, map[string]string{"error": "the network agent is not running"})
		return
	}
	deny := func(status int, message string) {
		reply(w, status, map[string]string{"error": message})
	}
	if !s.isOwner(user) {
		deny(http.StatusForbidden, notOwner)
		return
	}
	status, err := s.agentStatus(r.Context())
	if err != nil {
		deny(http.StatusBadGateway, "the network agent is not running")
		return
	}
	if r.Method != http.MethodGet && !protected(r, status.Subnet) {
		deny(http.StatusForbidden, notSecure)
		return
	}
	// Named before it happens: a removed device cannot be looked up after.
	var action, detail string
	if r.Method != http.MethodGet {
		action, detail = s.describe(r, path)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://agent"+path,
		http.MaxBytesReader(w, r.Body, maxJSON))
	if err != nil {
		fail(w, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.network.client.Do(req)
	if err != nil {
		deny(http.StatusBadGateway, "the network agent did not answer")
		return
	}
	defer res.Body.Close()
	if r.Method != http.MethodGet {
		var problem error
		if res.StatusCode >= 300 {
			problem = errors.New(res.Status)
		}
		s.log(user, action, detail, problem)
	}
	if t := res.Header.Get("Content-Type"); t != "" {
		w.Header().Set("Content-Type", t)
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, 4<<20)) // the client has gone if this fails
}

// describe names a network change for the activity record.
func (s *server) describe(r *http.Request, path string) (action, detail string) {
	switch path {
	case "/up":
		return "Connected", "this device"
	case "/down":
		return "Disconnected", "this device"
	case "/leave":
		return "Left network", "this device"
	case "/join":
		return "Joined network", "this device"
	case "/keys":
		return "Created join key", ""
	}
	id := r.PathValue("id")
	if strings.HasSuffix(path, "/approve") {
		return "Approved device", s.deviceName(r.Context(), id)
	}
	return "Removed device", s.deviceName(r.Context(), id)
}

// deviceName looks a device up, falling back to its ID.
func (s *server) deviceName(ctx context.Context, id string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/devices", nil)
	if err != nil {
		return id
	}
	res, err := s.network.client.Do(req)
	if err != nil {
		return id
	}
	defer res.Body.Close()
	var list struct {
		Nodes []struct{ ID, Name string }
	}
	if json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&list) == nil {
		for _, n := range list.Nodes {
			if n.ID == id {
				return n.Name
			}
		}
	}
	return id
}

func (s *server) networkAction(w http.ResponseWriter, r *http.Request, user string) {
	switch action := r.PathValue("action"); action {
	case "up", "down", "leave", "join":
		s.forward(w, r, user, "/"+action)
	default:
		http.NotFound(w, r)
	}
}

func (s *server) networkDevices(w http.ResponseWriter, r *http.Request, user string) {
	s.forward(w, r, user, "/devices")
}

func (s *server) networkStats(w http.ResponseWriter, r *http.Request, user string) {
	span := "hour"
	if r.URL.Query().Get("range") == "day" {
		span = "day"
	}
	s.forward(w, r, user, "/devices/"+url.PathEscape(r.PathValue("id"))+"/stats?range="+span)
}

func (s *server) networkApprove(w http.ResponseWriter, r *http.Request, user string) {
	s.forward(w, r, user, "/devices/"+url.PathEscape(r.PathValue("id"))+"/approve")
}

func (s *server) networkRemove(w http.ResponseWriter, r *http.Request, user string) {
	s.forward(w, r, user, "/devices/"+url.PathEscape(r.PathValue("id")))
}

func (s *server) networkKey(w http.ResponseWriter, r *http.Request, user string) {
	s.forward(w, r, user, "/keys")
}
