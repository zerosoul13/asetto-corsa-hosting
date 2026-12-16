// Package configapply writes a new match config for the supervised server
// and, when the server is up, restarts it so the config takes effect: Stop,
// wait for the process to exit, save, Start, wait for Running. One change
// runs at a time, and the files are written only once the old process has
// exited, so the running server never sees a half-applied config.
package configapply

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// ErrBusy is returned while another Apply or Restore is in progress.
var ErrBusy = errors.New("another config change is in progress")

// ErrStale is returned by ApplyIfVersion when the files on disk are not the
// version the caller read.
var ErrStale = errors.New("the config changed on the host since it was read")

// ErrWouldRestart is returned by ApplyWith with NoRestart set when applying
// would stop and start a server that is Running or Starting.
var ErrWouldRestart = errors.New("applying would restart the running server")

// ErrNoChanges is returned when the match produces the files already on disk:
// nothing is written and nothing restarts.
var ErrNoChanges = errors.New("no changes: the server already has this config")

// ApplyOptions are the conditions an apply is made under.
type ApplyOptions struct {
	// BaseVersion, when set, must be the servercfg.Version of the files on disk.
	BaseVersion string
	// NoRestart refuses the apply, writing nothing, when it would restart the
	// server. The check runs under the same lock as the change, so a server
	// that started after the caller looked is still caught. The zero value
	// allows a restart, which is what hostd's own screen wants: it asks first.
	NoRestart bool
	// RequireRunning refuses the apply with ErrNotRunning, writing nothing,
	// when the server is not Running or Starting, checked under the same lock.
	RequireRunning bool
}

// Supervisor is the part of lifecycle.Supervisor a restart needs.
type Supervisor interface {
	Status() lifecycle.Snapshot
	Start(context.Context) (lifecycle.Outcome, error)
	Stop(context.Context) (lifecycle.Outcome, error)
}

// Phase is where the last config change got to.
type Phase uint8

const (
	// Idle: no change since hostd started.
	Idle Phase = iota
	// Restarting: the server is being stopped and started with the new files.
	Restarting
	// Saved: the server was not running, so the files were only written.
	Saved
	// Restarted: the server reached Running with the new files.
	Restarted
	// RestartFailed: the new files are written but the server did not reach
	// Running. The previous files are the .bak copies; Restore puts them back.
	RestartFailed
	// NotApplied: nothing was written.
	NotApplied
)

func (p Phase) String() string {
	return [...]string{"Idle", "Restarting", "Saved", "Restarted", "RestartFailed", "NotApplied"}[p]
}

// Report is the outcome of the last Apply or Restore.
type Report struct {
	Phase   Phase
	Restore bool            // the change put back the previous config
	State   lifecycle.State // the server state when Saved: Stopped, Stopping or Failed
	Detail  string          // why, for RestartFailed and NotApplied
	At      time.Time
}

// Options configure an Applier. Dir holds server_cfg.ini and entry_list.ini.
// Skin names the SKIN for an entry_list slot that changes model. StopWait
// bounds the wait for the old process to exit, StartWait the wait for the new
// one to reach Running.
type Options struct {
	Dir       string
	Skin      func(model string) string
	StopWait  time.Duration
	StartWait time.Duration
	Log       *slog.Logger
	// ParseExtra edits extra_cfg.yml, and AICheck says whether AI can run on a
	// layout. Both are needed to apply a match with AI; without them AI is
	// refused and extra_cfg.yml is never touched.
	ParseExtra ParseExtra
	AICheck    AICheck
}

// Default waits, used when Options leaves them zero.
const (
	DefaultStopWait  = 30 * time.Second
	DefaultStartWait = 90 * time.Second
)

type Applier struct {
	ctx  context.Context // ends background restarts; hostd's lifetime
	sup  Supervisor
	opts Options
	wg   sync.WaitGroup
	// starting is true while an apply's restart has asked the supervisor to
	// start the server and waits for it. The server's launch then runs under
	// the apply's lock, which only CloseRconPortAtLaunch may write through.
	starting atomic.Bool

	mu     sync.Mutex
	busy   bool
	report Report
}

