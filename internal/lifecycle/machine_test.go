package lifecycle_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

const cur = 3 // generation of the current attempt in every case below

var (
	errBoom = errors.New("boom")
	exit1   = lc.ExitInfo{Code: 1, Err: errors.New("exit status 1"), At: time.Unix(100, 0)}
)

func TestTransitionTable(t *testing.T) {
	launched := lc.Launched{Gen: cur}
	failed := lc.LaunchFailed{Gen: cur, Err: errBoom}
	exited := lc.Exited{Gen: cur, Exit: exit1}
	ready := lc.Ready{Gen: cur}

	tests := []struct {
		name    string
		from    lc.State
		event   lc.Event
		to      lc.State
		gen     uint64
		effects []lc.Effect
		kind    lc.OutcomeKind
		reason  error
	}{
		// Start
		{"stopped start launches next attempt", lc.Stopped, lc.Start{}, lc.Starting, cur + 1, []lc.Effect{lc.Launch{Gen: cur + 1}}, lc.Applied, nil},
		{"starting start is idempotent", lc.Starting, lc.Start{}, lc.Starting, cur, nil, lc.NoOp, nil},
		{"running start is idempotent", lc.Running, lc.Start{}, lc.Running, cur, nil, lc.NoOp, nil},
		{"stopping start is rejected", lc.Stopping, lc.Start{}, lc.Stopping, cur, nil, lc.Rejected, lc.ErrStopping},
		{"failed start requires retry", lc.Failed, lc.Start{}, lc.Failed, cur, nil, lc.Rejected, lc.ErrRetryRequired},

		// Stop
		{"stopped stop is idempotent", lc.Stopped, lc.Stop{}, lc.Stopped, cur, nil, lc.NoOp, nil},
		{"starting stop cancels launch", lc.Starting, lc.Stop{}, lc.Stopping, cur, []lc.Effect{lc.CancelLaunch{Gen: cur}}, lc.Applied, nil},
		{"running stop terminates", lc.Running, lc.Stop{}, lc.Stopping, cur, []lc.Effect{lc.Terminate{Gen: cur}}, lc.Applied, nil},
		{"stopping stop is idempotent", lc.Stopping, lc.Stop{}, lc.Stopping, cur, nil, lc.NoOp, nil},
		{"failed stop acknowledges failure", lc.Failed, lc.Stop{}, lc.Stopped, cur, nil, lc.Applied, nil},

		// Retry
		{"stopped retry is rejected", lc.Stopped, lc.Retry{}, lc.Stopped, cur, nil, lc.Rejected, lc.ErrNotFailed},
		{"starting retry is rejected", lc.Starting, lc.Retry{}, lc.Starting, cur, nil, lc.Rejected, lc.ErrNotFailed},
		{"running retry is rejected", lc.Running, lc.Retry{}, lc.Running, cur, nil, lc.Rejected, lc.ErrNotFailed},
		{"stopping retry is rejected", lc.Stopping, lc.Retry{}, lc.Stopping, cur, nil, lc.Rejected, lc.ErrNotFailed},
		{"failed retry launches next attempt", lc.Failed, lc.Retry{}, lc.Starting, cur + 1, []lc.Effect{lc.Launch{Gen: cur + 1}}, lc.Applied, nil},

		// Launched
		{"starting launched waits for ready", lc.Starting, launched, lc.Starting, cur, nil, lc.Applied, nil},
		{"stopping launched terminates late process", lc.Stopping, launched, lc.Stopping, cur, []lc.Effect{lc.Terminate{Gen: cur}}, lc.Applied, nil},
		{"stopped launched is unexpected", lc.Stopped, launched, lc.Stopped, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"running launched is unexpected", lc.Running, launched, lc.Running, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"failed launched is unexpected", lc.Failed, launched, lc.Failed, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},

		// LaunchFailed
		{"starting launch failure fails", lc.Starting, failed, lc.Failed, cur, nil, lc.Applied, nil},
		{"stopping launch failure stops", lc.Stopping, failed, lc.Stopped, cur, nil, lc.Applied, nil},
		{"stopped launch failure is unexpected", lc.Stopped, failed, lc.Stopped, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"running launch failure is unexpected", lc.Running, failed, lc.Running, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"failed launch failure is unexpected", lc.Failed, failed, lc.Failed, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},

		// Ready
		{"starting ready is running", lc.Starting, ready, lc.Running, cur, nil, lc.Applied, nil},
		{"stopping ready is ignored", lc.Stopping, ready, lc.Stopping, cur, nil, lc.NoOp, nil},
		{"stopped ready is unexpected", lc.Stopped, ready, lc.Stopped, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"running ready is unexpected", lc.Running, ready, lc.Running, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"failed ready is unexpected", lc.Failed, ready, lc.Failed, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},

		// Exited
		{"running exit fails without restart", lc.Running, exited, lc.Failed, cur, nil, lc.Applied, nil},
		{"stopping exit stops", lc.Stopping, exited, lc.Stopped, cur, nil, lc.Applied, nil},
		{"stopped exit is unexpected", lc.Stopped, exited, lc.Stopped, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
		{"starting exit fails before ready", lc.Starting, exited, lc.Failed, cur, nil, lc.Applied, nil},
		{"failed exit is unexpected", lc.Failed, exited, lc.Failed, cur, nil, lc.Rejected, lc.ErrUnexpectedEvent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, effects, out := lc.Transition(lc.Machine{State: tt.from, Gen: cur}, tt.event)

			if got.State != tt.to || got.Gen != tt.gen {
				t.Errorf("machine = %v gen %d, want %v gen %d", got.State, got.Gen, tt.to, tt.gen)
			}
			if !slices.Equal(effects, tt.effects) {
				t.Errorf("effects = %v, want %v", effects, tt.effects)
			}
			if out.Kind != tt.kind || !errors.Is(out.Reason, tt.reason) || (tt.reason == nil) != (out.Reason == nil) {
				t.Errorf("outcome = %v (%v), want %v (%v)", out.Kind, out.Reason, tt.kind, tt.reason)
			}
		})
	}
}

