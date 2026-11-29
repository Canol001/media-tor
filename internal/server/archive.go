package server

import (
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"mediator/internal/drive"
)

// archiveList says what is inside a ZIP file.
func (s *server) archiveList(w http.ResponseWriter, r *http.Request, user string) {
	a, err := s.drive.ListArchive(user, r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, a)
}

// archiveFile sends one file from inside a ZIP file, to be shown (view=1) or
// saved.
func (s *server) archiveFile(w http.ResponseWriter, r *http.Request, user string) {
	query := r.URL.Query()
	inner, show := query.Get("entry"), query.Get("view") == "1"
	name := path.Base(inner)
	contentType, disposition := "application/octet-stream", "attachment"
	if show {
		var ok bool
		if contentType, ok = viewTypes[strings.ToLower(path.Ext(name))]; !ok {
			fail(w, drive.ErrNoPreview)
			return
		}
		disposition = "inline"
	}
	content, info, err := s.drive.OpenPacked(user, query.Get("path"), inner)
	if err != nil {
		fail(w, err)
		return
	}
	defer content.Close()
	h := w.Header()
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	if show {
		showAs(h, contentType)
	} else {
		h.Set("Content-Type", contentType)
	}
	h.Set("Content-Length", strconv.FormatInt(info.Size, 10))
	control := http.NewResponseController(w)
	if _, err := io.Copy(w, content); err != nil {
		// Ends the connection, so that a part is not taken for the whole.
		_ = control.SetWriteDeadline(time.Now())
		panic(http.ErrAbortHandler)
	}
}

// archiveExtract unpacks from a ZIP file into the folder that holds it.
func (s *server) archiveExtract(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ Path, Entry string }
	if !decode(w, r, &in) {
		return
	}
	// Giving up in the browser stops the work.
	result, err := s.drive.Extract(r.Context(), user, in.Path, in.Entry)
	if r.Context().Err() != nil {
		return
	}
	detail := in.Path
	if in.Entry != "" {
		detail += ": " + in.Entry
	}
	s.log(user, "Extracted", detail, err)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, result)
}
