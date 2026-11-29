package server

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediator/internal/drive"
	"mediator/internal/phones"
	"mediator/internal/qr"
)

// BackupFolder holds what phones send, and ComputerFolder what computers send,
// one folder for each device.
const (
	BackupFolder   = "Phone backup"
	ComputerFolder = "Computer backup"
)

// WindowsApp is the name of the Windows backup program among the web files. A
// server built without it does not offer it.
const WindowsApp = "mediator-backup.exe"

// folderOf is where one device's files go.
func folderOf(p phones.Phone) string {
	if p.Kind == phones.Computer {
		return ComputerFolder + "/" + p.Name
	}
	return BackupFolder + "/" + p.Name
}

const maxHave = 500

type phoneSupport struct {
	store       *phones.Store
	fingerprint string // of this server's certificate
	port        int    // where it answers HTTPS
	name        string // the server's name on the home network, if it has one
	addresses   func() []netip.Prefix

	mu     sync.Mutex
	logged map[string]time.Time // when a device's busy work was last recorded
}

// WithPhones lets phones back up to this server over HTTPS. name is a name the
// server answers to on the home network, or empty; addresses lists its numbers.
func WithPhones(store *phones.Store, fingerprint string, port int, name string, addresses func() []netip.Prefix) Option {
	return func(s *server) {
		s.phones = &phoneSupport{store: store, fingerprint: fingerprint, port: port, name: name,
			addresses: addresses, logged: map[string]time.Time{}}
	}
}

// reachable lists where a phone may find this server, best first. asked is the
// address the web page was opened with.
func (p *phoneSupport) reachable(asked string) []string {
	var hosts []string
	add := func(h string) {
		a, err := netip.ParseAddr(h)
		// "This computer" means something else on the phone.
		if h != "" && h != "localhost" && (err != nil || !a.IsLoopback()) && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	var local []netip.Prefix // real network connections, not tunnels
	if p.addresses != nil {
		local = p.addresses()
	}
	// Numbers work everywhere. The one used to open the page comes first if it
	// is on such a connection: a phone cannot reach a private-network address.
	for _, a := range local {
		if a.Addr().String() == asked {
			add(asked)
		}
	}
	for _, a := range local {
		if a.Addr().Is4() && a.Addr().IsPrivate() {
			add(a.Addr().String())
		}
	}
	add(asked)
	// The name keeps working when the number changes.
	add(p.name)
	out := make([]string, 0, len(hosts))
	for _, h := range hosts[:min(len(hosts), 3)] {
		out = append(out, net.JoinHostPort(h, strconv.Itoa(p.port)))
	}
	if p.name != "" && !slices.Contains(hosts[:min(len(hosts), 3)], p.name) {
		out = append(out, net.JoinHostPort(p.name, strconv.Itoa(p.port)))
	}
	return out
}

func (s *server) phoneRoutes(mux *http.ServeMux) {
	if s.phones == nil {
		return
	}
	mux.Handle("GET /api/phones", s.signedIn(s.phoneList))
	mux.Handle("POST /api/phones/code", s.signedIn(s.phoneCode))
	mux.Handle("DELETE /api/phones/{id}", s.signedIn(s.phoneRemove))
	mux.Handle("POST /api/phones/{id}/access", s.signedIn(s.phoneAccess))

	encrypted := func(h http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil {
				reply(w, http.StatusForbidden, map[string]string{"error": "phones must connect with HTTPS"})
				return
			}
			h(w, r)
		})
	}
	// Only used to learn the certificate before pairing.
	mux.Handle("GET /phone/hello", encrypted(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]string{"app": "MEDIA-TOR"})
	}))
	mux.Handle("POST /phone/pair", encrypted(s.phonePair))
	mux.Handle("POST /phone/have", encrypted(s.asPhone(s.phoneHave)))
	mux.Handle("POST /phone/uploads", encrypted(s.asPhone(s.phoneStart)))
	mux.Handle("POST /phone/uploads/{id}", encrypted(s.asPhone(s.phoneChunk)))
	// Fetching.
	mux.Handle("GET /phone/list", encrypted(s.asPhone(s.phoneBrowse)))
	mux.Handle("GET /phone/tree", encrypted(s.asPhone(s.phoneTree)))
	mux.Handle("GET /phone/search", encrypted(s.asPhone(s.phoneSearch)))
	mux.Handle("GET /phone/file", encrypted(s.asPhone(s.phoneFile)))
	mux.Handle("GET /phone/thumb", encrypted(s.asPhone(s.phoneThumb)))
}

