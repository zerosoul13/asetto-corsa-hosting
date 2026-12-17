package portal

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// Staged check statuses, as the servers API reports them.
const (
	checkPass  = "pass"
	checkFail  = "fail"
	checkRetry = "retry"
)

// maxNoticeRunes bounds the reason a refused command echoes back, so agent
// text cannot flood the page.
const maxNoticeRunes = 200

// serverCheck is one staged enrollment check: pass, fail or retry with a
// reason. A check never reports a pass the channel did not observe.
type serverCheck struct {
	Name   string
	Status string
	Reason string
}

// serverView is one server as the page and its fragments show it. State is
// only ever the state the agent channel observed: with no channel, or no
// report, it is Unknown.
type serverView struct {
	TenantID   int64
	ID         string
	Name       string
	State      string
	Tone       string
	Connected  bool
	LastSeen   string
	Checks     []serverCheck
	CanCommand bool
	Notice     string
	// Content is "343 cars · 50 tracks", or "Content not reported" when the
	// server never sent an inventory.
	Content         string
	ContentReported bool
	// LastSeenAgo is LastSeen as "2 min ago"; LastSeen keeps the ISO time for
	// the title attribute.
	LastSeenAgo string
	// Host is the machine the server runs on; Join is nil unless the server is
	// Running and reported join info.
	Host string
	Join *joinView
	// PlayersText is "3 / 18 players" while the server is Running and reported
	// a count; empty otherwise.
	PlayersText string
	// Roster is who is connected, while the server is Running and its hostd
	// lists them; nil otherwise, and the card shows the count alone.
	Roster *rosterView
	// Session is "Practice", "Qualifying" or "Race" while the server is
	// Running and reported which one it runs; empty otherwise. SessionOrder is
	// the match's sessions in order, such as Practice, Qualifying, Race, when
	// there is more than one and Session is among them.
	Session      string
	SessionOrder []string
	// AIText is "AI: Hard, 5 cars" while the match has AI opponents.
	AIText string
	// Confirm is set when a Stop was refused until it is confirmed.
	Confirm *confirmView
	// Race holds the race controls while the server is Running a race weekend
	// and its hostd offers them; nil otherwise.
	Race *raceControlsView
	// Live is the live controls part: the forms for owners and admins while
	// the server runs and hostd offers them, else why not, and the recent
	// live changes.
	Live *liveView
}

// confirmView is the confirmation step shown in place of an unconfirmed Stop,
// kick or ban.
type confirmView struct {
	Action  string // the URL path after the server's, to post again with confirm=1
	Label   string // the button text
	Warning string // "Stop now? 3 players will be dropped."
	Players int    // the count the warning names; posted back so a higher one asks again
	// Fields are posted back as they are: a kick's car slot and player name.
	Fields []confirmField
	// Danger marks a step that cannot be undone, such as a ban.
	Danger bool
}

// confirmField is one hidden field a confirmation posts back.
type confirmField struct {
	Name  string
	Value string
}

// serversView is the Servers page: the tenant's servers and whether this role
// may command them.
type serversView struct {
	CanCommand bool
	CanAdd     bool
	Added      bool
	Applied    bool
	Unchanged  bool
	List       []serverView
}

// serversView loads the tenant's servers with their live state. With no
// channel wired every server reads as Unknown and disconnected.
// full loads what only a whole page needs, such as the recent live changes;
// the status poll passes false.
func (p *Portal) serversView(r *http.Request, c request, full bool) (serversView, error) {
	rows, err := p.store.AgentsForTenant(r.Context(), c.tenant.ID)
	if err != nil {
		return serversView{}, err
	}
	v := serversView{CanCommand: atLeast(c.tenant.Role, tenant.Admin), CanAdd: canAddServer(c), Added: r.URL.Query().Get("added") == "1", Applied: r.URL.Query().Get("applied") == "1", Unchanged: r.URL.Query().Get("unchanged") == "1"}
	for _, a := range rows {
		v.List = append(v.List, p.serverView(r.Context(), a, v.CanCommand, "", full))
	}
	return v, nil
}

