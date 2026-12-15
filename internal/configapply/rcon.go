package configapply

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// rconKey is the extra_cfg.yml key that turns AssettoServer's RCON on; 0 is off.
const rconKey = "RconPort"

// ErrNoExtra is returned when RCON needs extra_cfg.yml and it cannot be edited:
// the Applier has no ParseExtra, or the file does not exist yet. extracfg edits
// what AssettoServer wrote; it cannot start the file.
var ErrNoExtra = errors.New("extra_cfg.yml was not found next to server_cfg.ini; start AssettoServer once so it creates it")

// RconPort returns RconPort from extra_cfg.yml on disk, 0 when it is off or
// missing from the file.
func (a *Applier) RconPort() (int, error) {
	if a.opts.ParseExtra == nil {
		return 0, ErrNoExtra
	}
	data, err := readOptional(a.opts.Dir, extraFile)
	if err != nil {
		return 0, err
	}
	if data == nil {
		return 0, ErrNoExtra
	}
	editor, err := a.opts.ParseExtra(data)
	if err != nil {
		return 0, fmt.Errorf("extra_cfg.yml cannot be read: %w", err)
	}
	port, _ := editor.GetInt(rconKey)
	return port, nil
}

// SetRconPort sets RconPort (0 turns RCON off) in extra_cfg.yml, keeping every other line, and
// reports whether the file changed. It goes through the same Save as an apply,
// under the same lock, so the previous files are kept as .bak, Restore and the
// config version behave as for any change, and an apply in flight returns
// ErrBusy. It never restarts the server: AssettoServer reads RconPort at
// start, so the change takes effect on the next restart, which the owner
// starts through the usual restart guard.
func (a *Applier) SetRconPort(port int) (bool, error) {
	if port < 0 || port > 65535 {
		return false, fmt.Errorf("RCON port %d is out of range", port)
	}
	if a.opts.ParseExtra == nil {
		return false, ErrNoExtra
	}
	if !a.acquire() {
		return false, ErrBusy
	}
	changed, err := a.saveRcon(port)
	a.release(Report{}) // no outcome of its own: the last apply's report stays
	return changed, err
}

func (a *Applier) saveRcon(port int) (bool, error) {
	server, _, err := servercfg.LoadVersioned(a.opts.Dir)
	if err != nil {
		return false, err
	}
	data, err := readOptional(a.opts.Dir, extraFile)
	if err != nil {
		return false, err
	}
	next, err := a.editRcon(data, port)
	if err != nil {
		return false, err
	}
	if next == nil {
		if port == 0 {
			return false, a.removeMarker() // nothing to turn off; drop a stale claim
		}
		return false, nil
	}
	return true, a.writeRcon(server, next, port)
}

// writeRcon saves next as extra_cfg.yml and keeps the marker in step.
func (a *Applier) writeRcon(server *servercfg.Server, next []byte, port int) error {
	if port != 0 {
		// The claim comes first: if the save fails the marker names a port the
		// file does not hold, which reads as hand-set and is left alone.
		if err := a.writeMarker(port); err != nil {
			return err
		}
	}
	server.SetExtra(next)
	if err := server.Save(a.opts.Dir); err != nil {
		return err
	}
	a.opts.Log.Info("config saved", "change", "rcon port", "state", a.sup.Status().State.String())
	if port == 0 {
		return a.removeMarker()
	}
	return nil
}

// editRcon returns extra_cfg.yml with RconPort set to port, or nil when that
// changes nothing.
func (a *Applier) editRcon(data []byte, port int) ([]byte, error) {
	if data == nil {
		return nil, ErrNoExtra
	}
	editor, err := a.opts.ParseExtra(data)
	if err != nil {
		return nil, fmt.Errorf("extra_cfg.yml cannot be edited: %w", err)
	}
	if cur, ok := editor.GetInt(rconKey); port == 0 && (!ok || cur == 0) {
		return nil, nil // already off: do not add a key just to say so
	}
	if err := editor.SetInt(rconKey, port); err != nil {
		return nil, fmt.Errorf("extra_cfg.yml cannot be edited: %w", err)
	}
	if next := editor.Bytes(); !bytes.Equal(next, data) {
		return next, nil
	}
	return nil, nil
}

// CloseRconPort sets RconPort to 0 so the next start of AssettoServer does not
// open RCON, and reports whether the file changed. It is SetRconPort(0): an
// apply in flight returns ErrBusy and the caller tries again later. It never
// writes through the lock, because outside a launch nothing serializes it with
// that apply and it could lose the apply's update or clobber the .bak files.
func (a *Applier) CloseRconPort() (bool, error) {
	return a.SetRconPort(0)
}

// CloseRconPortAtLaunch is CloseRconPort for hostd's launch hook, the only
// caller allowed past an apply's lock, and only when that apply's own restart
// is the launch. The restart saves the files before it asks the supervisor to
// start, and the supervisor runs one launch at a time, so while starting is set
// no write is in flight and the lock is held by the very sequence that is
// launching. A launch from any other source, for instance a Start from the
// screen between the restart's Stop and Save, finds the lock busy and gets
// ErrBusy, so the caller must refuse to start.
func (a *Applier) CloseRconPortAtLaunch() (bool, error) {
	if a.opts.ParseExtra == nil {
		return false, ErrNoExtra
	}
	if a.acquire() {
		changed, err := a.saveRcon(0)
		a.release(Report{})
		return changed, err
	}
	if a.starting.Load() {
		return a.saveRcon(0)
	}
	return false, ErrBusy
}

// rconMarker names the file that records the RconPort hostd itself wrote. It
// sits next to server_cfg.ini. With -live-controls off, a RconPort that
// matches it is one hostd opened and may close; any other is the owner's.
const rconMarker = ".hostd-rcon"

// RconOwned returns the RconPort hostd recorded writing, 0 when there is no
// marker or it does not hold a port.
func (a *Applier) RconOwned() int {
	data, err := os.ReadFile(filepath.Join(a.opts.Dir, rconMarker)) //nolint:gosec // G304: next to server_cfg.ini.
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// writeMarker records port atomically: a temporary file renamed into place.
func (a *Applier) writeMarker(port int) error {
	tmp, err := os.CreateTemp(a.opts.Dir, rconMarker+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", rconMarker, err)
	}
	_, werr := tmp.WriteString(strconv.Itoa(port) + "\n")
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", rconMarker, err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(a.opts.Dir, rconMarker)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", rconMarker, err)
	}
	return nil
}

func (a *Applier) removeMarker() error {
	if err := os.Remove(filepath.Join(a.opts.Dir, rconMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", rconMarker, err)
	}
	return nil
}
