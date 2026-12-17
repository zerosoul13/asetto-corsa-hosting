package agents

import (
	"slices"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// maxPlayerSlots bounds a reported count; a larger value is not believed.
const maxPlayerSlots = 10000

// PlayersGrace is how long the last count above zero keeps guarding a restart
// after the count goes unknown while the server is still Running. A flaky
// /INFO must not turn "3 players" into "nobody".
const PlayersGrace = 30 * time.Second

// Players is how many people are connected to a running server and how many
// slots it has, as its hostd last reported.
type Players struct {
	Online int
	Max    int
}

// seenPlayers is a count above zero and when it was reported.
type seenPlayers struct {
	Players
	at time.Time
}

// plausible reports whether a count can be true: in range, and no more
// players than slots. An implausible count is treated as unknown, not clamped.
func (p Players) plausible() bool {
	inRange := func(n int) bool { return n >= 0 && n <= maxPlayerSlots }
	return inRange(p.Online) && inRange(p.Max) && p.Online <= p.Max
}

// acceptPlayers keeps the count a status frame carries. A status frame without
// one, or with an implausible one, makes the count unknown: hostd sends the
// counts with every status it sends while Running, so absence means "unknown",
// not "unchanged". Leaving Running drops it (see touch). The last count above
// zero is remembered for PlayersGrace so the restart guard can use it.
func (s *session) acceptPlayers(f agent.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.players, s.roster = nil, nil
	if s.state == "Running" && f.Roster != nil {
		cleaned := f.Roster.Cleaned() // hostd cleaned it; appd does not rely on that
		s.roster = &cleaned
	}
	if s.state != "Running" || f.Players == nil || f.MaxPlayers == nil {
		return
	}
	got := Players{Online: *f.Players, Max: *f.MaxPlayers}
	if !got.plausible() {
		return
	}
	s.players = &got
	if got.Online > 0 {
		s.lastPos = &seenPlayers{Players: got, at: s.svc.opt.Now()}
	} else {
		s.lastPos = nil // a known zero is authoritative
	}
}

// Players returns the player count the VM last reported while its server is
// Running, and false when it never has, the server is in any other state, the
// VM is not connected or its heartbeats stopped. It is for display; a
// restart is decided by RestartCheck, which does not treat unknown as zero.
func (s *Service) Players(id string) (Players, bool) {
	sess := s.session(id)
	if sess == nil {
		return Players{}, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.players == nil || !s.live(sess) {
		return Players{}, false
	}
	return *sess.players, true
}

// Roster returns the players the VM last listed while its server is Running,
// names cleaned and bounded, and false when it never has, the server is in
// any other state, the VM is not connected, its heartbeats stopped, or its
// hostd predates the list. Like the count, an absent list is unknown.
func (s *Service) Roster(id string) (agent.Roster, bool) {
	sess := s.session(id)
	if sess == nil {
		return agent.Roster{}, false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.roster == nil || !s.live(sess) {
		return agent.Roster{}, false
	}
	return agent.Roster{Players: slices.Clone(sess.roster.Players)}, true
}

func (s *Service) session(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// live reports whether the session's Running state is fresh. sess.mu is held.
func (s *Service) live(sess *session) bool {
	return sess.state == "Running" && s.opt.Now().Sub(sess.seen) <= s.opt.StaleAfter
}

// RestartCheck is the one decision every path that would end or restart a
// running game server (Stop from the portal, a config apply that restarts)
// must ask before it sends the command. It fails safe: an unknown player
// count is not zero.
//
// confirmed says the person already confirmed, and confirmedPlayers is the
// count the confirmation showed them. players and known describe what to
// warn about, for restartWarning or stopWarning:
//
//   - needConfirm false: go ahead (a fresh Stopped, Failed or Stopping state, a
//     known count of zero, or confirmed at a count no lower than the one now
//     guarded). Every other case, including no session, a stale heartbeat, an
//     empty or Unknown state and Starting, asks.
//   - needConfirm true, known true: "N players will be dropped". Also returned
//     when the count was seen above zero within PlayersGrace and is unknown now,
//     and when a confirmation is stale because more players joined since.
//   - needConfirm true, known false: "Players may be connected": the count has
//     been unknown past PlayersGrace.
func (s *Service) RestartCheck(id string, confirmedPlayers int, confirmed bool) (needConfirm bool, players int, known bool) {
	sess := s.session(id)
	if sess == nil {
		return !confirmed, 0, false // not connected: nobody can say the server is idle
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	fresh := s.opt.Now().Sub(sess.seen) <= s.opt.StaleAfter
	if fresh && idleState(sess.state) {
		return false, 0, false
	}
	// Running, Starting, no state yet (right after a reconnect), an unrecognised
	// state, or a heartbeat gone stale: players may be connected.
	players, known = guardedCount(sess, s.opt.Now(), fresh)
	switch {
	case known && players == 0:
		return false, 0, true
	case !known:
		return !confirmed, 0, false
	}
	return !confirmed || players > confirmedPlayers, players, true
}

// idleState reports whether a lifecycle state means the game server is not
// running and not starting, so nobody can be dropped.
func idleState(state string) bool {
	return state == "Stopped" || state == "Failed" || state == "Stopping"
}

// guardedCount is the count a restart must respect: the current one, else the
// last one above zero while it is within PlayersGrace. known is false when
// neither exists. sess.mu is held.
func guardedCount(sess *session, now time.Time, fresh bool) (players int, known bool) {
	if sess.players != nil {
		// A zero from a silent hostd proves nothing.
		return sess.players.Online, fresh || sess.players.Online > 0
	}
	if sess.lastPos != nil && now.Sub(sess.lastPos.at) <= PlayersGrace {
		return sess.lastPos.Online, true
	}
	return 0, false
}
