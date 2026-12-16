package web

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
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
	State         string       `json:"state"`
	Invite        string       `json:"invite,omitempty"`
	TailnetInvite string       `json:"tailnetInvite,omitempty"`
	Tone          string       `json:"tone"` // idle, busy, ok or bad
	Transitional  bool         `json:"transitional"`
	Gen           uint64       `json:"gen"`
	Since         time.Time    `json:"since"`
	Cause         string       `json:"cause"`
	CauseLabel    string       `json:"causeLabel"`
	ObservedAt    time.Time    `json:"observedAt"`
	LastExit      *exitView    `json:"lastExit"`
	LastError     *string      `json:"lastError"`
	Failure       string       `json:"failure"` // one line, set only when Failed
	Actions       actions      `json:"actions"`
	Reachability  reachView    `json:"reachability"`
	Platform      platformView `json:"platform"`
	History       []change     `json:"history"`
	PollSeconds   int          `json:"pollSeconds"`
	Players       string       `json:"players"`  // "3 of 18" or Unknown
	Session       string       `json:"session"`  // "Race" or Unknown
	Applying      bool         `json:"applying"` // a config change is restarting the server
	Apply         *applyView   `json:"apply"`    // the last config change, if any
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

type contentOriginCount struct {
	Label string
	Count int
	Tone  string
}

func contentCounts(inv content.Inventory) []contentOriginCount {
	counts := map[content.Origin]int{}
	for _, car := range inv.Cars {
		counts[car.Origin]++
	}
	for _, track := range inv.Tracks {
		counts[track.Origin]++
	}
	return []contentOriginCount{
		{Label: string(content.Kunos), Count: counts[content.Kunos], Tone: "idle"},
		{Label: string(content.ThirdParty), Count: counts[content.ThirdParty], Tone: "info"},
		{Label: string(content.DoNotShare), Count: counts[content.DoNotShare], Tone: "bad"},
	}
}

func originTone(origin content.Origin) string {
	switch origin {
	case content.Kunos:
		return "idle"
	case content.ThirdParty:
		return "info"
	case content.DoNotShare:
		return "bad"
	default:
		return "unknown"
	}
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

// reachView is the screen's model of one reachability report. It comes only
// from a network check, never from the process state.
type reachView struct {
	State     string      `json:"state"`
	Tone      string      `json:"tone"` // ok, bad or unknown
	Address   string      `json:"address,omitempty"`
	CheckedAt time.Time   `json:"checkedAt,omitzero"`
	Checks    []checkView `json:"checks"`
	Off       string      `json:"off,omitempty"` // why checks are off
	// BeforeRun says the report was taken before the current run of the
	// server started, so it says nothing yet about this run.
	BeforeRun bool `json:"beforeRun,omitempty"`
}

// checkView is one fact behind a report. Result is pass, fail or
// "not checked"; a check that was not probed is not a failure.
type checkView struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

var reachTones = map[reachability.State]string{
	reachability.Reachable:            "ok",
	reachability.Unreachable:          "bad",
	reachability.TailscaleUnavailable: "bad",
}

func newReachView(r reachability.Report) reachView {
	v := reachView{State: string(r.State), Tone: reachTones[r.State], Address: r.Address, CheckedAt: r.CheckedAt}
	if v.State == "" {
		v.State = string(reachability.Unknown)
	}
	if v.Tone == "" {
		v.Tone = "unknown"
	}
	for _, c := range r.Checks {
		result := "fail"
		switch {
		case c.Skipped:
			result = "not checked"
		case c.OK:
			result = "pass"
		}
		v.Checks = append(v.Checks, checkView{Name: c.Name, Result: result, Detail: c.Detail})
	}
	return v
}

// forRun marks a report taken before the current run of the server began.
func (r reachView) forRun(s lifecycle.Snapshot) reachView {
	inRun := s.State == lifecycle.Starting || s.State == lifecycle.Running
	r.BeforeRun = inRun && !r.CheckedAt.IsZero() && r.CheckedAt.Before(s.Since)
	return r
}

func newView(s lifecycle.Snapshot, reach reachView, now time.Time) view {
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
		Reachability: reach.forRun(s), // never derived from State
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
	"start-applied":     {"Start accepted.", "info"},
	"retry-applied":     {"Retry accepted.", "info"},
	"stop-applied":      {"Stop accepted.", "info"},
	"stopped":           {"Server stopped.", "ok"},
	"already-starting":  {"Already starting.", "info"},
	"already-running":   {"Already running.", "info"},
	"already-stopping":  {"Already stopping.", "info"},
	"already-stopped":   {"Already stopped.", "info"},
	"retry-required":    {"Server failed. Use Retry.", "bad"},
	"stopping":          {"Server is stopping. Start it again once it has stopped.", "bad"},
	"not-failed":        {"Retry is only available after a failure.", "bad"},
	"nothing-to-do":     {"Nothing to do in the current state.", "info"},
	"unavailable":       {"The supervisor is not running. Restart hostd.", "bad"},
	"reach-checked":     {"Reachability checked.", "info"},
	"reach-unfinished":  {"The reachability check did not finish. Try again.", "bad"},
	"reach-off":         {"Reachability checks are off. The Reachability card says why.", "bad"},
	"config-saved":      {"Match config saved.", "ok"},
	"config-unchanged":  {"No changes: the server already has this match config.", "ok"},
	"config-restarting": {"Match config accepted. Restarting the server.", "info"},
	"config-restored":   {"Previous match config restored.", "ok"},
	"config-restoring":  {"Restoring the previous match config. Restarting the server.", "info"},
	"config-busy":       {"A match config change is in progress. Wait for it to finish.", "bad"},
	"config-off":        {"Match setup is off. Start hostd with -server-cfg.", "bad"},
	"ai-copied":         {"AI line copied from your game install.", "ok"},
	"ai-no-source":      {"Your game install has no AI line for this layout. AI is not available here.", "bad"},
	"ai-exists":         {"The server already has an AI line for this track that hostd will not replace.", "info"},
	"ai-foreign":        {"The server already has an AI folder for this track that hostd did not create; move it aside to let hostd copy one.", "bad"},
	"ai-refused":        {"Could not copy the AI line: a link or an unexpected file is in the way.", "bad"},
	"ai-failed":         {"Could not copy the AI line. The hostd log says why.", "bad"},
	"ai-off":            {"AI line copy is off.", "bad"},
	"restore-failed":    {"Could not restore the previous config. The hostd log says why.", "bad"},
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
