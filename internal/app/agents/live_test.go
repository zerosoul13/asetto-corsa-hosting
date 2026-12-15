package agents_test

import (
	"strings"
	"testing"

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
