package server

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"mediator/internal/activity"
	"mediator/internal/auth"
	"mediator/internal/drive"
	"mediator/internal/monitor"
)

func TestHealthAndActivity(t *testing.T) {
	dir := t.TempDir()
	accounts := auth.New(dir)
	for _, name := range []string{"owner", "guest"} {
		if err := accounts.SetPassword(name, name+"-password", true); err != nil {
			t.Fatal(err)
		}
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dir, "activity.jsonl")
	record, err := activity.Open(logFile)
	if err != nil {
		t.Fatal(err)
	}
	collector := monitor.NewFrom(fstest.MapFS{"proc/sys/kernel/hostname": {Data: []byte("box")}},
		func(string) (uint64, uint64) { return 10, 5 }, nil)
	history := &monitor.History{}
	history.Add(collector.Sample())
	ts := httptest.NewServer(New(accounts, files, fstest.MapFS{},
		WithNetwork(filepath.Join(dir, "none.sock"), "owner"),
		WithMonitor(collector, history), WithActivity(record)))
	defer ts.Close()

	f := &fixture{t: t, url: ts.URL}
	client := func(name string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		f.call(c, "POST", "/api/login", `{"username":"`+name+`","password":"`+name+`-password"}`, 200)
		return c
	}
	owner, guest := client("owner"), client("guest")
	anon := &http.Client{}
	f.call(anon, "GET", "/api/system", "", 401)
	f.call(anon, "GET", "/api/activity", "", 401)
	f.call(anon, "POST", "/api/login", `{"username":"owner","password":"wrong"}`, 401)

	got := string(f.call(owner, "GET", "/api/system?range=day", "", 200))
	if !strings.Contains(got, `"hostname":"box"`) || !strings.Contains(got, `"diskTotal":10`) {
		t.Fatalf("health: %s", got)
	}
	f.call(guest, "GET", "/api/system", "", 403)
	f.call(guest, "GET", "/api/network/devices/x/stats", "", 403)
	f.call(owner, "GET", "/api/network/devices/x/stats", "", 502)

	f.call(owner, "POST", "/api/folders", `{"path":"mine"}`, 204)
	f.call(guest, "POST", "/api/folders", `{"path":"theirs"}`, 204)
	f.call(guest, "POST", "/api/folders", `{"path":"theirs"}`, 409)
	f.put(guest, "theirs/a.txt", []byte("hi"))
	f.call(guest, "DELETE", "/api/files?path=theirs", "", 200)

	read := func(c *http.Client) []activity.Entry {
		var out struct{ Entries []activity.Entry }
		if err := json.Unmarshal(f.call(c, "GET", "/api/activity", "", 200), &out); err != nil {
			t.Fatal(err)
		}
		return out.Entries
	}
	theirs := read(guest)
	for _, e := range theirs {
		if e.User != "guest" {
			t.Fatalf("a guest sees %+v", e)
		}
	}
	if len(theirs) != 5 || theirs[0].Action != "Moved to trash" || theirs[1].Action != "Uploaded" || theirs[2].Error == "" {
		t.Fatalf("guest's record: %+v", theirs)
	}
	all := read(owner)
	if len(all) != 8 {
		t.Fatalf("owner's record has %d entries: %+v", len(all), all)
	}

	// The record survives a restart, and a damaged line does not spoil it.
	broken, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	broken.WriteString("{half a li")
	broken.Close()
	again, err := activity.Open(logFile)
	if err != nil || len(again.List("", 100)) != 8 {
		t.Fatalf("reopened: %v", err)
	}
	for range 2100 {
		again.Add(activity.Entry{User: "x", Action: "Many"})
	}
	trimmed, _ := activity.Open(logFile)
	info, _ := os.Stat(logFile)
	if len(trimmed.List("", 10000)) != 500 || info.Size() > 150_000 {
		t.Fatalf("record not shortened: %d bytes", info.Size())
	}
}
