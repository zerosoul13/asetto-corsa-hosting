package portal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// AI states of the page.
const (
	aiUnavailable = "unavailable" // no controls, one sentence of reason
	aiNoLine      = "noline"      // the layout has no AI line on the server
	aiControls    = "controls"
)

const aiUnknownReason = "AI opponents are not available: the server has not reported whether it can run AI."

// readAI fills the AI capability the page shows.
func (p *Portal) readAI(id string, v *configView) {
	v.AICap = agent.AICapability{Reason: aiUnknownReason}
	if cap, ok := p.servers.AI(id); ok {
		v.AICap = cap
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

// aiNotices are the messages a redirect after an AI action may ask for.
var aiNotices = map[string]string{"copied": "AI line copied. It can take a few seconds to show."}

// AILine is the capability entry for the layout in the form, or nil when the
// server did not report one for it.
func (v configView) AILine() *agent.AILayout {
	for i := range v.AICap.Layouts {
		if matchform.TrackKey(v.AICap.Layouts[i].Track, v.AICap.Layouts[i].Layout) == v.Form.Track {
			return &v.AICap.Layouts[i]
		}
	}
	return nil
}

// missingAILine is the capability entry for the layout the match races AI on
// when the server has no AI line for it, or nil when there is nothing to do:
// no AI, AI unavailable (hostd says why), the server has the line, or the
// layout is not listed (hostd checks it).
func (v configView) missingAILine(match servercfg.Match) *agent.AILayout {
	if match.AI == nil || !v.AICap.Available {
		return nil
	}
	if line := v.AILine(); line != nil && !line.Server {
		return line
	}
	return nil
}

// refuseAIWithoutLine refuses AI on a layout that has an AI line neither on
// the server nor in the game install, and reports whether it did.
func (v *configView) refuseAIWithoutLine(match servercfg.Match) bool {
	line := v.missingAILine(match)
	if line == nil || line.Game {
		return false
	}
	v.Fields[matchform.FieldAI] = append(v.Fields[matchform.FieldAI],
		v.trackLabel(v.Form.Track)+" has no AI line on the server or in your game install, so AI cars cannot race there.")
	return true
}

// copyGameAILine copies the game install's AI line for the layout the match
// races AI on when the server has none, so the apply can switch AI on instead
// of hostd refusing it. It returns http.StatusOK when the apply may go on, or
// the status to answer with, v filled with why.
func (p *Portal) copyGameAILine(ctx context.Context, id string, match servercfg.Match, v *configView) int {
	line := v.missingAILine(match)
	if line == nil {
		return http.StatusOK
	}
	res, err := p.servers.CopyAI(ctx, id, line.Track, line.Layout)
	if err != nil {
		text, status := copyAIErrorNotice(err)
		v.Problems = append(v.Problems, text)
		return status
	}
	if !res.OK {
		v.Problems = append(v.Problems, copyAIRefusal(res)...)
		return http.StatusUnprocessableEntity
	}
	return http.StatusOK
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

// AIPitboxText says how many pit boxes the chosen layout has and how many are
// left for AI cars after the players in the form. It is "" when the layout's
// pit box count is unknown.
func (v configView) AIPitboxText() string {
	name, pitboxes := v.selectedLayout()
	if pitboxes <= 0 {
		return ""
	}
	players, err := strconv.Atoi(strings.TrimSpace(v.Form.MaxClients))
	if err != nil || players < 0 {
		return ""
	}
	left := pitboxes - players
	switch {
	case left > servercfg.MaxAISlots:
		return fmt.Sprintf("%s has %d pit boxes. With %d players, up to %d AI cars fit.", name, pitboxes, players, servercfg.MaxAISlots)
	case left == 1:
		return fmt.Sprintf("%s has %d pit boxes. With %d players, 1 is left for an AI car.", name, pitboxes, players)
	case left > 1:
		return fmt.Sprintf("%s has %d pit boxes. With %d players, %d are left for AI cars.", name, pitboxes, players, left)
	}
	return fmt.Sprintf("%s has %d pit boxes and all of them are taken by players. Lower Max players to add AI cars.", name, pitboxes)
}

// selectedLayout names the layout in the form and its pit box count, or ""
// and 0 when the server does not have it.
func (v configView) selectedLayout() (string, int) {
	for _, t := range v.Tracks {
		for _, l := range t.Layouts {
			if l.Key == v.Form.Track {
				return l.Name, l.Pitboxes
			}
		}
	}
	return "", 0
}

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

// copyAI copies one layout's AI line from the game install into the server's
// content folder. Owners and admins only, re-checked from the database.
func (p *Portal) copyAI(w http.ResponseWriter, r *http.Request, c request) {
	if _, err := p.tenants.Authorize(r.Context(), c.user, c.tenant.ID, tenant.Admin); err != nil {
		p.refuse(w, r, err)
		return
	}
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	track, layout := r.PostForm.Get("track"), r.PostForm.Get("layout")
	v := p.serverConfigView(r.Context(), c, a)
	if p.servers == nil {
		v.Problems = append(v.Problems, "Not copied: the server is not connected.")
		p.renderConfig(w, c, http.StatusConflict, v)
		return
	}
	res, err := p.servers.CopyAI(r.Context(), a.ID, track, layout)
	if err != nil {
		text, status := copyAIErrorNotice(err)
		v.Problems = append(v.Problems, text)
		p.renderConfig(w, c, status, v)
		return
	}
	if !res.OK {
		v.Problems = append(v.Problems, copyAIRefusal(res)...)
		p.renderConfig(w, c, http.StatusUnprocessableEntity, v)
		return
	}
	http.Redirect(w, r, "/portal/servers/"+a.ID+"/config"+tenantQuery(c.tenant.ID)+"&ai=copied", http.StatusSeeOther)
}

// copyAIRefusal is what the person reads when hostd refused the copy.
func copyAIRefusal(res agents.Result) []string {
	if len(res.Problems) == 0 {
		return []string{"Could not copy the AI line: " + truncateNotice(res.Error)}
	}
	out := make([]string, 0, len(res.Problems))
	for _, problem := range res.Problems {
		out = append(out, truncateNotice(problem))
	}
	return out
}

// copyAIErrorNotice says in a sentence why the channel could not carry a copy
// and the status to answer with.
func copyAIErrorNotice(err error) (string, int) {
	for _, known := range []struct {
		target error
		text   string
		status int
	}{
		{agents.ErrNotConnected, "Not copied: the server is not connected.", http.StatusConflict},
		{agents.ErrOutcomeUnknown, "Sent, but no answer came back. It may have been copied; reload to see the server's config.", http.StatusBadGateway},
		{agents.ErrRevoked, "Refused: this server's credential was revoked.", http.StatusConflict},
		{agents.ErrBusy, "Busy: another command is still running. Try again in a moment.", http.StatusConflict},
		{agents.ErrBadAction, "Refused: invalid track or layout.", http.StatusUnprocessableEntity},
	} {
		if errors.Is(err, known.target) {
			return known.text, known.status
		}
	}
	return "Refused: the AI line could not be copied.", http.StatusBadGateway
}
