// Package proto defines what agents and the coordinator say to each other.
//
// Only public keys travel. Each device's private key never leaves it.
package proto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
)

// RegisterRequest enrols a new device using a single-use join key.
type RegisterRequest struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	OS        string `json:"os"`
	PublicKey string `json:"publicKey"`
}

// RegisterResponse carries the token the device uses from then on.
type RegisterResponse struct {
	Token string `json:"token"`
}

// SyncRequest reports where a device can be reached and asks for the network
// map. The coordinator holds the request until its map differs from Version.
type SyncRequest struct {
	Version    int64            `json:"version"`
	ListenPort int              `json:"listenPort"`
	Addresses  []netip.Addr     `json:"addresses"`
	Advertise  []netip.AddrPort `json:"advertise"`
	Relay      bool             `json:"relay"` // this device can use the relay
}

// SyncResponse is the network map as one device may see it.
type SyncResponse struct {
	Version  int64        `json:"version"`
	Approved bool         `json:"approved"`
	Name     string       `json:"name"`
	Address  netip.Addr   `json:"address"`
	Subnet   netip.Prefix `json:"subnet"`
	Peers    []Peer       `json:"peers"`
	Relay    bool         `json:"relay"`   // the coordinator offers a relay
	Manager  bool         `json:"manager"` // this device may manage the network
}

// Peer is another device on the network.
type Peer struct {
	Name      string           `json:"name"`
	PublicKey string           `json:"publicKey"`
	Address   netip.Addr       `json:"address"`
	Endpoints []netip.AddrPort `json:"endpoints"` // where it might be reached
	Relay     bool             `json:"relay"`     // it can use the relay
}

// ParseKey decodes a WireGuard key in its usual base64 form.
func ParseKey(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("invalid WireGuard key")
	}
	return raw, nil
}

// SplitInvite separates a join key from the certificate fingerprint that a
// coordinator with a self-signed certificate appends to it.
func SplitInvite(invite string) (key, fingerprint string, err error) {
	key, fingerprint, pinned := strings.Cut(strings.TrimSpace(invite), ".")
	if !strings.HasPrefix(key, "mtk_") {
		return "", "", errors.New("a join key starts with mtk_")
	}
	if pinned {
		raw, err := hex.DecodeString(fingerprint)
		if err != nil || len(raw) != sha256.Size {
			return "", "", errors.New("the join key is incomplete")
		}
		fingerprint = strings.ToLower(fingerprint)
	}
	return key, fingerprint, nil
}

// Hash is how secrets are stored: only their SHA-256. They are long random
// strings, so a slow password hash is not needed.
func Hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
