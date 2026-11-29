// Package server exposes the drive over HTTP.
package server

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"mediator/internal/activity"
	"mediator/internal/auth"
	"mediator/internal/drive"
)

const (
	cookieName = "mediator_session"
	chunkSize  = 8 << 20  // what clients are told to send
	maxChunk   = 16 << 20 // the most accepted in one request
	maxJSON    = 64 << 10
	idleLimit  = 30 * time.Second
)

type server struct {
	auth    *auth.Store
	drive   *drive.Drive
	network *network // nil if this device has no network agent
	owner   string   // may see the machine and manage the network
	system  *system  // this machine's health; nil if not watched
	record  *activity.Log
	phones  *phoneSupport // nil if phones cannot back up here
	first   *firstRun     // nil if accounts are made only on the command line

	windowsApp bool // the web files include the Windows backup program
}

type userHandler func(w http.ResponseWriter, r *http.Request, user string)

// New returns the handler for the API and the web interface.
func New(a *auth.Store, d *drive.Drive, web fs.FS, options ...Option) http.Handler {
	s := &server{auth: a, drive: d}
	for _, option := range options {
		option(s)
	}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/setup", s.setupStatus)
	mux.HandleFunc("POST /api/setup", s.setupCreate)
	for pattern, h := range map[string]userHandler{
		"GET /api/me":            s.me,
		"GET /api/files":         s.list,
		"DELETE /api/files":      s.trash,
		"GET /api/search":        s.search,
		"GET /api/recent":        s.recent,
		"GET /api/starred":       s.starred,
		"POST /api/star":         s.star,
		"POST /api/copy":         s.copy,
		"GET /api/trash":         s.trashList,
		"DELETE /api/trash":      s.emptyTrash,
		"POST /api/trash/{id}":   s.restore,
		"DELETE /api/trash/{id}": s.purge,
		"GET /api/usage":         s.usage,
		"GET /api/view":          s.view,
		"GET /api/thumb":         s.thumb,
		"POST /api/zip":          s.zip,

		"GET /api/archive":          s.archiveList,
		"GET /api/archive/file":     s.archiveFile,
		"POST /api/archive/extract": s.archiveExtract,

		"GET /api/system":                        s.systemHealth,
		"GET /api/activity":                      s.activityList,
		"GET /api/network":                       s.networkStatus,
		"GET /api/network/devices/{id}/stats":    s.networkStats,
		"POST /api/network/{action}":             s.networkAction,
		"GET /api/network/devices":               s.networkDevices,
		"POST /api/network/devices/{id}/approve": s.networkApprove,
		"DELETE /api/network/devices/{id}":       s.networkRemove,
		"POST /api/network/keys":                 s.networkKey,
		"POST /api/folders":                      s.mkdir,
		"POST /api/move":                         s.move,
		"GET /api/download":                      s.download,
		"POST /api/uploads":                      s.startUpload,
		"GET /api/uploads/{id}":                  s.uploadStatus,
		"PATCH /api/uploads/{id}":                s.writeChunk,
		"DELETE /api/uploads/{id}":               s.cancelUpload,
	} {
		mux.Handle(pattern, s.signedIn(h))
	}
	mux.Handle("GET /", http.FileServerFS(web))
	if info, err := fs.Stat(web, WindowsApp); err == nil && !info.IsDir() {
		s.windowsApp = true
	}
	s.phoneRoutes(mux)

	// Refuses state-changing requests sent by other websites.
	return headers(http.NewCrossOriginProtection().Handler(mux))
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// Not "no-referrer": that makes browsers send no origin with form
		// posts, which the cross-site check would then refuse.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *server) signedIn(h userHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie(r)); err == nil {
			if user, ok := s.auth.User(c.Value); ok {
				h(w, r, user)
				return
			}
		}
		reply(w, http.StatusUnauthorized, map[string]string{"error": "please sign in"})
	})
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var in struct{ Username, Password string }
	if !decode(w, r, &in) {
		return
	}
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	token, err := s.auth.Login(client, in.Username, in.Password)
	if err != nil {
		s.log(in.Username, "Sign-in", "from "+client, err)
		if errors.Is(err, auth.ErrBadLogin) {
			log.Printf("failed login from %s", client)
		}
		fail(w, err)
		return
	}
	s.log(in.Username, "Sign-in", "from "+client, nil)
	setCookie(w, r, token, int(auth.SessionLength.Seconds()))
	reply(w, http.StatusOK, map[string]string{"username": in.Username})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie(r)); err == nil {
		s.auth.Logout(c.Value)
	}
	setCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func sessionCookie(r *http.Request) string {
	if r.TLS != nil {
		return cookieName + "_https"
	}
	return cookieName
}

func setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie(r),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
	})
}

func (s *server) me(w http.ResponseWriter, _ *http.Request, user string) {
	reply(w, http.StatusOK, map[string]string{"username": user})
}

