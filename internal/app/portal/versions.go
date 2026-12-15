package portal

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// maxVersionForm bounds the small forms of the history: a preset name.
const maxVersionForm = 1 << 14

// presetNotices are the messages a redirect after a preset action may ask for.
// The query value picks one; anything else shows nothing.
var presetNotices = map[string]string{"saved": "Preset saved.", "deleted": "Preset deleted."}

// versionRow is one config version as the History and Presets lists show it.
type versionRow struct {
	ID      int64
	When    string
	Who     string
	Name    string
	Track   string
	Cars    int
	Outcome string
	Tone    string
	Preset  string
	AI      string // "vs Hard AI (6)", empty without AI
}

var outcomeLabels = map[string]struct{ text, tone string }{
	store.ConfigPending:       {"Sent, waiting for the host", "busy"},
	store.ConfigApplied:       {"Applied", "ok"},
	store.ConfigRestartFailed: {"Restart failed", "bad"},
	store.ConfigRejected:      {"Rejected", "bad"},
	store.ConfigNoChange:      {"No changes", ""},
}

func (v *configView) versionRow(cv store.ConfigVersion) versionRow {
	out := outcomeLabels[cv.Outcome]
	who := cv.CreatedByName
	if who == "" {
		who = "unknown"
	}
	return versionRow{
		ID: cv.ID, When: cv.CreatedAt.Format("2006-01-02 15:04 UTC"), Who: who, Name: cv.Match.Name,
		Track: v.trackLabel(matchform.TrackKey(cv.Match.Track, cv.Match.TrackLayout)), Cars: len(cv.Match.Cars),
		Outcome: out.text, Tone: out.tone, Preset: cv.Preset, AI: presetAI(cv.Match),
	}
}

// recordApplied stores the match the portal just applied. An apply that changed
// nothing and one hostd refused are not versions: the history lists what
// changed the server. Failing to record is logged and never undoes the apply.
func (p *Portal) recordApplied(ctx context.Context, c request, serverID string, match servercfg.Match, base string, unchanged bool) {
	if unchanged {
		return
	}
	_, err := p.store.RecordConfigVersion(ctx, store.ConfigVersion{
		AgentID: serverID, TenantID: c.tenant.ID, Match: match, CreatedBy: c.user.ID,
		CreatedAt: time.Now().UTC(), OldVersion: base, Outcome: store.ConfigPending,
	})
	if err != nil {
		p.log.Warn("portal: record config version", "server", serverID, "error", err)
	}
}

// loadVersions fills the presets and the history of a server.
func (p *Portal) loadVersions(ctx context.Context, c request, serverID string, v *configView) {
	list, err := p.store.ListConfigVersions(ctx, c.tenant.ID, serverID)
	if err != nil {
		p.log.Warn("portal: list config versions", "server", serverID, "error", err)
		v.Problems = append(v.Problems, "The version history could not be read.")
		return
	}
	for _, cv := range list {
		row := v.versionRow(cv)
		v.History = append(v.History, row)
		if cv.Preset != "" {
			v.Presets = append(v.Presets, row)
		}
	}
}

// versionTarget checks the role from the database, finds the tenant's server
// and the version of that server named in the path, and reads the small form.
// It answers and returns false when any of that fails; a version of another
// server or tenant is 404.
func (p *Portal) versionTarget(w http.ResponseWriter, r *http.Request, c request) (store.Agent, store.ConfigVersion, bool) {
	if _, err := p.tenants.Authorize(r.Context(), c.user, c.tenant.ID, tenant.Admin); err != nil {
		p.refuse(w, r, err)
		return store.Agent{}, store.ConfigVersion{}, false
	}
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return store.Agent{}, store.ConfigVersion{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("versionID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Agent{}, store.ConfigVersion{}, false
	}
	cv, err := p.store.ConfigVersionByID(r.Context(), c.tenant.ID, a.ID, id)
	if err != nil {
		p.refuse(w, r, err)
		return store.Agent{}, store.ConfigVersion{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxVersionForm)
	if err = r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return store.Agent{}, store.ConfigVersion{}, false
	}
	return a, cv, true
}

// restoreVersion applies a past version, or a preset, to the server. It is the
// form's own apply with the stored match filled in: parsed against what the
// server has installed now, based on the version the host has now, with the
// same restart confirmation.
func (p *Portal) restoreVersion(w http.ResponseWriter, r *http.Request, c request) {
	a, cv, ok := p.versionTarget(w, r, c)
	if !ok {
		return
	}
	// The version the page was read at, as the form's own apply carries it: a
	// change on the host since then is refused as stale, not applied over.
	base := r.PostForm.Get("version")
	if base == "" || len(base) > agent.MaxVersionBytes {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	v := p.serverConfigView(r.Context(), c, a)
	if v.Off != "" {
		p.renderConfig(w, c, http.StatusConflict, v)
		return
	}
	v.Form, v.Version = matchform.FromMatch(cv.Match), base
	v.label()
	p.applyForm(w, r, c, a, v, base)
}

// savePreset names a version.
func (p *Portal) savePreset(w http.ResponseWriter, r *http.Request, c request) {
	a, cv, ok := p.versionTarget(w, r, c)
	if !ok {
		return
	}
	err := p.store.SetConfigPreset(r.Context(), c.tenant.ID, a.ID, cv.ID, r.PostForm.Get("name"))
	p.presetResult(w, r, c, a, err, "saved", map[error]string{
		store.ErrInvalid:  "Give the preset a name of 1 to " + strconv.Itoa(store.PresetNameLimit) + " characters.",
		store.ErrConflict: "Another preset of this server already has that name.",
		store.ErrLimit:    "A server can have " + strconv.Itoa(store.PresetLimit) + " presets. Delete one first.",
	})
}

// deletePreset removes a preset's name. The version stays in the history.
func (p *Portal) deletePreset(w http.ResponseWriter, r *http.Request, c request) {
	a, cv, ok := p.versionTarget(w, r, c)
	if !ok {
		return
	}
	p.presetResult(w, r, c, a, p.store.ClearConfigPreset(r.Context(), c.tenant.ID, a.ID, cv.ID), "deleted", nil)
}

// presetResult redirects to the page on success and shows the matching problem
// on the page when the store refused the name.
func (p *Portal) presetResult(w http.ResponseWriter, r *http.Request, c request, a store.Agent, err error, done string, problems map[error]string) {
	if err == nil {
		http.Redirect(w, r, "/portal/servers/"+a.ID+"/config"+tenantQuery(c.tenant.ID)+"&preset="+done, http.StatusSeeOther)
		return
	}
	for target, text := range problems {
		if errors.Is(err, target) {
			v := p.serverConfigView(r.Context(), c, a)
			v.Problems = append(v.Problems, text)
			status := http.StatusUnprocessableEntity
			if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrLimit) {
				status = http.StatusConflict
			}
			p.renderConfig(w, c, status, v)
			return
		}
	}
	p.refuse(w, r, err)
}
