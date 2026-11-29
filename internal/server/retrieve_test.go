package server

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"mediator/internal/auth"
	"mediator/internal/drive"
	"mediator/internal/phones"
)

func TestDevicesFetch(t *testing.T) {
	dir := t.TempDir()
	accounts := auth.New(dir)
	for _, name := range []string{"alice", "bob"} {
		if err := accounts.SetPassword(name, name+"-password", true); err != nil {
			t.Fatal(err)
		}
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := phones.Open(filepath.Join(dir, "phones.json"))
	if err != nil {
		t.Fatal(err)
	}
	handler := New(accounts, files, fstest.MapFS{}, WithPhones(store, "f", 8444, "", nil))
	pair := func(user, name, previous string) (phones.Phone, string) {
		t.Helper()
		code, _ := store.NewCode(user)
		p, token, _, err := store.Pair("x", phones.Claim{Name: name, Previous: previous, Device: strings.Repeat("a", 64)}, phones.Proof(code, "phone", "f"), "f")
		if err != nil {
			t.Fatal(err)
		}
		return p, token
	}
	device, token := pair("alice", "itel", "")

	put := func(user, path, content string) {
		t.Helper()
		if _, err := files.List(user, ""); err != nil {
			t.Fatal(err)
		}
		full := filepath.Join(dir, "accounts", user, "files", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call := func(token, method, target string, secure bool, want int, header ...string) (string, http.Header) {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		if secure {
			r.TLS = &tls.ConnectionState{}
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, target, w.Code, want, w.Body)
		}
		body, _ := io.ReadAll(w.Body)
		return string(body), w.Header()
	}
	paths := func(body string) []string {
		t.Helper()
		var l deviceListing
		if err := json.Unmarshal([]byte(body), &l); err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, e := range l.Entries {
			out = append(out, e.Path)
		}
		slices.Sort(out)
		return out
	}
	at := func(route, path string) string { return "/phone/" + route + "?path=" + url.QueryEscape(path) }

	// Nothing backed up yet: empty, not an error.
	for _, target := range []string{at("list", ""), at("tree", ""), "/phone/search?q=a"} {
		if body, _ := call(token, "GET", target, true, 200); len(paths(body)) != 0 {
			t.Fatal(body)
		}
	}
	put("alice", "Phone backup/itel/DCIM/a.jpg", "mine-a")
	put("alice", "Phone backup/itel/note.txt", "mine-note")
	put("alice", "Phone backup/itel 2/other.txt", "another device")
	put("alice", "secret.txt", "private")
	put("bob", "Phone backup/itel/bob.txt", "bob's")

	check := func(target string, want ...string) {
		t.Helper()
		body, _ := call(token, "GET", target, true, 200)
		if got := paths(body); !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", target, got, want)
		}
	}
	check(at("list", ""), "DCIM", "note.txt")
	check(at("list", "DCIM"), "DCIM/a.jpg")
	check(at("tree", ""), "DCIM/a.jpg", "note.txt")
	check("/phone/search?q=.t", "note.txt") // not secret.txt or the other device's

	body, headers := call(token, "GET", at("file", "note.txt"), true, 200)
	if body != "mine-note" || !strings.HasPrefix(headers.Get("Content-Disposition"), "attachment") {
		t.Fatal(body, headers)
	}
	if body, _ = call(token, "GET", at("file", "note.txt"), true, 206, "Range", "bytes=5-"); body != "note" {
		t.Fatal(body)
	}
	// No way out of the device's own folder.
	for _, outside := range []string{"../itel 2/other.txt", "../../secret.txt", "secret.txt", "..", "DCIM/../../itel 2/other.txt",
		"Phone backup/itel 2/other.txt", `..\..\secret.txt`} {
		for _, route := range []string{"file", "list", "tree", "thumb"} {
			r := httptest.NewRequest("GET", at(route, outside), nil)
			r.TLS = &tls.ConnectionState{}
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code < 400 || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "another") {
				t.Fatalf("%s %q: %d %s", route, outside, w.Code, w.Body)
			}
		}
	}
	call(token, "GET", at("file", ""), true, 400)
	call(token, "GET", at("list", ""), false, 403) // never unencrypted
	call("", "GET", at("list", ""), true, 401)
	call("wrong", "GET", at("file", "note.txt"), true, 401)
	// Reading only: there is no way to change anything.
	for _, method := range []string{"DELETE", "PUT", "POST"} {
		r := httptest.NewRequest(method, at("file", "note.txt"), nil)
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code < 400 {
			t.Fatal(method, w.Code)
		}
	}

	// Allowing everything is done by the owner, over a protected connection.
	session, err := accounts.Login("y", "alice", "alice-password")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := accounts.Login("y", "bob", "bob-password")
	if err != nil {
		t.Fatal(err)
	}
	allow := func(session string, all, secure bool, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/phones/"+device.ID+"/access", strings.NewReader(`{"all":`+map[bool]string{true: "true", false: "false"}[all]+`}`))
		name := cookieName
		if secure {
			r.TLS = &tls.ConnectionState{}
			name = sessionCookie(r)
		}
		if session != "" {
			r.AddCookie(&http.Cookie{Name: name, Value: session})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("access: %d, want %d: %s", w.Code, want, w.Body)
		}
	}
	allow("", true, true, 401)
	allow(stranger, true, true, 404)
	allow(session, true, false, 403) // plain home Wi-Fi
	allow(session, true, true, 204)
	check(at("list", ""), "Phone backup", "secret.txt")
	check("/phone/search?q=other", "Phone backup/itel 2/other.txt")
	if body, _ = call(token, "GET", at("file", "secret.txt"), true, 200); body != "private" {
		t.Fatal(body)
	}
	call(token, "GET", at("file", "../bob/files/Phone backup/itel/bob.txt"), true, 400)

	// Connecting again with the token keeps the permission; without it, as from
	// a reinstalled app, it must be given again.
	if again, next := pair("alice", "itel", token); !again.AllFiles {
		t.Fatalf("%+v", again)
	} else {
		token = next
	}
	again, token := pair("alice", "itel", "")
	if again.ID != device.ID || again.AllFiles {
		t.Fatalf("%+v", again)
	}
	call(token, "GET", at("file", "secret.txt"), true, 404)
	allow(session, true, true, 204)
	allow(session, false, false, 204) // taking away needs no protection
	call(token, "GET", at("file", "secret.txt"), true, 404)
}
