package agents

import (
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// JoinInfo is the latest join information a running VM reported. It holds the
// server password: it must never reach a log, an event or an audit payload.
// agent.Join's Format keeps it out of %v and %+v output.
type JoinInfo struct {
	agent.Join
	ReportedAt time.Time
}

// acceptJoin keeps the latest join frame of this connection. Everything in it
// comes from the peer, so it is bounded again here. A frame with no payload is
// ignored. Nothing about the content is logged.
func (s *session) acceptJoin(f agent.Frame) {
	if f.Join == nil {
		s.svc.opt.Log.Warn("agent sent a join frame with no payload; ignoring", "agent", s.id)
		return
	}
	info := JoinInfo{Join: f.Join.Bounded(), ReportedAt: s.svc.opt.Now()}
	s.mu.Lock()
	s.join = &info
	s.mu.Unlock()
}

// Join returns the latest join info the VM reported while its server is
// Running, and false when it never has, the server is in any other state, or
// the VM is not connected: stale join info is dropped, never shown. The slices
// are shared and must not be modified.
func (s *Service) Join(id string) (JoinInfo, bool) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		return JoinInfo{}, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.join == nil || sess.state != "Running" {
		return JoinInfo{}, false
	}
	return *sess.join, true
}