// --- In the web app ---

func (s *server) phoneList(w http.ResponseWriter, _ *http.Request, user string) {
	reply(w, http.StatusOK, map[string]any{
		"phones": s.phones.store.List(user), "port": s.phones.port, "folder": BackupFolder,
		"computerFolder": ComputerFolder, "windowsApp": s.windowsApp,
	})
}

func (s *server) phoneCode(w http.ResponseWriter, r *http.Request, user string) {
	asked, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		asked = strings.Trim(r.Host, "[]")
	}
	addresses := s.phones.reachable(asked)
	code, expires := s.phones.store.NewCode(user)
	answer := map[string]any{"code": code, "expires": expires, "port": s.phones.port, "addresses": addresses}
	// The square code carries everything, including which certificate to trust.
	if len(addresses) > 0 {
		query := url.Values{"c": {code}, "f": {s.phones.fingerprint}, "a": addresses}
		link := "https://" + addresses[0] + "/pair.html#" + query.Encode()
		modules, err := qr.Encode(link)
		for err != nil && len(query["a"]) > 1 { // fewer addresses make it fit
			query["a"] = query["a"][:len(query["a"])-1]
			link = "https://" + addresses[0] + "/pair.html#" + query.Encode()
			modules, err = qr.Encode(link)
		}
		if err == nil {
			rows := make([]string, len(modules))
			for i, row := range modules {
				b := make([]byte, len(row))
				for j, dark := range row {
					b[j] = '0'
					if dark {
						b[j] = '1'
					}
				}
				rows[i] = string(b)
			}
			answer["qr"], answer["link"] = rows, link
		}
	}
	s.log(user, "Showed a pairing code", "", nil)
	reply(w, http.StatusOK, answer)
}

func (s *server) phoneRemove(w http.ResponseWriter, r *http.Request, user string) {
	name, err := s.phones.store.Remove(user, r.PathValue("id"))
	if errors.Is(err, phones.ErrNone) {
		reply(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.log(user, "Removed phone", name, err)
	done(w, err)
}

// --- From the phone ---

func (s *server) phonePair(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Proof, Kind, Device, Previous string }
	if !decode(w, r, &in) {
		return
	}
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	claim := phones.Claim{Kind: in.Kind, Name: in.Name, Device: in.Device, Previous: in.Previous}
	phone, token, proof, err := s.phones.store.Pair(client, claim, in.Proof, s.phones.fingerprint)
	switch {
	case errors.Is(err, phones.ErrCode):
		reply(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
	case errors.Is(err, phones.ErrTooMany):
		reply(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
	case err != nil:
		fail(w, err)
	default:
		what := "Paired "
		if phone.Returning {
			what = "Reconnected "
		}
		if phone.Kind == phones.Computer {
			what += "computer"
		} else {
			what += "phone"
		}
		s.log(phone.User, what, phone.Name+" from "+client, nil)
		asked, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			asked = strings.Trim(r.Host, "[]")
		}
		reply(w, http.StatusOK, map[string]any{"token": token, "proof": proof, "name": phone.Name, "user": phone.User,
			"addresses": s.phones.reachable(asked)})
	}
}

type phoneHandler func(w http.ResponseWriter, r *http.Request, p phones.Phone)

func (s *server) asPhone(h phoneHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if p, ok := s.phones.store.Authenticate(token, r.Header.Get("X-Device")); ok {
				// Removing the account ends its phones' access too.
				if names, err := s.auth.List(); err == nil {
					for _, name := range names {
						if name == p.User {
							h(w, r, p)
							return
						}
					}
				}
			}
		}
		reply(w, http.StatusUnauthorized, map[string]string{"error": "this phone is no longer paired"})
	}
}

