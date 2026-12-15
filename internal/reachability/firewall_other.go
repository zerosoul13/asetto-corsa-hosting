//go:build !windows

package reachability

// NewFirewallChecker returns nil: only Windows Firewall is checked. On Linux
// the reachability probes already tell a refused port from a dropped one.
func NewFirewallChecker(string) *FirewallChecker { return nil }

// newFirewallProber returns nil: only Windows Firewall rules are read this way.
func newFirewallProber(string) FirewallProber { return nil }
