package agent

import (
	"bytes"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"

	"golang.zx2c4.com/wireguard/tun"
)

// A small packet size that fits through almost any path, including mobile
// networks and other tunnels.
const mtu = 1280

func createTUN() (tun.Device, error) {
	return tun.CreateTUN(InterfaceName, mtu)
}

// setupInterface gives the interface its address and routes the network's
// range into it. Linux removes both when the interface closes.
func setupInterface(name string, address netip.Addr, subnet netip.Prefix) error {
	for _, args := range [][]string{
		{"address", "add", address.String() + "/32", "dev", name},
		{"link", "set", "dev", name, "mtu", fmt.Sprint(mtu), "up"},
		// "add" fails rather than take over a range something else uses.
		{"route", "add", subnet.String(), "dev", name},
	} {
		var output bytes.Buffer
		cmd := exec.Command("ip", args...)
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("ip %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(output.String()))
		}
	}
	return nil
}
