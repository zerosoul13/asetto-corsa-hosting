package tailnet

import (
	"net/netip"
	"testing"
)

func TestContains(t *testing.T) {
	for addr, want := range map[string]bool{
		"100.64.0.0":                  true,
		"100.100.100.100":             true,
		"100.127.255.255":             true,
		"100.63.255.255":              false,
		"100.128.0.0":                 false,
		"10.0.0.5":                    false,
		"192.168.1.10":                false,
		"127.0.0.1":                   false,
		"8.8.8.8":                     false,
		"fd7a:115c:a1e0::1":           true,
		"fd7a:115c:a1e0:ab12:4843::1": true,
		"fd7a:115c:a1e1::1":           false,
		"fd7a:115c:a1df:ffff::1":      false,
		"::1":                         false,
		"2001:db8::1":                 false,
		"::ffff:100.64.0.1":           true, // IPv4-mapped
		"::ffff:100.63.255.255":       false,
		"::ffff:192.168.1.1":          false,
		"fd7a:115c:a1e0::1%eth0":      true, // zone is irrelevant
	} {
		ip, err := netip.ParseAddr(addr)
		if err != nil {
			t.Fatalf("parse %q: %v", addr, err)
		}
		if got := Contains(ip); got != want {
			t.Errorf("Contains(%s) = %v, want %v", addr, got, want)
		}
	}
	if Contains(netip.Addr{}) {
		t.Error("Contains(zero Addr) = true, want false")
	}
}

func TestIsHost(t *testing.T) {
	for host, want := range map[string]bool{
		"100.64.1.2":            true,
		"fd7a:115c:a1e0::5":     true,
		"box.tail1234.ts.net":   true,
		"BOX.Tail1234.TS.NET":   true,
		"box.tail1234.ts.net.":  true,
		"ts.net":                false,
		"evil-ts.net":           false,
		"box.ts.net.evil.com":   false,
		"box.example.com":       false,
		"10.0.0.5":              false,
		"100.63.255.255":        false,
		"localhost":             false,
		"":                      false,
		".ts.net":               false,
		"a..ts.net":             false,
		"fd7a:115c:a1e1::1":     false,
		"box.tail1234.ts.net.x": false,
	} {
		if got := IsHost(host); got != want {
			t.Errorf("IsHost(%q) = %v, want %v", host, got, want)
		}
	}
}
