package server

import (
	"mime"
	"net/http"
	"path"
	"strings"

	"mediator/internal/drive"
)

const (
	searchLimit = 500
	recentLimit = 100
)

// viewTypes are the files a browser may show in place. Anything that could run
// scripts, such as HTML or SVG, is served as plain text.
var viewTypes = func() map[string]string {
	types := map[string]string{
		".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif",
		".webp": "image/webp", ".bmp": "image/bmp", ".avif": "image/avif",
		".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".ogv": "video/ogg",
		".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".opus": "audio/ogg",
		".m4a": "audio/mp4", ".aac": "audio/aac", ".flac": "audio/flac",
		".pdf": "application/pdf",
	}
	// An SVG is a picture, but one that can carry scripts: see view.
	types[".svg"] = "image/svg+xml"
	for _, ext := range strings.Fields("txt md csv log json xml yml yaml ini conf toml env go js mjs ts css " +
		"html htm php py rb sh bat ps1 sql java c h cpp hpp cs rs kt swift srt vtt") {
		types["."+ext] = "text/plain; charset=utf-8"
	}
	return types
}()

// view sends a file to be shown in the browser rather than downloaded.
func (s *server) view(w http.ResponseWriter, r *http.Request, user string) {
	f, info, err := s.drive.Open(user, r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	contentType, ok := viewTypes[strings.ToLower(path.Ext(info.Name()))]
	if !ok {
		fail(w, drive.ErrNoPreview)
		return
	}
	h := w.Header()
	h.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": info.Name()}))
	h.Set("Cache-Control", "private, no-cache")
	showAs(h, contentType)
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// showAs sets the headers under which a person's file may be shown in the
// browser without being able to act as part of this web app.
func showAs(h http.Header, contentType string) {
	h.Set("Content-Type", contentType)
	// Even if opened directly, a file can load nothing but itself.
	const own = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'"
	switch {
	case contentType == "application/pdf":
		// Shown in a frame by the app's own pages. Stricter rules would stop
		// the browser's PDF reader.
		h.Set("Content-Security-Policy", "frame-ancestors 'self'")
		h.Set("X-Frame-Options", "SAMEORIGIN")
	case strings.HasPrefix(contentType, "text/"), contentType == "image/svg+xml":
		// The sandbox stops any script, even if the file is opened directly.
		h.Set("Content-Security-Policy", "sandbox; "+own)
	default:
		// No sandbox: a video player in its own tab must send the session
		// cookie to fetch more of the file.
		h.Set("Content-Security-Policy", own)
	}
}

func (s *server) thumb(w http.ResponseWriter, r *http.Request, user string) {
	s.sendThumb(w, r, user, r.URL.Query().Get("path"))
}

// sendThumb sends the small picture of one of a user's files.
func (s *server) sendThumb(w http.ResponseWriter, r *http.Request, user, path string) {
	f, err := s.drive.Thumbnail(user, path)
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		fail(w, err)
		return
	}
	// The page adds the file's date to the address, so a changed file is
	// fetched again.
	w.Header().Set("Cache-Control", "private, max-age=604800")
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// zip downloads several items as one file. It takes a form post, so the
// browser saves the answer itself without holding it in memory.
func (s *server) zip(w http.ResponseWriter, r *http.Request, user string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		fail(w, drive.ErrBadInput)
		return
	}
	z, err := s.drive.PrepareZip(user, r.PostForm["path"])
	if err != nil {
		fail(w, err)
		return
	}
	defer z.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": z.Name}))
	if err := z.Write(r.Context(), w); err != nil {
		// Too late for an error message: cut the connection, so the browser
		// does not take a broken file for a complete one.
		panic(http.ErrAbortHandler)
	}
}

func (s *server) search(w http.ResponseWriter, r *http.Request, user string) {
	found, truncated, err := s.drive.Search(r.Context(), user, r.URL.Query().Get("q"), searchLimit)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"entries": found, "truncated": truncated})
}

func (s *server) recent(w http.ResponseWriter, r *http.Request, user string) {
	found, err := s.drive.Recent(r.Context(), user, recentLimit)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"entries": found})
}

func (s *server) starred(w http.ResponseWriter, _ *http.Request, user string) {
	found, err := s.drive.Starred(user)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"entries": found})
}

func (s *server) star(w http.ResponseWriter, r *http.Request, user string) {
	var in struct {
		Paths   []string
		Starred bool
	}
	if decode(w, r, &in) {
		done(w, s.drive.SetStarred(user, in.Paths, in.Starred))
	}
}

func (s *server) copy(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ From, To string }
	if !decode(w, r, &in) {
		return
	}
	final, err := s.drive.Copy(r.Context(), user, in.From, in.To)
	s.log(user, "Copied", in.From+" → "+final, err)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"path": final})
}

func (s *server) trash(w http.ResponseWriter, r *http.Request, user string) {
	id, err := s.drive.Trash(user, r.URL.Query().Get("path"))
	s.log(user, "Moved to trash", r.URL.Query().Get("path"), err)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"id": id})
}

func (s *server) trashList(w http.ResponseWriter, _ *http.Request, user string) {
	items, err := s.drive.TrashList(user)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"entries": items, "keptDays": int(drive.TrashKept.Hours() / 24)})
}

func (s *server) restore(w http.ResponseWriter, r *http.Request, user string) {
	final, err := s.drive.Restore(user, r.PathValue("id"))
	s.log(user, "Restored", final, err)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"path": final})
}

func (s *server) purge(w http.ResponseWriter, r *http.Request, user string) {
	err := s.drive.Purge(user, r.PathValue("id"))
	s.log(user, "Deleted forever", "one item", err)
	done(w, err)
}

func (s *server) emptyTrash(w http.ResponseWriter, _ *http.Request, user string) {
	err := s.drive.EmptyTrash(user)
	s.log(user, "Emptied trash", "", err)
	done(w, err)
}

func (s *server) usage(w http.ResponseWriter, _ *http.Request, user string) {
	u, err := s.drive.Usage(user)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, u)
}
