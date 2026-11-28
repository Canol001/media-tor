// Package webutil holds what the two network web interfaces share.
package webutil

import (
	_ "embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
)

//go:embed style.css
var style []byte

const maxBody = 64 << 10

// Secure adds security headers and refuses requests sent by other websites.
func Secure(next http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		protected.ServeHTTP(w, r)
	})
}

// Static serves a web interface together with the shared style sheet.
func Static(mux *http.ServeMux, files fs.FS) {
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(style)
	})
	mux.Handle("/", http.FileServerFS(files))
}

// Reply sends a JSON response.
func Reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client has gone if this fails
}

// Error sends a JSON error message.
func Error(w http.ResponseWriter, status int, message string) {
	Reply(w, status, map[string]string{"error": message})
}

// Decode reads a small JSON request body, replying itself if it is invalid.
func Decode(w http.ResponseWriter, r *http.Request, into any) bool {
	body := http.MaxBytesReader(w, r.Body, maxBody)
	err := json.NewDecoder(body).Decode(into)
	if err == nil {
		// Reading to the end lets the server notice if the client hangs up
		// while a long request is waiting.
		_, err = io.Copy(io.Discard, body)
	}
	if err != nil {
		Error(w, http.StatusBadRequest, "invalid request")
	}
	return err == nil
}
