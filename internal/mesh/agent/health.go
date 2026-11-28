package agent

import (
	"context"
	"net/http"
	"time"

	"mediator/internal/mesh/proto"
)

// Health reports are small. The larger details go with every fourth one, which
// keeps the daily traffic to a few megabytes on a metered connection.
const detailsEvery = 4

// reportHealth sends this device's measurements to the hub while connected.
// Reports that fail are simply dropped: the next one replaces them.
func (a *Agent) reportHealth(ctx context.Context, id saved) {
	if a.cfg.Monitor == nil {
		return
	}
	c := newClient(id.Server, id.Fingerprint, id.Token)
	defer c.http.CloseIdleConnections()
	tick := time.NewTicker(min(time.Second, a.cfg.Report))
	defer tick.Stop()
	a.cfg.Monitor.Sample() // the starting point for the first rates
	var last time.Time
	sent := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// The hub accepts reports only from approved devices. The first one
		// goes as soon as this device is one.
		status := a.Status()
		if status.State == StatePending || status.Name == "" || time.Since(last) < a.cfg.Report {
			continue
		}
		last = time.Now()
		report := proto.Report{Sample: a.cfg.Monitor.Sample()}
		if sent%detailsEvery == 0 {
			details := a.cfg.Monitor.Details()
			report.Details = &details
		}
		request, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := c.call(request, http.MethodPost, "/node/stats", report, nil)
		cancel()
		if err == nil {
			sent++
		}
	}
}
