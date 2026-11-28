package monitor

import (
	"context"
	"strconv"
	"testing"
	"testing/fstest"
	"time"
)

func file(text string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(text)} }

func stat(pid int, name string, cpu, pages int) *fstest.MapFile {
	text := strconv.Itoa(pid) + " (" + name + ") S 1 1 1 0 -1 4194304 0 0 0 0 " +
		strconv.Itoa(cpu) + " 0 0 0 20 0 1 0 100 1000000 " + strconv.Itoa(pages) + " 0 0"
	return file(text)
}

func machine() fstest.MapFS {
	return fstest.MapFS{
		"proc/stat":    file("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 2 3 4\n"),
		"proc/loadavg": file("1.50 1.25 1.00 2/500 999\n"),
		"proc/meminfo": file("MemTotal:        8000 kB\nMemFree:  100 kB\nMemAvailable:    6000 kB\nSwapTotal: 4000 kB\nSwapFree: 3000 kB\n"),
		"proc/uptime":  file("3661.50 100.0\n"),
		"proc/net/dev": file("Inter-|   Receive |  Transmit\n face |bytes packets|bytes packets\n" +
			"    lo: 999999 1 0 0 0 0 0 0 999999 1 0 0 0 0 0 0\n" +
			"  wlp3s0: 1000 1 0 0 0 0 0 0 500 1 0 0 0 0 0 0\n" +
			"  mtnet0: 5000 1 0 0 0 0 0 0 5000 1 0 0 0 0 0 0\n"),
		"proc/sys/kernel/hostname":  file("thinkpad\n"),
		"proc/sys/kernel/osrelease": file("6.8.0-45-generic\n"),
		"etc/os-release":            file("NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.4 LTS\"\n"),
		"proc/cpuinfo":              file("processor\t: 0\nmodel name\t: Intel(R) Core(TM) i5\n\nprocessor\t: 1\nmodel name\t: Intel(R) Core(TM) i5\n"),
		"sys/firmware/efi/vars":     file(""),
		"proc/mounts": file("sysfs /sys sysfs rw 0 0\n/dev/sda2 / ext4 rw 0 0\n/dev/sda2 /var/snap ext4 rw 0 0\n" +
			"/dev/loop0 /snap/core squashfs ro 0 0\n/dev/sdb1 /mnt/My\\040Disk ext4 rw 0 0\n"),
		"sys/class/thermal/thermal_zone0/temp": file("45000\n"),
		"sys/class/thermal/thermal_zone1/temp": file("61500\n"),
		"sys/class/thermal/thermal_zone2/temp": file("-274000\n"),
		"sys/class/power_supply/BAT0/capacity": file("80\n"),
		"sys/class/power_supply/BAT0/status":   file("Charging\n"),
		"sys/class/power_supply/AC/online":     file("1\n"),
		"proc/10/stat":                         stat(10, "idle (old) one", 100, 10),
		"proc/20/stat":                         stat(20, "busy", 100, 2),
		"proc/self-not-a-process/stat":         file("nonsense"),
	}
}

func TestCollect(t *testing.T) {
	m := machine()
	space := func(mount string) (uint64, uint64) { return 1000, 250 }
	services := func(context.Context) ([]byte, error) {
		return []byte("ssh.service loaded active running OpenBSD Secure Shell server\n" +
			"old.service loaded inactive dead Old thing\n" +
			"gone.service not-found inactive dead gone.service\n" +
			"web.service loaded failed failed A web server\n"), nil
	}
	c := NewFrom(m, space, services)
	now := time.Unix(1_000_000, 0)
	c.now = func() time.Time { return now }

	s := c.Sample()
	if s.CPU != 0 || s.NetIn != 0 {
		t.Fatalf("the first sample has no rates: %+v", s)
	}
	if s.MemTotal != 8000*1024 || s.MemUsed != 2000*1024 || s.SwapUsed != 1000*1024 {
		t.Fatalf("memory: %+v", s)
	}
	if s.Load1 != 1.5 || s.Load15 != 1 || s.Uptime != 3661 || s.Temp != 61.5 || s.Battery != 80 || !s.Charging {
		t.Fatalf("sample: %+v", s)
	}
	if s.DiskTotal != 1000 || s.DiskUsed != 750 {
		t.Fatalf("disk: %+v", s)
	}
	c.Details() // first look at the processes

	// Ten seconds later: of 1000 more time units, 500 were idle and 100
	// waiting for disks.
	now = now.Add(10 * time.Second)
	m["proc/stat"] = file("cpu  300 0 300 1200 200 0 0 0 0 0\n")
	m["proc/net/dev"] = file("  wlp3s0: 21000 1 0 0 0 0 0 0 10500 1 0 0 0 0 0 0\n")
	m["proc/20/stat"] = stat(20, "busy", 350, 2)
	s = c.Sample()
	if s.CPU != 40 || s.IOWait != 10 || s.NetIn != 2000 || s.NetOut != 1000 {
		t.Fatalf("rates: cpu %v, wait %v, in %v, out %v", s.CPU, s.IOWait, s.NetIn, s.NetOut)
	}

	d := c.Details()
	if d.Hostname != "thinkpad" || d.OS != "Ubuntu 24.04.4 LTS" || d.CPUs != 2 || d.Boot != "EFI" ||
		d.CPUModel != "Intel(R) Core(TM) i5" || d.Kernel != "6.8.0-45-generic" {
		t.Fatalf("details: %+v", d)
	}
	if len(d.Disks) != 2 || d.Disks[0].Mount != "/" || d.Disks[1].Mount != "/mnt/My Disk" {
		t.Fatalf("disks: %+v", d.Disks)
	}
	if len(d.Services) != 2 || d.Services[0].Name != "web" || d.Services[0].State != "failed" || d.Services[1].Description != "OpenBSD Secure Shell server" {
		t.Fatalf("services: %+v", d.Services)
	}
	// 250 of the 1000 units, on a two-processor machine, is half of one.
	if len(d.Processes) != 2 || d.Processes[0].PID != 20 || d.Processes[0].CPU != 50 || d.Processes[1].Name != "idle (old) one" {
		t.Fatalf("processes: %+v", d.Processes)
	}
}

func TestEmptyMachine(t *testing.T) {
	c := NewFrom(fstest.MapFS{}, func(string) (uint64, uint64) { return 0, 0 }, nil)
	s := c.Sample()
	d := c.Details()
	if s.Battery != -1 || s.MemTotal != 0 || d.Disks == nil || d.Services == nil || d.Processes == nil {
		t.Fatalf("%+v %+v", s, d)
	}
}

func TestHistory(t *testing.T) {
	h := &History{}
	if _, ok := h.Latest(); ok {
		t.Fatal("empty history has a sample")
	}
	// A day and a half, one sample a minute.
	for i := range 36 * 60 {
		h.Add(Sample{Time: int64(i * 60), CPU: float64(i % 10)})
	}
	hour, day := h.Range("hour"), h.Range("day")
	if len(hour) != 61 {
		t.Fatalf("%d samples in the hour", len(hour))
	}
	if len(day) < 285 || len(day) > 290 {
		t.Fatalf("%d points in the day", len(day))
	}
	if got := day[0].CPU; got != 2 && got != 7 {
		t.Fatalf("five-minute average %v", got)
	}
	if latest, _ := h.Latest(); latest.Time != int64((36*60-1)*60) {
		t.Fatal("wrong latest")
	}
}
