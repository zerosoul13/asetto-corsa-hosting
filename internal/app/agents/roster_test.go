package agents_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func (r *rig) roster() (agent.Roster, bool) { return r.svc.Roster(r.id) }

func (p *rawPeer) statusWithRoster(t *testing.T, state string, roster *agent.Roster) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeStatus, State: state, Players: intPtr(len(roster.Players)), MaxPlayers: intPtr(18), Roster: roster})
}

func intPtr(n int) *int { return &n }

func TestTheRosterFollowsTheStatusFramesAndIsCleanedAgain(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.statusWithRoster(t, "Running", &agent.Roster{Players: []agent.Player{{Slot: 0, Name: "Alice", Car: "mx5"}, {Slot: 2, Name: "Bob\u202e\u200b", Car: "gt86"}}})
	eventually(t, "roster", func() bool { got, ok := r.roster(); return ok && len(got.Players) == 2 })
	got, _ := r.roster()
	if got.Players[1] != (agent.Player{Slot: 2, Name: "Bob", Car: "gt86"}) {
		t.Fatalf("roster = %+v, want hostd's text cleaned again", got)
	}

	// One leaves: the next status lists only Alice.
	p.statusWithRoster(t, "Running", &agent.Roster{Players: got.Players[:1]})
	eventually(t, "one left", func() bool { now, ok := r.roster(); return ok && len(now.Players) == 1 })

	// A status without a list (an older hostd, or an unknown list) forgets it.
	p.status(t, "Running")
	eventually(t, "unknown", func() bool { _, ok := r.roster(); return !ok })

	p.statusWithRoster(t, "Running", &agent.Roster{Players: got.Players})
	eventually(t, "known again", func() bool { _, ok := r.roster(); return ok })
	p.status(t, "Stopped")
	eventually(t, "stopped", func() bool { _, ok := r.roster(); return !ok })
}

func TestAnOversizedRosterDropsTheFrame(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.raw(t, `{"type":"status","state":"Running","roster":{"players":[{"slot":1,"name":"`+strings.Repeat("a", 1000)+`"}]}}`)
	p.alive(t)
	if _, ok := r.roster(); ok {
		t.Fatal("an oversized list was kept")
	}
}

func TestKickIsRefusedUnlessTheListHasThatPlayerInThatSlot(t *testing.T) {
	two := 2
	for _, c := range []struct {
		name   string
		roster *agent.Roster
		cmd    agent.LiveCommand
	}{
		{"no list", nil, agent.LiveCommand{Command: agent.LiveKick, Slot: &two, Name: "Bob"}},
		{"slot empty", &agent.Roster{Players: []agent.Player{{Slot: 0, Name: "Bob"}}}, agent.LiveCommand{Command: agent.LiveKick, Slot: &two, Name: "Bob"}},
		{"slot changed hands", &agent.Roster{Players: []agent.Player{{Slot: 2, Name: "Carol"}}}, agent.LiveCommand{Command: agent.LiveKick, Slot: &two, Name: "Bob"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			p.config(t, liveConfig())
			eventually(t, "config", r.hasConfig())
			if c.roster != nil {
				p.statusWithRoster(t, "Running", c.roster)
				eventually(t, "roster", func() bool { _, ok := r.roster(); return ok })
			} else {
				p.status(t, "Running")
				eventually(t, "running", func() bool { return r.svc.View(r.id).State == "Running" })
			}
			if _, err := r.svc.LiveCommand(t.Context(), r.id, c.cmd); !errors.Is(err, agents.ErrPlayerChanged) {
				t.Fatalf("err = %v, want ErrPlayerChanged", err)
			}
		})
	}
}

func TestKickIsSentWithTheSlotAndTheConfirmedName(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.config(t, liveConfig())
	eventually(t, "config", r.hasConfig())
	p.statusWithRoster(t, "Running", &agent.Roster{Players: []agent.Player{{Slot: 2, Name: "Bob"}}})
	eventually(t, "roster", func() bool { _, ok := r.roster(); return ok })
	two := 2
	done := make(chan error, 1)
	go func() {
		_, err := r.svc.LiveCommand(t.Context(), r.id, agent.LiveCommand{Command: agent.LiveKick, Slot: &two, Name: "Bob"})
		done <- err
	}()
	f := p.nextCommand(t)
	if f.Live == nil || f.Live.Command != "kick" || f.Live.Slot == nil || *f.Live.Slot != 2 || f.Live.Name != "Bob" {
		t.Fatalf("frame = %+v", f.Live)
	}
	p.send(t, agent.Frame{Type: agent.TypeResult, ID: f.ID, OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Player kicked."})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestABanIsNeverSent(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := liveConfig()
	c.Live.Commands = append(c.Live.Commands, "ban") // a hostd claiming it runs ban
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	p.statusWithRoster(t, "Running", &agent.Roster{Players: []agent.Player{{Slot: 2, Name: "Bob"}}})
	eventually(t, "roster", func() bool { _, ok := r.roster(); return ok })
	two := 2
	if _, err := r.svc.LiveCommand(t.Context(), r.id, agent.LiveCommand{Command: "ban", Slot: &two, Name: "Bob"}); !errors.Is(err, agents.ErrBadAction) {
		t.Fatalf("ban err = %v, want ErrBadAction", err)
	}
}
