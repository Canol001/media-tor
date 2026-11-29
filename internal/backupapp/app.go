// Package backupapp is the backup program on a computer, apart from what only
// its operating system can do: its settings, its timing and its settings page.
package backupapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"mediator/internal/backup"
)

// Platform is what the operating system does for the program.
type Platform interface {
	ComputerName() string
	// DeviceID stays the same for this computer and account, even after the
	// program is removed and installed again. It gives nothing else away.
	DeviceID() string
	// Suggested lists folders worth backing up.
	Suggested() []string
	// PickFolder asks the person for a folder; "" if they change their mind.
	PickFolder() (string, error)
	// Protect and Unprotect keep a secret readable only by this account.
	Protect([]byte) ([]byte, error)
	Unprotect([]byte) ([]byte, error)
	// Installed reports whether the program is installed, which allows
	// starting with the computer and removing it.
	Installed() bool
	Autostart() bool
	SetAutostart(bool) error
	// Forbidden lists places that must not be backed up.
	Forbidden() []string
	// Downloads is the person's folder for downloaded files.
	Downloads() string
	// OpenFolder shows a folder to the person.
	OpenFolder(string) error
	Quit()
	Uninstall() error
}

// Every is how often new and changed files are looked for.
const Every = 30 * time.Minute

type config struct {
	Pairing *backup.Pairing `json:"pairing,omitempty"`
	Token   string          `json:"token,omitempty"` // protected
	Folders []backup.Folder `json:"folders"`
	// Chosen means the person has agreed to which folders are copied. Nothing
	// is sent before.
	Chosen bool `json:"chosen"`
	Paused bool `json:"paused"`
	// Labels remembers every name used on the server and the folder it stood
	// for, so that another folder never takes it over.
	Labels map[string]string `json:"labels,omitempty"`
	// Destination is where downloads go, if the person chose; Downloaded lists
	// every folder they have gone to.
	Destination string   `json:"destination,omitempty"`
	Downloaded  []string `json:"downloaded,omitempty"`
}

// Last is the outcome of the latest pass.
type Last struct {
	When   time.Time     `json:"when"`
	Text   string        `json:"text"`
	OK     bool          `json:"ok"`
	Result backup.Result `json:"result"`
}

// App is safe for use by several goroutines.
type App struct {
	dir      string
	platform Platform
	journal  *backup.Journal

	mu       sync.Mutex
	config   config
	token    string // readable
	running  bool
	progress backup.Progress
	last     *Last
	cancel   context.CancelFunc // of the pass that is running
	known    string             // the token the server has had our mark with

	client      *backup.Client // for browsing and downloading
	clientFor   string         // the token it uses
	getting     Download
	stopGetting context.CancelFunc
	wake        chan struct{}
}

// Open reads the settings kept in dir, which is created if need be.
func Open(dir string, platform Platform) (*App, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a := &App{dir: dir, platform: platform, wake: make(chan struct{}, 1)}
	raw, err := os.ReadFile(a.file("config.json"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &a.config); err != nil {
			return nil, fmt.Errorf("the settings are damaged (%s): %w", a.file("config.json"), err)
		}
	}
	if a.config.Pairing != nil {
		token, err := a.readToken()
		if err != nil {
			// Copied from another account or computer: connect again.
			log.Print("the saved connection cannot be read: ", err)
			a.config.Pairing, a.config.Token = nil, ""
		}
		a.token = token
	}
	a.journal, err = backup.OpenJournal(a.file("done.log"))
	return a, err
}

func (a *App) file(name string) string { return filepath.Join(a.dir, name) }

func (a *App) readToken() (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(a.config.Token)
	if err != nil {
		return "", err
	}
	plain, err := a.platform.Unprotect(sealed)
	return string(plain), err
}

// save writes the settings. The caller holds a.mu.
func (a *App) save() error {
	raw, err := json.MarshalIndent(a.config, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(a.file("config.json.new"), raw, 0o600); err != nil {
		return err
	}
	return os.Rename(a.file("config.json.new"), a.file("config.json"))
}

// stop ends the pass that is running. The caller holds a.mu.
func (a *App) stop() {
	if a.cancel != nil {
		a.cancel()
	}
}

// Now asks for a pass without waiting for the next one.
func (a *App) Now() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Serve makes a pass now and then until ctx ends.
func (a *App) Serve(ctx context.Context, startAfter time.Duration) {
	timer := time.NewTimer(startAfter)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-a.wake:
		}
		a.pass(ctx)
		timer.Reset(Every)
	}
}

