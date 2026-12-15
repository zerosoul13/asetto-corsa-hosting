package agents_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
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

func TestCopyAIWithBadNameSendsNoFrame(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })

	for _, bad := range []struct{ track, layout string }{
		{"../x", ""},
		{"C:", ""},
		{"", ""},
		{"magione", "../x"},
		{"magione", "C:"},
	} {
		if _, err := r.svc.CopyAI(t.Context(), r.id, bad.track, bad.layout); !errors.Is(err, agents.ErrBadAction) {
			t.Errorf("CopyAI(%q, %q) err = %v, want ErrBadAction", bad.track, bad.layout, err)
		}
	}

	done := make(chan error, 1)
	go func() {
		_, err := r.svc.CopyAI(t.Context(), r.id, "magione", "")
		done <- err
	}()
	frame, err := agent.NewCodec(rw, nil).Read()
	if err != nil {
		t.Fatalf("read command frame: %v", err)
	}
	if frame.Action != agent.ActionCopyAI || frame.Track != "magione" || frame.Layout != "" {
		t.Fatalf("first frame after bad names = %+v, want only the valid copy", frame)
	}
	if err := agent.NewCodec(nil, rw).Write(agent.Frame{
		Type: agent.TypeResult, ID: frame.ID, OK: true, Outcome: "Copied",
	}); err != nil {
		t.Fatalf("write result frame: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("valid CopyAI err = %v", err)
	}
}

func TestStartStopAndApplyFramesOmitTrackAndLayout(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })
	reader := bufio.NewReader(rw)

	send := func(name, action string, call func() (agents.Result, error)) {
		t.Helper()
		done := make(chan struct {
			res agents.Result
			err error
		}, 1)
		go func() {
			res, err := call()
			done <- struct {
				res agents.Result
				err error
			}{res, err}
		}()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("%s: read frame: %v", name, err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(line, &top); err != nil {
			t.Fatalf("%s: frame is not JSON: %v", name, err)
		}
		for _, key := range []string{"track", "layout"} {
			if _, ok := top[key]; ok {
				t.Errorf("%s frame carries top-level %q: %s", name, key, line)
			}
		}
		var frame agent.Frame
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatalf("%s: decode frame: %v", name, err)
		}
		if frame.Type != agent.TypeCommand || frame.Action != action {
			t.Fatalf("%s frame = %+v, want a %s command", name, frame, action)
		}
		if err := agent.NewCodec(nil, rw).Write(agent.Frame{
			Type: agent.TypeResult, ID: frame.ID, OK: true, Outcome: "Applied",
		}); err != nil {
			t.Fatalf("%s: write result frame: %v", name, err)
		}
		got := <-done
		if got.err != nil || !got.res.OK {
			t.Fatalf("%s = %+v, %v; want a successful command", name, got.res, got.err)
		}
	}

	send("start", agent.ActionStart, func() (agents.Result, error) {
		return r.svc.Send(t.Context(), r.id, agent.ActionStart)
	})
	send("stop", agent.ActionStop, func() (agents.Result, error) {
		return r.svc.Send(t.Context(), r.id, agent.ActionStop)
	})
	match := servercfg.Match{Name: "VanCity", Track: "magione", Cars: []string{"bmw_m3_e30"}, MaxClients: 4}
	send("apply", agent.ActionApply, func() (agents.Result, error) {
		return r.svc.Apply(t.Context(), r.id, match)
	})
}
