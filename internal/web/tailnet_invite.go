package web

import (
	"net"
	"net/netip"
	"net/url"
)

var tailnetPrefix = netip.MustParsePrefix("100.64.0.0/10")

func tailnetInvite(invite string, address string) (string, bool) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return "", false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() || !tailnetPrefix.Contains(ip) {
		return "", false
	}

	u, err := url.Parse(invite)
	if err != nil || u.Scheme != "https" || u.Port() != "" || u.Hostname() != "acstuff.ru" {
		return "", false
	}
	query := u.Query()
	if _, ok := query["ip"]; !ok {
		return "", false
	}
	query.Set("ip", ip.String())
	u.RawQuery = query.Encode()
	return u.String(), true
}
