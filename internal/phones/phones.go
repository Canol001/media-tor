// Package phones keeps the devices allowed to back up to this server: phones
// and computers.
//
// A device is paired with a short code shown in the web app. The code never
// crosses the network: each side proves it knows it, bound to the server's
// certificate, so neither a listener nor an impostor learns anything useful.
// The phone then holds a token that can only add files to its backup folder.
package phones

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	codeLength   = 12 // 60 bits: too many to guess while a code lasts
	codeLife     = 10 * time.Minute
	maxAttempts  = 5
	lockout      = time.Minute
	seenInterval = 10 * time.Minute
	// Without letters and digits that look alike.
	alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	ErrCode    = errors.New("the pairing code is wrong or has expired")
	ErrTooMany = errors.New("too many attempts, wait a minute and try again")
	ErrNone    = errors.New("no such phone")
)

// Computer is the Kind of a computer. A phone has none.
const Computer = "computer"

// Phone is a paired device.
type Phone struct {
	ID        string `json:"id"`
	Kind      string `json:"kind,omitempty"`
	Name      string `json:"name"` // also its backup folder's name
	User      string `json:"user"`
	TokenHash string `json:"tokenHash,omitempty"`
	// AllFiles lets the device download everything, not only its own backup.
	AllFiles bool `json:"allFiles,omitempty"`
	// Device is what the device calls itself, the same each time it connects.
	Device string `json:"device,omitempty"`
	// Returning means this pairing took up an earlier one.
	Returning bool      `json:"-"`
	Created   time.Time `json:"created"`
	LastSeen  time.Time `json:"lastSeen"`
}

type code struct {
	user    string
	expires time.Time
}

type attempts struct {
	count int
	last  time.Time
}

// Store is safe for use by several goroutines.
type Store struct {
	path string

	mu    sync.Mutex
	list  []Phone
	codes map[string]code
	tries map[string]*attempts
}

// Open reads the phones kept in the file at path, which need not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path, codes: map[string]code{}, tries: map[string]*attempts{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.list); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return s, nil
}

