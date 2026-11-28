package agent

import (
	"net"
	"net/netip"
	"strings"
)

// InterfaceName is the network interface the agent creates.
const InterfaceName = "mtnet0"

// LocalAddresses lists the addresses of this machine's real network interfaces.
func LocalAddresses() []netip.Prefix { return localPrefixes() }

func localPrefixes() []netip.Prefix {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || virtual(i.Name) {
			continue
		}
		addresses, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, item := range addresses {
			n, ok := item.(*net.IPNet)
			if !ok {
				continue
			}
			a, ok := netip.AddrFromSlice(n.IP)
			if a = a.Unmap(); !ok || !a.IsGlobalUnicast() {
				continue
			}
			bits, _ := n.Mask.Size()
			if p := netip.PrefixFrom(a, bits); p.IsValid() {
				out = append(out, p)
			}
		}
	}
	return out
}

// virtual reports interfaces whose addresses should not be offered to other
// devices: container bridges, which they cannot reach, and other tunnels,
// which would wrap our encrypted traffic in a second tunnel. PPP stays: it is
// often the internet connection itself.
func virtual(name string) bool {
	if name == InterfaceName {
		return true
	}
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "wg", "tun", "tap", "tailscale", "zt"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
