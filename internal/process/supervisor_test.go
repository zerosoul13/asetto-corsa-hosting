package process_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
)

// sequence launches attempt n with the nth adapter.
type sequence struct {
	t        *testing.T
	adapters []*process.Adapter
	next     atomic.Int64
}

func (s *sequence) Launch(ctx context.Context) (lifecycle.Handle, error) {
	n := s.next.Add(1) - 1
	if n >= int64(len(s.adapters)) {
		return nil, fmt.Errorf("unexpected launch %d", n+1)
	}
	h, err := s.adapters[n].Launch(ctx)
	if err == nil {
		s.t.Cleanup(func() {
			h.Terminate()
			h.Wait()
		})
	}
	return h, err
}

// supervise runs a Supervisor whose attempts launch cfgs in order.
func supervise(t *testing.T, cfgs ...process.Config) *lifecycle.Supervisor {
	t.Helper()
	seq := &sequence{t: t}
	for _, cfg := range cfgs {
		a, err := process.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		seq.adapters = append(seq.adapters, a)
	}
	s := lifecycle.New(seq, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

func command(t *testing.T, cmd func(context.Context) (lifecycle.Outcome, error)) lifecycle.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := cmd(ctx)
	if err != nil {
		t.Fatalf("command: %v", err)
	}
	return out
}

func waitFor(t *testing.T, s *lifecycle.Supervisor, want lifecycle.State) lifecycle.Snapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		snap := s.Status()
		if snap.State == want {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %v, want %v", snap.State, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSupervisorStartsAndStopsRealProcess(t *testing.T) {
	s := supervise(t, helper(t, time.Hour, "serve"))

	if out := command(t, s.Start); out.Kind != lifecycle.Applied {
		t.Fatalf("Start = %v", out.Kind)
	}
	waitFor(t, s, lifecycle.Running)
	if out := command(t, s.Stop); out.Kind != lifecycle.Applied {
		t.Fatalf("Stop = %v", out.Kind)
	}
	waitFor(t, s, lifecycle.Stopped)
}

func TestSupervisorFailsOnUnexpectedExitThenRetries(t *testing.T) {
	s := supervise(t, helper(t, 0, "exit", "3"), helper(t, time.Hour, "serve"))

	command(t, s.Start)
	failed := waitFor(t, s, lifecycle.Failed)
	if failed.LastExit.Code != 3 {
		t.Fatalf("LastExit.Code = %d, want 3", failed.LastExit.Code)
	}

	if out := command(t, s.Start); !errors.Is(out.Reason, lifecycle.ErrRetryRequired) {
		t.Fatalf("Start after failure = %v (%v), want ErrRetryRequired", out.Kind, out.Reason)
	}
	if now := s.Status(); now.State != lifecycle.Failed || now.Gen != failed.Gen {
		t.Fatalf("after Start: %v gen %d, want Failed gen %d", now.State, now.Gen, failed.Gen)
	}

	if out := command(t, s.Retry); out.Kind != lifecycle.Applied {
		t.Fatalf("Retry = %v", out.Kind)
	}
	waitFor(t, s, lifecycle.Running)
	command(t, s.Stop)
	waitFor(t, s, lifecycle.Stopped)
}
