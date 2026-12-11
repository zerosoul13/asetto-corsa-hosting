package lifecycle_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// step is the comparable part of one recorded change.
type step struct {
	From, To lc.State
	Gen      uint64
	Cause    string
}

func (s step) String() string { return fmt.Sprintf("%v>%v gen%d by %s", s.From, s.To, s.Gen, s.Cause) }

func steps(h []lc.Change) []step {
	out := make([]step, len(h))
	for i, c := range h {
		out[i] = step{c.From, c.To, c.Gen, c.Cause}
	}
	return out
}

func TestSnapshotCauseAndHistory(t *testing.T) {
	h := start(t)
	if s := h.Status(); s.Cause != "" || len(s.History) != 0 {
		t.Fatalf("initial snapshot: cause %q history %v, want none", s.Cause, s.History)
	}

	expect(t, do(t, h.Start), lc.Applied, nil)
	if s := h.Status(); s.Cause != "Start" {
		t.Fatalf("cause after start = %q, want Start", s.Cause)
	}
	expect(t, do(t, h.Start), lc.NoOp, nil)
	p := h.adapter.NextLaunch(t).Succeed()
	p.ReportReady()
	if s := h.waitFor(t, lc.Running); s.Cause != "Ready" {
		t.Fatalf("cause when running = %q, want Ready", s.Cause)
	}

	crash := lc.ExitInfo{Code: 3, Err: errors.New("exit status 3")}
	p.Exit(crash)
	failed := h.waitFor(t, lc.Failed)
	if failed.Cause != "Exited" || failed.History[0].Exit != crash || failed.History[0].Err != nil {
		t.Fatalf("failed by exit: cause %q latest %+v, want Exited with exit %+v", failed.Cause, failed.History[0], crash)
	}
	if !failed.History[0].At.Equal(failed.Since) {
		t.Fatalf("latest change at %v, want Since %v", failed.History[0].At, failed.Since)
	}

	boom := errors.New("executable not found")
	expect(t, do(t, h.Retry), lc.Applied, nil)
	h.adapter.NextLaunch(t).Fail(boom)
	relaunchFailed := h.waitFor(t, lc.Failed)
	if latest := relaunchFailed.History[0]; latest.Cause != "LaunchFailed" || !errors.Is(latest.Err, boom) || latest.Exit != (lc.ExitInfo{}) {
		t.Fatalf("failed launch change = %+v, want LaunchFailed with err %v and no exit", latest, boom)
	}

	expect(t, do(t, h.Stop), lc.Applied, nil)
	s := h.waitFor(t, lc.Stopped)
	if s.Cause != "Stop" {
		t.Fatalf("cause when stopped = %q, want Stop", s.Cause)
	}
	if c := s.History[0]; c.Exit != (lc.ExitInfo{}) || c.Err != nil {
		t.Fatalf("stop change carries failure details: %+v", c)
	}

	want := []step{ // newest first; the NoOp start left no entry
		{lc.Failed, lc.Stopped, 2, "Stop"},
		{lc.Starting, lc.Failed, 2, "LaunchFailed"},
		{lc.Failed, lc.Starting, 2, "Retry"},
		{lc.Running, lc.Failed, 1, "Exited"},
		{lc.Starting, lc.Running, 1, "Ready"},
		{lc.Stopped, lc.Starting, 1, "Start"},
	}
	if got := steps(s.History); !slices.Equal(got, want) {
		t.Fatalf("history:\n got %v\nwant %v", got, want)
	}
	for i := 1; i < len(s.History); i++ {
		if !s.History[i-1].At.After(s.History[i].At) {
			t.Fatalf("history not newest first at %d: %v then %v", i, s.History[i-1].At, s.History[i].At)
		}
	}
}

func TestCauseIgnoresChangesThatKeepState(t *testing.T) {
	h := start(t)
	expect(t, do(t, h.Start), lc.Applied, nil)
	l := h.adapter.NextLaunch(t)
	expect(t, do(t, h.Stop), lc.Applied, nil)
	closedWithin(t, l.Cancelled(), "launch cancellation")

	p := l.Succeed() // Stopping stays Stopping, but terminates the late process
	closedWithin(t, p.Terminated(), "termination of late process")
	s := h.Status()
	if s.State != lc.Stopping || s.Cause != "Stop" || len(s.History) != 2 {
		t.Fatalf("after late launch: %v cause %q %d changes, want Stopping cause Stop 2 changes", s.State, s.Cause, len(s.History))
	}
}

func TestHistoryKeepsNewestTwenty(t *testing.T) {
	h := start(t)
	const cycles = 6 // four changes each: 24 in total
	for range cycles {
		p := h.running(t)
		expect(t, do(t, h.Stop), lc.Applied, nil)
		closedWithin(t, p.Terminated(), "termination")
		p.Exit(lc.ExitInfo{})
		h.waitFor(t, lc.Stopped)
	}

	var all []step // oldest first
	for gen := uint64(1); gen <= cycles; gen++ {
		all = append(all,
			step{lc.Stopped, lc.Starting, gen, "Start"},
			step{lc.Starting, lc.Running, gen, "Ready"},
			step{lc.Running, lc.Stopping, gen, "Stop"},
			step{lc.Stopping, lc.Stopped, gen, "Exited"},
		)
	}
	want := all[len(all)-20:]
	slices.Reverse(want)

	if got := steps(h.Status().History); !slices.Equal(got, want) {
		t.Fatalf("history (%d entries):\n got %v\nwant %v", len(got), got, want)
	}
}

func TestStatusHistoryIsACopy(t *testing.T) {
	h := start(t)
	h.running(t)

	mine := h.Status()
	mine.History[0].Cause = "tampered"
	mine.History[1] = lc.Change{}
	if got := steps(h.Status().History); !slices.Equal(got, []step{
		{lc.Starting, lc.Running, 1, "Ready"},
		{lc.Stopped, lc.Starting, 1, "Start"},
	}) {
		t.Fatalf("published history changed by a caller: %v", got)
	}
}
