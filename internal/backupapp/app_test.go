package backupapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"mediator/internal/auth"
	"mediator/internal/backup"
	"mediator/internal/drive"
	"mediator/internal/phones"
	"mediator/internal/server"
)

type fake struct {
	forbidden []string
	quit      bool
	downloads string
	opened    string
}

func (f *fake) Downloads() string { return f.downloads }
func (f *fake) OpenFolder(p string) error {
	f.opened = p
	return nil
}

func (f *fake) ComputerName() string        { return "Test PC" }
func (f *fake) DeviceID() string            { return strings.Repeat("5", 64) }
func (f *fake) Suggested() []string         { return []string{"suggested"} }
func (f *fake) PickFolder() (string, error) { return "", nil }
func (f *fake) Protect(b []byte) ([]byte, error) {
	return append([]byte("sealed:"), reverse(b)...), nil
}
func (f *fake) Unprotect(b []byte) ([]byte, error) {
	return reverse(b[len("sealed:"):]), nil
}
func (f *fake) Installed() bool         { return false }
func (f *fake) Autostart() bool         { return false }
func (f *fake) SetAutostart(bool) error { return nil }
func (f *fake) Forbidden() []string     { return f.forbidden }
func (f *fake) Quit()                   { f.quit = true }
func (f *fake) Uninstall() error        { return nil }

func reverse(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[len(b)-1-i] = c
	}
	return out
}

// asked counts the questions about files the server was asked.
var asked atomic.Int32

func testServer(t *testing.T) (*drive.Drive, func() string) {
	dir := t.TempDir()
	accounts := auth.New(dir)
	if err := accounts.SetPassword("ann", "long-password", true); err != nil {
		t.Fatal(err)
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	paired, err := phones.Open(filepath.Join(dir, "phones.json"))
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/phone/have" {
			asked.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close)
	sum := sha256.Sum256(web.Certificate().Raw)
	fingerprint := hex.EncodeToString(sum[:])
	handler = server.New(accounts, files, fstest.MapFS{}, server.WithPhones(paired, fingerprint, 8444, "", nil))
	return files, func() string {
		code, _ := paired.NewCode("ann")
		return web.URL + "/pair.html#" + url.Values{"c": {code}, "f": {fingerprint}, "a": {web.URL}}.Encode()
	}
}

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 600 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("waited in vain for " + what)
}

