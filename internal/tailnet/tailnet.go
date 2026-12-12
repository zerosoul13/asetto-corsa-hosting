// Package tailnet recognises Tailscale addresses. appd and hostd treat a
// connection between two tailnet addresses as encrypted by WireGuard, so the
// agent credential may travel over plain HTTP. The tailnet is used only as an
// encrypted pipe here, never to decide who a caller is.
package tailnet

import (
	"net/netip"
	"strings"
)

var (
	cgnat  = netip.MustParsePrefix("100.64.0.0/10")
	ula    = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	suffix = ".ts.net"
)

// Contains reports whether ip is a Tailscale address: 100.64.0.0/10 or
// fd7a:115c:a1e0::/48. An IPv4-mapped IPv6 address is judged as its IPv4 form.
func Contains(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	return ip.IsValid() && (cgnat.Contains(ip) || ula.Contains(ip))
}

// IsHost reports whether host, as found in a URL, is a tailnet IP or a
// MagicDNS name (a non-empty label chain ending in .ts.net).
func IsHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return Contains(ip)
	}
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	label, ok := strings.CutSuffix(name, suffix)
	if !ok || label == "" {
		return false
	}
	for part := range strings.SplitSeq(label, ".") {
		if part == "" {
			return false
		}
	}
	return true
}
