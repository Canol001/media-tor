package monitor

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Collector reads a machine's /proc and /sys. It is safe for use by several
// goroutines, but processor and network rates are measured between calls, so
// each regular reader should have its own.
type Collector struct {
	root     fs.FS
	space    func(mount string) (total, free uint64)
	services func(context.Context) ([]byte, error)
	now      func() time.Time

	mu        sync.Mutex
	cpu       cpuTimes
	netIn     uint64
	netOut    uint64
	sampledAt time.Time
	processes map[int]uint64 // processor time used, at the last Details
	jiffies   uint64         // of all processors, at the same moment
}

// New returns a collector for this machine.
func New() *Collector {
	c := NewFrom(os.DirFS("/"), DiskSpace, nil)
	if runtime.GOOS == "linux" {
		c.services = func(ctx context.Context) ([]byte, error) {
			return exec.CommandContext(ctx, "systemctl", "list-units", "--type=service", "--all",
				"--no-legend", "--plain", "--no-pager", "--full").Output()
		}
	}
	return c
}

// NewFrom returns a collector reading from root, for tests.
func NewFrom(root fs.FS, space func(string) (uint64, uint64), services func(context.Context) ([]byte, error)) *Collector {
	return &Collector{root: root, space: space, services: services, now: time.Now}
}

func (c *Collector) read(name string) string {
	raw, err := fs.ReadFile(c.root, name)
	if err != nil {
		return "" // not every machine has every file
	}
	return string(raw)
}

func (c *Collector) number(name string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(c.read(name)), 64)
	return v, err == nil
}

func lines(text string) []string { return strings.Split(strings.TrimRight(text, "\n"), "\n") }

func parseUint(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64)
	return v
}

type cpuTimes struct{ total, idle, wait uint64 }

// cpuNow reads the processor time spent since the machine started.
func (c *Collector) cpuNow() cpuTimes {
	first, _, _ := strings.Cut(c.read("proc/stat"), "\n")
	fields := strings.Fields(first)
	var t cpuTimes
	if len(fields) < 6 || fields[0] != "cpu" {
		return t
	}
	// user nice system idle iowait irq softirq steal; guest time is already
	// counted in user.
	for i, f := range fields[1:min(len(fields), 9)] {
		v := parseUint(f)
		t.total += v
		switch i {
		case 3:
			t.idle = v
		case 4:
			t.wait = v
		}
	}
	return t
}

// virtualInterface reports interfaces whose traffic is also counted elsewhere,
// or never leaves the machine.
func virtualInterface(name string) bool {
	if name == "lo" {
		return true
	}
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "wg", "tun", "tap", "mtnet", "tailscale", "zt"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func (c *Collector) netNow() (in, out uint64) {
	for _, line := range lines(c.read("proc/net/dev")) {
		name, rest, found := strings.Cut(line, ":")
		fields := strings.Fields(rest)
		if !found || len(fields) < 9 || virtualInterface(strings.TrimSpace(name)) {
			continue
		}
		in += parseUint(fields[0])
		out += parseUint(fields[8])
	}
	return in, out
}

// Sample measures the machine now.
func (c *Collector) Sample() Sample {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	s := Sample{Time: now.Unix(), Battery: -1}

	cpu := c.cpuNow()
	// The first sample has nothing to compare with.
	if total := float64(cpu.total - c.cpu.total); !c.sampledAt.IsZero() && cpu.total > c.cpu.total {
		idle := float64(cpu.idle-c.cpu.idle) + float64(cpu.wait-c.cpu.wait)
		s.CPU = max(0, min(100, 100*(total-idle)/total))
		s.IOWait = max(0, min(100, 100*float64(cpu.wait-c.cpu.wait)/total))
	}
	in, out := c.netNow()
	if seconds := now.Sub(c.sampledAt).Seconds(); !c.sampledAt.IsZero() && seconds > 0 && in >= c.netIn && out >= c.netOut {
		s.NetIn, s.NetOut = float64(in-c.netIn)/seconds, float64(out-c.netOut)/seconds
	}
	c.cpu, c.netIn, c.netOut, c.sampledAt = cpu, in, out, now

	if f := strings.Fields(c.read("proc/loadavg")); len(f) >= 3 {
		s.Load1, _ = strconv.ParseFloat(f[0], 64)
		s.Load5, _ = strconv.ParseFloat(f[1], 64)
		s.Load15, _ = strconv.ParseFloat(f[2], 64)
	}
	memory := map[string]uint64{}
	for _, line := range lines(c.read("proc/meminfo")) {
		if f := strings.Fields(line); len(f) >= 2 {
			memory[strings.TrimSuffix(f[0], ":")] = parseUint(f[1]) * 1024
		}
	}
	// Memory used for caches is available again when needed.
	s.MemTotal = memory["MemTotal"]
	s.MemUsed = s.MemTotal - min(s.MemTotal, memory["MemAvailable"])
	s.SwapTotal = memory["SwapTotal"]
	s.SwapUsed = s.SwapTotal - min(s.SwapTotal, memory["SwapFree"])

	total, free := c.space("/")
	s.DiskTotal, s.DiskUsed = total, total-min(total, free)

	if f := strings.Fields(c.read("proc/uptime")); len(f) > 0 {
		up, _ := strconv.ParseFloat(f[0], 64)
		s.Uptime = int64(up)
	}
	zones, _ := fs.Glob(c.root, "sys/class/thermal/thermal_zone*/temp")
	for _, zone := range zones {
		// Some sensors report nonsense when unused.
		if v, ok := c.number(zone); ok && v > 0 && v < 150_000 {
			s.Temp = max(s.Temp, v/1000)
		}
	}
	batteries, _ := fs.Glob(c.root, "sys/class/power_supply/BAT*/capacity")
	sum, count := 0.0, 0
	for _, b := range batteries {
		if v, ok := c.number(b); ok {
			sum, count = sum+v, count+1
		}
		status := strings.TrimSpace(c.read(path.Dir(b) + "/status"))
		s.Charging = s.Charging || status == "Charging"
	}
	if count > 0 {
		s.Battery = int(sum / float64(count))
	}
	return s
}

// Details reads the slower and larger facts.
func (c *Collector) Details() Details {
	d := Details{Arch: runtime.GOARCH, Boot: "BIOS", Disks: []Disk{}, Services: []Service{}, Processes: []Process{}}
	d.Hostname = strings.TrimSpace(c.read("proc/sys/kernel/hostname"))
	if d.Hostname == "" {
		d.Hostname, _ = os.Hostname()
	}
	d.Kernel = strings.TrimSpace(c.read("proc/sys/kernel/osrelease"))
	for _, line := range lines(c.read("etc/os-release")) {
		if name, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			d.OS = strings.Trim(name, `"'`)
		}
	}
	if d.OS == "" {
		d.OS = runtime.GOOS
	}
	for _, line := range lines(c.read("proc/cpuinfo")) {
		key, value, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case "processor":
			d.CPUs++
		case "model name":
			d.CPUModel = strings.TrimSpace(value)
		}
	}
	if d.CPUs == 0 {
		d.CPUs = runtime.NumCPU()
	}
	if _, err := fs.Stat(c.root, "sys/firmware/efi"); err == nil {
		d.Boot = "EFI"
	}
	d.Disks = c.disks()
	d.Services = c.serviceList()
	d.Processes = c.processList(d.CPUs)
	d.Limit()
	return d
}

