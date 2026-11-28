package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// refusal is an error answer from the coordinator.
type refusal struct {
	status  int
	message string
}

func (r *refusal) Error() string { return r.message }

// client talks to one coordinator.
type client struct {
	server string
	token  string
	http   *http.Client
}

// tlsConfig trusts either the certificate with the given fingerprint, or, if
// that is empty, whatever the system trusts.
func tlsConfig(fingerprint string) *tls.Config {
	if fingerprint == "" {
		return &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The usual chain and name checks are replaced, not removed: exactly
		// one certificate is accepted.
		InsecureSkipVerify: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			sum := sha256.Sum256(s.PeerCertificates[0].Raw)
			if hex.EncodeToString(sum[:]) != fingerprint {
				return errors.New("the coordinator's certificate does not match the join key")
			}
			return nil
		},
	}
}

func newClient(server, fingerprint, token string) *client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if fingerprint != "" {
		transport.TLSClientConfig = tlsConfig(fingerprint)
	}
	return &client{server, token, &http.Client{
		Transport: transport,
		// Longer than the coordinator holds a sync request.
		Timeout: 75 * time.Second,
		// Never follow a redirect: it could carry the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the coordinator: %w", err)
	}
	defer res.Body.Close()
	limited := io.LimitReader(res.Body, 4<<20)
	if res.StatusCode/100 != 2 {
		var e struct{ Error string }
		if json.NewDecoder(limited).Decode(&e) != nil || e.Error == "" {
			e.Error = "coordinator answered " + res.Status
		}
		return &refusal{res.StatusCode, e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(limited).Decode(out)
}
