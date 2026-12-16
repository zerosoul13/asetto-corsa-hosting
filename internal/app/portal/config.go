package portal

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// maxConfigForm bounds a posted match form: one checkbox per installed car.
const maxConfigForm = 1 << 20

// phaseRestarting is the config outcome phase hostd reports while the server is
// stopped and started with new files.
const phaseRestarting = "Restarting"

// layoutOption is one choosable layout of a track.
type layoutOption struct {
	ID, Key, Name string
	Pitboxes      int
}

// trackOption is an installed track with its layouts, as the form offers it.
type trackOption struct {
	ID, Name, Origin string
	Layouts          []layoutOption
}

// carOption is an installed car, as the form offers it.
type carOption struct{ ID, Name, Origin string }

// configView is the match setup page of one server.
type configView struct {
	TenantID   int64
	ServerID   string
	ServerName string
	CanEdit    bool
	State      string
	// Off is why there is no form: the server is not connected, has not
	// reported its config or content, or runs an older hostd.
	Off string
	// Version is the config version the form was read at; the apply carries it
	// back so hostd can refuse when the files changed in between.
	Version          string
	PasswordSet      bool
	AdminPasswordSet bool
	Last             string
	LastTone         string
	Form             matchform.Form
	Tracks           []trackOption
	Cars             []carOption
	// Read-only rendering for members.
	TrackLabel string
	CarLabels  []string
	// Problems are not about one field; Fields holds the rest by field name.
	Problems []string
	Fields   map[string][]string
	// Confirm shows the restart confirmation instead of the form. Warning is
	// its question ("Apply and restart now? 3 players will be dropped.") and
	// Players the count it showed, posted back so a rise can be told.
	Confirm bool
	Warning string
	Players int
	// Unchanged says the apply matched what the server already has.
	Unchanged bool
	// Stale says hostd refused the apply because its files changed.
	Stale bool
	// Presets and History are for owners and admins only; see versions.go.
	Presets, History []versionRow
	// ConfirmAI is "AI: 5 cars, Hard" on the restart confirmation when the match has AI.
	ConfirmAI string
	// AICap is what the server reported about AI; see ai.go.
	AICap agent.AICapability
	// Notice is a one-line result of a preset action, shown above the page.
	Notice string
	// RaceCap says hostd applies the session mode and race rules; see race.go.
	RaceCap bool
	// ModeText and RulesText are the server's mode and rules in words, for members.
	ModeText  string
	RulesText []string
}

// catalog is what the form may choose from: only what the server reported.
func (v configView) catalog() matchform.Catalog {
	var cat matchform.Catalog
	for _, c := range v.Cars {
		cat.Cars = append(cat.Cars, c.ID)
	}
	for _, t := range v.Tracks {
		track := matchform.Track{ID: t.ID}
		for _, l := range t.Layouts {
			track.Layouts = append(track.Layouts, matchform.Layout{ID: l.ID, Name: l.Name, Pitboxes: l.Pitboxes})
		}
		cat.Tracks = append(cat.Tracks, track)
	}
	return cat
}

// problemLink is one problem in the summary at the top of the form and the id
// of the section it links to.
type problemLink struct {
	Text, Anchor string
}

// problemFields orders the form's field problems by the section that shows them.
var problemFields = []struct{ field, anchor string }{
	{matchform.FieldName, "config-name-title"},
	{matchform.FieldTrack, "config-track-title"},
	{matchform.FieldCars, "config-cars-title"},
	{matchform.FieldPlayers, "config-players-title"},
	{matchform.FieldMode, "config-mode-title"},
	{matchform.FieldSessions, "config-sessions-title"},
	{matchform.FieldPractice, "cfg-practice"},
	{matchform.FieldQualify, "cfg-qualify"},
	{matchform.FieldRace, "cfg-race"},
	{matchform.FieldRules, "config-rules-title"},
	{matchform.FieldAI, "config-ai-title"},
}

// ProblemList is the field problems in the order the form's sections appear,
// for the summary at the top of the form.
func (v configView) ProblemList() []problemLink {
	var out []problemLink
	for _, f := range problemFields {
		for _, text := range v.Fields[f.field] {
			out = append(out, problemLink{Text: text, Anchor: f.anchor})
		}
	}
	return out
}

// serverConfigView reads what the page needs from the agent channel and, for
// owners and admins, the server's version history.
func (p *Portal) serverConfigView(ctx context.Context, c request, a store.Agent) configView {
	v := p.readConfigView(c, a)
	if v.CanEdit && v.Off == "" {
		p.loadVersions(ctx, c, a.ID, &v)
	}
	return v
}