func (s *server) list(w http.ResponseWriter, r *http.Request, user string) {
	entries, err := s.drive.List(user, r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *server) mkdir(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ Path string }
	if decode(w, r, &in) {
		err := s.drive.Mkdir(user, in.Path)
		s.log(user, "Created folder", in.Path, err)
		done(w, err)
	}
}

func (s *server) move(w http.ResponseWriter, r *http.Request, user string) {
	var in struct{ From, To string }
	if decode(w, r, &in) {
		err := s.drive.Move(user, in.From, in.To)
		s.log(user, "Moved", in.From+" → "+in.To, err)
		done(w, err)
	}
}

func (s *server) download(w http.ResponseWriter, r *http.Request, user string) {
	f, info, err := s.drive.Open(user, r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	defer f.Close()
	// Always download, never display: an uploaded HTML file must not run here.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition",
		mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	w.Header().Set("Cache-Control", "private, no-cache")
	// Handles Range requests, so interrupted downloads can resume.
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func (s *server) startUpload(w http.ResponseWriter, r *http.Request, user string) {
	var in struct {
		Path     string
		Size     int64
		Modified int64
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := s.drive.StartUpload(user, in.Path, in.Size, in.Modified)
	if err != nil {
		fail(w, err)
		return
	}
	if u.Done { // an empty file
		s.log(user, "Uploaded", u.Path, nil)
	}
	reply(w, http.StatusOK, struct {
		drive.Upload
		ChunkSize int `json:"chunkSize"`
	}{u, chunkSize})
}

func (s *server) uploadStatus(w http.ResponseWriter, r *http.Request, user string) {
	u, err := s.drive.UploadStatus(user, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, u)
}

func (s *server) writeChunk(w http.ResponseWriter, r *http.Request, user string) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil {
		fail(w, drive.ErrBadInput)
		return
	}
	control := http.NewResponseController(w)
	body := &idleReader{control, http.MaxBytesReader(w, r.Body, maxChunk)}
	u, err := s.drive.WriteChunk(user, r.PathValue("id"), offset, body)
	_ = control.SetReadDeadline(time.Time{})
	if err != nil {
		fail(w, err)
		return
	}
	if u.Done {
		s.log(user, "Uploaded", u.Path, nil)
	}
	reply(w, http.StatusOK, u)
}

// idleReader gives up on a client that stops sending, so a lost connection
// does not leave its upload locked. Slow but steady transfers are unaffected.
type idleReader struct {
	control *http.ResponseController
	from    io.Reader
}

func (r *idleReader) Read(p []byte) (int, error) {
	// Not every ResponseWriter supports deadlines; reading still works.
	_ = r.control.SetReadDeadline(time.Now().Add(idleLimit))
	return r.from.Read(p)
}

func (s *server) cancelUpload(w http.ResponseWriter, r *http.Request, user string) {
	done(w, s.drive.CancelUpload(user, r.PathValue("id")))
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(into)
	if err != nil {
		reply(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
	}
	return err == nil
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client has gone if this fails
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fail sends an error. Only expected errors reach the client in detail;
// anything else is logged, because it may contain server paths.
func fail(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	status, message := http.StatusInternalServerError, "something went wrong on the server"
	known := func(code int) { status, message = code, err.Error() }

	switch {
	case errors.Is(err, auth.ErrBadLogin):
		known(http.StatusUnauthorized)
	case errors.Is(err, auth.ErrTooMany):
		known(http.StatusTooManyRequests)
	case errors.Is(err, drive.ErrBadName), errors.Is(err, drive.ErrBadInput),
		errors.Is(err, drive.ErrIsDir), errors.Is(err, drive.ErrIntoOwn),
		errors.Is(err, drive.ErrTooMany):
		known(http.StatusBadRequest)
	case errors.Is(err, drive.ErrExists), errors.Is(err, drive.ErrOffset), errors.Is(err, drive.ErrBusy):
		known(http.StatusConflict)
	case errors.Is(err, drive.ErrNoPreview):
		known(http.StatusUnsupportedMediaType)
	case errors.Is(err, drive.ErrNotArchive), errors.Is(err, drive.ErrLocked), errors.Is(err, drive.ErrDamaged):
		known(http.StatusUnprocessableEntity)
	case errors.Is(err, drive.ErrNoRoom):
		known(http.StatusInsufficientStorage)
	case errors.Is(err, drive.ErrTooLong):
		known(http.StatusRequestEntityTooLarge)
	case errors.As(err, &tooBig):
		status, message = http.StatusRequestEntityTooLarge, "upload chunk is too large"
	case errors.Is(err, fs.ErrNotExist):
		status, message = http.StatusNotFound, "not found"
	case errors.Is(err, syscall.ENOSPC):
		status, message = http.StatusInsufficientStorage, "the server disk is full"
		log.Print(err)
	case errors.Is(err, io.ErrUnexpectedEOF):
		status, message = http.StatusBadRequest, "connection interrupted"
	default:
		log.Print(err)
	}
	reply(w, status, map[string]string{"error": message})
}
