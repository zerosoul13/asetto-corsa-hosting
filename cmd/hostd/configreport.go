package main

import (
	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
)

// newConfigSource returns what the agent client reports as the server config:
// the match, the version of the files it came from, whether the passwords are
// set (never the passwords) and the outcome of the last apply. It reads the
// files fresh each time, so an edit made on the host shows up. It reports
// false when the config cannot be read or does not fit the channel's bounds.
// A nil applier or an empty path means hostd reports no config.
func newConfigSource(serverCfg string, applier *configapply.Applier) func() (agent.Config, bool) {
	if serverCfg == "" || applier == nil {
		return nil
	}
	return func() (agent.Config, bool) {
		snap, err := applier.Snapshot()
		if err != nil {
			return agent.Config{}, false
		}
		cfg := agent.Config{Match: snap.Match, Version: snap.Version, PasswordSet: snap.PasswordSet, AdminPasswordSet: snap.AdminPasswordSet, RaceSessions: true, RaceControls: true, SessionsAside: snap.SessionsAside}
		if r := applier.Report(); r.Phase != configapply.Idle {
			cfg.Last = &agent.ConfigOutcome{Phase: r.Phase.String(), Restore: r.Restore, Detail: r.Detail, At: r.At}
		}
		cfg = cfg.Bounded()
		return cfg, cfg.Validate() == nil
	}
}