// readConfigView is the part of the page that comes from the agent channel.
func (p *Portal) readConfigView(c request, a store.Agent) configView {
	v := configView{
		TenantID: c.tenant.ID, ServerID: a.ID, ServerName: a.Name,
		CanEdit: atLeast(c.tenant.Role, tenant.Admin), State: agents.Unknown, Fields: map[string][]string{},
	}
	if p.servers == nil || !p.servers.Connected(a.ID) {
		v.Off = "The server is not connected, so its match config cannot be read or changed."
		return v
	}
	if s := p.servers.View(a.ID).State; s != "" {
		v.State = s
	}
	cfg, ok := p.servers.Config(a.ID)
	if !ok {
		v.Off = "The server has not reported its match config yet. If this stays, update hostd on the server and start it with -server-cfg."
		return v
	}
	inv, ok := p.servers.Inventory(a.ID)
	if !ok {
		v.Off = "The server has not reported its installed content. Start hostd on it with -content-dir."
		return v
	}
	v.fill(cfg, inv)
	p.readAI(a.ID, &v)
	if len(v.Tracks) == 0 || len(v.Cars) == 0 {
		v.Off = "The server reported no cars or no tracks with layouts. Update hostd on the server, then reload."
	}
	return v
}

func (v *configView) fill(cfg agents.ConfigInfo, inv agents.Inventory) {
	v.Version, v.PasswordSet, v.AdminPasswordSet = cfg.Version, cfg.PasswordSet, cfg.AdminPasswordSet
	v.Form = matchform.FromMatch(cfg.Match)
	v.fillRace(cfg.Config)
	v.Last, v.LastTone = lastOutcome(cfg.Last)
	for _, car := range inv.Cars {
		v.Cars = append(v.Cars, carOption{ID: car.ID, Name: cmp.Or(car.Name, car.ID), Origin: originLabel(car.Origin)})
	}
	for _, t := range inv.Tracks {
		opt := trackOption{ID: t.ID, Name: cmp.Or(t.Name, t.ID), Origin: originLabel(t.Origin)}
		for _, l := range t.Configs {
			key := matchform.TrackKey(t.ID, l.ID)
			opt.Layouts = append(opt.Layouts, layoutOption{ID: l.ID, Key: key, Name: cmp.Or(l.Name, key), Pitboxes: l.Pitboxes})
		}
		if len(opt.Layouts) > 0 {
			v.Tracks = append(v.Tracks, opt)
		}
	}
	slices.SortStableFunc(v.Cars, func(a, b carOption) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	slices.SortStableFunc(v.Tracks, func(a, b trackOption) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	v.label()
}

// trackLabel names the layout with the form key, or the key itself when the
// server does not have it.
func (v *configView) trackLabel(key string) string {
	for _, t := range v.Tracks {
		for _, l := range t.Layouts {
			if l.Key != key {
				continue
			}
			if l.Name != "" && l.Name != t.Name {
				return t.Name + " · " + l.Name
			}
			return t.Name
		}
	}
	return key
}

// label fills the read-only text for the posted or current form.
func (v *configView) label() {
	v.TrackLabel, v.CarLabels = v.trackLabel(v.Form.Track), nil
	for _, c := range v.Cars {
		if v.Form.Cars[c.ID] {
			v.CarLabels = append(v.CarLabels, c.Name)
		}
	}
}

// lastOutcome says in a sentence how the last config change ended on the host.
func lastOutcome(o *agent.ConfigOutcome) (text, tone string) {
	if o == nil {
		return "", ""
	}
	which := "new"
	if o.Restore {
		which = "previous"
	}
	switch o.Phase {
	case phaseRestarting:
		return "Restarting the server with the " + which + " match config.", "busy"
	case "Restarted":
		return "The server restarted with the " + which + " match config.", "ok"
	case "Saved":
		return "The " + which + " match config was saved. Start the server to use it.", "ok"
	case "RestartFailed":
		return "The server did not come back with the " + which + " match config. " + truncateNotice(o.Detail), "bad"
	case "NotApplied":
		return "The match config was not applied. " + truncateNotice(o.Detail), "bad"
	}
	return "", ""
}

// addProblems files each problem under the field it is about.
func (v *configView) addProblems(found []matchform.Problem) {
	for _, pr := range found {
		if pr.Field == matchform.FieldNone {
			v.Problems = append(v.Problems, pr.Text)
			continue
		}
		v.Fields[pr.Field] = append(v.Fields[pr.Field], pr.Text)
	}
}

// addHostProblems files hostd's own validation problems, which name config
// keys, next to the field that sets them where that is clear.
func (v *configView) addHostProblems(texts []string) {
	for _, t := range texts {
		t = truncateNotice(t)
		field := matchform.FieldNone
		switch {
		case strings.HasPrefix(t, "TRACK"):
			field = matchform.FieldTrack
		case strings.HasPrefix(t, "CARS"), strings.HasPrefix(t, "entry_list.ini uses"):
			field = matchform.FieldCars
		case strings.HasPrefix(t, "MAX_CLIENTS"), strings.HasPrefix(t, "entry_list.ini has"):
			field = matchform.FieldPlayers
		}
		v.addProblems([]matchform.Problem{{Field: field, Text: t}})
	}
}

func (p *Portal) renderConfig(w http.ResponseWriter, c request, status int, v configView) {
	view := newPageView(c, "servers", "Match setup: "+v.ServerName)
	view.Config = v
	p.render(w, status, "server-config", view)
}

// serverConfig shows the match setup of one of the tenant's servers: a form for
// owners and admins, the same values read-only for members. A server outside
// the current tenant is 404.
func (p *Portal) serverConfig(w http.ResponseWriter, r *http.Request, c request) {
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	v := p.serverConfigView(r.Context(), c, a)
	v.Notice = presetNotices[r.URL.Query().Get("preset")]
	if v.Notice == "" {
		v.Notice = aiNotices[r.URL.Query().Get("ai")]
	}
	p.renderConfig(w, c, http.StatusOK, v)
}

// applyServerConfig applies the posted form. The role is checked from the
// database first; the form is parsed against what the server reported, never
// against the page; a running server is restarted only after a confirmation;
// and hostd gets the version the form was read at so it can refuse a stale one.
func (p *Portal) applyServerConfig(w http.ResponseWriter, r *http.Request, c request) {
	if _, err := p.tenants.Authorize(r.Context(), c.user, c.tenant.ID, tenant.Admin); err != nil {
		p.refuse(w, r, err)
		return
	}
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	v, base, ok := p.postedConfig(w, r, c, a)
	if !ok {
		return
	}
	p.applyForm(w, r, c, a, v, base)
}

// applyForm is the apply every way of changing the config shares: the form, a
// restore and a preset. It parses v.Form against what the server reported, asks
// the restart question, sends the match with its base version and records the
// version that was applied.
func (p *Portal) applyForm(w http.ResponseWriter, r *http.Request, c request, a store.Agent, v configView, base string) {
	v.Form.RulesPresent = v.Form.RulesPresent && v.RaceCap // an older hostd refuses them
	match, found := v.Form.Parse(v.catalog())
	if len(found) > 0 {
		v.addProblems(found)
		p.renderConfig(w, c, http.StatusUnprocessableEntity, v)
		return
	}
	if v.refuseAIWithoutLine(match) {
		p.renderConfig(w, c, http.StatusUnprocessableEntity, v)
		return
	}
	v.ConfirmAI = aiConfirmText(match.AI)
	if p.askRestart(w, r, c, a.ID, &v) {
		return
	}
	status := p.copyGameAILine(r.Context(), a.ID, match, &v)
	if status == http.StatusOK {
		status = p.applyMatch(r.Context(), a.ID, match, base, restartAllowed(r, v.State), &v)
	}
	if status == http.StatusOK {
		p.recordApplied(r.Context(), c, a.ID, match, base, v.Unchanged)
		result := "applied"
		if v.Unchanged {
			result = "unchanged"
		}
		http.Redirect(w, r, "/portal/servers"+tenantQuery(c.tenant.ID)+"&"+result+"=1", http.StatusSeeOther)
		return
	}
	p.renderConfig(w, c, status, v)
}

// askRestart asks the guard every restart shares, at apply time, and answers
// with the confirmation when one is needed: a server that started or gained
// players since the page was shown is asked again. It reports whether it did.
func (p *Portal) askRestart(w http.ResponseWriter, r *http.Request, c request, id string, v *configView) bool {
	confirmedPlayers, _ := strconv.Atoi(r.PostForm.Get("players"))
	need, players, known := p.servers.RestartCheck(id, confirmedPlayers, r.PostForm.Get("confirm") == "1")
	if need {
		v.Confirm, v.Warning, v.Players = true, applyWarning(players, known), players
		p.renderConfig(w, c, http.StatusOK, *v)
	}
	return need
}

// restartAllowed says whether hostd may restart the server for this apply: the
// person confirmed, or the guard cleared a server that is running. A server
// that was stopped when checked and has started since is refused by hostd,
// under its own lock.
func restartAllowed(r *http.Request, state string) bool {
	return r.PostForm.Get("confirm") == "1" || slices.Contains([]string{"Running", "Starting"}, state)
}

// postedConfig reads the posted form into a view. It answers and returns false
// when there is nothing to apply: a bad request, no form available, or the
// person went back to editing.
func (p *Portal) postedConfig(w http.ResponseWriter, r *http.Request, c request, a store.Agent) (configView, string, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxConfigForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return configView{}, "", false
	}
	base := r.PostForm.Get("version")
	if base == "" || len(base) > agent.MaxVersionBytes {
		http.Error(w, "bad request", http.StatusBadRequest)
		return configView{}, "", false
	}
	v := p.serverConfigView(r.Context(), c, a)
	if v.Off != "" {
		p.renderConfig(w, c, http.StatusConflict, v)
		return v, base, false
	}
	v.Form, v.Version = matchform.FromValues(r.PostForm), base
	if info, ok := p.servers.Config(a.ID); ok {
		v.Form.AIKeep = info.Match.AI // a form without the AI fieldset keeps the server's AI
	}
	v.label()
	if r.PostForm.Get("back") != "" {
		p.renderConfig(w, c, http.StatusOK, v)
		return v, base, false
	}
	return v, base, true
}

// applyMatch sends the match to hostd and turns the answer into the status to
// answer with, filling v with what the person must read when it is not 200.
func (p *Portal) applyMatch(ctx context.Context, id string, match servercfg.Match, base string, allow bool, v *configView) int {
	res, err := p.servers.ApplyIfVersion(ctx, id, match, base, allow)
	if err != nil {
		text, status := applyErrorNotice(err)
		v.Problems = append(v.Problems, text)
		return status
	}
	switch {
	case res.OK:
		v.Unchanged = res.Outcome == agent.OutcomeNoChange
		return http.StatusOK
	case slices.Contains(res.Problems, agent.RestartRefusedProblem):
		v.Problems = append(v.Problems, agent.RestartRefusedProblem+" Nothing was applied.")
		return http.StatusConflict
	case slices.Contains(res.Problems, agent.StaleProblem):
		v.Stale = true
		v.Problems = append(v.Problems, "Nothing was applied: the config changed on the host after you opened this page. Reload to see the current config, then make your change again.")
		return http.StatusConflict
	case len(res.Problems) > 0:
		v.Problems = append(v.Problems, "Nothing was applied. hostd refused this setup:")
		v.addHostProblems(res.Problems)
		return http.StatusUnprocessableEntity
	}
	v.Problems = append(v.Problems, "Refused: "+truncateNotice(res.Error))
	return http.StatusConflict
}

// applyErrorNotice says in a sentence why the channel could not carry an
// apply, and the status to answer with.
func applyErrorNotice(err error) (string, int) {
	for _, known := range []struct {
		target error
		text   string
		status int
	}{
		{agents.ErrNotConnected, "Not applied: the server is not connected.", http.StatusConflict},
		{agents.ErrOutcomeUnknown, "Sent, but no answer came back. It may have been applied; reload to see the server's config.", http.StatusBadGateway},
		{agents.ErrRevoked, "Refused: this server's credential was revoked.", http.StatusConflict},
		{agents.ErrBusy, "Busy: another command is still running. Try again in a moment.", http.StatusConflict},
		{agents.ErrBadMatch, "Refused: this setup is too large to send.", http.StatusUnprocessableEntity},
	} {
		if errors.Is(err, known.target) {
			return known.text, known.status
		}
	}
	return "Refused: the config could not be sent.", http.StatusBadGateway
}

// markRestarting shows "Restarting…" on a card while hostd restarts the server
// with a new config.
func (p *Portal) markRestarting(s *serverView, id string) {
	if p.restartingNow(id) {
		s.State, s.Tone = "Restarting…", "busy"
	}
}

// restartingNow reports whether hostd says it is restarting the server with a
// new config, which the card shows as "Restarting…" until it is Running.
func (p *Portal) restartingNow(id string) bool {
	if p.servers == nil {
		return false
	}
	info, ok := p.servers.Config(id)
	return ok && info.Last != nil && info.Last.Phase == phaseRestarting
}
