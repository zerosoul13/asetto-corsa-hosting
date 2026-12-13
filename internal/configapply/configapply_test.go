package configapply_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

type env struct {
	t       *testing.T
	dir     string
	sup     *lc.Supervisor
	adapter *lifecycletest.Adapter
	applier *configapply.Applier
}

func newEnv(t *testing.T, opts configapply.Options) *env {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		data, err := os.ReadFile(filepath.Join("..", "servercfg", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := lifecycletest.NewAdapter(t)
	sup := lc.New(a, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	opts.Dir = dir
	if opts.Skin == nil {
		opts.Skin = func(model string) string { return model + "_skin" }
	}
	applier := configapply.New(ctx, sup, opts)
	t.Cleanup(func() { cancel(); applier.Wait(); <-done })
	return &env{t: t, dir: dir, sup: sup, adapter: a, applier: applier}
}

func (e *env) read(name string) []byte {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, name))
	if err != nil {
		e.t.Fatal(err)
	}
	return data
}

func (e *env) track() string {
	e.t.Helper()
	server, err := servercfg.Load(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	return server.Config().Track
}

func (e *env) running() *lifecycletest.Process {
	e.t.Helper()
	if _, err := e.sup.Start(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	p := e.adapter.NextLaunch(e.t).Succeed()
	p.ReportReady()
	e.waitState(lc.Running)
	return p
}

func (e *env) waitState(want lc.State) {
	e.t.Helper()
	deadline := time.Now().Add(lifecycletest.Timeout)
	for e.sup.Status().State != want {
		if time.Now().After(deadline) {
			e.t.Fatalf("state = %v, want %v", e.sup.Status().State, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func (e *env) waitPhase(want configapply.Phase) configapply.Report {
	e.t.Helper()
	deadline := time.Now().Add(lifecycletest.Timeout)
	for {
		r := e.applier.Report()
		if r.Phase == want {
			return r
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("report = %+v, want phase %v", r, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func (e *env) match(track string) servercfg.Match {
	e.t.Helper()
	m, err := e.applier.Current()
	if err != nil {
		e.t.Fatal(err)
	}
	m.Track = track
	return m
}

func (e *env) apply(m servercfg.Match) {
	e.t.Helper()
	problems, err := e.applier.Apply(e.t.Context(), m)
	if err != nil || len(problems) != 0 {
		e.t.Fatalf("Apply: problems %v, error %v", problems, err)
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "servercfg", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestApplyWhileStoppedOnlySaves(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	e.apply(e.match("monza"))

	if r := e.applier.Report(); r.Phase != configapply.Saved || r.State != lc.Stopped {
		t.Fatalf("report = %+v, want Saved while Stopped", r)
	}
	if got := e.track(); got != "monza" {
		t.Fatalf("TRACK = %q, want monza", got)
	}
	if !bytes.Equal(e.read("server_cfg.ini.bak"), fixture(t, "server_cfg.ini")) {
		t.Fatal("server_cfg.ini.bak is not the previous file")
	}
	if s := e.sup.Status(); s.State != lc.Stopped || s.Gen != 0 {
		t.Fatalf("supervisor = %v gen %d, want untouched", s.State, s.Gen)
	}
}

func TestApplyWhileRunningStopsThenSavesThenStarts(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	e.apply(e.match("monza"))
	if !e.applier.Busy() || e.applier.Report().Phase != configapply.Restarting {
		t.Fatalf("right after Apply: busy %t, report %+v; want a restart in progress", e.applier.Busy(), e.applier.Report())
	}

	<-p.Terminated()
	if got := e.track(); got != "magione" {
		t.Fatalf("TRACK = %q while the old server is still running; want the file untouched", got)
	}
	if _, err := e.applier.Apply(t.Context(), e.match("imola")); !errors.Is(err, configapply.ErrBusy) {
		t.Fatalf("second Apply during the restart: %v, want ErrBusy", err)
	}
	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})

	launch := e.adapter.NextLaunch(t)
	if got := e.track(); got != "monza" {
		t.Fatalf("TRACK = %q when the new server launches; want monza", got)
	}
	launch.Succeed().ReportReady()
	e.waitPhase(configapply.Restarted)
	if e.applier.Busy() {
		t.Fatal("still busy after the restart finished")
	}

	var path []string
	history := e.sup.Status().History
	for i := len(history) - 1; i >= 0; i-- {
		path = append(path, history[i].To.String())
	}
	want := []string{"Starting", "Running", "Stopping", "Stopped", "Starting", "Running"}
	if !slices.Equal(path, want) {
		t.Fatalf("state sequence = %v, want %v", path, want)
	}
}

func TestFailedRestartKeepsBackupAndRestoreBringsItBack(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	p := e.running()
	e.apply(e.match("monza"))
	<-p.Terminated()
	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
	e.adapter.NextLaunch(t).Fail(errors.New("track not found"))

	r := e.waitPhase(configapply.RestartFailed)
	if !strings.Contains(r.Detail, "Failed") {
		t.Fatalf("detail = %q, want it to say the server failed", r.Detail)
	}
	if !bytes.Equal(e.read("server_cfg.ini.bak"), fixture(t, "server_cfg.ini")) ||
		!bytes.Equal(e.read("entry_list.ini.bak"), fixture(t, "entry_list.ini")) {
		t.Fatal("the .bak files do not hold the previous config")
	}

	if err := e.applier.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := e.applier.Report(); r.Phase != configapply.Saved || !r.Restore || r.State != lc.Failed {
		t.Fatalf("report after Restore = %+v, want Saved restore while Failed", r)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), fixture(t, "server_cfg.ini")) ||
		!bytes.Equal(e.read("entry_list.ini"), fixture(t, "entry_list.ini")) {
		t.Fatal("Restore did not bring back the previous files")
	}
}

func TestInvalidMatchWritesNothing(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	m := e.match("monza")
	m.Cars = nil
	problems, err := e.applier.Apply(t.Context(), m)
	if err != nil || len(problems) == 0 {
		t.Fatalf("Apply with no cars: problems %v, error %v; want problems", problems, err)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), fixture(t, "server_cfg.ini")) {
		t.Fatal("server_cfg.ini changed")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "server_cfg.ini.bak")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("server_cfg.ini.bak: %v, want none", err)
	}
	if e.applier.Busy() || e.applier.Report().Phase != configapply.Idle {
		t.Fatalf("after a rejected Apply: busy %t, report %+v", e.applier.Busy(), e.applier.Report())
	}
}

func TestServerThatWillNotStopLeavesConfigUnchanged(t *testing.T) {
	e := newEnv(t, configapply.Options{StopWait: 50 * time.Millisecond})
	p := e.running()
	e.apply(e.match("monza"))
	<-p.Terminated()

	r := e.waitPhase(configapply.NotApplied)
	if !strings.Contains(r.Detail, "did not stop") {
		t.Fatalf("detail = %q", r.Detail)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), fixture(t, "server_cfg.ini")) {
		t.Fatal("server_cfg.ini changed although the server never stopped")
	}
	p.Exit(lc.ExitInfo{})
}

func TestApplyIfVersionRefusesAStaleBaseAndWritesNothing(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	base, err := servercfg.Version(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	// Someone edits the file on the host after the portal read it.
	cfg := append(e.read("server_cfg.ini"), []byte("; edited on the host\n")...)
	if werr := os.WriteFile(filepath.Join(e.dir, "server_cfg.ini"), cfg, 0o600); werr != nil {
		t.Fatal(werr)
	}
	problems, err := e.applier.ApplyIfVersion(t.Context(), e.match("monza"), base)
	if !errors.Is(err, configapply.ErrStale) || len(problems) != 0 {
		t.Fatalf("ApplyIfVersion = %v, %v; want ErrStale", problems, err)
	}
	if got := e.track(); got != "magione" {
		t.Fatalf("TRACK = %q after a stale apply, want it untouched", got)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), cfg) {
		t.Fatal("a stale apply rewrote the file")
	}
	if e.applier.Busy() || e.applier.Report().Phase != configapply.Idle {
		t.Fatalf("a refused apply left busy %t, report %+v", e.applier.Busy(), e.applier.Report())
	}
}

func TestApplyIfVersionAppliesWhenTheBaseIsCurrent(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	base, _ := servercfg.Version(e.dir)
	if problems, err := e.applier.ApplyIfVersion(t.Context(), e.match("monza"), base); err != nil || len(problems) != 0 {
		t.Fatalf("ApplyIfVersion = %v, %v", problems, err)
	}
	if got := e.track(); got != "monza" {
		t.Fatalf("TRACK = %q, want monza", got)
	}
	if after, _ := servercfg.Version(e.dir); after == base {
		t.Fatal("the version did not change after the apply")
	}
	// The old base is stale now.
	if _, err := e.applier.ApplyIfVersion(t.Context(), e.match("imola"), base); !errors.Is(err, configapply.ErrStale) {
		t.Fatalf("reusing the old base: err = %v, want ErrStale", err)
	}
}

func TestApplyWithoutABaseIsNotChecked(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	cfg := append(e.read("server_cfg.ini"), []byte("; edited\n")...)
	if err := os.WriteFile(filepath.Join(e.dir, "server_cfg.ini"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	e.apply(e.match("monza"))
	if got := e.track(); got != "monza" {
		t.Fatalf("TRACK = %q, want monza", got)
	}
}

func TestApplyOfTheSameMatchChangesNothingAndDoesNotRestart(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	e.apply(e.match("monza")) // normalizes the fixture's entry list too
	p := e.running()
	before, entries := e.read("server_cfg.ini"), e.read("entry_list.ini")
	problems, err := e.applier.Apply(t.Context(), e.match("monza"))
	if !errors.Is(err, configapply.ErrNoChanges) || len(problems) != 0 {
		t.Fatalf("Apply = %v, %v; want ErrNoChanges", problems, err)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), before) || !bytes.Equal(e.read("entry_list.ini"), entries) || e.applier.Busy() {
		t.Fatal("an unchanged apply wrote files or started a restart")
	}
	if r := e.applier.Report(); r.Phase != configapply.Saved {
		t.Fatalf("report = %+v; an unchanged apply must keep the previous outcome", r)
	}
	select {
	case <-p.Terminated():
		t.Fatal("an unchanged apply stopped the server")
	default:
	}
}

func TestNoRestartRefusesARunningServerButSavesAStoppedOne(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	if problems, err := e.applier.ApplyWith(t.Context(), e.match("imola"), configapply.ApplyOptions{NoRestart: true}); err != nil || len(problems) != 0 {
		t.Fatalf("a stopped server: %v, %v", problems, err)
	}
	if e.track() != "imola" || e.applier.Report().Phase != configapply.Saved {
		t.Fatalf("track %q, report %+v", e.track(), e.applier.Report())
	}
	p := e.running()
	before := e.read("server_cfg.ini")
	_, err := e.applier.ApplyWith(t.Context(), e.match("monza"), configapply.ApplyOptions{NoRestart: true})
	if !errors.Is(err, configapply.ErrWouldRestart) {
		t.Fatalf("err = %v, want ErrWouldRestart", err)
	}
	if !bytes.Equal(e.read("server_cfg.ini"), before) || e.applier.Busy() {
		t.Fatal("a refused restart wrote files or stayed busy")
	}
	select {
	case <-p.Terminated():
		t.Fatal("a refused restart stopped the server")
	default:
	}
	// Allowed (the zero value, as hostd's own screen uses), it restarts.
	e.apply(e.match("monza"))
	<-p.Terminated()
}
