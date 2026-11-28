package server

import (
	"net/http"
	"sync"
	"time"

	"mediator/internal/activity"
	"mediator/internal/mesh/proto"
	"mediator/internal/monitor"
)

type system struct {
	collector *monitor.Collector
	history   *monitor.History

	// Reading details takes a moment, so one reading serves several requests.
	mu      sync.Mutex
	details monitor.Details
	read    time.Time
}

const detailsKept = 5 * time.Second

// WithMonitor shows this machine's health to the owner. history is filled by
// monitor.Watch.
func WithMonitor(c *monitor.Collector, history *monitor.History) Option {
	return func(s *server) { s.system = &system{collector: c, history: history} }
}

// WithActivity records what people do.
func WithActivity(log *activity.Log) Option {
	return func(s *server) { s.record = log }
}

// log records an action, and whether it failed.
func (s *server) log(user, action, detail string, err error) {
	if s.record == nil {
		return
	}
	e := activity.Entry{User: user, Action: action, Detail: detail}
	if err != nil {
		e.Error = err.Error()
	}
	s.record.Add(e)
}

// activityList shows the owner everything, and others what they did.
func (s *server) activityList(w http.ResponseWriter, _ *http.Request, user string) {
	entries := []activity.Entry{}
	if s.record != nil {
		who := user
		if s.isOwner(user) {
			who = ""
		}
		entries = s.record.List(who, 300)
	}
	reply(w, http.StatusOK, map[string]any{"entries": entries})
}

// systemHealth describes the machine this web app runs on.
func (s *server) systemHealth(w http.ResponseWriter, r *http.Request, user string) {
	if !s.isOwner(user) {
		reply(w, http.StatusForbidden, map[string]string{"error": "only the owner of this device can see how it is doing"})
		return
	}
	if s.system == nil {
		reply(w, http.StatusNotFound, map[string]string{"error": "this device is not monitored"})
		return
	}
	m := s.system
	answer := proto.Health{History: m.history.Range(r.URL.Query().Get("range"))}
	if latest, ok := m.history.Latest(); ok {
		answer.Latest = &latest
	}
	m.mu.Lock()
	if time.Since(m.read) > detailsKept {
		m.details, m.read = m.collector.Details(), time.Now()
	}
	details := m.details
	m.mu.Unlock()
	answer.Details = &details
	reply(w, http.StatusOK, answer)
}
