package lifecycle_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

type harness struct {
	*lc.Supervisor
	adapter *lifecycletest.Adapter
	logs    *recorder
	stop    func() // cancels Run and waits for it to return
}

// tickClock returns a clock that advances one second per call.
func tickClock() func() time.Time {
	var n atomic.Int64
	return func() time.Time { return time.Unix(n.Add(1), 0) }
}

func start(t *testing.T) *harness {
	t.Helper()
	a := lifecycletest.NewAdapter(t)
	logs := &recorder{}
	s := lc.New(a, slog.New(logs), tickClock())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return &harness{Supervisor: s, adapter: a, logs: logs, stop: stop}
}

func do(t *testing.T, cmd func(context.Context) (lc.Outcome, error)) lc.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), lifecycletest.Timeout)
	defer cancel()
	out, err := cmd(ctx)
	if err != nil {
		t.Fatalf("command error: %v", err)
	}
	return out
}

func expect(t *testing.T, got lc.Outcome, kind lc.OutcomeKind, reason error) {
	t.Helper()
	if got.Kind != kind || !errors.Is(got.Reason, reason) || (reason == nil) != (got.Reason == nil) {
		t.Fatalf("outcome = %v (%v), want %v (%v)", got.Kind, got.Reason, kind, reason)
	}
}