// New returns an Applier for the config in opts.Dir. A restart still running
// when ctx ends gives up without starting the server; Wait waits for it.
func New(ctx context.Context, sup Supervisor, opts Options) *Applier {
	if opts.StopWait <= 0 {
		opts.StopWait = DefaultStopWait
	}
	if opts.StartWait <= 0 {
		opts.StartWait = DefaultStartWait
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.Skin == nil {
		opts.Skin = func(string) string { return "" }
	}
	return &Applier{ctx: ctx, sup: sup, opts: opts}
}

// Current reads the match from the files on disk.
func (a *Applier) Current() (servercfg.Match, error) {
	snap, err := a.Snapshot()
	return snap.Match, err
}

// Snapshot is the config on disk as hostd reports and edits it.
type Snapshot struct {
	Match                         servercfg.Match // with the AI that extra_cfg.yml and entry_list.ini describe
	Version                       string
	PasswordSet, AdminPasswordSet bool
	// SessionsAside says RaceNow set practice or qualifying aside, so
	// BackToPractice has something to put back.
	SessionsAside bool
}

// Snapshot reads the config fresh. It is the one place that derives the match
// with its AI, so the report to the portal and the forms agree.
func (a *Applier) Snapshot() (Snapshot, error) {
	server, version, err := servercfg.LoadVersioned(a.opts.Dir)
	if err != nil {
		return Snapshot{}, err
	}
	server.SetAIOwned(a.aiOwned(server))
	snap := Snapshot{Match: server.Config().Match, Version: version}
	snap.Match.AI = a.currentAI(snap.Match.AI)
	snap.PasswordSet, snap.AdminPasswordSet = server.ConfigDocument().PasswordSet()
	snap.SessionsAside = a.SessionsAside()
	return snap, nil
}

// Report returns the outcome of the last change.
func (a *Applier) Report() Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.report
}

// Busy reports whether a change is in progress. Lifecycle commands sent
// meanwhile would race the restart.
func (a *Applier) Busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy
}

// Wait returns once no restart is running in the background.
func (a *Applier) Wait() { a.wg.Wait() }

// Apply checks m against the files on disk. With problems it writes nothing
// and returns them. Otherwise it saves, and when the server is Starting or
// Running it first stops it and afterwards starts it again; that restart
// runs in the background and Report follows it.
func (a *Applier) Apply(ctx context.Context, m servercfg.Match) ([]string, error) {
	return a.ApplyIfVersion(ctx, m, "")
}

// ApplyIfVersion is Apply, but with a non-empty base it first checks that the
// files on disk are still that servercfg.Version, and returns ErrStale, having
// written nothing, when they are not. The check and the change run under the
// same lock as every other change.
func (a *Applier) ApplyIfVersion(ctx context.Context, m servercfg.Match, base string) ([]string, error) {
	return a.ApplyWith(ctx, m, ApplyOptions{BaseVersion: base})
}

// ApplyWith is Apply under the conditions in opts. It returns ErrNoChanges when
// m changes nothing, and ErrWouldRestart when opts forbids the restart m needs.
func (a *Applier) ApplyWith(_ context.Context, m servercfg.Match, opts ApplyOptions) ([]string, error) {
	base := opts.BaseVersion
	if !a.acquire() {
		return nil, ErrBusy
	}
	server, current, err := a.loadFor(base)
	if err != nil {
		a.release(Report{})
		return nil, err
	}
	if refusal, err := a.stage(server, m); err != nil || refusal != nil {
		a.release(Report{})
		return refusal, err
	}
	if server.Version() == current {
		a.release(Report{})
		return nil, ErrNoChanges
	}
	if problems := server.Validate(); len(problems) > 0 {
		a.release(Report{})
		return problems, nil
	}
	return nil, a.commit(change{server: server, noRestart: opts.NoRestart, requireRunning: opts.RequireRunning, afterSave: a.dropStash})
}

