package agents

import (
	"context"
	"log/slog"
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
	if fn := s.svc.opt.OnConfig; fn != nil {
		fn(s.id, cfg)
	}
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

// VersionSettler records how an apply the portal sent ended on the host. The
// store implements it.
type VersionSettler interface {
	SettleConfigVersion(ctx context.Context, agentID, version string, failed bool) error
}

// Phases of a finished apply, as hostd names them in a config frame.
const (
	phaseRestarted     = "Restarted"
	phaseSaved         = "Saved"
	phaseRestartFailed = "RestartFailed"
)

// SettleVersions returns an Options.OnConfig that settles the portal's pending
// config version when a frame reports a finished apply. It matches by version
// hash, never by time: a success counts only when the files' version differs
// from the one the apply started from, so a frame that still carries an older
// apply's outcome settles nothing.
func SettleVersions(ctx context.Context, log *slog.Logger, st VersionSettler) func(string, agent.Config) {
	return func(id string, cfg agent.Config) {
		if cfg.Last == nil {
			return
		}
		var failed bool
		switch cfg.Last.Phase {
		case phaseRestartFailed:
			failed = true
		case phaseRestarted, phaseSaved:
		default:
			return // Restarting, NotApplied or Idle: nothing finished
		}
		if err := st.SettleConfigVersion(ctx, id, cfg.Version, failed); err != nil {
			log.Warn("settle config version", "agent", id, "error", err)
		}
	}
}

// OldHostdAIReason is the reason shown when hostd's config frame has no AI
// capability: an older hostd cannot tell, so AI counts as unavailable.
const OldHostdAIReason = "This server's hostd is too old to report AI. Update hostd."

// AI returns whether the VM's server can race AI, from the latest config it
// reported. It is false when the VM is not connected or has sent no config. A
// config without an AI capability (an older hostd) reads as unavailable, with
// a reason. The layouts slice is shared and must not be modified.
func (s *Service) AI(id string) (agent.AICapability, bool) {
	info, ok := s.Config(id)
	if !ok {
		return agent.AICapability{}, false
	}
	if info.AI == nil {
		return agent.AICapability{Reason: OldHostdAIReason}, true
	}
	return *info.AI, true
}

// OldHostdLiveReason is the reason shown when hostd's config frame has no
// live-controls capability: an older hostd, or one not asked to offer them.
const OldHostdLiveReason = "Live controls are not offered by this server's hostd."

// Live returns whether hostd can run live admin commands, from the latest
// config it reported. It is false when the VM is not connected or has sent no
// config. A config without the capability reads as unavailable, with a reason:
// the portal must hide live controls then. The actions slice is shared and
// must not be modified.
func (s *Service) Live(id string) (agent.LiveControls, bool) {
	info, ok := s.Config(id)
	if !ok {
		return agent.LiveControls{}, false
	}
	if info.Live == nil {
		return agent.LiveControls{Reason: OldHostdLiveReason}, true
	}
	return *info.Live, true
}
