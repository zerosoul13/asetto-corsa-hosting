package agents_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

func (r *rig) hasJoin() func() bool {
	return func() bool { _, ok := r.svc.Join(r.id); return ok }
}

func (p *rawPeer) status(t *testing.T, state string) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeStatus, State: state})
}

func (p *rawPeer) join(t *testing.T, j agent.Join) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeJoin, Join: &j})
}

func sampleJoin(name string) agent.Join {
	return agent.Join{
		ServerName: name, Track: "monza", Cars: []string{"abarth500", "ks_mazda_miata"},
		TailnetIPv4: "100.64.0.7", TCPPort: 9600, UDPPort: 9600, HTTPPort: 8081,
		Password: samplePassword, PasswordSet: true,
		CMInvite: "https://acstuff.ru/s/q:race/online/join?ip=100.64.0.7&httpPort=8081",
		Reach: &agent.JoinReach{State: "Reachable", CheckedAt: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
			Checks: []agent.JoinCheck{{Name: "TCP 100.64.0.7:9600", State: agent.CheckPass}}},
	}
}

func TestJoinIsKeptWhileRunningAndTheLatestWins(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.status(t, "Running")
	p.join(t, sampleJoin("First"))
	eventually(t, "join", r.hasJoin())
	p.join(t, sampleJoin("Second"))
	eventually(t, "latest join", func() bool { j, _ := r.svc.Join(r.id); return j.ServerName == "Second" })
	got, _ := r.svc.Join(r.id)
	if !keptPassword(got.Join) {
		t.Fatal("the latest join lost its password")
	}
	if got.TailnetIPv4 != "100.64.0.7" || got.Reach.State != "Reachable" || got.ReportedAt.IsZero() {
		t.Fatalf("join = %+v", got.Join)
	}
}

func TestJoinIsHiddenUntilRunningAndDroppedWhenTheServerLeavesRunning(t *testing.T) {
	for _, state := range []string{"Stopped", "Starting", "Stopping", "Failed", "bogus"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			p.join(t, sampleJoin("Night")) // before any status: arrives ahead of Running
			p.alive(t)
			if _, ok := r.svc.Join(r.id); ok {
				t.Fatal("join shown before the server reported Running")
			}
			p.status(t, "Running")
			eventually(t, "join once Running", r.hasJoin())
			p.status(t, state)
			eventually(t, "join dropped", func() bool { _, ok := r.svc.Join(r.id); return !ok })
			p.status(t, "Running")
			p.alive(t)
			if _, ok := r.svc.Join(r.id); ok {
				t.Fatal("a dropped join came back without a new join frame")
			}
		})
	}
}

func TestJoinIsDroppedOnDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.status(t, "Running")
	p.join(t, sampleJoin("Night"))
	eventually(t, "join", r.hasJoin())
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	if _, ok := r.svc.Join(r.id); ok {
		t.Fatal("join survived the disconnect")
	}
	p2 := r.peer(t)
	p2.status(t, "Running")
	p2.alive(t)
	if _, ok := r.svc.Join(r.id); ok {
		t.Fatal("a reconnect inherited the old join")
	}
}

func TestJoinFromTheRealClientArrivesWhileRunningAndGoesWhenStopped(t *testing.T) {
	r := newRig(t, agents.Options{})
	r.connect(t, func(c *agent.Client) {
		c.Join = func() (agent.Join, bool) { return sampleJoin("Real"), r.sup.Status().State == lifecycle.Running }
	})
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if _, err := r.sup.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	proc := r.adapter.NextLaunch(t).Succeed()
	proc.ReportReady()
	eventually(t, "join", r.hasJoin())
	if got, _ := r.svc.Join(r.id); got.ServerName != "Real" || got.Password != samplePassword {
		t.Fatalf("join = %+v", got.Join)
	}
	if _, err := r.sup.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	proc.Exit(lifecycle.ExitInfo{})
	eventually(t, "join dropped", func() bool { _, ok := r.svc.Join(r.id); return !ok })
}

