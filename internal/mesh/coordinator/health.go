package coordinator

import (
	"encoding/json"
	"net/http"
	"time"

	"mediator/internal/mesh/proto"
	"mediator/internal/mesh/webutil"
	"mediator/internal/monitor"
)

// Each device's measurements are kept in memory: the last day's, and the
// newest details.

const (
	maxReport  = 256 << 10
	minBetween = 500 * time.Millisecond
	// A device that has not reported for this long has no current figures.
	staleAfter = 90 * time.Second
)

type health struct {
	history monitor.History
	details *monitor.Details
	at      time.Time
}

// latest returns a device's current figures, or nil. The caller holds c.mu.
func (c *Coordinator) latest(id string) *monitor.Sample {
	h := c.health[id]
	if h == nil || time.Since(h.at) > staleAfter {
		return nil
	}
	s, ok := h.history.Latest()
	if !ok {
		return nil
	}
	return &s
}

func (c *Coordinator) handleReport(w http.ResponseWriter, r *http.Request) {
	id, ok := c.device(r)
	if !ok {
		webutil.Error(w, http.StatusUnauthorized, unknownDevice)
		return
	}
	var in proto.Report
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReport)).Decode(&in); err != nil {
		webutil.Error(w, http.StatusBadRequest, "invalid report")
		return
	}
	// Devices' clocks may differ, so time is counted here.
	now := time.Now()
	in.Sample.Time = now.Unix()
	if in.Details != nil {
		in.Details.Limit()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.find(func(n *node) bool { return n.ID == id && n.Approved }) == nil {
		webutil.Error(w, http.StatusForbidden, "this device is not approved")
		return
	}
	h := c.health[id]
	if h == nil {
		h = &health{}
		c.health[id] = h
	}
	if now.Sub(h.at) >= minBetween {
		h.at = now
		h.history.Add(in.Sample)
		if in.Details != nil {
			h.details = in.Details
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleStats answers with one device's history and details.
func (c *Coordinator) handleStats(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.find(func(n *node) bool { return n.ID == id }) == nil {
		failed(w, errNoDevice)
		return
	}
	answer := proto.Health{History: []monitor.Sample{}, Latest: c.latest(id)}
	if h := c.health[id]; h != nil {
		answer.History = h.history.Range(r.URL.Query().Get("range"))
		answer.Details = h.details
	}
	webutil.Reply(w, http.StatusOK, answer)
}
