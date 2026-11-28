package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"mediator/internal/auth"
	"mediator/internal/drive"
)

func TestFirstAccount(t *testing.T) {
	dir := t.TempDir()
	accounts := auth.New(dir)
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	codeFile := filepath.Join(dir, "setup-code")
	code, err := SetupCode(codeFile)
	if again, _ := SetupCode(codeFile); err != nil || len(code) != 8 || again != code {
		t.Fatalf("code %q %v", code, err)
	}
	handler := New(accounts, files, fstest.MapFS{}, WithSetup(codeFile))
	call := func(from, method, path, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = from + ":1000"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s from %s: %d, want %d: %s", method, path, from, w.Code, want, w.Body)
		}
		if path == "/api/setup" && method == "POST" && want == 200 && w.Result().Cookies()[0].Name != cookieName {
			t.Fatal("not signed in afterwards")
		}
		return w.Body.String()
	}
	body := func(c, name, password string) string {
		return `{"code":"` + c + `","username":"` + name + `","password":"` + password + `"}`
	}
	if got := call("127.0.0.1", "GET", "/api/setup", "", 200); !strings.Contains(got, `"needed":true`) {
		t.Fatal(got)
	}
	// Not over plain home Wi-Fi, and not without the code.
	call("192.168.1.9", "POST", "/api/setup", body(code, "ann", "long-password"), 403)
	call("127.0.0.1", "POST", "/api/setup", body("WRONG234", "ann", "long-password"), 401)
	call("127.0.0.1", "POST", "/api/setup", body(code, "Bad Name!", "long-password"), 400)
	call("127.0.0.1", "POST", "/api/setup", body(code, "ann", "short"), 400)
	call("127.0.0.1", "POST", "/api/setup", body(strings.ToLower(code[:4]+"-"+code[4:]), "Ann", "long-password"), 200)
	if _, err := os.Stat(codeFile); !os.IsNotExist(err) {
		t.Fatal("the code file remains")
	}
	// Once only.
	call("127.0.0.1", "POST", "/api/setup", body(code, "eve", "long-password"), 409)
	if got := call("127.0.0.1", "GET", "/api/setup", "", 200); !strings.Contains(got, `"needed":false`) {
		t.Fatal(got)
	}
	if names, _ := accounts.List(); len(names) != 1 || names[0] != "ann" {
		t.Fatal(names)
	}

	// Guessing is limited.
	if err := accounts.Remove("ann"); err != nil {
		t.Fatal(err)
	}
	for range maxSetupTries {
		call("127.0.0.1", "POST", "/api/setup", body("WRONG234", "x", "long-password"), 401)
	}
	call("127.0.0.1", "POST", "/api/setup", body(code, "x", "long-password"), http.StatusTooManyRequests)
}
