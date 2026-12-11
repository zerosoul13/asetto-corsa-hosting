// Package process implements lifecycle.Adapter with a real operating system
// process started through os/exec.
package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// DefaultStopGrace is how long Terminate waits for a graceful exit before it
// kills the process, when Config.StopGrace is zero.
const DefaultStopGrace = 10 * time.Second

// DefaultReadyTimeout is how long a launched process has to print a line that
// matches Config.ReadyPattern, when Config.ReadyTimeout is zero.
const DefaultReadyTimeout = 60 * time.Second

// ErrNotReady is the exit error of a process killed because no line of its
// output matched Config.ReadyPattern in time.
var ErrNotReady = errors.New("not ready")

// waitDelay bounds how long Wait waits for the output pipes once the process
// has exited, so a grandchild that inherited them cannot hang Wait.
const waitDelay = 2 * time.Second

// maxLine is the longest output line the readiness probe matches. Longer
// lines still pass through to Stdout and Stderr.
const maxLine = 64 << 10

// Config describes the process to launch. Nil Env inherits this process's
// environment; nil Stdout or Stderr discards that stream.
//
// With a ReadyPattern, the process is ready once a line of its stdout or
// stderr matches it, and is killed if none matches within ReadyTimeout.
// Without one, the process is ready as soon as it starts.
type Config struct {
	Path         string
	Dir          string
	Args         []string
	Env          []string
	Stdout       io.Writer
	Stderr       io.Writer
	StopGrace    time.Duration
	ReadyPattern *regexp.Regexp
	ReadyTimeout time.Duration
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
	if cfg.ReadyTimeout < 0 {
		return nil, fmt.Errorf("process: ReadyTimeout must not be negative, got %v", cfg.ReadyTimeout)
	}
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = DefaultReadyTimeout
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
	cmd.WaitDelay = waitDelay
	h := &handle{grace: a.cfg.StopGrace, ready: make(chan struct{}), done: make(chan struct{})}
	probe := a.cfg.ReadyPattern
	if probe == nil {
		cmd.Stdout, cmd.Stderr = a.cfg.Stdout, a.cfg.Stderr
		close(h.ready)
	} else {
		var once sync.Once
		markReady := func() { once.Do(func() { close(h.ready) }) }
		cmd.Stdout = &lineMatcher{dst: a.cfg.Stdout, re: probe, match: markReady}
		cmd.Stderr = &lineMatcher{dst: a.cfg.Stderr, re: probe, match: markReady}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h.proc = cmd.Process
	go func() {
		err := cmd.Wait()
		exit := exitInfo(cmd.ProcessState, err, time.Now())
		if h.notReady.Load() {
			exit.Err = fmt.Errorf("%w within %ss", ErrNotReady, strconv.FormatFloat(a.cfg.ReadyTimeout.Seconds(), 'f', -1, 64))
		}
		h.exit = exit
		close(h.done)
	}()
	if probe != nil {
		go h.killUnlessReady(a.cfg.ReadyTimeout)
	}
	return h, nil
}

// handle is a launched process. A goroutine started by Launch reaps it, so
// the process never lingers as a zombie whether or not anyone calls Wait.
type handle struct {
	proc     *os.Process
	grace    time.Duration
	ready    chan struct{}
	notReady atomic.Bool   // set before the readiness timeout kills the process
	done     chan struct{} // closed once exit is set
	exit     lifecycle.ExitInfo
	stop     sync.Once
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

// killUnlessReady kills the process if it is still running and not ready
// once timeout has passed.
func (h *handle) killUnlessReady(timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-h.ready:
	case <-h.done:
	case <-timer.C:
		h.notReady.Store(true)
		// A failed Kill means the process already exited; done closes either way.
		_ = h.proc.Kill()
	}
}

// lineMatcher passes a stream through to dst unchanged and calls match for
// each complete line that re matches, without its line ending. It checks a
// line before passing it on, so match has run by the time dst sees the line.
// A line longer than maxLine is passed on but never matched.
type lineMatcher struct {
	dst   io.Writer
	re    *regexp.Regexp
	match func()
	line  []byte
	long  bool // the current line has outgrown maxLine
}

func (m *lineMatcher) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		end := bytes.IndexByte(rest, '\n')
		part := rest
		if end >= 0 {
			part = rest[:end]
		}
		if m.long || len(m.line)+len(part) > maxLine {
			m.line, m.long = m.line[:0], true
		} else {
			m.line = append(m.line, part...)
		}
		if end < 0 {
			break
		}
		if !m.long && m.re.Match(bytes.TrimSuffix(m.line, []byte("\r"))) {
			m.match()
		}
		m.line, m.long = m.line[:0], false
		rest = rest[end+1:]
	}
	if m.dst == nil {
		return len(p), nil
	}
	return m.dst.Write(p)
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