// stage puts m into server, with extra_cfg.yml, in memory. It returns the
// problems that refuse m.
func (a *Applier) stage(server *servercfg.Server, m servercfg.Match) ([]string, error) {
	if refusal := matchProblems(m); len(refusal) > 0 {
		return refusal, nil
	}
	was, refusal := a.adoptAI(server, m)
	if refusal != nil {
		return refusal, nil
	}
	server.SetMatch(m, a.opts.Skin)
	extra, refusal, err := a.plan(m, was)
	if err != nil || refusal != nil {
		return refusal, err
	}
	if extra != nil {
		server.SetExtra(extra)
	}
	return nil, nil
}

// matchProblems lists why m is refused before anything is staged: its
// sessions do not fit its mode, or a race rule is out of bounds. hostd checks
// them itself, whoever sent m.
func matchProblems(m servercfg.Match) []string {
	return append(m.ModeProblems(), m.Rules.Problems()...)
}

// adoptAI tells server whether its AI=fixed slots are ours and returns the match
// it has now, AI included, read before SetMatch changes the entries. Turning our AI on over
// hand-made slots is refused.
func (a *Applier) adoptAI(server *servercfg.Server, m servercfg.Match) (servercfg.Match, []string) {
	owned := a.aiOwned(server)
	if !owned && m.AI != nil {
		return servercfg.Match{}, []string{servercfg.ForeignAIProblem}
	}
	server.SetAIOwned(owned)
	was := server.Config().Match
	was.AI = a.currentAI(was.AI)
	return was, nil
}

// loadFor reads the files on disk, ErrStale when base is set and is not their version.
func (a *Applier) loadFor(base string) (*servercfg.Server, string, error) {
	server, current, err := servercfg.LoadVersioned(a.opts.Dir)
	if err != nil {
		return nil, "", err
	}
	if base != "" && current != base {
		return nil, "", ErrStale
	}
	return server, current, nil
}

// plan is planExtra with a refusal turned into the problems to report.
func (a *Applier) plan(m, was servercfg.Match) (extra []byte, problems []string, err error) {
	extra, err = a.planExtra(m, was)
	var refusal problem
	if errors.As(err, &refusal) {
		return nil, []string{string(refusal)}, nil
	}
	return extra, nil, err
}

// Restore puts back the files the last save replaced, the same way Apply
// writes new ones.
func (a *Applier) Restore(_ context.Context) error {
	if !a.acquire() {
		return ErrBusy
	}
	server, err := servercfg.LoadBackup(a.opts.Dir)
	if err != nil {
		a.release(Report{})
		return err
	}
	return a.commit(change{server: server, restore: true, afterSave: a.dropStash})
}

func (a *Applier) acquire() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return false
	}
	a.busy = true
	return true
}

// release ends a change. A zero Report keeps the previous one: a change
// that was refused before it touched anything has no outcome to show.
func (a *Applier) release(r Report) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy = false
	if r.Phase != Idle {
		r.At = time.Now()
		a.report = r
	}
}

// change is one commit: the files to save and what runs around the save.
type change struct {
	server         *servercfg.Server // nil restarts with the files as they are
	restore        bool              // the change puts back the previous config
	noRestart      bool              // refuse instead of restarting a running server
	requireRunning bool              // refuse unless the server is Running or Starting
	// beforeSave and afterSave run under the lock, right before and right
	// after the save, and only when it is reached. A beforeSave error stops
	// the save; afterSave runs only once the save succeeded.
	beforeSave func() error
	afterSave  func()
}

// commit saves c.server. A restart outlives the request that asked for it, so
// it runs under the Applier's context.
func (a *Applier) commit(c change) error {
	state := a.sup.Status().State
	if state != lifecycle.Running && state != lifecycle.Starting {
		return a.commitStopped(c, state)
	}
	if c.noRestart {
		a.release(Report{})
		return ErrWouldRestart
	}
	a.mu.Lock()
	a.report = Report{Phase: Restarting, Restore: c.restore, At: time.Now()}
	a.mu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.release(a.restart(a.ctx, c))
	}()
	return nil
}

