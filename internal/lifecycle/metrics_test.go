package lifecycle_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

func startWithClock(t *testing.T, now func() time.Time) *harness {
	t.Helper()
	a := lifecycletest.NewAdapter(t)
	s := lc.New(a, slog.New(slog.DiscardHandler), now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &harness{Supervisor: s, adapter: a}
}

func TestMetricsObserveReadyDurationAndTransitions(t *testing.T) {
	var unix atomic.Int64
	unix.Store(100)
	h := startWithClock(t, func() time.Time { return time.Unix(unix.Load(), 0) })

	expect(t, do(t, h.Start), lc.Applied, nil)
	unix.Store(102)
	h.adapter.NextLaunch(t).Succeed().ReportReady()
	s := h.waitFor(t, lc.Running)

	wantTransitions := map[lc.StateTransition]uint64{
		{From: lc.Stopped, To: lc.Starting}: 1,
		{From: lc.Starting, To: lc.Running}: 1,
	}
	if !mapsEqual(s.Metrics.Transitions, wantTransitions) {
		t.Fatalf("transitions = %v, want %v", s.Metrics.Transitions, wantTransitions)
	}
	wantReady := lc.Histogram{Count: 1, Sum: 2, Buckets: [7]uint64{0, 1, 1, 1, 1, 1, 1}}
	if s.Metrics.TimeToReady != wantReady {
		t.Fatalf("time-to-ready = %+v, want %+v", s.Metrics.TimeToReady, wantReady)
	}
}

func TestMetricsDoNotObserveReadinessForFailedLaunch(t *testing.T) {
	h := start(t)
	expect(t, do(t, h.Start), lc.Applied, nil)
	h.adapter.NextLaunch(t).Fail(errors.New("launch failed"))
	s := h.waitFor(t, lc.Failed)

	if got := s.Metrics.Transitions[lc.StateTransition{From: lc.Starting, To: lc.Failed}]; got != 1 {
		t.Fatalf("Starting->Failed count = %d, want 1", got)
	}
	if got := s.Metrics.TimeToReady; got != (lc.Histogram{}) {
		t.Fatalf("time-to-ready = %+v, want empty histogram", got)
	}
}

func TestMetricsObserveStopDuration(t *testing.T) {
	var unix atomic.Int64
	unix.Store(100)
	h := startWithClock(t, func() time.Time { return time.Unix(unix.Load(), 0) })

	expect(t, do(t, h.Start), lc.Applied, nil)
	p := h.adapter.NextLaunch(t).Succeed()
	p.ReportReady()
	h.waitFor(t, lc.Running)
	unix.Store(103)
	expect(t, do(t, h.Stop), lc.Applied, nil)
	unix.Store(109)
	p.Exit(lc.ExitInfo{})
	s := h.waitFor(t, lc.Stopped)

	want := lc.Histogram{Count: 1, Sum: 6, Buckets: [7]uint64{0, 0, 0, 1, 1, 1, 1}}
	if s.Metrics.StopDuration != want {
		t.Fatalf("stop duration = %+v, want %+v", s.Metrics.StopDuration, want)
	}
}

func TestStatusMetricsAreCopies(t *testing.T) {
	h := start(t)
	h.running(t)

	got := h.Status()
	got.Metrics.Transitions[lc.StateTransition{From: lc.Stopped, To: lc.Starting}] = 99
	got.Metrics.TimeToReady.Count = 99
	got.Metrics.TimeToReady.Buckets[0] = 99
	s := h.Status()
	if count := s.Metrics.Transitions[lc.StateTransition{From: lc.Stopped, To: lc.Starting}]; count != 1 {
		t.Fatalf("published transition count = %d, want 1", count)
	}
	wantReady := lc.Histogram{Count: 1, Sum: 1, Buckets: [7]uint64{1, 1, 1, 1, 1, 1, 1}}
	if s.Metrics.TimeToReady != wantReady {
		t.Fatalf("published time-to-ready = %+v, want %+v", s.Metrics.TimeToReady, wantReady)
	}
}

func mapsEqual[K comparable, V comparable](got, want map[K]V) bool {
	if len(got) != len(want) {
		return false
	}
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

// The bounds are the public contract of the /metrics histograms: changing
// them changes every dashboard query, so a change must be deliberate.
func TestMetricBucketBoundsAreStable(t *testing.T) {
	want := [7]float64{1, 2, 5, 10, 30, 60, 120}
	if got := lc.MetricBucketBounds(); got != want {
		t.Fatalf("MetricBucketBounds() = %v, want %v", got, want)
	}
}
