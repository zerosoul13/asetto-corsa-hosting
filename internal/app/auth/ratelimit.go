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

// ipLimiter is a fixed-window counter per key. It is deliberately simple: it
// bounds how fast one key can act, not a distributed flood, which loginStates
// already survives by evicting the oldest entries. The key is a client address
// for some limits and a username for others.
type ipLimiter struct {
	mu      sync.Mutex
	max     int
	limit   int
	window  time.Duration
	windows map[string]window
}

type window struct {
	start time.Time
	count int
}

func newIPLimiter(max int) *ipLimiter {
	return newWindowLimiter(loginsPerWindow, loginWindow, max)
}

// newWindowLimiter returns a limiter allowing limit actions per window.
func newWindowLimiter(limit int, span time.Duration, max int) *ipLimiter {
	return &ipLimiter{max: max, limit: limit, window: span, windows: map[string]window{}}
}

// allow counts one action by key at now and reports whether it is within the
// limit.
func (l *ipLimiter) allow(key string, now time.Time) bool {
	return l.record(key, now) <= l.limit
}

// blocked reports whether key has already used up its window without counting
// another action, so a caller can refuse before doing any work.
func (l *ipLimiter) blocked(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= l.window {
		return false
	}
	return w.count >= l.limit
}

// record counts one action by key at now and returns the count in the window.
func (l *ipLimiter) record(key string, now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= l.window {
		if len(l.windows) >= l.max {
			l.sweep(now)
		}
		w = window{start: now}
	}
	w.count++
	l.windows[key] = w
	return w.count
}

// sweep drops finished windows, and everything if that is not enough, so the
// table cannot grow without bound.
func (l *ipLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if now.Sub(w.start) >= l.window {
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
