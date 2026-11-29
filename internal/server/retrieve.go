package server

// What a paired phone or computer may fetch. A device reads only its own backup
// folder, unless the owner has allowed it everything on the Backups page. It
// can never change or delete anything, and the trash is out of its reach.

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"net/netip"
	"path"
	"strings"

	"mediator/internal/drive"
	"mediator/internal/phones"
)

const (
	maxSearch = 500
	maxTree   = 50_000
)

type fetchedEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"` // below what the device can see
	Dir      bool   `json:"dir"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // milliseconds since 1970
}

type deviceListing struct {
	All       bool           `json:"all"`  // everything, or only this device's backup
	Name      string         `json:"name"` // of the device
	Entries   []fetchedEntry `json:"entries"`
	Truncated bool           `json:"truncated"`
}

// scope is the folder a device sees as its top: all of the files, or its own
// backup.
func scope(p phones.Phone) string {
	if p.AllFiles {
		return ""
	}
	return folderOf(p)
}

// within turns a path a device asks for into one among the person's files.
func within(p phones.Phone, asked string) (string, error) {
	clean, err := drive.Clean(asked)
	if err != nil {
		return "", err
	}
	return path.Join(scope(p), clean), nil
}

func answerWith(w http.ResponseWriter, p phones.Phone, entries []drive.Entry, truncated bool) {
	out := deviceListing{All: p.AllFiles, Name: p.Name, Entries: []fetchedEntry{}, Truncated: truncated}
	prefix := ""
	if top := scope(p); top != "" {
		prefix = top + "/"
	}
	for _, e := range entries {
		// Checked again here: nothing outside the scope is ever listed.
		below, ok := strings.CutPrefix(e.Path, prefix)
		if !ok {
			continue
		}
		out.Entries = append(out.Entries, fetchedEntry{e.Name, below, e.Dir, e.Size, e.Modified.UnixMilli()})
	}
	reply(w, http.StatusOK, out)
}

// emptyTop reports that the device's own folder does not exist yet, which only
// means nothing has been backed up.
func emptyTop(p phones.Phone, asked string, err error) bool {
	return !p.AllFiles && strings.Trim(asked, "/") == "" && errors.Is(err, fs.ErrNotExist)
}

// phoneBrowse lists one folder.
func (s *server) phoneBrowse(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	asked := r.URL.Query().Get("path")
	full, err := within(p, asked)
	if err != nil {
		fail(w, err)
		return
	}
	entries, err := s.drive.List(p.User, full)
	if err != nil && !emptyTop(p, asked, err) {
		fail(w, err)
		return
	}
	answerWith(w, p, entries, false)
}

// phoneTree lists every file below a folder, for downloading it whole.
func (s *server) phoneTree(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	asked := r.URL.Query().Get("path")
	full, err := within(p, asked)
	if err != nil {
		fail(w, err)
		return
	}
	files, truncated, err := s.drive.Files(r.Context(), p.User, full, maxTree)
	if err != nil && !emptyTop(p, asked, err) {
		fail(w, err)
		return
	}
	answerWith(w, p, files, truncated)
}

func (s *server) phoneSearch(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	found, truncated, err := s.drive.SearchIn(r.Context(), p.User, scope(p), r.URL.Query().Get("q"), maxSearch)
	if err != nil && !emptyTop(p, "", err) {
		fail(w, err)
		return
	}
	answerWith(w, p, found, truncated)
}

// askedFile finds the file a device names, within its scope.
func (s *server) askedFile(w http.ResponseWriter, r *http.Request, p phones.Phone) (string, bool) {
	asked := r.URL.Query().Get("path")
	full, err := within(p, asked)
	if err == nil && strings.Trim(asked, "/") == "" {
		err = drive.ErrIsDir
	}
	if err != nil {
		fail(w, err)
		return "", false
	}
	return full, true
}

// phoneFile sends a file. A download that was interrupted can be continued.
func (s *server) phoneFile(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	full, ok := s.askedFile(w, r, p)
	if !ok {
		return
	}
	f, info, err := s.drive.Open(p.User, full)
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	if r.Header.Get("Range") == "" {
		s.logDevice(p, "Downloaded to", full)
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func (s *server) phoneThumb(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	if full, ok := s.askedFile(w, r, p); ok {
		s.sendThumb(w, r, p.User, full)
	}
}

// --- In the web app ---

// phoneAccess sets whether a device may download everything.
func (s *server) phoneAccess(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ All bool }
	if !decode(w, r, &in) {
		return
	}
	// Widening what a device may read is not done over a connection that others
	// could be listening to or changing.
	var subnet netip.Prefix
	if s.network != nil {
		if status, err := s.agentStatus(r.Context()); err == nil {
			subnet = status.Subnet
		}
	}
	if in.All && !protected(r, subnet) {
		reply(w, http.StatusForbidden, map[string]string{"error": "open this page with https:// to allow a device all files"})
		return
	}
	name, err := s.phones.store.SetAccess(user, r.PathValue("id"), in.All)
	if errors.Is(err, phones.ErrNone) {
		reply(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	what := "Limited a device to its own backup"
	if in.All {
		what = "Allowed a device all files"
	}
	s.log(user, what, name, err)
	done(w, err)
}
