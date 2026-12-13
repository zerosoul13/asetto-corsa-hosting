package agents

import (
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// ConfigInfo is the latest server config a VM reported. It holds the match and
// whether the passwords are set, never the passwords.
type ConfigInfo struct {
	agent.Config
	ReportedAt time.Time
}

// acceptConfig keeps the latest config frame of this connection. Everything in
// it comes from the peer, so it is bounded again here. A frame with no payload
// is ignored. A config that breaks a bound is dropped and the previous one
// stays: the frame decoder already refused the frame, so this only runs for
// values that passed it.
func (s *session) acceptConfig(f agent.Frame) {
	if f.Config == nil {
		s.svc.opt.Log.Warn("agent sent a config frame with no payload; ignoring", "agent", s.id)
		return
	}
	cfg := f.Config.Bounded()
	if err := cfg.Validate(); err != nil {
		s.svc.opt.Log.Warn("agent config rejected", "agent", s.id, "error", err)
		return
	}
	info := ConfigInfo{Config: cfg, ReportedAt: s.svc.opt.Now()}
	s.mu.Lock()
	s.config = &info
	s.mu.Unlock()
}

// Config returns the latest config the VM reported, and false when it never
// has or the VM is not connected: a config from a connection that ended is
// dropped, never shown. The slices are shared and must not be modified.
func (s *Service) Config(id string) (ConfigInfo, bool) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		return ConfigInfo{}, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.config == nil {
		return ConfigInfo{}, false
	}
	return *sess.config, true
}
