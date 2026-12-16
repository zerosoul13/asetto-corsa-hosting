package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
)

const wait = 5 * time.Second

// fakeCheck counts runs, the most that ran at once, and can hold each run
// until the test releases it.
type fakeCheck struct {
	runs, running, most atomic.Int32
	hold                chan struct{} // nil: return at once
}

func (f *fakeCheck) run(ctx context.Context) reachability.Report {
	n := f.runs.Add(1)
	if r := f.running.Add(1); r > f.most.Load() {
		f.most.Store(r)
	}
	defer f.running.Add(-1)
	if f.hold != nil {
		select {
		case <-f.hold:
		case <-ctx.Done():
			return reachability.Report{State: reachability.Unknown}
		}
	}
	return reachability.Report{State: reachability.Reachable, Address: "run " + strconv.Itoa(int(n))}
}

// startRunner runs r until the test ends or the returned cancel is called;
// done closes when Run has returned.
func startRunner(t *testing.T, r *reachRunner) (cancel context.CancelFunc, done chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done = make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return cancel, done
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReachRunnerChecksAtStartupThenPeriodically(t *testing.T) {
	f := &fakeCheck{}
	r := newReachRunner(f.run, time.Hour)
	if got := r.Latest().State; got != reachability.Unknown {
		t.Fatalf("before any run: %q, want Unknown", got)
	}
	startRunner(t, r)
	eventually(t, "the startup check", func() bool { return r.Latest().Address == "run 1" })
	time.Sleep(20 * time.Millisecond)
	if n := f.runs.Load(); n != 1 {
		t.Fatalf("%d runs within 20ms of a 1h interval, want 1", n)
	}

	f2 := &fakeCheck{}
	startRunner(t, newReachRunner(f2.run, 5*time.Millisecond))
	eventually(t, "periodic checks", func() bool { return f2.runs.Load() >= 3 })
}

// Clicks during a run share one fresh run after it, never a run per click,
// and never a run that started before the click.
func TestReachRunnerCoalescesCheckNow(t *testing.T) {
	f := &fakeCheck{hold: make(chan struct{})}
	r := newReachRunner(f.run, time.Hour)
	startRunner(t, r)
	eventually(t, "the startup check to begin", func() bool { return f.runs.Load() == 1 })

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- r.CheckNow(t.Context()) }()
	}
	time.Sleep(20 * time.Millisecond) // let every click land during run 1
	f.hold <- struct{}{}              // finish run 1
	f.hold <- struct{}{}              // finish run 2, the one fresh run
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("CheckNow: %v", err)
		}
	}
	if got := r.Latest().Address; got != "run 2" {
		t.Fatalf("after CheckNow: latest %q, want run 2 (the run after the clicks)", got)
	}
	time.Sleep(20 * time.Millisecond)
	if n, most := f.runs.Load(), f.most.Load(); n != 2 || most != 1 {
		t.Fatalf("%d runs, %d at once; want 2 runs, one at a time", n, most)
	}
}

func TestReachRunnerStopsWithContext(t *testing.T) {
	f := &fakeCheck{}
	r := newReachRunner(f.run, time.Hour)
	cancel, done := startRunner(t, r)
	eventually(t, "the startup check", func() bool { return r.Latest().Address == "run 1" })

	f.hold = make(chan struct{}) // the next run blocks until cancelled
	go func() { _ = r.CheckNow(context.Background()) }()
	eventually(t, "the second check to begin", func() bool { return f.runs.Load() == 2 })
	cancel()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("Run did not return after cancel")
	}
	if got := r.Latest().Address; got != "run 1" {
		t.Fatalf("latest after cancel = %q, want run 1 kept (a cancelled run is not a result)", got)
	}
	ctx, stop := context.WithTimeout(context.Background(), wait)
	defer stop()
	if err := r.CheckNow(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("CheckNow after stop = %v (ctx %v), want an immediate error", err, ctx.Err())
	}
}

