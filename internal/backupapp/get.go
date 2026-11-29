package backupapp

// Browsing the server and downloading from it.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mediator/internal/backup"
)

// Download is the state of the downloading, running or last finished.
type Download struct {
	Active   bool     `json:"active"`
	Total    int      `json:"total"` // files asked for; 0 while they are being listed
	Number   int      `json:"number"`
	Saved    int      `json:"saved"`
	Already  int      `json:"already"` // were here before
	Failed   int      `json:"failed"`
	File     string   `json:"file"`
	Bytes    int64    `json:"bytes"`
	Size     int64    `json:"size"`
	Text     string   `json:"text"` // how it ended
	Problems []string `json:"problems"`
}

const (
	maxProblems = 5
	// After this many failures in a row, something larger is wrong.
	giveUp = 3
)

var errNotConnected = errors.New("connect to a server first")

// server returns a connection to the paired server, reusing the last one.
func (a *App) server(ctx context.Context) (*backup.Client, error) {
	a.mu.Lock()
	if a.config.Pairing == nil {
		a.mu.Unlock()
		return nil, errNotConnected
	}
	pairing, token := *a.config.Pairing, a.token
	if a.client != nil && a.clientFor == token {
		c := a.client
		a.mu.Unlock()
		return c, nil
	}
	a.mu.Unlock()

	c, err := backup.Connect(ctx, append([]string{pairing.Address}, pairing.Addresses...), pairing.Fingerprint, token)
	if err != nil {
		return nil, fmt.Errorf("the server cannot be reached; is this computer at home? (%w)", err)
	}
	c.Identify(a.platform.DeviceID())
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != nil {
		a.client.Close()
	}
	a.client, a.clientFor = c, token
	return c, nil
}

// forget drops a connection that no longer works, for example after moving to
// another network.
func (a *App) forget(c *backup.Client, err error) {
	var refused *backup.Refused
	if err == nil || errors.As(err, &refused) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client == c {
		a.client.Close()
		a.client, a.clientFor = nil, ""
	}
}

// ask does something with the server, once more with a new connection if the
// old one has gone.
func ask[T any](ctx context.Context, a *App, do func(*backup.Client) (T, error)) (out T, err error) {
	for range 2 {
		var c *backup.Client
		if c, err = a.server(ctx); err != nil {
			return out, err
		}
		out, err = do(c)
		a.forget(c, err)
		var refused *backup.Refused
		if err == nil || errors.As(err, &refused) || ctx.Err() != nil {
			break
		}
	}
	var refused *backup.Refused
	if errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
		err = errors.New("the server no longer accepts this computer: disconnect, then connect it again")
	}
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound && strings.Contains(refused.Message, "404") {
		err = errors.New("the server is an older version that cannot send files: upgrade it")
	}
	return out, err
}

// Browse shows a folder of the server.
func (a *App) Browse(ctx context.Context, folder string) (backup.Listing, error) {
	return ask(ctx, a, func(c *backup.Client) (backup.Listing, error) { return c.List(ctx, folder) })
}

// Find searches the server by name.
func (a *App) Find(ctx context.Context, query string) (backup.Listing, error) {
	return ask(ctx, a, func(c *backup.Client) (backup.Listing, error) { return c.Search(ctx, query) })
}

// Thumbnail fetches the small picture of a file on the server.
func (a *App) Thumbnail(ctx context.Context, file string) ([]byte, error) {
	return ask(ctx, a, func(c *backup.Client) ([]byte, error) { return c.Thumbnail(ctx, file) })
}

// Destination is the folder downloads go to.
func (a *App) Destination() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.destination()
}

// destination is Destination for a caller holding a.mu.
func (a *App) destination() string {
	if a.config.Destination != "" {
		return a.config.Destination
	}
	if downloads := a.platform.Downloads(); downloads != "" {
		return filepath.Join(downloads, "MEDIA-TOR")
	}
	return ""
}

// skipped lists the folders that downloads have gone to: backups leave them
// alone, or what came from the server would be sent back to it. The caller
// holds a.mu.
func (a *App) skipped() []string {
	out := slices.Clone(a.config.Downloaded)
	if d := a.destination(); d != "" {
		out = append(out, d)
	}
	return out
}

// SetDestination chooses where downloads go.
func (a *App) SetDestination(folder string) error {
	folder = strings.Trim(strings.TrimSpace(folder), `"`)
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("%q is not a full folder path", folder)
	}
	folder = filepath.Clean(folder)
	if filepath.Dir(folder) == folder {
		return fmt.Errorf("%s is a whole drive: choose a folder", folder)
	}
	for _, bad := range append(a.platform.Forbidden(), a.dir) {
		if bad != "" && within(folder, bad) {
			return fmt.Errorf("%s holds system or program files: choose another folder", folder)
		}
	}
	if info, err := os.Stat(folder); err == nil && !info.IsDir() {
		return fmt.Errorf("%s is not a folder", folder)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, f := range a.config.Folders {
		if within(f.Path, folder) {
			return fmt.Errorf("%s is being backed up, and would stop being if downloads went to %s", f.Path, folder)
		}
	}
	if a.getting.Active {
		return errors.New("wait for the download to finish, or cancel it")
	}
	a.config.Destination = folder
	return a.save()
}