func TestTransitionIgnoresStaleObservations(t *testing.T) {
	const stale = cur - 1
	events := []lc.Event{
		lc.Launched{Gen: stale},
		lc.LaunchFailed{Gen: stale, Err: errBoom},
		lc.Exited{Gen: stale, Exit: exit1},
		lc.Ready{Gen: stale},
	}
	for _, s := range []lc.State{lc.Stopped, lc.Starting, lc.Running, lc.Stopping, lc.Failed} {
		for _, e := range events {
			m := lc.Machine{State: s, Gen: cur}
			got, effects, out := lc.Transition(m, e)
			if got != m || effects != nil || out.Kind != lc.NoOp {
				t.Errorf("%v + stale %T: got %+v %v %v, want unchanged NoOp", s, e, got, effects, out.Kind)
			}
		}
	}
}

func TestTransitionRecordsFailureDetails(t *testing.T) {
	m, _, _ := lc.Transition(lc.Machine{State: lc.Starting, Gen: cur}, lc.LaunchFailed{Gen: cur, Err: errBoom})
	if m.State != lc.Failed || !errors.Is(m.LastErr, errBoom) {
		t.Fatalf("after launch failure: %+v, want Failed with LastErr", m)
	}

	m, _, _ = lc.Transition(lc.Machine{State: lc.Running, Gen: cur}, lc.Exited{Gen: cur, Exit: exit1})
	if m.State != lc.Failed || m.LastExit != exit1 {
		t.Fatalf("after unexpected exit: %+v, want Failed with LastExit", m)
	}

	m, _, _ = lc.Transition(lc.Machine{State: lc.Starting, Gen: cur}, lc.Exited{Gen: cur, Exit: exit1})
	if m.State != lc.Failed || m.LastExit != exit1 {
		t.Fatalf("after exit before ready: %+v, want Failed with LastExit", m)
	}

	m, _, _ = lc.Transition(m, lc.Retry{})
	if m.State != lc.Starting || m.LastExit != (lc.ExitInfo{}) || m.LastErr != nil {
		t.Fatalf("after retry: %+v, want Starting with failure details cleared", m)
	}
}

func TestStateString(t *testing.T) {
	want := map[lc.State]string{
		lc.Stopped: "Stopped", lc.Starting: "Starting", lc.Running: "Running",
		lc.Stopping: "Stopping", lc.Failed: "Failed",
	}
	for s, w := range want {
		if s.String() != w {
			t.Errorf("String() = %q, want %q", s.String(), w)
		}
	}
}