func (c *Collector) disks() []Disk {
	out := []Disk{}
	seen := map[string]bool{}
	for _, line := range lines(c.read("proc/mounts")) {
		f := strings.Fields(line)
		// Real disks only, each once. Snap packages mount hundreds of images.
		if len(f) < 3 || !strings.HasPrefix(f[0], "/dev/") || f[2] == "squashfs" || seen[f[0]] {
			continue
		}
		// Spaces in mount points are written as \040.
		mount := strings.ReplaceAll(f[1], `\040`, " ")
		total, free := c.space(mount)
		if total == 0 {
			continue
		}
		seen[f[0]] = true
		out = append(out, Disk{Mount: mount, Device: f[0], Type: f[2], Total: total, Used: total - min(total, free)})
	}
	slices.SortFunc(out, func(a, b Disk) int { return strings.Compare(a.Mount, b.Mount) })
	return out
}

func (c *Collector) serviceList() []Service {
	out := []Service{}
	if c.services == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := c.services(ctx)
	if err != nil {
		return out
	}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	for scan.Scan() {
		// unit load active sub description...
		f := strings.Fields(scan.Text())
		if len(f) < 4 || !strings.HasSuffix(f[0], ".service") || f[1] != "loaded" || f[2] == "inactive" {
			continue
		}
		out = append(out, Service{
			Name: strings.TrimSuffix(f[0], ".service"), State: f[2], Detail: f[3], Description: strings.Join(f[4:], " "),
		})
	}
	// Failed services come first.
	rank := func(s Service) int {
		if s.State == "failed" {
			return 0
		}
		return 1
	}
	slices.SortFunc(out, func(a, b Service) int {
		return cmp.Or(rank(a)-rank(b), strings.Compare(a.Name, b.Name))
	})
	return out
}

// processList returns the busiest programs. Their processor use is measured
// since the previous call.
func (c *Collector) processList(cpus int) []Process {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := c.cpuNow().total
	elapsed := float64(total - min(total, c.jiffies))
	times := map[int]uint64{}
	out := []Process{}
	found, _ := fs.Glob(c.root, "proc/[0-9]*/stat")
	for _, name := range found {
		text := c.read(name)
		// The name is in brackets and may itself contain spaces or brackets.
		open, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
		if open < 1 || end < open {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(text[:open]))
		f := strings.Fields(text[end+1:])
		if err != nil || len(f) < 22 {
			continue
		}
		used := parseUint(f[11]) + parseUint(f[12])
		times[pid] = used
		p := Process{PID: pid, Name: text[open+1 : end], Memory: parseUint(f[21]) * uint64(os.Getpagesize())}
		if before, ok := c.processes[pid]; ok && used >= before && elapsed > 0 {
			p.CPU = 100 * float64(cpus) * float64(used-before) / elapsed
		}
		out = append(out, p)
	}
	c.processes, c.jiffies = times, total
	slices.SortFunc(out, func(a, b Process) int {
		return cmp.Or(cmp.Compare(b.CPU, a.CPU), cmp.Compare(b.Memory, a.Memory), a.PID-b.PID)
	})
	return out[:min(len(out), maxProcesses)]
}
