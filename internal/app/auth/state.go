package auth

import (
	"crypto/rand"
	"sync"
	"time"
)

const (
	loginTTL         = 10 * time.Minute
	maxPendingLogins = 10000
)

// pending is what a login must remember between the redirect to the provider
// and the callback. It never leaves the server; the browser holds only the
// random handle.
type pending struct {
	state, nonce, verifier string
	expires                time.Time
}

// loginStates is a bounded, in-memory, single-use store. Losing it on restart
// only costs users in the middle of signing in a retry.
type loginStates struct {
	mu      sync.Mutex
	entries map[string]pending
}

func newLoginStates() *loginStates { return &loginStates{entries: map[string]pending{}} }

// add stores p under a fresh handle. It reports false when the store is full
// of unexpired logins.
func (l *loginStates) add(p pending, now time.Time) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for h, e := range l.entries {
		if !now.Before(e.expires) {
			delete(l.entries, h)
		}
	}
	if len(l.entries) >= maxPendingLogins {
		return "", false
	}
	handle := rand.Text()
	p.expires = now.Add(loginTTL)
	l.entries[handle] = p
	return handle, true
}

// take removes and returns the entry for handle, if it exists and has not
// expired. A second take of the same handle always fails.
func (l *loginStates) take(handle string, now time.Time) (pending, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, ok := l.entries[handle]
	delete(l.entries, handle)
	return p, ok && now.Before(p.expires)
}