// save writes the list. The caller holds s.mu.
func (s *Store) save() error {
	raw, err := json.MarshalIndent(s.list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(s.path+".tmp", s.path)
}

// NewCode makes a single-use code that pairs a phone with user's files.
func (s *Store) NewCode(user string) (string, time.Time) {
	var random [codeLength]byte
	rand.Read(random[:])
	var b strings.Builder
	for _, r := range random {
		b.WriteByte(alphabet[int(r)%len(alphabet)])
	}
	plain, expires := b.String(), time.Now().Add(codeLife)
	s.mu.Lock()
	defer s.mu.Unlock()
	for c, v := range s.codes {
		if time.Now().After(v.expires) || v.user == user {
			delete(s.codes, c) // one code at a time for each person
		}
	}
	s.codes[plain] = code{user, expires}
	return plain[:4] + "-" + plain[4:8] + "-" + plain[8:], expires
}

// Proof shows knowledge of a code without revealing it. role is "phone" or
// "server", and fingerprint is the SHA-256 of the server's certificate.
func Proof(code, role, fingerprint string) string {
	key := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(role + "\n" + fingerprint))
	return hex.EncodeToString(mac.Sum(nil))
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Claim is what a device says about itself when it pairs.
type Claim struct {
	Kind, Name string
	// Device stays the same for one device; empty from earlier apps.
	Device string
	// Previous is the token it had here, if it is connecting again.
	Previous string
}

var devicePattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// earlier finds the pairing this device had before, so that it goes on with the
// same folder instead of sending everything again into a new one. The caller
// holds s.mu.
func (s *Store) earlier(user string, claim Claim) int {
	same := func(p Phone) bool { return p.User == user && p.Kind == claim.Kind }
	if claim.Previous != "" {
		hash := tokenHash(claim.Previous)
		if i := slices.IndexFunc(s.list, func(p Phone) bool { return same(p) && p.TokenHash == hash }); i >= 0 {
			return i
		}
	}
	found := -1
	if claim.Device != "" {
		for i, p := range s.list {
			if same(p) && p.Device == claim.Device && (found < 0 || p.LastSeen.After(s.list[found].LastSeen)) {
				found = i
			}
		}
	}
	return found
}

// Pair adds a device that proves it knows a live code, or takes up its earlier
// pairing. client is the caller's address, for limiting attempts. It returns
// the device, its token and the server's own proof.
func (s *Store) Pair(client string, claim Claim, proof, fingerprint string) (Phone, string, string, error) {
	if claim.Kind != Computer {
		claim.Kind = ""
	}
	if !devicePattern.MatchString(claim.Device) {
		claim.Device = ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, a := range s.tries {
		if now.Sub(a.last) > lockout {
			delete(s.tries, k)
		}
	}
	a := s.tries[client]
	if a == nil {
		a = &attempts{}
		s.tries[client] = a
	}
	if a.count >= maxAttempts {
		return Phone{}, "", "", ErrTooMany
	}
	a.count, a.last = a.count+1, now

	for plain, c := range s.codes {
		if now.After(c.expires) || !hmac.Equal([]byte(proof), []byte(Proof(plain, "phone", fingerprint))) {
			continue
		}
		delete(s.codes, plain)
		delete(s.tries, client)
		token := rand.Text()
		i := s.earlier(c.user, claim)
		// Being allowed everything outlasts a new pairing only if the device
		// proves it is the same one by the token it still holds.
		if i >= 0 && s.list[i].TokenHash != tokenHash(claim.Previous) {
			s.list[i].AllFiles = false
		}
		if i < 0 {
			s.list = append(s.list, Phone{
				ID: strings.ToLower(rand.Text()), Kind: claim.Kind, Name: s.freeName(c.user, claim.Name, claim.Kind),
				User: c.user, Created: now,
			})
			i = len(s.list) - 1
		}
		// The name, and so the folder, stays. The old token stops working.
		s.list[i].TokenHash, s.list[i].LastSeen = tokenHash(token), now
		if claim.Device != "" {
			s.list[i].Device = claim.Device
		}
		p := s.list[i]
		p.Returning = p.Created != now
		if err := s.save(); err != nil {
			return Phone{}, "", "", err
		}
		return p, token, Proof(plain, "server", fingerprint), nil
	}
	return Phone{}, "", "", ErrCode
}

// freeName turns a phone's name into a folder name no other phone of the user
// has. The caller holds s.mu.
func (s *Store) freeName(user, want, kind string) string {
	clean := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return -1
	}, want)
	clean = strings.TrimSpace(clean[:min(len(clean), 40)])
	if clean == "" {
		clean = "Phone"
		if kind == Computer {
			clean = "Computer"
		}
	}
	name := clean
	taken := func(p Phone) bool { return p.User == user && strings.EqualFold(p.Name, name) }
	for n := 2; slices.ContainsFunc(s.list, taken); n++ {
		name = fmt.Sprintf("%s %d", clean, n)
	}
	return name
}

// Authenticate returns the device a token belongs to. device is what it calls
// itself; it is remembered, which teaches pairings made by earlier apps.
func (s *Store) Authenticate(token, device string) (Phone, bool) {
	hash := tokenHash(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(p Phone) bool { return p.TokenHash == hash })
	if i < 0 {
		return Phone{}, false
	}
	learn := devicePattern.MatchString(device) && s.list[i].Device != device
	if learn {
		s.list[i].Device = device
	}
	if learn || time.Since(s.list[i].LastSeen) > seenInterval {
		s.list[i].LastSeen = time.Now()
		_ = s.save() // tried again next time
	}
	return s.list[i], true
}

// List returns a user's phones, without their token hashes.
func (s *Store) List(user string) []Phone {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Phone{}
	for _, p := range s.list {
		if p.User == user {
			p.TokenHash, p.Device = "", ""
			out = append(out, p)
		}
	}
	return out
}

// SetAccess says whether a user's device may download everything, and returns
// its name.
func (s *Store) SetAccess(user, id string, all bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(p Phone) bool { return p.ID == id && p.User == user })
	if i < 0 {
		return "", ErrNone
	}
	s.list[i].AllFiles = all
	return s.list[i].Name, s.save()
}

// Remove unpairs a user's phone and returns its name. Its files stay.
func (s *Store) Remove(user, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(p Phone) bool { return p.ID == id && p.User == user })
	if i < 0 {
		return "", ErrNone
	}
	name := s.list[i].Name
	s.list = slices.Delete(s.list, i, i+1)
	return name, s.save()
}
