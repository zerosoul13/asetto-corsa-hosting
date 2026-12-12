// Package secureurl holds the rule for URLs that carry identity: https, with
// plain http allowed only for a loopback host.
package secureurl

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Check returns an error unless raw is a plain https URL with a host: no
// userinfo, query or fragment. Plain http is accepted for a loopback host, for
// tests and local development. With originOnly, a path is refused as well.
func Check(what, raw string, originOnly bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s %q: %w", what, raw, err)
	}
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s %q must be a plain URL with a host", what, raw)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return fmt.Errorf("%s %q must use https (plain http is allowed only for a loopback host)", what, raw)
	}
	if originOnly && strings.Trim(u.Path, "/") != "" {
		return fmt.Errorf("%s %q must not have a path", what, raw)
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
