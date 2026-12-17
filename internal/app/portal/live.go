package portal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
)

// liveRecentLimit is how many live actions a server card lists.
const liveRecentLimit = 10

// liveCommands maps the URL segment of a live control to its command.
var liveCommands = map[string]string{
	"time":    agent.LiveSetTime,
	"weather": agent.LiveSetWeather,
	"say":     agent.LiveSay,
	"kick":    agent.LiveKick,
	"ban":     agent.LiveBan,
}

// Why a card shows no live controls.
const (
	liveNotRunning  = "Live controls work while the server is running."
	liveNoConfig    = "Live controls are not available: the server has not reported its setup yet."
	liveOldHostd    = agents.OldHostdLiveReason
	liveOldHostdFix = " Start hostd with -live-controls to offer them."
	liveOlderHostd  = "Live controls need a newer hostd: update hostd to change the time, the weather and chat from the portal."
)

// liveView is the live controls part of a server card. Members see what the
// server offers and the recent live changes, never the forms.
type liveView struct {
	Controls liveControlsView
	// Recent is loaded only for a whole card or page, never for the status
	// poll.
	Recent []liveActionView
}

// liveControlsView is the part of the live controls that follows the server's
// state: the forms, or why there are none. It needs no database read, so the
// card polls it, and it is re-rendered only when Key changes.
type liveControlsView struct {
	TenantID int64
	ID       string
	// Offered is set while the server runs and its hostd runs live commands;
	// Off says why not otherwise.
	Offered bool
	Off     string
	// CanControl is set for owners and admins.
	CanControl bool
	CanTime    bool
	CanWeather bool
	CanSay     bool
	Weathers   []agent.LiveWeather
	MaxSay     int
	// Key changes whenever anything above does; the poll sends it back and
	// gets 204 No Content while it still matches, so what a person is typing
	// is not wiped every few seconds.
	Key string
}

// liveActionView is one recorded live action as the card lists it.
type liveActionView struct {
	When    string // "2 min ago"
	WhenISO string
	Who     string
	Action  string // "Time", "Weather" or "Broadcast"
	Args    string
	Outcome string // store.LiveConfirmed, LiveAnswered or LiveRefused
	Result  string
}

// liveView is the card's live controls for server a. full loads the recent
// live changes too, for a whole card or page; the status poll passes false.
func (p *Portal) liveView(ctx context.Context, a store.Agent, state string, canCommand, full bool) *liveView {
	v := &liveView{Controls: p.liveControls(a, state, canCommand)}
	if full {
		v.Recent = p.recentLive(ctx, a)
	}
	return v
}

// liveControls is what the server offers now, for this person.
func (p *Portal) liveControls(a store.Agent, state string, canCommand bool) liveControlsView {
	v := liveControlsView{TenantID: a.TenantID, ID: a.ID, CanControl: canCommand, MaxSay: rcon.MaxSayLen}
	cfg, ok := p.reportedConfig(a.ID)
	switch {
	case state != "Running":
		v.Off = liveNotRunning
	case !ok:
		v.Off = liveNoConfig
	case cfg.Live == nil:
		v.Off = liveOldHostd
		if canCommand {
			v.Off += liveOldHostdFix
		}
	case !cfg.Live.Available:
		v.Off = truncateNotice(cfg.Live.Reason)
	case len(cfg.Live.Commands) == 0:
		v.Off = liveOlderHostd
	default:
		l := *cfg.Live
		v.Offered, v.Weathers = true, l.Weathers
		v.CanTime, v.CanSay = l.Offers(agent.LiveSetTime), l.Offers(agent.LiveSay)
		v.CanWeather = l.Offers(agent.LiveSetWeather) && len(l.Weathers) > 0
	}
	v.Key = v.key()
	return v
}

// key is a short digest of everything the controls show.
func (v liveControlsView) key() string {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%t|%s|%t|%t|%t|%t|%v", v.Offered, v.Off, v.CanControl, v.CanTime, v.CanWeather, v.CanSay, v.Weathers)
	return strconv.FormatUint(h.Sum64(), 36)
}

