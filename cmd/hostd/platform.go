package main

import (
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// platformStatus tracks the agent channel for hostd's own screen. A nil
// *platformStatus reads as "not configured" and ignores updates, so a hostd
// run without -agent needs no special case.
type platformStatus struct {
	mu        sync.Mutex
	state     web.PlatformState
	url       string
	publicURL string // appd's public URL from its welcome; "" from an older appd
	code      string
	reason    string
	since     time.Time // when the channel last came up
	down      time.Time // when it last went down
	beat      time.Time // the last heartbeat sent
	now       func() time.Time
}

func newPlatformStatus(agentURL string) *platformStatus {
	if agentURL == "" {
		return nil
	}
	return &platformStatus{state: web.PlatformDisconnected, url: agentURL, now: time.Now}
}

// View is the status the screen shows.
func (p *platformStatus) View() web.Platform {
	if p == nil {
		return web.Platform{State: web.PlatformOff}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return web.Platform{State: p.state, URL: p.url, PortalURL: p.publicURL, Code: p.code, Reason: p.reason, Since: p.since, Down: p.down, LastHeartbeat: p.beat}
}

// pairing records the code the operator must enter in the portal.
func (p *platformStatus) pairing(code string) {
	p.set(web.PlatformPairing, code)
}

// link records the channel coming up or going down.
func (p *platformStatus) link(up bool) {
	if up && p != nil {
		p.mu.Lock()
		// A new connection may reach another appd: forget the old one's
		// public URL until this one's welcome arrives.
		p.state, p.code, p.reason, p.since, p.publicURL = web.PlatformConnected, "", "", p.now(), ""
		p.mu.Unlock()
		return
	}
	p.set(web.PlatformDisconnected, "")
	if p != nil {
		p.mu.Lock()
		p.down = p.now()
		p.mu.Unlock()
	}
}

// portal records appd's public URL, already checked by agent.PortalURL. It is
// kept while the channel is down, so the link still works then.
func (p *platformStatus) portal(publicURL string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.publicURL = publicURL
	p.mu.Unlock()
}

// heartbeat records a heartbeat sent to appd at t.
func (p *platformStatus) heartbeat(t time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.beat = t
	p.mu.Unlock()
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
