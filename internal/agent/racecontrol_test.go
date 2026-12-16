package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
)

// raceApplier records the race controls the client ran.
type raceApplier struct {
	versionedApplier
	mu        sync.Mutex
	err       error
	problems  []string
	calls     []string
	noRestart []bool
}

func (a *raceApplier) record(name string, noRestart bool) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, name)
	a.noRestart = append(a.noRestart, noRestart)
	return a.problems, a.err
}

func (a *raceApplier) RaceNow(_ context.Context, noRestart bool) ([]string, error) {
	return a.record("race_now", noRestart)
}

func (a *raceApplier) BackToPractice(_ context.Context, noRestart bool) ([]string, error) {
	return a.record("practice", noRestart)
}

func runRace(t *testing.T, applier ConfigApplier, cmd Frame) Frame {
	t.Helper()
	cmd.Type, cmd.ID = TypeCommand, "1"
	url, _, results := configServer(t, []Frame{cmd})
	c := configClient(url, nil)
	c.Applier = applier
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	select {
	case f := <-results:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no result arrived")
		return Frame{}
	}
}

func TestRaceCommandsReachTheController(t *testing.T) {
	allow, deny := true, false
	for _, c := range []struct {
		name          string
		action        string
		allow         *bool
		err           error
		problems      []string
		wantOK        bool
		wantOutcome   string
		wantError     string
		wantNoRestart bool
	}{
		{"race now", ActionRaceNow, &allow, nil, nil, true, OutcomeRestarting, "", false},
		{"practice", ActionPractice, &allow, nil, nil, true, OutcomeRestarting, "", false},
		{"no restart allowed", ActionRaceNow, &deny, configapply.ErrWouldRestart, nil, false, "Rejected", "", true},
		{"older sender", ActionPractice, nil, nil, nil, true, OutcomeRestarting, "", false},
		{"not running", ActionRaceNow, &allow, configapply.ErrNotRunning, nil, false, "", "the server is not running", false},
		{"refused", ActionRaceNow, &allow, nil, []string{configapply.NoRaceProblem}, false, "Rejected", "", false},
		{"busy", ActionPractice, &allow, configapply.ErrBusy, nil, false, "", configapply.ErrBusy.Error(), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &raceApplier{err: c.err, problems: c.problems}
			res := runRace(t, a, Frame{Action: c.action, AllowRestart: c.allow})
			if res.OK != c.wantOK || res.Outcome != c.wantOutcome || res.Error != c.wantError {
				t.Fatalf("result = %+v", res)
			}
			if len(a.calls) != 1 || a.calls[0] != c.action || a.noRestart[0] != c.wantNoRestart {
				t.Fatalf("calls %v, noRestart %v", a.calls, a.noRestart)
			}
		})
	}
}

// An applier without race controls, or no applier at all, answers plainly.
func TestRaceCommandsWithoutAController(t *testing.T) {
	for name, applier := range map[string]ConfigApplier{"plain applier": &plainApplier{}, "no applier": nil} {
		t.Run(name, func(t *testing.T) {
			res := runRace(t, applier, Frame{Action: ActionRaceNow})
			if res.OK || res.Error != "race controls are unavailable on this host" {
				t.Fatalf("result = %+v", res)
			}
		})
	}
}

func TestChangesConfig(t *testing.T) {
	for action, want := range map[string]bool{
		ActionApply: true, ActionCopyAI: true, ActionRaceNow: true, ActionPractice: true,
		ActionStart: false, ActionStop: false, "": false,
	} {
		if got := changesConfig(action); got != want {
			t.Errorf("changesConfig(%q) = %t, want %t", action, got, want)
		}
	}
}