// commitStopped saves c while the server is not up, unless c needs it up.
func (a *Applier) commitStopped(c change, state lifecycle.State) error {
	if c.requireRunning {
		a.release(Report{})
		return ErrNotRunning
	}
	if err := a.persist(c); err != nil {
		a.release(Report{Phase: NotApplied, Restore: c.restore, Detail: err.Error()})
		return err
	}
	a.opts.Log.Info("config saved", "restore", c.restore, "state", state.String())
	a.release(Report{Phase: Saved, Restore: c.restore, State: state})
	return nil
}

// restart runs Stop, save, Start, giving up when ctx ends.
func (a *Applier) restart(ctx context.Context, c change) Report {
	log := a.opts.Log.With("restore", c.restore)
	log.Info("config restart: stopping the server")
	notApplied := func(detail string) Report {
		log.Warn("config not applied", "detail", detail)
		return Report{Phase: NotApplied, Restore: c.restore, Detail: detail}
	}
	if _, err := a.sup.Stop(ctx); err != nil {
		return notApplied("Could not stop the server: " + err.Error() + ". Nothing was changed.")
	}
	if state, ok := a.waitFor(ctx, a.opts.StopWait, lifecycle.Stopped, lifecycle.Failed); !ok {
		return notApplied(fmt.Sprintf("The server did not stop within %v (it is %v). Nothing was changed.", a.opts.StopWait, state))
	}
	if err := a.persist(c); err != nil {
		return notApplied("Could not save the config: " + err.Error() + ". The server is stopped.")
	}
	if ctx.Err() != nil {
		return notApplied("hostd is shutting down; the config is saved but the server was not started.")
	}
	log.Info("config saved; starting the server")
	return a.start(ctx, log, c.restore)
}

// persist runs c's save with its hooks.
func (a *Applier) persist(c change) error {
	if err := c.runBefore(); err != nil {
		return err
	}
	if err := a.save(c.server); err != nil {
		return err
	}
	c.runAfter()
	return nil
}

func (c change) runBefore() error {
	if c.beforeSave == nil {
		return nil
	}
	return c.beforeSave()
}

func (c change) runAfter() {
	if c.afterSave != nil {
		c.afterSave()
	}
}

// save writes server, or nothing when it is nil.
func (a *Applier) save(server *servercfg.Server) error {
	if server == nil {
		return nil
	}
	return server.Save(a.opts.Dir)
}

// start runs Start and waits for the server to reach Running.
func (a *Applier) start(ctx context.Context, log *slog.Logger, restore bool) Report {
	a.starting.Store(true)
	defer a.starting.Store(false)
	if _, err := a.sup.Start(ctx); err != nil {
		return Report{Phase: RestartFailed, Restore: restore, Detail: "Could not start the server: " + err.Error() + "."}
	}
	state, ok := a.waitFor(ctx, a.opts.StartWait, lifecycle.Running, lifecycle.Failed, lifecycle.Stopped)
	if ok && state == lifecycle.Running {
		log.Info("config restart: server running")
		return Report{Phase: Restarted, Restore: restore}
	}
	detail := fmt.Sprintf("It did not reach Running within %v (it is %v).", a.opts.StartWait, state)
	if ok {
		detail = fmt.Sprintf("It is %v.", state)
	}
	log.Warn("config restart failed", "detail", detail)
	return Report{Phase: RestartFailed, Restore: restore, Detail: detail}
}

// waitFor polls until the server is in one of want or limit passes.
func (a *Applier) waitFor(ctx context.Context, limit time.Duration, want ...lifecycle.State) (lifecycle.State, bool) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		state := a.sup.Status().State
		for _, w := range want {
			if state == w {
				return state, true
			}
		}
		select {
		case <-ctx.Done():
			return state, false
		case <-tick.C:
		}
	}
}
