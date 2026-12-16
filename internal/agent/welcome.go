package agent

import (
	"net/url"
	"strings"
)

// MaxPublicURLBytes bounds the public URL a welcome frame may carry.
const MaxPublicURLBytes = 2048

// PortalURL checks a public URL appd sent on a welcome frame and returns it
// without a trailing slash. Only an absolute http or https URL with a host and
// no user info, query or fragment is accepted: hostd puts it in a link on its
// own page, so nothing else that arrived on the channel may end up there.
func PortalURL(raw string) (string, bool) {
	if raw == "" || len(raw) > MaxPublicURLBytes || strings.ContainsAny(raw, "?#") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Opaque != "" || u.User != nil {
		return "", false
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), true
}