func (a *App) pass(ctx context.Context) {
	a.mu.Lock()
	c := a.config
	if c.Pairing == nil || !c.Chosen || c.Paused || len(c.Folders) == 0 {
		a.mu.Unlock()
		return
	}
	pairing := *c.Pairing
	pairing.Token, pairing.Device = a.token, a.platform.DeviceID()
	folders := slices.Clone(c.Folders)
	for i := range folders {
		folders[i].Skip = a.skipped()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.cancel, a.running, a.progress = cancel, true, backup.Progress{Scanning: true}
	a.mu.Unlock()

	result, err := backup.Run(ctx, pairing, folders, a.journal, func(p backup.Progress) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.progress = p
	})
	// With nothing to send the server was not asked: check in, once.
	a.mu.Lock()
	known := a.known == pairing.Token
	a.mu.Unlock()
	checkedIn := result.Address != "" && err == nil
	if !checkedIn && !known && err == nil {
		checkedIn = backup.CheckIn(ctx, pairing) == nil // else next time
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancel, a.running, a.progress = nil, false, backup.Progress{}
	if ctx.Err() != nil {
		return // stopped on purpose: the settings changed
	}
	if checkedIn {
		a.known = pairing.Token
	}
	last := &Last{When: time.Now(), Result: result, OK: err == nil && result.Failed == 0, Text: describe(result, err)}
	a.last = last
	log.Print(last.Text, " ", strings.Join(result.Problems, "; "))
	// Remember where the server answered.
	if result.Address != "" && a.config.Pairing != nil && a.config.Pairing.Fingerprint == pairing.Fingerprint && a.config.Pairing.Address != result.Address {
		changed := *a.config.Pairing
		changed.Address = result.Address
		a.config.Pairing = &changed
		if err := a.save(); err != nil {
			log.Print(err)
		}
	}
}

func files(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

func describe(r backup.Result, err error) string {
	sent := files(r.Sent) + " copied"
	var refused *backup.Refused
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusUnauthorized:
		return "The server no longer accepts this computer. Disconnect, then connect it again."
	case errors.As(err, &refused):
		return sent + ", then the server said: " + refused.Message
	case err != nil && r.Total > 0 && r.Address == "":
		return fmt.Sprintf("%s waiting. The server cannot be reached; is this computer at home? (%v)", files(r.Total), err)
	case err != nil:
		return sent + ", then interrupted: " + err.Error()
	case r.Failed > 0:
		return fmt.Sprintf("%s, %d could not be copied and will be tried again.", sent, r.Failed)
	case r.Sent == 0:
		return "Everything is backed up."
	}
	return sent + ". Everything is backed up."
}

// --- What the settings page does ---

// Status is everything the settings page shows.
type Status struct {
	Computer  string          `json:"computer"`
	Paired    *backup.Pairing `json:"paired"`
	Folders   []backup.Folder `json:"folders"`
	Suggested []string        `json:"suggested"`
	Chosen    bool            `json:"chosen"`
	Paused    bool            `json:"paused"`
	Running   bool            `json:"running"`
	Progress  backup.Progress `json:"progress"`
	Last      *Last           `json:"last"`
	Installed bool            `json:"installed"`
	Autostart bool            `json:"autostart"`

	Destination string   `json:"destination"`
	Download    Download `json:"download"`
}

// Status describes the program now.
func (a *App) Status() Status {
	s := Status{Computer: a.platform.ComputerName(), Installed: a.platform.Installed(), Autostart: a.platform.Autostart()}
	a.mu.Lock()
	defer a.mu.Unlock()
	s.Paired, s.Folders = a.config.Pairing, append([]backup.Folder{}, a.config.Folders...)
	s.Chosen, s.Paused, s.Running, s.Progress, s.Last = a.config.Chosen, a.config.Paused, a.running, a.progress, a.last
	if !s.Chosen {
		s.Suggested = a.platform.Suggested()
	}
	s.Destination, s.Download = a.destination(), a.getting
	s.Download.Problems = slices.Clone(a.getting.Problems)
	return s
}

// Summary is one line for the icon near the clock.
func (a *App) Summary() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.config.Pairing == nil:
		return "Not connected"
	case !a.config.Chosen:
		return "Choose folders to start"
	case a.config.Paused:
		return "Paused"
	case a.running && a.progress.Total > 0:
		return fmt.Sprintf("Copying %d of %d", a.progress.Number, a.progress.Total)
	case a.running:
		return "Looking for new files"
	case a.last != nil && !a.last.OK:
		return "Needs attention"
	case a.last != nil:
		return "Up to date at " + a.last.When.Format("15:04")
	}
	return "Starting"
}

// Paused reports whether copying is paused.
func (a *App) Paused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.config.Paused
}

