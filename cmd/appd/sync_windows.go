//go:build windows

package main

import (
	"errors"
	"os"
)

// syncPath fsyncs a file or directory so the backup survives a crash. On
// Windows, Sync calls FlushFileBuffers, which requires write access, so files
// must be opened read-write. Directories cannot be flushed on Windows, so
// syncing one is a no-op.
func syncPath(path string, dir bool) error {
	if dir {
		return nil
	}
	//nolint:gosec // The path is an explicit CLI argument.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}
