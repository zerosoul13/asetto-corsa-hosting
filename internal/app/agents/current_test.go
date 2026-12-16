package agents_test

import (
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func (p *rawPeer) inSession(t *testing.T, state, session string) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeStatus, State: state, Session: session})
}

func (r *rig) current() (string, bool) { return r.svc.CurrentSession(r.id) }

func TestCurrentSessionIsKeptWhileRunningAndKnown(t *testing.T) {
	for _, c := range []struct {
		name, state, session, want string
		ok                         bool
	}{
		{"practice", "Running", agent.SessionPractice, agent.SessionPractice, true},
		{"qualify", "Running", agent.SessionQualify, agent.SessionQualify, true},
		{"race", "Running", agent.SessionRace, agent.SessionRace, true},
		{"older hostd sends none", "Running", "", "", false},
		{"a name appd does not know", "Running", "booking", "", false},
		{"not running", "Starting", agent.SessionRace, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			p.inSession(t, c.state, c.session)
			eventually(t, c.state, r.viewIs(c.state))
			p.alive(t)
			if got, ok := r.current(); got != c.want || ok != c.ok {
				t.Fatalf("CurrentSession = %q, %t; want %q, %t", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestCurrentSessionFollowsTheLatestStatusAndIsDropped(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.inSession(t, "Running", agent.SessionPractice)
	eventually(t, "practice", func() bool { got, ok := r.current(); return ok && got == agent.SessionPractice })
	p.inSession(t, "Running", agent.SessionRace)
	eventually(t, "race", func() bool { got, ok := r.current(); return ok && got == agent.SessionRace })
	p.inSession(t, "Running", "") // hostd lost /INFO: unknown, not unchanged
	eventually(t, "unknown", func() bool { _, ok := r.current(); return !ok })

	p.inSession(t, "Running", agent.SessionRace)
	eventually(t, "race again", func() bool { _, ok := r.current(); return ok })
	p.status(t, "Stopped")
	eventually(t, "dropped on stop", func() bool { _, ok := r.current(); return !ok })

	p.inSession(t, "Running", agent.SessionRace)
	eventually(t, "race once more", func() bool { _, ok := r.current(); return ok })
	r.now.Advance(time.Hour)
	if _, ok := r.current(); ok {
		t.Fatal("a stale heartbeat kept the session")
	}
}

func TestCurrentSessionIsDroppedOnDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.inSession(t, "Running", agent.SessionRace)
	eventually(t, "race", func() bool { _, ok := r.current(); return ok })
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	if _, ok := r.current(); ok {
		t.Fatal("the session survived the disconnect")
	}
}
