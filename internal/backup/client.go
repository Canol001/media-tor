// Package backup copies a computer's folders to a MEDIA-TOR server. It only
// adds: it never changes or deletes anything on the computer, and the server
// keeps the earlier version of a changed file in its trash.
//
// The server has its own certificate, so the usual checks cannot apply. Instead
// exactly one certificate is accepted: the one proven, during pairing, to belong
// to whoever showed the pairing code.
package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"mediator/internal/phones"
)

const (
	defaultPort  = "8444"
	probeTimeout = 5 * time.Second
	askTimeout   = time.Minute
	chunkTimeout = 10 * time.Minute
	maxChunk     = 8 << 20
)

// Refused is an answer from the server saying no.
type Refused struct {
	Status  int
	Message string
}

func (r *Refused) Error() string { return r.Message }

// ErrChanged means a file was altered while it was being sent.
var ErrChanged = errors.New("the file changed while being sent")

// fileError is a problem with one file on this computer, not with the server.
type fileError struct{ error }

func (e fileError) Unwrap() error { return e.error }

// Invite is what is needed to pair: a code and where to use it. A scanned or
// copied link also says which certificate to trust.
type Invite struct {
	Code        string
	Fingerprint string // empty when typed by hand
	Addresses   []string
}

var (
	codePattern        = regexp.MustCompile(`^[A-Za-z0-9 -]{12,20}$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hostPattern        = regexp.MustCompile(`^[A-Za-z0-9.\-\[\]:]{1,100}$`)
)

// BaseOf accepts "host", "host:port" or a full https address.
func BaseOf(address string) (string, error) {
	a := strings.TrimSpace(address)
	for _, prefix := range []string{"https://", "http://"} {
		if len(a) >= len(prefix) && strings.EqualFold(a[:len(prefix)], prefix) {
			a = a[len(prefix):]
		}
	}
	a, _, _ = strings.Cut(a, "/")
	if !hostPattern.MatchString(a) {
		return "", errors.New("the address should look like 192.168.1.20:8444")
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), defaultPort)
	}
	return "https://" + a, nil
}

// ParseLink reads the link shown on the server's Backups page.
func ParseLink(link string) (Invite, error) {
	bad := errors.New("that is not a complete pairing link: copy it again from the web page")
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return Invite{}, bad
	}
	given, err := url.ParseQuery(u.EscapedFragment())
	if err != nil {
		return Invite{}, bad
	}
	in := Invite{Code: given.Get("c"), Fingerprint: given.Get("f")}
	for _, a := range given["a"] {
		if base, err := BaseOf(a); err == nil && len(in.Addresses) < 6 {
			in.Addresses = append(in.Addresses, base)
		}
	}
	if !codePattern.MatchString(in.Code) || !fingerprintPattern.MatchString(in.Fingerprint) || len(in.Addresses) == 0 {
		return Invite{}, bad
	}
	return in, nil
}

// Pairing is what pairing gives the computer to keep.
type Pairing struct {
	Address     string   `json:"address"`   // the one that worked last
	Addresses   []string `json:"addresses"` // every one the server may be found at
	Fingerprint string   `json:"fingerprint"`
	Token       string   `json:"-"` // kept encrypted, apart
	Device      string   `json:"-"` // this computer's own mark, sent along
	Name        string   `json:"name"`
	User        string   `json:"user"`
}

// Client talks to one paired server.
type Client struct {
	base   string
	token  string
	device string
	http   *http.Client
}

// Identity is how this computer makes itself known, so that connecting again
// continues in the same folder.
type Identity struct {
	Device string // stays the same for this computer
	// What an earlier pairing gave, sent only to the server that gave it.
	PreviousToken, PreviousFingerprint string
}

// Identify makes the client send this computer's mark with its requests.
func (c *Client) Identify(device string) { c.device = device }

func fingerprintOf(state *tls.ConnectionState) string {
	if state == nil || len(state.PeerCertificates) == 0 {
		return ""
	}
	sum := sha256.Sum256(state.PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:])
}

// newClient accepts only the certificate with this fingerprint. With none, any
// certificate is accepted, which is only safe for learning it before pairing.
func newClient(base, fingerprint, token string) *Client {
	config := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // checked below instead
		VerifyConnection: func(state tls.ConnectionState) error {
			if fingerprint != "" && fingerprintOf(&state) != fingerprint {
				return errors.New("this is not the server this computer was paired with")
			}
			return nil
		},
	}
	return &Client{base: base, token: token, http: &http.Client{
		// No proxy: the server is on the home or private network.
		Transport: &http.Transport{
			TLSClientConfig:     config,
			DialContext:         (&net.Dialer{Timeout: probeTimeout}).DialContext,
			TLSHandshakeTimeout: probeTimeout,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Close ends the client's connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Address is where the server answered.
func (c *Client) Address() string { return c.base }

// Connect returns a client for the first address at which the server with this
// certificate answers. Nothing secret is sent while looking.
func Connect(ctx context.Context, addresses []string, fingerprint, token string) (*Client, error) {
	problem := errors.New("no server address is known")
	for _, address := range addresses {
		base, err := BaseOf(address)
		if err != nil {
			continue
		}
		c := newClient(base, fingerprint, "")
		_, err = c.do(ctx, probeTimeout, "GET", "/phone/hello", nil, nil)
		if err == nil {
			c.token = token
			return c, nil
		}
		c.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		problem = err
	}
	return nil, problem
}

// Pair connects this computer, under name, to the server of the invitation.
func Pair(ctx context.Context, invite Invite, name string, identity Identity) (Pairing, error) {
	var none Pairing
	fingerprint := invite.Fingerprint
	if fingerprint == "" {
		// Typed by hand: first learn which certificate the server presents.
		if len(invite.Addresses) != 1 {
			return none, errors.New("give one server address")
		}
		base, err := BaseOf(invite.Addresses[0])
		if err != nil {
			return none, err
		}
		unknown := newClient(base, "", "")
		defer unknown.Close()
		state, err := unknown.do(ctx, probeTimeout, "GET", "/phone/hello", nil, nil)
		if err != nil {
			return none, err
		}
		fingerprint = fingerprintOf(state)
	}
	c, err := Connect(ctx, invite.Addresses, fingerprint, "")
	if err != nil {
		return none, err
	}
	defer c.Close()
	// Prove knowledge of the code for this certificate only, and require the
	// server to prove the same.
	var answer struct {
		Token, Proof, Name, User string
		Addresses                []string
	}
	question := map[string]string{
		"kind": phones.Computer, "name": name, "proof": phones.Proof(invite.Code, "phone", fingerprint),
		"device": identity.Device,
	}
	if identity.PreviousFingerprint == fingerprint {
		question["previous"] = identity.PreviousToken
	}
	_, err = c.do(ctx, askTimeout, "POST", "/phone/pair", question, &answer)
	var refused *Refused
	if errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
		return none, &Refused{refused.Status, "the pairing code is wrong or has expired"}
	}
	if err != nil {
		return none, err
	}
	if !hmac.Equal([]byte(answer.Proof), []byte(phones.Proof(invite.Code, "server", fingerprint))) {
		return none, errors.New("this server does not know the pairing code: check the address")
	}
	p := Pairing{Address: c.base, Addresses: []string{c.base}, Fingerprint: fingerprint,
		Token: answer.Token, Device: identity.Device, Name: answer.Name, User: answer.User}
	for _, a := range answer.Addresses {
		if base, err := BaseOf(a); err == nil && !slices.Contains(p.Addresses, base) {
			p.Addresses = append(p.Addresses, base)
		}
	}
	return p, nil
}

// do sends in, if not nil, as JSON (or as it is, if bytes) and reads the answer
// into out.
func (c *Client) do(ctx context.Context, timeout time.Duration, method, path string, in, out any) (*tls.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	kind := ""
	switch v := in.(type) {
	case nil:
	case []byte:
		body, kind = bytes.NewReader(v), "application/octet-stream"
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		body, kind = bytes.NewReader(raw), "application/json"
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if kind != "" {
		request.Header.Set("Content-Type", kind)
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
		if c.device != "" {
			request.Header.Set("X-Device", c.device)
		}
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, refusal(response)
	}
	if out != nil {
		if err := readJSON(response.Body, 1<<20, out); err != nil {
			return nil, err
		}
	}
	return response.TLS, nil
}

// refusal explains an answer that says no.
func refusal(response *http.Response) *Refused {
	var said struct{ Error string }
	if readJSON(response.Body, 64<<10, &said) != nil || said.Error == "" {
		said.Error = "the server answered " + response.Status
	}
	return &Refused{response.StatusCode, said.Error}
}

func readJSON(body io.Reader, limit int64, into any) error {
	raw, err := io.ReadAll(io.LimitReader(body, limit))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("the server's answer cannot be read: %w", err)
	}
	return nil
}

// Item is a file to back up.
type Item struct {
	Path     string `json:"path"` // on the server, inside this computer's folder
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // milliseconds since 1970

	Local string `json:"-"` // on this computer
}

// Missing returns the positions of the items the server does not have.
func (c *Client) Missing(ctx context.Context, items []Item) ([]int, error) {
	var answer struct{ Missing []int }
	if _, err := c.do(ctx, askTimeout, "POST", "/phone/have", map[string]any{"files": items}, &answer); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(answer.Missing, func(i int) bool { return i < 0 || i >= len(items) }), nil
}

type uploadState struct {
	ID        string `json:"id"`
	Offset    int64  `json:"offset"`
	Done      bool   `json:"done"`
	ChunkSize int    `json:"chunkSize"`
}

// Upload sends one file, continuing an earlier attempt where it stopped.
// progress is told how many bytes the server has.
func (c *Client) Upload(ctx context.Context, item Item, file io.ReaderAt, progress func(int64)) error {
	var state uploadState
	start := func() error {
		_, err := c.do(ctx, askTimeout, "POST", "/phone/uploads", item, &state)
		return err
	}
	if err := start(); err != nil {
		return err
	}
	size := min(max(state.ChunkSize, 64<<10), maxChunk)
	buffer := make([]byte, 0)
	for conflicts := 0; !state.Done; {
		length := min(int64(size), item.Size-state.Offset)
		if length <= 0 || state.Offset < 0 {
			return errors.New("the server is at an impossible position in the file")
		}
		if int64(cap(buffer)) < length {
			buffer = make([]byte, length)
		}
		buffer = buffer[:length]
		if n, err := file.ReadAt(buffer, state.Offset); n < len(buffer) {
			if err == nil || errors.Is(err, io.EOF) || errors.Is(err, fs.ErrClosed) {
				err = ErrChanged
			}
			return fileError{err}
		}
		path := "/phone/uploads/" + url.PathEscape(state.ID) + "?offset=" + strconv.FormatInt(state.Offset, 10)
		var next uploadState
		_, err := c.do(ctx, chunkTimeout, "POST", path, buffer, &next)
		var refused *Refused
		switch {
		case errors.As(err, &refused) && refused.Status == http.StatusConflict && conflicts < 3:
			// The server is at another position, for example because an earlier
			// request arrived late. Ask where to continue.
			conflicts++
			if err := start(); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		}
		state.Offset, state.Done = next.Offset, next.Done
		if progress != nil {
			progress(state.Offset)
		}
	}
	return nil
}
