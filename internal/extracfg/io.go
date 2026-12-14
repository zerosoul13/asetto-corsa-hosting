package extracfg

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Summary is the read-only view hostd needs: what the AI and live-control
// features key off. Missing keys give the zero value.
type Summary struct {
	EnableAi      bool
	EnablePlugins []string
	RconPort      int
}

// Summary reads EnableAi, EnablePlugins and RconPort. A key of the wrong type
// is an error; a missing key is not.
func (f *File) Summary() (Summary, error) {
	var s Summary
	var err error
	if s.EnableAi, err = f.optBool("EnableAi"); err != nil {
		return Summary{}, err
	}
	if s.RconPort, err = f.optInt("RconPort"); err != nil {
		return Summary{}, err
	}
	plugins, err := f.GetList("EnablePlugins")
	if err != nil && !isNotFound(err) {
		return Summary{}, err
	}
	s.EnablePlugins = plugins
	return s, nil
}

func (f *File) optBool(path string) (bool, error) {
	v, ok, err := f.optional(path)
	if err != nil || !ok {
		return false, err
	}
	b, isBool := v.AsBool()
	if !isBool {
		return false, fmt.Errorf("%w: %s is not a bool", ErrUnsupported, path)
	}
	return b, nil
}

func (f *File) optInt(path string) (int, error) {
	v, ok, err := f.optional(path)
	if err != nil || !ok {
		return 0, err
	}
	n, isInt := v.AsInt()
	if !isInt {
		return 0, fmt.Errorf("%w: %s is not an integer", ErrUnsupported, path)
	}
	return n, nil
}

func (f *File) optional(path string) (Value, bool, error) {
	v, err := f.Get(path)
	if isNotFound(err) {
		return Value{}, false, nil
	}
	return v, err == nil, err
}

func isNotFound(err error) bool { return err != nil && errors.Is(err, ErrNotFound) }

// Load reads and parses path, refusing files over the size limit.
func Load(path string) (*File, error) {
	file, err := os.Open(path) //nolint:gosec // G304: path is the operator-supplied AssettoServer config location
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Write replaces path atomically: a temp file in the same directory, fsync,
// rename. An existing file keeps its permissions. The content is re-validated
// first, so an invalid File never reaches disk.
//
// expectedVersion is the Version of the file this edit started from. If the
// bytes now on disk hash to anything else (or the file vanished), Write fails
// with ErrStale and touches nothing. "" means the file must not exist yet. The
// check and the rename are not one atomic step: a writer that slips in between
// is still overwritten, so callers should serialise writers as well.
func (f *File) Write(path, expectedVersion string) error {
	data := f.Bytes()
	if _, err := Parse(data); err != nil {
		return err
	}
	if err := checkFresh(path, expectedVersion); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	return atomicWrite(path, data, mode)
}

func checkFresh(path, expected string) error {
	disk, err := os.ReadFile(path) //nolint:gosec // G304: operator-supplied AssettoServer config location
	if errors.Is(err, os.ErrNotExist) {
		if expected == "" {
			return nil
		}
		return fmt.Errorf("%w: file no longer exists", ErrStale)
	}
	if err != nil {
		return err
	}
	sum := sha256.Sum256(disk)
	if hex.EncodeToString(sum[:]) != expected {
		return ErrStale
	}
	return nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".extracfg-*")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	keep = true
	return nil
}