func TestReachabilityOffWhenConfigMissing(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "cfg", "server_cfg.ini")
	if checker, off := newChecker(missing, "", reachability.TailscaleCLI{}); checker != nil || !strings.Contains(off, "does not exist") {
		t.Fatalf("missing config: checker %v, off %q; want none and a sentence saying it does not exist", checker, off)
	}
	if checker, off := newChecker("", "", reachability.TailscaleCLI{}); checker != nil || off == "" {
		t.Fatalf("no config path: checker %v, off %q; want none and a reason", checker, off)
	}
	cfg := filepath.Join(dir, "server_cfg.ini")
	if err := os.WriteFile(cfg, []byte("[SERVER]\nTCP_PORT=9700\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := reachability.TailscaleCLI{Path: "/usr/bin/tailscale", Socket: "/run/ts.sock"}
	checker, off := newChecker(cfg, "", cli)
	if checker == nil || off != "" || checker.Ports.TCP != 9700 {
		t.Fatalf("valid config: checker %+v, off %q; want ports from the file", checker, off)
	}
	if got, ok := checker.Tailscale.(reachability.TailscaleCLI); !ok || got.Path != cli.Path || got.Socket != cli.Socket {
		t.Fatalf("checker Tailscale = %#v, want %#v", checker.Tailscale, cli)
	}
}

type countingProber struct{ calls atomic.Int32 }

func (p *countingProber) Probe(context.Context) ([]byte, error) {
	p.calls.Add(1)
	return []byte(`{"Profiles":[{"Name":"Private","Enabled":"False"}],"Rules":[]}`), nil
}

// A manual re-check must read the firewall rules again; the timer must not.
func TestReachRunnerManualCheckBypassesFirewallCache(t *testing.T) {
	prober := &countingProber{}
	fw := &reachability.FirewallChecker{Prober: prober}
	ports := reachability.Ports{TCP: 9600, UDP: 9600, HTTP: 8081}
	r := newReachRunner(func(ctx context.Context) reachability.Report {
		fw.Check(ctx, ports)
		return reachability.Report{State: reachability.Reachable}
	}, 20*time.Millisecond)
	startRunner(t, r)
	eventually(t, "timer-driven runs", func() bool { return r.Latest().State == reachability.Reachable })
	time.Sleep(100 * time.Millisecond)
	if got := prober.calls.Load(); got != 1 {
		t.Fatalf("timer-driven runs read the rules %d times, want 1 (cached)", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	if err := r.CheckNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := prober.calls.Load(); got < 2 {
		t.Fatalf("a manual re-check read the rules %d times in total, want at least 2", got)
	}
}

// A request made before Run starts is served by the startup check, not by a
// second check after it.
func TestReachRunnerStartupCheckServesAnEarlierRequest(t *testing.T) {
	f := &fakeCheck{}
	r := newReachRunner(f.run, time.Hour)
	r.kick <- struct{}{}
	startRunner(t, r)
	eventually(t, "the startup check", func() bool { return r.Latest().Address == "run 1" })
	time.Sleep(20 * time.Millisecond)
	if n := f.runs.Load(); n != 1 {
		t.Fatalf("%d runs, want 1: the startup check serves the earlier request", n)
	}
}

// runStatus is a lifecycle status the test moves by hand.
type runStatus struct {
	mu   sync.Mutex
	snap lifecycle.Snapshot
}

func (r *runStatus) Status() lifecycle.Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snap
}

func (r *runStatus) set(state lifecycle.State, since time.Time) {
	r.mu.Lock()
	r.snap = lifecycle.Snapshot{State: state, Since: since}
	r.mu.Unlock()
}

func TestReachabilityIsCheckedAgainEachTimeTheServerEntersRunning(t *testing.T) {
	st := &runStatus{}
	t0 := time.Date(2026, 12, 16, 7, 2, 19, 0, time.UTC)
	st.set(lifecycle.Stopped, t0)
	checks := make(chan time.Time, 8)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		recheckOnRun(ctx, st.Status, func(context.Context) error { checks <- st.Status().Since; return nil }, time.Millisecond)
		close(done)
	}()
	defer func() { cancel(); <-done }()

	expect := func(want time.Time) {
		t.Helper()
		select {
		case got := <-checks:
			if !got.Equal(want) {
				t.Fatalf("checked the run since %v, want %v", got, want)
			}
		case <-time.After(wait):
			t.Fatalf("no check for the run since %v", want)
		}
	}
	quiet := func() {
		t.Helper()
		select {
		case got := <-checks:
			t.Fatalf("unexpected check for the run since %v", got)
		case <-time.After(20 * time.Millisecond):
		}
	}

	quiet() // stopped: nothing to check
	st.set(lifecycle.Starting, t0.Add(30*time.Second))
	quiet()
	run1 := t0.Add(35 * time.Second)
	st.set(lifecycle.Running, run1)
	expect(run1)
	quiet() // once per run, not per poll
	st.set(lifecycle.Stopping, run1.Add(time.Minute))
	run2 := run1.Add(2 * time.Minute)
	st.set(lifecycle.Running, run2) // a restart
	expect(run2)
}

func TestStartReachStopsBothLoops(t *testing.T) {
	f := &fakeCheck{}
	r := newReachRunner(f.run, time.Hour)
	st := &runStatus{}
	st.set(lifecycle.Stopped, time.Now())
	stop := startReach(t.Context(), r, st.Status)
	waitRuns := func(n int32) {
		for deadline := time.Now().Add(wait); f.runs.Load() < n && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
	}
	waitRuns(1) // the startup check
	st.set(lifecycle.Running, time.Now())
	waitRuns(2)
	stop()
	if n := f.runs.Load(); n < 2 {
		t.Fatalf("runs = %d, want the startup check plus one for entering Running", n)
	}
}
