package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveRoutes(t *testing.T) {
	f := setup(t)
	alice, bob, anonymous := f.client("alice"), f.client("bob"), f.client("")

	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	for name, content := range map[string]string{"notes/hello.txt": "hello there", "notes/page.html": "<script>alert(1)</script>", "tool.exe": "MZ"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.drive.List("alice", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "accounts", "alice", "files", "pack.zip"), packed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	list := string(f.call(alice, "GET", "/api/archive"+q("pack.zip"), "", 200))
	if !strings.Contains(list, `"notes/hello.txt"`) || !strings.Contains(list, `"files":3`) {
		t.Fatal(list)
	}
	f.call(anonymous, "GET", "/api/archive"+q("pack.zip"), "", 401)
	f.call(bob, "GET", "/api/archive"+q("pack.zip"), "", 404) // not his file
	f.call(anonymous, "POST", "/api/archive/extract", `{"path":"pack.zip"}`, 401)

	get := func(entry string, view bool, want int) (*http.Response, string) {
		t.Helper()
		address := f.url + "/api/archive/file" + q("pack.zip") + "&entry=" + url.QueryEscape(entry)
		if view {
			address += "&view=1"
		}
		res, err := alice.Get(address)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var body bytes.Buffer
		body.ReadFrom(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s: %d, want %d: %s", entry, res.StatusCode, want, body.String())
		}
		return res, body.String()
	}
	res, body := get("notes/hello.txt", false, 200)
	if body != "hello there" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") || res.ContentLength != 11 {
		t.Fatal(body, res.Header)
	}
	// A web page from inside a ZIP file is shown as text, unable to run.
	res, _ = get("notes/page.html", true, 200)
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") || !strings.HasPrefix(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(res.Header)
	}
	get("tool.exe", true, 415)
	res, _ = get("tool.exe", false, 200)
	if res.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatal(res.Header)
	}
	get("missing", false, 404)
	get("../pack.zip", false, 404)

	var made struct {
		Path  string
		Files int
	}
	if err := json.Unmarshal(f.call(alice, "POST", "/api/archive/extract", `{"path":"pack.zip","entry":"notes"}`, 200), &made); err != nil || made.Path != "notes" || made.Files != 2 {
		t.Fatalf("%+v %v", made, err)
	}
	f.call(alice, "POST", "/api/archive/extract", `{"path":"notes/hello.txt"}`, 422)
	f.call(alice, "GET", "/api/archive"+q("notes/hello.txt"), "", 422)
}
