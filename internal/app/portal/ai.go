package portal

import (
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// AILayout is whether one layout has an AI line (fast_lane.ai) on the server
// and in the game install.
//
// The AICapability types below mirror what hostd reports in the config frame
// (issue #178). They are a local copy so the portal builds on its own: when
// agent.AICapability lands, replace them with it.
type AILayout struct {
	Track, Layout string
	Server, Game  bool
	Lines         int
}

// AICapability is what a server can do about AI opponents.
type AICapability struct {
	Available     bool
	Reason        string // why not, when Available is false
	ServerVersion string
	Plugin        string
	Layouts       []AILayout
}

// aiReader is the optional part of the servers channel that reports AI
// capability. A channel that does not have it means "AI unknown": the portal
// hides the controls and says why. When agents.Service gets AI(id), add it to
// ServerChannel instead.
type aiReader interface {
	AI(id string) (AICapability, bool)
}

// AI states of the page.
const (
	aiUnavailable = "unavailable" // no controls, one sentence of reason
	aiNoLine      = "noline"      // the layout has no AI line on the server
	aiControls    = "controls"
)

const aiUnknownReason = "AI opponents are not available: the server has not reported whether it can run AI."

// readAI fills the AI capability the page shows.
func (p *Portal) readAI(id string, v *configView) {
	v.AICap = AICapability{Reason: aiUnknownReason}
	if r, ok := p.servers.(aiReader); ok {
		if cap, ok := r.AI(id); ok {
			v.AICap = cap
		}
	}
}

// AIState says what the AI fieldset shows for the layout in the form.
func (v configView) AIState() string {
	if !v.AICap.Available {
		return aiUnavailable
	}
	for _, l := range v.AICap.Layouts {
		if matchform.TrackKey(l.Track, l.Layout) == v.Form.Track && l.Server {
			return aiControls
		}
	}
	return aiNoLine
}

// AIReason is the sentence for an unavailable capability.
func (v configView) AIReason() string {
	if v.AICap.Reason == "" {
		return aiUnknownReason
	}
	return v.AICap.Reason
}

// AIText is the AI setting of the form in words, for the read-only page.
func (v configView) AIText() string {
	if !v.Form.AIOn {
		return "Off"
	}
	ai := servercfg.AISetup{Difficulty: v.Form.AIDifficulty, Overtaking: v.Form.AIOvertaking}
	ai.Slots, _ = strconv.Atoi(v.Form.AISlots)
	text := ai.Summary()
	if ai.Overtaking {
		text += ", overtaking"
	}
	return text
}

// DifficultyOptions are the choices of the difficulty select.
func (configView) DifficultyOptions() []string { return servercfg.Difficulties }

// aiCardText is "AI: Hard, 5 cars" for the server card, or "" with no AI.
func (p *Portal) aiCardText(id string) string {
	if p.servers == nil {
		return ""
	}
	info, ok := p.servers.Config(id)
	if !ok || info.Match.AI == nil {
		return ""
	}
	return "AI: " + info.Match.AI.Summary()
}

// presetAI is "vs Hard AI (6)" for a version with AI, or "".
func presetAI(m servercfg.Match) string {
	if m.AI == nil {
		return ""
	}
	return "vs " + m.AI.Difficulty + " AI (" + strconv.Itoa(m.AI.Slots) + ")"
}

// aiConfirmText is "AI: 5 cars, Hard" for the restart confirmation, or "" with no AI.
func aiConfirmText(ai *servercfg.AISetup) string {
	if ai == nil {
		return ""
	}
	cars := "cars"
	if ai.Slots == 1 {
		cars = "car"
	}
	return "AI: " + strconv.Itoa(ai.Slots) + " " + cars + ", " + ai.Difficulty
}
