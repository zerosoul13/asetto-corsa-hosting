package configapply_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

const stashName = ".hostd-race-sessions"

// relaunch finishes the restart a race control began: the old process exits
// and the new one reaches Running.
func (e *env) relaunch(p *lifecycletest.Process) *lifecycletest.Process {
	e.t.Helper()
	<-p.Terminated()
	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
	next := e.adapter.NextLaunch(e.t).Succeed()
	next.ReportReady()
	e.waitPhase(configapply.Restarted)
	return next
}

func (e *env) current() servercfg.Match {
	e.t.Helper()
	m, err := e.applier.Current()
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) hasStash() bool {
	_, err := os.Stat(filepath.Join(e.dir, stashName))
	return err == nil
}

// Start race now from practice, then back to practice: the race-only set runs
// in between, and practice and qualifying come back as they were.
func TestRaceNowThenBackToPractice(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	before := e.current()

	if problems, err := e.applier.RaceNow(t.Context(), false); err != nil || problems != nil {
		t.Fatalf("RaceNow: problems %v, error %v", problems, err)
	}
	p = e.relaunch(p)
	if m := e.current(); m.Practice != nil || m.Qualify != nil || m.Race == nil || *m.Race != *before.Race {
		t.Fatalf("after RaceNow: practice %+v, qualify %+v, race %+v; want the race alone", m.Practice, m.Qualify, m.Race)
	}
	if !e.hasStash() {
		t.Fatal("RaceNow kept no record of the sessions it set aside")
	}

	if problems, err := e.applier.BackToPractice(t.Context(), false); err != nil || problems != nil {
		t.Fatalf("BackToPractice: problems %v, error %v", problems, err)
	}
	e.relaunch(p)
	m := e.current()
	if m.Practice == nil || m.Qualify == nil || *m.Practice != *before.Practice || *m.Qualify != *before.Qualify {
		t.Fatalf("after BackToPractice: practice %+v, qualify %+v; want %+v, %+v", m.Practice, m.Qualify, before.Practice, before.Qualify)
	}
	if e.hasStash() {
		t.Fatal("the stash outlived BackToPractice")
	}
}

// A control that only restarts leaves the files as they are and still
// restarts the server.
func TestRaceControlsThatOnlyRestart(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*servercfg.Match)
		run   func(*configapply.Applier, *testing.T) ([]string, error)
	}{
		{"race again on a race-only match", func(m *servercfg.Match) { m.Practice, m.Qualify = nil, nil }, raceNow},
		{"back to practice with practice", func(*servercfg.Match) {}, backToPractice},
		{"back to practice with only qualifying", func(m *servercfg.Match) { m.Practice = nil }, backToPractice},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, configapply.Options{})
			m := e.match("magione")
			c.setup(&m)
			if _, err := e.applier.Apply(t.Context(), m); err != nil && !errors.Is(err, configapply.ErrNoChanges) {
				t.Fatal(err)
			}
			p := e.running()
			before := e.read("server_cfg.ini")
			gen := e.sup.Status().Gen
			if problems, err := c.run(e.applier, t); err != nil || problems != nil {
				t.Fatalf("problems %v, error %v", problems, err)
			}
			e.relaunch(p)
			if !bytes.Equal(e.read("server_cfg.ini"), before) {
				t.Fatal("server_cfg.ini changed")
			}
			if e.sup.Status().Gen == gen {
				t.Fatal("the server did not restart")
			}
		})
	}
}

func raceNow(a *configapply.Applier, t *testing.T) ([]string, error) {
	return a.RaceNow(t.Context(), false)
}

func backToPractice(a *configapply.Applier, t *testing.T) ([]string, error) {
	return a.BackToPractice(t.Context(), false)
}

