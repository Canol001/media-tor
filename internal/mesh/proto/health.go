package proto

import "mediator/internal/monitor"

// Report is a device's health, sent to the hub.
type Report struct {
	Sample  monitor.Sample   `json:"sample"`
	Details *monitor.Details `json:"details,omitempty"` // sent less often
}

// Health is what is known about a device's health.
type Health struct {
	Latest  *monitor.Sample  `json:"latest"` // nil if not reporting
	History []monitor.Sample `json:"history"`
	Details *monitor.Details `json:"details"`
}
