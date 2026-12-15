package configapply

import (
	"bytes"
	"errors"
	"fmt"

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
	if err != nil || next == nil {
		return false, err
	}
	server.SetExtra(next)
	if err := server.Save(a.opts.Dir); err != nil {
		return false, err
	}
	a.opts.Log.Info("config saved", "change", "rcon port", "state", a.sup.Status().State.String())
	return true, nil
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
// open RCON, and reports whether the file changed. It is SetRconPort(0) with
// one difference: when an apply owns the files it writes anyway instead of
// returning ErrBusy. hostd calls it from inside the server's launch, which an
// apply's restart reaches only after its own save, so no other write is in
// flight; refusing would leave RCON open or block the start.
func (a *Applier) CloseRconPort() (bool, error) {
	if a.opts.ParseExtra == nil {
		return false, ErrNoExtra
	}
	if a.acquire() {
		changed, err := a.saveRcon(0)
		a.release(Report{})
		return changed, err
	}
	return a.saveRcon(0)
}
