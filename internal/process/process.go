// Package process implements lifecycle.Adapter with a real operating system
// process started through os/exec.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// DefaultStopGrace is how long Terminate waits for a graceful exit before it
// kills the process, when Config.StopGrace is zero.
const DefaultStopGrace = 10 * time.Second

// Config describes the process to launch. Nil Env inherits this process's
// environment; nil Stdout or Stderr discards that stream.
type Config struct {
	Path      string
	Dir       string
	Args      []string
	Env       []string
	Stdout    io.Writer
	Stderr    io.Writer
	StopGrace time.Duration
}

// Adapter launches the configured process. It is safe for concurrent use.
type Adapter struct {
	cfg Config
}

func New(cfg Config) (*Adapter, error) {
	if !filepath.IsAbs(cfg.Path) {
		return nil, fmt.Errorf("process: Path must be absolute, got %q", cfg.Path)
	}
	if cfg.StopGrace < 0 {
		return nil, fmt.Errorf("process: StopGrace must not be negative, got %v", cfg.StopGrace)
	}
	if cfg.StopGrace == 0 {
		cfg.StopGrace = DefaultStopGrace
	}
	return &Adapter{cfg: cfg}, nil
}

// Launch starts the process and returns once it is running. ctx only guards
// the start: the process outlives it.
func (a *Adapter) Launch(ctx context.Context) (lifecycle.Handle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Launching the operator-configured server executable is this adapter's job;
	// Path and Args come from host configuration, never from a remote caller.
	cmd := exec.Command(a.cfg.Path, a.cfg.Args...) //nolint:gosec,noctx // G204: see above; noctx: the process must outlive Launch's ctx (Adapter contract)
	cmd.Dir = a.cfg.Dir
	cmd.Env = a.cfg.Env
	cmd.Stdout = a.cfg.Stdout
	cmd.Stderr = a.cfg.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &handle{proc: cmd.Process, grace: a.cfg.StopGrace, ready: make(chan struct{}), done: make(chan struct{})}
	close(h.ready) // no readiness probe: alive is ready
	go func() {
		err := cmd.Wait()
		h.exit = exitInfo(cmd.ProcessState, err, time.Now())
		close(h.done)
	}()
	return h, nil
}

// handle is a launched process. A goroutine started by Launch reaps it, so
// the process never lingers as a zombie whether or not anyone calls Wait.
type handle struct {
	proc  *os.Process
	grace time.Duration
	ready chan struct{}
	done  chan struct{} // closed once exit is set
	exit  lifecycle.ExitInfo
	stop  sync.Once
}

func (h *handle) Ready() <-chan struct{} { return h.ready }

func (h *handle) Wait() lifecycle.ExitInfo {
	<-h.done
	return h.exit
}

// Terminate asks the process to stop and kills it if it is still running
// after the grace period. Only the first call acts.
func (h *handle) Terminate() error {
	var err error
	h.stop.Do(func() {
		if err = interrupt(h.proc); errors.Is(err, os.ErrProcessDone) {
			err = nil
		}
		go h.killAfterGrace()
	})
	return err
}

func (h *handle) killAfterGrace() {
	timer := time.NewTimer(h.grace)
	defer timer.Stop()
	select {
	case <-h.done:
	case <-timer.C:
		// A failed Kill means the process already exited; done closes either way.
		_ = h.proc.Kill()
	}
}

// exitInfo reports a process that ran to exit by its code alone. A process
// killed by a signal has code -1 and the wait error describing the signal.
func exitInfo(state *os.ProcessState, err error, at time.Time) lifecycle.ExitInfo {
	code := -1
	if state != nil {
		code = state.ExitCode()
	}
	var exitErr *exec.ExitError
	if code >= 0 && errors.As(err, &exitErr) {
		err = nil
	}
	return lifecycle.ExitInfo{Code: code, Err: err, At: at}
}
