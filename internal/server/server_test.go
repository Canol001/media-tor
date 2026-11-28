package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"mediator/internal/auth"
	"mediator/internal/drive"
)

type fixture struct {
	t     *testing.T
	url   string
	dir   string
	auth  *auth.Store
	drive *drive.Drive
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	a := auth.New(dir)
	for _, name := range []string{"alice", "bob"} {
		if err := a.SetPassword(name, name+"-password", true); err != nil {
			t.Fatal(err)
		}
	}
	d, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	web := fstest.MapFS{"index.html": {Data: []byte("home")}}
	ts := httptest.NewServer(New(a, d, web))
	t.Cleanup(ts.Close)
	return &fixture{t, ts.URL, dir, a, d}
}

func (f *fixture) client(name string) *http.Client {
	f.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	c := &http.Client{Jar: jar}
	if name != "" {
		f.call(c, "POST", "/api/login", `{"username":"`+name+`","password":"`+name+`-password"}`, 200)
	}
	return c
}

// call makes a request, checks the status and returns the body.
func (f *fixture) call(c *http.Client, method, path, body string, want int) []byte {
	f.t.Helper()
	req, err := http.NewRequest(method, f.url+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	res, err := c.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	if res.StatusCode != want {
		f.t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, got)
	}
	return got
}

func (f *fixture) start(c *http.Client, path string, size int) drive.Upload {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"path": path, "size": size, "modified": 1})
	var u drive.Upload
	if err := json.Unmarshal(f.call(c, "POST", "/api/uploads", string(body), 200), &u); err != nil {
		f.t.Fatal(err)
	}
	return u
}

func (f *fixture) chunk(c *http.Client, id string, offset int, data string, want int) drive.Upload {
	f.t.Helper()
	got := f.call(c, "PATCH", "/api/uploads/"+id+"?offset="+strconv.Itoa(offset), data, want)
	var u drive.Upload
	if err := json.Unmarshal(got, &u); err != nil {
		f.t.Fatal(err)
	}
	return u
}

func q(path string) string { return "?path=" + url.QueryEscape(path) }

func TestSignInRequired(t *testing.T) {
	f := setup(t)
	anon := f.client("")
	for _, r := range [][2]string{
		{"GET", "/api/me"}, {"GET", "/api/files"}, {"DELETE", "/api/files?path=x"},
		{"GET", "/api/search?q=x"}, {"GET", "/api/recent"}, {"GET", "/api/starred"}, {"POST", "/api/star"},
		{"POST", "/api/copy"}, {"GET", "/api/trash"}, {"DELETE", "/api/trash"}, {"POST", "/api/trash/x"},
		{"DELETE", "/api/trash/x"}, {"GET", "/api/usage"}, {"GET", "/api/view?path=x"},
		{"GET", "/api/thumb?path=x"}, {"POST", "/api/zip"},
		{"POST", "/api/folders"}, {"POST", "/api/move"}, {"GET", "/api/download?path=x"},
		{"POST", "/api/uploads"}, {"GET", "/api/uploads/x"}, {"PATCH", "/api/uploads/x"},
		{"DELETE", "/api/uploads/x"},
	} {
		f.call(anon, r[0], r[1], "", 401)
	}
	if string(f.call(anon, "GET", "/", "", 200)) != "home" {
		t.Fatal("web page not served")
	}
}

func TestSessions(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.call(c, "GET", "/api/me", "", 200)
	f.call(c, "POST", "/api/logout", "", 204)
	f.call(c, "GET", "/api/me", "", 401)

	c = f.client("alice")
	if err := f.auth.SetPassword("alice", "a-new-password", false); err != nil {
		t.Fatal(err)
	}
	f.call(c, "GET", "/api/me", "", 401)
}

func TestLoginRateLimit(t *testing.T) {
	f := setup(t)
	c := f.client("")
	for range 5 {
		f.call(c, "POST", "/api/login", `{"username":"alice","password":"wrong"}`, 401)
	}
	f.call(c, "POST", "/api/login", `{"username":"alice","password":"alice-password"}`, 429)
}

func TestCrossSiteRequestRefused(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	req, _ := http.NewRequest("POST", f.url+"/api/folders", strings.NewReader(`{"path":"x"}`))
	req.Header.Set("Origin", "http://evil.example")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("status %d, want 403", res.StatusCode)
	}
}

