package portal

import (
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// URL segments of the race controls on a server card.
const (
	raceNowSegment  = "race-now"
	practiceSegment = "practice"
)

// raceControlsNotOffered is the notice for a race control sent to a server
// whose hostd does not report them: an older hostd, or one not connected.
const raceControlsNotOffered = "Not sent: this server's hostd does not offer race controls. Update hostd."

// raceControlsView is what a server card shows of the race controls.
// AssettoServer never ends a race by itself, so both move the server on by
// restarting it.
type raceControlsView struct {
	// CanRace is set when the match has a race: "Start race" restarts
	// straight into it, or into it again.
	CanRace bool
	// CanPractice is set when there is a practice or qualifying to go back
	// to: in the match, or set aside by Start race.
	CanPractice bool
}

// raceControls is the card's race controls, or nil when the person may not
// command the server, its hostd does not offer them, or the match is free roam.
func (p *Portal) raceControls(id string, canCommand bool) *raceControlsView {
	if !canCommand {
		return nil
	}
	if cfg, ok := p.reportedConfig(id); ok && offersRace(cfg.Config) {
		m := cfg.Match
		return &raceControlsView{CanRace: m.Race != nil, CanPractice: m.Practice != nil || m.Qualify != nil || cfg.SessionsAside}
	}
	return nil
}

// offersRace reports whether cfg's hostd runs race controls on a match they
// make sense for: free roam has no race to start or leave.
func offersRace(cfg agent.Config) bool {
	return cfg.RaceControls && cfg.Match.Mode != servercfg.ModeFreeRoam
}

func isRaceAction(action string) bool {
	return action == agent.ActionRaceNow || action == agent.ActionPractice
}

// raceCommand sends a race control once the restart guard lets it: both
// restart the running server, so connected players are asked about first.
func (p *Portal) raceCommand(w http.ResponseWriter, r *http.Request, c request, a store.Agent, action string) {
	if cfg, ok := p.reportedConfig(a.ID); !ok || !cfg.RaceControls {
		p.answerCommand(w, r, c, a, raceControlsNotOffered)
		return
	}
	shown, _ := strconv.Atoi(r.PostFormValue("players")) // absent or garbage counts as 0: the strictest
	if need, players, known := p.servers.RestartCheck(a.ID, shown, r.PostFormValue("confirm") == "1"); need {
		confirm := raceConfirmation(action, players, known)
		p.answerCommandView(w, r, c, a, func(v *serverView) { v.Confirm = confirm })
		return
	}
	res, err := p.servers.RaceControl(r.Context(), a.ID, action)
	p.answerCommand(w, r, c, a, raceNotice(action, res, err))
}

// reportedConfig is the config the server last reported, false without a channel.
func (p *Portal) reportedConfig(id string) (agents.ConfigInfo, bool) {
	if p.servers == nil {
		return agents.ConfigInfo{}, false
	}
	return p.servers.Config(id)
}

// raceConfirmation is the question asked before a race control restarts a
// server that may have players on it.
func raceConfirmation(action string, players int, known bool) *confirmView {
	segment, label := raceNowSegment, "Start race now"
	if action == agent.ActionPractice {
		segment, label = practiceSegment, "Back to practice now"
	}
	return &confirmView{Action: segment, Label: label, Warning: restartWarning(players, known), Players: players}
}

// raceStarted is the notice for a race control hostd accepted.
var raceStarted = map[string]string{
	agent.ActionRaceNow:  "Restarting the server into the race.",
	agent.ActionPractice: "Restarting the server at practice.",
}

// raceNotice is what a person reads after a race control. Like every command
// notice it never claims the new session began: the server only restarts.
func raceNotice(action string, res agents.Result, err error) string {
	if err == nil && res.OK {
		return raceStarted[action]
	}
	res.Error = refusalReason(res)
	return commandNotice(action, res, err)
}

// refusalReason is why hostd refused: its error, else its first problem.
func refusalReason(res agents.Result) string {
	if res.Error == "" && len(res.Problems) > 0 {
		return res.Problems[0]
	}
	return res.Error
}
