package web

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
)

// SteadyRefresh is the only automatic refresh interval in a steady state.
// ActiveRefresh is the short poll used while a transition or a command is in
// flight, and nowhere else.
const (
	SteadyRefresh = 60 * time.Second
	ActiveRefresh = time.Second
)

// view is the screen's model of one snapshot. The page template renders it,
// /api/status serves it, and the page script applies it, so all three agree.
type view struct {
	State        string    `json:"state"`
	Tone         string    `json:"tone"` // idle, busy, ok or bad
	Transitional bool      `json:"transitional"`
	Gen          uint64    `json:"gen"`
	Since        time.Time `json:"since"`
	Cause        string    `json:"cause"`
	CauseLabel   string    `json:"causeLabel"`
	ObservedAt   time.Time `json:"observedAt"`
	LastExit     *exitView `json:"lastExit"`
	LastError    *string   `json:"lastError"`
	Failure      string    `json:"failure"` // one line, set only when Failed
	Actions      actions   `json:"actions"`
	Reachability string    `json:"reachability"`
	History      []change  `json:"history"`
	PollSeconds  int       `json:"pollSeconds"`
}

type exitView struct {
	Code  int       `json:"code"`
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at"`
}

// actions are the commands the supervisor would apply right now.
type actions struct {
	Start bool `json:"start"`
	Stop  bool `json:"stop"`
	Retry bool `json:"retry"`
}

type change struct {
	From       string    `json:"from"`
	To         string    `json:"to"`
	ToTone     string    `json:"toTone"`
	Gen        uint64    `json:"gen"`
	Cause      string    `json:"cause"`
	CauseLabel string    `json:"causeLabel"`
	At         time.Time `json:"at"`
	Detail     string    `json:"detail"`
}

var tones = map[lifecycle.State]string{
	lifecycle.Stopped:  "idle",
	lifecycle.Starting: "busy",
	lifecycle.Running:  "ok",
	lifecycle.Stopping: "busy",
	lifecycle.Failed:   "bad",
}

var causeLabels = map[string]string{
	"":             "hostd started",
	"Start":        "Start requested",
	"Stop":         "Stop requested",
	"Retry":        "Retry requested",
	"Ready":        "Ready reported",
	"LaunchFailed": "Launch failed",
	"Exited":       "Process exited",
}

func newView(s lifecycle.Snapshot, now time.Time) view {
	v := view{
		State:        s.State.String(),
		Tone:         tones[s.State],
		Transitional: s.State == lifecycle.Starting || s.State == lifecycle.Stopping,
		Gen:          s.Gen,
		Since:        s.Since,
		Cause:        s.Cause,
		CauseLabel:   causeLabels[s.Cause],
		ObservedAt:   now,
		Actions: actions{
			Start: applies(s, lifecycle.Start{}),
			Stop:  applies(s, lifecycle.Stop{}),
			Retry: applies(s, lifecycle.Retry{}),
		},
		Reachability: "Unknown", // no probe yet; never derived from State
		History:      make([]change, len(s.History)),
		PollSeconds:  int(SteadyRefresh / time.Second),
	}
	if v.Transitional {
		v.PollSeconds = int(ActiveRefresh / time.Second)
	}
	if s.LastExit != (lifecycle.ExitInfo{}) {
		v.LastExit = &exitView{Code: s.LastExit.Code, At: s.LastExit.At}
		if s.LastExit.Err != nil {
			v.LastExit.Error = s.LastExit.Err.Error()
		}
	}
	if s.LastErr != nil {
		msg := s.LastErr.Error()
		v.LastError = &msg
	}
	if s.State == lifecycle.Failed {
		v.Failure = failureText(s.LastExit, s.LastErr)
	}
	for i, c := range s.History {
		v.History[i] = change{
			From: c.From.String(), To: c.To.String(), ToTone: tones[c.To], Gen: c.Gen,
			Cause: c.Cause, CauseLabel: causeLabels[c.Cause], At: c.At,
		}
		if c.Exit != (lifecycle.ExitInfo{}) || c.Err != nil {
			v.History[i].Detail = exitDetail(c.Exit, c.Err)
		}
	}
	return v
}

// applies asks the lifecycle table whether e would act in s, so the screen
// never keeps a second copy of the rules.
func applies(s lifecycle.Snapshot, e lifecycle.Event) bool {
	_, _, out := lifecycle.Transition(lifecycle.Machine{State: s.State, Gen: s.Gen}, e)
	return out.Kind == lifecycle.Applied
}

func failureText(exit lifecycle.ExitInfo, launchErr error) string {
	switch {
	case launchErr != nil:
		return "Launch failed: " + launchErr.Error()
	case errors.Is(exit.Err, process.ErrNotReady):
		msg := exit.Err.Error() // "not ready within 60s"
		return strings.ToUpper(msg[:1]) + msg[1:] + ". Check the server log."
	case exit.Code >= 0:
		return "Exited with code " + strconv.Itoa(exit.Code)
	case exit.Err != nil:
		return "Ended by " + exit.Err.Error()
	}
	return "Ended abnormally"
}

// exitDetail describes how an attempt ended without judging it: the same exit
// is a failure while Running and expected while Stopping.
func exitDetail(exit lifecycle.ExitInfo, launchErr error) string {
	switch {
	case launchErr != nil:
		return launchErr.Error()
	case exit.Code >= 0:
		return "exit code " + strconv.Itoa(exit.Code)
	case exit.Err != nil:
		return exit.Err.Error()
	}
	return ""
}

// notice is the feedback shown after a command.
type notice struct {
	Text string `json:"text"`
	Tone string `json:"tone"` // info, ok or bad
}

// notices holds every message a command can produce. A form submission
// redirects with only the key, so the page never echoes caller text.
var notices = map[string]notice{
	// Applied notices state only that the command was accepted: the process may
	// have moved on by the time the page renders, and the card shows progress.
	"start-applied":    {"Start accepted.", "info"},
	"retry-applied":    {"Retry accepted.", "info"},
	"stop-applied":     {"Stop accepted.", "info"},
	"stopped":          {"Server stopped.", "ok"},
	"already-starting": {"Already starting.", "info"},
	"already-running":  {"Already running.", "info"},
	"already-stopping": {"Already stopping.", "info"},
	"already-stopped":  {"Already stopped.", "info"},
	"retry-required":   {"Server failed. Use Retry.", "bad"},
	"stopping":         {"Server is stopping. Start it again once it has stopped.", "bad"},
	"not-failed":       {"Retry is only available after a failure.", "bad"},
	"nothing-to-do":    {"Nothing to do in the current state.", "info"},
	"unavailable":      {"The supervisor is not running. Restart hostd.", "bad"},
}

var rejections = []struct {
	err error
	key string
}{
	{lifecycle.ErrRetryRequired, "retry-required"},
	{lifecycle.ErrStopping, "stopping"},
	{lifecycle.ErrNotFailed, "not-failed"},
}

// noticeKey names the notice for a command's outcome, given the state the
// supervisor reported right after it.
func noticeKey(action string, out lifecycle.Outcome, state lifecycle.State) string {
	key := action + "-applied"
	switch {
	case out.Kind == lifecycle.NoOp:
		key = "already-" + strings.ToLower(state.String())
	case out.Kind == lifecycle.Rejected:
		key = "nothing-to-do"
		for _, r := range rejections {
			if errors.Is(out.Reason, r.err) {
				key = r.key
			}
		}
	case state == lifecycle.Stopped: // Stop from Failed applies at once
		key = "stopped"
	}
	if _, ok := notices[key]; !ok {
		return "nothing-to-do"
	}
	return key
}
