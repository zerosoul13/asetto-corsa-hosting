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
// run. The race controls move the [PRACTICE] and [QUALIFY] sections, verbatim,
// between server_cfg.ini and a stash file and restart, under the same lock as
// an apply. Every other byte of the config files stays as it is.

// ErrNotRunning is returned by the race controls, Restart and an apply with
// RequireRunning when the server is not up: they are for a running server.
var ErrNotRunning = errors.New("the server is not running")

// NoRaceProblem refuses RaceNow for a config without a race session.
const NoRaceProblem = "This match has no race session; add one on the Match page."

// NoPracticeProblem refuses BackToPractice when the config has neither practice
// nor qualifying and none were set aside by RaceNow.
const NoPracticeProblem = "This match has no practice or qualifying to go back to; add one on the Match page."

// raceStash names the file, next to server_cfg.ini, that holds the [PRACTICE]
// and [QUALIFY] sections RaceNow took out, verbatim. It is the only copy: the
// .bak files are overwritten by the next save.
const raceStash = ".hostd-race-sessions"

// asideSections are the sessions RaceNow sets aside.
var asideSections = []string{"PRACTICE", "QUALIFY"}

// RaceNow restarts the running server straight into its race. It takes the
// practice and qualifying sections out into the stash, which is written under
// the lock just before the save, and restarts. A config that is already race
// only restarts as it is, which starts the race again. noRestart refuses,
// since the restart is the point.
func (a *Applier) RaceNow(_ context.Context, noRestart bool) ([]string, error) {
	server, err := a.raceLoad(noRestart)
	if err != nil {
		return nil, err
	}
	doc := server.ConfigDocument()
	if !doc.HasSection("RACE") {
		a.release(Report{})
		return []string{NoRaceProblem}, nil
	}
	aside := doc.TakeSections(asideSections...)
	if len(aside) == 0 {
		return nil, a.commit(change{requireRunning: true})
	}
	return nil, a.commit(change{server: server, requireRunning: true, beforeSave: func() error { return a.writeStash(aside) }})
}

// BackToPractice restarts the running server at its first session. When the
// config has no practice or qualifying it puts back, verbatim, the sections
// RaceNow set aside; the stash goes only once that save succeeded. Otherwise
// it restarts with the files as they are and drops a stash that is no longer
// the config's.
func (a *Applier) BackToPractice(_ context.Context, noRestart bool) ([]string, error) {
	server, err := a.raceLoad(noRestart)
	if err != nil {
		return nil, err
	}
	doc := server.ConfigDocument()
	if hasSessionsBeforeRace(doc) {
		return nil, a.commit(change{requireRunning: true, afterSave: a.dropStash})
	}
	problems, err := a.restoreStash(doc)
	if err != nil || problems != nil {
		a.release(Report{})
		return problems, err
	}
	return nil, a.commit(change{server: server, requireRunning: true, afterSave: a.dropStash})
}

func hasSessionsBeforeRace(doc *servercfg.Document) bool {
	return doc.HasSection("PRACTICE") || doc.HasSection("QUALIFY")
}

// restoreStash puts the stashed sections back into doc.
func (a *Applier) restoreStash(doc *servercfg.Document) ([]string, error) {
	aside, err := a.readStash()
	switch {
	case err != nil:
		return nil, err
	case len(aside) == 0:
		return []string{NoPracticeProblem}, nil
	}
	if err := doc.PutSections(aside); err != nil {
		return nil, fmt.Errorf("%s: %w", raceStash, err)
	}
	return nil, nil
}

// raceLoad takes the lock and reads the config for a race control, which needs
// a Running server it may restart. On an error the lock is released.
func (a *Applier) raceLoad(noRestart bool) (*servercfg.Server, error) {
	if noRestart {
		return nil, ErrWouldRestart
	}
	if !a.acquire() {
		return nil, ErrBusy
	}
	server, err := a.loadRunning()
	if err != nil {
		a.release(Report{})
	}
	return server, err
}

// loadRunning reads the config of a Running server.
func (a *Applier) loadRunning() (*servercfg.Server, error) {
	if a.sup.Status().State != lifecycle.Running {
		return nil, ErrNotRunning
	}
	return servercfg.Load(a.opts.Dir)
}

// Restart stops and starts the running server with the files as they are,
// under the same lock as a change, in the background; Report follows it. It
// returns ErrNotRunning when the server is not up and ErrBusy during another
// change.
func (a *Applier) Restart() error {
	if !a.acquire() {
		return ErrBusy
	}
	return a.commit(change{requireRunning: true})
}

// SessionsAside reports whether RaceNow set practice or qualifying aside, so
// BackToPractice has something to put back. It is a hint for display, read
// without the lock.
func (a *Applier) SessionsAside() bool {
	_, err := os.Stat(a.stashPath())
	return err == nil
}

func (a *Applier) stashPath() string { return filepath.Join(a.opts.Dir, raceStash) }

// writeStash records the taken sections atomically. The caller holds the lock.
func (a *Applier) writeStash(aside []servercfg.TakenSection) error {
	data, err := json.Marshal(aside)
	if err != nil {
		return err
	}
	if err := servercfg.WriteAtomic(a.stashPath(), data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", raceStash, err)
	}
	return nil
}

// readStash returns what RaceNow set aside; nothing when there is no stash.
// The caller holds the lock.
func (a *Applier) readStash() ([]servercfg.TakenSection, error) {
	data, err := os.ReadFile(a.stashPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", raceStash, err)
	}
	var aside []servercfg.TakenSection
	if err := json.Unmarshal(data, &aside); err != nil {
		return nil, fmt.Errorf("read %s: %w", raceStash, err)
	}
	return aside, nil
}

// dropStash removes the stash once a save made it stale. It runs under the
// lock after the save succeeded; a stash that cannot be removed is only
// logged, since the config is already saved, and the next save tries again.
func (a *Applier) dropStash() {
	if err := os.Remove(a.stashPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.opts.Log.Warn("could not remove the race sessions stash", "file", raceStash, "error", err)
	}
}
