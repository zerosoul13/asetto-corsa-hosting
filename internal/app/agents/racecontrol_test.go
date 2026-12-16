package agents_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

// RaceControl sends the action with the restart allowed and returns hostd's
// answer.
func TestRaceControlSendsTheActionWithTheRestartAllowed(t *testing.T) {
	for _, action := range []string{agent.ActionRaceNow, agent.ActionPractice} {
		t.Run(action, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			status, rw := dial(t, r.srv.URL, r.cred)
			if status != http.StatusSwitchingProtocols {
				t.Fatalf("status = %d, want 101", status)
			}
			eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })
			type answer struct {
				res agents.Result
				err error
			}
			done := make(chan answer, 1)
			go func() {
				res, err := r.svc.RaceControl(t.Context(), r.id, action)
				done <- answer{res, err}
			}()
			frame, err := agent.NewCodec(rw, nil).Read()
			if err != nil {
				t.Fatalf("read command frame: %v", err)
			}
			if frame.Type != agent.TypeCommand || frame.Action != action || frame.AllowRestart == nil || !*frame.AllowRestart || frame.Match != nil {
				t.Fatalf("frame = %+v, want a %s command that allows the restart", frame, action)
			}
			if err := agent.NewCodec(nil, rw).Write(agent.Frame{Type: agent.TypeResult, ID: frame.ID, OK: true, Outcome: agent.OutcomeRestarting}); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got.err != nil || !got.res.OK || got.res.Outcome != agent.OutcomeRestarting {
				t.Fatalf("RaceControl = %+v, %v", got.res, got.err)
			}
		})
	}
}

func TestRaceControlRefusesOtherActionsAndUnconnectedServers(t *testing.T) {
	r := newRig(t, agents.Options{})
	for _, action := range []string{agent.ActionStart, agent.ActionStop, agent.ActionApply, "restart", ""} {
		if _, err := r.svc.RaceControl(t.Context(), r.id, action); !errors.Is(err, agents.ErrBadAction) {
			t.Errorf("RaceControl(%q) err = %v, want ErrBadAction", action, err)
		}
	}
	if _, err := r.svc.RaceControl(t.Context(), r.id, agent.ActionRaceNow); !errors.Is(err, agents.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
}
