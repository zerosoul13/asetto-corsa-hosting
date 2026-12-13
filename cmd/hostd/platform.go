package main

import (
	"sync"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// platformStatus tracks the agent channel for hostd's own screen. A nil
// *platformStatus reads as "not configured" and ignores updates, so a hostd
// run without -agent needs no special case.
type platformStatus struct {
	mu     sync.Mutex
	state  web.PlatformState
	url    string
	code   string
	reason string
}

func newPlatformStatus(agentURL string) *platformStatus {
	if agentURL == "" {
		return nil
	}
	return &platformStatus{state: web.PlatformDisconnected, url: agentURL}
}

// View is the status the screen shows.
func (p *platformStatus) View() web.Platform {
	if p == nil {
		return web.Platform{State: web.PlatformOff}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return web.Platform{State: p.state, URL: p.url, Code: p.code, Reason: p.reason}
}

// pairing records the code the operator must enter in the portal.
func (p *platformStatus) pairing(code string) {
	p.set(web.PlatformPairing, code)
}

// link records the channel coming up or going down.
func (p *platformStatus) link(up bool) {
	if up {
		p.set(web.PlatformConnected, "")
		return
	}
	p.set(web.PlatformDisconnected, "")
}

// failed records that pairing gave up, so the screen stops showing a code that
// no longer works.
func (p *platformStatus) failed(err error) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state, p.code, p.reason = web.PlatformFailed, "", err.Error()
}

func (p *platformStatus) set(state web.PlatformState, code string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.state, p.code, p.reason = state, code, ""
	p.mu.Unlock()
}