// serverView reads one stored agent's live state from the channel.
func (p *Portal) serverView(ctx context.Context, a store.Agent, canCommand bool, notice string, full bool) serverView {
	view := agents.View{State: agents.Unknown}
	connected := false
	var join *agents.JoinInfo
	if p.servers != nil {
		view = p.servers.View(a.ID)
		connected = p.servers.Connected(a.ID)
		if info, ok := p.servers.Join(a.ID); ok {
			join = &info
		}
	}
	if view.State == "" {
		view.State = agents.Unknown
	}
	s := serverView{
		TenantID: a.TenantID, ID: a.ID, Name: a.Name,
		State: view.State, Tone: stateTone(view.State), Connected: connected,
		Checks:     []serverCheck{connectedCheck(connected), readyCheck(view.State), reachableCheck(join)},
		CanCommand: canCommand, Notice: notice,
	}
	s.Content, s.ContentReported = p.contentSummary(a.ID)
	s.Host = a.Name
	s.AIText = p.aiCardText(a.ID)
	if !view.LastSeen.IsZero() {
		s.LastSeen = view.LastSeen.UTC().Format(time.RFC3339)
		s.LastSeenAgo = relativeTime(time.Now(), view.LastSeen)
	}
	p.markRestarting(&s, a.ID)
	if join != nil && view.State == "Running" {
		s.Join = newJoinView(a, *join)
	}
	if view.State == "Running" {
		s.PlayersText = p.playersText(a.ID)
		s.Roster = p.rosterView(a.ID, canCommand)
		p.sessionCard(&s)
		s.Race = p.raceControls(a.ID, canCommand)
	}
	s.Live = p.liveView(ctx, a, view.State, canCommand, full)
	return s
}

// playersText is the card's player count, or "" when none is known.
func (p *Portal) playersText(id string) string {
	if p.servers == nil {
		return ""
	}
	if pl, ok := p.servers.Players(id); ok {
		return formatPlayers(pl)
	}
	return ""
}

// formatPlayers is "3 / 18 players", or "1 / 18 player".
func formatPlayers(pl agents.Players) string {
	noun := " players"
	if pl.Online == 1 {
		noun = " player"
	}
	return strconv.Itoa(pl.Online) + " / " + strconv.Itoa(pl.Max) + noun
}

// dropWarning is the question a person must confirm before an action that
// ends the running game server: "Stop now? 3 players will be dropped." With an
// unknown count it says "Players may be connected": unknown is not zero. It is
// empty only for a known zero. Call it with what agents.Service.RestartCheck
// returned.
func dropWarning(verb string, players int, known bool) string {
	switch {
	case !known:
		return verb + " now? Players may be connected."
	case players <= 0:
		return ""
	case players == 1:
		return verb + " now? 1 player will be dropped."
	}
	return verb + " now? " + strconv.Itoa(players) + " players will be dropped."
}

// restartWarning is dropWarning for an action that restarts the server, such as
// applying a config change.
func restartWarning(players int, known bool) string {
	return dropWarning("Restart", players, known)
}

// applyWarning is dropWarning for applying a match config, which restarts the
// server: "Apply and restart now? 3 players will be dropped."
func applyWarning(players int, known bool) string {
	return dropWarning("Apply and restart", players, known)
}

// stopWarning is dropWarning for Stop.
func stopWarning(players int, known bool) string {
	return dropWarning("Stop", players, known)
}

// stateTone picks the status colour for a lifecycle state.
func stateTone(state string) string {
	switch state {
	case "Running":
		return "ok"
	case "Starting", "Stopping":
		return "busy"
	case "Failed":
		return "bad"
	case agents.Unknown:
		return "unknown"
	}
	return "idle"
}

func connectedCheck(connected bool) serverCheck {
	if connected {
		return serverCheck{Name: "connected", Status: checkPass, Reason: "the server is connected"}
	}
	return serverCheck{Name: "connected", Status: checkFail, Reason: "the server has not connected yet"}
}

