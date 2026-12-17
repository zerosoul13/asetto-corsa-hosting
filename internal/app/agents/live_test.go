package agents_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func TestLiveControlsAreStoredAndServedWithTheConfig(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := sampleConfig("v1")
	c.Live = &agent.LiveControls{Available: true, Actions: []string{"settime", "say"}}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	got, ok := r.svc.Live(r.id)
	if !ok || !got.Available || len(got.Actions) != 2 {
		t.Fatalf("Live = %+v, %t", got, ok)
	}
}

func TestAnOlderHostdFrameShowsNoLiveControls(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.raw(t, `{"type":"config","config":{"version":"v1","match":{"name":"n"}}}`)
	eventually(t, "config", r.hasConfig())
	got, ok := r.svc.Live(r.id)
	if !ok || got.Available || len(got.Actions) != 0 || got.Reason != agents.OldHostdLiveReason {
		t.Fatalf("Live = %+v, %t; want unavailable with the older-hostd reason", got, ok)
	}
}

func TestLiveControlsAreUnknownWithoutAConfig(t *testing.T) {
	r := newRig(t, agents.Options{})
	if _, ok := r.svc.Live(r.id); ok {
		t.Fatal("Live known with no connection")
	}
}

func TestOversizedLiveControlsDropTheFrame(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := sampleConfig("v1")
	c.Live = &agent.LiveControls{Available: true, Actions: []string{"say"}}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	p.raw(t, `{"type":"config","config":{"version":"v2","live_controls":{"reason":"`+strings.Repeat("r", agent.MaxLiveReasonBytes+1)+`"}}}`)
	p.alive(t)
	if got, _ := r.svc.Live(r.id); !got.Available {
		t.Fatalf("Live = %+v, want the previous one kept", got)
	}
}

// liveConfig reports live controls with two weathers.
func liveConfig() agent.Config {
	c := sampleConfig("v1")
	c.Live = &agent.LiveControls{Available: true, Actions: []string{"settime", "setweather", "say"}, Commands: agent.LiveCommands,
		Weathers: []agent.LiveWeather{{ID: 0, Name: "3_clear"}, {ID: 1, Name: "7_heavy_clouds"}}}
	return c
}

// nextCommand reads frames from appd until a command arrives.
func (p *rawPeer) nextCommand(t *testing.T) agent.Frame {
	t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(wait))
	for {
		f, err := p.codec.Read()
		if err != nil {
			t.Fatalf("read command: %v", err)
		}
		if f.Type == agent.TypeCommand {
			return f
		}
	}
}

func TestLiveCommandIsSentTypedAndAnsweredWithTheReply(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.config(t, liveConfig())
	eventually(t, "config", r.hasConfig())
	type answer struct {
		res agents.Result
		err error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := r.svc.LiveCommand(t.Context(), r.id, agent.LiveCommand{Command: agent.LiveSetTime, Time: "13:45"})
		done <- answer{res, err}
	}()
	f := p.nextCommand(t)
	if f.Action != agent.ActionLive || f.Live == nil || f.Live.Command != "settime" || f.Live.Time != "13:45" || f.Match != nil {
		t.Fatalf("frame = %+v", f)
	}
	p.send(t, agent.Frame{Type: agent.TypeResult, ID: f.ID, OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Time has been set."})
	if got := <-done; got.err != nil || !got.res.OK || got.res.Reply != "Time has been set." {
		t.Fatalf("LiveCommand = %+v, %v", got.res, got.err)
	}
}

func TestLiveCommandIsRefusedBeforeItIsSent(t *testing.T) {
	missing, bad := 5, 100
	older := sampleConfig("v1")
	off := sampleConfig("v1")
	off.Live = &agent.LiveControls{Reason: "Live controls off: ADMIN_PASSWORD is empty"}
	noSay := liveConfig()
	noSay.Live.Commands = []string{"settime"}
	preLive := liveConfig()
	preLive.Live.Commands = nil // a hostd built before the live command
	for _, c := range []struct {
		name string
		cfg  *agent.Config
		cmd  agent.LiveCommand
		want error
	}{
		{"not connected", nil, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, agents.ErrNotConnected},
		{"older hostd", &older, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, agents.ErrLiveOff},
		{"live controls off", &off, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, agents.ErrLiveOff},
		{"hostd without the live command", &preLive, agent.LiveCommand{Command: agent.LiveSetTime, Time: "13:45"}, agents.ErrLiveOff},
		{"action not offered", &noSay, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, agents.ErrLiveOff},
		{"unconfigured weather", ptrConfig(liveConfig()), agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &missing}, agents.ErrBadAction},
		{"invalid weather", ptrConfig(liveConfig()), agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &bad}, agents.ErrBadAction},
		{"invalid time", ptrConfig(liveConfig()), agent.LiveCommand{Command: agent.LiveSetTime, Time: "25:00"}, agents.ErrBadAction},
		{"kick", ptrConfig(liveConfig()), agent.LiveCommand{Command: "kick", Text: "1"}, agents.ErrBadAction},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			if c.cfg != nil {
				p := r.peer(t)
				p.config(t, *c.cfg)
				eventually(t, "config", r.hasConfig())
			}
			if _, err := r.svc.LiveCommand(t.Context(), r.id, c.cmd); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func ptrConfig(c agent.Config) *agent.Config { return &c }
