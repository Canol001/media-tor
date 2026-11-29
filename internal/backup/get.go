package backup

// Fetching from the server. A download never overwrites a file on this
// computer, can be continued after an interruption, and puts nothing outside
// the folder it was asked to.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	listLimit  = 32 << 20 // the longest list accepted
	thumbLimit = 4 << 20
	quietLimit = time.Minute // a download that sends nothing for this long has stalled
)

// Entry is a file or folder on the server.
type Entry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Dir      bool   `json:"dir"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // milliseconds since 1970
}

// Listing is what the server shows this computer.
type Listing struct {
	All       bool    `json:"all"`  // every file, or only this computer's backup
	Name      string  `json:"name"` // of this computer on the server
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated"`
}

func (c *Client) listing(ctx context.Context, address string) (Listing, error) {
	var l Listing
	err := c.fetchJSON(ctx, address, &l)
	return l, err
}

// List shows one folder. The empty path is the top.
func (c *Client) List(ctx context.Context, path string) (Listing, error) {
	return c.listing(ctx, "/phone/list?"+url.Values{"path": {path}}.Encode())
}

// Search finds files and folders by name.
func (c *Client) Search(ctx context.Context, query string) (Listing, error) {
	return c.listing(ctx, "/phone/search?"+url.Values{"q": {query}}.Encode())
}

// Files lists every file in a folder and below it.
func (c *Client) Files(ctx context.Context, path string) (Listing, error) {
	return c.listing(ctx, "/phone/tree?"+url.Values{"path": {path}}.Encode())
}

// Thumbnail fetches the small picture of a file.
func (c *Client) Thumbnail(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	response, err := c.get(ctx, "/phone/thumb?"+url.Values{"path": {path}}.Encode(), 0)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(io.LimitReader(response.Body, thumbLimit))
}

// get asks for something, from a byte position onwards. An answer other than
// success is returned as Refused.
func (c *Client) get(ctx context.Context, address string, from int64) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", c.base+address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	if c.device != "" {
		request.Header.Set("X-Device", c.device)
	}
	if from > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusPartialContent && from > 0 {
		return response, nil
	}
	defer response.Body.Close()
	return nil, refusal(response)
}

func (c *Client) fetchJSON(ctx context.Context, address string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	response, err := c.get(ctx, address, 0)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return readJSON(response.Body, listLimit, into)
}

// Wanted is one file to download: the file on the server, and where it goes
// below the destination, with "/" between names.
type Wanted struct {
	Entry
	To string
}

// Place turns a path from the server into one inside folder. Every name is made
// safe, so that nothing can end up elsewhere.
func Place(folder, to string) (string, error) {
	out := folder
	named := false
	for _, part := range strings.Split(to, "/") {
		if part == "" {
			continue
		}
		out = filepath.Join(out, CleanName(part))
		named = true
	}
	if !named {
		return "", errors.New("a file with no name cannot be saved")
	}
	return out, nil
}

// same reports whether the file at path is already the wanted one.
func same(path string, w Wanted) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != w.Size {
		return false
	}
	apart := info.ModTime().UnixMilli() - w.Modified
	return apart > -2000 && apart < 2000
}

// free returns path, or "name (2).ext" and so on if it is taken. there reports
// that the wanted file is already present under one of those names.
func free(path string, w Wanted) (name string, there bool, err error) {
	extension := filepath.Ext(path)
	if extension == filepath.Base(path) {
		extension = ""
	}
	stem := strings.TrimSuffix(path, extension)
	for n := 2; n < 10_000; n++ {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return path, false, nil
		} else if err != nil {
			return "", false, err
		}
		if same(path, w) {
			return path, true, nil
		}
		path = fmt.Sprintf("%s (%d)%s", stem, n, extension)
	}
	return "", false, errors.New("there are too many files with that name")
}

// Download saves one file below folder. progress is told how much has arrived.
// It returns where the file is, and whether it was there already.
func (c *Client) Download(ctx context.Context, w Wanted, folder string, progress func(int64)) (saved string, already bool, err error) {
	target, err := Place(folder, w.To)
	if err != nil {
		return "", false, err
	}
	if saved, already, err = free(target, w); err != nil || already {
		return saved, already, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", false, err
	}
	// The unfinished file is named after this very version, so that an earlier
	// attempt at another one is never continued. Backups leave ".part" alone.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", w.Path, w.Size, w.Modified))
	part := filepath.Join(filepath.Dir(target), "mediator-"+hex.EncodeToString(sum[:10])+".part")

	for attempt := 1; ; attempt++ {
		err = c.fetch(ctx, w, part, progress)
		var refused *Refused
		if err == nil || ctx.Err() != nil || errors.As(err, &refused) || errors.As(err, new(fileError)) || attempt == 3 {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	if err != nil {
		return "", false, err
	}
	// The name may have been taken meanwhile.
	if saved, already, err = free(target, w); err != nil {
		return "", false, err
	}
	if already {
		_ = os.Remove(part)
		return saved, true, nil
	}
	if err := os.Rename(part, saved); err != nil {
		return "", false, err
	}
	if w.Modified > 0 {
		// Failing only means the file shows today's date.
		_ = os.Chtimes(saved, time.Now(), time.UnixMilli(w.Modified))
	}
	return saved, false, nil
}

// fetch brings the file at part up to its full size.
func (c *Client) fetch(ctx context.Context, w Wanted, part string, progress func(int64)) error {
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return fileError{err}
	}
	defer f.Close()
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return fileError{err}
	}
	if have > w.Size {
		have = 0
	}
	if have == w.Size && w.Size > 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	quiet := time.AfterFunc(quietLimit, cancel)
	defer quiet.Stop()
	response, err := c.get(ctx, "/phone/file?"+url.Values{"path": {w.Path}}.Encode(), have)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK {
		have = 0 // the server sends it from the start
	}
	if err := f.Truncate(have); err != nil {
		return fileError{err}
	}
	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return fileError{err}
	}
	buffer := make([]byte, 256<<10)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			quiet.Reset(quietLimit)
			if have+int64(n) > w.Size {
				return fileError{errors.New("the file changed on the server: try again")}
			}
			if _, err := f.Write(buffer[:n]); err != nil {
				return fileError{err}
			}
			have += int64(n)
			if progress != nil {
				progress(have)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if have != w.Size {
		return fileError{errors.New("the file changed on the server: try again")}
	}
	if err := f.Close(); err != nil {
		return fileError{err}
	}
	return nil
}
