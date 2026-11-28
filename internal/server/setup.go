package server

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"mediator/internal/auth"
)

// A new server has no account. Whoever creates the first one must give the code
// the installer printed, so a stranger on the same network cannot claim it.

type firstRun struct {
	codeFile string

	mu       sync.Mutex
	failures int
	last     time.Time
}

const maxSetupTries = 5

// WithSetup lets the first account be created in the browser, with the code
// kept in codeFile.
func WithSetup(codeFile string) Option {
	return func(s *server) { s.first = &firstRun{codeFile: codeFile} }
}

// SetupCode returns the code in codeFile, making one if there is none.
func SetupCode(codeFile string) (string, error) {
	raw, err := os.ReadFile(codeFile)
	if code := strings.TrimSpace(string(raw)); err == nil && len(code) >= 8 {
		return code, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	code := rand.Text()[:8]
	return code, os.WriteFile(codeFile, []byte(code+"\n"), 0o600)
}

func (s *server) setupNeeded() (bool, error) {
	if s.first == nil {
		return false, nil
	}
	names, err := s.auth.List()
	return err == nil && len(names) == 0, err
}

func (s *server) setupStatus(w http.ResponseWriter, r *http.Request) {
	needed, err := s.setupNeeded()
	if err != nil {
		fail(w, err)
		return
	}
	answer := map[string]any{"needed": needed}
	if needed {
		// A password is about to be chosen: it must not be overheard.
		answer["protected"] = protected(r, netip.Prefix{})
	}
	reply(w, http.StatusOK, answer)
}

func (s *server) setupCreate(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code, Username, Password string }
	if !decode(w, r, &in) {
		return
	}
	refuse := func(status int, message string) {
		reply(w, status, map[string]string{"error": message})
	}
	if s.first == nil {
		refuse(http.StatusNotFound, "this server is set up from the command line")
		return
	}
	s.first.mu.Lock()
	defer s.first.mu.Unlock()
	needed, err := s.setupNeeded()
	switch {
	case err != nil:
		fail(w, err)
		return
	case !needed:
		refuse(http.StatusConflict, "this server already has an account: sign in")
		return
	case !protected(r, netip.Prefix{}):
		refuse(http.StatusForbidden, "open this page with https:// to create the account")
		return
	}
	if time.Since(s.first.last) > time.Minute {
		s.first.failures = 0
	}
	if s.first.failures >= maxSetupTries {
		refuse(http.StatusTooManyRequests, auth.ErrTooMany.Error())
		return
	}
	want, err := SetupCode(s.first.codeFile)
	if err != nil {
		fail(w, err)
		return
	}
	given := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(in.Code))
	if subtle.ConstantTimeCompare([]byte(given), []byte(want)) != 1 {
		s.first.failures++
		s.first.last = time.Now()
		refuse(http.StatusUnauthorized, "that setup code is not right")
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if err := s.auth.SetPassword(name, in.Password, true); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	s.first.failures = 0
	_ = os.Remove(s.first.codeFile) // unused once an account exists
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	token, err := s.auth.Login(client, name, in.Password)
	if err != nil {
		fail(w, err)
		return
	}
	s.log(name, "Created the first account", "from "+client, nil)
	setCookie(w, r, token, int(auth.SessionLength.Seconds()))
	reply(w, http.StatusOK, map[string]string{"username": name})
}