// Connect pairs with a server, by the link from its web page or by address and
// code.
func (a *App) Connect(ctx context.Context, link, address, code, name string) error {
	var invite backup.Invite
	if strings.TrimSpace(link) != "" {
		var err error
		if invite, err = backup.ParseLink(link); err != nil {
			return err
		}
	} else {
		if strings.TrimSpace(address) == "" || strings.TrimSpace(code) == "" {
			return errors.New("paste the link, or give both the address and the code")
		}
		invite = backup.Invite{Code: code, Addresses: []string{address}}
	}
	if strings.TrimSpace(name) == "" {
		name = a.platform.ComputerName()
	}
	identity := backup.Identity{Device: a.platform.DeviceID()}
	a.mu.Lock()
	if a.config.Pairing != nil {
		identity.PreviousToken, identity.PreviousFingerprint = a.token, a.config.Pairing.Fingerprint
	}
	a.mu.Unlock()
	pairing, err := backup.Pair(ctx, invite, name, identity)
	if err != nil {
		return err
	}
	sealed, err := a.platform.Protect([]byte(pairing.Token))
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stop()
	a.dropDownload()
	// Files go to another server only after the folders are agreed to again.
	if a.config.Pairing == nil || a.config.Pairing.Fingerprint != pairing.Fingerprint {
		a.config.Chosen = false
	}
	// What was sent before is asked about again rather than assumed.
	if err := a.journal.Reset(); err != nil {
		return err
	}
	a.token = pairing.Token
	a.config.Pairing, a.config.Token = &pairing, base64.StdEncoding.EncodeToString(sealed)
	a.config.Paused, a.last = false, nil
	if err := a.save(); err != nil {
		return err
	}
	a.Now()
	return nil
}

// Disconnect forgets the server. Files already copied stay there.
func (a *App) Disconnect() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stop()
	a.dropDownload()
	a.config.Pairing, a.config.Token, a.token = nil, "", ""
	a.config.Chosen, a.last = false, nil
	return errors.Join(a.journal.Reset(), a.save())
}

// dropDownload ends what belongs to the server being left. The caller holds
// a.mu.
func (a *App) dropDownload() {
	if a.stopGetting != nil {
		a.stopGetting()
	}
	if a.client != nil {
		a.client.Close()
		a.client, a.clientFor = nil, ""
	}
}

// within reports whether path is folder or lies inside it.
func within(path, folder string) bool {
	relative, err := filepath.Rel(strings.ToLower(folder), strings.ToLower(path))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// checkFolders cleans a list of folders and refuses those that make no sense.
func (a *App) checkFolders(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		p = strings.Trim(strings.TrimSpace(p), `"`)
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%q is not a full folder path", p)
		}
		p = filepath.Clean(p)
		if filepath.Dir(p) == p {
			return nil, fmt.Errorf("%s is a whole drive: choose folders inside it", p)
		}
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("%s is not a folder that can be opened", p)
		}
		for _, bad := range append(a.platform.Forbidden(), a.dir) {
			if bad != "" && (within(p, bad) || within(bad, p) && bad == a.dir) {
				return nil, fmt.Errorf("%s holds system or program files and is not backed up", p)
			}
		}
		for _, other := range out {
			if within(p, other) || within(other, p) {
				return nil, fmt.Errorf("%s and %s overlap: keep only one", other, p)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// label names a folder on the server. The caller holds a.mu.
func (a *App) label(path string) string {
	for label, was := range a.config.Labels {
		if strings.EqualFold(was, path) {
			return label
		}
	}
	base := backup.CleanName(filepath.Base(path))
	label := base
	taken := func() bool {
		for other := range a.config.Labels {
			if strings.EqualFold(other, label) {
				return true
			}
		}
		return false
	}
	for n := 2; taken(); n++ {
		label = fmt.Sprintf("%s %d", base, n)
	}
	if a.config.Labels == nil {
		a.config.Labels = map[string]string{}
	}
	a.config.Labels[label] = path
	return label
}

// SetFolders chooses what is backed up, and agrees to it being copied.
func (a *App) SetFolders(paths []string) error {
	paths, err := a.checkFolders(paths)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config.Pairing == nil {
		return errors.New("connect to a server first")
	}
	for _, p := range paths {
		if d := a.destination(); d != "" && within(p, d) {
			return fmt.Errorf("%s is where downloads go, so it is not backed up", p)
		}
	}
	a.stop()
	a.config.Folders = []backup.Folder{}
	for _, p := range paths {
		a.config.Folders = append(a.config.Folders, backup.Folder{Path: p, Label: a.label(p)})
	}
	a.config.Chosen = len(paths) > 0
	a.last = nil
	if err := a.save(); err != nil {
		return err
	}
	a.Now()
	return nil
}

// SetPaused stops or continues copying.
func (a *App) SetPaused(paused bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.config.Paused = paused
	if paused {
		a.stop()
	} else {
		a.Now()
	}
	return a.save()
}

// Close stops any pass and closes files.
func (a *App) Close() error {
	a.mu.Lock()
	a.stop()
	a.dropDownload()
	a.mu.Unlock()
	return a.journal.Close()
}