func TestApp(t *testing.T) {
	files, link := testServer(t)
	home := t.TempDir()
	documents := filepath.Join(t.TempDir(), "Documents")
	system := filepath.Join(t.TempDir(), "Windows")
	for _, dir := range []string{filepath.Join(documents, "inner"), filepath.Join(system, "x")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(documents, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	platform := &fake{forbidden: []string{system, ""}}
	app, err := Open(home, platform)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); app.Serve(ctx, 0) }()

	if err := app.SetFolders([]string{documents}); err == nil {
		t.Fatal("folders before connecting")
	}
	if err := app.Connect(ctx, "", "", "", ""); err == nil {
		t.Fatal("connected to nothing")
	}
	if err := app.Connect(ctx, link(), "", "", ""); err != nil {
		t.Fatal(err)
	}
	status := app.Status()
	if status.Paired == nil || status.Paired.Name != "Test PC" || status.Chosen || len(status.Suggested) != 1 {
		t.Fatalf("%+v", status)
	}
	// Nothing is sent before the folders are agreed to.
	time.Sleep(300 * time.Millisecond)
	if entries, err := files.List("ann", ""); err != nil || len(entries) != 0 {
		t.Fatalf("sent too early: %+v %v", entries, err)
	}
	for _, bad := range [][]string{{"relative"}, {filepath.VolumeName(documents) + string(filepath.Separator)},
		{filepath.Join(documents, "missing")}, {filepath.Join(system, "x")}, {home},
		{documents, filepath.Join(documents, "inner")}, {filepath.Join(documents, "inner"), documents}, {documents, documents}} {
		if err := app.SetFolders(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := app.SetFolders([]string{`"` + documents + `"`}); err != nil {
		t.Fatal(err)
	}
	wait(t, "the backup", func() bool { s := app.Status(); return s.Last != nil && !s.Running })
	if s := app.Status(); !s.Last.OK || s.Last.Result.Sent != 1 || !strings.HasPrefix(app.Summary(), "Up to date") {
		t.Fatalf("%+v %s", s.Last, app.Summary())
	}

	// Another folder of the same name gets a name of its own, and keeps it.
	second := filepath.Join(t.TempDir(), "Documents")
	if err := os.MkdirAll(second, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, set := range [][]string{{second}, {documents, second}} {
		if err := app.SetFolders(set); err != nil {
			t.Fatal(err)
		}
	}
	if got := app.Status().Folders; got[0].Label != "Documents" || got[1].Label != "Documents 2" {
		t.Fatalf("%+v", got)
	}

	// Started anew with nothing to send, it checks in once and no more.
	cancel()
	<-done
	app.Close()
	if app, err = Open(home, platform); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func(app *App) { defer close(done); app.Serve(ctx, time.Hour) }(app)
	before := asked.Load()
	for range 2 {
		app.mu.Lock()
		app.last = nil
		app.mu.Unlock()
		app.Now()
		wait(t, "a pass", func() bool { s := app.Status(); return s.Last != nil && !s.Running })
	}
	// The first pass may have had files of the new folders to ask about.
	if got := asked.Load() - before; got != 1 {
		t.Fatalf("asked %d times", got)
	}

	if err := app.SetPaused(true); err != nil || app.Summary() != "Paused" {
		t.Fatal("not paused", err)
	}
	cancel()
	<-done
	app.Close()

	// The token is kept sealed, and read back.
	raw, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil || strings.Contains(string(raw), app.token) {
		t.Fatalf("the token is readable in the settings: %v", err)
	}
	again, err := Open(home, platform)
	if err != nil || again.token != app.token || again.token == "" || !again.Paused() {
		t.Fatalf("settings not read back: %v", err)
	}
	if err := again.Disconnect(); err != nil || again.Status().Paired != nil {
		t.Fatal("still connected", err)
	}
	// Connecting again, even by another name, goes on in the same folder.
	if err := again.Connect(context.Background(), link(), "", "", "Renamed"); err != nil {
		t.Fatal(err)
	}
	if got := again.Status().Paired.Name; got != "Test PC" {
		t.Fatalf("a second folder was made: %q", got)
	}
}

func TestAppDownloads(t *testing.T) {
	files, link := testServer(t)
	downloads := t.TempDir()
	documents := filepath.Join(t.TempDir(), "Documents")
	if err := os.MkdirAll(documents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(documents, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	platform := &fake{downloads: downloads}
	app, err := Open(t.TempDir(), platform)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); app.Serve(ctx, time.Hour) }()
	defer func() { cancel(); <-done; app.Close() }()

	if _, err := app.Browse(ctx, ""); err == nil {
		t.Fatal("browsed without a server")
	}
	if err := app.Connect(ctx, link(), "", "", ""); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(downloads, "MEDIA-TOR")
	if app.Destination() != destination {
		t.Fatal(app.Destination())
	}
	// Downloads is backed up, and what lands in the downloads folder is not.
	if err := app.SetFolders([]string{destination}); err == nil {
		t.Fatal("the downloads folder was accepted for backup")
	}
	if err := os.WriteFile(filepath.Join(downloads, "own.txt"), []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.SetFolders([]string{documents, downloads}); err != nil {
		t.Fatal(err)
	}
	backedUp := func() {
		t.Helper()
		app.mu.Lock()
		app.last = nil
		app.mu.Unlock()
		app.Now()
		wait(t, "a backup", func() bool { s := app.Status(); return s.Last != nil && !s.Running })
	}
	backedUp()
	listed, err := app.Browse(ctx, "")
	if err != nil || len(listed.Entries) != 2 {
		t.Fatalf("%+v %v", listed, err)
	}
	if err := app.SetDestination(documents); err == nil {
		t.Fatal("downloads may not replace a backed-up folder")
	}
	if err := app.Get(nil); err == nil {
		t.Fatal("downloaded nothing")
	}
	finished := func() Download {
		t.Helper()
		wait(t, "the download", func() bool { return !app.Status().Download.Active })
		return app.Status().Download
	}
	if err := app.Get([]backup.Entry{{Path: "", Dir: true}}); err != nil {
		t.Fatal(err)
	}
	if d := finished(); d.Saved != 2 || d.Failed != 0 {
		t.Fatalf("%+v", d)
	}
	got := filepath.Join(destination, "Test PC", "Documents", "a.txt")
	if raw, err := os.ReadFile(got); err != nil || string(raw) != "hello" {
		t.Fatalf("%s: %v", got, err)
	}
	found, err := app.Find(ctx, "a.txt")
	if err != nil || len(found.Entries) != 1 {
		t.Fatalf("%+v %v", found, err)
	}
	if err := app.Get(found.Entries); err != nil {
		t.Fatal(err)
	}
	if d := finished(); d.Saved != 1 {
		t.Fatalf("%+v", d)
	}
	if err := app.OpenDestination(); err != nil || platform.opened != destination {
		t.Fatal(platform.opened, err)
	}
	backedUp()
	if entries, err := files.List("ann", "Computer backup/Test PC/"+filepath.Base(downloads)); err != nil || len(entries) != 1 || entries[0].Name != "own.txt" {
		t.Fatalf("downloads were sent back: %+v %v", entries, err)
	}
}

func TestSettingsPageIsGuarded(t *testing.T) {
	platform := &fake{}
	app, err := Open(t.TempDir(), platform)
	if err != nil {
		t.Fatal(err)
	}
	ui, err := app.ServeUI()
	if err != nil {
		t.Fatal(err)
	}
	defer ui.Close()
	u, err := url.Parse(ui.URL)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Fragment != ui.Key || len(ui.Key) < 20 {
		t.Fatal(ui.URL)
	}
	call := func(method, path, key, host string, want int) {
		t.Helper()
		r, err := http.NewRequest(method, "http://"+u.Host+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Key", key)
		if host != "" {
			r.Host = host
		}
		w, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Body.Close()
		body, _ := io.ReadAll(w.Body)
		if w.StatusCode != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.StatusCode, want, body)
		}
		if strings.Contains(string(body), ui.Key) {
			t.Fatal("the key is given away")
		}
	}
	call("GET", "/", "", "", 200)
	call("GET", "/app.js", "", "", 200)
	call("GET", "/api/status", ui.Key, "", 200)
	for _, path := range []string{"/api/connect", "/api/folders", "/api/quit", "/api/uninstall", "/api/pick", "/api/disconnect"} {
		call("POST", path, "", "", 401)
		call("POST", path, "wrong", "", 401)
	}
	call("GET", "/api/status", "", "", 401)
	// A website pointing its own name at this computer.
	call("GET", "/api/status", ui.Key, "evil.example:"+u.Port(), 404)
	call("GET", "/", "", "localhost:"+u.Port(), 404)
	if platform.quit {
		t.Fatal("quit without the key")
	}
	call("POST", "/api/quit", ui.Key, "", 200)
	if !platform.quit {
		t.Fatal("did not quit")
	}
}
