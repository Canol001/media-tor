//go:build !linux

package agent

import (
	"errors"
	"net/netip"

	"golang.zx2c4.com/wireguard/tun"
)

var errPlatform = errors.New("the agent runs only on Linux for now")

func createTUN() (tun.Device, error) { return nil, errPlatform }

func setupInterface(string, netip.Addr, netip.Prefix) error { return errPlatform }
