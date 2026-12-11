// Package lifecycletest provides a fake lifecycle.Adapter whose launches and
// process exits are driven step by step by the test.
package lifecycletest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// Timeout bounds every wait in this package.
const Timeout = 5 * time.Second

var errClosed = errors.New("lifecycletest: adapter closed")

// Adapter blocks each Launch until the test resolves it with Succeed or Fail.
type Adapter struct {
	launches chan *PendingLaunch
	closed   chan struct{}
}

// NewAdapter returns an adapter that releases every blocked call when t ends.
func NewAdapter(t testing.TB) *Adapter {
	a := &Adapter{launches: make(chan *PendingLaunch), closed: make(chan struct{})}
	t.Cleanup(func() { close(a.closed) })
	return a
}

func (a *Adapter) Launch(ctx context.Context) (lifecycle.Handle, error) {
	l := &PendingLaunch{ctx: ctx, closed: a.closed, result: make(chan result, 1)}
	select {
	case a.launches <- l:
	case <-a.closed:
		return nil, errClosed
	}
	select {
	case r := <-l.result:
		if r.err != nil {
			return nil, r.err
		}
		return r.process, nil
	case <-a.closed:
		return nil, errClosed
	}
}

// NextLaunch waits for the supervisor to call Launch.
func (a *Adapter) NextLaunch(t testing.TB) *PendingLaunch {
	t.Helper()
	select {
	case l := <-a.launches:
		return l
	case <-time.After(Timeout):
		t.Fatal("lifecycletest: no launch requested")
		return nil
	}
}

type result struct {
	process *Process
	err     error
}

// PendingLaunch is a Launch call the test has not resolved yet. It ignores
// cancellation until the test calls Fail, so a test can model an adapter that
// returns a live process after the launch was cancelled.
type PendingLaunch struct {
	ctx    context.Context
	closed chan struct{}
	result chan result
}

// Cancelled is closed when the supervisor abandons this launch.
func (l *PendingLaunch) Cancelled() <-chan struct{} { return l.ctx.Done() }

// Succeed returns a live process from Launch. It is not ready until the test
// calls ReportReady.
func (l *PendingLaunch) Succeed() *Process {
	p := &Process{
		exit:       make(chan lifecycle.ExitInfo, 1),
		ready:      make(chan struct{}),
		watched:    make(chan struct{}),
		terminated: make(chan struct{}),
		closed:     l.closed,
	}
	l.result <- result{process: p}
	return p
}

// Fail makes Launch return err.
func (l *PendingLaunch) Fail(err error) { l.result <- result{err: err} }

// Process is a fake running process. It is ready only when the test calls
// ReportReady, and exits only when the test calls Exit.
type Process struct {
	exit       chan lifecycle.ExitInfo
	ready      chan struct{}
	readyOnce  sync.Once
	watched    chan struct{}
	watchOnce  sync.Once
	terminated chan struct{}
	once       sync.Once
	closed     chan struct{}
}

func (p *Process) Ready() <-chan struct{} {
	p.watchOnce.Do(func() { close(p.watched) })
	return p.ready
}

// ReportReady makes the process report that it is ready.
func (p *Process) ReportReady() { p.readyOnce.Do(func() { close(p.ready) }) }

// Watched is closed once the supervisor starts waiting for the process to
// report ready, which it does only after it has posted Launched.
func (p *Process) Watched() <-chan struct{} { return p.watched }

func (p *Process) Wait() lifecycle.ExitInfo {
	select {
	case e := <-p.exit:
		return e
	case <-p.closed:
		return lifecycle.ExitInfo{}
	}
}

func (p *Process) Terminate() error {
	p.once.Do(func() { close(p.terminated) })
	return nil
}

// Terminated is closed once the supervisor asks the process to stop.
func (p *Process) Terminated() <-chan struct{} { return p.terminated }

// Exit ends the process with info. Call it at most once.
func (p *Process) Exit(info lifecycle.ExitInfo) { p.exit <- info }