func TestResumableUploadAndDownload(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	u := f.start(c, "docs/hello.txt", 11)
	f.chunk(c, u.ID, 0, "hello ", 200)
	f.chunk(c, u.ID, 0, "hello ", 409) // wrong position

	if again := f.start(c, "docs/hello.txt", 11); again.ID != u.ID || again.Offset != 6 {
		t.Fatalf("did not resume: %+v", again)
	}
	f.chunk(c, u.ID, 6, "world and more", 413) // longer than declared
	if done := f.chunk(c, u.ID, 6, "world", 200); !done.Done || done.Path != "docs/hello.txt" {
		t.Fatalf("not finished: %+v", done)
	}
	if got := f.call(c, "GET", "/api/download"+q("docs/hello.txt"), "", 200); string(got) != "hello world" {
		t.Fatalf("downloaded %q", got)
	}

	req, _ := http.NewRequest("GET", f.url+"/api/download"+q("docs/hello.txt"), nil)
	req.Header.Set("Range", "bytes=6-")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	part, _ := io.ReadAll(res.Body)
	if res.StatusCode != 206 || string(part) != "world" {
		t.Fatalf("range: %d %q", res.StatusCode, part)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Fatal("download not sent as an attachment")
	}
}

func TestLargeChunkedUpload(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	data := bytes.Repeat([]byte("0123456789abcdef"), (maxChunk+chunkSize)/16)
	u := f.start(c, "big.bin", len(data))
	f.chunk(c, u.ID, 0, string(data), 413) // one request may not carry it all
	var status drive.Upload
	if err := json.Unmarshal(f.call(c, "GET", "/api/uploads/"+u.ID, "", 200), &status); err != nil {
		t.Fatal(err)
	}
	for off := int(status.Offset); off < len(data); off += chunkSize {
		f.chunk(c, u.ID, off, string(data[off:min(off+chunkSize, len(data))]), 200)
	}
	if got := f.call(c, "GET", "/api/download?path=big.bin", "", 200); !bytes.Equal(got, data) {
		t.Fatal("downloaded data differs")
	}
}

func TestNeverOverwrites(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	for i, want := range []string{"a.txt", "a (2).txt", "a (3).txt"} {
		u := f.start(c, "a.txt", 1)
		if done := f.chunk(c, u.ID, 0, strconv.Itoa(i), 200); done.Path != want {
			t.Fatalf("saved as %q, want %q", done.Path, want)
		}
	}
	f.call(c, "POST", "/api/move", `{"from":"a (2).txt","to":"a.txt"}`, 409)
	if got := f.call(c, "GET", "/api/download?path=a.txt", "", 200); string(got) != "0" {
		t.Fatalf("original changed: %q", got)
	}
}

func TestFolders(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.call(c, "POST", "/api/folders", `{"path":"photos"}`, 204)
	f.call(c, "POST", "/api/folders", `{"path":"photos"}`, 409)
	f.start(c, "photos/empty", 0) // empty files complete at once
	f.call(c, "POST", "/api/move", `{"from":"photos","to":"photos/inner"}`, 400)
	f.call(c, "POST", "/api/move", `{"from":"photos","to":"Photos"}`, 204)
	got := f.call(c, "GET", "/api/files?path=Photos", "", 200)
	if !strings.Contains(string(got), `"name":"empty"`) {
		t.Fatalf("listing: %s", got)
	}
	f.call(c, "DELETE", "/api/files?path=", "", 400)
	f.call(c, "DELETE", "/api/files?path=Photos", "", 200)
	f.call(c, "GET", "/api/files?path=Photos", "", 404)
}

func TestUsersAreSeparate(t *testing.T) {
	f := setup(t)
	alice, bob := f.client("alice"), f.client("bob")
	u := f.start(alice, "secret.txt", 6)
	f.chunk(bob, u.ID, 0, "stolen", 404)
	f.chunk(alice, u.ID, 0, "secret", 200)

	f.call(bob, "GET", "/api/download?path=secret.txt", "", 404)
	for _, bad := range []string{
		"../alice/files/secret.txt", "..", "a/../../alice", `..\..\users.json`,
		"../../users.json", "C:/Windows/win.ini", "NUL", "a//b",
	} {
		f.call(bob, "GET", "/api/download"+q(bad), "", 400)
		f.call(bob, "DELETE", "/api/files"+q(bad), "", 400)
	}
}

func TestSymlinkCannotEscape(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.call(c, "GET", "/api/files", "", 200) // creates alice's folder
	link := filepath.Join(f.dir, "accounts", "alice", "files", "out")
	if err := os.Symlink(f.dir, link); err != nil {
		t.Skip("cannot create symbolic links here: ", err)
	}
	f.call(c, "GET", "/api/download?path=out/users.json", "", 500)
}

func TestOldUploadsRemoved(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	u := f.start(c, "stale.bin", 10)
	if err := f.drive.CleanUploads(time.Hour); err != nil {
		t.Fatal(err)
	}
	f.call(c, "GET", "/api/uploads/"+u.ID, "", 200)
	old := time.Now().Add(-2 * time.Hour)
	part := filepath.Join(f.dir, "accounts", "alice", "uploads", u.ID+".part")
	if err := os.Chtimes(part, old, old); err != nil {
		t.Fatal(err)
	}
	if err := f.drive.CleanUploads(time.Hour); err != nil {
		t.Fatal(err)
	}
	f.call(c, "GET", "/api/uploads/"+u.ID, "", 404)
}
