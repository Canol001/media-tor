package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"mediator/internal/auth"
	"mediator/internal/drive"
	"mediator/internal/phones"
)

func TestPhoneBackup(t *testing.T) {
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
	// The fingerprint is only known once the server has its certificate.
	var handler http.Handler
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	defer ts.Close()
	sum := sha256.Sum256(ts.Certificate().Raw)
	fingerprint := hex.EncodeToString(sum[:])
	handler = New(accounts, files, fstest.MapFS{}, WithPhones(store, fingerprint, 8444, "mediator.local", func() []netip.Prefix {
		return []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24"), netip.MustParsePrefix("203.0.113.9/24")}
	}))

	f := &fixture{t: t, url: ts.URL, drive: files}
	web := f.client("")
	web.Transport = ts.Client().Transport
	f.call(web, "POST", "/api/login", `{"username":"alice","password":"alice-password"}`, 200)
	phone := &http.Client{Transport: ts.Client().Transport}
	call := func(token, method, path, body string, want int) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := phone.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, raw)
		}
		out := map[string]any{}
		json.Unmarshal(raw, &out)
		return out
	}
	var shown struct {
		Addresses, Qr []string
		Link, Code    string
	}
	json.Unmarshal(f.call(web, "POST", "/api/phones/code", "", 200), &shown)
	if !slices.Equal(shown.Addresses, []string{"192.168.1.20:8444", "mediator.local:8444"}) {
		t.Fatalf("addresses: %v", shown.Addresses)
	}
	link, err := url.Parse(shown.Link)
	if err != nil || link.Scheme != "https" || link.Path != "/pair.html" {
		t.Fatalf("link %q %v", shown.Link, err)
	}
	given, _ := url.ParseQuery(link.Fragment)
	if given.Get("c") != shown.Code || given.Get("f") != fingerprint || !slices.Equal(given["a"], shown.Addresses) || len(shown.Qr) < 21 || len(shown.Qr) != len(shown.Qr[0]) {
		t.Fatalf("square code carries %v", given)
	}
	home := &phoneSupport{port: 8444, name: "mediator.local", addresses: func() []netip.Prefix {
		return []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24"), netip.MustParsePrefix("192.168.2.7/24")}
	}}
	for asked, first := range map[string]string{
		"192.168.2.7":   "192.168.2.7:8444",  // the connection in use
		"10.77.0.2":     "192.168.1.20:8444", // the private network: phones are not on it
		"localhost":     "192.168.1.20:8444",
		"files.example": "192.168.1.20:8444",
	} {
		got := home.reachable(asked)
		if got[0] != first || got[len(got)-1] != "mediator.local:8444" || slices.Contains(got, "localhost:8444") {
			t.Fatalf("opened as %s: %v", asked, got)
		}
	}
	newCode := func() string {
		var out struct{ Code string }
		json.Unmarshal(f.call(web, "POST", "/api/phones/code", "", 200), &out)
		return out.Code
	}
	pairBody := func(code, fp string) string {
		b, _ := json.Marshal(map[string]string{"name": "Tecno ../Spark: 20", "proof": phones.Proof(code, "phone", fp)})
		return string(b)
	}

	// Wrong code, or right code bound to another certificate, pairs nothing.
	code := newCode()
	call("", "POST", "/phone/pair", pairBody("AAAA-AAAA-AAAA", fingerprint), 401)
	call("", "POST", "/phone/pair", pairBody(code, strings.Repeat("0", 64)), 401)
	got := call("", "POST", "/phone/pair", pairBody(strings.ToLower(code), fingerprint), 200)
	token, name := got["token"].(string), got["name"].(string)
	if got["proof"] != phones.Proof(code, "server", fingerprint) || name != "Tecno Spark 20" || got["user"] != "alice" {
		t.Fatalf("pairing: %v", got)
	}
	call("", "POST", "/phone/pair", pairBody(code, fingerprint), 401) // single use, and the first of five attempts

	have := `{"files":[{"path":"DCIM/Camera/a.jpg","size":5},{"path":"Music/b.mp3","size":1}]}`
	if m := call(token, "POST", "/phone/have", have, 200)["missing"].([]any); len(m) != 2 {
		t.Fatalf("missing: %v", m)
	}
	taken := time.Date(2024, 3, 5, 10, 0, 0, 0, time.UTC)
	start := call(token, "POST", "/phone/uploads", `{"path":"DCIM/Camera/a.jpg","size":5,"modified":`+jsonInt(taken.UnixMilli())+`}`, 200)
	id := start["id"].(string)
	call(token, "POST", "/phone/uploads/"+id+"?offset=0", "hel", 200)
	done := call(token, "POST", "/phone/uploads/"+id+"?offset=3", "lo", 200)
	if done["path"] != "Phone backup/Tecno Spark 20/DCIM/Camera/a.jpg" || done["done"] != true {
		t.Fatalf("upload: %v", done)
	}
	_, info, err := files.Open("alice", done["path"].(string))
	if err != nil || !info.ModTime().Equal(taken) {
		t.Fatalf("the photo's date was lost: %v %v", info.ModTime(), err)
	}
	if m := call(token, "POST", "/phone/have", have, 200)["missing"].([]any); len(m) != 1 || m[0].(float64) != 1 {
		t.Fatalf("after upload, missing: %v", m)
	}
	// A different file with the same name is kept beside it, and then known.
	second := call(token, "POST", "/phone/uploads", `{"path":"DCIM/Camera/a.jpg","size":2,"modified":1}`, 200)
	call(token, "POST", "/phone/uploads/"+second["id"].(string)+"?offset=0", "ab", 200)
	if m := call(token, "POST", "/phone/have", `{"files":[{"path":"DCIM/Camera/a.jpg","size":2}]}`, 200)["missing"].([]any); len(m) != 0 {
		t.Fatal("the renamed copy is not recognised")
	}

	// A phone can reach nothing but its own folder, and read nothing.
	for _, bad := range []string{"../x", "a/../../x", "/", `a\b`} {
		b, _ := json.Marshal(map[string]any{"path": bad, "size": 1})
		call(token, "POST", "/phone/uploads", string(b), 400)
	}
	outside := f.start(web, "elsewhere.txt", 4)
	call(token, "POST", "/phone/uploads/"+outside.ID+"?offset=0", "evil", 400)
	for _, path := range []string{"/api/files", "/api/download?path=elsewhere.txt", "/api/phones"} {
		call(token, "GET", path, "", 401)
	}
	call("wrong", "POST", "/phone/have", have, 401)

	// Another user neither sees nor removes the phone.
	other := &http.Client{Transport: ts.Client().Transport}
	jar := f.client("")
	other.Jar = jar.Jar
	f.call(other, "POST", "/api/login", `{"username":"bob","password":"bob-password"}`, 200)
	var list struct{ Phones []phones.Phone }
	json.Unmarshal(f.call(other, "GET", "/api/phones", "", 200), &list)
	if len(list.Phones) != 0 {
		t.Fatal("bob sees alice's phone")
	}
	json.Unmarshal(f.call(web, "GET", "/api/phones", "", 200), &list)
	if len(list.Phones) != 1 || list.Phones[0].TokenHash != "" {
		t.Fatalf("phones: %+v", list.Phones)
	}
	f.call(other, "DELETE", "/api/phones/"+list.Phones[0].ID, "", 404)

	again, err := phones.Open(filepath.Join(dir, "phones.json"))
	if _, ok := again.Authenticate(token, ""); err != nil || !ok {
		t.Fatal("pairing did not survive a restart")
	}
	f.call(web, "DELETE", "/api/phones/"+list.Phones[0].ID, "", 204)
	call(token, "POST", "/phone/have", have, 401)

	// Guessing is limited.
	for range 4 {
		call("", "POST", "/phone/pair", pairBody("BBBB-BBBB-BBBB", fingerprint), 401)
	}
	call("", "POST", "/phone/pair", pairBody(newCode(), fingerprint), 429)

	// Nothing for phones over an unencrypted connection.
	plain := httptest.NewServer(handler)
	defer plain.Close()
	res, err := http.Get(plain.URL + "/phone/hello")
	if err != nil || res.StatusCode != 403 {
		t.Fatalf("plain HTTP: %v %v", res.StatusCode, err)
	}
	res.Body.Close()
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
