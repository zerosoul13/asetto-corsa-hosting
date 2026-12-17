package portal

import (
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// rosterView is who is on a running server, for every member of the
// workspace. Names and cars are the game server's untrusted text, cleaned and
// cut by agent.Roster.Cleaned; the template escapes them. Steam IDs are never
// part of it.
type rosterView struct {
	Players []agent.Player
	// CanKick and CanBan are set for owners and admins while the server's
	// hostd runs that command.
	CanKick bool
	CanBan  bool
}

// rosterView is the player list of a Running server, or nil when it is
// unknown, as from a hostd that predates the list: the card then shows the
// count alone, as before.
func (p *Portal) rosterView(id string, canCommand bool) *rosterView {
	if p.servers == nil {
		return nil
	}
	roster, ok := p.servers.Roster(id)
	if !ok {
		return nil
	}
	v := &rosterView{Players: roster.Players}
	if cfg, ok := p.reportedConfig(id); ok && cfg.Live != nil && canCommand {
		v.CanKick, v.CanBan = cfg.Live.Offers(agent.LiveKick), cfg.Live.Offers(agent.LiveBan)
	}
	return v
}

// livePlayerCommand kicks or bans one player of a running server; the caller
// has checked the role and the server. The first post asks for a
// confirmation that names the player, from the server's own list; only a
// post with confirm=1, the same slot and the same name, is sent. appd checks
// the list again before sending and hostd reads the list from the server
// right before running it, so a slot that changed hands is never kicked.
// Every confirmed attempt is recorded with its result.
func (p *Portal) livePlayerCommand(w http.ResponseWriter, r *http.Request, c request, a store.Agent, command string) {
	slot, err := strconv.Atoi(r.PostFormValue("slot"))
	name := r.PostFormValue("name")
	cmd := agent.LiveCommand{Command: command, Slot: &slot, Name: name}
	confirmed := r.PostFormValue("confirm") == "1"
	player, listed := p.listedPlayer(a.ID, slot)
	var notice string
	switch {
	case err != nil || slot < 0 || slot > agent.MaxPlayerSlot || name == "":
		p.answerCommand(w, r, c, a, "Not sent: choose a player from the list.")
		return
	case !listed || player.Name != name:
		notice = playerChanged(cmd)
	case !p.offersLive(a.ID, command):
		notice = "Not sent: this server's hostd does not offer " + command + "."
	case !confirmed:
		p.answerCommandView(w, r, c, a, func(v *serverView) { v.Confirm = playerConfirmation(cmd, player) })
		return
	}
	if !confirmed {
		p.answerCommand(w, r, c, a, notice) // nothing was asked for yet: nothing to record
		return
	}
	outcome := store.LiveRefused
	if notice == "" {
		outcome, notice = p.sendLive(r.Context(), a.ID, cmd)
	}
	p.recordLive(r.Context(), c, a, command, playerArgs(cmd), outcome, notice)
	p.answerCommand(w, r, c, a, notice)
}

// listedPlayer is the player the server last listed in slot.
func (p *Portal) listedPlayer(id string, slot int) (agent.Player, bool) {
	if p.servers == nil {
		return agent.Player{}, false
	}
	roster, ok := p.servers.Roster(id)
	if !ok {
		return agent.Player{}, false
	}
	return roster.Player(slot)
}

// offersLive reports whether the server's hostd last reported that it runs
// command.
func (p *Portal) offersLive(id, command string) bool {
	cfg, ok := p.reportedConfig(id)
	return ok && cfg.Live != nil && cfg.Live.Offers(command)
}

// playerConfirmation is the step shown before a kick or ban: it names the
// player and their car, and a ban says it cannot be undone from here.
func playerConfirmation(cmd agent.LiveCommand, player agent.Player) *confirmView {
	who := player.Name
	if player.Car != "" {
		who += " (" + player.Car + ")"
	}
	v := &confirmView{
		Action: "live/" + cmd.Command,
		Fields: []confirmField{{Name: "slot", Value: strconv.Itoa(player.Slot)}, {Name: "name", Value: player.Name}},
	}
	if cmd.Command == agent.LiveBan {
		v.Label, v.Danger = "Ban "+player.Name+" permanently", true
		v.Warning = "Ban " + who + " permanently? They are disconnected and can never join this server again. " +
			"AssettoServer 0.0.54 has no unban: neither the portal nor RCON can undo it, only editing the server's blacklist on the host."
		return v
	}
	v.Label = "Kick " + player.Name
	v.Warning = "Kick " + who + " off the server now?"
	return v
}

// playerArgs is a kick or ban as its audit record shows it: the player's name
// and car slot, never a Steam ID.
func playerArgs(cmd agent.LiveCommand) string {
	return cmd.Name + " (car slot " + strconv.Itoa(*cmd.Slot) + ")"
}

// playerChanged is the notice of a kick or ban whose slot no longer holds the
// player named.
func playerChanged(cmd agent.LiveCommand) string {
	return "Not sent: " + cmd.Name + " is no longer in car slot " + strconv.Itoa(*cmd.Slot) + "; the player list changed."
}

// playerDone is the notice of a kick or ban the server confirmed.
func playerDone(cmd agent.LiveCommand) string {
	if cmd.Command == agent.LiveBan {
		return cmd.Name + " was banned."
	}
	return cmd.Name + " was kicked."
}