// backupPath places a phone's file inside its own folder, and nowhere else.
func backupPath(p phones.Phone, relative string) (string, error) {
	clean, err := drive.Clean(relative)
	if err != nil || clean == "" {
		return "", drive.ErrBadName
	}
	return folderOf(p) + "/" + clean, nil
}

// logBackup records a file that arrived. A computer sends thousands, which would
// push everything else out of the record, so only one in a while is noted.
func (s *server) logBackup(p phones.Phone, path string) {
	if p.Kind != phones.Computer {
		s.log(p.User, "Phone backup", path, nil)
		return
	}
	s.logNow(p, "Computer backup", path)
}

// logDevice records what a device did, but only now and then.
func (s *server) logDevice(p phones.Phone, what, path string) {
	if p.Kind == phones.Computer {
		what += " computer"
	} else {
		what += " phone"
	}
	s.logNow(p, what, path)
}

func (s *server) logNow(p phones.Phone, what, path string) {
	key := p.ID + "\x00" + what
	s.phones.mu.Lock()
	recent := time.Since(s.phones.logged[key]) < 10*time.Minute
	if !recent {
		s.phones.logged[key] = time.Now()
	}
	s.phones.mu.Unlock()
	if !recent {
		s.log(p.User, what, path, nil)
	}
}

// phoneHave answers which of the files listed are not yet backed up.
func (s *server) phoneHave(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	var in struct {
		Files []struct {
			Path     string
			Size     int64
			Modified int64
		}
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Files) > maxHave {
		fail(w, drive.ErrTooMany)
		return
	}
	missing := []int{}
	for i, f := range in.Files {
		path, err := backupPath(p, f.Path)
		if err != nil {
			fail(w, err)
			return
		}
		var have bool
		if p.Kind == phones.Computer {
			have, err = s.drive.HasVersion(p.User, path, f.Size, f.Modified)
		} else {
			have, err = s.drive.HasCopy(p.User, path, f.Size)
		}
		if err != nil {
			fail(w, err)
			return
		}
		if !have {
			missing = append(missing, i)
		}
	}
	reply(w, http.StatusOK, map[string]any{"missing": missing})
}

func (s *server) phoneStart(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	var in struct {
		Path     string
		Size     int64
		Modified int64
	}
	if !decode(w, r, &in) {
		return
	}
	path, err := backupPath(p, in.Path)
	if err != nil {
		fail(w, err)
		return
	}
	options := []drive.UploadOption{drive.KeepDate}
	if p.Kind == phones.Computer {
		options = append(options, drive.ReplaceOld)
	}
	u, err := s.drive.StartUpload(p.User, path, in.Size, in.Modified, options...)
	if err != nil {
		fail(w, err)
		return
	}
	if u.Done {
		s.logBackup(p, u.Path)
	}
	reply(w, http.StatusOK, struct {
		drive.Upload
		ChunkSize int `json:"chunkSize"`
	}{u, chunkSize})
}

func (s *server) phoneChunk(w http.ResponseWriter, r *http.Request, p phones.Phone) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil {
		fail(w, drive.ErrBadInput)
		return
	}
	// A phone may only continue uploads into its own folder.
	status, err := s.drive.UploadStatus(p.User, r.PathValue("id"))
	if err == nil && !strings.HasPrefix(status.Path, folderOf(p)+"/") {
		err = drive.ErrBadInput
	}
	if err != nil {
		fail(w, err)
		return
	}
	control := http.NewResponseController(w)
	body := &idleReader{control, http.MaxBytesReader(w, r.Body, maxChunk)}
	u, err := s.drive.WriteChunk(p.User, r.PathValue("id"), offset, body)
	_ = control.SetReadDeadline(time.Time{})
	if err != nil {
		fail(w, err)
		return
	}
	if u.Done {
		s.logBackup(p, u.Path)
	}
	reply(w, http.StatusOK, u)
}