// What a race control refuses, it refuses with nothing written and no restart.
func TestRaceControlsRefuse(t *testing.T) {
	for _, c := range []struct {
		name      string
		setup     func(*servercfg.Match)
		running   bool
		noRestart bool
		run       func(*configapply.Applier, *testing.T, bool) ([]string, error)
		problem   string
		err       error
	}{
		{"race now while stopped", nil, false, false, raceNowWith, "", configapply.ErrNotRunning},
		{"back to practice while stopped", nil, false, false, backToPracticeWith, "", configapply.ErrNotRunning},
		{"race now without restart", nil, true, true, raceNowWith, "", configapply.ErrWouldRestart},
		{"back to practice without restart", nil, true, true, backToPracticeWith, "", configapply.ErrWouldRestart},
		{"race now without a race", func(m *servercfg.Match) { m.Race = nil }, true, false, raceNowWith, configapply.NoRaceProblem, nil},
		{"back to practice with nothing set aside", func(m *servercfg.Match) { m.Practice, m.Qualify = nil, nil }, true, false, backToPracticeWith, configapply.NoPracticeProblem, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, configapply.Options{})
			if c.setup != nil {
				m := e.match("magione")
				c.setup(&m)
				e.apply(m)
			}
			if c.running {
				e.running()
			}
			before, gen := e.read("server_cfg.ini"), e.sup.Status().Gen
			problems, err := c.run(e.applier, t, c.noRestart)
			if !errors.Is(err, c.err) || (c.problem == "") != (problems == nil) || c.problem != "" && !slices.Contains(problems, c.problem) {
				t.Fatalf("problems %v, error %v; want %q, %v", problems, err, c.problem, c.err)
			}
			if !bytes.Equal(e.read("server_cfg.ini"), before) || e.hasStash() {
				t.Fatal("a refused control wrote something")
			}
			if e.applier.Busy() || e.sup.Status().Gen != gen {
				t.Fatal("a refused control restarted the server")
			}
		})
	}
}

func raceNowWith(a *configapply.Applier, t *testing.T, noRestart bool) ([]string, error) {
	return a.RaceNow(t.Context(), noRestart)
}

func backToPracticeWith(a *configapply.Applier, t *testing.T, noRestart bool) ([]string, error) {
	return a.BackToPractice(t.Context(), noRestart)
}

// One change at a time: during a restart every race control is busy.
func TestRaceControlsAreBusyDuringARestart(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	e.apply(e.match("monza"))
	if err := e.applier.Restart(); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("Restart during an apply: %v, want ErrBusy", err)
	}
	if _, err := e.applier.RaceNow(t.Context(), false); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("RaceNow during an apply: %v, want ErrBusy", err)
	}
	e.relaunch(p)
}

// A practice set aside but no longer the match's (the owner added practice on
// the Match page meanwhile) is dropped, not restored over the new one.
func TestBackToPracticeDropsAStaleStash(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	if _, err := e.applier.RaceNow(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	p = e.relaunch(p)
	m := e.current()
	m.Practice = &servercfg.TimedSession{Name: "Practice", Minutes: 25, Open: true}
	e.apply(m)
	p = e.relaunch(p)
	if _, err := e.applier.BackToPractice(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	e.relaunch(p)
	if got := e.current(); got.Practice == nil || got.Practice.Minutes != 25 || got.Qualify != nil {
		t.Fatalf("practice %+v, qualify %+v; want the owner's 25 minute practice alone", got.Practice, got.Qualify)
	}
	if e.hasStash() {
		t.Fatal("a stale stash was kept")
	}
}

// A stash that cannot be read refuses BackToPractice rather than guessing.
func TestBackToPracticeRefusesABrokenStash(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	m := e.match("magione")
	m.Practice, m.Qualify = nil, nil
	e.apply(m)
	if err := os.WriteFile(filepath.Join(e.dir, stashName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.running()
	if _, err := e.applier.BackToPractice(t.Context(), false); err == nil {
		t.Fatal("a broken stash was accepted")
	}
}

// Restart refuses a server that is not Running.
func TestRestartNeedsARunningServer(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	if err := e.applier.Restart(); !errors.Is(err, configapply.ErrNotRunning) {
		t.Fatalf("Restart while stopped: %v, want ErrNotRunning", err)
	}
	if e.applier.Busy() {
		t.Fatal("a refused Restart left the applier busy")
	}
}
