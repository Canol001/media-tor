package server

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"mediator/internal/auth"
	"mediator/internal/drive"
)

// fakeAgent answers on a socket as a connected agent would, and records what it
// is asked to do.
func fakeAgent(t *testing.T) (socket string, asked *[]string) {
	t.Helper()
	// Socket paths must be short.
	dir, err := os.MkdirTemp("", "mt")
	if err != nil {
		t.Fatal(err)
	}
	socket = filepath.Join(dir, "a.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	asked = &[]string{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			w.Write([]byte(`{"state":"connected","subnet":"10.77.0.0/16","peers":[]}`))
			return
		}
		if r.Method != http.MethodGet {
			*asked = append(*asked, r.Method+" "+r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"done":true}`))
	})}
	go srv.Serve(listener)
	t.Cleanup(func() {
		srv.Close()
		os.RemoveAll(dir)
	})
	return socket, asked
}

func TestNetworkPermissions(t *testing.T) {
	socket, asked := fakeAgent(t)
	dir := t.TempDir()
	accounts := auth.New(dir)
	if err := accounts.SetPassword("owner", "owner-password", true); err != nil {
		t.Fatal(err)
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	handler := New(accounts, files, fstest.MapFS{}, WithNetwork(socket, ""))

	login := func(name string) *http.Cookie {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/login",
			strings.NewReader(`{"username":"`+name+`","password":"`+name+`-password"}`)))
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		return w.Result().Cookies()[0]
	}
	call := func(cookie *http.Cookie, from, method, path string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.RemoteAddr = netip.AddrPortFrom(netip.MustParseAddr(from), 5000).String()
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s from %s: status %d, want %d: %s", method, path, from, w.Code, want, w.Body)
		}
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	changes := [][2]string{
		{"POST", "/api/network/up"}, {"POST", "/api/network/down"}, {"POST", "/api/network/leave"},
		{"POST", "/api/network/join"}, {"POST", "/api/network/keys"},
		{"POST", "/api/network/devices/abc/approve"}, {"DELETE", "/api/network/devices/abc"},
	}

	call(nil, "127.0.0.1", "GET", "/api/network", 401)
	owner := login("owner")

	// Over plain home Wi-Fi the owner may look but not change anything.
	if got := call(owner, "192.168.1.20", "GET", "/api/network", 200); got["canChange"] != false || got["status"] == nil {
		t.Fatalf("from the LAN: %v", got)
	}
	for _, c := range changes {
		call(owner, "192.168.1.20", c[0], c[1], 403)
	}
	if len(*asked) != 0 {
		t.Fatalf("the agent was reached: %v", *asked)
	}

	// From this computer or through the private network, changes work.
	for _, from := range []string{"127.0.0.1", "10.77.0.3", "::1"} {
		if got := call(owner, from, "GET", "/api/network", 200); got["canChange"] != true {
			t.Fatalf("from %s: %v", from, got)
		}
	}
	for _, c := range changes {
		call(owner, "10.77.0.3", c[0], c[1], 200)
	}
	if len(*asked) != len(changes) || (*asked)[6] != "DELETE /devices/abc" {
		t.Fatalf("the agent was asked: %v", *asked)
	}
	call(owner, "127.0.0.1", "POST", "/api/network/status", 404)

	// With a second account and no named owner, neither may.
	if err := accounts.SetPassword("guest", "guest-password", true); err != nil {
		t.Fatal(err)
	}
	guest := login("guest")
	if got := call(guest, "127.0.0.1", "GET", "/api/network", 200); got["status"] != nil || got["owner"] != false {
		t.Fatalf("guest sees %v", got)
	}
	call(guest, "127.0.0.1", "POST", "/api/network/leave", 403)
	call(guest, "127.0.0.1", "GET", "/api/network/devices", 403)
	call(owner, "127.0.0.1", "POST", "/api/network/up", 403)

	handler = New(accounts, files, fstest.MapFS{}, WithNetwork(socket, "owner"))
	owner, guest = login("owner"), login("guest")
	call(owner, "127.0.0.1", "POST", "/api/network/up", 200)
	call(guest, "127.0.0.1", "POST", "/api/network/up", 403)

	// Without an agent, the page says so.
	handler = New(accounts, files, fstest.MapFS{}, WithNetwork(socket+".missing", "owner"))
	owner = login("owner")
	if got := call(owner, "127.0.0.1", "GET", "/api/network", 200); got["installed"] != false {
		t.Fatalf("without an agent: %v", got)
	}
	call(owner, "127.0.0.1", "POST", "/api/network/up", 502)
}
