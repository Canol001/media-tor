package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"mediator/internal/mesh/webutil"
)

// SocketClient talks to an agent through its socket. Request any host, such as
// http://agent/status.
func SocketClient(socket string) *http.Client {
	return &http.Client{
		Timeout: 90 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
	}
}

// Handler serves the control API used by the command line and the web app.
//
// It asks for no password: it must be reachable only through the agent's
// socket, whose file permissions decide who may connect.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	// Every action on this device answers with the new status.
	finish := func(w http.ResponseWriter, err error) {
		if err != nil {
			webutil.Error(w, http.StatusBadRequest, err.Error())
			return
		}
		webutil.Reply(w, http.StatusOK, a.Status())
	}
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) { finish(w, nil) })
	mux.HandleFunc("POST /up", func(w http.ResponseWriter, _ *http.Request) { finish(w, a.Up()) })
	mux.HandleFunc("POST /down", func(w http.ResponseWriter, _ *http.Request) { finish(w, a.Down()) })
	mux.HandleFunc("POST /leave", func(w http.ResponseWriter, r *http.Request) { finish(w, a.Leave(r.Context())) })
	mux.HandleFunc("POST /join", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Server, Key, Name string }
		if webutil.Decode(w, r, &in) {
			finish(w, a.Join(r.Context(), in.Server, in.Key, in.Name))
		}
	})

	// Managing other devices is passed on to the coordinator, which decides
	// whether this device may.
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, r *http.Request) {
		a.manage(w, r, "/devices", nil, true)
	})
	mux.HandleFunc("GET /devices/{id}/stats", func(w http.ResponseWriter, r *http.Request) {
		span := "hour"
		if r.URL.Query().Get("range") == "day" {
			span = "day"
		}
		a.manage(w, r, "/devices/"+url.PathEscape(r.PathValue("id"))+"/stats?range="+span, nil, true)
	})
	mux.HandleFunc("POST /devices/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		a.manage(w, r, "/devices/"+url.PathEscape(r.PathValue("id"))+"/approve", nil, false)
	})
	mux.HandleFunc("DELETE /devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.manage(w, r, "/devices/"+url.PathEscape(r.PathValue("id")), nil, false)
	})
	mux.HandleFunc("POST /keys", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			AutoApprove bool `json:"autoApprove"`
		}
		if webutil.Decode(w, r, &in) {
			a.manage(w, r, "/keys", in, true)
		}
	})
	return mux
}

// manage sends a management request to the coordinator and relays the answer.
func (a *Agent) manage(w http.ResponseWriter, r *http.Request, path string, in any, answers bool) {
	a.op.Lock()
	id := a.id
	a.op.Unlock()
	if id.Token == "" {
		webutil.Error(w, http.StatusConflict, "this device has not joined a network")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	c := newClient(id.Server, id.Fingerprint, id.Token)
	defer c.http.CloseIdleConnections()

	var out json.RawMessage
	var into any
	if answers {
		into = &out
	}
	err := c.call(ctx, r.Method, "/node/manage"+path, in, into)
	var refused *refusal
	switch {
	case errors.As(err, &refused):
		status := refused.status
		if status == http.StatusUnauthorized {
			// A web page would take 401 to mean its own sign-in had ended.
			status = http.StatusConflict
		}
		webutil.Error(w, status, refused.message)
	case err != nil:
		webutil.Error(w, http.StatusBadGateway, err.Error())
	case answers:
		webutil.Reply(w, http.StatusOK, out)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
