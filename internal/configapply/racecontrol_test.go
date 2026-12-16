package configapply_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// customFiles is a hand-edited config: a renamed practice with an extra key
// and a comment, a closed qualifying, and a grid that is not cars in turn.
func (e *env) customFiles() (cfg, entries []byte) {
	e.t.Helper()
	cfg = bytes.Replace(fixture(e.t, "server_cfg.ini"), []byte("[PRACTICE]\r\nNAME=Practice\r\nTIME=10\r\nIS_OPEN=1\r\n"),
		[]byte("[PRACTICE]\r\nNAME=Warm up\r\n; the owner's note\r\nTIME=10\r\nWAIT_TIME=45\r\nIS_OPEN=1\r\n"), 1)
	cfg = bytes.Replace(cfg, []byte("[QUALIFY]\r\nNAME=Qualify\r\nTIME=10\r\nIS_OPEN=1\r\n"), []byte("[QUALIFY]\r\nNAME=Quali\r\nTIME=10\r\nIS_OPEN=0\r\n"), 1)
	cfg = bytes.Replace(cfg, []byte("CARS=bmw_m3_e30\r\n"), []byte("CARS=a;b\r\n"), 1)
	cfg = bytes.Replace(cfg, []byte("MAX_CLIENTS=18\r\n"), []byte("MAX_CLIENTS=4\r\n"), 1)
	for _, want := range []string{"NAME=Warm up", "WAIT_TIME=45", "NAME=Quali\r\nTIME=10\r\nIS_OPEN=0", "CARS=a;b", "MAX_CLIENTS=4"} {
		if !bytes.Contains(cfg, []byte(want)) {
			e.t.Fatalf("the custom config lacks %q", want)
		}
	}
	for i, model := range []string{"a", "a", "b", "b"} {
		entries = fmt.Appendf(entries, "[CAR_%d]\r\nMODEL=%s\r\nSKIN=skin_%d\r\nSPECTATOR_MODE=0\r\nDRIVERNAME=\r\nTEAM=\r\nGUID=\r\nBALLAST=0\r\nRESTRICTOR=0\r\n\r\n", i, model, i)
	}
	for name, data := range map[string][]byte{"server_cfg.ini": cfg, "entry_list.ini": entries} {
		if err := os.WriteFile(filepath.Join(e.dir, name), data, 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	return cfg, entries
}

// Race now and back to practice move only the session sections: every byte
// of both files is as it was, and in between only those sections are gone.
func TestRaceNowThenBackToPracticeKeepsEveryByte(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	cfg, entries := e.customFiles()
	p := e.running()

	if _, err := e.applier.RaceNow(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	p = e.relaunch(p)
	doc := servercfg.Parse(cfg)
	doc.TakeSections("PRACTICE", "QUALIFY")
	if !bytes.Equal(e.read("server_cfg.ini"), doc.Bytes()) || !bytes.Equal(e.read("entry_list.ini"), entries) {
		t.Fatalf("race only changed more than the sessions:\n%s", e.read("server_cfg.ini"))
	}
	if _, err := e.applier.RaceNow(t.Context(), false); err != nil { // race again: the .bak now holds the race-only files
		t.Fatal(err)
	}
	p = e.relaunch(p)

	if _, err := e.applier.BackToPractice(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	e.relaunch(p)
	if got := e.read("server_cfg.ini"); !bytes.Equal(got, cfg) {
		t.Fatalf("server_cfg.ini after back to practice:\n%s\nwant:\n%s", got, cfg)
	}
	if !bytes.Equal(e.read("entry_list.ini"), entries) {
		t.Fatal("entry_list.ini changed")
	}
}

// The stash goes only once the files it fed are saved: a stop that never
// finishes, or a save that fails, keeps it.
func TestBackToPracticeKeepsTheStashUntilTheSave(t *testing.T) {
	for _, c := range []struct {
		name  string
		block func(e *env, p *lifecycletest.Process)
	}{
		{"stop times out", func(*env, *lifecycletest.Process) {}},
		{"save fails", func(e *env, p *lifecycletest.Process) {
			if err := os.Chmod(e.dir, 0o500); err != nil {
				e.t.Fatal(err)
			}
			e.t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
			<-p.Terminated()
			p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, configapply.Options{StopWait: 200 * time.Millisecond})
			p := e.running()
			if _, err := e.applier.RaceNow(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			p = e.relaunch(p)
			raceOnly := e.read("server_cfg.ini")
			if _, err := e.applier.BackToPractice(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			c.block(e, p)
			e.waitPhase(configapply.NotApplied)
			if !e.hasStash() || !bytes.Equal(e.read("server_cfg.ini"), raceOnly) {
				t.Fatal("a back to practice that did not save lost the stash or changed the file")
			}
		})
	}
}

// A normal apply or a restore makes the stash stale, so it goes: Back to
// practice never brings back sessions the owner removed since.
func TestApplyAndRestoreDropTheStash(t *testing.T) {
	for name, change := range map[string]func(e *env){
		"apply": func(e *env) { e.apply(e.match("monza")) },
		"restore": func(e *env) {
			if err := e.applier.Restore(e.t.Context()); err != nil {
				e.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, configapply.Options{})
			p := e.running()
			if _, err := e.applier.RaceNow(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			p = e.relaunch(p)
			change(e)
			e.relaunch(p)
			if e.hasStash() {
				t.Fatal("the stash outlived a normal change")
			}
		})
	}
}

// RequireRunning is checked under the lock: a stopped server is refused with
// nothing written instead of a save that reports success.
func TestApplyRequireRunning(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	problems, err := e.applier.ApplyWith(t.Context(), e.match("monza"), configapply.ApplyOptions{RequireRunning: true})
	if !errors.Is(err, configapply.ErrNotRunning) || problems != nil {
		t.Fatalf("problems %v, error %v; want ErrNotRunning", problems, err)
	}
	if e.track() != "magione" || e.applier.Busy() {
		t.Fatal("a refused apply wrote or kept the lock")
	}
	p := e.running()
	if _, err := e.applier.ApplyWith(t.Context(), e.match("monza"), configapply.ApplyOptions{RequireRunning: true}); err != nil {
		t.Fatal(err)
	}
	e.relaunch(p)
	if e.track() != "monza" {
		t.Fatal("a running server's apply did not land")
	}
}

// The stash says whether there is something to go back to.
func TestSessionsAside(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	if snap, _ := e.applier.Snapshot(); snap.SessionsAside {
		t.Fatal("sessions aside before RaceNow")
	}
	if _, err := e.applier.RaceNow(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	e.relaunch(p)
	if snap, _ := e.applier.Snapshot(); !snap.SessionsAside {
		t.Fatal("no sessions aside after RaceNow")
	}
}

// syncBuffer is a log sink the background restart may write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Dropping a stash that is not there is quiet; one that cannot be removed is
// logged, and the save still counts.
func TestDropStashLogsOnlyARealFailure(t *testing.T) {
	for _, c := range []struct {
		name  string
		stash func(dir string) error
		warn  bool
	}{
		{"no stash", func(string) error { return nil }, false},
		{"stash cannot be removed", func(dir string) error {
			return os.MkdirAll(filepath.Join(dir, stashName, "inside"), 0o700)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs syncBuffer
			e := newEnv(t, configapply.Options{Log: slog.New(slog.NewTextHandler(&logs, nil))})
			if err := c.stash(e.dir); err != nil {
				t.Fatal(err)
			}
			e.apply(e.match("monza"))
			if r := e.applier.Report(); r.Phase != configapply.Saved {
				t.Fatalf("report = %+v, want Saved", r)
			}
			if got := strings.Contains(logs.String(), "could not remove the race sessions stash"); got != c.warn {
				t.Fatalf("warned = %t, want %t: %s", got, c.warn, logs.String())
			}
		})
	}
}

// A stash that cannot be read refuses BackToPractice, with nothing written.
func TestBackToPracticeRefusesAnUnreadableStash(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	m := e.match("magione")
	m.Practice, m.Qualify = nil, nil
	e.apply(m)
	if err := os.Mkdir(filepath.Join(e.dir, stashName), 0o700); err != nil {
		t.Fatal(err)
	}
	e.running()
	before := e.read("server_cfg.ini")
	if _, err := e.applier.BackToPractice(t.Context(), false); err == nil || !strings.Contains(err.Error(), "read "+stashName) {
		t.Fatalf("err = %v, want a read error", err)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), before) || e.applier.Busy() {
		t.Fatal("a refused back to practice wrote or kept the lock")
	}
}
