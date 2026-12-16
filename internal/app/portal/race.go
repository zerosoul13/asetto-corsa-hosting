package portal

import (
	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// fillRace reads whether hostd applies the session mode and race rules, and
// the server's mode and rules in words. An older hostd reports neither.
func (v *configView) fillRace(cfg agent.Config) {
	v.RaceCap = cfg.RaceSessions
	if !v.RaceCap {
		return
	}
	v.ModeText = servercfg.ModeLabel(cfg.Match.Mode)
	if cfg.Match.Mode != servercfg.ModeFreeRoam { // the rules are about a race
		v.RulesText = cfg.Match.Rules.Summary()
	}
}

// ModeName names the form's session mode, for the restart confirmation.
func (v configView) ModeName() string { return servercfg.ModeLabel(v.Form.Mode) }