func TestJoinIsBoundedAndCleanedOnReceipt(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.status(t, "Running")
	long := strings.Repeat("é", 500)
	j := agent.Join{
		ServerName: long, Track: long, TailnetIPv4: "not-an-ip", TCPPort: 70000, UDPPort: -1, HTTPPort: 8081,
		Password: strings.Repeat("p", agent.MaxJoinPasswordBytes+1), CMInvite: "http://evil.example/x",
		Reach: &agent.JoinReach{State: long},
	}
	for i := range agent.MaxJoinCars + 50 {
		j.Cars = append(j.Cars, fmt.Sprintf("car%d", i))
	}
	j.Cars = append(j.Cars, "")
	for i := range agent.MaxJoinChecks + 10 {
		j.Reach.Checks = append(j.Reach.Checks, agent.JoinCheck{Name: long, State: fmt.Sprintf("weird%d", i), Detail: long})
	}
	p.join(t, j)
	eventually(t, "join", r.hasJoin())
	got, _ := r.svc.Join(r.id)
	switch {
	case len(got.ServerName) > agent.MaxInventoryStringBytes || len(got.Track) > agent.MaxInventoryStringBytes:
		t.Errorf("name %d, track %d bytes: not clipped", len(got.ServerName), len(got.Track))
	case len(got.Cars) != agent.MaxJoinCars:
		t.Errorf("cars = %d, want %d", len(got.Cars), agent.MaxJoinCars)
	case got.TailnetIPv4 != "" || got.TCPPort != 0 || got.UDPPort != 0 || got.HTTPPort != 8081:
		t.Errorf("address/ports not cleaned: %q %d %d %d", got.TailnetIPv4, got.TCPPort, got.UDPPort, got.HTTPPort)
	case got.Password != "" || !got.PasswordSet:
		t.Errorf("an oversized password must be dropped, not clipped, and still be marked set: %q %t", got.Password, got.PasswordSet)
	case got.CMInvite != "":
		t.Errorf("a non-https invite was kept: %q", got.CMInvite)
	case len(got.Reach.Checks) != agent.MaxJoinChecks || len(got.Reach.State) > agent.MaxInventoryStringBytes:
		t.Errorf("reach not bounded: %d checks, state %d bytes", len(got.Reach.Checks), len(got.Reach.State))
	}
	for _, c := range got.Reach.Checks {
		if c.State != agent.CheckFail || len(c.Detail) > agent.MaxJoinStringBytes || len(c.Name) > agent.MaxInventoryStringBytes {
			t.Fatalf("check not cleaned: %q state %q detail %d bytes", c.Name[:10], c.State, len(c.Detail))
		}
	}
}

func TestJoinWithoutPayloadOrWithUnknownFieldsIsIgnoredAndTheSessionLives(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.status(t, "Running")
	p.raw(t, `{"type":"join"}`)
	p.raw(t, `{"type":"join","join":{"server_name":"x","extra":1}}`)
	p.raw(t, `{"type":"join","join":"nope"}`)
	p.alive(t)
	if _, ok := r.svc.Join(r.id); ok {
		t.Fatal("a malformed join frame was accepted")
	}
	p.join(t, sampleJoin("Good"))
	eventually(t, "good join", r.hasJoin())
}

func TestJoinPasswordNeverReachesTheLogs(t *testing.T) {
	logs := &syncBuf{}
	r := newRig(t, agents.Options{Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	p := r.peer(t)
	p.status(t, "Running")
	p.join(t, sampleJoin("Night"))
	eventually(t, "join", r.hasJoin())
	// Malformed and oversized frames are logged too; none may echo the password.
	p.raw(t, `{"type":"join","join":{"password":"`+samplePassword+`","bogus":1}}`)
	p.raw(t, `{"type":"join","password":"`+samplePassword+`"`)
	p.join(t, agent.Join{Password: samplePassword, CMInvite: "http://bad"})
	p.status(t, "Stopped")
	p.alive(t)
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	info, _ := r.svc.Join(r.id)
	out := logs.String() + fmt.Sprintf("%v %+v %#v", info, info, info.Join)
	if strings.Contains(out, samplePassword) {
		t.Fatalf("the password reached log or formatted output:\n%s", out)
	}
	if !strings.Contains(logs.String(), r.id) {
		t.Fatalf("expected the session to have logged something about the agent:\n%s", logs.String())
	}
}

func TestBadJoinFrameLogDoesNotQuoteTheValue(t *testing.T) {
	logs := &syncBuf{}
	r := newRig(t, agents.Options{Log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	p := r.peer(t)
	p.raw(t, `{"type":"join","join":{"password":98765432}}`)
	p.alive(t)
	out := logs.String()
	if !strings.Contains(out, "agent sent a bad frame") {
		t.Fatalf("the bad frame was not logged:\n%s", out)
	}
	if strings.Contains(out, "98765432") {
		t.Fatalf("the log quotes the rejected value:\n%s", out)
	}
}

// keptPassword reports whether j carries the sample password unchanged.
func keptPassword(j agent.Join) bool { return j.PasswordSet && j.Password == samplePassword }

// samplePassword is a fake server password the tests expect never to leak.
// It is built at run time so secret scanners do not mistake it for a real one.
var samplePassword = strings.Repeat("pw", 6)
