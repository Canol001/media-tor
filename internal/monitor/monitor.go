// Package monitor reads how a Linux computer is doing and keeps a short
// history. It only reads: nothing here changes the machine.
package monitor

import (
	"slices"
	"sync"
	"time"
)

// Sample is one moment's measurements.
type Sample struct {
	Time      int64   `json:"time"` // seconds since 1970
	CPU       float64 `json:"cpu"`  // percent of all processors
	IOWait    float64 `json:"iowait"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	MemUsed   uint64  `json:"memUsed"` // bytes
	MemTotal  uint64  `json:"memTotal"`
	SwapUsed  uint64  `json:"swapUsed"`
	SwapTotal uint64  `json:"swapTotal"`
	DiskUsed  uint64  `json:"diskUsed"` // the system disk
	DiskTotal uint64  `json:"diskTotal"`
	NetIn     float64 `json:"netIn"` // bytes per second
	NetOut    float64 `json:"netOut"`
	Temp      float64 `json:"temp"`    // hottest sensor in °C, 0 if unknown
	Battery   int     `json:"battery"` // percent, -1 if there is none
	Charging  bool    `json:"charging"`
	Uptime    int64   `json:"uptime"` // seconds
}

// Disk is a mounted file system.
type Disk struct {
	Mount  string `json:"mount"`
	Device string `json:"device"`
	Type   string `json:"type"`
	Used   uint64 `json:"used"`
	Total  uint64 `json:"total"`
}

// Service is a systemd service that is running, starting or failed.
type Service struct {
	Name        string `json:"name"`
	State       string `json:"state"` // active, failed, activating, ...
	Detail      string `json:"detail"`
	Description string `json:"description"`
}

// Process is a running program. Command lines are left out: they can hold
// passwords.
type Process struct {
	PID    int     `json:"pid"`
	Name   string  `json:"name"`
	CPU    float64 `json:"cpu"` // percent of one processor
	Memory uint64  `json:"memory"`
}

// Details is what changes slowly or is large.
type Details struct {
	Hostname  string    `json:"hostname"`
	OS        string    `json:"os"`
	Kernel    string    `json:"kernel"`
	Arch      string    `json:"arch"`
	CPUModel  string    `json:"cpuModel"`
	CPUs      int       `json:"cpus"`
	Boot      string    `json:"boot"` // EFI or BIOS
	Disks     []Disk    `json:"disks"`
	Services  []Service `json:"services"`
	Processes []Process `json:"processes"`
}

const (
	maxDisks     = 32
	maxServices  = 250
	maxProcesses = 20
	maxText      = 160
)

func clip(s string) string {
	if len(s) > maxText {
		return s[:maxText]
	}
	return s
}

// Limit trims details that came from another machine to a sensible size.
func (d *Details) Limit() {
	for _, s := range []*string{&d.Hostname, &d.OS, &d.Kernel, &d.Arch, &d.CPUModel, &d.Boot} {
		*s = clip(*s)
	}
	d.Disks = d.Disks[:min(len(d.Disks), maxDisks)]
	d.Services = d.Services[:min(len(d.Services), maxServices)]
	d.Processes = d.Processes[:min(len(d.Processes), maxProcesses)]
	for i := range d.Disks {
		d.Disks[i].Mount, d.Disks[i].Device, d.Disks[i].Type = clip(d.Disks[i].Mount), clip(d.Disks[i].Device), clip(d.Disks[i].Type)
	}
	for i := range d.Services {
		s := &d.Services[i]
		s.Name, s.State, s.Detail, s.Description = clip(s.Name), clip(s.State), clip(s.Detail), clip(s.Description)
	}
	for i := range d.Processes {
		d.Processes[i].Name = clip(d.Processes[i].Name)
	}
}

// History keeps every sample of the last hour, and five-minute averages of the
// last day. It lives in memory, so a restart empties it.
type History struct {
	mu     sync.Mutex
	recent []Sample
	day    []Sample
	bucket []Sample // samples of the five minutes now being collected
}

const (
	daySeconds    = 24 * 60 * 60
	hourSeconds   = 60 * 60
	bucketSeconds = 5 * 60
)

// Add records a sample. Samples must arrive in time order.
func (h *History) Add(s Sample) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.bucket) > 0 && h.bucket[0].Time/bucketSeconds != s.Time/bucketSeconds {
		h.day = append(h.day, average(h.bucket))
		h.bucket = h.bucket[:0]
	}
	h.bucket = append(h.bucket, s)
	h.recent = append(h.recent, s)
	older := func(span int64) func(Sample) bool {
		return func(old Sample) bool { return old.Time < s.Time-span }
	}
	h.recent = slices.DeleteFunc(h.recent, older(hourSeconds))
	h.day = slices.DeleteFunc(h.day, older(daySeconds))
}

// Latest returns the newest sample.
func (h *History) Latest() (Sample, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.recent) == 0 {
		return Sample{}, false
	}
	return h.recent[len(h.recent)-1], true
}

// Range returns the history of the last "day", or else of the last hour.
func (h *History) Range(span string) []Sample {
	h.mu.Lock()
	defer h.mu.Unlock()
	if span != "day" {
		return append([]Sample{}, h.recent...)
	}
	out := append([]Sample{}, h.day...)
	if len(h.bucket) > 0 {
		out = append(out, average(h.bucket))
	}
	return out
}

// average combines samples. Sizes and states are taken from the last one.
func average(list []Sample) Sample {
	out := list[len(list)-1]
	n := float64(len(list))
	var cpu, wait, load, in, outBytes, used float64
	for _, s := range list {
		cpu, wait, load = cpu+s.CPU, wait+s.IOWait, load+s.Load1
		in, outBytes, used = in+s.NetIn, outBytes+s.NetOut, used+float64(s.MemUsed)
	}
	out.CPU, out.IOWait, out.Load1 = cpu/n, wait/n, load/n
	out.NetIn, out.NetOut, out.MemUsed = in/n, outBytes/n, uint64(used/n)
	return out
}

// Watch adds a sample to h every interval until stop is closed.
func Watch(c *Collector, h *History, interval time.Duration, stop <-chan struct{}) {
	// Rates are measured between two readings: the first is only the start.
	c.Sample()
	wait := time.After(time.Second)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-wait:
		case <-tick.C:
		}
		h.Add(c.Sample())
	}
}