func readyCheck(state string) serverCheck {
	switch state {
	case "Running":
		return serverCheck{Name: "ready", Status: checkPass, Reason: "the server is running"}
	case agents.Unknown:
		return serverCheck{Name: "ready", Status: checkRetry, Reason: "not reported over the channel yet"}
	}
	return serverCheck{Name: "ready", Status: checkRetry, Reason: "server is " + state}
}

// reachableCheck shows the reachability result hostd reported in its join
// info: a pass only when hostd said Reachable, a fail when it said the server
// cannot be reached, and a retry while nothing conclusive has been reported.
func reachableCheck(join *agents.JoinInfo) serverCheck {
	notReported := serverCheck{Name: "reachable", Status: checkRetry, Reason: "not reported over the channel yet"}
	if join == nil || join.Reach == nil {
		return notReported
	}
	switch join.Reach.State {
	case "Reachable":
		return serverCheck{Name: "reachable", Status: checkPass, Reason: "players on the tailnet can reach the server"}
	case "Unreachable", "Tailscale unavailable":
		return serverCheck{Name: "reachable", Status: checkFail, Reason: failedReason(join.Reach)}
	}
	return notReported
}

// failedReason says what hostd reported, naming the first check that failed.
func failedReason(r *agent.JoinReach) string {
	for _, c := range r.Checks {
		if c.State == agent.CheckFail {
			return truncateNotice(r.State + ": " + c.Name + " " + c.Detail)
		}
	}
	return r.State
}

// serversStatus is the polling fragment: the live status block of every server
// in the tenant. Each card's status region asks for it every five seconds and
// selects its own block out of the answer, so only status is re-rendered and no
// command or notice is lost. Any member may read it; it runs behind the same
// session and tenant checks as the page, so a non-member gets 404.
func (p *Portal) serversStatus(w http.ResponseWriter, r *http.Request, c request) {
	v, err := p.serversView(r, c, false)
	if err != nil {
		p.fail(w, "load servers", err)
		return
	}
	var buf bytes.Buffer
	for _, s := range v.List {
		if err := serversFragment.ExecuteTemplate(&buf, "server-status", s); err != nil {
			p.fail(w, "render server status", err)
			return
		}
	}
	writeHTML(w, http.StatusOK, buf.Bytes())
}

