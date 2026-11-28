// Package auth stores user accounts and login sessions.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	iterations    = 600_000
	MinPassword   = 8
	SessionLength = 30 * 24 * time.Hour
	maxAttempts   = 5
	lockout       = time.Minute
)

var (
	ErrBadLogin = errors.New("wrong username or password")
	ErrTooMany  = errors.New("too many attempts, wait a minute and try again")

	userPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	// Names Windows treats as devices cannot be used as folder names there.
	reserved = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)
)

type session struct {
	user    string
	hash    string // password hash at login; changing the password ends the session
	expires time.Time
}

type attempts struct {
	count int
	last  time.Time
}

// Store keeps accounts in a JSON file and sessions in memory.
type Store struct {
	path string

	mu       sync.Mutex
	sessions map[[sha256.Size]byte]session
	tries    map[string]*attempts

	// Limits how many password hashes run at once, so a flood of logins
	// cannot occupy every core of a small machine.
	hashing chan struct{}
}

// New returns a store backed by users.json inside dir.
func New(dir string) *Store {
	return &Store{
		path:     filepath.Join(dir, "users.json"),
		sessions: map[[sha256.Size]byte]session{},
		tries:    map[string]*attempts{},
		hashing:  make(chan struct{}, 2),
	}
}

func (s *Store) load() (map[string]string, error) {
	users := map[string]string{}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return users, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &users); err != nil {
		return nil, fmt.Errorf("read %s: %w", s.path, err)
	}
	return users, nil
}

func (s *Store) save(users map[string]string) error {
	raw, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	// Write to a temporary file first so a crash cannot leave half a file.
	tmp, err := os.CreateTemp(filepath.Dir(s.path), "users-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// SetPassword creates an account (create = true) or changes its password.
func (s *Store) SetPassword(name, password string, create bool) error {
	if !userPattern.MatchString(name) || reserved.MatchString(name) {
		return errors.New("username must be 1-32 characters: a-z, 0-9, - or _")
	}
	if len(password) < MinPassword {
		return fmt.Errorf("password must be at least %d characters", MinPassword)
	}
	users, err := s.load()
	if err != nil {
		return err
	}
	_, exists := users[name]
	if create && exists {
		return fmt.Errorf("user %q already exists", name)
	}
	if !create && !exists {
		return fmt.Errorf("user %q does not exist", name)
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	users[name] = hash
	return s.save(users)
}

// Remove deletes an account. The user's files stay on disk.
func (s *Store) Remove(name string) error {
	users, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := users[name]; !ok {
		return fmt.Errorf("user %q does not exist", name)
	}
	delete(users, name)
	return s.save(users)
}

// List returns all usernames in order.
func (s *Store) List() ([]string, error) {
	users, err := s.load()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(users))
	for name := range users {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// Login checks a password and returns a new session token.
// client identifies the caller (its IP address) for rate limiting.
func (s *Store) Login(client, name, password string) (string, error) {
	if !s.allow(client) {
		return "", ErrTooMany
	}
	users, err := s.load()
	if err != nil {
		return "", err
	}
	hash, known := users[name]

	s.hashing <- struct{}{}
	var ok bool
	if known {
		ok = checkPassword(hash, password)
	} else {
		// Spend the same time on unknown names so they cannot be guessed.
		pbkdf2.Key(sha256.New, password, make([]byte, 16), iterations, sha256.Size)
	}
	<-s.hashing
	if !ok {
		return "", ErrBadLogin
	}

	token := rand.Text()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tries, client)
	for key, old := range s.sessions {
		if now.After(old.expires) {
			delete(s.sessions, key)
		}
	}
	s.sessions[sha256.Sum256([]byte(token))] = session{name, hash, now.Add(SessionLength)}
	return token, nil
}

// allow counts a login attempt and reports whether it may go ahead.
func (s *Store) allow(client string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, a := range s.tries {
		if now.Sub(a.last) > lockout {
			delete(s.tries, key)
		}
	}
	a := s.tries[client]
	if a == nil {
		a = &attempts{}
		s.tries[client] = a
	}
	if a.count >= maxAttempts {
		return false
	}
	a.count++
	a.last = now
	return true
}

// User returns the account a session token belongs to.
func (s *Store) User(token string) (string, bool) {
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	found, ok := s.sessions[key]
	s.mu.Unlock()
	if !ok || time.Now().After(found.expires) {
		return "", false
	}
	users, err := s.load()
	if err != nil || users[found.user] != found.hash {
		return "", false
	}
	return found.user, true
}

// Logout ends a session.
func (s *Store) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sha256.Sum256([]byte(token)))
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func checkPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	if err != nil || rounds < 1 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[3])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
