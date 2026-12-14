package agents_test

import (
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func TestAIIsStoredAndServedWithTheConfig(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := sampleConfig("v1")
	c.AI = &agent.AICapability{Available: true, ServerVersion: "0.0.54", Plugin: "0.7.0", Layouts: []agent.AILayout{{Track: "magione", Server: true, Lines: 1}}}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	got, ok := r.svc.AI(r.id)
	if !ok || !got.Available || got.Plugin != "0.7.0" || len(got.Layouts) != 1 || got.Layouts[0].Lines != 1 {
		t.Fatalf("AI = %+v, %t", got, ok)
	}
}

func TestAnOlderHostdFrameMeansAIIsNotAvailable(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.raw(t, `{"type":"config","config":{"version":"v1","match":{"name":"n"}}}`)
	eventually(t, "config", r.hasConfig())
	got, ok := r.svc.AI(r.id)
	if !ok || got.Available || got.Reason == "" || !strings.Contains(got.Reason, "hostd") {
		t.Fatalf("AI = %+v, %t; want unavailable with a reason that names hostd", got, ok)
	}
}

func TestAIIsUnknownWithoutAConfigOrAfterDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	if _, ok := r.svc.AI(r.id); ok {
		t.Fatal("AI known with no connection")
	}
	p := r.peer(t)
	c := sampleConfig("v1")
	c.AI = &agent.AICapability{Available: true}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	if _, ok := r.svc.AI(r.id); ok {
		t.Fatal("AI survived the disconnect")
	}
}

func TestOversizedAIDropsTheFrameAndKeepsThePrevious(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := sampleConfig("v1")
	c.AI = &agent.AICapability{Available: true, Plugin: "0.7.0"}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	p.raw(t, `{"type":"config","config":{"version":"v2","ai":{"available":true,"reason":"`+strings.Repeat("r", agent.MaxAIReasonBytes+1)+`"}}}`)
	p.raw(t, `{"type":"config","config":{"version":"v3","ai":"garbage"}}`)
	p.alive(t)
	if got, _ := r.svc.AI(r.id); got.Plugin != "0.7.0" {
		t.Fatalf("AI = %+v, want the previous one kept", got)
	}
}
