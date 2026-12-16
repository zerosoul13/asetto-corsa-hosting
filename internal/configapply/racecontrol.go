package configapply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// AssettoServer 0.0.54 never ends a race session by itself and offers no admin
// command, over chat or RCON, that changes the session. The only way to move a
// running server to another session is a restart with the sessions it should
// run, so the race controls rewrite server_cfg.ini and restart through the same
// path as an apply.

// ErrNotRunning is returned by the race controls when the server is not
// Running: they move a running server between sessions.
var ErrNotRunning = errors.New("the server is not running")

// NoRaceProblem refuses RaceNow for a match without a race session.
const NoRaceProblem = "This match has no race session; add one on the Match page."

// NoPracticeProblem refuses BackToPractice when the match has neither practice
// nor qualifying and none were set aside by RaceNow.
const NoPracticeProblem = "This match has no practice or qualifying to go back to; add one on the Match page."

// raceStash names the file, next to server_cfg.ini, that keeps the practice and
// qualifying RaceNow set aside, so BackToPractice can put them back.
const raceStash = ".hostd-race-sessions"

// stashed is what RaceNow sets aside.
type stashed struct {
	Practice *servercfg.TimedSession `json:"practice,omitempty"`
	Qualify  *servercfg.TimedSession `json:"qualify,omitempty"`
}

// RaceNow restarts the running server straight into its race. Practice and
// qualifying are set aside, their settings kept so BackToPractice restores them.
// A match that is already race only is restarted as it is, which starts the
// race again. noRestart refuses, writing nothing, since the restart is the point.
func (a *Applier) RaceNow(ctx context.Context, noRestart bool) ([]string, error) {
	snap, err := a.raceSnapshot(noRestart)
	if err != nil {
		return nil, err
	}
	m := snap.Match
	aside := stashed{Practice: m.Practice, Qualify: m.Qualify}
	switch {
	case m.Race == nil:
		return []string{NoRaceProblem}, nil
	case aside.empty():
		return nil, a.Restart()
	}
	if stashErr := a.writeStash(aside); stashErr != nil {
		return nil, stashErr
	}
	m.Practice, m.Qualify = nil, nil
	return a.ApplyWith(ctx, m, ApplyOptions{BaseVersion: snap.Version})
}

// BackToPractice restarts the running server at its first session. When RaceNow
// set practice and qualifying aside it puts them back first; otherwise the
// files stay as they are.
func (a *Applier) BackToPractice(ctx context.Context, noRestart bool) ([]string, error) {
	snap, err := a.raceSnapshot(noRestart)
	if err != nil {
		return nil, err
	}
	if !(stashed{Practice: snap.Match.Practice, Qualify: snap.Match.Qualify}).empty() {
		return nil, a.restartDroppingStash()
	}
	return a.restoreStash(ctx, snap)
}

// restartDroppingStash restarts with the files as they are. A stash left from
// an earlier RaceNow is no longer the match's, so it goes.
func (a *Applier) restartDroppingStash() error {
	if err := a.Restart(); err != nil {
		return err
	}
	return a.removeStash()
}

// restoreStash puts back into snap's match what RaceNow set aside, and applies it.
func (a *Applier) restoreStash(ctx context.Context, snap Snapshot) ([]string, error) {
	aside, err := a.readStash()
	switch {
	case err != nil:
		return nil, err
	case aside.empty():
		return []string{NoPracticeProblem}, nil
	}
	m := snap.Match
	m.Practice, m.Qualify = aside.Practice, aside.Qualify
	problems, err := a.ApplyWith(ctx, m, ApplyOptions{BaseVersion: snap.Version})
	if err != nil || len(problems) > 0 {
		return problems, err
	}
	return nil, a.removeStash()
}

func (s stashed) empty() bool { return s.Practice == nil && s.Qualify == nil }

// raceSnapshot is the config on disk, read for a race control, which needs a
// Running server it may restart.
func (a *Applier) raceSnapshot(noRestart bool) (Snapshot, error) {
	switch {
	case a.sup.Status().State != lifecycle.Running:
		return Snapshot{}, ErrNotRunning
	case noRestart:
		return Snapshot{}, ErrWouldRestart
	}
	return a.Snapshot()
}

// Restart stops and starts the running server with the files as they are,
// under the same lock as a change, in the background; Report follows it. It
// returns ErrNotRunning when the server is not Running and ErrBusy during
// another change.
func (a *Applier) Restart() error {
	if !a.acquire() {
		return ErrBusy
	}
	if a.sup.Status().State != lifecycle.Running {
		a.release(Report{})
		return ErrNotRunning
	}
	return a.commit(nil, false, false)
}

func (a *Applier) stashPath() string { return filepath.Join(a.opts.Dir, raceStash) }

// writeStash records s atomically.
func (a *Applier) writeStash(s stashed) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := servercfg.WriteAtomic(a.stashPath(), data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", raceStash, err)
	}
	return nil
}

// readStash returns what RaceNow set aside; nothing when there is no stash.
func (a *Applier) readStash() (stashed, error) {
	var s stashed
	data, err := os.ReadFile(a.stashPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, nil
	case err != nil:
		return s, fmt.Errorf("read %s: %w", raceStash, err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return stashed{}, fmt.Errorf("read %s: %w", raceStash, err)
	}
	return s, nil
}

func (a *Applier) removeStash() error {
	if err := os.Remove(a.stashPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", raceStash, err)
	}
	return nil
}