// waitFor polls Status until it reports want.
func (h *harness) waitFor(t *testing.T, want lc.State) lc.Snapshot {
	t.Helper()
	deadline := time.Now().Add(lifecycletest.Timeout)
	for {
		s := h.Status()
		if s.State == want {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %v, want %v", s.State, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func (h *harness) running(t *testing.T) *lifecycletest.Process {
	t.Helper()
	expect(t, do(t, h.Start), lc.Applied, nil)
	p := h.adapter.NextLaunch(t).Succeed()
	h.waitFor(t, lc.Running)
	return p
}

func closedWithin(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(lifecycletest.Timeout):
		t.Fatalf("%s did not happen", what)
	}
}

func TestStartReportsRunningOnlyAfterLaunchObserved(t *testing.T) {
	h := start(t)

	expect(t, do(t, h.Start), lc.Applied, nil)
	if s := h.Status(); s.State != lc.Starting || s.Gen != 1 {
		t.Fatalf("after start: %v gen %d, want Starting gen 1", s.State, s.Gen)
	}

	l := h.adapter.NextLaunch(t)
	if s := h.Status(); s.State != lc.Starting {
		t.Fatalf("launch in progress: %v, want Starting", s.State)
	}

	l.Succeed()
	if s := h.waitFor(t, lc.Running); s.Gen != 1 {
		t.Fatalf("running gen = %d, want 1", s.Gen)
	}
}

func TestRepeatedStartIsNoOp(t *testing.T) {
	h := start(t)

	expect(t, do(t, h.Start), lc.Applied, nil)
	startingSince := h.Status().Since
	expect(t, do(t, h.Start), lc.NoOp, nil)
	if s := h.Status(); s.Gen != 1 || !s.Since.Equal(startingSince) {
		t.Fatalf("repeated start changed status: gen %d since %v", s.Gen, s.Since)
	}

	h.adapter.NextLaunch(t).Succeed()
	running := h.waitFor(t, lc.Running)
	if !running.Since.After(startingSince) {
		t.Fatalf("Since did not advance on transition: %v", running.Since)
	}
	expect(t, do(t, h.Start), lc.NoOp, nil)
	if s := h.Status(); s.State != lc.Running || s.Gen != 1 {
		t.Fatalf("start while running: %v gen %d, want Running gen 1", s.State, s.Gen)
	}
}

func TestStopWhileStarting(t *testing.T) {
	t.Run("late process is terminated", func(t *testing.T) {
		h := start(t)
		expect(t, do(t, h.Start), lc.Applied, nil)
		l := h.adapter.NextLaunch(t)

		expect(t, do(t, h.Stop), lc.Applied, nil)
		closedWithin(t, l.Cancelled(), "launch cancellation")

		p := l.Succeed() // the adapter returned a live process anyway
		closedWithin(t, p.Terminated(), "termination of late process")
		if s := h.Status(); s.State != lc.Stopping {
			t.Fatalf("before exit: %v, want Stopping", s.State)
		}

		p.Exit(lc.ExitInfo{Code: -1})
		h.waitFor(t, lc.Stopped)
	})

	t.Run("cancelled launch stops", func(t *testing.T) {
		h := start(t)
		expect(t, do(t, h.Start), lc.Applied, nil)
		l := h.adapter.NextLaunch(t)

		expect(t, do(t, h.Stop), lc.Applied, nil)
		closedWithin(t, l.Cancelled(), "launch cancellation")
		l.Fail(context.Canceled)
		h.waitFor(t, lc.Stopped)
	})
}

func TestStopRunningWaitsForExit(t *testing.T) {
	h := start(t)
	p := h.running(t)

	expect(t, do(t, h.Stop), lc.Applied, nil)
	closedWithin(t, p.Terminated(), "termination")
	expect(t, do(t, h.Stop), lc.NoOp, nil)
	if s := h.Status(); s.State != lc.Stopping {
		t.Fatalf("before exit: %v, want Stopping", s.State)
	}

	p.Exit(lc.ExitInfo{Code: 0})
	h.waitFor(t, lc.Stopped)
	expect(t, do(t, h.Stop), lc.NoOp, nil)
}

func TestUnexpectedExitFailsUntilRetry(t *testing.T) {
	h := start(t)
	p := h.running(t)

	crash := lc.ExitInfo{Code: 3, Err: errors.New("exit status 3"), At: time.Unix(42, 0)}
	p.Exit(crash)
	failed := h.waitFor(t, lc.Failed)
	if failed.LastExit != crash || failed.Gen != 1 {
		t.Fatalf("failed status: %+v, want exit details and gen 1", failed)
	}

	expect(t, do(t, h.Start), lc.Rejected, lc.ErrRetryRequired)
	if s := h.Status(); s.State != lc.Failed || s.Gen != 1 {
		t.Fatalf("after rejected start: %v gen %d, want Failed gen 1 (no restart)", s.State, s.Gen)
	}

	expect(t, do(t, h.Retry), lc.Applied, nil)
	h.adapter.NextLaunch(t).Succeed()
	s := h.waitFor(t, lc.Running)
	if s.Gen != 2 || s.LastExit != (lc.ExitInfo{}) {
		t.Fatalf("after retry: %+v, want gen 2 with failure cleared", s)
	}
}

func TestLaunchFailure(t *testing.T) {
	h := start(t)
	boom := errors.New("executable not found")

	expect(t, do(t, h.Retry), lc.Rejected, lc.ErrNotFailed)
	expect(t, do(t, h.Start), lc.Applied, nil)
	h.adapter.NextLaunch(t).Fail(boom)
	if s := h.waitFor(t, lc.Failed); !errors.Is(s.LastErr, boom) {
		t.Fatalf("LastErr = %v, want %v", s.LastErr, boom)
	}

	expect(t, do(t, h.Stop), lc.Applied, nil)
	h.waitFor(t, lc.Stopped)
	expect(t, do(t, h.Start), lc.Applied, nil)
	if s := h.Status(); s.Gen != 2 {
		t.Fatalf("gen = %d, want 2", s.Gen)
	}
}

func TestCommandsAfterShutdown(t *testing.T) {
	h := start(t)
	h.stop()

	ctx, cancel := context.WithTimeout(context.Background(), lifecycletest.Timeout)
	defer cancel()
	if _, err := h.Start(ctx); !errors.Is(err, lc.ErrClosed) {
		t.Fatalf("start after shutdown: err = %v, want ErrClosed", err)
	}
}

func TestTelemetry(t *testing.T) {
	h := start(t)

	for range 100 {
		h.Status()
	}
	if n := len(h.logs.info()); n != 0 {
		t.Fatalf("status polls logged %d info records, want 0", n)
	}

	expect(t, do(t, h.Start), lc.Applied, nil)
	expect(t, do(t, h.Start), lc.NoOp, nil)
	h.adapter.NextLaunch(t).Succeed()
	h.waitFor(t, lc.Running)

	var commands, transitions [][2]string
	for _, r := range h.logs.info() {
		a := attrs(r)
		if a["command"] != "" {
			commands = append(commands, [2]string{a["command"], a["gen"]})
		}
		if a["to"] != "" {
			transitions = append(transitions, [2]string{a["from"] + ">" + a["to"], a["gen"]})
		}
	}
	wantCommands := [][2]string{{"Start", "1"}}
	wantTransitions := [][2]string{{"Stopped>Starting", "1"}, {"Starting>Running", "1"}}
	if !slices.Equal(commands, wantCommands) || !slices.Equal(transitions, wantTransitions) {
		t.Fatalf("info logs: commands %v transitions %v, want %v %v", commands, transitions, wantCommands, wantTransitions)
	}
}

func attrs(r slog.Record) map[string]string {
	m := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value.String()
		return true
	})
	return m
}

// recorder is a slog.Handler that keeps every record.
type recorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *recorder) WithGroup(string) slog.Handler            { return r }

func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec.Clone())
	return nil
}

func (r *recorder) info() []slog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []slog.Record
	for _, rec := range r.records {
		if rec.Level == slog.LevelInfo {
			out = append(out, rec)
		}
	}
	return out
}