// tenantServer returns the agent named in the path only when it belongs to the
// current tenant. Anything else is 404: one tenant never reaches another's
// server.
func (p *Portal) tenantServer(w http.ResponseWriter, r *http.Request, c request) (store.Agent, bool) {
	a, err := p.store.AgentByID(r.Context(), r.PathValue("serverID"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return store.Agent{}, false
	case err != nil:
		p.fail(w, "read server", err)
		return store.Agent{}, false
	case a.TenantID != c.tenant.ID:
		http.NotFound(w, r)
		return store.Agent{}, false
	}
	return a, true
}

// commandServer sends Start or Stop to one of the tenant's servers. Owners and
// admins may; members are refused from the database role, never from the page.
func (p *Portal) commandServer(w http.ResponseWriter, r *http.Request, c request) {
	action, ok := commandAction(r.PathValue("action"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, err := p.tenants.Authorize(r.Context(), c.user, c.tenant.ID, tenant.Admin); err != nil {
		p.refuse(w, r, err)
		return
	}
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	if isRaceAction(action) {
		p.raceCommand(w, r, c, a, action)
		return
	}
	p.lifecycleCommand(w, r, c, a, action)
}

// lifecycleCommand sends Start, or Stop once the restart guard lets it.
func (p *Portal) lifecycleCommand(w http.ResponseWriter, r *http.Request, c request, a store.Agent, action string) {
	if action == agent.ActionStop {
		if confirm := p.stopConfirmation(r, a.ID); confirm != nil {
			p.answerCommandView(w, r, c, a, func(v *serverView) { v.Confirm = confirm })
			return
		}
	}
	p.answerCommand(w, r, c, a, p.sendCommand(r.Context(), a.ID, action))
}

// stopConfirmation is the confirmation a Stop needs before it may run, or nil
// when it may go ahead. The decision is agents.Service.RestartCheck's, so the
// check does not rely on the page. The confirm form carries the count it showed
// (players); if more players are connected now, it asks again with the new count.
func (p *Portal) stopConfirmation(r *http.Request, id string) *confirmView {
	if p.servers == nil {
		return nil
	}
	shown, _ := strconv.Atoi(r.PostFormValue("players")) // absent or garbage counts as 0: the strictest
	need, players, known := p.servers.RestartCheck(id, shown, r.PostFormValue("confirm") == "1")
	if !need {
		return nil
	}
	return &confirmView{Action: "stop", Label: "Stop now", Warning: stopWarning(players, known), Players: players}
}

// answerCommand shows the result: the server's card alone for htmx, which
// swaps it in, and the whole Servers page for a plain form post.
func (p *Portal) answerCommand(w http.ResponseWriter, r *http.Request, c request, a store.Agent, notice string) {
	p.answerCommandView(w, r, c, a, func(v *serverView) { v.Notice = notice })
}

// answerCommandView is answerCommand with the card adjusted by edit.
func (p *Portal) answerCommandView(w http.ResponseWriter, r *http.Request, c request, a store.Agent, edit func(*serverView)) {
	if isHTMX(r) {
		var buf bytes.Buffer
		view := p.serverView(r.Context(), a, true, "", true)
		edit(&view)
		if err := serversFragment.ExecuteTemplate(&buf, "server-card", view); err != nil {
			p.fail(w, "render server card", err)
			return
		}
		writeHTML(w, http.StatusOK, buf.Bytes())
		return
	}
	v, err := p.serversView(r, c, true)
	if err != nil {
		p.fail(w, "load servers", err)
		return
	}
	for i := range v.List {
		if v.List[i].ID == a.ID {
			edit(&v.List[i])
		}
	}
	view := newPageView(c, "servers", titleFor("servers"))
	view.Servers = v
	p.render(w, http.StatusOK, "servers", view)
}

// commandAction maps a URL segment to the protocol action it carries.
func commandAction(raw string) (string, bool) {
	switch raw {
	case "start":
		return agent.ActionStart, true
	case "stop":
		return agent.ActionStop, true
	case raceNowSegment:
		return agent.ActionRaceNow, true
	case practiceSegment:
		return agent.ActionPractice, true
	}
	return "", false
}

// sendCommand sends the action and turns the channel's answer into one honest
// sentence. Without a channel there is nobody to command.
func (p *Portal) sendCommand(ctx context.Context, id, action string) string {
	if p.servers == nil {
		return commandNotice(action, agents.Result{}, agents.ErrNotConnected)
	}
	res, err := p.servers.Send(ctx, id, action)
	return commandNotice(action, res, err)
}

// commandNotice is what a person reads after Start or Stop. Nothing here claims
// the server is Running: the status only ever comes from the observed state.
func commandNotice(action string, res agents.Result, err error) string {
	switch {
	case errors.Is(err, agents.ErrNotConnected):
		return "Not sent: the server is not connected."
	case errors.Is(err, agents.ErrOutcomeUnknown):
		return "Sent, but no answer came back. It may have run; check the status."
	case errors.Is(err, agents.ErrRevoked):
		return "Refused: this server's credential was revoked."
	case errors.Is(err, agents.ErrBusy):
		return "Busy: another command is still running."
	case err != nil:
		return "Refused: the command could not be sent."
	case !res.OK:
		return "Refused: " + truncateNotice(res.Error)
	}
	return actionLabel(action) + " sent: " + res.Outcome
}

// truncateNotice bounds an agent-supplied reason so it cannot flood the page.
func truncateNotice(s string) string {
	if s == "" {
		return "no reason given"
	}
	runes := []rune(s)
	if len(runes) > maxNoticeRunes {
		return string(runes[:maxNoticeRunes]) + "…"
	}
	return s
}

func actionLabel(action string) string {
	if action == agent.ActionStop {
		return "Stop"
	}
	return "Start"
}
