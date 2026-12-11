package lifecycle

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"
)

// ErrClosed is returned by commands sent after Run has returned.
var ErrClosed = errors.New("lifecycle: supervisor is not running")

// historyLimit is how many changes a Snapshot keeps.
const historyLimit = 20

// Snapshot is the published lifecycle status. Since is when State last
// changed, and Cause names the event that changed it. History holds the most
// recent changes, newest first; it lives in memory only.
type Snapshot struct {
	State    State
	Gen      uint64
	LastExit ExitInfo
	LastErr  error
	Since    time.Time
	Cause    string
	History  []Change
	Metrics  Metrics
}

// Change is one recorded state change. Exit is set when a process exit caused
// it, and Err when a failed launch did.
type Change struct {
	From, To State
	Gen      uint64
	Cause    string
	At       time.Time
	Exit     ExitInfo
	Err      error
}

// Supervisor owns one Machine in its Run goroutine. Commands and process
// observations reach it through one channel, so they apply one at a time.
type Supervisor struct {
	adapter Adapter
	log     *slog.Logger
	now     func() time.Time
	inbox   chan message
	done    chan struct{}
	status  atomic.Pointer[Snapshot]
}

type message struct {
	event  Event
	handle Handle       // set on Launched
	reply  chan Outcome // set on commands
}

// attempt is the process attempt for the machine's current generation.
type attempt struct {
	cancel context.CancelFunc
	handle Handle
}

func New(adapter Adapter, log *slog.Logger, now func() time.Time) *Supervisor {
	s := &Supervisor{
		adapter: adapter,
		log:     log,
		now:     now,
		inbox:   make(chan message),
		done:    make(chan struct{}),
	}
	s.status.Store(&Snapshot{State: Stopped, Since: now()})
	return s
}

// Status returns the latest published snapshot. The caller owns its History
// and Metrics.
func (s *Supervisor) Status() Snapshot {
	snap := *s.status.Load()
	snap.History = slices.Clone(snap.History)
	snap.Metrics.Transitions = cloneTransitions(snap.Metrics.Transitions)
	return snap
}

func (s *Supervisor) Start(ctx context.Context) (Outcome, error) { return s.command(ctx, Start{}) }
func (s *Supervisor) Stop(ctx context.Context) (Outcome, error)  { return s.command(ctx, Stop{}) }
func (s *Supervisor) Retry(ctx context.Context) (Outcome, error) { return s.command(ctx, Retry{}) }

func (s *Supervisor) command(ctx context.Context, e Event) (Outcome, error) {
	reply := make(chan Outcome, 1)
	select {
	case s.inbox <- message{event: e, reply: reply}:
		return <-reply, nil
	case <-s.done:
		return Outcome{}, ErrClosed
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}

// Run applies events until ctx ends. Call it once. A process still running
// when Run returns is left running.
func (s *Supervisor) Run(ctx context.Context) {
	defer close(s.done)
	var m Machine
	var cur attempt
	for {
		var msg message
		select {
		case <-ctx.Done():
			return
		case msg = <-s.inbox:
		}

		if msg.handle != nil {
			cur.handle = msg.handle
		}
		next, effects, out := Transition(m, msg.event)
		s.record(m, next, msg.event, out)
		for _, eff := range effects {
			switch eff := eff.(type) {
			case Launch:
				cur = s.launch(ctx, eff.Gen)
			case CancelLaunch:
				cur.cancel()
				if cur.handle != nil { // launched, but not ready yet
					s.terminate(cur.handle, eff.Gen)
				}
			case Terminate:
				s.terminate(cur.handle, eff.Gen)
			}
		}
		m = next
		if msg.reply != nil {
			msg.reply <- out
		}
	}
}

func (s *Supervisor) terminate(h Handle, gen uint64) {
	if err := h.Terminate(); err != nil {
		s.log.Warn("lifecycle terminate failed", "gen", gen, "error", err)
	}
}

// launch runs one process attempt. Its goroutine posts the attempt's
// observations in order: Launched, then Ready if the process reports it before
// it ends, and the terminal one (LaunchFailed or Exited) last.
func (s *Supervisor) launch(ctx context.Context, gen uint64) attempt {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		h, err := s.adapter.Launch(ctx)
		cancel()
		if err != nil {
			s.post(message{event: LaunchFailed{Gen: gen, Err: err}})
			return
		}
		s.post(message{event: Launched{Gen: gen}, handle: h})
		exited := make(chan ExitInfo, 1)
		go func() { exited <- h.Wait() }()
		select {
		case <-h.Ready():
			s.post(message{event: Ready{Gen: gen}})
			s.post(message{event: Exited{Gen: gen, Exit: <-exited}})
		case exit := <-exited:
			s.post(message{event: Exited{Gen: gen, Exit: exit}})
		}
	}()
	return attempt{cancel: cancel}
}

func (s *Supervisor) post(msg message) {
	select {
	case s.inbox <- msg:
	case <-s.done:
	}
}

// record logs the event and publishes the new snapshot. Logs come first so a
// reader who sees the snapshot also sees its log lines.
func (s *Supervisor) record(prev, next Machine, e Event, out Outcome) {
	name, isCommand := e.kind().String(), e.kind().isCommand()
	switch {
	case out.Kind == NoOp:
		s.log.Debug("lifecycle event ignored", "event", name, "gen", prev.Gen)
	case out.Kind == Rejected && isCommand:
		s.log.Info("lifecycle command rejected", "command", name, "state", prev.State.String(), "reason", out.Reason)
	case out.Kind == Rejected:
		s.log.Warn("lifecycle observation rejected", "event", name, "state", prev.State.String(), "reason", out.Reason)
	case isCommand:
		s.log.Info("lifecycle command accepted", "command", name, "gen", next.Gen)
	}
	if out.Kind != Applied {
		return
	}

	prevSnap := s.status.Load()
	snap := Snapshot{
		State: next.State, Gen: next.Gen, LastExit: next.LastExit, LastErr: next.LastErr,
		Since: prevSnap.Since, Cause: prevSnap.Cause, History: prevSnap.History,
		Metrics: prevSnap.Metrics,
	}
	if next.State != prev.State {
		change := Change{From: prev.State, To: next.State, Gen: next.Gen, Cause: name, At: s.now()}
		switch e := e.(type) {
		case Exited:
			change.Exit = e.Exit
		case LaunchFailed:
			change.Err = e.Err
		}
		snap.Since, snap.Cause = change.At, name
		// A new slice each time: published snapshots never share a mutable array.
		snap.History = append([]Change{change}, prevSnap.History[:min(len(prevSnap.History), historyLimit-1)]...)
		snap.Metrics = updateMetrics(prevSnap.Metrics, prevSnap, change)

		attrs := []any{"from", prev.State.String(), "to", next.State.String(), "gen", next.Gen, "cause", name}
		if next.State == Failed {
			attrs = append(attrs, "exit_code", next.LastExit.Code, "exit_error", next.LastExit.Err, "launch_error", next.LastErr)
		}
		s.log.Info("lifecycle transition", attrs...)
	}
	s.status.Store(&snap)
}

func cloneTransitions(src map[StateTransition]uint64) map[StateTransition]uint64 {
	if src == nil {
		return nil
	}
	dst := make(map[StateTransition]uint64, len(src))
	for transition, count := range src {
		dst[transition] = count
	}
	return dst
}