// liveControlsFragment answers the card's poll of its live controls: 204 No
// Content while they are as the card shows them (have), else the new block.
// Any member may read it: members get the block without forms.
func (p *Portal) liveControlsFragment(w http.ResponseWriter, r *http.Request, c request) {
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	state := agents.Unknown
	if p.servers != nil {
		state = p.servers.View(a.ID).State
	}
	v := p.liveControls(a, state, atLeast(c.tenant.Role, tenant.Admin))
	if r.URL.Query().Get("have") == v.Key {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var buf bytes.Buffer
	if err := serversFragment.ExecuteTemplate(&buf, "live-controls", v); err != nil {
		p.fail(w, "render live controls", err)
		return
	}
	writeHTML(w, http.StatusOK, buf.Bytes())
}

// recentLive is the server's latest live actions; a store error shows none.
func (p *Portal) recentLive(ctx context.Context, a store.Agent) []liveActionView {
	rows, err := p.store.RecentLiveActions(ctx, a.TenantID, a.ID, liveRecentLimit)
	if err != nil {
		p.log.Warn("list live actions", "server", a.ID, "error", err)
		return nil
	}
	now := time.Now()
	out := make([]liveActionView, 0, len(rows))
	for _, r := range rows {
		out = append(out, liveActionView{
			When: relativeTime(now, r.CreatedAt), WhenISO: r.CreatedAt.UTC().Format(time.RFC3339),
			Who: r.ActorName, Action: liveLabel(r.Action), Args: r.Args, Outcome: r.Outcome, Result: r.Result,
		})
	}
	return out
}

// liveLabel names a live command for people.
func liveLabel(command string) string {
	switch command {
	case agent.LiveSetTime:
		return "Time"
	case agent.LiveSetWeather:
		return "Weather"
	case agent.LiveKick:
		return "Kick"
	case agent.LiveBan:
		return "Ban"
	}
	return "Broadcast"
}

// liveCommand runs one live control on one of the tenant's servers: a time,
// a weather or a broadcast. Owners and admins may; members are refused from
// the database role, never from the page. Every attempt by someone allowed is
// recorded with its result, which the card then shows.
func (p *Portal) liveCommand(w http.ResponseWriter, r *http.Request, c request) {
	command, ok := liveCommands[r.PathValue("command")]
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
	if command == agent.LiveKick || command == agent.LiveBan {
		p.livePlayerCommand(w, r, c, a, command)
		return
	}
	cmd, args, notice := p.liveFromForm(r, a.ID, command)
	outcome := store.LiveRefused
	if notice == "" {
		outcome, notice = p.sendLive(r.Context(), a.ID, cmd)
	}
	p.recordLive(r.Context(), c, a, command, args, outcome, notice)
	p.answerCommand(w, r, c, a, notice)
}

// liveFromForm reads the live command from the form and checks it the way
// hostd will. It returns the command, its arguments as recorded, and a notice
// when it must not be sent.
func (p *Portal) liveFromForm(r *http.Request, id, command string) (agent.LiveCommand, string, string) {
	cmd := agent.LiveCommand{Command: command}
	var args string
	switch command {
	case agent.LiveSetTime:
		cmd.Time = strings.TrimSpace(r.PostFormValue("time"))
		args = cmd.Time
	case agent.LiveSetWeather:
		raw := strings.TrimSpace(r.PostFormValue("weather"))
		args = raw
		n, err := strconv.Atoi(raw)
		if err != nil {
			return cmd, args, "Not sent: choose one of the server's weathers."
		}
		cmd.Weather = &n
		w, known := p.liveWeather(id, n)
		if !known {
			return cmd, args, "Not sent: weather " + strconv.Itoa(n) + " is not one of the server's weathers."
		}
		args = strconv.Itoa(n) + " (" + w.Name + ")"
	case agent.LiveSay:
		cmd.Text = r.PostFormValue("text")
		args = strings.TrimSpace(cmd.Text)
	}
	if _, err := cmd.RCON(); err != nil {
		return cmd, args, "Not sent: " + liveProblem(err)
	}
	return cmd, args, ""
}

// liveWeather is the weather with id among those the server reported.
func (p *Portal) liveWeather(id string, n int) (agent.LiveWeather, bool) {
	cfg, ok := p.reportedConfig(id)
	if !ok || cfg.Live == nil {
		return agent.LiveWeather{}, false
	}
	return cfg.Live.Weather(n)
}

// liveProblem is why a live command is invalid, as a sentence for people.
func liveProblem(err error) string {
	msg := err.Error()
	for _, prefix := range []string{agent.ErrLiveCommand.Error() + ": ", rcon.ErrInvalidArgument.Error() + ": "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return msg + "."
}

// sendLive sends a checked live command once the server runs and offers live
// controls, and says how it went, with the server's reply. The outcome is
// store.LiveConfirmed only when the reply is AssettoServer's own success
// text; any other answer is LiveAnswered, and a refusal or an error reply is
// LiveRefused.
func (p *Portal) sendLive(ctx context.Context, id string, cmd agent.LiveCommand) (string, string) {
	if p.servers == nil {
		return store.LiveRefused, "Not sent: the server is not connected."
	}
	if p.servers.View(id).State != "Running" {
		return store.LiveRefused, "Not sent: the server is not running."
	}
	res, err := p.servers.LiveCommand(ctx, id, cmd)
	switch {
	case errors.Is(err, agents.ErrLiveOff):
		return store.LiveRefused, "Not sent: this server's hostd does not offer live controls."
	case errors.Is(err, agents.ErrBadAction):
		return store.LiveRefused, "Not sent: the server's hostd would refuse this command."
	case errors.Is(err, agents.ErrPlayerChanged):
		return store.LiveRefused, playerChanged(cmd)
	case err != nil || !res.OK:
		return store.LiveRefused, commandNotice(agent.ActionLive, res, err)
	}
	reply := strings.TrimSpace(res.Reply)
	switch agent.LiveVerdict(cmd.Command, reply) {
	case agent.LiveConfirmed:
		if cmd.Slot != nil {
			return store.LiveConfirmed, playerDone(cmd)
		}
		return store.LiveConfirmed, truncateNotice(reply)
	case agent.LiveRejected:
		return store.LiveRefused, "Refused: " + truncateNotice(reply)
	}
	return store.LiveAnswered, liveAnswered(cmd, reply)
}

// liveAnswered is the notice for a live command the server answered without
// confirming it. It quotes the reply and never claims the change was made.
func liveAnswered(cmd agent.LiveCommand, reply string) string {
	switch {
	case reply != "":
		return "The server answered: " + truncateNotice(reply)
	case cmd.Command == agent.LiveSay:
		return "Broadcast sent. Players see it in chat as CONSOLE: " + strings.TrimSpace(cmd.Text)
	case cmd.Slot != nil:
		return "Sent. The server gave no reply, so the " + cmd.Command + " of " + cmd.Name + " is not confirmed."
	}
	return "Sent. The server gave no reply, so the change is not confirmed."
}

// recordLive appends the audit record of one live action. A failure to
// record is logged; the command has already gone.
func (p *Portal) recordLive(ctx context.Context, c request, a store.Agent, command, args, outcome, result string) {
	_, err := p.store.RecordLiveAction(ctx, store.LiveAction{
		AgentID: a.ID, TenantID: a.TenantID, ActorID: c.user.ID, ActorName: actorName(c.user),
		Action: command, Args: args, Outcome: outcome, Result: result, CreatedAt: time.Now(),
	})
	if err != nil {
		p.log.Error("record live action", "server", a.ID, "action", command, "error", err)
	}
}

// actorName is how an audit record names a user.
func actorName(u store.User) string {
	for _, s := range []string{u.Name, u.Email, u.Subject} {
		if s != "" {
			return s
		}
	}
	return "user " + strconv.FormatInt(u.ID, 10)
}
