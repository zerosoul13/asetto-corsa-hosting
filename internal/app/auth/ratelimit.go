package auth

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

const (
	loginsPerWindow = 20
	loginWindow     = time.Minute
	maxTrackedAddrs = 10000
)

// ipLimiter is a fixed-window counter per client address. It is deliberately
// simple: it bounds how fast one address can open logins, not a distributed
// flood, which loginStates already survives by evicting the oldest entries.
type ipLimiter struct {
	mu      sync.Mutex
	max     int
	windows map[string]window
}

type window struct {
	start time.Time
	count int
}

func newIPLimiter(max int) *ipLimiter { return &ipLimiter{max: max, windows: map[string]window{}} }

// allow counts one request from key at now and reports whether it is within
// the limit.
func (l *ipLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= loginWindow {
		if len(l.windows) >= l.max {
			l.sweep(now)
		}
		w = window{start: now}
	}
	w.count++
	l.windows[key] = w
	return w.count <= loginsPerWindow
}

// sweep drops finished windows, and everything if that is not enough, so the
// table cannot grow without bound.
func (l *ipLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if now.Sub(w.start) >= loginWindow {
			delete(l.windows, k)
		}
	}
	if len(l.windows) >= l.max {
		clear(l.windows)
	}
}

// clientKey identifies the client by the address of the TCP connection. It
// never reads X-Forwarded-For, which any client can set; behind a proxy every
// client then shares the proxy's address and limit, which is the safe side.
// IPv6 clients are grouped by /64, the smallest block one subscriber holds.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if addr.Is6() && !addr.Is4In6() {
		if p, perr := addr.Prefix(64); perr == nil {
			return p.String()
		}
	}
	return addr.Unmap().String()
}
