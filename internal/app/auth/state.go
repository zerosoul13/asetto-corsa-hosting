package auth

import (
	"container/list"
	"crypto/rand"
	"sync"
	"time"
)

const (
	loginTTL         = 5 * time.Minute
	maxPendingLogins = 10000
)

// pending is what a login must remember between the redirect to the provider
// and the callback. It never leaves the server; the browser holds only the
// random handle.
type pending struct {
	state, nonce, verifier string
	expires                time.Time
	handle                 string
}

// loginStates is a bounded, in-memory, single-use store. Entries are kept in
// insertion order, which is also expiry order because the TTL is constant, so
// dropping expired or surplus entries only touches the front of the list. When
// it is full the oldest login is evicted: a flood of new logins can push out
// older unfinished ones but can never stop a fresh login from being accepted.
// Losing everything on restart costs users mid sign-in one retry.
type loginStates struct {
	mu      sync.Mutex
	max     int
	order   *list.List // of *pending, oldest first
	entries map[string]*list.Element
}

func newLoginStates() *loginStates {
	return &loginStates{max: maxPendingLogins, order: list.New(), entries: map[string]*list.Element{}}
}

// add stores p under a fresh handle and returns it.
func (l *loginStates) add(p pending, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for front := l.order.Front(); front != nil; front = l.order.Front() {
		if now.Before(front.Value.(*pending).expires) {
			break
		}
		l.remove(front)
	}
	for l.order.Len() >= l.max {
		l.remove(l.order.Front())
	}
	p.handle = rand.Text()
	p.expires = now.Add(loginTTL)
	l.entries[p.handle] = l.order.PushBack(&p)
	return p.handle
}

func (l *loginStates) remove(e *list.Element) {
	delete(l.entries, l.order.Remove(e).(*pending).handle)
}

// take removes and returns the entry for handle, if it exists and has not
// expired. A second take of the same handle always fails.
func (l *loginStates) take(handle string, now time.Time) (pending, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[handle]
	if !ok {
		return pending{}, false
	}
	p := *e.Value.(*pending)
	l.remove(e)
	return p, now.Before(p.expires)
}
