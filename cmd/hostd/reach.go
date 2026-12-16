package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
)

// reachEvery is how often hostd checks reachability on its own. The screen
// polls no faster, so a shorter interval would only spend probes.
const reachEvery = 60 * time.Second

var errReachStopped = errors.New("reachability checks stopped")

// reachRunner runs one reachability check at a time: at startup, every
// interval, and when asked. It publishes the latest report for readers that
// must not wait on a check.
type reachRunner struct {
	check func(context.Context) reachability.Report
	every time.Duration
	kick  chan struct{} // holds at most one pending request
	done  chan struct{} // closed when Run returns

	mu     sync.Mutex
	latest reachability.Report
	next   chan struct{} // closed when the next run to start has finished
}

func newReachRunner(check func(context.Context) reachability.Report, every time.Duration) *reachRunner {
	return &reachRunner{
		check:  check,
		every:  every,
		kick:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		latest: reachability.Report{State: reachability.Unknown},
		next:   make(chan struct{}),
	}
}

// Latest returns the last finished report, Unknown before the first.
func (r *reachRunner) Latest() reachability.Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latest
}

// CheckNow asks for a check and waits for one that starts after the call.
// Calls made while a check runs share the single check that follows it.
func (r *reachRunner) CheckNow(ctx context.Context) error {
	r.mu.Lock()
	next := r.next
	select {
	case r.kick <- struct{}{}:
	default: // a request is already pending; it serves this call too
	}
	r.mu.Unlock()
	select {
	case <-next:
		return nil
	case <-r.done:
		return errReachStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run checks until ctx ends. A check cut short by ctx is not published.
func (r *reachRunner) Run(ctx context.Context) {
	defer close(r.done)
	forced := false
	timer := time.NewTimer(r.every)
	defer timer.Stop()
	for {
		r.mu.Lock()
		finished := r.next
		r.next = make(chan struct{})
		select {
		case <-r.kick: // requested before this run started: this run serves it
			forced = true
		default:
		}
		r.mu.Unlock()

		report := r.check(freshIf(ctx, forced))
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		r.latest = report
		r.mu.Unlock()
		close(finished)

		timer.Reset(r.every)
		forced = false
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-r.kick:
			forced = true
		}
	}
}

// runPoll is how often hostd looks for the server entering Running, to check
// reachability again at once.
const runPoll = time.Second

// startReach runs the checks in the background, plus a fresh one each time
// the server enters Running, and returns the function that stops both and
// waits.
func startReach(ctx context.Context, reach *reachRunner, status func() lifecycle.Snapshot) (stop func()) {
	ctx, end := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { reach.Run(ctx) })
	wg.Go(func() { recheckOnRun(ctx, status, reach.CheckNow, runPoll) })
	return func() { end(); wg.Wait() }
}

// recheckOnRun calls check each time the server enters Running, a new run
// told apart by its Since, so a report taken while the server was down does
// not stand until the next interval. It returns when ctx ends.
func recheckOnRun(ctx context.Context, status func() lifecycle.Snapshot, check func(context.Context) error, poll time.Duration) {
	var checked time.Time // Since of the run last checked
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if s := status(); s.State == lifecycle.Running && !s.Since.Equal(checked) {
			checked = s.Since
			_ = check(ctx) // a check cut short by ctx ends the loop below
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// freshIf makes the check ignore cached firewall rules when an operator
// asked for it.
func freshIf(ctx context.Context, forced bool) context.Context {
	if forced {
		return reachability.ForceFreshFirewall(ctx)
	}
	return ctx
}

// newChecker reads the game ports from the server config at path. Without
// them it returns no checker and one sentence saying why checks are off.
func newChecker(path, program string, tailscale reachability.TailscaleCLI) (*reachability.Checker, string) {
	if path == "" {
		return nil, "Reachability checks are off because hostd was not told where server_cfg.ini is; pass -server-cfg or -server-dir."
	}
	ports, err := reachability.LoadServerConfig(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Sprintf("Reachability checks are off because %s does not exist.", path)
	case err != nil:
		return nil, fmt.Sprintf("Reachability checks are off because %s could not be read (%v).", path, errors.Unwrap(err))
	}
	return &reachability.Checker{Tailscale: tailscale, Ports: ports, Firewall: reachability.NewFirewallChecker(program)}, ""
}
