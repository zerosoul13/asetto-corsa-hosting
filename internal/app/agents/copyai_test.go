package agents_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

// CopyAI sends a copy_ai frame carrying the track and layout, and reports
// hostd's result.
func TestCopyAISendsTrackAndLayoutAndReturnsTheResult(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })

	done := make(chan struct {
		res agents.Result
		err error
	}, 1)
	go func() {
		res, err := r.svc.CopyAI(t.Context(), r.id, "ks_vallelunga", "club_circuit")
		done <- struct {
			res agents.Result
			err error
		}{res, err}
	}()
	frame, err := agent.NewCodec(rw, nil).Read()
	if err != nil {
		t.Fatalf("read command frame: %v", err)
	}
	if frame.Type != agent.TypeCommand || frame.Action != agent.ActionCopyAI {
		t.Fatalf("frame = %+v, want a copy_ai command", frame)
	}
	if frame.Track != "ks_vallelunga" || frame.Layout != "club_circuit" {
		t.Fatalf("frame track/layout = %q/%q, want ks_vallelunga/club_circuit", frame.Track, frame.Layout)
	}
	if err := agent.NewCodec(nil, rw).Write(agent.Frame{
		Type: agent.TypeResult, ID: frame.ID, OK: true, Outcome: "Copied",
	}); err != nil {
		t.Fatalf("write result frame: %v", err)
	}
	got := <-done
	if got.err != nil || !got.res.OK || got.res.Outcome != "Copied" {
		t.Fatalf("CopyAI = %+v, %v; want a successful copy", got.res, got.err)
	}
}

func TestCopyAIRefusesBadNamesAndUnconnectedServers(t *testing.T) {
	r := newRig(t, agents.Options{})
	if _, err := r.svc.CopyAI(t.Context(), r.id, "magione", ""); !errors.Is(err, agents.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
	for _, bad := range []struct{ track, layout string }{
		{"", ""},
		{"../escape", ""},
		{"magione", "../escape"},
		{"magione", "a/b"},
	} {
		if _, err := r.svc.CopyAI(t.Context(), r.id, bad.track, bad.layout); !errors.Is(err, agents.ErrBadAction) {
			t.Errorf("CopyAI(%q, %q) err = %v, want ErrBadAction", bad.track, bad.layout, err)
		}
	}
}
