// Package lifecycle supervises one game server process: a pure transition
// reducer, the adapter port that launches the process, and the supervisor
// actor that serializes commands and process observations.
package lifecycle

import (
	"errors"
	"strconv"
	"time"
)

// State is the observed lifecycle state of the server process.
type State uint8

const (
	Stopped State = iota
	Starting
	Running
	Stopping
	Failed
)

func (s State) String() string {
	switch s {
	case Stopped:
		return "Stopped"
	case Starting:
		return "Starting"
	case Running:
		return "Running"
	case Stopping:
		return "Stopping"
	case Failed:
		return "Failed"
	}
	return "State(" + strconv.Itoa(int(s)) + ")"
}

// ExitInfo describes how a launched process ended.
type ExitInfo struct {
	Code int
	Err  error
	At   time.Time
}

// Machine is the whole lifecycle state. Gen identifies the current process
// attempt; observations from any other attempt are stale.
type Machine struct {
	State    State
	Gen      uint64
	LastExit ExitInfo
	LastErr  error
}

// Event is a command from an operator or an observation of the process.
type Event interface{ kind() eventKind }

type (
	Start        struct{}
	Stop         struct{}
	Retry        struct{}
	Launched     struct{ Gen uint64 }
	Ready        struct{ Gen uint64 }
	LaunchFailed struct {
		Gen uint64
		Err error
	}
	Exited struct {
		Gen  uint64
		Exit ExitInfo
	}
)

type eventKind uint8

const (
	evStart eventKind = iota
	evStop
	evRetry
	evLaunched
	evLaunchFailed
	evExited
	evReady
)

func (k eventKind) String() string {
	return [...]string{"Start", "Stop", "Retry", "Launched", "LaunchFailed", "Exited", "Ready"}[k]
}

func (k eventKind) isCommand() bool { return k <= evRetry }

func (Start) kind() eventKind        { return evStart }
func (Stop) kind() eventKind         { return evStop }
func (Retry) kind() eventKind        { return evRetry }
func (Launched) kind() eventKind     { return evLaunched }
func (LaunchFailed) kind() eventKind { return evLaunchFailed }
func (Exited) kind() eventKind       { return evExited }
func (Ready) kind() eventKind        { return evReady }

// Effect is work the supervisor must perform after a transition.
type Effect interface{ isEffect() }

type (
	Launch       struct{ Gen uint64 }
	CancelLaunch struct{ Gen uint64 }
	Terminate    struct{ Gen uint64 }
)

func (Launch) isEffect()       {}
func (CancelLaunch) isEffect() {}
func (Terminate) isEffect()    {}

// OutcomeKind tells a caller what an event did.
type OutcomeKind uint8

const (
	Applied OutcomeKind = iota
	NoOp
	Rejected
)

func (k OutcomeKind) String() string {
	return [...]string{"Applied", "NoOp", "Rejected"}[k]
}

// Outcome is the result of one event. Reason is set only when Rejected.
type Outcome struct {
	Kind   OutcomeKind
	Reason error
}

var (
	ErrRetryRequired   = errors.New("lifecycle: server failed; use retry")
	ErrNotFailed       = errors.New("lifecycle: retry is only valid after a failure")
	ErrStopping        = errors.New("lifecycle: server is stopping")
	ErrUnexpectedEvent = errors.New("lifecycle: observation not valid in this state")
)

type rule struct {
	outcome    OutcomeKind
	reason     error
	next       State
	newAttempt bool                    // Gen++, clear failure details, emit Launch
	effect     func(gen uint64) Effect // nil when the rule has no effect
}

func to(s State) rule                          { return rule{next: s} }
func reject(err error) rule                    { return rule{outcome: Rejected, reason: err} }
func then(s State, e func(uint64) Effect) rule { return rule{next: s, effect: e} }
func cancelLaunch(gen uint64) Effect           { return CancelLaunch{Gen: gen} }
func terminate(gen uint64) Effect              { return Terminate{Gen: gen} }

var noop = rule{outcome: NoOp}
var launchAttempt = rule{next: Starting, newAttempt: true}

// table is the complete lifecycle contract. A pair missing from it is an
// observation the supervisor can never produce, and is rejected.
var table = map[State]map[eventKind]rule{
	Stopped: {
		evStart: launchAttempt,
		evStop:  noop,
		evRetry: reject(ErrNotFailed),
	},
	Starting: { // until the launched process reports ready
		evStart:        noop,
		evStop:         then(Stopping, cancelLaunch),
		evRetry:        reject(ErrNotFailed),
		evLaunched:     to(Starting),
		evReady:        to(Running),
		evLaunchFailed: to(Failed),
		evExited:       to(Failed),
	},
	Running: {
		evStart:  noop,
		evStop:   then(Stopping, terminate),
		evRetry:  reject(ErrNotFailed),
		evExited: to(Failed), // no automatic restart
	},
	Stopping: {
		evStart:        reject(ErrStopping),
		evStop:         noop,
		evRetry:        reject(ErrNotFailed),
		evLaunched:     then(Stopping, terminate),
		evReady:        noop, // already being stopped
		evLaunchFailed: to(Stopped),
		evExited:       to(Stopped),
	},
	Failed: {
		evStart: reject(ErrRetryRequired),
		evStop:  to(Stopped),
		evRetry: launchAttempt,
	},
}

// Transition applies one event to m. It is pure: the caller executes the
// returned effects.
func Transition(m Machine, e Event) (Machine, []Effect, Outcome) {
	if gen, ok := observedGen(e); ok && gen != m.Gen {
		return m, nil, Outcome{Kind: NoOp}
	}
	r, ok := table[m.State][e.kind()]
	if !ok {
		r = reject(ErrUnexpectedEvent)
	}
	if r.outcome != Applied {
		return m, nil, Outcome{Kind: r.outcome, Reason: r.reason}
	}

	m.State = r.next
	var effects []Effect
	if r.newAttempt {
		m.Gen++
		m.LastExit, m.LastErr = ExitInfo{}, nil
		effects = append(effects, Launch{Gen: m.Gen})
	}
	if r.effect != nil {
		effects = append(effects, r.effect(m.Gen))
	}
	switch e := e.(type) {
	case LaunchFailed:
		m.LastErr = e.Err
	case Exited:
		m.LastExit = e.Exit
	}
	return m, effects, Outcome{Kind: Applied}
}

func observedGen(e Event) (uint64, bool) {
	switch e := e.(type) {
	case Launched:
		return e.Gen, true
	case Ready:
		return e.Gen, true
	case LaunchFailed:
		return e.Gen, true
	case Exited:
		return e.Gen, true
	}
	return 0, false
}
