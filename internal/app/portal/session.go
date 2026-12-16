package portal

import (
	"slices"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// sessionLabels names each session a server can report, as the card shows it.
var sessionLabels = map[string]string{
	agent.SessionPractice: "Practice",
	agent.SessionQualify:  "Qualifying",
	agent.SessionRace:     "Race",
}

// sessionCard fills the card's current session, and the order of the match's
// sessions when there is more than one and the current session is one of them.
// A config and a status frame can be out of step for a moment, or the file was
// edited by hand: an order that leaves out the current session is not shown.
// Both stay empty when the server has not reported a session, as an older
// hostd does not. Call it only while Running.
func (p *Portal) sessionCard(s *serverView) {
	if p.servers == nil {
		return
	}
	current, ok := p.servers.CurrentSession(s.ID)
	if !ok {
		return
	}
	s.Session = sessionLabels[current] // an unknown name stays empty: the card shows nothing
	if cfg, ok := p.reportedConfig(s.ID); ok {
		if order := sessionOrder(cfg.Match); slices.Contains(order, s.Session) {
			s.SessionOrder = order
		}
	}
}

// sessionOrder is the labels of the sessions m runs, in order, or nil when it
// runs fewer than two: there is no order to show.
func sessionOrder(m servercfg.Match) []string {
	var steps []string
	if m.Practice != nil {
		steps = append(steps, sessionLabels[agent.SessionPractice])
	}
	if m.Qualify != nil {
		steps = append(steps, sessionLabels[agent.SessionQualify])
	}
	if m.Race != nil {
		steps = append(steps, sessionLabels[agent.SessionRace])
	}
	if len(steps) < 2 {
		return nil
	}
	return steps
}
