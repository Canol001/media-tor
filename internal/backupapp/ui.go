package backupapp

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"time"

	"mediator/internal/backup"
)

// The settings page is a web page this program serves to this computer only.
// Other websites open in the browser, and other computers, must not reach it:
//   - it listens on 127.0.0.1;
//   - the request must name that address, so a website cannot point its own
//     name here;
//   - every action needs a secret key, which is in the address this program
//     opens and is sent in a header no other website can set.

//go:embed page
var pageFiles embed.FS

// UI is the running settings page.
type UI struct {
	// URL opens the page, with the key after the #, which browsers never send.
	URL    string
	Key    string
	server *http.Server
}

// Close stops serving the page.
func (u *UI) Close() error { return u.server.Close() }

// ServeUI starts the settings page of the program.
func (a *App) ServeUI() (*UI, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	host := listener.Addr().String()
	key := rand.Text()
	u := &UI{URL: "http://" + host + "/#" + key, Key: key}
	u.server = &http.Server{Handler: a.handler(host, key), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = u.server.Serve(listener) }()
	return u, nil
}

func (a *App) handler(host, key string) http.Handler {
	page, err := fs.Sub(pageFiles, "page")
	if err != nil {
		panic(err) // the folder is built in
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(page))

	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body) // the browser has gone if this fails
	}
	done := func(w http.ResponseWriter, err error) {
		if err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		answer(w, http.StatusOK, a.Status())
	}
	type input struct {
		Link, Address, Code, Name string
		Folders                   []string
		On                        bool
		Items                     []backup.Entry
	}
	api := func(pattern string, act func(http.ResponseWriter, *http.Request, input)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Key")), []byte(key)) != 1 {
				answer(w, http.StatusUnauthorized, map[string]string{"error": "open this page from the icon near the clock"})
				return
			}
			var in input
			if r.Method == http.MethodPost {
				if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
					answer(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
					return
				}
			}
			act(w, r, in)
		})
	}
	api("GET /api/status", func(w http.ResponseWriter, _ *http.Request, _ input) { done(w, nil) })
	api("POST /api/connect", func(w http.ResponseWriter, r *http.Request, in input) {
		done(w, a.Connect(r.Context(), in.Link, in.Address, in.Code, in.Name))
	})
	api("POST /api/disconnect", func(w http.ResponseWriter, _ *http.Request, _ input) { done(w, a.Disconnect()) })
	api("POST /api/folders", func(w http.ResponseWriter, _ *http.Request, in input) { done(w, a.SetFolders(in.Folders)) })
	api("POST /api/pick", func(w http.ResponseWriter, _ *http.Request, _ input) {
		folder, err := a.platform.PickFolder()
		if err != nil {
			done(w, err)
			return
		}
		answer(w, http.StatusOK, map[string]string{"folder": folder})
	})
	api("POST /api/run", func(w http.ResponseWriter, _ *http.Request, _ input) {
		a.Now()
		done(w, nil)
	})
	api("POST /api/pause", func(w http.ResponseWriter, _ *http.Request, in input) { done(w, a.SetPaused(in.On)) })
	api("POST /api/autostart", func(w http.ResponseWriter, _ *http.Request, in input) { done(w, a.platform.SetAutostart(in.On)) })
	// The server's files.
	listed := func(w http.ResponseWriter, l backup.Listing, err error) {
		if err != nil {
			done(w, err)
			return
		}
		answer(w, http.StatusOK, l)
	}
	api("GET /api/files", func(w http.ResponseWriter, r *http.Request, _ input) {
		l, err := a.Browse(r.Context(), r.URL.Query().Get("path"))
		listed(w, l, err)
	})
	api("GET /api/search", func(w http.ResponseWriter, r *http.Request, _ input) {
		l, err := a.Find(r.Context(), r.URL.Query().Get("q"))
		listed(w, l, err)
	})
	api("GET /api/thumb", func(w http.ResponseWriter, r *http.Request, _ input) {
		picture, err := a.Thumbnail(r.Context(), r.URL.Query().Get("path"))
		if err != nil {
			done(w, err)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(picture)
	})
	api("POST /api/get", func(w http.ResponseWriter, _ *http.Request, in input) { done(w, a.Get(in.Items)) })
	api("POST /api/get/cancel", func(w http.ResponseWriter, _ *http.Request, _ input) {
		a.CancelGet()
		done(w, nil)
	})
	api("POST /api/destination", func(w http.ResponseWriter, _ *http.Request, _ input) {
		folder, err := a.platform.PickFolder()
		if err == nil && folder != "" {
			err = a.SetDestination(folder)
		}
		done(w, err)
	})
	api("POST /api/destination/open", func(w http.ResponseWriter, _ *http.Request, _ input) { done(w, a.OpenDestination()) })
	api("POST /api/quit", func(w http.ResponseWriter, _ *http.Request, _ input) {
		answer(w, http.StatusOK, map[string]bool{"quitting": true})
		_ = http.NewResponseController(w).Flush()
		a.platform.Quit()
	})
	api("POST /api/uninstall", func(w http.ResponseWriter, _ *http.Request, _ input) {
		if err := a.platform.Uninstall(); err != nil {
			done(w, err)
			return
		}
		answer(w, http.StatusOK, map[string]bool{"quitting": true})
		_ = http.NewResponseController(w).Flush()
		a.platform.Quit()
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}