// Get starts downloading the chosen files and folders.
func (a *App) Get(picked []backup.Entry) error {
	if len(picked) == 0 {
		return errors.New("choose what to download")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.config.Pairing == nil {
		return errNotConnected
	}
	if a.getting.Active {
		return errors.New("a download is running: wait for it, or cancel it")
	}
	folder := a.destination()
	if folder == "" {
		return errors.New("choose where to save first")
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return fmt.Errorf("%s cannot be made: %w", folder, err)
	}
	if !slices.Contains(a.config.Downloaded, folder) {
		a.config.Downloaded = append(a.config.Downloaded, folder)
		if err := a.save(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.stopGetting = cancel
	a.getting = Download{Active: true}
	// A running backup must learn to pass the folder over.
	go func() {
		defer cancel()
		a.download(ctx, picked, folder)
	}()
	return nil
}

// CancelGet stops downloading. What has arrived stays.
func (a *App) CancelGet() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopGetting != nil {
		a.stopGetting()
	}
}

func (a *App) change(f func(*Download)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(&a.getting)
}

// wanted turns what was chosen into the files to fetch.
func (a *App) wanted(ctx context.Context, picked []backup.Entry) ([]backup.Wanted, error) {
	var out []backup.Wanted
	for _, p := range picked {
		if !p.Dir {
			out = append(out, backup.Wanted{Entry: p, To: path.Base(p.Path)})
			continue
		}
		listed, err := ask(ctx, a, func(c *backup.Client) (backup.Listing, error) { return c.Files(ctx, p.Path) })
		if err != nil {
			return nil, err
		}
		if listed.Truncated {
			a.change(func(d *Download) {
				d.Problems = append(d.Problems, "There are too many files for one download: choose smaller folders for the rest.")
			})
		}
		// The top of the server is saved under a name too.
		top := path.Base(p.Path)
		if p.Path == "" {
			top = "My Drive"
			if !listed.All {
				top = listed.Name
			}
		}
		for _, f := range listed.Entries {
			below := f.Path
			if p.Path != "" {
				rest, ok := strings.CutPrefix(f.Path, p.Path+"/")
				if !ok {
					continue
				}
				below = rest
			}
			out = append(out, backup.Wanted{Entry: f, To: top + "/" + below})
		}
	}
	return out, nil
}

func (a *App) download(ctx context.Context, picked []backup.Entry, folder string) {
	finish := func(text string) {
		a.change(func(d *Download) {
			d.Active, d.File, d.Text = false, "", text
			log.Print("download: ", text, " ", strings.Join(d.Problems, "; "))
		})
	}
	wanted, err := a.wanted(ctx, picked)
	if err != nil {
		if ctx.Err() != nil {
			finish("Cancelled.")
		} else {
			finish("Could not download: " + err.Error())
		}
		return
	}
	a.change(func(d *Download) { d.Total = len(wanted) })
	inARow := 0
	for i, w := range wanted {
		a.change(func(d *Download) { d.Number, d.File, d.Bytes, d.Size = i+1, w.To, 0, w.Size })
		already := false
		_, err := ask(ctx, a, func(c *backup.Client) (struct{}, error) {
			var err error
			_, already, err = c.Download(ctx, w, folder, func(n int64) {
				a.change(func(d *Download) { d.Bytes = n })
			})
			return struct{}{}, err
		})
		switch {
		case ctx.Err() != nil:
			finish(fmt.Sprintf("Cancelled after %s.", files(i)))
			return
		case err == nil:
			inARow = 0
			a.change(func(d *Download) {
				if already {
					d.Already++
				} else {
					d.Saved++
				}
			})
		default:
			inARow++
			a.change(func(d *Download) {
				d.Failed++
				if len(d.Problems) < maxProblems {
					d.Problems = append(d.Problems, w.To+": "+err.Error())
				}
			})
			if inARow >= giveUp {
				finish("Stopped, because several files in a row could not be downloaded.")
				return
			}
		}
	}
	a.mu.Lock()
	d := a.getting
	a.mu.Unlock()
	text := files(d.Saved) + " downloaded"
	if d.Already > 0 {
		text += fmt.Sprintf(", %d already here", d.Already)
	}
	if d.Failed > 0 {
		text += fmt.Sprintf(", %d failed", d.Failed)
	}
	if len(wanted) == 0 {
		text = "There were no files to download"
	}
	finish(fmt.Sprintf("%s, at %s.", text, time.Now().Format("15:04")))
}

// OpenDestination shows the downloads folder.
func (a *App) OpenDestination() error {
	folder := a.Destination()
	if folder == "" {
		return errors.New("choose where to save first")
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	return a.platform.OpenFolder(folder)
}
