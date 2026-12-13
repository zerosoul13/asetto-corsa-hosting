package agents_test

import (
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func intp(n int) *int { return &n }

func (p *rawPeer) running(t *testing.T, online, slots *int) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeStatus, State: "Running", Players: online, MaxPlayers: slots})
}

func (r *rig) players() (agents.Players, bool) { return r.svc.Players(r.id) }

func TestPlayersAreKeptWhileRunningAndTheLatestWins(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(3), intp(18))
	eventually(t, "count", func() bool { got, ok := r.players(); return ok && got == agents.Players{Online: 3, Max: 18} })
	p.running(t, intp(0), intp(18))
	eventually(t, "zero is a count, not unknown", func() bool { got, ok := r.players(); return ok && got.Online == 0 })
}

func TestPlayersAreDroppedWhenTheServerStopsOrTheCountGoesMissing(t *testing.T) {
	for _, state := range []string{"Stopped", "Starting", "Stopping", "Failed", "bogus"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			p.running(t, intp(2), intp(10))
			eventually(t, "count", func() bool { _, ok := r.players(); return ok })
			p.status(t, state)
			eventually(t, "dropped", func() bool { _, ok := r.players(); return !ok })
			p.running(t, nil, nil)
			p.alive(t)
			if _, ok := r.players(); ok {
				t.Fatal("a dropped count came back without a new report")
			}
		})
	}
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(2), intp(10))
	eventually(t, "count", func() bool { _, ok := r.players(); return ok })
	p.running(t, nil, nil) // hostd lost /INFO: the count is unknown, not unchanged
	eventually(t, "unknown", func() bool { _, ok := r.players(); return !ok })
}

func TestPlayersImplausibleCountsAreIgnored(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(-1), intp(10))
	p.alive(t)
	p.running(t, intp(5), intp(99999999))
	p.alive(t)
	p.running(t, intp(12), intp(10)) // more players than slots: unknown, not clamped
	p.alive(t)
	if _, ok := r.players(); ok {
		t.Fatal("an implausible count was believed")
	}
}

func TestPlayersAreDroppedOnDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(4), intp(10))
	eventually(t, "count", func() bool { _, ok := r.players(); return ok })
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	if _, ok := r.players(); ok {
		t.Fatal("count survived the disconnect")
	}
	p2 := r.peer(t)
	p2.running(t, nil, nil)
	p2.alive(t)
	if _, ok := r.players(); ok {
		t.Fatal("a reconnect inherited the old count")
	}
}

func TestStatusFrameFromAnOlderHostdWithoutCountsStillWorks(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.status(t, "Running")
	eventually(t, "Running", r.viewIs("Running"))
	if _, ok := r.players(); ok {
		t.Fatal("no count was reported but one is shown")
	}
}

func (r *rig) check(confirmedPlayers int, confirmed bool) (bool, int, bool) {
	return r.svc.RestartCheck(r.id, confirmedPlayers, confirmed)
}

func TestRestartCheckKnownCounts(t *testing.T) {
	r := newRig(t, agents.Options{})
	if need, _, known := r.check(0, false); !need || known {
		t.Fatal("a server with no session must ask: unknown is not idle")
	}
	p := r.peer(t)
	p.status(t, "Stopped")
	p.alive(t)
	for _, state := range []string{"Stopped", "Failed", "Stopping"} {
		p.status(t, state)
		eventually(t, state, r.viewIs(state))
		if need, _, _ := r.check(0, false); need {
			t.Fatalf("a fresh %s server needs no confirmation", state)
		}
	}
	p.running(t, intp(0), intp(10))
	eventually(t, "known zero", func() bool { _, ok := r.players(); return ok })
	if need, n, known := r.check(0, false); need || n != 0 || !known {
		t.Fatalf("known zero: need=%v n=%d known=%v", need, n, known)
	}
	p.running(t, intp(3), intp(10))
	eventually(t, "three", func() bool { got, ok := r.players(); return ok && got.Online == 3 })
	if need, n, known := r.check(0, false); !need || n != 3 || !known {
		t.Fatalf("3 players, unconfirmed: need=%v n=%d known=%v", need, n, known)
	}
	if need, _, _ := r.check(3, true); need {
		t.Fatal("confirmed at the shown count must go ahead")
	}
	if need, n, _ := r.check(2, true); !need || n != 3 {
		t.Fatalf("confirmed at 2 but 3 are connected: need=%v n=%d", need, n)
	}
}

func TestRestartCheckUnknownIsNotZero(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(18), intp(18))
	eventually(t, "full", func() bool { _, ok := r.players(); return ok })

	p.running(t, nil, nil) // /INFO failed
	eventually(t, "unknown", func() bool { _, ok := r.players(); return !ok })
	if need, n, known := r.check(0, false); !need || n != 18 || !known {
		t.Fatalf("within the grace window: need=%v n=%d known=%v, want the last count of 18", need, n, known)
	}

	r.now.Advance(agents.PlayersGrace + time.Second)
	p.running(t, nil, nil) // still unknown, and the heartbeat is fresh
	p.alive(t)
	if need, _, known := r.check(0, false); !need || known {
		t.Fatalf("unknown past the grace window: need=%v known=%v, want a fail-safe confirmation", need, known)
	}
	if need, _, _ := r.check(0, true); need {
		t.Fatal("a confirmed stop must go ahead when the count is unknown")
	}

	p.running(t, intp(0), intp(18)) // a known zero is trusted
	eventually(t, "zero", func() bool { got, ok := r.players(); return ok && got.Online == 0 })
	if need, _, _ := r.check(0, false); need {
		t.Fatal("a known zero after the grace window needs no confirmation")
	}
}

func TestRestartCheckGraceEndsWhenTheServerStopsOrReconnects(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.running(t, intp(5), intp(18))
	eventually(t, "count", func() bool { _, ok := r.players(); return ok })
	p.running(t, nil, nil)
	p.status(t, "Stopped")
	p.running(t, nil, nil)
	p.alive(t)
	if need, _, known := r.check(0, false); !need || known {
		t.Fatalf("a remembered count survived a stop: need=%v known=%v", need, known)
	}
}

func TestRestartCheckAsksUnlessFreshlyIdle(t *testing.T) {
	cases := map[string]func(t *testing.T, r *rig, p *rawPeer){
		"Starting":                    func(t *testing.T, _ *rig, p *rawPeer) { p.status(t, "Starting") },
		"Unknown state":               func(t *testing.T, _ *rig, p *rawPeer) { p.status(t, "bogus") },
		"empty state after reconnect": func(*testing.T, *rig, *rawPeer) {},
		"stale heartbeat while Running": func(t *testing.T, r *rig, p *rawPeer) {
			p.running(t, intp(0), intp(10))
			p.alive(t) // processed; then the heartbeat goes silent
			r.now.Advance(time.Hour)
		},
		"stale heartbeat while Stopped": func(t *testing.T, r *rig, p *rawPeer) {
			p.status(t, "Stopped")
			p.alive(t)
			r.now.Advance(time.Hour)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			setup(t, r, p)
			if name != "stale heartbeat while Running" && name != "stale heartbeat while Stopped" {
				p.alive(t)
			}
			need, _, known := r.check(0, false)
			if !need || known {
				t.Fatalf("need=%v known=%v, want a confirmation saying players may be connected", need, known)
			}
			if need, _, _ := r.check(0, true); need {
				t.Fatal("a confirmed restart must go ahead")
			}
		})
	}
}
