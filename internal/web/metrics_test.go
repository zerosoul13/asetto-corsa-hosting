package web_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

type snapshotLifecycle struct {
	snapshot lc.Snapshot
}

func (s snapshotLifecycle) Status() lc.Snapshot { return s.snapshot }
func (snapshotLifecycle) Start(context.Context) (lc.Outcome, error) {
	return lc.Outcome{}, nil
}
func (snapshotLifecycle) Stop(context.Context) (lc.Outcome, error) {
	return lc.Outcome{}, nil
}
func (snapshotLifecycle) Retry(context.Context) (lc.Outcome, error) {
	return lc.Outcome{}, nil
}

func TestMetricsEndpointExposition(t *testing.T) {
	sup := snapshotLifecycle{snapshot: lc.Snapshot{
		State: lc.Running,
		Metrics: lc.Metrics{
			Transitions: map[lc.StateTransition]uint64{
				{From: lc.Stopped, To: lc.Starting}: 2,
				{From: lc.Starting, To: lc.Running}: 1,
			},
			TimeToReady: lc.Histogram{Count: 1, Sum: 2, Buckets: [7]uint64{0, 1, 1, 1, 1, 1, 1}},
			StopDuration: lc.Histogram{Count: 1, Sum: 6,
				Buckets: [7]uint64{0, 0, 0, 1, 1, 1, 1}},
		},
	}}
	handler := web.NewHandler(sup, web.Options{Log: slog.New(slog.DiscardHandler)})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil)
	req.Host = host
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; version=0.0.4" {
		t.Fatalf("Content-Type = %q, want text/plain; version=0.0.4", got)
	}
	want := `# HELP hostd_lifecycle_transitions_total Total number of lifecycle state transitions.
# TYPE hostd_lifecycle_transitions_total counter
hostd_lifecycle_transitions_total{from="stopped",to="starting"} 2
hostd_lifecycle_transitions_total{from="starting",to="running"} 1
# HELP hostd_lifecycle_state Current lifecycle state (1 for the current state, 0 otherwise).
# TYPE hostd_lifecycle_state gauge
hostd_lifecycle_state{state="stopped"} 0
hostd_lifecycle_state{state="starting"} 0
hostd_lifecycle_state{state="running"} 1
hostd_lifecycle_state{state="stopping"} 0
hostd_lifecycle_state{state="failed"} 0
# HELP hostd_time_to_ready_seconds Seconds from starting to running.
# TYPE hostd_time_to_ready_seconds histogram
hostd_time_to_ready_seconds_bucket{le="1"} 0
hostd_time_to_ready_seconds_bucket{le="2"} 1
hostd_time_to_ready_seconds_bucket{le="5"} 1
hostd_time_to_ready_seconds_bucket{le="10"} 1
hostd_time_to_ready_seconds_bucket{le="30"} 1
hostd_time_to_ready_seconds_bucket{le="60"} 1
hostd_time_to_ready_seconds_bucket{le="120"} 1
hostd_time_to_ready_seconds_bucket{le="+Inf"} 1
hostd_time_to_ready_seconds_sum 2
hostd_time_to_ready_seconds_count 1
# HELP hostd_stop_duration_seconds Seconds from stopping to stopped.
# TYPE hostd_stop_duration_seconds histogram
hostd_stop_duration_seconds_bucket{le="1"} 0
hostd_stop_duration_seconds_bucket{le="2"} 0
hostd_stop_duration_seconds_bucket{le="5"} 0
hostd_stop_duration_seconds_bucket{le="10"} 1
hostd_stop_duration_seconds_bucket{le="30"} 1
hostd_stop_duration_seconds_bucket{le="60"} 1
hostd_stop_duration_seconds_bucket{le="120"} 1
hostd_stop_duration_seconds_bucket{le="+Inf"} 1
hostd_stop_duration_seconds_sum 6
hostd_stop_duration_seconds_count 1
`
	if rec.Body.String() != want {
		t.Fatalf("metrics output:\n got:\n%s\nwant:\n%s", rec.Body.String(), want)
	}
}

func TestMetricsEndpointRejectsForeignHost(t *testing.T) {
	handler := web.NewHandler(snapshotLifecycle{}, web.Options{Log: slog.New(slog.DiscardHandler)})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil)
	req.Host = "evil.example:8080"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("status = %d, want 421", rec.Code)
	}
}
